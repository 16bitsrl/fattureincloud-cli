package einvoice

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Party is the seller (CedentePrestatore) or the buyer
// (CessionarioCommittente).
type Party struct {
	Name              string `json:"name"`
	Type              string `json:"type"`
	FirstName         string `json:"first_name"`
	LastName          string `json:"last_name"`
	VatNumber         string `json:"vat_number"`
	TaxCode           string `json:"tax_code"`
	AddressStreet     string `json:"address_street"`
	AddressPostalCode string `json:"address_postal_code"`
	AddressCity       string `json:"address_city"`
	AddressProvince   string `json:"address_province"`
	CountryISO        string `json:"country_iso"`
	Email             string `json:"email"`
	Phone             string `json:"phone"`
}

// Item is one DettaglioLinee.
type Item struct {
	Code        string
	Name        string
	Description string
	Qty         float64
	Measure     string
	NetPrice    *float64
	LineTotal   *float64
	VatRate     float64
	VatNature   string
	Discounts   []*OMap
	Raw         any
}

// Payment is one DettaglioPagamento.
type Payment struct {
	MethodCode string
	DueDate    string
	Amount     *float64
	IBAN       string
	Raw        any
}

// TaxSummary is one DatiRiepilogo.
type TaxSummary struct {
	VatRate       *float64
	VatNature     string
	TaxableAmount *float64
	TaxAmount     *float64
	Reference     string
}

// Withholding is one DatiRitenuta.
type Withholding struct {
	Type   string
	Amount *float64
	Rate   *float64
	Causal string
}

// SocialSecurity is one DatiCassaPrevidenziale.
type SocialSecurity struct {
	Type      string
	Rate      *float64
	Amount    *float64
	VatRate   *float64
	VatNature string
}

// Reference is a DatiOrdineAcquisto, DatiContratto, DatiConvenzione,
// DatiRicezione or DatiFattureCollegate block.
type Reference struct {
	LineNumbers []string
	IDDocument  string
	Date        string
	CUP         string
	CIG         string
	Raw         any
}

// References groups the reference blocks by kind.
type References struct {
	Orders          []Reference
	Contracts       []Reference
	Conventions     []Reference
	Receipts        []Reference
	RelatedInvoices []Reference
}

// Count returns the number of reference blocks.
func (r References) Count() int {
	return len(r.Orders) + len(r.Contracts) + len(r.Conventions) + len(r.Receipts) + len(r.RelatedInvoices)
}

// Attachment is one Allegati block.
type Attachment struct {
	Name          string `json:"name,omitempty"`
	Format        string `json:"format,omitempty"`
	Description   string `json:"description,omitempty"`
	ContentBase64 string `json:"content_base64,omitempty"`
	Algorithm     string `json:"algorithm,omitempty"`
	Raw           any    `json:"raw,omitempty"`
}

// Invoice is a parsed FatturaPA document (first body only).
type Invoice struct {
	FileName                string
	Path                    string
	SourceFormat            string // xml | p7m
	Version                 string
	TransmissionFormat      string
	DestinationCode         string
	RecipientCertifiedEmail string
	DocumentTypeCode        string
	DocumentNumber          string
	DocumentDate            string
	Currency                string
	Causals                 []string
	TotalAmount             *float64
	StampDuty               *float64
	Seller                  *Party
	Buyer                   *Party
	Payments                []Payment
	Items                   []Item
	References              References
	Attachments             []Attachment
	TaxSummary              []TaxSummary
	WithholdingTaxes        []Withholding
	SocialSecurity          []SocialSecurity
	Raw                     *OMap
	Warnings                []string
}

// ParseError is a file that cannot be imported as it is.
type ParseError struct{ Msg string }

func (e *ParseError) Error() string { return e.Msg }

func parseErrorf(format string, args ...any) error {
	return &ParseError{Msg: fmt.Sprintf(format, args...)}
}

// ParseFile reads a .xml or .p7m file.
func ParseFile(path string) (*Invoice, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, parseErrorf("XML file not found: %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, parseErrorf("Unable to read %s: %v", path, err)
	}
	isP7M := strings.HasSuffix(strings.ToLower(path), ".p7m")
	if isP7M {
		data, err = unwrapSigned(data)
		if err != nil {
			return nil, parseErrorf("Unable to extract XML from signed file: %s (%v)", path, err)
		}
	}
	inv, err := Parse(data)
	if err != nil {
		if _, ok := err.(*ParseError); ok && strings.HasPrefix(err.Error(), "Unable to parse XML") {
			return nil, parseErrorf("Unable to parse XML file: %s", path)
		}
		return nil, err
	}
	inv.FileName = filepath.Base(path)
	inv.Path = path
	inv.SourceFormat = "xml"
	if isP7M {
		inv.SourceFormat = "p7m"
	}
	return inv, nil
}

