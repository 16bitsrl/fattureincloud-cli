// The agent skill of the CLI, read from skills/fattureincloud at build time.
import skill from "../../skills/fattureincloud/SKILL.md";
import apiBasics from "../../skills/fattureincloud/references/api-basics.md";
import faqs from "../../skills/fattureincloud/references/faqs-and-troubleshooting.md";
import workflows from "../../skills/fattureincloud/references/workflows.md";
import xmlImport from "../../skills/fattureincloud/references/xml-import.md";

export const skillFiles: Record<string, string> = {
  "SKILL.md": skill,
  "references/api-basics.md": apiBasics,
  "references/faqs-and-troubleshooting.md": faqs,
  "references/workflows.md": workflows,
  "references/xml-import.md": xmlImport,
};

// The skill is written for the fic CLI: this says how its commands map to
// the tools of this server.
export const mcpPreamble = `You are using Fatture in Cloud through an MCP server, not through the fic CLI. The guide below describes the CLI: translate it to the tools.
- \`fic api <command>\` = call_operation with the operationId (e.g. list-clients = listClients); flags become params by their API name (--per-page = per_page), the JSON body goes in body. company_id is filled in when omitted.
- \`fic api list\` / \`fic api <command> --help\` = search_operations.
- \`fic clients|suppliers|products search\` = search_entities.
- \`--yes\` for deletes and sends (e-invoices to SDI, emails) = confirm: true, only after the user has confirmed explicitly.
- Sign-in, config, upgrade, skill install and \`fic einvoice import\` (local XML files) do not apply here.
The other parts of the guide are available as resources (fic://skill/...).`;
