package einvoice

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
)

// Caller is the part of the API client the resolver needs.
type Caller interface {
	Call(ctx context.Context, req *ficapi.Request) (*ficapi.Response, error)
}

// CompanyMatch says whether an XML party is the selected company.
type CompanyMatch struct {
	Matched    bool     `json:"matched"`
	MatchType  string   `json:"match_type,omitempty"`
	Similarity *float64 `json:"similarity,omitempty"`
}

// EntityMatch is an existing client or supplier recognized as the
// counterparty.
type EntityMatch struct {
	ID        any     `json:"id"`
	Name      any     `json:"name"`
	Score     int     `json:"score"`
	MatchType *string `json:"match_type"`
}

// Identity is the result of Resolve.
type Identity struct {
	Company            map[string]any `json:"company"`
	SellerCompanyMatch CompanyMatch   `json:"seller_company_match"`
	BuyerCompanyMatch  CompanyMatch   `json:"buyer_company_match"`
	// Direction is issued, received or "" when neither party is the company.
	Direction         string       `json:"direction"`
	ExpectedDirection string       `json:"expected_direction"`
	EntityMatch       *EntityMatch `json:"entity_match"`
	// SupplierSelfInvoice is an issued self-invoice (TD16-TD29) where the
	// company is the buyer: the counterparty is the seller, a supplier.
	SupplierSelfInvoice bool     `json:"-"`
	Warnings            []string `json:"warnings"`
	// SearchErrors lists failed searches for existing entities (1.x
	// ignored them silently).
	SearchErrors []string `json:"-"`
}

// Resolver recognizes the selected company and the counterparty. It keeps
// the company list and the results of client and supplier searches between
// files, so a folder of invoices from one counterparty searches once.
type Resolver struct {
	API          Caller
	companies    []map[string]any
	companiesErr error
	loaded       bool
	// searches holds the entities found per company, endpoint and query.
	searches map[string][]map[string]any
}

// NotOurCompanyMessage explains why a file is blocked.
const NotOurCompanyMessage = "This XML does not belong to the selected company: neither CedentePrestatore nor CessionarioCommittente matches it."

// Companies loads (once) the companies the user can access, including the
// controlled ones. A failed load is kept and returned on every call.
func (r *Resolver) Companies(ctx context.Context) ([]map[string]any, error) {
	if r.loaded {
		return r.companies, r.companiesErr
	}
	r.companies, r.companiesErr = r.loadCompanies(ctx)
	r.loaded = true
	return r.companies, r.companiesErr
}

func (r *Resolver) loadCompanies(ctx context.Context) ([]map[string]any, error) {
	resp, err := r.API.Call(ctx, &ficapi.Request{Method: http.MethodGet, Path: "/user/companies"})
	if err != nil {
		if e, ok := err.(*app.Error); ok && e.Kind == app.KindAPI {
			e.Message = "Unable to fetch the company list: " + e.Message
		}
		return nil, err
	}
	var body any
	if err := decodeJSON(resp.Body, &body); err != nil {
		return nil, &app.Error{Kind: app.KindAPI, Message: "Unable to fetch the company list: the API answered with something that is not JSON.", Err: err}
	}
	list, _ := getPath(body, "data", "companies").([]any)
	var out []map[string]any
	for _, c := range list {
		m, ok := c.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, m)
		if cc, ok := m["controlled_companies"].([]any); ok {
			for _, x := range cc {
				if xm, ok := x.(map[string]any); ok {
					out = append(out, xm)
				}
			}
		}
	}
	return out, nil
}

// Resolve compares the XML parties with the company, infers the direction
// and looks for an existing client or supplier.
func (r *Resolver) Resolve(ctx context.Context, companyID int64, inv *Invoice) (*Identity, error) {
	companies, err := r.Companies(ctx)
	if err != nil {
		return nil, err
	}
	cid := strconv.FormatInt(companyID, 10)
	company := map[string]any{"id": companyID, "name": nil, "vat_number": nil, "tax_code": nil}
	for _, c := range companies {
		if toString(c["id"]) == cid {
			company = c
			break
		}
	}
	seller, buyer := partyOrEmpty(inv.Seller), partyOrEmpty(inv.Buyer)
	id := &Identity{
		Company:            company,
		SellerCompanyMatch: matchPartyToCompany(seller, company),
		BuyerCompanyMatch:  matchPartyToCompany(buyer, company),
		Warnings:           []string{},
	}
	id.Direction = inferDirection(id.SellerCompanyMatch, id.BuyerCompanyMatch, inv.DocumentTypeCode, &id.Warnings)
	id.ExpectedDirection = id.Direction
	id.SupplierSelfInvoice = id.Direction == Issued && id.BuyerCompanyMatch.Matched && !id.SellerCompanyMatch.Matched
	if id.Direction != "" {
		endpoint, counterparty := "suppliers", seller
		if id.Direction == Issued && !id.SupplierSelfInvoice {
			endpoint, counterparty = "clients", buyer
		}
		m, errs, err := r.matchExistingEntity(ctx, companyID, endpoint, counterparty)
		if err != nil {
			return nil, err
		}
		id.EntityMatch, id.SearchErrors = m, errs
	}
	return id, nil
}

