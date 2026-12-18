# MCP server for Fatture in Cloud (Cloudflare Worker)

A remote MCP server that lets Claude (claude.ai, desktop, mobile) use Fatture in Cloud. It is for one person and one Fatture in Cloud account.

- Tools: `search_operations` (finds API operations in `internal/openapi/spec.json`), `call_operation` (runs one by operation id), `search_entities` (clients, suppliers, products by plain text).
- `call_operation` fills in `company_id` when you can access one company only (counting the companies an accountant manages), and refuses deletes, `sendEInvoice` and `scheduleEmail` unless called with `confirm: true`.
- `call_operation` and `search_entities` take `jq`, a filter applied to the answer (the real jq, in WebAssembly), as `fic api --jq`: strings raw, other values as compact JSON. A filter that does not compile sends nothing; a write whose filter fails afterwards says it succeeded.
- As the CLI: company access tokens are shown as `[redacted]`, redirects are never followed, rate limits (429, 403 with `Retry-After`) are waited for up to 20 seconds, reads are repeated after network and server errors, writes never.
- Resources `fic://skill/...` and the prompt `fattureincloud`: the agent skill in `skills/fattureincloud`.
- `spec.json` and the skill are bundled from the repository at build time: run `go generate ./internal/openapi` or edit the skill, then redeploy.

## Authentication

- Claude → Worker: OAuth served by the Worker itself (`@cloudflare/workers-oauth-provider`), with dynamic client registration.
- Worker → Fatture in Cloud: on the consent page, the Worker starts a device code sign-in with the CLI's built-in OAuth app (public client, full access scopes); you approve it on Fatture in Cloud and the page continues by itself. Each grant keeps the Fatture in Cloud tokens of whoever approved it (encrypted by the OAuth library), and they are refreshed whenever the MCP client refreshes its token.
- No secrets. Anyone reaching the Worker can only connect their own Fatture in Cloud account.

## Develop

```bash
npm install
npm test                         # end-to-end: OAuth and device code flow, tools, fake Fatture in Cloud
npm run typecheck
npm run dev                      # http://localhost:8787/mcp
```

## Deploy

```bash
npx wrangler login
npx wrangler deploy        # creates OAUTH_KV on the first deploy, then keeps it
```

Then in claude.ai: Settings → Connectors → Add custom connector → `https://fic-mcp.<your-subdomain>.workers.dev/mcp`.
