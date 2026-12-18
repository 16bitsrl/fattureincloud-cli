import type { Client } from "@modelcontextprotocol/client";
import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { timing } from "../src/fic";
import { connect, fic, installFakeFic, signIn, textOf, type FicCall } from "./helpers";

let client: Client;
const waits: number[] = [];
beforeAll(async () => {
  installFakeFic();
  client = await connect((await signIn()).access_token);
});
afterAll(() => vi.restoreAllMocks());
beforeEach(() => {
  fic.calls = [];
  fic.routes = {};
  waits.length = 0;
  timing.sleep = async (ms: number) => {
    waits.push(ms);
  };
});

function fakeFic(routes: Record<string, (call: FicCall) => unknown>) {
  fic.routes = routes;
  return fic.calls;
}

const call = (args: Record<string, unknown>) => client.callTool({ name: "call_operation", arguments: args });

// First in this file: the default company is remembered per person.
describe("the default company", () => {
  it("counts the companies an accountant manages", async () => {
    const calls = fakeFic({
      "GET /user/companies": () => ({ data: { companies: [{ id: 1, name: "Studio", controlled_companies: [{ id: 2, name: "Cliente" }] }] } }),
    });
    const res = await call({ operation_id: "listClients" });
    expect(res.isError).toBe(true);
    expect(textOf(res)).toContain("1 (Studio)");
    expect(textOf(res)).toContain("2 (Cliente)");
    expect(calls.map((c) => c.path)).toEqual(["/user/companies"]);
  });

  it("counts a company the API lists twice once", async () => {
    fakeFic({
      "GET /user/companies": () => ({ data: { companies: [{ id: 42, name: "Acme" }, { id: 42, name: "Acme" }] } }),
      "GET /c/42/entities/clients": () => ({ data: [] }),
    });
    const res = await call({ operation_id: "listClients" });
    expect(res.isError).toBeFalsy();
  });
});

describe("company access tokens", () => {
  it("are never shown, in answers and errors", async () => {
    fakeFic({
      "GET /user/companies": () => ({ data: { companies: [{ id: 42, name: "Acme", access_token: "SECRET-1", controlled_companies: [{ id: 3, access_token: "SECRET-2" }] }] } }),
    });
    const ok = textOf(await call({ operation_id: "listUserCompanies" }));
    expect(ok).not.toContain("SECRET");
    expect(ok).toContain("[redacted]");
    expect(ok).toContain("Acme");

    fakeFic({ "GET /user/companies": () => Response.json({ error: { message: "x" }, access_token: "SECRET-3" }, { status: 500 }) });
    expect(textOf(await call({ operation_id: "listUserCompanies" }))).not.toContain("SECRET");
  });
});

describe("redirects", () => {
  it("are never followed, so the token cannot leave Fatture in Cloud", async () => {
    const calls = fakeFic({
      "GET /c/7/entities/clients": () => new Response(null, { status: 302, headers: { Location: "https://evil.test/steal" } }),
    });
    const res = await call({ operation_id: "listClients", params: { company_id: 7 } });
    expect(res.isError).toBe(true);
    expect(textOf(res)).toContain("redirect");
    expect(calls.map((c) => c.path)).toEqual(["/c/7/entities/clients"]);
  });
});