// CounterpartyIsSeller reports whether the counterparty is the seller (a
// supplier) rather than the buyer (a client).
func (id *Identity) CounterpartyIsSeller() bool {
	return id.Direction == Received || id.SupplierSelfInvoice
}

func partyOrEmpty(p *Party) *Party {
	if p == nil {
		return &Party{}
	}
	return p
}

func inferDirection(seller, buyer CompanyMatch, docType string, warnings *[]string) string {
	switch {
	case !seller.Matched && !buyer.Matched:
		*warnings = append(*warnings, "Neither CedentePrestatore nor CessionarioCommittente matches the selected company.")
		return ""
	case seller.Matched && !buyer.Matched:
		return Issued
	case buyer.Matched && !seller.Matched:
		if selfInvoiceTypes[docType] {
			return Issued
		}
		return Received
	}
	// Both match: default to issued.
	return Issued
}

func matchPartyToCompany(p *Party, company map[string]any) CompanyMatch {
	match, conflict := matchFiscalIDs(p, company)
	if match != "" {
		return CompanyMatch{Matched: true, MatchType: match}
	}
	sim := nameSimilarity(p.Name, toString(company["name"]))
	if sim >= 92 && !conflict {
		return CompanyMatch{Matched: true, MatchType: "name", Similarity: fp(sim)}
	}
	return CompanyMatch{Matched: false, Similarity: fp(sim)}
}

// matchExistingEntity searches clients or suppliers by VAT number, tax code
// and name tokens and returns the best candidate scoring at least 80. It
// stops at the first candidate whose VAT number or tax code matches exactly:
// later searches could not beat it. Failed searches are returned as
// messages; only an interruption is an error.
func (r *Resolver) matchExistingEntity(ctx context.Context, companyID int64, endpoint string, p *Party) (*EntityMatch, []string, error) {
	var order []string
	byID := map[string]map[string]any{}
	var errs []string
	for _, q := range buildQueries(p) {
		list, err := r.search(ctx, companyID, endpoint, q)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, err
			}
			if e, ok := err.(*app.Error); ok && (e.Kind == app.KindInterrupted || e.Kind == app.KindUnauthenticated) {
				return nil, nil, err
			}
			errs = append(errs, app.AsError(err).Message)
			continue
		}
		exact := false
		for _, m := range list {
			k := toString(m["id"])
			if _, seen := byID[k]; !seen {
				order = append(order, k)
			}
			byID[k] = m
			if score, reason := scoreEntityMatch(p, m); score == 100 && reason != nil && *reason != "name" {
				exact = true
			}
		}
		if exact {
			break
		}
	}
	// A matching VAT number or tax code beats any name, even an equal one.
	var best map[string]any
	bestScore, bestFiscal := 0, false
	var bestReason *string
	for _, k := range order {
		c := byID[k]
		score, reason := scoreEntityMatch(p, c)
		fiscal := reason != nil && *reason != "name"
		if (fiscal && !bestFiscal) || (fiscal == bestFiscal && score > bestScore) {
			best, bestScore, bestFiscal, bestReason = c, score, fiscal, reason
		}
	}
	if best == nil || bestScore < 80 {
		return nil, errs, nil
	}
	return &EntityMatch{ID: best["id"], Name: best["name"], Score: bestScore, MatchType: bestReason}, errs, nil
}

// search runs one client or supplier search, or returns the entities it
// found earlier in this run. Failed searches are not kept.
func (r *Resolver) search(ctx context.Context, companyID int64, endpoint, q string) ([]map[string]any, error) {
	key := fmt.Sprintf("%d|%s|%s", companyID, endpoint, q)
	if list, ok := r.searches[key]; ok {
		return list, nil
	}
	query := url.Values{"q": {q}, "page": {"1"}, "per_page": {"100"}}
	resp, err := r.API.Call(ctx, &ficapi.Request{Method: http.MethodGet, Path: fmt.Sprintf("/c/%d/entities/%s", companyID, endpoint), Query: query})
	if err != nil {
		return nil, err
	}
	var list []map[string]any
	var body any
	if decodeJSON(resp.Body, &body) == nil {
		items, _ := getPath(body, "data").([]any)
		for _, c := range items {
			if m, ok := c.(map[string]any); ok && m["id"] != nil {
				list = append(list, m)
			}
		}
	}
	if r.searches == nil {
		r.searches = map[string][]map[string]any{}
	}
	r.searches[key] = list
	return list, nil
}

