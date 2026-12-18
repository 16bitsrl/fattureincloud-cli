import { describe, expect, it } from "vitest";
import { missingScopes, requiredScopes } from "../src/scopes";

describe("scopes (same rules as internal/auth/scopes.go)", () => {
  it("adds the issued document types the spec leaves out", () => {
    expect(requiredScopes(["issued_documents.invoices:a"])).toContain("issued_documents.work_reports:a");
  });
  it("narrows to the scope of a known document type", () => {
    expect(requiredScopes(["issued_documents.invoices:r", "issued_documents.quotes:r"], "quote")).toEqual(["issued_documents.quotes:r"]);
  });
  it("lets full access cover reading", () => {
    expect(missingScopes(["entity.clients:r"], ["entity.clients:a"])).toEqual([]);
    expect(missingScopes(["entity.clients:a"], ["entity.clients:r"])).toEqual(["entity.clients:a"]);
  });
});
