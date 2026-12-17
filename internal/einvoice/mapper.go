package einvoice

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Directions.
const (
	Issued   = "issued"
	Received = "received"
)

// Summary describes a mapped document for the plan (1.x keys).
type Summary struct {
	File                           string   `json:"file"`
	Direction                      string   `json:"direction"`
	APIType                        string   `json:"api_type"`
	DocumentTypeCode               string   `json:"document_type_code"`
	Number                         string   `json:"number"`
	Date                           string   `json:"date"`
	Counterparty                   string   `json:"counterparty"`
	Total                          *float64 `json:"total"`
	Currency                       string   `json:"currency"`
	NeedsExchangeRate              bool     `json:"needs_exchange_rate"`
	SellerName                     *string  `json:"seller_name"`
	SellerVat                      *string  `json:"seller_vat"`
	SellerTaxCode                  *string  `json:"seller_tax_code"`
	BuyerName                      *string  `json:"buyer_name"`
	BuyerVat                       *string  `json:"buyer_vat"`
	BuyerTaxCode                   *string  `json:"buyer_tax_code"`
	Electronic                     bool     `json:"electronic"`
	SellerIsCompany                bool     `json:"seller_is_company"`
	BuyerIsCompany                 bool     `json:"buyer_is_company"`
	ExpectedDirection              *string  `json:"expected_direction"`
	MatchedEntityID                any      `json:"matched_entity_id"`
	MatchedEntityType              *string  `json:"matched_entity_type"`
	RecognizedVatRows              int      `json:"recognized_vat_rows"`
	TotalVatRows                   int      `json:"total_vat_rows"`
	RecognizedWithholdingTaxes     int      `json:"recognized_withholding_taxes"`
	RecognizedSocialSecurityBlocks int      `json:"recognized_social_security_blocks"`
	RecognizedAttachments          int      `json:"recognized_attachments"`
	RecognizedReferences           int      `json:"recognized_references"`
	RecognitionStatus              string   `json:"recognition_status"`
}

// Mapped is the result of Map.
type Mapped struct {
	// Payload is the create request body: {"data": {...}}.
	Payload  *OMap
	Summary  *Summary
	Warnings []string
}

// Data returns payload.data.
func (m *Mapped) Data() *OMap {
	v, _ := m.Payload.Get("data")
	d, _ := v.(*OMap)
	return d
}

