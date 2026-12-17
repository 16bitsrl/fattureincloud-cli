package einvoicecmd

import (
	"archive/zip"
	"context"
	"encoding/base64"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/auth"
	"github.com/16bitsrl/fattureincloud-cli/internal/einvoice"
	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
)

// ReportSchemaVersion is the version of the --json report.
const ReportSchemaVersion = 1

// Outcomes of one file in the report.
const (
	OutcomePlanned      = "planned"
	OutcomeCompleted    = "completed"
	OutcomeFailed       = "failed"
	OutcomeSkipped      = "skipped"
	OutcomeUnknown      = "unknown"
	OutcomeNotAttempted = "not_attempted"
)

type importOptions struct {
	Path         string
	CompanyID    int64
	DryRun       bool
	Yes          bool
	ExchangeRate string
}

func importCmd(a *app.App) *cobra.Command {
	var o importOptions
	cmd := &cobra.Command{
		Use:   "import PATH",
		Short: "Import FatturaPA XML files (.xml or signed .p7m) as documents",
		Long: `Import one FatturaPA XML file, or every .xml and .p7m file in a folder
(recursively), by recreating each document in Fatture in Cloud. The XML
inside a signed .p7m file is imported; the signature is not verified.

The direction is detected from the XML: if your company is the seller the
document becomes an issued invoice or credit note, if it is the buyer a
received one. A self-invoice where your company is the buyer (TD16-TD19,
reverse charge) is issued, with the seller as counterparty. Existing
clients and suppliers are reused when their VAT number or tax code
matches, or their name when they have no different VAT number or tax
code. Embedded attachments are uploaded too (several are bundled into one
zip).

Every file is checked first and a plan is shown; nothing is created until
you confirm (--yes without a terminal). Use --dry-run to only see the plan.
A document found twice (a copy under another name, or an XML and its signed
.p7m) is imported once: the later file is skipped. Copies with the same
number, date and counterparty that disagree on the total, the currency or
the counterparty's tax code are all skipped for review.

With --json the result is a report on stdout (schema_version 1) with one
item per file and its outcome: planned, completed, failed, skipped (the
file cannot be imported, or repeats another file: error kind duplicate,
or disagrees with a copy: review_needed), unknown (the connection dropped
while creating it, or its answer could not be read: check before retrying)
or not_attempted (interrupted before it).
Embedded attachments appear in it as name, size and sha256, not their
content.

Exit codes: 0 done, 1 nothing could be imported or cancelled, 2 usage or
confirmation needed, 4 the outcome of a document is unknown, 5 some
documents were imported and others failed, 130 interrupted.`,
		Example: `  fic einvoice import fattura.xml --dry-run
  fic einvoice import fattura.xml.p7m
  fic einvoice import ./xml-folder --yes
  fic einvoice import ./xml-folder --dry-run --json
  fic einvoice import fattura-usd.xml --yes --exchange-rate 1.0823`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("company-id") && o.CompanyID <= 0 {
				return app.UsageError("Pass a positive company id, or leave --company-id out to use the configured company.", "Invalid --company-id %d.", o.CompanyID)
			}
			o.Path = args[0]
			return runImport(cmd.Context(), a, o)
		},
	}
	f := cmd.Flags()
	f.Int64Var(&o.CompanyID, "company-id", 0, "Company ID (default: the configured company)")
	f.BoolVar(&o.DryRun, "dry-run", false, "Check the files and show the plan without creating anything")
	f.BoolVarP(&o.Yes, "yes", "y", false, "Import without asking for confirmation")
	f.StringVar(&o.ExchangeRate, "exchange-rate", "", "Exchange rate (EUR to the document currency) for every non-EUR document; required without a terminal")
	return cmd
}

