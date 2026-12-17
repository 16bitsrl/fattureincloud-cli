package einvoicecmd

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/einvoice"
)

// decodeNumbers decodes exactly one JSON document, keeping numbers as
// json.Number: anything after it is an error.
func decodeNumbers(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("unexpected data after the JSON answer")
	}
	return nil
}

func roundTo(f float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.Round(f*p) / p
}

// report is the --json output. schema_version, items and summary are the
// 2.x contract; company_id, dry_run, documents and results are the 1.x
// keys, kept unchanged.
type report struct {
	SchemaVersion int             `json:"schema_version"`
	CompanyID     int64           `json:"company_id"`
	DryRun        bool            `json:"dry_run"`
	Items         []reportItem    `json:"items"`
	Summary       map[string]int  `json:"summary"`
	Documents     []any           `json:"documents"`
	Results       *[]legacyResult `json:"results,omitempty"`
}

type matchedEntity struct {
	Type string `json:"type"`
	ID   any    `json:"id"`
}

type itemError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

type reportItem struct {
	File          string          `json:"file"`
	Path          string          `json:"path"`
	SourceFormat  string          `json:"source_format"`
	Direction     *string         `json:"direction"`
	DocumentType  *string         `json:"document_type"`
	TypeCode      *string         `json:"document_type_code"`
	Number        *string         `json:"number"`
	Date          *string         `json:"date"`
	Total         *string         `json:"total"`
	Currency      *string         `json:"currency"`
	Counterparty  *string         `json:"counterparty"`
	MatchedEntity *matchedEntity  `json:"matched_entity"`
	Attachment    *attachmentInfo `json:"attachment"`
	Outcome       string          `json:"outcome"`
	DocumentID    any             `json:"document_id"`
	Error         *itemError      `json:"error"`
	Warnings      []string        `json:"warnings"`
}

func strp(s string) *string { return &s }

func formatAmount(f *float64) *string {
	if f == nil {
		return nil
	}
	return strp(strconv.FormatFloat(*f, 'f', 2, 64))
}

func countOutcomes(plans []*plan) map[string]int {
	c := map[string]int{
		"total":             len(plans),
		OutcomePlanned:      0,
		OutcomeCompleted:    0,
		OutcomeFailed:       0,
		OutcomeSkipped:      0,
		OutcomeUnknown:      0,
		OutcomeNotAttempted: 0,
	}
	for _, p := range plans {
		c[p.Outcome]++
	}
	return c
}

func buildReport(o importOptions, plans []*plan, executed bool) *report {
	r := &report{
		SchemaVersion: ReportSchemaVersion,
		CompanyID:     o.CompanyID,
		DryRun:        o.DryRun,
		Items:         []reportItem{},
		Summary:       countOutcomes(plans),
		Documents:     []any{},
	}
	var results []legacyResult
	for _, p := range plans {
		r.Items = append(r.Items, itemFor(p))
		r.Documents = append(r.Documents, legacyPlan(p))
		if p.Result != nil {
			results = append(results, *p.Result)
		}
	}
	if executed && !o.DryRun {
		if results == nil {
			results = []legacyResult{}
		}
		r.Results = &results
	}
	return r
}

func itemFor(p *plan) reportItem {
	it := reportItem{
		File:       p.FileName,
		Path:       p.Path,
		Outcome:    p.Outcome,
		DocumentID: p.DocumentID,
		Warnings:   append([]string{}, p.Warnings...),
		Attachment: p.Attachment,
	}
	if p.Invoice != nil {
		inv := p.Invoice
		it.SourceFormat = inv.SourceFormat
		it.TypeCode = strp(inv.DocumentTypeCode)
		it.Number = strp(inv.DocumentNumber)
		it.Date = strp(inv.DocumentDate)
		it.Total = formatAmount(inv.TotalAmount)
		it.Currency = strp(inv.Currency)
	} else if strings.HasSuffix(strings.ToLower(p.Path), ".p7m") {
		it.SourceFormat = "p7m"
	} else {
		it.SourceFormat = "xml"
	}
	if p.Mapped != nil {
		s := p.Mapped.Summary
		it.Direction = strp(s.Direction)
		it.DocumentType = strp(s.APIType)
		it.Counterparty = strp(s.Counterparty)
		if s.MatchedEntityID != nil && s.MatchedEntityType != nil {
			it.MatchedEntity = &matchedEntity{Type: *s.MatchedEntityType, ID: s.MatchedEntityID}
		}
	}
	switch p.Status {
	case "invalid":
		it.Error = &itemError{Kind: "invalid_file", Message: p.Error}
	case "blocked":
		it.Error = &itemError{Kind: "not_our_company", Message: p.Blocked}
		if p.DuplicateOf != "" {
			it.Error.Kind = "duplicate"
		} else if p.ReviewNeeded {
			it.Error.Kind = "review_needed"
		}
	}
	if p.ErrKind != "" {
		it.Error = &itemError{Kind: p.ErrKind, Message: p.ErrMessage}
	}
	return it
}

