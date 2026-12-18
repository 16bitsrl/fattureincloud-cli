// The API operations, from the CLI's compact description (generated from
// resources/openapi/fattureincloud.yaml by `go generate ./internal/openapi`).
import spec from "../../internal/openapi/spec.json";

export interface Param {
  name: string;
  in: "path" | "query";
  required?: boolean;
  description?: string;
  type?: string;
  enum?: string[];
  default?: string;
}

export interface Operation {
  id: string;
  method: string;
  path: string;
  summary?: string;
  description?: string;
  tags?: string[];
  params?: Param[];
  body?: { content_types: string[]; required?: boolean };
  response_types?: string[];
  scopes?: string[];
}

export const operations = spec.operations as Operation[];
export const specVersion: string = spec.version;

export function findOperation(id: string): Operation | undefined {
  const lower = id.toLowerCase();
  return operations.find((op) => op.id.toLowerCase() === lower);
}

// Deletes, and calls that send something that cannot be taken back
// (e-invoices to the SDI, emails to clients): they need confirm: true.
const sendingOperations = ["sendEInvoice", "scheduleEmail"];

export function isDangerous(op: Operation): boolean {
  return op.method === "DELETE" || sendingOperations.includes(op.id);
}

// Search by words: every word must appear in the id, path, tags, summary or
// description; matches in the id and summary rank first.
export function searchOperations(query: string, limit = 15): Operation[] {
  const words = query.toLowerCase().split(/[\s,]+/).filter(Boolean);
  if (words.length === 0) return operations.slice(0, limit);
  const scored: { op: Operation; score: number }[] = [];
  for (const op of operations) {
    const strong = `${op.id} ${op.summary ?? ""} ${(op.tags ?? []).join(" ")}`.toLowerCase();
    const all = `${strong} ${op.path} ${op.method} ${op.description ?? ""}`.toLowerCase();
    if (!words.every((w) => all.includes(w))) continue;
    scored.push({ op, score: words.filter((w) => strong.includes(w)).length });
  }
  return scored.sort((a, b) => b.score - a.score).slice(0, limit).map((s) => s.op);
}
