import type { Client } from "@modelcontextprotocol/client";
import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { connect, fic, installFakeFic, resetFakeFic, signIn, textOf, type FicCall } from "./helpers";

let client: Client;
beforeAll(async () => {
  installFakeFic();
  client = await connect((await signIn()).access_token);
});
afterAll(() => vi.restoreAllMocks());
beforeEach(() => {
  fic.calls = [];
  fic.routes = {};
});

function fakeFic(routes: Record<string, (call: FicCall) => unknown>) {
  fic.routes = routes;
  return fic.calls;
}

const companies = { "GET /user/companies": () => ({ data: { companies: [{ id: 42, name: "Acme" }] } }) };

describe("search_operations", () => {
  it("finds operations by words, with their parameters", async () => {
    const out = JSON.parse(textOf(await client.callTool({ name: "search_operations", arguments: { query: "list clients" } })));
    expect(out[0].operation_id).toBe("listClients");
    expect(out[0].params.map((p: { name: string }) => p.name)).toContain("per_page");
  });

  it("marks deletes and sends as needing confirmation", async () => {
    const out = JSON.parse(textOf(await client.callTool({ name: "search_operations", arguments: { query: "send e-invoice" } })));
    expect(out.find((o: { operation_id: string }) => o.operation_id === "sendEInvoice").needs_confirm).toBe(true);
  });
});

describe("call_operation", () => {
  it("calls the API with the token, filling in the only company", async () => {
    const calls = fakeFic({ ...companies, "GET /c/42/entities/clients": () => ({ data: [{ id: 1, name: "Rossi" }] }) });
    const res = await client.callTool({ name: "call_operation", arguments: { operation_id: "listClients", params: { per_page: 20 } } });
    expect(res.isError).toBeFalsy();
    expect(textOf(res)).toContain("Rossi");
    const call = calls.at(-1)!;
    expect(call.auth).toBe(`Bearer access-${fic.tokenCount}`);
    expect(call.query.get("per_page")).toBe("20");
  });

  it("sends the JSON body", async () => {
    const calls = fakeFic({ "POST /c/7/issued_documents": (c) => ({ data: { id: 99, echo: c.body } }) });
    const body = { data: { type: "invoice", entity: { id: 1 } } };
    const res = await client.callTool({
      name: "call_operation",
      arguments: { operation_id: "createIssuedDocument", params: { company_id: 7 }, body },
    });
    expect(res.isError).toBeFalsy();
    expect(calls.at(-1)!.body).toEqual(body);
  });

  it("needs confirm: true to delete, and sends nothing without it", async () => {
    const calls = fakeFic({ "DELETE /c/7/entities/clients/5": () => ({}) });
    const refused = await client.callTool({
      name: "call_operation",
      arguments: { operation_id: "deleteClient", params: { company_id: 7, client_id: 5 } },
    });
    expect(refused.isError).toBe(true);
    expect(textOf(refused)).toContain("confirm: true");
    expect(calls).toHaveLength(0);

    const done = await client.callTool({
      name: "call_operation",
      arguments: { operation_id: "deleteClient", params: { company_id: 7, client_id: 5 }, confirm: true },
    });
    expect(done.isError).toBeFalsy();
    expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual(["DELETE /c/7/entities/clients/5"]);
  });

  it("needs confirm: true to send an e-invoice", async () => {
    const calls = fakeFic({});
    const res = await client.callTool({
      name: "call_operation",
      arguments: { operation_id: "sendEInvoice", params: { company_id: 7, document_id: 3 }, body: { data: {} } },
    });
    expect(res.isError).toBe(true);
    expect(calls).toHaveLength(0);
  });

  it("explains unknown operations and parameters", async () => {
    fakeFic({});
    const unknownOp = await client.callTool({ name: "call_operation", arguments: { operation_id: "nope" } });
    expect(textOf(unknownOp)).toContain("search_operations");
    const unknownParam = await client.callTool({ name: "call_operation", arguments: { operation_id: "listClients", params: { bogus: 1 } } });
    expect(textOf(unknownParam)).toContain("bogus");
  });

  it("reports the API errors", async () => {
    fakeFic({});
    const res = await client.callTool({ name: "call_operation", arguments: { operation_id: "getClient", params: { company_id: 7, client_id: 1 } } });
    expect(res.isError).toBe(true);
    expect(textOf(res)).toContain("HTTP 404");
  });
});

describe("search_entities", () => {
  it("searches by every field and merges the results by id", async () => {
    const calls = fakeFic({
      ...companies,
      "GET /c/42/entities/clients": (c) =>
        c.query.get("q")!.startsWith("name") ? { data: [{ id: 1, name: "O'Brien" }] } : { data: [{ id: 1, name: "O'Brien" }, { id: 2, name: "Other" }] },
    });
    const res = await client.callTool({ name: "search_entities", arguments: { kind: "clients", term: "O'B" } });
    expect(JSON.parse(textOf(res)).map((c: { id: number }) => c.id)).toEqual([1, 2]);
    const queries = calls.filter((c) => c.path.endsWith("/clients")).map((c) => c.query.get("q"));
    expect(queries).toEqual(["name like '%O''B%'", "vat_number like '%O''B%'", "tax_code like '%O''B%'"]);
  });
});

describe("the guide", () => {
  it("serves the skill as resources", async () => {
    const { resources } = await client.listResources();
    expect(resources.map((r) => r.uri)).toContain("fic://skill/references/workflows.md");
    const read = await client.readResource({ uri: "fic://skill/SKILL.md" });
    expect((read.contents[0] as { text: string }).text).toContain("Fatture in Cloud");
  });

  it("serves the skill as a prompt, with how to use the tools", async () => {
    const prompt = await client.getPrompt({ name: "fattureincloud" });
    const text = (prompt.messages[0].content as { text: string }).text;
    expect(text).toContain("call_operation");
    expect(text).toContain("# fic: CLI for Fatture in Cloud");
  });
});