// unwrapSigned extracts the signed content, also from files signed more
// than once (a .p7m inside a .p7m).
func unwrapSigned(data []byte) ([]byte, error) {
	content, err := ExtractP7M(data)
	if err != nil {
		return nil, err
	}
	for i := 0; i < 4 && !looksLikeXML(content); i++ {
		inner, err := ExtractP7M(content)
		if err != nil {
			break
		}
		content = inner
	}
	return content, nil
}

func looksLikeXML(b []byte) bool {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	b = bytes.TrimSpace(b)
	return len(b) > 0 && b[0] == '<'
}

// Parse reads FatturaPA XML.
func Parse(data []byte) (*Invoice, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	root, err := parseXML(data)
	if err != nil {
		return nil, parseErrorf("Unable to parse XML: %v", err)
	}
	if root.Space == "" {
		return nil, parseErrorf("Unsupported XML: missing FatturaPA namespace.")
	}
	var header, body *node
	var bodies []*node
	if root.Name == "FatturaElettronica" {
		header = root.first("FatturaElettronicaHeader")
		bodies = root.all("FatturaElettronicaBody")
		if len(bodies) > 0 {
			body = bodies[0]
		}
	}
	if header == nil || body == nil {
		return nil, parseErrorf("Unsupported XML: missing invoice header or body.")
	}
	warnings := []string{}
	if len(bodies) > 1 {
		warnings = append(warnings, "Only the first FatturaElettronicaBody section is imported.")
	}
	currency := body.str("DatiGenerali", "DatiGeneraliDocumento", "Divisa")
	if currency == "" {
		currency = "EUR"
	}
	inv := &Invoice{
		Version:                 root.Attrs["versione"],
		TransmissionFormat:      header.str("DatiTrasmissione", "FormatoTrasmissione"),
		DestinationCode:         header.str("DatiTrasmissione", "CodiceDestinatario"),
		RecipientCertifiedEmail: header.str("DatiTrasmissione", "PECDestinatario"),
		DocumentTypeCode:        body.str("DatiGenerali", "DatiGeneraliDocumento", "TipoDocumento"),
		DocumentNumber:          body.str("DatiGenerali", "DatiGeneraliDocumento", "Numero"),
		DocumentDate:            body.str("DatiGenerali", "DatiGeneraliDocumento", "Data"),
		Currency:                currency,
		Causals:                 body.strs("DatiGenerali", "DatiGeneraliDocumento", "Causale"),
		TotalAmount:             body.dec("DatiGenerali", "DatiGeneraliDocumento", "ImportoTotaleDocumento"),
		StampDuty:               body.dec("DatiGenerali", "DatiGeneraliDocumento", "DatiBollo", "ImportoBollo"),
		Seller:                  parseParty(header.first("CedentePrestatore")),
		Buyer:                   parseParty(header.first("CessionarioCommittente")),
		Payments:                parsePayments(body),
		Items:                   parseItems(body),
		References:              parseReferences(body),
		Attachments:             parseAttachments(body),
		TaxSummary:              parseTaxSummary(body),
		WithholdingTaxes:        parseWithholdings(body),
		SocialSecurity:          parseSocialSecurity(body),
		Raw: NewOMap().
			Set("FatturaElettronicaHeader", header.toArray()).
			Set("FatturaElettronicaBody", body.toArray()),
		Warnings: warnings,
	}
	return inv, nil
}

func parseParty(p *node) *Party {
	if p == nil {
		return nil
	}
	name := p.str("DatiAnagrafici", "Anagrafica", "Denominazione")
	first := p.str("DatiAnagrafici", "Anagrafica", "Nome")
	last := p.str("DatiAnagrafici", "Anagrafica", "Cognome")
	if name == "" {
		name = phpTrim(first + " " + last)
	}
	var streetParts []string
	for _, s := range []string{p.str("Sede", "Indirizzo"), p.str("Sede", "NumeroCivico")} {
		if s != "" {
			streetParts = append(streetParts, s)
		}
	}
	typ := "person"
	if name != "" && first == "" && last == "" {
		typ = "company"
	}
	return &Party{
		Name:              name,
		Type:              typ,
		FirstName:         first,
		LastName:          last,
		VatNumber:         phpTrim(p.str("DatiAnagrafici", "IdFiscaleIVA", "IdPaese") + p.str("DatiAnagrafici", "IdFiscaleIVA", "IdCodice")),
		TaxCode:           p.str("DatiAnagrafici", "CodiceFiscale"),
		AddressStreet:     phpTrim(strings.Join(streetParts, ", ")),
		AddressPostalCode: p.str("Sede", "CAP"),
		AddressCity:       p.str("Sede", "Comune"),
		AddressProvince:   p.str("Sede", "Provincia"),
		CountryISO:        p.str("Sede", "Nazione"),
		Email:             p.str("Contatti", "Email"),
		Phone:             p.str("Contatti", "Telefono"),
	}
}

