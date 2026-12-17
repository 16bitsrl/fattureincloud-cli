package einvoicecmd_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/cli"
	"github.com/16bitsrl/fattureincloud-cli/internal/clitest"
)

type request struct {
	Method string
	Path   string
	Query  string
	// RawQuery is the whole query string.
	RawQuery string
	Body     []byte
	// Multipart upload: file name, content and the filename field.
	FileName, FileContent, FilenameField string
}

// fakeFIC is a fake Fatture in Cloud API for imports. Company 123 is
// "16bit S.r.l." (IT01234567890). Hooks change the answers per test.
type fakeFIC struct {
	mu       sync.Mutex
	requests []request
	// onCreate answers POST /c/123/issued_documents (default: id 777).
	onCreate func(w http.ResponseWriter, r *http.Request, body []byte) bool
	// onAttachment answers the attachment upload (default: token TOK).
	onAttachment func(w http.ResponseWriter) bool
	// onRequest is called with the path of every request before answering.
	onRequest func(path string)
	clients   string
	suppliers string
	// settingsStatus, when set, is the answer to GET /settings/vat_types
	// and /settings/payment_methods (the lists are then under /info).
	settingsStatus int
}

func newEnv(t *testing.T) (*clitest.Env, *fakeFIC) {
	t.Helper()
	e := clitest.New(t)
	mux := e.Serve()
	e.Vars["FIC_TOKEN"] = "test-token"
	f := &fakeFIC{clients: `{"data":[]}`, suppliers: `{"data":[]}`}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := request{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query().Get("q"), RawQuery: r.URL.RawQuery, Body: body}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
			r.Body = io.NopCloser(bytes.NewReader(body))
			if err := r.ParseMultipartForm(1 << 20); err == nil {
				req.FilenameField = r.FormValue("filename")
				if fh := r.MultipartForm.File["attachment"]; len(fh) > 0 {
					req.FileName = fh[0].Filename
					fd, _ := fh[0].Open()
					c, _ := io.ReadAll(fd)
					req.FileContent = string(c)
				}
			}
		}
		f.mu.Lock()
		f.requests = append(f.requests, req)
		f.mu.Unlock()
		if f.onRequest != nil {
			f.onRequest(r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case f.settingsStatus != 0 && strings.HasPrefix(r.URL.Path, "/c/123/settings/"):
			w.WriteHeader(f.settingsStatus)
			io.WriteString(w, `{"error":{"message":"not found"}}`)
		case r.URL.Path == "/c/123/settings/vat_types", r.URL.Path == "/c/123/info/vat_types" && f.settingsStatus != 0:
			io.WriteString(w, `{"data":[{"id":7,"value":22,"description":"IVA 22%"},{"id":10,"value":10,"description":"IVA 10%"},{"id":21,"value":0,"description":"N3.3","ei_type":"N3.3"}]}`)
		case r.URL.Path == "/c/123/settings/payment_methods", r.URL.Path == "/c/123/info/payment_methods" && f.settingsStatus != 0:
			io.WriteString(w, `{"data":[{"id":9,"name":"Bonifico","ei_payment_method":"MP05","is_default":true,"bank_name":"Banca Demo","default_payment_account":{"id":11,"name":"Banca"}}]}`)
		case r.URL.Path == "/user/companies":
			io.WriteString(w, `{"data":{"companies":[{"id":123,"name":"16bit S.r.l.","vat_number":"IT01234567890","tax_code":"01234567890"}]}}`)
		case r.URL.Path == "/c/123/entities/clients":
			io.WriteString(w, f.clients)
		case r.URL.Path == "/c/123/entities/suppliers":
			io.WriteString(w, f.suppliers)
		case r.URL.Path == "/c/123/issued_documents/attachment":
			if f.onAttachment != nil && f.onAttachment(w) {
				return
			}
			io.WriteString(w, `{"data":{"attachment_token":"TOK"}}`)
		case r.URL.Path == "/c/123/issued_documents" && r.Method == http.MethodPost:
			if f.onCreate != nil && f.onCreate(w, r, body) {
				return
			}
			io.WriteString(w, `{"data":{"id":777}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"error":{"message":"not found"}}`)
		}
	})
	return e, f
}

func (f *fakeFIC) writes() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []request
	for _, r := range f.requests {
		if r.Method != http.MethodGet {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeFIC) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func fixturePath(t *testing.T, name string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// folder copies fixtures into a temporary folder.
func folder(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		data, err := os.ReadFile(filepath.Join("testdata", n))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, n), data, 0o600)
	}
	return dir
}

func goldenPayload(t *testing.T, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "golden-payloads.json"))
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]map[string]any
	json.Unmarshal(data, &all)
	return all[name]
}