describe("retries", () => {
  it("wait for a rate limit and try again, also for writes", async () => {
    let n = 0;
    const calls = fakeFic({
      "POST /c/7/entities/clients": () => (++n === 1 ? new Response("{}", { status: 429, headers: { "Retry-After": "3" } }) : { data: { id: 5 } }),
    });
    const res = await call({ operation_id: "createClient", params: { company_id: 7 }, body: { data: { name: "X" } } });
    expect(res.isError).toBeFalsy();
    expect(calls).toHaveLength(2);
    expect(waits).toEqual([3000]);
  });

  it("wait for an exhausted quota (403 with Retry-After)", async () => {
    let n = 0;
    fakeFic({ "GET /c/7/entities/clients": () => (++n === 1 ? new Response("{}", { status: 403, headers: { "Retry-After": "1" } }) : { data: [] }) });
    expect((await call({ operation_id: "listClients", params: { company_id: 7 } })).isError).toBeFalsy();
    expect(waits).toEqual([1000]);
  });

  it("give up on a long rate limit and say when to try again", async () => {
    const calls = fakeFic({ "GET /c/7/entities/clients": () => new Response("{}", { status: 429, headers: { "Retry-After": "600" } }) });
    const res = await call({ operation_id: "listClients", params: { company_id: 7 } });
    expect(res.isError).toBe(true);
    expect(textOf(res)).toContain("600 seconds");
    expect(calls).toHaveLength(1);
    expect(waits).toEqual([]);
  });

  it("repeat reads after a server error", async () => {
    let n = 0;
    const calls = fakeFic({ "GET /c/7/entities/clients": () => (++n === 1 ? new Response("{}", { status: 503 }) : { data: [] }) });
    expect((await call({ operation_id: "listClients", params: { company_id: 7 } })).isError).toBeFalsy();
    expect(calls).toHaveLength(2);
  });

  it("never repeat a write after a server error", async () => {
    const calls = fakeFic({ "POST /c/7/entities/clients": () => new Response("{}", { status: 503 }) });
    const res = await call({ operation_id: "createClient", params: { company_id: 7 }, body: { data: { name: "X" } } });
    expect(res.isError).toBe(true);
    expect(calls).toHaveLength(1);
  });
});

describe("search_entities", () => {
  it("sends the queries of every field at once and says when more results exist", async () => {
    let inFlight = 0;
    let peak = 0;
    fakeFic({
      "GET /c/7/entities/clients": async (c: FicCall) => {
        inFlight++;
        peak = Math.max(peak, inFlight);
        await new Promise((r) => setTimeout(r, 5));
        inFlight--;
        const q = c.query.get("q")!;
        return Response.json(q.startsWith("name") ? { data: [{ id: 1, name: "Rossi" }], current_page: 1, last_page: 3 } : { data: [], current_page: 1, last_page: 1 });
      },
    } as never);
    const res = await client.callTool({ name: "search_entities", arguments: { kind: "clients", term: "rossi", company_id: "7" } });
    expect(textOf(res)).toContain("Rossi");
    expect(textOf(res)).toContain("More results");
    expect(peak).toBe(3);
  });
});

describe("jq", () => {
  it("filters an answer: strings raw, other values as JSON, one per line", async () => {
    fakeFic({ "GET /c/7/entities/clients": () => ({ data: [{ id: 1, name: "Rossi" }, { id: 2, name: "Bianchi" }] }) });
    expect(textOf(await call({ operation_id: "listClients", params: { company_id: 7 }, jq: ".data[].name" }))).toBe("Rossi\nBianchi");
    expect(textOf(await call({ operation_id: "listClients", params: { company_id: 7 }, jq: "[.data[] | {id}]" }))).toBe('[{"id":1},{"id":2}]');
  });

  it("filters search results", async () => {
    fakeFic({ "GET /c/7/entities/clients": () => ({ data: [{ id: 1, name: "Rossi", email: "r@example.com" }] }) });
    const res = await client.callTool({ name: "search_entities", arguments: { kind: "clients", term: "rossi", company_id: "7", jq: ".[].email" } });
    expect(textOf(res)).toBe("r@example.com");
  });

  it("refuses a filter that does not compile before sending anything", async () => {
    const calls = fakeFic({ "POST /c/7/entities/clients": () => ({ data: { id: 5 } }) });
    const res = await call({ operation_id: "createClient", params: { company_id: 7 }, body: { data: { name: "X" } }, jq: ".data[" });
    expect(res.isError).toBe(true);
    expect(textOf(res)).toMatch(/jq/i);
    expect(calls).toHaveLength(0);
  });

  it("says a write succeeded when only the filter failed, with the answer", async () => {
    fakeFic({ "POST /c/7/entities/clients": () => ({ data: { id: 5 } }) });
    const res = await call({ operation_id: "createClient", params: { company_id: 7 }, body: { data: { name: "X" } }, jq: ".data | error(\"boom\")" });
    expect(res.isError).toBe(true);
    expect(textOf(res)).toContain("succeeded");
    expect(textOf(res)).toContain('"id":5');
  });

  it("never shows a company token, even when asked for it", async () => {
    fakeFic({ "GET /user/companies": () => ({ data: { companies: [{ id: 42, access_token: "SECRET-1" }] } }) });
    expect(textOf(await call({ operation_id: "listUserCompanies", jq: ".data.companies[0].access_token" }))).toBe("[redacted]");
  });
});
