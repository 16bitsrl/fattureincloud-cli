import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { BASE, connect, exchangeCode, fic, installFakeFic, pollDevicePage, resetFakeFic, signIn, startAuthorization, submitConsent, textOf, worker } from "./helpers";

beforeEach(() => {
  resetFakeFic();
  installFakeFic();
});
afterEach(() => vi.restoreAllMocks());

describe("connecting a client", () => {
  it("asks for a token and points at the OAuth metadata", async () => {
    const resp = await worker(`${BASE}/mcp`, { method: "POST", body: "{}" });
    expect(resp.status).toBe(401);
    expect(resp.headers.get("WWW-Authenticate")).toContain(`${BASE}/.well-known/oauth-protected-resource/mcp`);
    const meta = await worker(`${BASE}/.well-known/oauth-protected-resource/mcp`);
    expect(await meta.json()).toMatchObject({ resource: `${BASE}/mcp`, authorization_servers: [BASE] });
  });

  it("shows the client and then the Fatture in Cloud code to approve", async () => {
    const a = await startAuthorization();
    expect(a.html).toContain("Test client");
    const device = await submitConsent(a);
    const html = await device.text();
    expect(html).toContain("ABCD-EFGH");
    expect(html).toContain("https://fic.test/device?code=ABCD-EFGH");
    const asked = fic.calls.find((c) => c.path === "/oauth/device")!;
    expect(asked.body.client_id).toBe("m0FcQvQzJgkCegfxhaEqjESuQvZ9KONR");
    expect(asked.body.scope).toContain("issued_documents.invoices:a");
  });

  it("keeps waiting while the code is not approved, then returns to the client", async () => {
    const a = await startAuthorization();
    const device = await submitConsent(a);
    const waiting = await pollDevicePage(a, await device.text());
    expect(waiting.status).toBe(200);
    expect(await waiting.clone().text()).toContain("ABCD-EFGH");
    fic.deviceStatus = "approved";
    const done = await pollDevicePage(a, await waiting.text());
    expect(done.status).toBe(302);
    const location = new URL(done.headers.get("Location")!);
    expect(location.origin + location.pathname).toBe("https://client.example/callback");
    expect(location.searchParams.get("state")).toBe("s1");
    expect((await exchangeCode(a, location.href)).ok).toBe(true);
  });

  it("will not finish the sign-in in another browser", async () => {
    const a = await startAuthorization();
    const device = await submitConsent(a);
    fic.deviceStatus = "approved";
    const other = await pollDevicePage(a, await device.text(), []);
    expect(other.status).toBe(400);
  });

  it("sends the client back with access_denied when denied on Fatture in Cloud", async () => {
    const a = await startAuthorization();
    const device = await submitConsent(a);
    fic.deviceStatus = "access_denied";
    const resp = await pollDevicePage(a, await device.text());
    expect(resp.status).toBe(302);
    expect(new URL(resp.headers.get("Location")!).searchParams.get("error")).toBe("access_denied");
  });

  it("sends the client back with access_denied when denied on the consent page", async () => {
    const a = await startAuthorization();
    const resp = await submitConsent(a, "deny");
    expect(resp.status).toBe(302);
    expect(new URL(resp.headers.get("Location")!).searchParams.get("error")).toBe("access_denied");
    expect(fic.calls.some((c) => c.path === "/oauth/device")).toBe(false);
  });

  it("calls Fatture in Cloud with the tokens of the person who approved", async () => {
    const { access_token } = await signIn();
    fic.routes["GET /user/companies"] = () => ({ data: { companies: [{ id: 42, name: "Acme" }] } });
    fic.routes["GET /c/42/entities/clients"] = () => ({ data: [{ id: 1, name: "Rossi" }] });
    const client = await connect(access_token);
    const res = await client.callTool({ name: "call_operation", arguments: { operation_id: "listClients" } });
    expect(textOf(res)).toContain("Rossi");
    expect(fic.calls.at(-1)!.auth).toBe(`Bearer access-${fic.tokenCount}`);
    await client.close();
  });

  it("refreshes the Fatture in Cloud token when the client refreshes", async () => {
    fic.expiresIn = 600; // expires soon: refreshed on the next MCP refresh
    const { refresh_token, client_id } = await signIn();
    const resp = await worker(`${BASE}/oauth/token`, {
      method: "POST",
      headers: { "Content-Type": "application/x-www-form-urlencoded" },
      body: new URLSearchParams({ grant_type: "refresh_token", refresh_token, client_id, resource: `${BASE}/mcp` }),
    });
    expect(resp.ok).toBe(true);
    expect(fic.refreshes).toBe(1);
    const { access_token, expires_in } = (await resp.json()) as { access_token: string; expires_in: number };
    expect(expires_in).toBeLessThanOrEqual(600);
    fic.routes["GET /c/9/entities/clients"] = () => ({ data: [] });
    const client = await connect(access_token);
    await client.callTool({ name: "call_operation", arguments: { operation_id: "listClients", params: { company_id: 9 } } });
    expect(fic.calls.at(-1)!.auth).toBe(`Bearer access-${fic.tokenCount}`);
    await client.close();
  });

  it("rejects a made-up token", async () => {
    await expect(connect("not-a-token")).rejects.toThrow();
  });
});