// plan is one file: what was read and what will be sent.
type plan struct {
	Path     string
	FileName string
	Status   string // ready | blocked | invalid
	Invoice  *einvoice.Invoice
	Identity *einvoice.Identity
	Mapped   *einvoice.Mapped
	Warnings []string
	Error    string // invalid: why
	Blocked  string // blocked: why
	// DuplicateOf is the file name of the earlier file with the same
	// document (blocked).
	DuplicateOf string
	// ReviewNeeded marks copies of one document that disagree (blocked).
	ReviewNeeded bool

	// Filled while importing.
	Outcome    string
	DocumentID any
	ErrKind    string
	ErrMessage string
	Attachment *attachmentInfo
	Result     *legacyResult
}

type attachmentInfo struct {
	Name     string `json:"name"`
	Files    int    `json:"files"`
	Uploaded *bool  `json:"uploaded"`
	Error    string `json:"error,omitempty"`
}

type legacyResult struct {
	File    string `json:"file"`
	Status  string `json:"status"`
	ID      any    `json:"id"`
	Message string `json:"message"`
}

func runImport(ctx context.Context, a *app.App, o importOptions) error {
	// Local checks first: options and files, before credentials.
	if o.ExchangeRate != "" {
		if r, err := strconv.ParseFloat(strings.TrimSpace(o.ExchangeRate), 64); err != nil || r <= 0 {
			return app.UsageError("Pass a positive number, e.g. --exchange-rate 1.0823", "Invalid --exchange-rate %q.", o.ExchangeRate)
		}
		o.ExchangeRate = strings.TrimSpace(o.ExchangeRate)
	}
	files, err := collectFiles(o.Path)
	if err != nil {
		return err
	}
	companyID, err := auth.ResolveCompany(a, o.CompanyID)
	if err != nil {
		return err
	}
	o.CompanyID = companyID
	api, err := auth.NewClient(a)
	if err != nil {
		return err
	}

	// The settings and the company list do not depend on each other: fetch
	// them at once. A failed company list surfaces when the first file needs
	// it, as before.
	resolver := &einvoice.Resolver{API: api}
	var vatTypes, paymentMethods []map[string]any
	var vatErr, payErr error
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		vatTypes, vatErr = fetchSettings(ctx, api, companyID, "vat_types")
	}()
	go func() {
		defer wg.Done()
		paymentMethods, payErr = fetchSettings(ctx, api, companyID, "payment_methods")
	}()
	go func() {
		defer wg.Done()
		_, _ = resolver.Companies(ctx)
	}()
	wg.Wait()
	if vatErr != nil {
		return vatErr
	}
	if payErr != nil {
		return payErr
	}

	if len(files) > 1 {
		a.Status("Checking %d files…", len(files))
	}
	plans := make([]*plan, 0, len(files))
	for _, file := range files {
		p, err := buildPlan(ctx, resolver, companyID, file, vatTypes, paymentMethods)
		if err != nil {
			return err
		}
		plans = append(plans, p)
	}
	markDuplicates(plans)

	var ready []*plan
	for _, p := range plans {
		if p.Status == "ready" {
			ready = append(ready, p)
			p.Outcome = OutcomePlanned
		} else {
			p.Outcome = OutcomeSkipped
		}
	}

	// Exchange rates for non-EUR documents.
	var missingRate []*plan
	for _, p := range ready {
		if !p.Mapped.Summary.NeedsExchangeRate {
			continue
		}
		if o.ExchangeRate != "" {
			setExchangeRate(p, o.ExchangeRate)
			continue
		}
		missingRate = append(missingRate, p)
	}

	if o.DryRun {
		for _, p := range missingRate {
			p.Warnings = append(p.Warnings, fmt.Sprintf("The document is in %s: importing it needs an exchange rate (--exchange-rate).", p.Mapped.Summary.Currency))
		}
		if a.JSON {
			if err := a.PrintJSON(buildReport(o, plans, false)); err != nil {
				return err
			}
		} else {
			renderPlans(a, a.Out, plans, true)
			a.Info("Dry run: nothing was created.")
		}
		if len(ready) == 0 {
			return nothingToImport(plans)
		}
		return nil
	}

	if !a.JSON && !a.Quiet {
		renderPlans(a, a.Err, plans, false)
	}
	if len(ready) == 0 {
		if a.JSON {
			if err := a.PrintJSON(buildReport(o, plans, true)); err != nil {
				return err
			}
		}
		return nothingToImport(plans)
	}

	if len(missingRate) > 0 {
		if o.Yes || !a.Interactive() {
			names := make([]string, len(missingRate))
			for i, p := range missingRate {
				names[i] = p.FileName
			}
			return app.UsageError("Run: "+fixCommand(o, true, "RATE"),
				"Exchange rate required for non-EUR files: %s. Pass it with --exchange-rate.", strings.Join(names, ", "))
		}
		for _, p := range missingRate {
			rate, err := askExchangeRate(ctx, a, p)
			if err != nil {
				return err
			}
			setExchangeRate(p, rate)
		}
	}

	question := fmt.Sprintf("Import %d document%s into company %d?", len(ready), plural(len(ready)), companyID)
	if err := a.Confirm(ctx, question, o.Yes, fixCommand(o, true, "")); err != nil {
		return err
	}

	interrupted := false
	for i, p := range ready {
		if ctx.Err() != nil {
			interrupted = true
			for _, rest := range ready[i:] {
				if rest.Outcome == OutcomePlanned {
					rest.Outcome = OutcomeNotAttempted
				}
			}
			break
		}
		if len(ready) > 1 {
			a.Status("Importing %s (%d/%d)…", p.FileName, i+1, len(ready))
		}
		importPlan(ctx, a, api, companyID, p)
		if p.Outcome == OutcomeNotAttempted || (p.Outcome == OutcomeUnknown && ctx.Err() != nil) {
			interrupted = true
			for _, rest := range ready[i+1:] {
				rest.Outcome = OutcomeNotAttempted
			}
			break
		}
	}

	counts := countOutcomes(plans)
	if a.JSON {
		if err := a.PrintJSON(buildReport(o, plans, true)); err != nil {
			return err
		}
	} else {
		renderResults(a, ready)
	}
	return finalError(a, o, plans, counts, interrupted)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func nothingToImport(plans []*plan) error {
	msg := "There are no importable XML files."
	if len(plans) == 1 {
		msg = "The file cannot be imported: " + skipReason(plans[0])
	}
	return &app.Error{
		Kind:     app.KindFailed,
		Message:  msg,
		Hint:     "Check that --company-id is the company that issued or received the invoices, and that the files are FatturaPA XML.",
		Reported: true,
	}
}

