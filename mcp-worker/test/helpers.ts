import { exports } from "cloudflare:workers";
import { Client, StreamableHTTPClientTransport } from "@modelcontextprotocol/client";
import { vi } from "vitest";

export const BASE = "http://localhost:8787";
export const REDIRECT = "https://client.example/callback";

// A request to this Worker, with the Host header a real client sends.
export const worker = (input: RequestInfo | URL, init?: RequestInit) => {
  const req = new Request(input, init);
  req.headers.set("Host", new URL(req.url).host);
  return exports.default.fetch(req);
};

function cookiesOf(resp: Response): string[] {
  return resp.headers.getSetCookie().map((c) => c.split(";")[0]);
}

async function pkce() {
  const verifier = btoa(String.fromCharCode(...crypto.getRandomValues(new Uint8Array(32)))).replace(/[+/=]/g, "x");
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(verifier));
  const challenge = btoa(String.fromCharCode(...new Uint8Array(digest))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  return { verifier, challenge };
}

// A fake Fatture in Cloud: OAuth (device code, refresh) and API routes.
export interface FicCall { method: string; path: string; query: URLSearchParams; auth: string | null; body: any }

export const fic = {
  calls: [] as FicCall[],
  routes: {} as Record<string, (call: FicCall) => unknown>, // a value or a Response, maybe async
  deviceStatus: "authorization_pending" as string, // or "approved", "access_denied", "expired_token"
  tokenCount: 0,
  expiresIn: 86400,
  refreshes: 0,
};

export function installFakeFic() {
  const realFetch = globalThis.fetch;
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    const req = new Request(input, init);
    const url = new URL(req.url);
    if (url.host !== "fic.test") return realFetch(input, init);
    const call: FicCall = {
      method: req.method,
      path: url.pathname,
      query: url.searchParams,
      auth: req.headers.get("Authorization"),
      body: req.method === "GET" ? undefined : await req.json().catch(() => undefined),
    };
    fic.calls.push(call);
    if (call.path === "/oauth/device") {
      return Response.json({ data: { device_code: "dev-1", user_code: "ABCD-EFGH", verification_uri: "https://fic.test/device", verification_uri_complete: "https://fic.test/device?code=ABCD-EFGH", expires_in: 300, interval: 5 } });
    }
    if (call.path === "/oauth/token") {
      if (call.body.grant_type === "refresh_token") {
        if (call.body.refresh_token !== `refresh-${fic.tokenCount}`) return Response.json({ error: "invalid_grant" }, { status: 400 });
        fic.refreshes++;
      } else if (fic.deviceStatus !== "approved") {
        return Response.json({ error: fic.deviceStatus }, { status: 400 });
      }
      fic.tokenCount++;
      return Response.json({ access_token: `access-${fic.tokenCount}`, refresh_token: `refresh-${fic.tokenCount}`, expires_in: fic.expiresIn, token_type: "bearer" });
    }
    if (call.path === "/user/info") return Response.json({ data: { id: 77, name: "Test" } });
    const route = fic.routes[`${req.method} ${url.pathname}`];
    if (!route) return Response.json({ error: { message: "not found" } }, { status: 404 });
    const answer = await route(call);
    return answer instanceof Response ? answer : Response.json(answer);
  });
}

export function resetFakeFic() {
  Object.assign(fic, { calls: [], routes: {}, deviceStatus: "authorization_pending", expiresIn: 86400, refreshes: 0 });
}

// Registers a client and opens the consent page, as claude.ai would.
export async function startAuthorization() {
  const reg = await worker(`${BASE}/oauth/register`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ client_name: "Test client", redirect_uris: [REDIRECT], token_endpoint_auth_method: "none" }),
  });
  if (reg.status !== 201) throw new Error(`register: ${reg.status} ${await reg.text()}`);
  const { client_id } = (await reg.json()) as { client_id: string };
  const { verifier, challenge } = await pkce();
  const q = new URLSearchParams({
    response_type: "code",
    client_id,
    redirect_uri: REDIRECT,
    code_challenge: challenge,
    code_challenge_method: "S256",
    state: "s1",
    resource: `${BASE}/mcp`,
  });
  const page = await worker(`${BASE}/authorize?${q}`);
  const html = await page.text();
  const handle = /name="handle" value="([^"]+)"/.exec(html)?.[1] ?? "";
  return { client_id, verifier, page, html, handle, cookies: cookiesOf(page) };
}

type Flow = Awaited<ReturnType<typeof startAuthorization>>;

export async function submitConsent(a: Flow, decision = "approve") {
  const resp = await worker(`${BASE}/authorize`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded", Cookie: a.cookies.join("; ") },
    body: new URLSearchParams({ handle: a.handle, decision }),
    redirect: "manual",
  });
  a.cookies.push(...cookiesOf(resp));
  return resp;
}

// Follows the meta refresh of the device page once.
export async function pollDevicePage(a: Flow, html: string, cookies = a.cookies) {
  const next = /url=([^"]+)"/.exec(html)![1].replaceAll("&#38;", "&");
  return worker(`${BASE}${next}`, { headers: { Cookie: cookies.join("; ") }, redirect: "manual" });
}

export async function exchangeCode(a: Flow, location: string) {
  const code = new URL(location).searchParams.get("code")!;
  return worker(`${BASE}/oauth/token`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ grant_type: "authorization_code", code, redirect_uri: REDIRECT, client_id: a.client_id, code_verifier: a.verifier, resource: `${BASE}/mcp` }),
  });
}

export async function signIn() {
  const a = await startAuthorization();
  const device = await submitConsent(a);
  fic.deviceStatus = "approved";
  const done = await pollDevicePage(a, await device.text());
  const tok = await exchangeCode(a, done.headers.get("Location")!);
  if (!tok.ok) throw new Error(`token: ${tok.status} ${await tok.text()}`);
  return { ...((await tok.json()) as { access_token: string; refresh_token: string }), client_id: a.client_id };
}

export async function connect(token: string) {
  const client = new Client({ name: "test", version: "1.0.0" });
  const transport = new StreamableHTTPClientTransport(new URL(`${BASE}/mcp`), {
    fetch: worker,
    requestInit: { headers: { Authorization: `Bearer ${token}` } },
  });
  await client.connect(transport);
  return client;
}

export function textOf(result: unknown): string {
  return ((result as { content: { text: string }[] }).content ?? []).map((c) => c.text).join("\n");
}