type reportJSON struct {
	SchemaVersion int            `json:"schema_version"`
	CompanyID     int64          `json:"company_id"`
	DryRun        bool           `json:"dry_run"`
	Summary       map[string]int `json:"summary"`
	Items         []struct {
		File          string         `json:"file"`
		Direction     string         `json:"direction"`
		DocumentType  string         `json:"document_type"`
		Number        string         `json:"number"`
		Total         string         `json:"total"`
		Counterparty  string         `json:"counterparty"`
		Outcome       string         `json:"outcome"`
		DocumentID    any            `json:"document_id"`
		Error         map[string]any `json:"error"`
		Warnings      []string       `json:"warnings"`
		Attachment    map[string]any `json:"attachment"`
		MatchedEntity map[string]any `json:"matched_entity"`
	} `json:"items"`
	Documents []map[string]any `json:"documents"`
	Results   []map[string]any `json:"results"`
}

func parseReport(t *testing.T, r clitest.Result) reportJSON {
	t.Helper()
	var rep reportJSON
	if err := json.Unmarshal([]byte(r.Stdout), &rep); err != nil {
		t.Fatalf("stdout is not a report: %v\n%+v", err, r)
	}
	return rep
}

func TestDryRunShowsTheJSONPlanAndWritesNothing(t *testing.T) {
	e, f := newEnv(t)
	r := e.Run("einvoice", "import", fixturePath(t, "basic-v2025.xml"), "--company-id", "123", "--dry-run", "--json")
	if r.Code != 0 || r.Stderr != "" {
		t.Fatalf("got %+v", r)
	}
	rep := parseReport(t, r)
	it := rep.Items[0]
	if rep.SchemaVersion != 1 || !rep.DryRun || rep.CompanyID != 123 || it.Outcome != "planned" || it.Direction != "issued" ||
		it.DocumentType != "self_supplier_invoice" || it.Number != "29/2025" || it.Total != "122.00" || it.Counterparty != "Cliente Demo S.p.A." || it.Error != nil {
		t.Fatalf("report: %+v", rep)
	}
	if rep.Summary["planned"] != 1 || rep.Summary["total"] != 1 {
		t.Errorf("summary: %v", rep.Summary)
	}
	// 1.x keys are kept.
	if rep.Documents[0]["status"] != "ready" || rep.Documents[0]["payload"] == nil || rep.Results != nil {
		t.Errorf("1.x documents: %v", rep.Documents[0]["status"])
	}
	// Same requests as 1.x: vat types, payment methods, companies and three
	// client searches (VAT number, two name tokens).
	if f.count() != 6 || len(f.writes()) != 0 {
		t.Errorf("requests: %+v", f.requests)
	}
}

func TestImportSendsThe1xPayloadAndReportsTheDocument(t *testing.T) {
	e, f := newEnv(t)
	r := e.Run("einvoice", "import", fixturePath(t, "basic-v2025.xml"), "--company-id", "123", "--yes", "--json")
	if r.Code != 0 || r.Stderr != "" {
		t.Fatalf("got %+v", r)
	}
	rep := parseReport(t, r)
	if rep.DryRun || rep.Items[0].Outcome != "completed" || rep.Items[0].DocumentID != 777.0 || rep.Summary["completed"] != 1 {
		t.Fatalf("report: %+v", rep)
	}
	if len(rep.Results) != 1 || rep.Results[0]["status"] != "imported" || rep.Results[0]["id"] != 777.0 {
		t.Errorf("1.x results: %v", rep.Results)
	}
	w := f.writes()
	if len(w) != 1 || w[0].Path != "/c/123/issued_documents" {
		t.Fatalf("writes: %+v", w)
	}
	var sent map[string]any
	json.Unmarshal(w[0].Body, &sent)
	if want := goldenPayload(t, "basic-v2025.xml"); !reflect.DeepEqual(sent, want) {
		gb, _ := json.MarshalIndent(sent, "", " ")
		t.Errorf("payload differs from 1.x:\n%s", gb)
	}
}

func TestJSONWithoutYesNeedsConfirmationAndWritesNothing(t *testing.T) {
	e, f := newEnv(t)
	r := e.Run("einvoice", "import", fixturePath(t, "basic-v2025.xml"), "--company-id", "123", "--json")
	if r.Code != 2 || r.Stdout != "" {
		t.Fatalf("got %+v", r)
	}
	var env struct{ Error map[string]any }
	if err := json.Unmarshal([]byte(r.Stderr), &env); err != nil || env.Error["kind"] != "input_required" {
		t.Fatalf("stderr: %q", r.Stderr)
	}
	hint, _ := env.Error["hint"].(string)
	// The path is shell-quoted when it needs it (backslashes on Windows).
	path := fixturePath(t, "basic-v2025.xml")
	if !strings.Contains(hint, "fic einvoice import "+path+" --company-id 123 --yes") &&
		!strings.Contains(hint, "fic einvoice import '"+path+"' --company-id 123 --yes") {
		t.Errorf("hint: %q", hint)
	}
	if len(f.writes()) != 0 {
		t.Errorf("writes: %+v", f.writes())
	}
}

