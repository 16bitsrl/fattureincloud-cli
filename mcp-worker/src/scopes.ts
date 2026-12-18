// Port of internal/auth/scopes.go (RequiredScopes, MissingScopes).

// Resources with a read (:r) and a full access (:a) scope, and read-only ones.
const scopeResources = [
  "entity.clients", "entity.suppliers", "products",
  "issued_documents.invoices", "issued_documents.credit_notes", "issued_documents.receipts",
  "issued_documents.orders", "issued_documents.quotes", "issued_documents.proformas",
  "issued_documents.delivery_notes", "issued_documents.work_reports",
  "issued_documents.supplier_orders", "issued_documents.self_invoices",
  "received_documents", "receipts", "taxes", "archive", "cashbook", "settings",
  "calendar", "stock",
];
const readOnlyResources = ["situation", "emails"];

// Full access to everything (`fic auth login --full`).
export function fullScopes(): string[] {
  return [...scopeResources.map((r) => `${r}:a`), ...readOnlyResources.map((r) => `${r}:r`)];
}

export const documentTypeScopes: Record<string, string> = {
  invoice: "issued_documents.invoices",
  credit_note: "issued_documents.credit_notes",
  receipt: "issued_documents.receipts",
  order: "issued_documents.orders",
  quote: "issued_documents.quotes",
  proforma: "issued_documents.proformas",
  delivery_note: "issued_documents.delivery_notes",
  work_report: "issued_documents.work_reports",
  supplier_order: "issued_documents.supplier_orders",
  self_own_invoice: "issued_documents.self_invoices",
  self_supplier_invoice: "issued_documents.self_invoices",
};

const issuedTypes = ["invoice", "credit_note", "receipt", "order", "quote", "proforma", "delivery_note", "work_report", "supplier_order", "self_own_invoice"];

export function isGranted(scope: string, granted: string[]): boolean {
  return granted.includes(scope) || (scope.endsWith(":r") && granted.includes(scope.slice(0, -2) + ":a"));
}

// The scopes that can authorize an operation (any one is enough). The spec
// lists only some issued document types: the others are added at the same
// access levels. A known document type narrows the list to its scope.
export function requiredScopes(specScopes: string[], documentType = ""): string[] {
  const levels = [...new Set(specScopes.filter((s) => s.startsWith("issued_documents.")).map((s) => s.slice(-1)))];
  const scopes = [...new Set([...specScopes, ...levels.flatMap((l) => issuedTypes.map((t) => `${documentTypeScopes[t]}:${l}`))])];
  const res = documentTypeScopes[documentType];
  if (res) {
    const matching = scopes.filter((s) => s.startsWith(res + ":"));
    if (matching.length > 0) return matching;
  }
  return scopes;
}

// The scopes to suggest when none of required is granted, or [] when allowed.
export function missingScopes(required: string[], granted: string[]): string[] {
  if (required.length === 0 || required.some((s) => isGranted(s, granted))) return [];
  return required;
}