func skipReason(p *plan) string {
	if p.Status == "blocked" {
		return p.Blocked
	}
	return p.Error
}

// finalError maps the outcomes to the exit code: interrupted (130) beats
// unknown (4), which beats failed (5 when some documents were imported, 1
// when none was).
func finalError(a *app.App, o importOptions, plans []*plan, c map[string]int, interrupted bool) error {
	done := fmt.Sprintf("%d of %d documents imported", c[OutcomeCompleted], c[OutcomeCompleted]+c[OutcomeFailed]+c[OutcomeUnknown]+c[OutcomeNotAttempted])
	var unknown []string
	for _, p := range plans {
		if p.Outcome == OutcomeUnknown {
			unknown = append(unknown, p.FileName)
		}
	}
	checkHint := ""
	if len(unknown) > 0 {
		checkHint = fmt.Sprintf("Check in Fatture in Cloud whether %s %s created before importing %s again.", strings.Join(unknown, ", "), map[bool]string{true: "was", false: "were"}[len(unknown) == 1], map[bool]string{true: "it", false: "them"}[len(unknown) == 1])
	}
	switch {
	case interrupted:
		hint := checkHint
		if hint == "" {
			hint = "Run the same command again with only the files not imported yet."
		}
		return &app.Error{Kind: app.KindInterrupted, Message: "Interrupted: " + done + ".", Hint: hint, Reported: true}
	case c[OutcomeUnknown] > 0:
		return &app.Error{Kind: app.KindUnknownOutcome, Message: "Could not confirm that some documents were created: " + done + ", " + strconv.Itoa(c[OutcomeUnknown]) + " with an unknown outcome.", Hint: checkHint, Reported: true}
	case c[OutcomeFailed] > 0:
		// 5 only for a mixed result: nothing imported is a plain failure.
		code := app.ExitPartial
		if c[OutcomeCompleted] == 0 {
			code = app.ExitFailed
		}
		return &app.Error{Kind: app.KindFailed, Code: code, Message: done + "; " + strconv.Itoa(c[OutcomeFailed]) + " failed.", Hint: "Fix the problems listed above and import the failed files again.", Reported: true}
	}
	if c[OutcomeSkipped] > 0 {
		a.Warn("%d file%s skipped: see the plan above.", c[OutcomeSkipped], plural(c[OutcomeSkipped]))
	}
	a.Success("%s.", upperFirst(done))
	return nil
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// collectFiles returns the file, or the .xml and .p7m files of a folder
// (recursively, sorted).
func collectFiles(input string) ([]string, error) {
	path, err := filepath.Abs(input)
	if err != nil {
		path = input
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, app.UsageError("Pass an XML or .p7m file, or a folder that contains them.", "Path not found: %s", input)
	}
	if !info.IsDir() {
		return []string{path}, nil
	}
	var files []string
	err = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type().IsRegular() {
			switch strings.ToLower(filepath.Ext(p)) {
			case ".xml", ".p7m":
				files = append(files, p)
			}
		}
		return nil
	})
	if err != nil {
		return nil, app.Errorf(app.KindFailed, "", "Cannot read %s: %v", input, err)
	}
	if len(files) == 0 {
		return nil, app.UsageError("Pass an XML or .p7m file, or a folder that contains them.", "No XML files found to import in %s.", input)
	}
	sort.Strings(files)
	return files, nil
}