func TestWithoutATerminalOrYesItShowsThePlanAndExits2(t *testing.T) {
	e, f := newEnv(t)
	r := e.Run("einvoice", "import", fixturePath(t, "basic-v2025.xml"), "--company-id", "123")
	if r.Code != 2 || !strings.Contains(r.Stderr, "XML import recap") || !strings.Contains(r.Stderr, "--yes") {
		t.Fatalf("got %+v", r)
	}
	if len(f.writes()) != 0 {
		t.Errorf("writes: %+v", f.writes())
	}
}

func TestRejectsXMLThatDoesNotBelongToTheCompany(t *testing.T) {
	e, _ := newEnv(t)
	r := e.Run("einvoice", "import", fixturePath(t, "CHE114993395IVA_00007.xml"), "--company-id", "123", "--dry-run")
	for _, s := range []string{"XML import recap", "Status:     BLOCKED", "This XML does not belong to the selected company"} {
		if !strings.Contains(r.Stdout, s) {
			t.Errorf("stdout lacks %q:\n%s", s, r.Stdout)
		}
	}
	if r.Code != 1 {
		t.Errorf("code %d", r.Code)
	}
	// Under --json the report is still printed, the item is skipped.
	r = e.Run("einvoice", "import", fixturePath(t, "CHE114993395IVA_00007.xml"), "--company-id", "123", "--dry-run", "--json")
	rep := parseReport(t, r)
	if r.Code != 1 || r.Stderr != "" || rep.Items[0].Outcome != "skipped" || rep.Items[0].Error["kind"] != "not_our_company" {
		t.Errorf("json: %+v", r)
	}
}

func TestPartialFailureExits5WithTheReportOnStdout(t *testing.T) {
	e, f := newEnv(t)
	f.onCreate = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if bytes.Contains(body, []byte(`"numeration":"/2025"`)) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			io.WriteString(w, `{"error":{"message":"Invalid data","validation_result":{"number":["already used"]}}}`)
			return true
		}
		return false
	}
	dir := folder(t, "basic-v2025.xml", "advanced-features.xml")
	r := e.Run("einvoice", "import", dir, "--company-id", "123", "--yes", "--json")
	if r.Code != 5 || r.Stderr != "" {
		t.Fatalf("got %+v", r)
	}
	rep := parseReport(t, r)
	byFile := map[string]int{}
	for i, it := range rep.Items {
		byFile[it.File] = i
	}
	failed := rep.Items[byFile["basic-v2025.xml"]]
	done := rep.Items[byFile["advanced-features.xml"]]
	if failed.Outcome != "failed" || failed.Error["message"] != "Invalid data (number: already used)" || failed.Error["kind"] != "api_error" {
		t.Errorf("failed item: %+v", failed)
	}
	if done.Outcome != "completed" || done.Attachment["uploaded"] != true || done.Attachment["name"] != "memo.txt" {
		t.Errorf("completed item: %+v", done)
	}
	if rep.Summary["failed"] != 1 || rep.Summary["completed"] != 1 {
		t.Errorf("summary: %v", rep.Summary)
	}
	// The attachment went up first, then the document with its token and
	// otherwise the 1.x payload.
	var upload, create *request
	for _, w := range f.writes() {
		w := w
		if w.Path == "/c/123/issued_documents/attachment" {
			upload = &w
		} else if bytes.Contains(w.Body, []byte("F-77/2026")) {
			create = &w
		}
	}
	if upload == nil || upload.FileName != "memo.txt" || upload.FileContent != "Hello FIC" || upload.FilenameField != "memo.txt" {
		t.Fatalf("upload: %+v", upload)
	}
	var sent map[string]any
	json.Unmarshal(create.Body, &sent)
	data := sent["data"].(map[string]any)
	if data["attachment_token"] != "TOK" {
		t.Errorf("token: %v", data["attachment_token"])
	}
	delete(data, "attachment_token")
	if want := goldenPayload(t, "advanced-features.xml"); !reflect.DeepEqual(sent, want) {
		t.Errorf("payload differs from 1.x")
	}
}