func parseItems(body *node) []Item {
	items := []Item{}
	for _, line := range body.all("DatiBeniServizi", "DettaglioLinee") {
		qty := 1.0
		if q := line.dec("Quantita"); q != nil && *q != 0 {
			qty = *q
		}
		unit := line.dec("PrezzoUnitario")
		total := line.dec("PrezzoTotale")
		if unit == nil && total != nil && qty > 0 {
			unit = fp(phpRound(*total/qty, 8))
		}
		code := ""
		if ca := line.first("CodiceArticolo"); ca != nil {
			code = ca.str("CodiceValore")
		}
		vat := 0.0
		if v := line.dec("AliquotaIVA"); v != nil {
			vat = *v
		}
		var discounts []*OMap
		for _, d := range line.all("ScontoMaggiorazione") {
			discounts = append(discounts, filtered(
				"type", d.str("Tipo"),
				"percentage", fv(d.dec("Percentuale")),
				"amount", fv(d.dec("Importo")),
			))
		}
		items = append(items, Item{
			Code:        code,
			Name:        line.str("Descrizione"),
			Description: line.str("Descrizione"),
			Qty:         qty,
			Measure:     line.str("UnitaMisura"),
			NetPrice:    unit,
			LineTotal:   total,
			VatRate:     vat,
			VatNature:   line.str("Natura"),
			Discounts:   discounts,
			Raw:         line.toArray(),
		})
	}
	return items
}

func parsePayments(body *node) []Payment {
	out := []Payment{}
	for _, p := range body.all("DatiPagamento", "DettaglioPagamento") {
		out = append(out, Payment{
			MethodCode: p.str("ModalitaPagamento"),
			DueDate:    p.str("DataScadenzaPagamento"),
			Amount:     p.dec("ImportoPagamento"),
			IBAN:       p.str("IBAN"),
			Raw:        p.toArray(),
		})
	}
	return out
}

func parseTaxSummary(body *node) []TaxSummary {
	var out []TaxSummary
	for _, s := range body.all("DatiBeniServizi", "DatiRiepilogo") {
		out = append(out, TaxSummary{
			VatRate:       s.dec("AliquotaIVA"),
			VatNature:     s.str("Natura"),
			TaxableAmount: s.dec("ImponibileImporto"),
			TaxAmount:     s.dec("Imposta"),
			Reference:     s.str("RiferimentoNormativo"),
		})
	}
	return out
}

func parseWithholdings(body *node) []Withholding {
	var out []Withholding
	for _, w := range body.all("DatiGenerali", "DatiGeneraliDocumento", "DatiRitenuta") {
		out = append(out, Withholding{
			Type:   w.str("TipoRitenuta"),
			Amount: w.dec("ImportoRitenuta"),
			Rate:   w.dec("AliquotaRitenuta"),
			Causal: w.str("CausalePagamento"),
		})
	}
	return out
}

func parseSocialSecurity(body *node) []SocialSecurity {
	var out []SocialSecurity
	for _, c := range body.all("DatiGenerali", "DatiGeneraliDocumento", "DatiCassaPrevidenziale") {
		out = append(out, SocialSecurity{
			Type:      c.str("TipoCassa"),
			Rate:      c.dec("AlCassa"),
			Amount:    c.dec("ImportoContributoCassa"),
			VatRate:   c.dec("AliquotaIVA"),
			VatNature: c.str("Natura"),
		})
	}
	return out
}

func parseReferences(body *node) References {
	blocks := func(name string) []Reference {
		var out []Reference
		for _, r := range body.all("DatiGenerali", name) {
			out = append(out, Reference{
				LineNumbers: r.strs("RiferimentoNumeroLinea"),
				IDDocument:  r.str("IdDocumento"),
				Date:        r.str("Data"),
				CUP:         r.str("CodiceCUP"),
				CIG:         r.str("CodiceCIG"),
				Raw:         r.toArray(),
			})
		}
		return out
	}
	return References{
		Orders:          blocks("DatiOrdineAcquisto"),
		Contracts:       blocks("DatiContratto"),
		Conventions:     blocks("DatiConvenzione"),
		Receipts:        blocks("DatiRicezione"),
		RelatedInvoices: blocks("DatiFattureCollegate"),
	}
}

func parseAttachments(body *node) []Attachment {
	var out []Attachment
	for _, a := range body.all("Allegati") {
		out = append(out, Attachment{
			Name:          a.str("NomeAttachment"),
			Format:        a.str("FormatoAttachment"),
			Description:   a.str("DescrizioneAttachment"),
			ContentBase64: a.str("Attachment"),
			Algorithm:     a.str("AlgoritmoCompressione"),
			Raw:           a.toArray(),
		})
	}
	return out
}