func buildQueries(p *Party) []string {
	var qs []string
	if p.VatNumber != "" {
		qs = append(qs, "vat_number = '"+EscapeQueryValue(p.VatNumber)+"'")
	}
	if p.TaxCode != "" {
		qs = append(qs, "tax_code = '"+EscapeQueryValue(p.TaxCode)+"'")
	}
	for _, t := range significantNameTokens(p.Name) {
		qs = append(qs, "name contains '"+EscapeQueryValue(t)+"'")
	}
	return uniqueNonEmpty(qs)
}

func scoreEntityMatch(p *Party, c map[string]any) (int, *string) {
	match, conflict := matchFiscalIDs(p, c)
	if match != "" {
		return 100, &match
	}
	if conflict {
		// Another VAT number or tax code: a similar name is someone else.
		return 0, nil
	}
	sim := nameSimilarity(p.Name, toString(c["name"]))
	score := int(math.Round(sim))
	if sim >= 80 {
		r := "name"
		return score, &r
	}
	return score, nil
}

var (
	nonAlnumSpace = regexp.MustCompile(`(?i)[^a-z0-9 ]`)
	spaces        = regexp.MustCompile(`\s+`)
	legalForms    = regexp.MustCompile(`\b(SRL|S\.R\.L\.|SPA|S\.P\.A\.|SNC|S\.N\.C\.|SAS|S\.A\.S\.|SRLS|S\.R\.L\.S\.|PA)\b`)
	nonAlnumUpper = regexp.MustCompile(`[^A-Z0-9]+`)
)

func significantNameTokens(name string) []string {
	normalized := nonAlnumSpace.ReplaceAllString(normalizeName(name), " ")
	var out []string
	for _, t := range spaces.Split(phpTrim(normalized), -1) {
		if len(t) >= 4 {
			out = append(out, t)
		}
		if len(out) == 3 {
			break
		}
	}
	return out
}

func nameSimilarity(a, b string) float64 {
	a, b = normalizeName(a), normalizeName(b)
	if a == "" || b == "" {
		return 0
	}
	return similarText(a, b)
}

func normalizeName(v string) string {
	v = asciiUpper(v)
	v = legalForms.ReplaceAllString(v, " ")
	v = nonAlnumUpper.ReplaceAllString(v, " ")
	return phpTrim(spaces.ReplaceAllString(v, " "))
}

// matchFiscalIDs compares the VAT numbers and the tax codes of an XML party
// and a company, client or supplier. match is "vat_number" or "tax_code"
// when one is the same on both sides; conflict is true when an identifier
// present on both sides differs, which rules out a match by name.
func matchFiscalIDs(p *Party, c map[string]any) (match string, conflict bool) {
	pv, cv := normalizeFiscal(p.VatNumber), normalizeFiscal(toString(c["vat_number"]))
	pt, ct := normalizeFiscal(p.TaxCode), normalizeFiscal(toString(c["tax_code"]))
	switch {
	case pv != "" && cv != "" && sameVat(pv, cv, toString(c["country_iso"])):
		return "vat_number", false
	case pt != "" && pt == ct:
		return "tax_code", false
	}
	return "", (pv != "" && cv != "") || (pt != "" && ct != "")
}

// normalizeFiscal upper-cases an identifier and keeps only A-Z0-9 (1.x
// stripped before upper-casing, dropping lower-case letters).
func normalizeFiscal(v string) string {
	return nonAlnumUpper.ReplaceAllString(asciiUpper(v), "")
}

var countryPrefix = regexp.MustCompile(`^[A-Z]{2}`)

// sameVat compares two normalized VAT numbers. The XML always has the
// country prefix (IdPaese), the Fatture in Cloud registry often does not: a
// missing prefix is then the registry's country (registryCountry), when
// known, and is ignored otherwise. Two different countries never match.
func sameVat(xml, registry, registryCountry string) bool {
	cx, nx := splitVat(xml)
	cr, nr := splitVat(registry)
	if nx != nr {
		return false
	}
	if rc := normalizeFiscal(registryCountry); cr == "" && len(rc) == 2 {
		cr = vatCountry(rc)
	}
	return cx == "" || cr == "" || cx == cr
}

// splitVat splits a normalized VAT number into its country prefix (empty
// when it has none) and the rest.
func splitVat(v string) (country, number string) {
	if p := countryPrefix.FindString(v); p != "" {
		return vatCountry(p), v[len(p):]
	}
	return "", v
}

// vatCountry is the ISO code of a VAT prefix: Greece uses EL.
func vatCountry(prefix string) string {
	if prefix == "EL" {
		return "GR"
	}
	return prefix
}

// EscapeQueryValue escapes a value for the Fatture in Cloud query syntax:
// single quotes are doubled (a backslash is rejected by the API).
func EscapeQueryValue(v string) string { return strings.ReplaceAll(v, "'", "''") }