func TestAFailedAttachmentUploadIsReported(t *testing.T) {
	e, f := newEnv(t)
	f.onAttachment = func(w http.ResponseWriter) bool {
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, `{"error":{"message":"Storage unavailable"}}`)
		return true
	}
	r := e.Run("einvoice", "import", fixturePath(t, "advanced-features.xml"), "--company-id", "123", "--yes", "--json")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	it := parseReport(t, r).Items[0]
	if it.Outcome != "completed" || it.Attachment["uploaded"] != false || it.Attachment["error"] != "Storage unavailable" {
		t.Errorf("item: %+v", it)
	}
	found := false
	for _, w := range it.Warnings {
		found = found || strings.Contains(w, "Attachment upload failed (Storage unavailable)")
	}
	if !found {
		t.Errorf("warnings: %q", it.Warnings)
	}
	rep := parseReport(t, r)
	if msg := rep.Results[0]["message"]; msg != "OK (attachment upload failed: Storage unavailable)" {
		t.Errorf("1.x message: %v", msg)
	}
	// Human mode says it on stderr.
	r = e.Run("einvoice", "import", fixturePath(t, "advanced-features.xml"), "--company-id", "123", "--yes")
	if r.Code != 0 || !strings.Contains(r.Stderr, "without its attachment (attachment upload failed: Storage unavailable)") {
		t.Errorf("human: %+v", r)
	}
}

func TestNonEURNeedsAnExchangeRateWithoutATerminal(t *testing.T) {
	e, f := newEnv(t)
	data, _ := os.ReadFile(filepath.Join("testdata", "basic-v2025.xml"))
	dir := t.TempDir()
	usd := filepath.Join(dir, "usd.xml")
	os.WriteFile(usd, bytes.Replace(data, []byte("<Divisa>EUR</Divisa>"), []byte("<Divisa>USD</Divisa>"), 1), 0o600)

	r := e.Run("einvoice", "import", usd, "--company-id", "123", "--yes")
	if r.Code != 2 || !strings.Contains(r.Stderr, "--exchange-rate") || !strings.Contains(r.Stderr, "usd.xml") {
		t.Fatalf("got %+v", r)
	}
	if len(f.writes()) != 0 {
		t.Fatalf("writes: %+v", f.writes())
	}
	r = e.Run("einvoice", "import", usd, "--company-id", "123", "--yes", "--exchange-rate", "1.0823", "--json")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	var sent struct {
		Data struct {
			Currency map[string]any `json:"currency"`
		} `json:"data"`
	}
	json.Unmarshal(f.writes()[0].Body, &sent)
	if !reflect.DeepEqual(sent.Data.Currency, map[string]any{"id": "USD", "exchange_rate": "1.0823"}) {
		t.Errorf("currency: %v", sent.Data.Currency)
	}
	r = e.Run("einvoice", "import", usd, "--company-id", "123", "--yes", "--exchange-rate", "abc")
	if r.Code != 2 || !strings.Contains(r.Stderr, "--exchange-rate") {
		t.Errorf("invalid rate: %+v", r)
	}
}

func TestLegacyColonNameAndSignedFilesWork(t *testing.T) {
	e, _ := newEnv(t)
	r := e.Run("einvoice:import", fixturePath(t, "basic-v2025.xml.p7m"), "--company-id=123", "--dry-run", "--json")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	rep := parseReport(t, r)
	if rep.Items[0].Outcome != "planned" || rep.Items[0].Number != "29/2025" || rep.Documents[0]["source_format"] != "p7m" {
		t.Errorf("report: %+v", rep.Items[0])
	}
}

