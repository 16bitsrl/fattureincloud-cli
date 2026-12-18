// MCP server for Fatture in Cloud.
// - /mcp: the MCP endpoint, for OAuth access tokens issued by this Worker.
// - /authorize: consent, then sign-in to Fatture in Cloud with a device code
//   (/authorize/device waits for it); each grant keeps the Fatture in Cloud
//   tokens of whoever approved it.
// - token, registration and discovery endpoints: the OAuth library.
import {
  AuthorizationError,
  authorizationErrorRedirect,
  CimdFetchError,
  GrantType,
  OAuthAuthorizationServer,
  OAuthResourceServer,
  type ConsentDescription,
} from "@cloudflare/workers-oauth-provider";
import { createMcpHandler } from "agents/mcp/server";
import { createServer } from "./mcp";
import { pollDevice, refreshUpstream, startDevice, type DeviceCode, type FicSession } from "./upstream";

const SCOPES = ["fic"];

// Issuer and resource are this Worker's own URL; one pair per origin
// (localhost in development, workers.dev or a custom domain once deployed).
const byOrigin = new Map<string, { auth: OAuthAuthorizationServer<Env>; resource: OAuthResourceServer<Env, FicSession> }>();

function servers(origin: string) {
  let s = byOrigin.get(origin);
  if (!s) {
    const resourceUrl = `${origin}/mcp`;
    const auth = new OAuthAuthorizationServer<Env>({
      issuer: origin,
      resources: [resourceUrl],
      scopesSupported: SCOPES,
      clientRegistrationEndpoint: "/oauth/register",
      clientIdMetadataDocumentEnabled: true,
      tokenExchangeCallback: ({ grantType, props, env }) =>
        grantType === GrantType.REFRESH_TOKEN ? refreshUpstream(env, props as FicSession) : undefined,
    });
    const resource = new OAuthResourceServer<Env, FicSession>({
      resourceMetadata: { resource: resourceUrl, authorization_servers: [origin], resource_name: "Fatture in Cloud" },
      validateToken: (env) => (res, token) => auth.validateToken(res, token, env),
      handler: {
        fetch: (request, env, ctx) => createMcpHandler(() => createServer({ env, session: ctx.props }))(request, env, ctx),
      },
    });
    s = { auth, resource };
    byOrigin.set(origin, s);
  }
  return s;
}

export default {
  async fetch(request, env, ctx): Promise<Response> {
    const url = new URL(request.url);
    const { auth, resource } = servers(url.origin);
    if (url.pathname === "/mcp" || url.pathname.startsWith("/.well-known/oauth-protected-resource")) {
      return resource.fetch(request, env, ctx);
    }
    if (url.pathname === "/authorize" || url.pathname === "/authorize/device") {
      try {
        const oauth = auth.getOAuthApi(env);
        return url.pathname === "/authorize" ? await authorize(request, env, oauth) : await waitForDevice(request, env, oauth);
      } catch (error) {
        if (error instanceof AuthorizationError && error.redirectTo) return Response.redirect(error.redirectTo, 302);
        if (error instanceof AuthorizationError || error instanceof CimdFetchError) {
          const message = error instanceof AuthorizationError ? error.description : "This app could not be verified.";
          return page(`<p>${escape(message ?? "Authorization failed.")}</p><p>Start again from the app.</p>`, 400);
        }
        throw error;
      }
    }
    return auth.fetch(request, env, ctx);
  },
} satisfies ExportedHandler<Env>;

type OAuthApi = ReturnType<OAuthAuthorizationServer<Env>["getOAuthApi"]>;

// Device codes waiting for approval, by upstream state. The state is
// single-use and bound to the browser by the library's cookie at the end.
interface PendingDevice {
  device_code: string;
  user_code: string;
  verification_uri: string;
  verification_uri_complete?: string;
  interval: number;
  session?: FicSession;
}
const pendingKey = (state: string) => `fic-device:${state}`;

