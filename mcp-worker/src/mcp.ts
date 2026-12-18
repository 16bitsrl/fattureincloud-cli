import { McpServer } from "@modelcontextprotocol/server";
import { z } from "zod";
import { callOperation, searchEntities, UserError, type Caller } from "./fic";
import { isDangerous, searchOperations, specVersion, type Operation } from "./spec";
import { applyFilter, checkFilter } from "./jq";
import { mcpPreamble, skillFiles } from "./skills";

const text = (t: string) => ({ content: [{ type: "text" as const, text: t }] });
const failure = (t: string) => ({ ...text(t), isError: true });

// Large answers are cut: the model can page with page/per_page or fields.
const maxChars = 60_000;
const clip = (s: string) => (s.length > maxChars ? s.slice(0, maxChars) + `\n… cut at ${maxChars} characters: ask for fewer fields or a smaller page.` : s);

function describe(op: Operation) {
  return {
    operation_id: op.id,
    method: op.method,
    path: op.path,
    summary: op.summary,
    description: op.description !== op.summary ? op.description : undefined,
    params: op.params?.map((p) => ({
      name: p.name,
      in: p.in,
      required: p.required || undefined,
      type: p.type,
      enum: p.enum,
      default: p.default,
      description: p.description,
    })),
    body: op.body ? op.body.content_types.join(", ") : undefined,
    scopes: op.scopes,
    needs_confirm: isDangerous(op) || undefined,
  };
}

const jqParam = z
  .string()
  .optional()
  .describe("jq filter applied to the answer to keep it small, e.g. '.data[] | {id, name}' or '[.data[].id]'. Strings come out raw, other values as compact JSON, one per line");

async function guard<T>(fn: () => Promise<T>) {
  try {
    return await fn();
  } catch (e) {
    if (e instanceof UserError) return failure(e.message);
    throw e;
  }
}

export function createServer(caller: Caller) {
  const server = new McpServer(
    { name: "fattureincloud", version: specVersion },
    { instructions: `${mcpPreamble}\n\nStart with the prompt "fattureincloud" or the resource fic://skill/SKILL.md for the full guide.` },
  );

  server.registerTool(
    "search_operations",
    {
      title: "Search Fatture in Cloud API operations",
      description:
        "Find Fatture in Cloud API operations (clients, suppliers, products, issued and received documents, e-invoices, taxes, cashbook, settings...) by words in English, e.g. 'list clients', 'issued document create', 'e-invoice send'. Returns operation ids, parameters and scopes for call_operation.",
      inputSchema: z.object({
        query: z.string().describe("Words to look for; empty lists the first operations"),
        limit: z.number().int().min(1).max(50).optional().describe("Maximum results, default 15"),
      }),
      annotations: { readOnlyHint: true },
    },
    async ({ query, limit }) => {
      const found = searchOperations(query, limit ?? 15);
      if (found.length === 0) return text(`No operation matches "${query}". Try fewer or more generic words.`);
      return text(JSON.stringify(found.map(describe), null, 1));
    },
  );

  server.registerTool(
    "call_operation",
    {
      title: "Call a Fatture in Cloud API operation",
      description:
        "Run one Fatture in Cloud API operation by operation_id (from search_operations). company_id is filled in when omitted. Deletes and sends (sendEInvoice to SDI, scheduleEmail) need confirm: true, set only after the user has explicitly confirmed. Bodies follow the API: {\"data\": {...}}.",
      inputSchema: z.object({
        operation_id: z.string().describe("e.g. listIssuedDocuments"),
        params: z.record(z.string(), z.union([z.string(), z.number(), z.boolean()])).optional().describe("Path and query parameters by API name, e.g. {\"type\": \"invoice\", \"per_page\": 20}"),
        body: z.any().optional().describe("JSON request body"),
        confirm: z.boolean().optional().describe("true only after the user explicitly confirmed a delete or a send"),
        jq: jqParam,
      }),
      annotations: { destructiveHint: true, openWorldHint: true },
    },
    async (input) =>
      guard(async () => {
        if (input.jq) await checkFilter(input.jq);
        const res = await callOperation(caller, input);
        if (!res.ok) return failure(clip(`Fatture in Cloud answered HTTP ${res.status}: ${res.text}`));
        if (!input.jq) return text(clip(res.text || `Done (HTTP ${res.status}).`));
        try {
          return text(clip(await applyFilter(res.text, input.jq)));
        } catch (e) {
          if (res.method === "GET" || !(e instanceof UserError)) throw e;
          return failure(clip(`The request succeeded (HTTP ${res.status}): do not send it again. Only the jq filter failed. ${e.message}\nAnswer: ${res.text}`));
        }
      }),
  );

  server.registerTool(
    "search_entities",
    {
      title: "Search clients, suppliers or products",
      description:
        "Search clients or suppliers by name, VAT number or tax code, or products by name or code, with plain text (no query syntax). Returns the matching records.",
      inputSchema: z.object({
        kind: z.enum(["clients", "suppliers", "products"]),
        term: z.string().min(1).describe("Part of the name, VAT number, tax code or product code"),
        company_id: z.string().optional(),
        jq: jqParam,
      }),
      annotations: { readOnlyHint: true },
    },
    async ({ kind, term, company_id, jq }) =>
      guard(async () => {
        if (jq) await checkFilter(jq);
        const { items, more } = await searchEntities(caller, kind, term, company_id);
        if (items.length === 0) return text(`No ${kind} found for "${term}". Try a shorter term.`);
        const out = jq ? await applyFilter(JSON.stringify(items), jq) : JSON.stringify(items, null, 1);
        return text(clip(out + (more ? `\nMore results may exist: use a longer term.` : "")));
      }),
  );

  for (const [file, content] of Object.entries(skillFiles)) {
    server.registerResource(
      file,
      `fic://skill/${file}`,
      { title: `Fatture in Cloud guide: ${file}`, mimeType: "text/markdown" },
      async (uri) => ({ contents: [{ uri: uri.href, mimeType: "text/markdown", text: content }] }),
    );
  }

  server.registerPrompt(
    "fattureincloud",
    {
      title: "Fatture in Cloud guide",
      description: "How to work with Fatture in Cloud through this server: documents, e-invoices, clients, scopes, common mistakes.",
    },
    async () => ({
      messages: [{ role: "user", content: { type: "text", text: `${mcpPreamble}\n\n${skillFiles["SKILL.md"]}` } }],
    }),
  );

  return server;
}