func TestMissingPathIsAUsageError(t *testing.T) {
	e, f := newEnv(t)
	r := e.Run("einvoice", "import", "/nope/missing.xml", "--company-id", "123")
	if r.Code != 2 || !strings.Contains(r.Stderr, "Path not found") || f.count() != 0 {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("einvoice", "import", t.TempDir(), "--company-id", "123")
	if r.Code != 2 || !strings.Contains(r.Stderr, "No XML files found") {
		t.Fatalf("empty folder: %+v", r)
	}
}

func TestADroppedConnectionWhileCreatingIsUnknownAndExits4(t *testing.T) {
	e, f := newEnv(t)
	f.onCreate = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if bytes.Contains(body, []byte("F-77/2026")) {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return true
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
		io.WriteString(w, `{"error":{"message":"Invalid data"}}`)
		return true
	}
	dir := folder(t, "basic-v2025.xml", "advanced-features.xml")
	r := e.Run("einvoice", "import", dir, "--company-id", "123", "--yes", "--json")
	if r.Code != 4 || r.Stderr != "" {
		t.Fatalf("got %+v", r)
	}
	rep := parseReport(t, r)
	if rep.Summary["unknown"] != 1 || rep.Summary["failed"] != 1 {
		t.Errorf("summary: %v", rep.Summary)
	}
	for _, it := range rep.Items {
		if it.File == "advanced-features.xml" && (it.Outcome != "unknown" || it.Error["kind"] != "unknown_outcome") {
			t.Errorf("item: %+v", it)
		}
	}
	// The document was not sent twice.
	creates := 0
	for _, w := range f.writes() {
		if w.Path == "/c/123/issued_documents" && bytes.Contains(w.Body, []byte("F-77/2026")) {
			creates++
		}
	}
	if creates != 1 {
		t.Errorf("create sent %d times", creates)
	}
	// Human mode names the file to check.
	r = e.Run("einvoice", "import", dir, "--company-id", "123", "--yes")
	if r.Code != 4 || !strings.Contains(r.Stderr, "Check in Fatture in Cloud whether advanced-features.xml was created") {
		t.Errorf("human: %+v", r)
	}
}

func TestCtrlCStopsBetweenFilesAndReportsWhatWasDone(t *testing.T) {
	e, f := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onCreate = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		cancel() // Ctrl-C arrives while the first document is created.
		return false
	}
	dir := folder(t, "basic-v2025.xml", "advanced-features.xml")
	var out, errb bytes.Buffer
	code := cli.Run(ctx, []string{"einvoice", "import", dir, "--company-id", "123", "--yes", "--json"}, strings.NewReader(""), &out, &errb, cli.Build{Version: "test"}, func(a *app.App) {
		a.Getenv = func(k string) string { return e.Vars[k] }
		a.Keyring = e.Keyring
		a.HTTP = e.API.Client()
		a.Now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	})
	if code != 130 {
		t.Fatalf("code %d, stdout %s, stderr %s", code, out.String(), errb.String())
	}
	rep := parseReport(t, clitest.Result{Stdout: out.String()})
	outcomes := map[string]string{}
	for _, it := range rep.Items {
		outcomes[it.File] = it.Outcome
	}
	// Files are sorted: advanced-features.xml first.
	if outcomes["advanced-features.xml"] == "not_attempted" || outcomes["basic-v2025.xml"] != "not_attempted" {
		t.Errorf("outcomes: %v", outcomes)
	}
}

func TestAnExplicitCompanyIDMustBePositive(t *testing.T) {
	for _, v := range []string{"0", "-1"} {
		e, f := newEnv(t)
		e.Vars["FIC_COMPANY_ID"] = "123"
		r := e.Run("einvoice", "import", fixturePath(t, "basic-v2025.xml"), "--company-id", v, "--yes", "--json")
		if r.Code != 2 || r.Stdout != "" || !strings.Contains(r.Stderr, "--company-id") || f.count() != 0 {
			t.Errorf("--company-id %s: %+v, %d requests", v, r, f.count())
		}
	}
}

func TestWhenEveryDocumentFailsItExits1(t *testing.T) {
	e, f := newEnv(t)
	f.onCreate = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		w.WriteHeader(http.StatusUnprocessableEntity)
		io.WriteString(w, `{"error":{"message":"Invalid data"}}`)
		return true
	}
	r := e.Run("einvoice", "import", fixturePath(t, "basic-v2025.xml"), "--company-id", "123", "--yes", "--json")
	if r.Code != 1 || r.Stderr != "" || parseReport(t, r).Summary["failed"] != 1 {
		t.Fatalf("code %d, stderr %q", r.Code, r.Stderr)
	}
	r = e.Run("einvoice", "import", fixturePath(t, "basic-v2025.xml"), "--company-id", "123", "--yes")
	if r.Code != 1 || !strings.Contains(r.Stderr, "0 of 1 documents imported") {
		t.Errorf("human: code %d, stderr %q", r.Code, r.Stderr)
	}
}

func TestACreateAnswerThatIsNotJSONIsUnknownAndExits4(t *testing.T) {
	e, f := newEnv(t)
	f.onCreate = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html>Sign in</html>")
		return true
	}
	r := e.Run("einvoice", "import", fixturePath(t, "basic-v2025.xml"), "--company-id", "123", "--yes", "--json")
	if r.Code != 4 || r.Stderr != "" {
		t.Fatalf("code %d, stderr %q", r.Code, r.Stderr)
	}
	rep := parseReport(t, r)
	if it := rep.Items[0]; it.Outcome != "unknown" || it.Error["kind"] != "unknown_outcome" || rep.Summary["unknown"] != 1 {
		t.Errorf("item: %+v", it)
	}
	r = e.Run("einvoice", "import", fixturePath(t, "basic-v2025.xml"), "--company-id", "123", "--yes")
	if r.Code != 4 || !strings.Contains(r.Stderr, "Check in Fatture in Cloud whether basic-v2025.xml was created") {
		t.Errorf("human: code %d, stderr %q", r.Code, r.Stderr)
	}
}

