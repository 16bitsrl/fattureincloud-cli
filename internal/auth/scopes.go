package auth

import (
	"slices"
	"strings"
)

// scopeResources have a read (:r) and a full access (:a) scope.
var scopeResources = []string{
	"entity.clients", "entity.suppliers", "products",
	"issued_documents.invoices", "issued_documents.credit_notes", "issued_documents.receipts",
	"issued_documents.orders", "issued_documents.quotes", "issued_documents.proformas",
	"issued_documents.delivery_notes", "issued_documents.work_reports",
	"issued_documents.supplier_orders", "issued_documents.self_invoices",
	"received_documents", "receipts", "taxes", "archive", "cashbook", "settings",
	"calendar", "stock",
}

// readOnlyResources only have a read scope.
var readOnlyResources = []string{"situation", "emails"}

// DocumentTypeScopes maps an issued document `type` to its scope resource.
var DocumentTypeScopes = map[string]string{
	"invoice":               "issued_documents.invoices",
	"credit_note":           "issued_documents.credit_notes",
	"receipt":               "issued_documents.receipts",
	"order":                 "issued_documents.orders",
	"quote":                 "issued_documents.quotes",
	"proforma":              "issued_documents.proformas",
	"delivery_note":         "issued_documents.delivery_notes",
	"work_report":           "issued_documents.work_reports",
	"supplier_order":        "issued_documents.supplier_orders",
	"self_own_invoice":      "issued_documents.self_invoices",
	"self_supplier_invoice": "issued_documents.self_invoices",
}

// ReadOnlyScopes is what `fic auth login` asks for by default.
func ReadOnlyScopes() []string {
	var out []string
	for _, r := range scopeResources {
		out = append(out, r+":r")
	}
	for _, r := range readOnlyResources {
		out = append(out, r+":r")
	}
	return out
}

// FullScopes is full access to everything (--full).
func FullScopes() []string {
	var out []string
	for _, r := range scopeResources {
		out = append(out, r+":a")
	}
	for _, r := range readOnlyResources {
		out = append(out, r+":r")
	}
	return out
}

// AllScopes lists every scope fic can request.
func AllScopes() []string {
	return unique(append(ReadOnlyScopes(), FullScopes()...))
}

// IsKnownScope reports whether fic can request scope.
func IsKnownScope(scope string) bool { return slices.Contains(AllScopes(), scope) }

// MergeScopes merges lists, dropping a read scope when full access to the
// same resource is present (full access covers reading).
func MergeScopes(lists ...[]string) []string {
	var all []string
	for _, l := range lists {
		all = append(all, l...)
	}
	all = unique(all)
	out := all[:0:0]
	for _, s := range all {
		if strings.HasSuffix(s, ":r") && slices.Contains(all, strings.TrimSuffix(s, ":r")+":a") {
			continue
		}
		out = append(out, s)
	}
	return out
}

// IsGranted reports whether scope is covered by granted.
func IsGranted(scope string, granted []string) bool {
	return slices.Contains(granted, scope) ||
		(strings.HasSuffix(scope, ":r") && slices.Contains(granted, strings.TrimSuffix(scope, ":r")+":a"))
}

// RequiredScopes returns the scopes that can authorize an operation (any one
// is enough). specScopes are the scopes of the operation's
// OAuth2AuthenticationCodeFlow security requirement. When documentType is a
// known issued document type, only its scope applies.
func RequiredScopes(specScopes []string, documentType string) []string {
	scopes := withUnlistedIssuedDocumentScopes(specScopes)
	if res, ok := DocumentTypeScopes[documentType]; ok {
		var matching []string
		for _, s := range scopes {
			if strings.HasPrefix(s, res+":") {
				matching = append(matching, s)
			}
		}
		if len(matching) > 0 {
			return matching
		}
	}
	return scopes
}

// withUnlistedIssuedDocumentScopes: the spec security blocks of issued
// document operations list only some document types; add the other issued
// document scopes at the same access levels.
func withUnlistedIssuedDocumentScopes(scopes []string) []string {
	out := slices.Clone(scopes)
	var levels []string
	for _, s := range scopes {
		if strings.HasPrefix(s, "issued_documents.") {
			lvl := s[len(s)-1:]
			if !slices.Contains(levels, lvl) {
				levels = append(levels, lvl)
			}
		}
	}
	var resources []string
	for _, t := range []string{"invoice", "credit_note", "receipt", "order", "quote", "proforma", "delivery_note", "work_report", "supplier_order", "self_own_invoice"} {
		resources = append(resources, DocumentTypeScopes[t])
	}
	for _, lvl := range levels {
		for _, r := range resources {
			out = append(out, r+":"+lvl)
		}
	}
	return unique(out)
}

// MissingScopes returns the scopes to suggest when none of required is
// granted, or nil when the operation is allowed.
func MissingScopes(required, granted []string) []string {
	if len(required) == 0 {
		return nil
	}
	for _, s := range required {
		if IsGranted(s, granted) {
			return nil
		}
	}
	return required
}

func unique(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