// legacyPlan is the 1.x "documents" entry.
func legacyPlan(p *plan) any {
	if p.Status == "invalid" {
		return map[string]any{
			"status":    "invalid",
			"file":      p.Path,
			"file_name": p.FileName,
			"warnings":  []string{},
			"error":     p.Error,
		}
	}
	o := einvoice.NewOMap().
		Set("status", p.Status).
		Set("file", p.Path).
		Set("file_name", p.FileName)
	var direction any
	if p.Identity != nil && p.Identity.Direction != "" {
		direction = p.Identity.Direction
	}
	o.Set("direction", direction)
	o.Set("source_format", p.Invoice.SourceFormat)
	atts := []reportAttachment{}
	for _, a := range p.Invoice.Attachments {
		atts = append(atts, attachmentMetadata(a))
	}
	o.Set("attachments", atts)
	o.Set("warnings", append([]string{}, p.Warnings...))
	if p.Mapped != nil {
		o.Set("summary", p.Mapped.Summary)
		o.Set("payload", withoutAttachmentContent(p.Mapped.Payload))
	} else {
		o.Set("summary", []any{})
		o.Set("payload", []any{})
	}
	var blocked any
	if p.Blocked != "" {
		blocked = p.Blocked
	}
	o.Set("blocked_reason", blocked)
	return o
}

// reportAttachment is an embedded attachment in the report: its metadata,
// not its content (size and sha256 are null when it is not valid base64).
type reportAttachment struct {
	Name        string  `json:"name,omitempty"`
	Format      string  `json:"format,omitempty"`
	Description string  `json:"description,omitempty"`
	Algorithm   string  `json:"algorithm,omitempty"`
	Size        *int    `json:"size"`
	SHA256      *string `json:"sha256"`
}

func attachmentMetadata(a einvoice.Attachment) reportAttachment {
	r := reportAttachment{Name: a.Name, Format: a.Format, Description: a.Description, Algorithm: a.Algorithm}
	if content, err := decodeAttachment(a.ContentBase64); err == nil {
		n, sum := len(content), sha256.Sum256(content)
		r.Size, r.SHA256 = &n, strp(hex.EncodeToString(sum[:]))
	}
	return r
}

// withoutAttachmentContent returns the payload for the report: the same,
// with the attachments in ei_raw (FatturaElettronicaBody.Allegati.Attachment)
// replaced by "[omitted]". The payload itself is not changed.
func withoutAttachmentContent(payload *einvoice.OMap) *einvoice.OMap {
	data, ok := omapAt(payload, "data")
	if !ok {
		return payload
	}
	raw, ok := omapAt(data, "ei_raw")
	if !ok {
		return payload
	}
	body, ok := omapAt(raw, "FatturaElettronicaBody")
	if !ok {
		return payload
	}
	v, ok := body.Get("Allegati")
	if !ok {
		return payload
	}
	omit := func(a any) any {
		m, ok := a.(*einvoice.OMap)
		if !ok {
			return a
		}
		if _, has := m.Get("Attachment"); !has {
			return a
		}
		return copyOMap(m).Set("Attachment", "[omitted]")
	}
	var allegati any
	if list, isList := v.([]any); isList {
		out := make([]any, len(list))
		for i, a := range list {
			out[i] = omit(a)
		}
		allegati = out
	} else {
		allegati = omit(v)
	}
	body = copyOMap(body).Set("Allegati", allegati)
	raw = copyOMap(raw).Set("FatturaElettronicaBody", body)
	data = copyOMap(data).Set("ei_raw", raw)
	return copyOMap(payload).Set("data", data)
}