// fetchSettings lists the company's vat_types or payment_methods. It asks
// /settings first, as 1.x always did; the published API documents the lists
// under /info, so a 404 or 405 there falls back to /info with the detailed
// fieldset (payment methods need their bank and account fields).
func fetchSettings(ctx context.Context, api *ficapi.Client, companyID int64, name string) ([]map[string]any, error) {
	list, status, err := fetchList(ctx, api, fmt.Sprintf("/c/%d/settings/%s", companyID, name), nil)
	if err != nil && (status == http.StatusNotFound || status == http.StatusMethodNotAllowed) && ctx.Err() == nil {
		list, _, err = fetchList(ctx, api, fmt.Sprintf("/c/%d/info/%s", companyID, name), url.Values{"fieldset": {"detailed"}})
	}
	return list, err
}

// fetchList returns the data list and, on an API error, its HTTP status.
func fetchList(ctx context.Context, api *ficapi.Client, path string, query url.Values) ([]map[string]any, int, error) {
	resp, err := api.Call(ctx, &ficapi.Request{Method: http.MethodGet, Path: path, Query: query})
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.Status
		}
		if e, ok := err.(*app.Error); ok && e.Kind == app.KindAPI {
			e.Message = "Unable to fetch import settings: " + e.Message
		}
		return nil, status, err
	}
	var body struct {
		Data []map[string]any `json:"data"`
	}
	if err := decodeNumbers(resp.Body, &body); err != nil {
		return nil, 0, &app.Error{Kind: app.KindAPI, Message: "Unable to fetch import settings: the API answered with something that is not JSON.", Err: err}
	}
	return body.Data, 0, nil
}