// Map turns a parsed invoice into a create payload for direction (issued
// or received). vatTypes and paymentMethods are the company settings as
// decoded JSON objects; identity may be nil.
func Map(inv *Invoice, direction string, vatTypes, paymentMethods []map[string]any, identity *Identity) (*Mapped, error) {
	if identity == nil {
		identity = &Identity{}
	}
	warnings := append([]string{}, inv.Warnings...)
	apiType, err := mapDocumentType(inv.DocumentTypeCode, direction)
	if err != nil {
		return nil, err
	}
	entity := inv.Seller
	if direction == Issued && !identity.SupplierSelfInvoice {
		entity = inv.Buyer
	}
	if identity.SupplierSelfInvoice && identity.EntityMatch != nil && identity.EntityMatch.ID != nil {
		warnings = append(warnings, fmt.Sprintf("The seller matches supplier #%v: the self-invoice carries the seller's data from the XML instead of a link to it.", identity.EntityMatch.ID))
	}
	if entity == nil {
		entity = &Party{}
	}
	isElectronic := inv.TransmissionFormat == "FPR12" || inv.TransmissionFormat == "FPA12"

	var items []any
	recognized := 0
	for i, it := range inv.Items {
		price := effectivePrice(i+1, it, &warnings)
		vat := matchVatType(it.VatRate, it.VatNature, vatTypes)
		_, hasID := vat.Get("id")
		if hasID {
			recognized++
		}
		if it.VatNature != "" && !hasID {
			warnings = append(warnings, "A non-taxable VAT row was imported without an exact Fatture in Cloud VAT type match.")
		}
		items = append(items, filtered(
			"code", it.Code,
			"name", it.Name,
			"description", it.Description,
			"qty", it.Qty,
			"measure", it.Measure,
			"net_price", fv(price),
			"vat", vat,
			"ei_raw", it.Raw,
		))
	}
	if len(items) == 0 {
		return nil, &ParseError{Msg: "The XML does not contain any invoice lines."}
	}

	payments := mapPayments(inv.Payments, paymentMethods, inv.DocumentDate, inv.TotalAmount, &warnings)
	var num splitNumber
	if direction == Issued {
		num = splitIssuedNumber(inv.DocumentNumber)
	}
	base := taxableBase(inv)
	wh := mapWithholdings(inv, base)
	cassa := mapSocialSecurity(inv, base)
	var eiData any
	if direction == Issued && isElectronic {
		eiData = mapIssuedEInvoiceData(inv, paymentMethods)
	}
	if direction == Issued && num.Number == nil {
		warnings = append(warnings, "The invoice number could not be split into number and numeration; Fatture in Cloud will auto-assign the numeric part.")
	}
	if direction == Issued && num.YearFirst {
		numeration := ""
		if num.Numeration != nil {
			numeration = *num.Numeration
		}
		warnings = append(warnings, fmt.Sprintf("Invoice number '%s' looks year-first; it was split as number %d with numeration '%s'. Verify the document number after import.", inv.DocumentNumber, *num.Number, numeration))
	}

	var currency any
	if inv.Currency != "EUR" {
		currency = NewOMap().Set("id", inv.Currency).Set("exchange_rate", "1")
	}
	issued := direction == Issued
	onlyIf := func(cond bool, key string, m *OMap) any {
		if !cond {
			return nil
		}
		v, _ := m.Get(key)
		return v
	}
	var eInvoice any
	if issued {
		eInvoice = isElectronic
	}
	var subject any
	if len(inv.Causals) > 0 {
		subject = inv.Causals[0]
	}
	var notes any
	if len(inv.Causals) > 0 {
		notes = strings.Join(inv.Causals, "\n")
	}
	doc := filtered(
		"type", apiType,
		"entity", mapEntity(entity, inv, direction, identity),
		"date", inv.DocumentDate,
		"currency", currency,
		"subject", subject,
		"notes", notes,
		"items_list", items,
		"payments_list", payments,
		"ei_raw", inv.Raw,
		"stamp_duty", fv(inv.StampDuty),
		"e_invoice", eInvoice,
		"ei_data", eiData,
		"withholding_tax", onlyIf(issued, "withholding_tax", wh),
		"withholding_tax_taxable", onlyIf(issued, "withholding_tax_taxable", wh),
		"other_withholding_tax", onlyIf(issued, "other_withholding_tax", wh),
		"ei_withholding_tax_causal", onlyIf(issued, "ei_withholding_tax_causal", wh),
		"ei_other_withholding_tax_type", onlyIf(issued, "ei_other_withholding_tax_type", wh),
		"ei_other_withholding_tax_causal", onlyIf(issued, "ei_other_withholding_tax_causal", wh),
		"amount_withholding_tax", onlyIf(!issued, "amount_withholding_tax", wh),
		"amount_other_withholding_tax", onlyIf(!issued, "amount_other_withholding_tax", wh),
		"cassa", onlyIf(issued, "cassa", cassa),
		"cassa_taxable", onlyIf(issued, "cassa_taxable", cassa),
		"ei_cassa_type", onlyIf(issued, "ei_cassa_type", cassa),
	)
	if issued {
		if num.Number != nil {
			doc.Set("number", *num.Number)
		}
		if num.Numeration != nil {
			doc.Set("numeration", *num.Numeration)
		}
	} else {
		doc.Set("invoice_number", inv.DocumentNumber)
	}

	sum := &Summary{
		File:                           inv.FileName,
		Direction:                      direction,
		APIType:                        apiType,
		DocumentTypeCode:               inv.DocumentTypeCode,
		Number:                         inv.DocumentNumber,
		Date:                           inv.DocumentDate,
		Counterparty:                   entity.Name,
		Total:                          inv.TotalAmount,
		Currency:                       inv.Currency,
		NeedsExchangeRate:              inv.Currency != "EUR",
		Electronic:                     isElectronic,
		SellerIsCompany:                identity.SellerCompanyMatch.Matched,
		BuyerIsCompany:                 identity.BuyerCompanyMatch.Matched,
		RecognizedVatRows:              recognized,
		TotalVatRows:                   len(inv.Items),
		RecognizedWithholdingTaxes:     len(inv.WithholdingTaxes),
		RecognizedSocialSecurityBlocks: len(inv.SocialSecurity),
		RecognizedAttachments:          len(inv.Attachments),
		RecognizedReferences:           inv.References.Count(),
		RecognitionStatus:              recognitionStatus(identity, recognized, len(inv.Items)),
	}
	if inv.Seller != nil {
		sum.SellerName, sum.SellerVat, sum.SellerTaxCode = &inv.Seller.Name, &inv.Seller.VatNumber, &inv.Seller.TaxCode
	}
	if inv.Buyer != nil {
		sum.BuyerName, sum.BuyerVat, sum.BuyerTaxCode = &inv.Buyer.Name, &inv.Buyer.VatNumber, &inv.Buyer.TaxCode
	}
	if identity.ExpectedDirection != "" {
		d := identity.ExpectedDirection
		sum.ExpectedDirection = &d
	}
	if identity.EntityMatch != nil {
		sum.MatchedEntityID = identity.EntityMatch.ID
		t := "supplier"
		if issued && !identity.SupplierSelfInvoice {
			t = "client"
		}
		sum.MatchedEntityType = &t
	}

	return &Mapped{
		Payload:  NewOMap().Set("data", doc),
		Summary:  sum,
		Warnings: uniqueNonEmpty(append(warnings, identity.Warnings...)),
	}, nil
}