func omapAt(o *einvoice.OMap, key string) (*einvoice.OMap, bool) {
	v, ok := o.Get(key)
	if !ok {
		return nil, false
	}
	m, ok := v.(*einvoice.OMap)
	return m, ok
}

// copyOMap is a shallow copy that keeps the key order.
func copyOMap(o *einvoice.OMap) *einvoice.OMap {
	c := einvoice.NewOMap()
	for _, k := range o.Keys() {
		v, _ := o.Get(k)
		c.Set(k, v)
	}
	return c
}

// --- human output ------------------------------------------------------------

func renderPlans(a *app.App, w io.Writer, plans []*plan, toStdout bool) {
	if len(plans) == 1 {
		renderSinglePlan(w, plans[0])
		return
	}
	headers := []string{"File", "Status", "Type", "Our role", "Matched entity", "Recognition", "Number", "Date", "Counterparty", "Total", "Notes"}
	var rows [][]string
	for _, p := range plans {
		if p.Status == "invalid" {
			rows = append(rows, []string{p.FileName, "invalid", "", "", "", "", "", "", "", "", p.Error})
			continue
		}
		s := summaryOf(p)
		notes := strings.Join(p.Warnings, " | ")
		rows = append(rows, []string{
			p.FileName, p.Status, s.APIType, ourRole(p), matchedEntityLabel(s), recognizedParts(p, s),
			p.Invoice.DocumentNumber, p.Invoice.DocumentDate, counterparty(p), formatTotal(p.Invoice), notes,
		})
	}
	if toStdout {
		a.Table(headers, rows, 9)
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	upper := make([]string, len(headers))
	for i, h := range headers {
		upper[i] = strings.ToUpper(h)
	}
	fmt.Fprintln(tw, strings.Join(upper, "\t"))
	for _, r := range rows {
		for i := range r {
			r[i] = app.Sanitize(r[i])
		}
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	tw.Flush()
}

func summaryOf(p *plan) *einvoice.Summary {
	if p.Mapped != nil {
		return p.Mapped.Summary
	}
	return &einvoice.Summary{}
}

func ourRole(p *plan) string {
	if p.Identity == nil {
		return "none"
	}
	if p.Identity.SellerCompanyMatch.Matched {
		return "seller"
	}
	if p.Identity.BuyerCompanyMatch.Matched {
		return "buyer"
	}
	return "none"
}

func matchedEntityLabel(s *einvoice.Summary) string {
	if s.MatchedEntityID == nil {
		return "none"
	}
	t := "entity"
	if s.MatchedEntityType != nil {
		t = *s.MatchedEntityType
	}
	return fmt.Sprintf("%s#%v", t, s.MatchedEntityID)
}

func counterparty(p *plan) string {
	if p.Mapped != nil {
		return p.Mapped.Summary.Counterparty
	}
	return ""
}

func recognizedParts(p *plan, s *einvoice.Summary) string {
	if p.Mapped == nil {
		return "status=unknown"
	}
	parts := []string{
		"status=" + s.RecognitionStatus,
		fmt.Sprintf("vat=%d/%d", s.RecognizedVatRows, s.TotalVatRows),
		fmt.Sprintf("rit=%d", s.RecognizedWithholdingTaxes),
		fmt.Sprintf("cassa=%d", s.RecognizedSocialSecurityBlocks),
		fmt.Sprintf("rif=%d", s.RecognizedReferences),
		fmt.Sprintf("all=%d", s.RecognizedAttachments),
	}
	if s.ExpectedDirection != nil {
		parts = append(parts, "xml="+*s.ExpectedDirection)
	}
	return strings.Join(parts, ", ")
}

func formatTotal(inv *einvoice.Invoice) string {
	if inv == nil || inv.TotalAmount == nil {
		return "-"
	}
	return thousands(*inv.TotalAmount) + " " + inv.Currency
}

// thousands formats like PHP number_format($n, 2, '.', ',').
func thousands(f float64) string {
	s := strconv.FormatFloat(math.Abs(f), 'f', 2, 64)
	intPart, dec, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, c := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	out := b.String() + "." + dec
	if f < 0 && out != "0.00" {
		out = "-" + out
	}
	return out
}

func attachmentSummary(n int) string {
	switch {
	case n == 0:
		return "none"
	case n == 1:
		return "1 embedded attachment"
	}
	return fmt.Sprintf("%d embedded attachments (zip bundle)", n)
}

func renderSinglePlan(w io.Writer, p *plan) {
	line := func(format string, args ...any) { fmt.Fprintf(w, format+"\n", args...) }
	clean := app.Sanitize
	if p.Status == "invalid" {
		line("%s: %s", clean(p.FileName), clean(p.Error))
		return
	}
	inv := p.Invoice
	s := summaryOf(p)
	ready := p.Status == "ready"
	rule := strings.Repeat("─", 60)
	line("")
	line("XML import recap")
	line("%s", rule)
	line("")
	if ready {
		line("  Status:     READY")
		line("  Importable: yes")
	} else {
		line("  Status:     BLOCKED")
		line("  Importable: no")
	}
	line("")
	line("Document")
	line("  File:       %s", clean(p.FileName))
	line("  Type:       %s (%s)", s.APIType, clean(inv.DocumentTypeCode))
	line("  Number:     %s", clean(inv.DocumentNumber))
	line("  Date:       %s", clean(inv.DocumentDate))
	line("  Total:      %s", formatTotal(inv))
	line("")
	line("Parties")
	party := func(label string, pt *einvoice.Party, isCompany bool) {
		name := "unknown"
		if pt != nil && pt.Name != "" {
			name = clean(pt.Name)
		}
		mark := ""
		if isCompany {
			mark = " (your company)"
		}
		line("  %s%s%s", label, name, mark)
		if pt == nil {
			return
		}
		if pt.VatNumber != "" {
			line("              VAT %s", clean(pt.VatNumber))
		}
		if pt.TaxCode != "" && pt.TaxCode != pt.VatNumber {
			line("              CF  %s", clean(pt.TaxCode))
		}
	}
	sellerIs, buyerIs := false, false
	if p.Identity != nil {
		sellerIs, buyerIs = p.Identity.SellerCompanyMatch.Matched, p.Identity.BuyerCompanyMatch.Matched
	}
	party("Seller:     ", inv.Seller, sellerIs)
	party("Buyer:      ", inv.Buyer, buyerIs)
	line("")
	line("Matching")
	kind := "entity"
	if s.MatchedEntityType != nil {
		kind = *s.MatchedEntityType
	}
	line("  Matched %s: %s", kind, matchedEntityLabel(s))
	direction := "unknown"
	if p.Identity != nil && p.Identity.Direction != "" {
		direction = p.Identity.Direction
	}
	line("  Direction:  %s", direction)
	line("")
	status := s.RecognitionStatus
	if status == "" {
		status = "unknown"
	}
	line("Recognition (%s)", status)
	line("  VAT rows:        %d/%d", s.RecognizedVatRows, s.TotalVatRows)
	line("  Withholding:     %d", s.RecognizedWithholdingTaxes)
	line("  Cassa:           %d", s.RecognizedSocialSecurityBlocks)
	line("  References:      %d", s.RecognizedReferences)
	line("  Attachments:     %s", attachmentSummary(len(inv.Attachments)))
	if p.Blocked != "" || len(p.Warnings) > 0 {
		line("")
		line("Issues")
		if p.Blocked != "" {
			line("  * %s", p.Blocked)
		}
		for _, w := range p.Warnings {
			if w != p.Blocked {
				line("  * %s", clean(w))
			}
		}
	}
	line("")
	line("%s", rule)
}

func renderResults(a *app.App, ready []*plan) {
	var rows [][]string
	for _, p := range ready {
		status, id, msg := p.Outcome, "", ""
		switch p.Outcome {
		case OutcomeCompleted:
			status = "imported"
		case OutcomeNotAttempted:
			status = "not attempted"
			msg = "Interrupted before this file."
		}
		if p.DocumentID != nil {
			id = fmt.Sprint(p.DocumentID)
		}
		if p.Result != nil {
			msg = p.Result.Message
		}
		rows = append(rows, []string{p.FileName, status, id, msg})
	}
	a.Table([]string{"File", "Status", "ID", "Message"}, rows, 2)
}