func buildPlan(ctx context.Context, r *einvoice.Resolver, companyID int64, file string, vatTypes, paymentMethods []map[string]any) (*plan, error) {
	p := &plan{Path: file, FileName: filepath.Base(file), Warnings: []string{}}
	inv, err := einvoice.ParseFile(file)
	if err != nil {
		p.Status, p.Error = "invalid", err.Error()
		return p, nil
	}
	p.Invoice = inv
	id, err := r.Resolve(ctx, companyID, inv)
	if err != nil {
		return nil, err
	}
	p.Identity = id
	if id.Direction == "" {
		p.Status, p.Blocked = "blocked", einvoice.NotOurCompanyMessage
		p.Warnings = append(p.Warnings, id.Warnings...)
		return p, nil
	}
	m, err := einvoice.Map(inv, id.Direction, vatTypes, paymentMethods, id)
	if err != nil {
		p.Status, p.Error = "invalid", err.Error()
		return p, nil
	}
	p.Status, p.Mapped = "ready", m
	p.Warnings = append(p.Warnings, m.Warnings...)
	for _, e := range id.SearchErrors {
		p.Warnings = append(p.Warnings, "Could not search for an existing "+entityKind(id)+": "+e)
	}
	return p, nil
}

// markDuplicates blocks a ready file that repeats a document found earlier
// in the plan, such as a copy under another name or the signed .p7m of an
// XML: the same direction, counterparty, type, number and date. The
// counterparty is its VAT number when there is one, else its tax code, else
// its name. Copies that disagree on the total, the currency or the
// counterparty's tax code are all held for review: fic cannot tell which one
// is right.
func markDuplicates(plans []*plan) {
	groups := map[string][]*plan{}
	for _, p := range plans {
		if p.Status == "ready" {
			k := documentKey(p)
			groups[k] = append(groups[k], p)
		}
	}
	for _, g := range groups {
		diff := ""
		for i := range g {
			for j := i + 1; j < len(g) && diff == ""; j++ {
				diff = contradiction(g[i], g[j])
			}
		}
		if diff != "" {
			names := make([]string, len(g))
			for i, p := range g {
				names[i] = p.FileName
			}
			for _, p := range g {
				msg := fmt.Sprintf("%s have number %s, date %s and the same counterparty, but a different %s: check which one is right and import it alone.", strings.Join(names, ", "), p.Invoice.DocumentNumber, p.Invoice.DocumentDate, diff)
				p.Status, p.Blocked, p.ReviewNeeded = "blocked", msg, true
				p.Warnings = append(p.Warnings, msg)
			}
			continue
		}
		f := g[0]
		for _, p := range g[1:] {
			msg := fmt.Sprintf("Same document as %s (number %s dated %s): it is imported only once.", f.FileName, p.Invoice.DocumentNumber, p.Invoice.DocumentDate)
			p.Status, p.Blocked, p.DuplicateOf = "blocked", msg, f.FileName
			p.Warnings = append(p.Warnings, msg)
		}
	}
}

var nonAlnum = regexp.MustCompile(`[^A-Z0-9]+`)

// documentParty returns the party the document is with, and its VAT number
// and tax code normalized.
func documentParty(p *plan) (cp *einvoice.Party, vat, taxCode string) {
	cp = p.Invoice.Seller
	if !p.Identity.CounterpartyIsSeller() {
		cp = p.Invoice.Buyer
	}
	if cp == nil {
		return nil, "", ""
	}
	return cp, nonAlnum.ReplaceAllString(strings.ToUpper(cp.VatNumber), ""), nonAlnum.ReplaceAllString(strings.ToUpper(cp.TaxCode), "")
}

func documentKey(p *plan) string {
	cp, vat, taxCode := documentParty(p)
	party := ""
	switch {
	case vat != "":
		party = "VAT:" + vat
	case taxCode != "":
		party = "CF:" + taxCode
	case cp != nil:
		party = "NAME:" + strings.ToUpper(strings.TrimSpace(cp.Name))
	}
	return strings.Join([]string{p.Identity.Direction, party, p.Mapped.Summary.APIType,
		strings.TrimSpace(p.Invoice.DocumentNumber), strings.TrimSpace(p.Invoice.DocumentDate)}, "\x00")
}

// contradiction names what two copies of one document disagree on, or "".
func contradiction(a, b *plan) string {
	_, _, ta := documentParty(a)
	_, _, tb := documentParty(b)
	ia, ib := a.Invoice, b.Invoice
	switch {
	case ta != "" && tb != "" && ta != tb:
		return "counterparty tax code"
	case ia.Currency != ib.Currency:
		return "currency"
	case (ia.TotalAmount == nil) != (ib.TotalAmount == nil),
		ia.TotalAmount != nil && ib.TotalAmount != nil && math.Abs(*ia.TotalAmount-*ib.TotalAmount) >= 0.005:
		return "total"
	}
	return ""
}