async function authorize(request: Request, env: Env, oauth: OAuthApi): Promise<Response> {
  if (request.method === "GET") {
    const authRequest = await oauth.parseAuthRequest(request);
    const details = await oauth.describeConsent(authRequest);
    const consent = await oauth.beginConsent(authRequest);
    return page(consentForm(details, consent.handle), 200, consent.headers);
  }
  if (request.method !== "POST") return new Response("Method not allowed", { status: 405 });

  const form = await request.formData();
  const handle = String(form.get("handle") ?? "");
  if (form.get("decision") !== "approve") {
    const denied = await oauth.denyConsent(request, handle);
    return new Response(null, { status: 302, headers: denied.headers });
  }
  const approved = await oauth.approveConsent(request, handle, { scope: SCOPES });
  const device = await startDevice(env);
  const upstream = await oauth.beginUpstream(approved.request, { headers: approved.headers });
  const pending: PendingDevice = { ...device, interval: device.interval ?? 5 };
  await env.OAUTH_KV.put(pendingKey(upstream.state), JSON.stringify(pending), { expirationTtl: Math.max(60, device.expires_in) });
  return page(devicePage(pending, upstream.state), 200, upstream.headers);
}

// Polled by the page (meta refresh) until Fatture in Cloud approves.
async function waitForDevice(request: Request, env: Env, oauth: OAuthApi): Promise<Response> {
  const state = new URL(request.url).searchParams.get("state") ?? "";
  const key = pendingKey(state);
  const pending = await env.OAUTH_KV.get<PendingDevice>(key, "json");
  if (!pending) return page("<p>This sign-in expired.</p><p>Start again from the app.</p>", 400);

  if (!pending.session) {
    const result = await pollDevice(env, pending.device_code);
    if (result.state === "pending") {
      if (result.slowDown) {
        pending.interval += 5;
        await env.OAUTH_KV.put(key, JSON.stringify(pending), { expirationTtl: 600 });
      }
      return page(devicePage(pending, state));
    }
    if (result.state === "expired") {
      await env.OAUTH_KV.delete(key);
      return page("<p>The code expired before it was approved.</p><p>Start again from the app.</p>", 400);
    }
    if (result.state === "denied") {
      await env.OAUTH_KV.delete(key);
      const resumed = await oauth.finishUpstream(request);
      resumed.headers.set("Location", authorizationErrorRedirect(resumed.request, "access_denied", "Access was denied on Fatture in Cloud."));
      return new Response(null, { status: 302, headers: resumed.headers });
    }
    pending.session = result.session;
    await env.OAUTH_KV.put(key, JSON.stringify(pending), { expirationTtl: 600 });
  }

  const session = pending.session;
  const resumed = await oauth.finishUpstream(request);
  await env.OAUTH_KV.delete(key);
  const { redirectTo } = await oauth.completeAuthorization({
    request: resumed.request,
    userId: session.userId,
    metadata: {},
    scope: resumed.request.scope,
    props: session,
  });
  resumed.headers.set("Location", redirectTo);
  return new Response(null, { status: 302, headers: resumed.headers });
}

const escape = (value: string) => value.replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);

function consentForm(details: ConsentDescription, handle: string): string {
  const origin = details.clientDomain
    ? `Published by <strong>${escape(details.clientDomain)}</strong>.`
    : "This app registered itself: its name is not verified.";
  return `<h1>Allow ${escape(details.clientName)} to use your Fatture in Cloud?</h1>
<p>${origin} Access will be sent to <strong>${escape(details.redirectHost)}</strong>.</p>
${details.redirectIsLoopback ? "<p><strong>This sends access to an app on your computer.</strong> Continue only if you just started from it.</p>" : ""}
<p>Next you will sign in to Fatture in Cloud and approve the access there.</p>
<form method="post">
<input type="hidden" name="handle" value="${escape(handle)}">
<p><button name="decision" value="approve">Continue</button> <button name="decision" value="deny">Deny</button></p>
</form>`;
}

function devicePage(d: PendingDevice, state: string): string {
  const next = `/authorize/device?state=${encodeURIComponent(state)}`;
  const link = d.verification_uri_complete ?? d.verification_uri;
  return `<meta http-equiv="refresh" content="${d.interval};url=${escape(next)}">
<h1>Approve on Fatture in Cloud</h1>
<p><a href="${escape(link)}" target="_blank" rel="noopener">Open Fatture in Cloud</a>, sign in and approve the access.</p>
<p>If it asks for a code, enter <strong style="font-size:1.4em;letter-spacing:.1em">${escape(d.user_code)}</strong></p>
<p>This page continues by itself once you have approved.</p>`;
}

function page(body: string, status = 200, headers = new Headers()): Response {
  headers.set("Content-Type", "text/html; charset=utf-8");
  return new Response(
    `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Fatture in Cloud MCP</title><body style="font:16px system-ui;max-width:32rem;margin:3rem auto;padding:0 1rem">${body}</body></html>`,
    { status, headers },
  );
}