func TestACreateAnswerWithANullIDIsCompleted(t *testing.T) {
	e, f := newEnv(t)
	f.onCreate = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		io.WriteString(w, `{"data":{"id":null}}`)
		return true
	}
	r := e.Run("einvoice", "import", fixturePath(t, "basic-v2025.xml"), "--company-id", "123", "--yes", "--json")
	if r.Code != 0 {
		t.Fatalf("code %d, stderr %q", r.Code, r.Stderr)
	}
	if it := parseReport(t, r).Items[0]; it.Outcome != "completed" || it.DocumentID != nil {
		t.Errorf("item: %+v", it)
	}
}

func TestSettingsFallBackToTheInfoListsWhenTheSettingsPathsAreGone(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		e, f := newEnv(t)
		f.settingsStatus = status
		r := e.Run("einvoice", "import", fixturePath(t, "basic-v2025.xml"), "--company-id", "123", "--yes", "--json")
		if r.Code != 0 {
			t.Fatalf("%d: code %d, stderr %q", status, r.Code, r.Stderr)
		}
		f.mu.Lock()
		info := map[string]string{}
		for _, rq := range f.requests {
			if strings.HasPrefix(rq.Path, "/c/123/info/") {
				info[rq.Path] = rq.RawQuery
			}
		}
		f.mu.Unlock()
		if info["/c/123/info/vat_types"] != "fieldset=detailed" || info["/c/123/info/payment_methods"] != "fieldset=detailed" {
			t.Errorf("%d: info requests %v", status, info)
		}
		var sent map[string]any
		json.Unmarshal(f.writes()[0].Body, &sent)
		if want := goldenPayload(t, "basic-v2025.xml"); !reflect.DeepEqual(sent, want) {
			t.Errorf("%d: payload differs from the one built with /settings", status)
		}
	}
}

func TestOtherSettingsErrorsDoNotFallBack(t *testing.T) {
	e, f := newEnv(t)
	f.settingsStatus = http.StatusForbidden
	r := e.Run("einvoice", "import", fixturePath(t, "basic-v2025.xml"), "--company-id", "123", "--dry-run", "--json")
	if r.Code != 3 {
		t.Fatalf("code %d, stderr %q", r.Code, r.Stderr)
	}
	if n := f.countPath("/c/123/info/vat_types") + f.countPath("/c/123/info/payment_methods"); n != 0 {
		t.Errorf("info requests: %d", n)
	}
}

// variant writes basic-v2025.xml with replacements to a temporary file.
func variant(t *testing.T, name string, repl ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "basic-v2025.xml"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	for i := 0; i < len(repl); i += 2 {
		if !strings.Contains(s, repl[i]) {
			t.Fatalf("variant %s: %q not found", name, repl[i])
		}
		s = strings.Replace(s, repl[i], repl[i+1], 1)
	}
	p := filepath.Join(t.TempDir(), name)
	os.WriteFile(p, []byte(s), 0o600)
	return p
}

func lastCreate(t *testing.T, f *fakeFIC) map[string]any {
	t.Helper()
	w := f.writes()
	if len(w) == 0 {
		t.Fatal("nothing was created")
	}
	var sent map[string]any
	json.Unmarshal(w[len(w)-1].Body, &sent)
	return sent["data"].(map[string]any)
}

func TestAClientWithASimilarNameAndAnotherTaxCodeIsNotReused(t *testing.T) {
	e, f := newEnv(t)
	f.clients = `{"data":[{"id":9,"name":"Mario Rossi","tax_code":"RSSMRA80A01H501U","vat_number":""}]}`
	p := variant(t, "rossi.xml",
		"<TipoDocumento>TD29</TipoDocumento>", "<TipoDocumento>TD01</TipoDocumento>",
		`<IdFiscaleIVA>
          <IdPaese>IT</IdPaese>
          <IdCodice>09876543210</IdCodice>
        </IdFiscaleIVA>
        <Anagrafica>
          <Denominazione>Cliente Demo S.p.A.</Denominazione>
        </Anagrafica>`, `<CodiceFiscale>RSSMRA85M41H501X</CodiceFiscale>
        <Anagrafica>
          <Nome>Maria</Nome><Cognome>Rossi</Cognome>
        </Anagrafica>`)
	r := e.Run("einvoice", "import", p, "--company-id", "123", "--yes", "--json")
	if r.Code != 0 {
		t.Fatalf("code %d, stderr %q", r.Code, r.Stderr)
	}
	if m := parseReport(t, r).Items[0].MatchedEntity; m != nil {
		t.Errorf("matched %v", m)
	}
	if ent := lastCreate(t, f)["entity"].(map[string]any); ent["id"] != nil || ent["tax_code"] != "RSSMRA85M41H501X" {
		t.Errorf("entity sent: %v", ent)
	}
}