func entityKind(id *einvoice.Identity) string {
	if id.CounterpartyIsSeller() {
		return "supplier"
	}
	return "client"
}

func setExchangeRate(p *plan, rate string) {
	if c, ok := p.Mapped.Data().Get("currency"); ok {
		if cm, ok := c.(*einvoice.OMap); ok {
			cm.Set("exchange_rate", rate)
		}
	}
}

// fixCommand is the full command to run again: with --yes, and with
// --exchange-rate RATE when rate is a placeholder.
func fixCommand(o importOptions, yes bool, ratePlaceholder string) string {
	parts := []string{"fic einvoice import", shellQuote(o.Path), "--company-id", strconv.FormatInt(o.CompanyID, 10)}
	switch {
	case o.ExchangeRate != "":
		parts = append(parts, "--exchange-rate", o.ExchangeRate)
	case ratePlaceholder != "":
		parts = append(parts, "--exchange-rate", ratePlaceholder)
	}
	if yes {
		parts = append(parts, "--yes")
	}
	return strings.Join(parts, " ")
}

var safeShell = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]+$`)

func shellQuote(s string) string {
	if safeShell.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// askExchangeRate prompts for the rate of one document (1.x behavior).
func askExchangeRate(ctx context.Context, a *app.App, p *plan) (string, error) {
	s := p.Mapped.Summary
	total := "?"
	if s.Total != nil {
		total = strconv.FormatFloat(*s.Total, 'f', -1, 64)
	}
	fmt.Fprintf(a.Err, "\nFile %s uses currency %s (total: %s %s).\n", p.FileName, s.Currency, total, s.Currency)
	fmt.Fprintf(a.Err, "An exchange rate is required (EUR to %s).\n", s.Currency)
	fmt.Fprintln(a.Err, "  Look up rates at: https://tassidicambio.bancaditalia.it/terzevalute-wf-ui-web/converter")
	fmt.Fprintln(a.Err, "How do you want to provide the exchange rate?")
	fmt.Fprintln(a.Err, "  [1] Enter the exchange rate directly")
	fmt.Fprintln(a.Err, "  [2] Calculate it from the EUR equivalent amount")
	choice, err := a.Prompt(ctx, "Choice [1]: ")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(choice) == "2" {
		answer, err := a.Prompt(ctx, fmt.Sprintf("EUR equivalent amount for %s %s: ", total, s.Currency))
		if err != nil {
			return "", err
		}
		eur, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(answer), ",", "."), 64)
		if err != nil || eur <= 0 || s.Total == nil {
			return "", app.UsageError("Run again and enter a positive amount, or pass --exchange-rate.", "Invalid EUR amount %q.", answer)
		}
		rate := strconv.FormatFloat(roundTo(*s.Total/eur, 6), 'f', -1, 64)
		a.Info("Calculated exchange rate: %s", rate)
		return rate, nil
	}
	answer, err := a.Prompt(ctx, fmt.Sprintf("Exchange rate (EUR to %s) [1]: ", s.Currency))
	if err != nil {
		return "", err
	}
	answer = strings.ReplaceAll(strings.TrimSpace(answer), ",", ".")
	if answer == "" {
		return "1", nil
	}
	if r, err := strconv.ParseFloat(answer, 64); err != nil || r <= 0 {
		return "", app.UsageError("Run again and enter a positive number, or pass --exchange-rate.", "Invalid exchange rate %q.", answer)
	}
	return answer, nil
}

// importPlan uploads the attachment (if any) and creates the document.
func importPlan(ctx context.Context, a *app.App, api *ficapi.Client, companyID int64, p *plan) {
	data := p.Mapped.Data()
	payload := p.Mapped.Payload
	endpoint := "issued_documents"
	if p.Identity.Direction == einvoice.Received {
		endpoint = "received_documents"
	}
	attachmentWarning := ""
	att, cleanup, warns := prepareAttachment(p)
	p.Warnings = append(p.Warnings, warns...)
	for _, w := range warns {
		a.Warn("%s: %s", p.FileName, w)
	}
	if att != nil {
		defer cleanup()
		p.Attachment = &attachmentInfo{Name: att.name, Files: att.files}
		token, err := uploadAttachment(ctx, api, fmt.Sprintf("/c/%d/%s/attachment", companyID, endpoint), att)
		if err != nil && ctx.Err() != nil {
			// Interrupted before the document was created: nothing changed.
			p.Outcome = OutcomeNotAttempted
			p.ErrKind, p.ErrMessage = app.KindInterrupted, "Interrupted before the document was created."
			p.Result = &legacyResult{File: p.FileName, Status: "failed", Message: p.ErrMessage}
			return
		}
		uploaded := err == nil
		p.Attachment.Uploaded = &uploaded
		if err != nil {
			p.Attachment.Error = err.Error()
			attachmentWarning = "attachment upload failed: " + err.Error()
			p.Warnings = append(p.Warnings, "Attachment upload failed ("+err.Error()+"): the document was created without its attachment.")
			a.Warn("%s: document will be created without its attachment (%s).", p.FileName, attachmentWarning)
		} else {
			// Sent with the document only: the report never shows it.
			payload = einvoice.NewOMap().Set("data", copyOMap(data).Set("attachment_token", token))
		}
	}
	suffix := ""
	if attachmentWarning != "" {
		suffix = " (" + attachmentWarning + ")"
	}

	resp, err := api.Do(ctx, &ficapi.Request{Method: http.MethodPost, Path: fmt.Sprintf("/c/%d/%s", companyID, endpoint), JSON: payload})
	if err != nil {
		e := app.AsError(err)
		switch e.Kind {
		case app.KindUnknownOutcome, app.KindInterrupted:
			p.Outcome = OutcomeUnknown
			p.ErrKind = app.KindUnknownOutcome
			p.ErrMessage = "The connection dropped while creating the document: it may or may not have been created. Check in Fatture in Cloud before importing it again."
		default:
			p.Outcome = OutcomeFailed
			p.ErrKind, p.ErrMessage = e.Kind, e.Message
		}
		p.Result = &legacyResult{File: p.FileName, Status: "failed", Message: p.ErrMessage + suffix}
		return
	}
	if !resp.OK() {
		e := resp.Err()
		p.Outcome = OutcomeFailed
		if e.Kind == app.KindUnknownOutcome {
			p.Outcome = OutcomeUnknown
		}
		p.ErrKind, p.ErrMessage = e.Kind, resp.Message()
		p.Result = &legacyResult{File: p.FileName, Status: "failed", Message: resp.Message() + suffix}
		return
	}
	var body struct {
		Data map[string]any `json:"data"`
	}
	err = decodeNumbers(resp.Body, &body)
	_, hasID := body.Data["id"]
	if err != nil || !hasID {
		// A success status with a body that is not the API's answer (a
		// proxy or login page): the document may or may not exist. An
		// explicit null id is the API's.
		p.Outcome = OutcomeUnknown
		p.ErrKind = app.KindUnknownOutcome
		p.ErrMessage = "The answer to the create request could not be read: the document may or may not have been created. Check in Fatture in Cloud before importing it again."
		p.Result = &legacyResult{File: p.FileName, Status: "failed", Message: p.ErrMessage + suffix}
		return
	}
	p.Outcome = OutcomeCompleted
	p.DocumentID = body.Data["id"]
	p.Result = &legacyResult{File: p.FileName, Status: "imported", ID: body.Data["id"], Message: "OK" + suffix}
}

type preparedAttachment struct {
	name  string
	path  string
	files int
}

var unsafeName = regexp.MustCompile(`[\x00-\x1f/\\:*?"<>|]`)

func safeFileName(name, fallback string) string {
	name = strings.TrimSpace(unsafeName.ReplaceAllString(filepath.Base(strings.ReplaceAll(name, "\\", "/")), "_"))
	if name == "" || name == "." || name == ".." {
		return fallback
	}
	return name
}

func decodeAttachment(s string) ([]byte, error) {
	s = strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\n', '\r':
			return -1
		}
		return r
	}, s)
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
}

