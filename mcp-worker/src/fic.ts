// Calls to the Fatture in Cloud API with the token of the Worker.
import { findOperation, isDangerous, type Operation } from "./spec";
import { missingScopes, requiredScopes } from "./scopes";
import type { FicSession } from "./upstream";

// Who is calling: the Worker's env and the Fatture in Cloud session of the
// grant that authorized this MCP request.
export interface Caller {
  env: Env;
  session: FicSession;
}

export class UserError extends Error {}

export interface ApiResult {
  method: string;
  status: number;
  ok: boolean;
  contentType: string;
  text: string;
}

export async function apiRequest({ env, session }: Caller, method: string, path: string, query?: URLSearchParams, body?: unknown): Promise<ApiResult> {
  const url = new URL(env.FIC_API_BASE.replace(/\/$/, "") + path);
  if (query) url.search = query.toString();
  const headers: Record<string, string> = {
    Authorization: `Bearer ${session.accessToken}`,
    Accept: "application/json",
  };
  let payload: string | undefined;
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
    payload = JSON.stringify(body);
  }
  let waited = 0;
  for (let attempt = 1; ; attempt++) {
    let resp: Response;
    try {
      // A redirect is never followed: the token must not reach another site.
      resp = await fetch(url, { method, headers, body: payload, redirect: "manual" });
    } catch (e) {
      const wait = backoff(attempt);
      if (isRead(method) && attempt < maxAttempts && waited + wait <= maxWaitMs) {
        waited += wait;
        await timing.sleep(wait);
        continue;
      }
      const unsure = isRead(method) ? "" : " The request may have been executed: check before sending it again.";
      throw new UserError(`Could not reach Fatture in Cloud: ${e instanceof Error ? e.message : e}.${unsure}`);
    }
    if (resp.status >= 300 && resp.status < 400) {
      await resp.body?.cancel();
      throw new UserError(`Fatture in Cloud answered with a redirect (HTTP ${resp.status}) to ${resp.headers.get("Location") ?? "nowhere"}: not followed, so the sign-in never leaves Fatture in Cloud.`);
    }
    const limit = retryAfter(resp);
    if (limit !== undefined) {
      // The request was not executed: repeating it is safe for any method.
      await resp.body?.cancel();
      const wait = limit * 1000;
      if (limit <= maxRetryAfter && attempt < maxAttempts && waited + wait <= maxWaitMs) {
        waited += wait;
        await timing.sleep(wait);
        continue;
      }
      throw new UserError(`Fatture in Cloud is limiting requests (HTTP ${resp.status}): try again in ${limit} seconds.`);
    }
    if (retryableStatus.has(resp.status) && isRead(method) && attempt < maxAttempts) {
      const wait = backoff(attempt);
      if (waited + wait <= maxWaitMs) {
        await resp.body?.cancel();
        waited += wait;
        await timing.sleep(wait);
        continue;
      }
    }
    const contentType = resp.headers.get("Content-Type") ?? "";
    const text = contentType.includes("json") || contentType.startsWith("text/") || contentType === ""
      ? redactTokens(await resp.text())
      : `(${contentType} content, ${(await resp.arrayBuffer()).byteLength} bytes: not shown)`;
    return { method, status: resp.status, ok: resp.ok, contentType, text };
  }
}

// Waits, replaceable in tests. A tool call must answer within about a
// minute, so retries stop well before that.
export const timing = { sleep: (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms)) };
const maxAttempts = 5;
const maxWaitMs = 25_000;
const maxRetryAfter = 20; // seconds
const retryableStatus = new Set([408, 502, 503, 504]);

// Only reads are repeated after a failure: repeating a write whose answer
// was lost could do it twice.
const isRead = (method: string) => ["GET", "HEAD", "OPTIONS"].includes(method.toUpperCase());

function backoff(attempt: number) {
  const base = 1000 * 2 ** Math.min(attempt - 1, 3);
  return Math.round(base / 2 + Math.random() * base);
}

// Seconds to wait for a rate limit: 429, or the 403 Fatture in Cloud sends
// when a quota is exhausted (with Retry-After). Undefined for anything else.
function retryAfter(resp: Response): number | undefined {
  const header = resp.headers.get("Retry-After");
  if (resp.status !== 429 && !(resp.status === 403 && header)) return undefined;
  let seconds = Number(header);
  if (header && !Number.isFinite(seconds)) seconds = (Date.parse(header) - Date.now()) / 1000;
  return Number.isFinite(seconds) && seconds > 0 ? Math.ceil(seconds) : 2;
}

// Company access tokens (in /user/companies) never reach the model.
export function redactTokens(text: string): string {
  if (!text.includes('"access_token"')) return text;
  try {
    return JSON.stringify(JSON.parse(text), (key, value) => (key === "access_token" && value !== null ? "[redacted]" : value));
  } catch {
    return text.replace(/("access_token"\s*:\s*)"(?:[^"\\]|\\.)*"/g, '$1"[redacted]"');
  }
}

