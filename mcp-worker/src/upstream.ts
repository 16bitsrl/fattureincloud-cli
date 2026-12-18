// Sign-in to Fatture in Cloud with the device code flow of the CLI's
// built-in OAuth app (a public client: no secret, no redirect URI), as
// `fic auth login` does (internal/auth/device.go).
import { OAuthError } from "@cloudflare/workers-oauth-provider";
import { fullScopes } from "./scopes";

export const FIC_CLIENT_ID = "m0FcQvQzJgkCegfxhaEqjESuQvZ9KONR";

// What a grant carries (encrypted by the OAuth library): the Fatture in
// Cloud tokens of the person who approved it.
export interface FicSession {
  userId: string;
  accessToken: string;
  refreshToken: string;
  expiresAt: number; // unix seconds
  scopes: string[];
}

export interface DeviceCode {
  device_code: string;
  user_code: string;
  verification_uri: string;
  verification_uri_complete?: string;
  expires_in: number;
  interval?: number;
}

async function post(env: Env, path: string, body: Record<string, string>) {
  const resp = await fetch(env.FIC_API_BASE.replace(/\/$/, "") + path, {
    method: "POST",
    headers: { "Content-Type": "application/json", Accept: "application/json" },
    body: JSON.stringify(body),
  });
  const json = (await resp.json().catch(() => ({}))) as Record<string, any>;
  return { status: resp.status, ok: resp.ok, json };
}

export async function startDevice(env: Env): Promise<DeviceCode> {
  const res = await post(env, "/oauth/device", { client_id: FIC_CLIENT_ID, scope: fullScopes().join(" ") });
  const d = (res.json.data ?? res.json) as DeviceCode;
  if (!res.ok || !d.device_code) throw new Error(`Fatture in Cloud did not start the sign-in (HTTP ${res.status})`);
  return { ...d, expires_in: d.expires_in > 0 ? d.expires_in : 300 };
}

interface TokenAnswer {
  access_token?: string;
  refresh_token?: string;
  expires_in?: number;
  error?: string;
  error_description?: string;
}

export type PollResult =
  | { state: "pending"; slowDown: boolean }
  | { state: "denied" }
  | { state: "expired" }
  | { state: "approved"; session: FicSession };

// One poll of the token endpoint for a device code.
export async function pollDevice(env: Env, deviceCode: string): Promise<PollResult> {
  const res = await post(env, "/oauth/token", {
    grant_type: "urn:ietf:params:oauth:grant-type:device_code",
    client_id: FIC_CLIENT_ID,
    device_code: deviceCode,
  });
  const tok = res.json as TokenAnswer;
  if (res.ok && tok.access_token) return { state: "approved", session: await sessionFrom(env, tok, fullScopes()) };
  switch (tok.error) {
    case "authorization_pending":
      return { state: "pending", slowDown: false };
    case "slow_down":
      return { state: "pending", slowDown: true };
    case "access_denied":
      return { state: "denied" };
    case "expired_token":
      return { state: "expired" };
  }
  throw new Error(`Fatture in Cloud refused the sign-in (HTTP ${res.status}): ${tok.error_description ?? tok.error ?? ""}`);
}

async function sessionFrom(env: Env, tok: TokenAnswer, scopes: string[], userId?: string): Promise<FicSession> {
  if (!userId) {
    const resp = await fetch(env.FIC_API_BASE.replace(/\/$/, "") + "/user/info", {
      headers: { Authorization: `Bearer ${tok.access_token}`, Accept: "application/json" },
    });
    const info = (await resp.json().catch(() => ({}))) as { data?: { id?: number | string } };
    userId = String(info.data?.id ?? "unknown");
  }
  return {
    userId,
    accessToken: tok.access_token!,
    refreshToken: tok.refresh_token ?? "",
    expiresAt: Math.floor(Date.now() / 1000) + (tok.expires_in ?? 3600),
    scopes,
  };
}

// Refresh the Fatture in Cloud token when it would expire within this many
// seconds: every MCP access token then lives on a valid upstream token.
const REFRESH_MARGIN = 2 * 3600;
const MCP_TOKEN_TTL = 3600;

// tokenExchangeCallback: on every MCP refresh, keep the Fatture in Cloud
// token fresh and never let an MCP token outlive it.
export async function refreshUpstream(env: Env, session: FicSession) {
  const now = Math.floor(Date.now() / 1000);
  let s = session;
  if (s.expiresAt - now < REFRESH_MARGIN) {
    if (!s.refreshToken) throw new OAuthError("invalid_grant", { description: "Sign in to Fatture in Cloud again." });
    const res = await post(env, "/oauth/token", { grant_type: "refresh_token", client_id: FIC_CLIENT_ID, refresh_token: s.refreshToken });
    const tok = res.json as TokenAnswer;
    if (res.status === 429 || res.status >= 500) {
      throw new OAuthError("temporarily_unavailable", { description: "Fatture in Cloud is not answering.", statusCode: 503 });
    }
    if (!res.ok || !tok.access_token) throw new OAuthError("invalid_grant", { description: "Fatture in Cloud refused the refresh: sign in again." });
    s = await sessionFrom(env, { ...tok, refresh_token: tok.refresh_token || s.refreshToken }, s.scopes, s.userId);
  }
  return { newProps: s, accessTokenTTL: Math.max(60, Math.min(MCP_TOKEN_TTL, s.expiresAt - now - 60)) };
}