// prepareAttachment writes the embedded attachment to a temporary file:
// one attachment as is, several bundled into a zip (Fatture in Cloud has
// a single attachment slot).
func prepareAttachment(p *plan) (*preparedAttachment, func(), []string) {
	atts := p.Invoice.Attachments
	if len(atts) == 0 {
		return nil, func() {}, nil
	}
	var warns []string
	dir, err := os.MkdirTemp("", "fic-attachment-")
	if err != nil {
		return nil, func() {}, []string{"Could not prepare the embedded attachment (" + err.Error() + "): the document will be created without it."}
	}
	cleanup := func() { os.RemoveAll(dir) }
	if len(atts) == 1 {
		content, err := decodeAttachment(atts[0].ContentBase64)
		if err != nil {
			cleanup()
			return nil, func() {}, []string{fmt.Sprintf("The embedded attachment %q is not valid base64: the document will be created without it.", atts[0].Name)}
		}
		name := safeFileName(atts[0].Name, "attachment.bin")
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			cleanup()
			return nil, func() {}, []string{"Could not prepare the embedded attachment (" + err.Error() + "): the document will be created without it."}
		}
		return &preparedAttachment{name: name, path: path, files: 1}, cleanup, nil
	}
	name := strings.TrimSuffix(p.FileName, filepath.Ext(p.FileName)) + "-attachments.zip"
	name = safeFileName(name, "attachments.zip")
	path := filepath.Join(dir, name)
	f, err := os.Create(path)
	if err != nil {
		cleanup()
		return nil, func() {}, []string{"Could not prepare the embedded attachments (" + err.Error() + "): the document will be created without them."}
	}
	zw := zip.NewWriter(f)
	added := 0
	for i, att := range atts {
		content, err := decodeAttachment(att.ContentBase64)
		if err != nil {
			warns = append(warns, fmt.Sprintf("The embedded attachment %q is not valid base64: it was left out of the zip.", att.Name))
			continue
		}
		entry := safeFileName(att.Name, fmt.Sprintf("attachment-%d.bin", i+1))
		w, err := zw.Create(entry)
		if err == nil {
			_, err = w.Write(content)
		}
		if err != nil {
			warns = append(warns, fmt.Sprintf("The embedded attachment %q could not be added to the zip: %v", att.Name, err))
			continue
		}
		added++
	}
	zerr := zw.Close()
	ferr := f.Close()
	if zerr != nil || ferr != nil || added == 0 {
		cleanup()
		if added == 0 {
			return nil, func() {}, warns
		}
		return nil, func() {}, append(warns, "Could not write the attachments zip: the document will be created without its attachments.")
	}
	return &preparedAttachment{name: name, path: path, files: added}, cleanup, warns
}

func uploadAttachment(ctx context.Context, api *ficapi.Client, path string, att *preparedAttachment) (string, error) {
	resp, err := api.Do(ctx, &ficapi.Request{
		Method: http.MethodPost,
		Path:   path,
		Files:  map[string]string{"attachment": att.path},
		Fields: map[string]string{"filename": att.name},
	})
	if err != nil {
		return "", fmt.Errorf("%s", app.AsError(err).Message)
	}
	if !resp.OK() {
		return "", fmt.Errorf("%s", resp.Message())
	}
	var body struct {
		Data struct {
			Token string `json:"attachment_token"`
		} `json:"data"`
	}
	if decodeNumbers(resp.Body, &body) != nil || body.Data.Token == "" {
		return "", fmt.Errorf("the API returned no attachment token")
	}
	return body.Data.Token, nil
}
