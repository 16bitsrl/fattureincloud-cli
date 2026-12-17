package einvoice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
)

func fixture(t *testing.T, name string) *Invoice {
	t.Helper()
	inv, err := ParseFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return inv
}

func jsonObjects(t *testing.T, s string) []map[string]any {
	t.Helper()
	var out []map[string]any
	if err := decodeJSON([]byte(s), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// roundTrip turns a mapped value into plain decoded JSON for assertions.
func roundTrip(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestParsesFiscalEdgeCasesFromRealWorldSamples(t *testing.T) {
	discount := fixture(t, "IT03297040366_00005.xml")
	reduced := fixture(t, "IT06363391001_00010.xml")
	nature := fixture(t, "IT06363391001_00018.xml")

	d := discount.Items[0].Discounts[0]
	if v, _ := d.Get("type"); v != "SC" {
		t.Errorf("discount type = %v", v)
	}
	if v, _ := d.Get("percentage"); v != 10.0 {
		t.Errorf("discount percentage = %v", v)
	}
	if *discount.TaxSummary[0].TaxableAmount != 9.0 || *discount.TaxSummary[0].TaxAmount != 1.98 {
		t.Errorf("tax summary = %+v", discount.TaxSummary[0])
	}
	if reduced.Items[0].VatRate != 10.0 || *reduced.TaxSummary[0].VatRate != 10.0 {
		t.Errorf("reduced vat: %v %v", reduced.Items[0].VatRate, *reduced.TaxSummary[0].VatRate)
	}
	if nature.Items[0].VatRate != 0 || nature.Items[0].VatNature != "N3.3" || nature.TaxSummary[0].VatNature != "N3.3" {
		t.Errorf("nature: %+v", nature.Items[0])
	}
}

func TestParsesReferencesAttachmentsAndFiscalBlocks(t *testing.T) {
	inv := fixture(t, "advanced-features.xml")
	if len(inv.Causals) != 2 {
		t.Errorf("causals = %v", inv.Causals)
	}
	o := inv.References.Orders[0]
	if o.IDDocument != "PO123" || o.CUP != "CUP456" || o.CIG != "CIG123" {
		t.Errorf("order = %+v", o)
	}
	if inv.References.Contracts[0].IDDocument != "CTR789" {
		t.Errorf("contract = %+v", inv.References.Contracts[0])
	}
	if inv.WithholdingTaxes[0].Type != "RT01" || inv.SocialSecurity[0].Type != "TC22" {
		t.Errorf("withholding/cassa = %+v %+v", inv.WithholdingTaxes, inv.SocialSecurity)
	}
	if *inv.StampDuty != 2.0 {
		t.Errorf("stamp duty = %v", *inv.StampDuty)
	}
	a := inv.Attachments[0]
	content, err := base64.StdEncoding.DecodeString(a.ContentBase64)
	if a.Name != "memo.txt" || err != nil || string(content) != "Hello FIC" {
		t.Errorf("attachment = %+v", a)
	}
}

func TestParsesSignedP7MFiles(t *testing.T) {
	plain := fixture(t, "basic-v2025.xml")
	for _, name := range []string{"basic-v2025.xml.p7m", "basic-v2025-base64.xml.p7m"} {
		inv := fixture(t, name)
		if inv.SourceFormat != "p7m" || inv.DocumentNumber != plain.DocumentNumber || inv.Buyer.Name != plain.Buyer.Name {
			t.Errorf("%s: %+v", name, inv)
		}
	}
	// BER with indefinite lengths and a chunked content (openssl cms -stream).
	ber := fixture(t, "advanced-features-ber.xml.p7m")
	if ber.DocumentNumber != "F-77/2026" || ber.Attachments[0].Name != "memo.txt" {
		t.Errorf("ber: %+v", ber)
	}
}

func TestRejectsBrokenFilesWithAClearMessage(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.xml")
	os.WriteFile(bad, []byte("<FatturaElettronica><oops"), 0o600)
	if _, err := ParseFile(bad); err == nil || !strings.Contains(err.Error(), "Unable to parse XML file") {
		t.Errorf("bad xml: %v", err)
	}
	nons := filepath.Join(dir, "nons.xml")
	os.WriteFile(nons, []byte("<FatturaElettronica/>"), 0o600)
	if _, err := ParseFile(nons); err == nil || !strings.Contains(err.Error(), "missing FatturaPA namespace") {
		t.Errorf("no namespace: %v", err)
	}
	p7m := filepath.Join(dir, "bad.xml.p7m")
	os.WriteFile(p7m, []byte("not signed"), 0o600)
	if _, err := ParseFile(p7m); err == nil || !strings.Contains(err.Error(), "Unable to extract XML from signed file") {
		t.Errorf("bad p7m: %v", err)
	}
}

func TestReadsLatin1Files(t *testing.T) {
	data, _ := os.ReadFile(filepath.Join("testdata", "basic-v2025.xml"))
	s := strings.Replace(string(data), `encoding="UTF-8"`, `encoding="ISO-8859-1"`, 1)
	s = strings.Replace(s, "Servizio professionale", "Servizio professionale \xe0", 1)
	inv, err := Parse([]byte(s))
	if err != nil || inv.Items[0].Name != "Servizio professionale à" {
		t.Fatalf("latin1: %v %+v", err, inv)
	}
}

var defaultMethods = `[{"id":9,"name":"Bonifico","ei_payment_method":"MP05","is_default":true,"default_payment_account":{"id":11,"name":"Banca"}}]`

func TestIssuedImportsAreElectronicByDefault(t *testing.T) {
	inv := fixture(t, "basic-v2025.xml")
	m, err := Map(inv, Issued, jsonObjects(t, `[{"id":7,"value":22,"description":"IVA 22%"}]`), jsonObjects(t, defaultMethods), nil)
	if err != nil {
		t.Fatal(err)
	}
	d := roundTrip(t, m.Data())
	ei := d["ei_data"].(map[string]any)
	ent := d["entity"].(map[string]any)
	if d["e_invoice"] != true || ei["payment_method"] != "MP05" || ent["e_invoice"] != true || !m.Summary.Electronic {
		t.Fatalf("data = %v", d)
	}
	// TD29 issued → self_supplier_invoice; "29/2025" → 29 + "/2025".
	if d["type"] != "self_supplier_invoice" || d["number"] != 29.0 || d["numeration"] != "/2025" {
		t.Errorf("type/number: %v %v %v", d["type"], d["number"], d["numeration"])
	}
	// A single payment leaves the amount to Fatture in Cloud.
	p := d["payments_list"].([]any)[0].(map[string]any)
	if _, ok := p["amount"]; ok || p["due_date"] != "2025-05-02" || p["status"] != "not_paid" {
		t.Errorf("payment = %v", p)
	}
	if ent["ei_code"] != "ABC1234" || ent["certified_email"] != "contabilita@example.com" || ent["country"] != "Italia" || ent["address_street"] != "Corso Italia, 99" {
		t.Errorf("entity = %v", ent)
	}
	item := d["items_list"].([]any)[0].(map[string]any)
	if item["vat"].(map[string]any)["id"] != 7.0 || item["ei_raw"].(map[string]any)["NumeroLinea"] != "1" {
		t.Errorf("item = %v", item)
	}
	if _, ok := d["ei_raw"].(map[string]any)["FatturaElettronicaBody"]; !ok {
		t.Errorf("ei_raw missing")
	}
}

func TestTracksVatRecognitionForDifferentSamples(t *testing.T) {
	methods := jsonObjects(t, `[{"id":9,"name":"Bonifico","ei_payment_method":"MP05","is_default":true}]`)
	nature, err := Map(fixture(t, "IT06363391001_00018.xml"), Issued, jsonObjects(t, `[{"id":21,"value":0,"description":"N3.3","ei_type":"N3.3"}]`), methods, nil)
	if err != nil {
		t.Fatal(err)
	}
	reduced, err := Map(fixture(t, "IT06363391001_00010.xml"), Issued, jsonObjects(t, `[{"id":10,"value":10,"description":"IVA 10%"}]`), methods, nil)
	if err != nil {
		t.Fatal(err)
	}
	if nature.Summary.RecognizedVatRows != 2 || nature.Summary.TotalVatRows != 2 || nature.Summary.RecognitionStatus != "partial" {
		t.Errorf("nature summary = %+v", nature.Summary)
	}
	if reduced.Summary.RecognizedVatRows != 2 || reduced.Summary.TotalVatRows != 2 {
		t.Errorf("reduced summary = %+v", reduced.Summary)
	}
}

func TestMapsStructuredEInvoiceFields(t *testing.T) {
	methods := jsonObjects(t, `[{"id":9,"name":"Bonifico","ei_payment_method":"MP05","is_default":true,"bank_name":"Banca Demo","bank_beneficiary":"16bit S.r.l.","default_payment_account":{"id":11,"name":"Banca"}}]`)
	m, err := Map(fixture(t, "advanced-features.xml"), Issued, jsonObjects(t, `[{"id":7,"value":22,"description":"IVA 22%"}]`), methods, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := roundTrip(t, m.Data())
	ei := d["ei_data"].(map[string]any)
	checks := map[string][2]any{
		"subject":                   {d["subject"], "Servizi professionali"},
		"original_document_type":    {ei["original_document_type"], "ordine"},
		"od_number":                 {ei["od_number"], "PO123"},
		"od_date":                   {ei["od_date"], "2026-03-01"},
		"cup":                       {ei["cup"], "CUP456"},
		"cig":                       {ei["cig"], "CIG123"},
		"bank_name":                 {ei["bank_name"], "Banca Demo"},
		"bank_iban":                 {ei["bank_iban"], "IT60X0542811101000000123456"},
		"withholding_tax":           {d["withholding_tax"], 20.0},
		"withholding_tax_taxable":   {d["withholding_tax_taxable"], 100.0},
		"ei_withholding_tax_causal": {d["ei_withholding_tax_causal"], "A"},
		"cassa":                     {d["cassa"], 4.0},
		"ei_cassa_type":             {d["ei_cassa_type"], "TC22"},
		"stamp_duty":                {d["stamp_duty"], 2.0},
		"number":                    {d["number"], 77.0},
		"numeration":                {d["numeration"], "F-/2026"},
	}
	for k, c := range checks {
		if !reflect.DeepEqual(c[0], c[1]) {
			t.Errorf("%s = %v, want %v", k, c[0], c[1])
		}
	}
	if !strings.Contains(d["notes"].(string), "Commessa procurement") {
		t.Errorf("notes = %v", d["notes"])
	}
	if m.Summary.RecognizedReferences != 2 || m.Summary.RecognizedAttachments != 1 {
		t.Errorf("summary = %+v", m.Summary)
	}
	if _, ok := d["amount_withholding_tax"]; ok {
		t.Errorf("received-only field on an issued document")
	}
}

func TestReceivedDocumentsUseSupplierFieldsAndInvoiceNumber(t *testing.T) {
	m, err := Map(fixture(t, "advanced-features.xml"), Received, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := roundTrip(t, m.Data())
	if d["type"] != "expense" || d["invoice_number"] != "F-77/2026" || d["amount_withholding_tax"] != 20.0 {
		t.Errorf("data = %v", d)
	}
	for _, k := range []string{"e_invoice", "ei_data", "number", "withholding_tax", "cassa"} {
		if _, ok := d[k]; ok {
			t.Errorf("%s set on a received document", k)
		}
	}
	ent := d["entity"].(map[string]any)
	if ent["name"] != "16bit S.r.l." || ent["e_invoice"] != nil {
		t.Errorf("entity = %v", ent)
	}
}

func TestSplitsIssuedNumbers(t *testing.T) {
	cases := []struct {
		in         string
		number     int64
		numeration string
		yearFirst  bool
	}{
		{"29/2025", 29, "/2025", false},
		{"FPR 12/26", 12, "FPR /26", false},
		{"2026/15", 2026, "/15", true},
		{"15", 15, "", false},
	}
	for _, c := range cases {
		s := splitIssuedNumber(c.in)
		num := ""
		if s.Numeration != nil {
			num = *s.Numeration
		}
		if s.Number == nil || *s.Number != c.number || num != c.numeration || s.YearFirst != c.yearFirst {
			t.Errorf("%q → %+v %q", c.in, s, num)
		}
	}
	if s := splitIssuedNumber("ABC"); s.Number != nil || *s.Numeration != "ABC" {
		t.Errorf("ABC → %+v", s)
	}
}

func TestWarnsWhenPaymentsDoNotAddUp(t *testing.T) {
	inv := fixture(t, "basic-v2025.xml")
	inv.Payments[0].Amount = fp(100)
	m, err := Map(inv, Issued, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "Payment total from XML (100) differs from document total (122); payment amount omitted to let Fatture in Cloud auto-calculate."
	if !reflect.DeepEqual(m.Warnings, []string{want}) {
		t.Errorf("warnings = %q", m.Warnings)
	}
}

func TestUnsupportedDocumentTypeIsAnError(t *testing.T) {
	inv := fixture(t, "basic-v2025.xml")
	inv.DocumentTypeCode = "TD99"
	if _, err := Map(inv, Issued, nil, nil, nil); err == nil || err.Error() != "Unsupported TipoDocumento for issued import: TD99" {
		t.Errorf("err = %v", err)
	}
}

func TestSimilarTextMatchesPHP(t *testing.T) {
	// Values computed with PHP's similar_text.
	cases := []struct {
		a, b string
		want float64
	}{
		{"World", "Word", 88.888888888889},
		{"16BIT", "16BIT", 100},
		{"YOURCOMPANY", "PUBLIC ADMINISTRATION", 12.5},
	}
	for _, c := range cases {
		if got := similarText(c.a, c.b); got-c.want > 1e-9 || c.want-got > 1e-9 {
			t.Errorf("similarText(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
	if got := normalizeName("Cliente Demo S.p.A."); got != "CLIENTE DEMO S P A" {
		t.Errorf("normalizeName = %q", got)
	}
	if got := normalizeName("16bit S.r.l"); got != "16BIT S R L" {
		t.Errorf("normalizeName = %q", got)
	}
	if got := normalizeName("Acme SRL"); got != "ACME" {
		t.Errorf("normalizeName = %q", got)
	}
}

// fakeAPI serves /user/companies and entity searches; it records queries.
func fakeAPI(t *testing.T, companies string, entities map[string]string) (*ficapi.Client, *[]string) {
	t.Helper()
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/user/companies" {
			w.Write([]byte(companies))
			return
		}
		queries = append(queries, r.URL.Path+"?"+r.URL.Query().Get("q"))
		if body, ok := entities[r.URL.Path]; ok {
			w.Write([]byte(body))
			return
		}
		w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(srv.Close)
	return &ficapi.Client{BaseURL: srv.URL, HTTP: srv.Client(), UserAgent: "test"}, &queries
}

func TestRecognizesWhenNeitherPartyIsTheCompany(t *testing.T) {
	api, queries := fakeAPI(t, `{"data":{"companies":[{"id":555,"name":"Another Company S.r.l.","vat_number":"IT99999999999","tax_code":"99999999999"}]}}`, nil)
	r := &Resolver{API: api}
	id, err := r.Resolve(context.Background(), 555, fixture(t, "CHE114993395IVA_00007.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if id.SellerCompanyMatch.Matched || id.BuyerCompanyMatch.Matched || id.Direction != "" || id.EntityMatch != nil {
		t.Errorf("identity = %+v", id)
	}
	if !strings.Contains(id.Warnings[0], "Neither CedentePrestatore nor CessionarioCommittente matches") {
		t.Errorf("warnings = %v", id.Warnings)
	}
	if len(*queries) != 0 {
		t.Errorf("searched entities without a direction: %v", *queries)
	}
}

func TestReusesAnExistingClientMatchingTheCounterparty(t *testing.T) {
	api, queries := fakeAPI(t,
		`{"data":{"companies":[{"id":123,"name":"YourCompany S.r.l.","vat_number":"IT06363391001","tax_code":"06363391001"}]}}`,
		map[string]string{"/c/123/entities/clients": `{"data":[{"id":321,"name":"Public Administration","vat_number":"IT06363391001","tax_code":"06363391001"}]}`})
	r := &Resolver{API: api}
	inv := fixture(t, "IT06363391001_00001.xml")
	id, err := r.Resolve(context.Background(), 123, inv)
	if err != nil {
		t.Fatal(err)
	}
	m, err := Map(inv, id.Direction, jsonObjects(t, `[{"id":7,"value":22,"description":"IVA 22%"}]`), jsonObjects(t, defaultMethods), id)
	if err != nil {
		t.Fatal(err)
	}
	if !id.SellerCompanyMatch.Matched || toString(id.EntityMatch.ID) != "321" {
		t.Errorf("identity = %+v", id)
	}
	if got := roundTrip(t, m.Data())["entity"]; !reflect.DeepEqual(got, map[string]any{"id": 321.0}) {
		t.Errorf("entity = %v", got)
	}
	if !m.Summary.SellerIsCompany || toString(m.Summary.MatchedEntityID) != "321" || *m.Summary.MatchedEntityType != "client" {
		t.Errorf("summary = %+v", m.Summary)
	}
	// The exact VAT number match ends the search (1.x went on with the tax
	// code and the name tokens).
	want := []string{
		"/c/123/entities/clients?vat_number = 'IT06363391001'",
	}
	if !reflect.DeepEqual(*queries, want) {
		t.Errorf("queries = %q", *queries)
	}
}

func TestEscapesQuotesByDoublingThem(t *testing.T) {
	q := buildQueries(&Party{Name: "L'Oreal Italia", VatNumber: "IT1'2"})
	want := []string{"vat_number = 'IT1''2'", "name contains 'OREAL'", "name contains 'ITALIA'"}
	if !reflect.DeepEqual(q, want) {
		t.Errorf("queries = %q", q)
	}
}

// TestMappingMatchesThe1xImplementation compares every fixture, in both
// directions, with the payload, summary and warnings fic 1.x (PHP)
// produced. testdata/golden-map.json was generated by running the 1.x
// parser and mapper on the same files; the only deliberate change is the
// discounted line of IT03297040366_00005.xml, sent at its effective unit
// price 9 with a warning (1.x sent 10).
func TestMappingMatchesThe1xImplementation(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "golden-map.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden map[string]map[string]map[string]any
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatal(err)
	}
	vat := jsonObjects(t, `[{"id":7,"value":22,"description":"IVA 22%"},{"id":10,"value":10,"description":"IVA 10%"},{"id":21,"value":0,"description":"N3.3","ei_type":"N3.3"}]`)
	pm := jsonObjects(t, `[{"id":9,"name":"Bonifico","ei_payment_method":"MP05","is_default":true,"bank_name":"Banca Demo","default_payment_account":{"id":11,"name":"Banca"}}]`)
	for file, dirs := range golden {
		inv := fixture(t, file)
		for dir, want := range dirs {
			m, err := Map(inv, dir, vat, pm, nil)
			if msg, ok := want["error"]; ok {
				if err == nil || err.Error() != msg {
					t.Errorf("%s %s: err = %v, want %v", file, dir, err, msg)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s %s: %v", file, dir, err)
				continue
			}
			got := roundTrip(t, map[string]any{"payload": m.Payload, "summary": m.Summary, "warnings": m.Warnings})
			wantJSON := roundTrip(t, want)
			for _, k := range []string{"payload", "summary", "warnings"} {
				if !reflect.DeepEqual(got[k], wantJSON[k]) {
					gb, _ := json.MarshalIndent(got[k], "", " ")
					wb, _ := json.MarshalIndent(wantJSON[k], "", " ")
					t.Errorf("%s %s: %s differs\n got: %s\nwant: %s", file, dir, k, gb, wb)
				}
			}
		}
	}
}

func TestReadsWindows1252AndLatin9Files(t *testing.T) {
	data, _ := os.ReadFile(filepath.Join("testdata", "basic-v2025.xml"))
	cases := []struct{ encoding, raw, want string }{
		{"windows-1252", "l\x92azienda \x93100\x94 \x80 \x96 \xe0", "l\u2019azienda \u201c100\u201d € \u2013 à"},
		{"cp1252", "\x80\x8a\x9f", "€Š\u0178"},
		{"iso-8859-15", "\xa4 \xa6\xa8 \xbc\xbd\xbe \xe0", "€ Šš Œœ\u0178 à"},
	}
	for _, c := range cases {
		s := strings.Replace(string(data), `encoding="UTF-8"`, `encoding="`+c.encoding+`"`, 1)
		s = strings.Replace(s, "<Descrizione>Servizio professionale</Descrizione>", "<Descrizione>"+c.raw+"</Descrizione>", 1)
		inv, err := Parse([]byte(s))
		if err != nil || inv.Items[0].Name != c.want {
			t.Errorf("%s: %v %q, want %q", c.encoding, err, inv.Items[0].Name, c.want)
		}
	}
}

func TestFiscalIDsAreComparedUpperCaseAndWithoutTheCountryPrefix(t *testing.T) {
	if got := normalizeFiscal("rssmra80a01h501u"); got != "RSSMRA80A01H501U" {
		t.Errorf("normalizeFiscal = %q", got)
	}
	company := map[string]any{"id": 123, "name": "Another name", "vat_number": "01234567890", "tax_code": ""}
	if m := matchPartyToCompany(&Party{Name: "16bit S.r.l.", VatNumber: "IT01234567890"}, company); !m.Matched || m.MatchType != "vat_number" {
		t.Errorf("VAT without IT: %+v", m)
	}
	client := map[string]any{"id": 9, "name": "M. Rossi", "tax_code": "rssmra80a01h501u"}
	if score, reason := scoreEntityMatch(&Party{Name: "Mario Rossi", TaxCode: "RSSMRA80A01H501U"}, client); score != 100 || reason == nil || *reason != "tax_code" {
		t.Errorf("lower-case tax code: %d %v", score, reason)
	}
}

func TestAConflictingFiscalIDVetoesANameMatch(t *testing.T) {
	company := map[string]any{"id": 123, "name": "16bit S.r.l.", "vat_number": "IT01234567890", "tax_code": "01234567890"}
	if m := matchPartyToCompany(&Party{Name: "16bit S.r.l.", VatNumber: "IT55555555555"}, company); m.Matched {
		t.Errorf("another VAT number with our name matched: %+v", m)
	}
	if m := matchPartyToCompany(&Party{Name: "16bit S.r.l.", TaxCode: "55555555555"}, company); m.Matched {
		t.Errorf("another tax code with our name matched: %+v", m)
	}
	// Without an identifier on one side the name still decides.
	if m := matchPartyToCompany(&Party{Name: "16bit S.r.l."}, company); !m.Matched || m.MatchType != "name" {
		t.Errorf("name only: %+v", m)
	}
	client := map[string]any{"id": 9, "name": "Mario Rossi", "tax_code": "RSSMRA80A01H501U", "vat_number": ""}
	if score, _ := scoreEntityMatch(&Party{Name: "Maria Rossi", TaxCode: "RSSMRA85M41H501X"}, client); score >= 80 {
		t.Errorf("another tax code with a similar name scored %d", score)
	}
	supplier := map[string]any{"id": 9, "name": "Acme S.p.A.", "vat_number": "IT11111111111"}
	if score, _ := scoreEntityMatch(&Party{Name: "Acme S.p.A.", VatNumber: "IT22222222222"}, supplier); score >= 80 {
		t.Errorf("another VAT number with the same name scored %d", score)
	}
	if score, reason := scoreEntityMatch(&Party{Name: "Acme S.p.A."}, supplier); score != 100 || *reason != "name" {
		t.Errorf("name only: %d %v", score, reason)
	}
}

func TestLineDiscountsAreSentAsTheEffectiveUnitPrice(t *testing.T) {
	m, err := Map(fixture(t, "IT03297040366_00005.xml"), Issued, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	item := roundTrip(t, m.Data())["items_list"].([]any)[0].(map[string]any)
	if item["net_price"] != 9.0 {
		t.Errorf("net_price = %v, want 9 (10 with 10%% off)", item["net_price"])
	}
	want := "Line 1 (Mouse, Optical) has a discount or surcharge: it is imported at the unit price 9 (line total 9 for quantity 1) instead of the XML unit price 10."
	if !reflect.DeepEqual(m.Warnings, []string{want}) {
		t.Errorf("warnings = %q", m.Warnings)
	}

	// A surcharge on three units, and a line whose total agrees.
	inv := fixture(t, "basic-v2025.xml")
	inv.Items = append(inv.Items, inv.Items[0])
	inv.Items[0].Qty, inv.Items[0].NetPrice, inv.Items[0].LineTotal = 3, fp(10), fp(33)
	inv.Items[1].Qty, inv.Items[1].NetPrice, inv.Items[1].LineTotal = 3, fp(0.333333), fp(1)
	m, err = Map(inv, Issued, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	items := roundTrip(t, m.Data())["items_list"].([]any)
	if p := items[0].(map[string]any)["net_price"]; p != 11.0 {
		t.Errorf("surcharge net_price = %v", p)
	}
	if p := items[1].(map[string]any)["net_price"]; p != 0.333333 {
		t.Errorf("rounded line net_price = %v", p)
	}
	if len(m.Warnings) != 1 || !strings.HasPrefix(m.Warnings[0], "Line 1 ") {
		t.Errorf("warnings = %q", m.Warnings)
	}
}

// Final review A7: a one-cent discount was below the 0.01 threshold.
func TestAOneCentDiscountIsSentAsTheEffectiveUnitPrice(t *testing.T) {
	inv := fixture(t, "basic-v2025.xml")
	inv.Items[0].Qty, inv.Items[0].NetPrice, inv.Items[0].LineTotal = 1, fp(10), fp(9.99)
	m, err := Map(inv, Issued, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p := roundTrip(t, m.Data())["items_list"].([]any)[0].(map[string]any)["net_price"]; p != 9.99 {
		t.Errorf("net_price = %v, want 9.99", p)
	}
	if len(m.Warnings) == 0 || !strings.HasPrefix(m.Warnings[0], "Line 1 ") {
		t.Errorf("warnings = %q", m.Warnings)
	}
}

// Final review: an Italian VAT number matched a German one with the same
// digits, because the country prefix was dropped on both sides.
func TestVATNumbersOfDifferentCountriesNeverMatch(t *testing.T) {
	p := &Party{Name: "Acme", VatNumber: "IT09876543210"}
	for _, c := range []map[string]any{
		{"id": 1, "name": "Other", "vat_number": "DE09876543210"},
		{"id": 2, "name": "Other", "vat_number": "09876543210", "country_iso": "DE"},
	} {
		if match, conflict := matchFiscalIDs(p, c); match != "" || !conflict {
			t.Errorf("%v: match %q conflict %v", c, match, conflict)
		}
	}
	// A missing prefix on one side still matches, also when that side is
	// Italian.
	for _, c := range []map[string]any{
		{"id": 3, "name": "Other", "vat_number": "09876543210"},
		{"id": 4, "name": "Other", "vat_number": "09876543210", "country_iso": "IT"},
		{"id": 5, "name": "Other", "vat_number": "it 09876543210"},
	} {
		if match, _ := matchFiscalIDs(p, c); match != "vat_number" {
			t.Errorf("%v: match %q", c, match)
		}
	}
	if match, _ := matchFiscalIDs(&Party{VatNumber: "EL123456789"}, map[string]any{"vat_number": "123456789", "country_iso": "GR"}); match != "vat_number" {
		t.Errorf("Greek VAT: match %q", match)
	}
}

// Final review: a name-only match and an exact VAT match both scored 100 and
// the first one found won.
func TestAFiscalIDMatchRanksAboveANameMatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Query().Get("q"), "name") {
			w.Write([]byte(`{"data":[{"id":4,"name":"Acme Tools S.p.A."},{"id":9,"name":"Acme Tools Italia","vat_number":"IT11111111111"}]}`))
			return
		}
		w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(srv.Close)
	r := &Resolver{API: &ficapi.Client{BaseURL: srv.URL, HTTP: srv.Client(), UserAgent: "test"}}
	m, _, err := r.matchExistingEntity(context.Background(), 123, "suppliers", &Party{Name: "Acme Tools S.p.A.", VatNumber: "IT11111111111"})
	if err != nil {
		t.Fatal(err)
	}
	if m == nil || toString(m.ID) != "9" || *m.MatchType != "vat_number" {
		t.Errorf("match = %+v", m)
	}
}
