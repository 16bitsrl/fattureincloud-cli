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
	Warnings          []string     `json:"warnings"`
	// SearchErrors lists failed searches for existing entities (1.x
	// ignored them silently).
	SearchErrors []string `json:"-"`
}

// Resolver recognizes the selected company and the counterparty. It keeps
// the company list between files.
type Resolver struct {
	API       Caller
	companies []map[string]any
	loaded    bool
}

// NotOurCompanyMessage explains why a file is blocked.
const NotOurCompanyMessage = "This XML does not belong to the selected company: neither CedentePrestatore nor CessionarioCommittente matches it."

// Companies loads (once) the companies the user can access, including the
// controlled ones.
func (r *Resolver) Companies(ctx context.Context) ([]map[string]any, error) {
	if r.loaded {
		return r.companies, nil
	}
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
	r.companies, r.loaded = out, true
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
	if id.Direction != "" {
		endpoint, counterparty := "suppliers", seller
		if id.Direction == Issued {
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
	pv, pt := normalizeFiscal(p.VatNumber), normalizeFiscal(p.TaxCode)
	cv, ct := normalizeFiscal(toString(company["vat_number"])), normalizeFiscal(toString(company["tax_code"]))
	if pv != "" && cv != "" && pv == cv {
		return CompanyMatch{Matched: true, MatchType: "vat_number"}
	}
	if pt != "" && ct != "" && pt == ct {
		return CompanyMatch{Matched: true, MatchType: "tax_code"}
	}
	sim := nameSimilarity(p.Name, toString(company["name"]))
	if sim >= 92 {
		return CompanyMatch{Matched: true, MatchType: "name", Similarity: fp(sim)}
	}
	return CompanyMatch{Matched: false, Similarity: fp(sim)}
}

// matchExistingEntity searches clients or suppliers by VAT number, tax code
// and name tokens and returns the best candidate scoring at least 80.
// Failed searches are returned as messages; only an interruption is an
// error.
func (r *Resolver) matchExistingEntity(ctx context.Context, companyID int64, endpoint string, p *Party) (*EntityMatch, []string, error) {
	var order []string
	byID := map[string]map[string]any{}
	var errs []string
	for _, q := range buildQueries(p) {
		query := url.Values{"q": {q}, "page": {"1"}, "per_page": {"100"}}
		resp, err := r.API.Call(ctx, &ficapi.Request{Method: http.MethodGet, Path: fmt.Sprintf("/c/%d/entities/%s", companyID, endpoint), Query: query})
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
		var body any
		if decodeJSON(resp.Body, &body) != nil {
			continue
		}
		list, _ := getPath(body, "data").([]any)
		for _, c := range list {
			m, ok := c.(map[string]any)
			if !ok || m["id"] == nil {
				continue
			}
			k := toString(m["id"])
			if _, seen := byID[k]; !seen {
				order = append(order, k)
			}
			byID[k] = m
		}
	}
	var best map[string]any
	bestScore := 0
	var bestReason *string
	for _, k := range order {
		c := byID[k]
		score, reason := scoreEntityMatch(p, c)
		if score > bestScore {
			best, bestScore, bestReason = c, score, reason
		}
	}
	if best == nil || bestScore < 80 {
		return nil, errs, nil
	}
	return &EntityMatch{ID: best["id"], Name: best["name"], Score: bestScore, MatchType: bestReason}, errs, nil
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
	pv, pt := normalizeFiscal(p.VatNumber), normalizeFiscal(p.TaxCode)
	cv, ct := normalizeFiscal(toString(c["vat_number"])), normalizeFiscal(toString(c["tax_code"]))
	if pv != "" && cv != "" && pv == cv {
		r := "vat_number"
		return 100, &r
	}
	if pt != "" && ct != "" && pt == ct {
		r := "tax_code"
		return 100, &r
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

// normalizeFiscal ports 1.x exactly: characters outside A-Z0-9 are removed
// before upper-casing, so lower-case letters are dropped.
func normalizeFiscal(v string) string {
	return asciiUpper(nonAlnumUpper.ReplaceAllString(v, ""))
}

// EscapeQueryValue escapes a value for the Fatture in Cloud query syntax:
// single quotes are doubled (a backslash is rejected by the API).
func EscapeQueryValue(v string) string { return strings.ReplaceAll(v, "'", "''") }