// effectivePrice is the unit price to send for line n. When the XML line
// total is not quantity × unit price (ScontoMaggiorazione discounts or
// surcharges), the line total divided by the quantity is sent instead, with
// a warning, so the document total matches the XML.
func effectivePrice(n int, it Item, warnings *[]string) *float64 {
	if it.NetPrice == nil || it.LineTotal == nil || it.Qty == 0 {
		return it.NetPrice
	}
	// Equal at currency precision: less than half a cent apart.
	if math.Abs(*it.NetPrice*it.Qty-*it.LineTotal) < 0.005 {
		return it.NetPrice
	}
	price := phpRound(*it.LineTotal/it.Qty, 8)
	*warnings = append(*warnings, fmt.Sprintf("Line %d (%s) has a discount or surcharge: it is imported at the unit price %s (line total %s for quantity %s) instead of the XML unit price %s.",
		n, it.Name, phpFloatString(price), phpFloatString(*it.LineTotal), phpFloatString(it.Qty), phpFloatString(*it.NetPrice)))
	return &price
}

func uniqueNonEmpty(list []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, s := range list {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

var selfInvoiceTypes = map[string]bool{
	"TD16": true, "TD17": true, "TD18": true, "TD19": true, "TD20": true,
	"TD21": true, "TD22": true, "TD23": true, "TD28": true, "TD29": true,
}

func mapDocumentType(code, direction string) (string, error) {
	kind := ""
	switch code {
	case "TD04", "TD08":
		kind = "credit"
	case "TD01", "TD02", "TD03", "TD06", "TD24", "TD25", "TD27":
		kind = "invoice"
	default:
		if selfInvoiceTypes[code] {
			kind = "self"
		}
	}
	switch direction {
	case Issued:
		switch kind {
		case "credit":
			return "credit_note", nil
		case "self":
			return "self_supplier_invoice", nil
		case "invoice":
			return "invoice", nil
		}
		return "", &ParseError{Msg: "Unsupported TipoDocumento for issued import: " + code}
	case Received:
		switch kind {
		case "credit":
			return "passive_credit_note", nil
		case "self":
			return "self_invoice", nil
		case "invoice":
			return "expense", nil
		}
		return "", &ParseError{Msg: "Unsupported TipoDocumento for received import: " + code}
	}
	return "", &ParseError{Msg: "Unsupported import direction: " + direction}
}

func mapEntity(e *Party, inv *Invoice, direction string, id *Identity) *OMap {
	// A supplier on an issued self-invoice is sent with its data: whether
	// the API takes a supplier id there is not documented.
	if id.EntityMatch != nil && id.EntityMatch.ID != nil && !id.SupplierSelfInvoice {
		return NewOMap().Set("id", id.EntityMatch.ID)
	}
	dest := phpTrim(inv.DestinationCode)
	pec := phpTrim(inv.RecipientCertifiedEmail)
	var country any = e.CountryISO
	if e.CountryISO == "IT" {
		country = "Italia"
	}
	var certified, eInvoice, eiCode any
	// The XML recipient (code, PEC) is the buyer: on a self-invoice that is
	// the company itself, not the supplier.
	if direction == Issued && !id.SupplierSelfInvoice {
		if pec != "" {
			certified = pec
		}
		eInvoice = shouldEnableEntityEInvoice(inv)
		if c := normalizeDestinationCode(dest); c != nil {
			eiCode = *c
		}
	}
	return filtered(
		"name", e.Name,
		"type", e.Type,
		"first_name", e.FirstName,
		"last_name", e.LastName,
		"vat_number", e.VatNumber,
		"tax_code", e.TaxCode,
		"address_street", e.AddressStreet,
		"address_postal_code", e.AddressPostalCode,
		"address_city", e.AddressCity,
		"address_province", e.AddressProvince,
		"country_iso", e.CountryISO,
		"country", country,
		"email", e.Email,
		"phone", e.Phone,
		"certified_email", certified,
		"e_invoice", eInvoice,
		"ei_code", eiCode,
	)
}

func mapIssuedEInvoiceData(inv *Invoice, paymentMethods []map[string]any) *OMap {
	var first *Payment
	if len(inv.Payments) > 0 {
		first = &inv.Payments[0]
	}
	code := ""
	if first != nil {
		code = first.MethodCode
	}
	pm := matchPaymentMethod(code, paymentMethods)
	ref, refType := primaryReference(inv)

	// 1.x: the XML payment wins when present (even if empty), the matched
	// payment method fills in otherwise.
	var paymentMethod, bankIBAN any
	if first != nil {
		paymentMethod = first.MethodCode
		bankIBAN = first.IBAN
	} else {
		paymentMethod = pm["ei_payment_method"]
		bankIBAN = pm["bank_iban"]
	}
	var odNumber, odDate, cig, cup, origType any
	if ref != nil {
		origType, odNumber, odDate, cig, cup = refType, ref.IDDocument, ref.Date, ref.CIG, ref.CUP
	}
	return filtered(
		"original_document_type", origType,
		"od_number", odNumber,
		"od_date", odDate,
		"cig", cig,
		"cup", cup,
		"payment_method", paymentMethod,
		"bank_name", pm["bank_name"],
		"bank_iban", bankIBAN,
		"bank_beneficiary", pm["bank_beneficiary"],
		"invoice_number", inv.DocumentNumber,
		"invoice_date", inv.DocumentDate,
	)
}

func mapPayments(payments []Payment, methods []map[string]any, invoiceDate string, total *float64, warnings *[]string) []any {
	single := len(payments) == 1
	if total != nil && len(payments) > 0 {
		sum := 0.0
		for _, p := range payments {
			if p.Amount != nil {
				sum += *p.Amount
			}
		}
		// 1.x passed the total through a string parameter.
		docTotal := phpFloat(phpFloatString(*total))
		if math.Abs(sum-docTotal) > 0.01 {
			if single {
				*warnings = append(*warnings, fmt.Sprintf("Payment total from XML (%s) differs from document total (%s); payment amount omitted to let Fatture in Cloud auto-calculate.", phpFloatString(sum), phpFloatString(docTotal)))
			} else {
				*warnings = append(*warnings, fmt.Sprintf("Payment total from XML (%s) differs from document total (%s); XML installment amounts were kept, verify the payment schedule after import.", phpFloatString(sum), phpFloatString(docTotal)))
			}
		}
	}
	out := []any{}
	for _, p := range payments {
		pm := matchPaymentMethod(p.MethodCode, methods)
		due := p.DueDate
		if due == "" {
			due = invoiceDate
		}
		var amount any
		if !single {
			amount = fv(p.Amount)
		}
		out = append(out, filtered(
			"due_date", due,
			"amount", amount,
			"payment_account", pm["default_payment_account"],
			"payment_terms", NewOMap().Set("type", "standard"),
			"status", "not_paid",
			"ei_raw", p.Raw,
		))
	}
	return out
}

func mapWithholdings(inv *Invoice, base *float64) *OMap {
	r := NewOMap()
	for _, w := range inv.WithholdingTaxes {
		var taxable any
		if base != nil && *base > 0 && w.Rate != nil && *w.Rate > 0 && w.Amount != nil {
			taxable = phpRound((*w.Amount/(*base*(*w.Rate/100)))*100, 2)
		}
		if w.Type == "RT01" {
			r.Set("withholding_tax", fv(w.Rate))
			r.Set("withholding_tax_taxable", taxable)
			r.Set("ei_withholding_tax_causal", w.Causal)
			r.Set("amount_withholding_tax", fv(w.Amount))
			continue
		}
		r.Set("other_withholding_tax", fv(w.Rate))
		r.Set("ei_other_withholding_tax_type", w.Type)
		r.Set("ei_other_withholding_tax_causal", w.Causal)
		r.Set("amount_other_withholding_tax", fv(w.Amount))
	}
	out := NewOMap()
	for _, k := range r.Keys() {
		v, _ := r.Get(k)
		if !isEmpty(v) {
			out.Set(k, v)
		}
	}
	return out
}

func mapSocialSecurity(inv *Invoice, base *float64) *OMap {
	if len(inv.SocialSecurity) == 0 {
		return NewOMap()
	}
	c := inv.SocialSecurity[0]
	var taxable any
	if base != nil && *base > 0 && c.Amount != nil {
		taxable = phpRound((*c.Amount / *base)*100, 2)
	}
	return filtered(
		"cassa", fv(c.Rate),
		"cassa_taxable", taxable,
		"ei_cassa_type", c.Type,
	)
}

func matchPaymentMethod(code string, methods []map[string]any) map[string]any {
	for _, m := range methods {
		if s, ok := m["ei_payment_method"].(string); ok && s == code {
			return m
		}
	}
	for _, m := range methods {
		if b, ok := m["is_default"].(bool); ok && b {
			return m
		}
	}
	return map[string]any{}
}

func matchVatType(rate float64, nature string, vatTypes []map[string]any) *OMap {
	for _, vt := range vatTypes {
		if vatValue(vt) == rate && nature == "" {
			return mapVatType(vt)
		}
	}
	norm := normalizeNature(nature)
	for _, vt := range vatTypes {
		if vatValue(vt) != rate {
			continue
		}
		if norm != "" && normalizeNature(toString(vt["ei_type"])) == norm {
			return mapVatType(vt)
		}
	}
	var eiType any
	if nature != "" {
		eiType = nature
	}
	return filtered("value", rate, "ei_type", eiType)
}

func vatValue(vt map[string]any) float64 {
	v, ok := vt["value"]
	if !ok || v == nil {
		return -1
	}
	return toFloat(v)
}

func mapVatType(vt map[string]any) *OMap {
	return filtered(
		"id", vt["id"],
		"value", vt["value"],
		"description", vt["description"],
		"notes", vt["notes"],
		"ei_type", vt["ei_type"],
		"ei_description", vt["ei_description"],
	)
}

type splitNumber struct {
	Number     *int64
	Numeration *string
	YearFirst  bool
}

var (
	numberPattern = regexp.MustCompile(`^([^\d]*)(\d+)(.*)$`)
	yearPattern   = regexp.MustCompile(`^20\d{2}$`)
	digitPattern  = regexp.MustCompile(`\d`)
)

func splitIssuedNumber(number string) splitNumber {
	number = phpTrim(number)
	if number == "" {
		return splitNumber{}
	}
	m := numberPattern.FindStringSubmatch(number)
	if m == nil {
		return splitNumber{Numeration: &number}
	}
	prefix, digits, suffix := m[1], m[2], m[3]
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		n = math.MaxInt64
	}
	res := splitNumber{Number: &n}
	if numeration := phpTrim(prefix + suffix); numeration != "" {
		res.Numeration = &numeration
	}
	res.YearFirst = prefix == "" && yearPattern.MatchString(digits) && digitPattern.MatchString(suffix)
	return res
}

func normalizeNature(n string) string {
	n = strings.TrimLeft(n, "Nn")
	n = strings.NewReplacer(".", "", " ", "").Replace(n)
	return strings.ToUpper(n)
}

func shouldEnableEntityEInvoice(inv *Invoice) bool {
	if inv.RecipientCertifiedEmail != "" {
		return true
	}
	return normalizeDestinationCode(inv.DestinationCode) != nil
}

func normalizeDestinationCode(code string) *string {
	code = phpTrim(code)
	if code == "" || code == "0000000" {
		return nil
	}
	return &code
}

func taxableBase(inv *Invoice) *float64 {
	sum := 0.0
	for _, s := range inv.TaxSummary {
		if s.TaxableAmount != nil {
			sum += *s.TaxableAmount
		}
	}
	if sum > 0 {
		return &sum
	}
	return nil
}

func primaryReference(inv *Invoice) (*Reference, string) {
	if len(inv.References.Orders) > 0 {
		return &inv.References.Orders[0], "ordine"
	}
	if len(inv.References.Contracts) > 0 {
		return &inv.References.Contracts[0], "contratto"
	}
	if len(inv.References.Conventions) > 0 {
		return &inv.References.Conventions[0], "convenzione"
	}
	return nil, ""
}

func recognitionStatus(id *Identity, recognized, total int) string {
	company := id.SellerCompanyMatch.Matched || id.BuyerCompanyMatch.Matched
	entity := id.EntityMatch != nil && id.EntityMatch.ID != nil
	vat := total == 0 || recognized == total
	if company && entity && vat {
		return "complete"
	}
	if company || entity || vat {
		return "partial"
	}
	return "minimal"
}