// The company used when a call needs company_id and does not give one: the
// only company the person can access.
const companyByUser = new Map<string, string>();
export async function defaultCompany(caller: Caller): Promise<string> {
  const cached = companyByUser.get(caller.session.userId);
  if (cached) return cached;
  const res = await apiRequest(caller, "GET", "/user/companies");
  if (!res.ok) throw new UserError(`Could not list the companies (HTTP ${res.status}): ${res.text}`);
  type Company = { id: number; name: string; controlled_companies?: Company[] };
  // An accountant also works on the companies it manages; the API may list
  // a company twice.
  const byId = new Map<number, Company>();
  for (const c of (JSON.parse(res.text)?.data?.companies ?? []) as Company[]) {
    for (const one of [c, ...(c.controlled_companies ?? [])]) if (!byId.has(one.id)) byId.set(one.id, one);
  }
  const companies = [...byId.values()];
  if (companies.length !== 1) {
    const list = companies.map((c) => `${c.id} (${c.name})`).join(", ");
    throw new UserError(`You can access ${companies.length} companies: pass company_id, one of ${list}.`);
  }
  const id = String(companies[0].id);
  companyByUser.set(caller.session.userId, id);
  return id;
}

export interface CallInput {
  operation_id: string;
  params?: Record<string, string | number | boolean>;
  body?: unknown;
  confirm?: boolean;
}

export async function callOperation(caller: Caller, input: CallInput): Promise<ApiResult> {
  const op = findOperation(input.operation_id);
  if (!op) throw new UserError(`Unknown operation "${input.operation_id}". Find it with search_operations.`);
  const params = { ...(input.params ?? {}) };
  const known = new Set((op.params ?? []).map((p) => p.name));
  const unknown = Object.keys(params).filter((k) => !known.has(k));
  if (unknown.length > 0) {
    throw new UserError(`${op.id} has no parameter ${unknown.join(", ")}. Parameters: ${[...known].join(", ") || "none"}.`);
  }

  let path = op.path;
  const query = new URLSearchParams();
  for (const p of op.params ?? []) {
    let value = params[p.name] !== undefined ? String(params[p.name]) : undefined;
    if (p.in === "path") {
      if (value === undefined && p.name === "company_id") value = await defaultCompany(caller);
      if (value === undefined) throw new UserError(`${op.id} needs the path parameter ${p.name}.`);
      path = path.replace(`{${p.name}}`, encodeURIComponent(value));
    } else if (value !== undefined) {
      if (p.enum && !p.enum.includes(value)) throw new UserError(`${p.name} must be one of ${p.enum.join(", ")}.`);
      query.set(p.name, value);
    }
  }

  if (input.body !== undefined && !op.body?.content_types.includes("application/json")) {
    throw new UserError(op.body ? `${op.id} takes ${op.body.content_types.join(", ")}, not supported here.` : `${op.id} takes no body.`);
  }
  if (op.body?.required && input.body === undefined) throw new UserError(`${op.id} needs a body.`);

  checkScopes(caller.session.scopes, op, String(params.type ?? documentType(input.body)));

  if (isDangerous(op) && input.confirm !== true) {
    throw new UserError(
      `${op.summary ?? op.id} (${op.method} ${path}) cannot be undone. Ask the user to confirm explicitly, then call again with confirm: true.`,
    );
  }
  return apiRequest(caller, op.method, path, query, input.body);
}

function documentType(body: unknown): string {
  const type = (body as { data?: { type?: unknown } } | undefined)?.data?.type;
  return typeof type === "string" ? type : "";
}

function checkScopes(granted: string[], op: Operation, docType: string) {
  if (granted.length === 0 || !op.scopes?.length) return;
  const missing = missingScopes(requiredScopes(op.scopes, docType), granted);
  if (missing.length > 0) {
    throw new UserError(`Your Fatture in Cloud sign-in lacks the permission for ${op.id}: it needs one of ${missing.join(", ")}.`);
  }
}

// Search by name, VAT number or tax code (products: name or code), one
// "like" query per field, merged by id: as `fic clients|suppliers|products search`.
const searchKinds = {
  clients: { path: "/entities/clients", fields: ["name", "vat_number", "tax_code"] },
  suppliers: { path: "/entities/suppliers", fields: ["name", "vat_number", "tax_code"] },
  products: { path: "/products", fields: ["name", "code"] },
} as const;

export type SearchKind = keyof typeof searchKinds;

export async function searchEntities(caller: Caller, kind: SearchKind, term: string, companyId?: string) {
  const k = searchKinds[kind];
  const company = companyId ?? (await defaultCompany(caller));
  const escaped = term.replaceAll("'", "''");
  // One query per field, all at once; merged by id in field order.
  const answers = await Promise.all(
    k.fields.map((field) =>
      apiRequest(caller, "GET", `/c/${encodeURIComponent(company)}${k.path}`, new URLSearchParams({ q: `${field} like '%${escaped}%'`, per_page: "50" })),
    ),
  );
  const byId = new Map<string, unknown>();
  let more = false;
  for (const res of answers) {
    if (!res.ok) throw new UserError(`Fatture in Cloud answered HTTP ${res.status}: ${res.text}`);
    const page = JSON.parse(res.text);
    if (Number(page.current_page) < Number(page.last_page)) more = true;
    for (const item of page.data ?? []) byId.set(String(item.id), item);
  }
  return { items: [...byId.values()], more };
}