func TestASellerWithOurNameAndAnotherVATIsNotOurCompany(t *testing.T) {
	e, f := newEnv(t)
	p := variant(t, "other-vat.xml", `<IdCodice>01234567890</IdCodice>
        </IdFiscaleIVA>
        <RegimeFiscale>`, `<IdCodice>55555555555</IdCodice>
        </IdFiscaleIVA>
        <RegimeFiscale>`)
	r := e.Run("einvoice", "import", p, "--company-id", "123", "--dry-run", "--json")
	if r.Code != 1 || parseReport(t, r).Items[0].Error["kind"] != "not_our_company" || len(f.writes()) != 0 {
		t.Errorf("code %d, stdout %s", r.Code, r.Stdout)
	}
}

// selfInvoiceVariant is a TD17 our company (the buyer) issues for a service
// bought from a German supplier.
func selfInvoiceVariant(t *testing.T) string {
	return variant(t, "td17.xml",
		"<TipoDocumento>TD29</TipoDocumento>", "<TipoDocumento>TD17</TipoDocumento>",
		`<IdPaese>IT</IdPaese>
          <IdCodice>01234567890</IdCodice>
        </IdFiscaleIVA>
        <RegimeFiscale>RF20</RegimeFiscale>
        <Anagrafica>
          <Denominazione>16bit S.r.l.</Denominazione>`, `<IdPaese>DE</IdPaese>
          <IdCodice>811111111</IdCodice>
        </IdFiscaleIVA>
        <RegimeFiscale>RF20</RegimeFiscale>
        <Anagrafica>
          <Denominazione>Hetzner Online GmbH</Denominazione>`,
		`<IdCodice>09876543210</IdCodice>
        </IdFiscaleIVA>
        <Anagrafica>
          <Denominazione>Cliente Demo S.p.A.</Denominazione>`, `<IdCodice>01234567890</IdCodice>
        </IdFiscaleIVA>
        <Anagrafica>
          <Denominazione>16bit S.r.l.</Denominazione>`)
}

func TestASelfInvoiceAsTheBuyerHasTheSupplierAsCounterparty(t *testing.T) {
	e, f := newEnv(t)
	r := e.Run("einvoice", "import", selfInvoiceVariant(t), "--company-id", "123", "--yes", "--json")
	if r.Code != 0 {
		t.Fatalf("code %d, stderr %q", r.Code, r.Stderr)
	}
	it := parseReport(t, r).Items[0]
	if it.Direction != "issued" || it.DocumentType != "self_supplier_invoice" || it.Counterparty != "Hetzner Online GmbH" {
		t.Errorf("item: %+v", it)
	}
	ent := lastCreate(t, f)["entity"].(map[string]any)
	if ent["name"] != "Hetzner Online GmbH" || ent["vat_number"] != "DE811111111" || ent["id"] != nil {
		t.Errorf("entity sent: %v", ent)
	}
	// The XML recipient code and PEC are ours, not the supplier's.
	for _, k := range []string{"ei_code", "certified_email", "e_invoice"} {
		if _, ok := ent[k]; ok {
			t.Errorf("entity has %s: %v", k, ent)
		}
	}
	if n := f.countPath("/c/123/entities/clients"); n != 0 {
		t.Errorf("searched clients %d times", n)
	}
	if n := f.countPath("/c/123/entities/suppliers"); n == 0 {
		t.Errorf("did not search suppliers")
	}
}

func TestASelfInvoiceFromAKnownSupplierSendsItsDataInline(t *testing.T) {
	e, f := newEnv(t)
	f.suppliers = `{"data":[{"id":42,"name":"Hetzner Online GmbH","vat_number":"DE811111111"}]}`
	r := e.Run("einvoice", "import", selfInvoiceVariant(t), "--company-id", "123", "--yes", "--json")
	if r.Code != 0 {
		t.Fatalf("code %d, stderr %q", r.Code, r.Stderr)
	}
	it := parseReport(t, r).Items[0]
	if it.MatchedEntity["type"] != "supplier" || it.MatchedEntity["id"] != 42.0 {
		t.Errorf("matched: %v", it.MatchedEntity)
	}
	found := false
	for _, w := range it.Warnings {
		found = found || strings.Contains(w, "supplier #42")
	}
	if !found {
		t.Errorf("warnings: %q", it.Warnings)
	}
	if ent := lastCreate(t, f)["entity"].(map[string]any); ent["id"] != nil || ent["name"] != "Hetzner Online GmbH" {
		t.Errorf("entity sent: %v", ent)
	}
}

func TestTheReportHasAttachmentMetadataInsteadOfContentAndNoToken(t *testing.T) {
	e, f := newEnv(t)
	for _, args := range [][]string{{"--dry-run"}, {"--yes"}} {
		r := e.Run(append([]string{"einvoice", "import", fixturePath(t, "advanced-features.xml"), "--company-id", "123", "--json"}, args...)...)
		if r.Code != 0 {
			t.Fatalf("%v: code %d, stderr %q", args, r.Code, r.Stderr)
		}
		for _, s := range []string{"SGVsbG8gRklD", "attachment_token", "TOK", "content_base64"} {
			if strings.Contains(r.Stdout, s) {
				t.Errorf("%v: the report contains %q", args, s)
			}
		}
		doc := parseReport(t, r).Documents[0]
		att := doc["attachments"].([]any)[0].(map[string]any)
		want := map[string]any{"name": "memo.txt", "format": "TXT", "description": "Memo", "size": 9.0,
			"sha256": "39512bc29462dd0aef7e428cf1b0792532812669eb0ede265ef97411484f697f"}
		if !reflect.DeepEqual(att, want) {
			t.Errorf("%v: attachment %v", args, att)
		}
		allegati := doc["payload"].(map[string]any)["data"].(map[string]any)["ei_raw"].(map[string]any)["FatturaElettronicaBody"].(map[string]any)["Allegati"].(map[string]any)
		if allegati["Attachment"] != "[omitted]" || allegati["NomeAttachment"] != "memo.txt" {
			t.Errorf("%v: ei_raw Allegati %v", args, allegati)
		}
	}
	// The document still goes out with its attachment and the token.
	var sent map[string]any
	json.Unmarshal(lastCreateBody(t, f), &sent)
	data := sent["data"].(map[string]any)
	allegati := data["ei_raw"].(map[string]any)["FatturaElettronicaBody"].(map[string]any)["Allegati"].(map[string]any)
	if data["attachment_token"] != "TOK" || allegati["Attachment"] != "SGVsbG8gRklD" {
		t.Errorf("sent: token %v, attachment %v", data["attachment_token"], allegati["Attachment"])
	}
}

func lastCreateBody(t *testing.T, f *fakeFIC) []byte {
	t.Helper()
	w := f.writes()
	if len(w) == 0 {
		t.Fatal("nothing was created")
	}
	return w[len(w)-1].Body
}

func TestTheReportOmitsTheContentOfSeveralAttachments(t *testing.T) {
	e, _ := newEnv(t)
	data, _ := os.ReadFile(filepath.Join("testdata", "advanced-features.xml"))
	two := strings.Replace(string(data), "</Allegati>", "</Allegati>\n    <Allegati><NomeAttachment>b.txt</NomeAttachment><Attachment>QkJC</Attachment></Allegati>", 1)
	p := filepath.Join(t.TempDir(), "two.xml")
	os.WriteFile(p, []byte(two), 0o600)
	r := e.Run("einvoice", "import", p, "--company-id", "123", "--dry-run", "--json")
	if r.Code != 0 || strings.Contains(r.Stdout, "SGVsbG8gRklD") || strings.Contains(r.Stdout, "QkJC") {
		t.Fatalf("code %d, stdout %s", r.Code, r.Stdout)
	}
	if n := len(parseReport(t, r).Documents[0]["attachments"].([]any)); n != 2 {
		t.Errorf("attachments: %d", n)
	}
}

// Final review A10: an answer with something after the JSON, or without the
// created document's id, is not the API's answer: the outcome is unknown.
func TestACreateAnswerThatIsNotExactlyTheAPIsIsUnknown(t *testing.T) {
	for _, body := range []string{`{"data":{"id":12}}x`, `{"data":{"id":12}}{"data":{"id":13}}`, `{}`, `{"data":{}}`, `{"data":null}`} {
		e, f := newEnv(t)
		f.onCreate = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
			io.WriteString(w, body)
			return true
		}
		r := e.Run("einvoice", "import", fixturePath(t, "basic-v2025.xml"), "--company-id", "123", "--yes", "--json")
		if r.Code != 4 {
			t.Fatalf("%s: code %d, stderr %q", body, r.Code, r.Stderr)
		}
		if it := parseReport(t, r).Items[0]; it.Outcome != "unknown" {
			t.Errorf("%s: item %+v", body, it)
		}
	}
}
