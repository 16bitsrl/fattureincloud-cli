package apicmd_test

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16bitsrl/fattureincloud-cli/internal/clitest"
)

// signedIn returns an environment with a token and a default company.
func signedIn(t *testing.T) (*clitest.Env, *http.ServeMux) {
	t.Helper()
	e := clitest.New(t)
	mux := e.Serve()
	e.Vars["FIC_TOKEN"] = "test-token"
	e.Vars["FIC_COMPANY_ID"] = "42"
	return e, mux
}

// signedInWithScopes stores a sign-in that knows its granted scopes.
func signedInWithScopes(t *testing.T, scopes ...string) (*clitest.Env, *http.ServeMux) {
	t.Helper()
	e := clitest.New(t)
	mux := e.Serve()
	dir := e.ConfigDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	auth, _ := json.Marshal(map[string]any{"access_token": "AT", "user_email": "m@example.com", "scopes": scopes})
	os.WriteFile(filepath.Join(dir, "auth.json"), auth, 0o600)
	os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"company_id": 42}`), 0o644)
	return e, mux
}

func jsonError(t *testing.T, stderr string) map[string]any {
	t.Helper()
	var env struct{ Error map[string]any }
	if err := json.Unmarshal([]byte(stderr), &env); err != nil || env.Error == nil {
		t.Fatalf("stderr is not one JSON error: %q", stderr)
	}
	return env.Error
}

func TestListCommandUsesTheDefaultCompanyAndQueryOptions(t *testing.T) {
	e, mux := signedIn(t)
	var gotQuery, gotAuth string
	mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		gotAuth = r.Header.Get("Authorization")
		io.WriteString(w, `{"data":[{"id":1,"name":"Rossi"}],"current_page":1,"last_page":1}`)
	})
	r := e.Run("api", "list-clients", "--fields", "id,name", "--per-page", "10", "--fieldset", "basic")
	if r.Code != 0 || r.Stderr != "" {
		t.Fatalf("got %+v", r)
	}
	if gotQuery != "fields=id%2Cname&fieldset=basic&per_page=10" || gotAuth != "Bearer test-token" {
		t.Fatalf("query %q auth %q", gotQuery, gotAuth)
	}
	// Piped: compact JSON, key order kept.
	if r.Stdout != `{"data":[{"id":1,"name":"Rossi"}],"current_page":1,"last_page":1}`+"\n" {
		t.Fatalf("stdout %q", r.Stdout)
	}
}

func TestPathParametersAreSubstitutedAndCompanyCanBeOverridden(t *testing.T) {
	e, mux := signedIn(t)
	mux.HandleFunc("GET /c/7/entities/clients/99", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":{"id":99}}`)
	})
	r := e.Run("api", "get-client", "--company-id", "7", "--client-id", "99")
	if r.Code != 0 || !strings.Contains(r.Stdout, `"id":99`) {
		t.Fatalf("got %+v", r)
	}
}

func TestMissingRequiredPathParameterIsAUsageError(t *testing.T) {
	e, _ := signedIn(t)
	r := e.Run("api", "get-client", "--json")
	if r.Code != 2 || r.Stdout != "" {
		t.Fatalf("got %+v", r)
	}
	if err := jsonError(t, r.Stderr); !strings.Contains(err["message"].(string), "client-id") {
		t.Fatalf("error %v", err)
	}
}

func TestInvalidEnumValueListsTheValidOnes(t *testing.T) {
	e, _ := signedIn(t)
	r := e.Run("api", "list-issued-documents", "--type", "invoices")
	if r.Code != 2 || !strings.Contains(r.Stderr, "invoice|quote") {
		t.Fatalf("got %+v", r)
	}
}

func TestFieldsAreSentAsAJSONBody(t *testing.T) {
	e, mux := signedIn(t)
	var body map[string]any
	mux.HandleFunc("POST /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("content type %q", r.Header.Get("Content-Type"))
		}
		json.NewDecoder(r.Body).Decode(&body)
		io.WriteString(w, `{"data":{"id":5}}`)
	})
	r := e.Run("api", "create-client", "--field", "name=Rossi", "--field", "data[name]=Rossi S.r.l.", "--field", "data[type]=company")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	want := `{"data":{"name":"Rossi S.r.l.","type":"company"},"name":"Rossi"}`
	if got, _ := json.Marshal(body); string(got) != want {
		t.Fatalf("body %s", got)
	}
}

func TestInputFromAFileAndFromStdin(t *testing.T) {
	e, mux := signedIn(t)
	var bodies []string
	mux.HandleFunc("POST /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		io.WriteString(w, `{"data":{"id":5}}`)
	})
	file := filepath.Join(t.TempDir(), "client.json")
	os.WriteFile(file, []byte(`{"data":{"name":"Da file"}}`), 0o644)
	if r := e.Run("api", "create-client", "--input", "@"+file); r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	if r := e.RunStdin(`{"data":{"name":"Da stdin"}}`, "api", "create-client", "--input", "@-"); r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	if len(bodies) != 2 || !strings.Contains(bodies[0], "Da file") || !strings.Contains(bodies[1], "Da stdin") {
		t.Fatalf("bodies %q", bodies)
	}
}

func TestMalformedInputUnderJSONIsOneJSONError(t *testing.T) {
	e, mux := signedIn(t)
	var calls atomic.Int32
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	r := e.Run("api", "create-client", "--input", `{"data": `, "--json")
	if r.Code != 2 || r.Stdout != "" || calls.Load() != 0 {
		t.Fatalf("got %+v (calls %d)", r, calls.Load())
	}
	if err := jsonError(t, r.Stderr); err["kind"] != "usage" {
		t.Fatalf("error %v", err)
	}
	if strings.Count(strings.TrimSpace(r.Stderr), "\n") != 0 {
		t.Fatalf("more than one line on stderr: %q", r.Stderr)
	}
}

func TestInputAndFieldCannotBeCombined(t *testing.T) {
	e, _ := signedIn(t)
	r := e.Run("api", "create-client", "--input", `{}`, "--field", "a=b")
	if r.Code != 2 {
		t.Fatalf("got %+v", r)
	}
}

func TestFileFieldsAreUploadedAsMultipart(t *testing.T) {
	e, mux := signedIn(t)
	var filename, content, ctype string
	mux.HandleFunc("POST /c/42/issued_documents/attachment", func(w http.ResponseWriter, r *http.Request) {
		ctype = r.Header.Get("Content-Type")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("multipart: %v", err)
			return
		}
		filename = r.FormValue("filename")
		f, hdr, err := r.FormFile("attachment")
		if err != nil {
			t.Errorf("file: %v", err)
			return
		}
		b, _ := io.ReadAll(f)
		content = string(b) + "|" + hdr.Filename
		io.WriteString(w, `{"data":{"attachment_token":"tok"}}`)
	})
	file := filepath.Join(t.TempDir(), "fattura.pdf")
	os.WriteFile(file, []byte("%PDF-1.4"), 0o644)
	r := e.Run("api", "upload-issued-document-attachment", "--field", "filename=fattura.pdf", "--field", "attachment=@"+file)
	if r.Code != 0 || !strings.Contains(r.Stdout, "attachment_token") {
		t.Fatalf("got %+v", r)
	}
	if !strings.HasPrefix(ctype, "multipart/form-data") || filename != "fattura.pdf" || content != "%PDF-1.4|fattura.pdf" {
		t.Fatalf("ctype %q filename %q content %q", ctype, filename, content)
	}
}

func TestAllFetchesEveryPageAndMergesThem(t *testing.T) {
	e, mux := signedIn(t)
	var pages []string
	mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		pages = append(pages, page+"/"+r.URL.Query().Get("per_page"))
		switch page {
		case "1":
			io.WriteString(w, `{"data":[{"id":1},{"id":2}],"current_page":1,"last_page":2,"total":3,"next_page_url":"/c/42/entities/clients?page=2"}`)
		case "2":
			io.WriteString(w, `{"data":[{"id":3}],"current_page":2,"last_page":2,"total":3,"next_page_url":null}`)
		default:
			t.Errorf("unexpected page %q", page)
		}
	})
	r := e.Run("api", "list-clients", "--all")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	var out struct {
		Data  []map[string]any `json:"data"`
		Total int              `json:"total"`
		Count int              `json:"count"`
	}
	if err := json.Unmarshal([]byte(r.Stdout), &out); err != nil {
		t.Fatalf("stdout %q", r.Stdout)
	}
	if len(out.Data) != 3 || out.Total != 3 || out.Count != 3 || strings.Join(pages, ",") != "1/100,2/100" {
		t.Fatalf("out %+v pages %v", out, pages)
	}

	// --limit stops early and says how many it returned.
	pages = nil
	r = e.Run("api", "list-clients", "--limit", "1", "--jq", ".count")
	if r.Code != 0 || r.Stdout != "1\n" || len(pages) != 1 {
		t.Fatalf("got %+v pages %v", r, pages)
	}
}

func TestJQFiltersTheResult(t *testing.T) {
	e, mux := signedIn(t)
	mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"id":1,"name":"Rossi"},{"id":2,"name":"Bianchi"}]}`)
	})
	r := e.Run("api", "list-clients", "--jq", ".data[].name")
	if r.Code != 0 || r.Stdout != "Rossi\nBianchi\n" {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("api", "list-clients", "--jq", ".data[0]")
	if r.Code != 0 || r.Stdout != `{"id":1,"name":"Rossi"}`+"\n" {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("api", "list-clients", "--jq", ".data[", "--json")
	if r.Code != 2 || r.Stdout != "" {
		t.Fatalf("got %+v", r)
	}
	jsonError(t, r.Stderr)
}

func TestMissingScopeStopsBeforeCallingTheAPI(t *testing.T) {
	e, mux := signedInWithScopes(t, "entity.clients:r")
	var calls atomic.Int32
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	r := e.Run("api", "list-issued-documents", "--type", "invoice", "--json")
	if r.Code != 3 || r.Stdout != "" || calls.Load() != 0 {
		t.Fatalf("got %+v", r)
	}
	err := jsonError(t, r.Stderr)
	if err["kind"] != "missing_scope" || err["message"] != "Missing permission: this command needs issued_documents.invoices:r." ||
		!strings.Contains(err["hint"].(string), "fic auth grant issued_documents.invoices:r") {
		t.Fatalf("error %v", err)
	}
	if req, _ := err["required_scopes"].([]any); len(req) != 1 || req[0] != "issued_documents.invoices:r" {
		t.Fatalf("required_scopes %v", err["required_scopes"])
	}

	// The document type can also come from --input data.type.
	r = e.Run("api", "create-issued-document", "--input", `{"data":{"type":"quote"}}`, "--json")
	if r.Code != 3 || !strings.Contains(r.Stderr, "issued_documents.quotes:a") {
		t.Fatalf("got %+v", r)
	}

	// A granted scope lets the call through.
	mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"data":[]}`) })
	if r := e.Run("api", "list-clients"); r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
}

func TestDeleteNeedsYesWithoutATerminal(t *testing.T) {
	e, mux := signedIn(t)
	var calls atomic.Int32
	mux.HandleFunc("DELETE /c/42/entities/clients/9", func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	r := e.Run("api", "delete-client", "--client-id", "9")
	if r.Code != 2 || calls.Load() != 0 || !strings.Contains(r.Stderr, "fic api delete-client --client-id 9 --yes") {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("api", "delete-client", "--client-id", "9", "--json")
	if r.Code != 2 || calls.Load() != 0 || jsonError(t, r.Stderr)["kind"] != "input_required" {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("api", "delete-client", "--client-id", "9", "--yes")
	if r.Code != 0 || calls.Load() != 1 {
		t.Fatalf("got %+v", r)
	}
}

func TestDeclinedConfirmationExits1(t *testing.T) {
	e, mux := signedIn(t)
	e.TTY = true
	var calls atomic.Int32
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	r := e.RunStdin("n\n", "api", "send-e-invoice", "--document-id", "3", "--input", `{"data":{}}`)
	if r.Code != 1 || calls.Load() != 0 {
		t.Fatalf("got %+v", r)
	}
}

func TestDryRunPrintsTheRequestAndSendsNothing(t *testing.T) {
	e, mux := signedIn(t)
	var calls atomic.Int32
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	r := e.Run("api", "delete-client", "--client-id", "9", "--dry-run")
	if r.Code != 0 || calls.Load() != 0 {
		t.Fatalf("got %+v", r)
	}
	var req map[string]any
	if err := json.Unmarshal([]byte(r.Stdout), &req); err != nil || req["method"] != "DELETE" || !strings.HasSuffix(req["url"].(string), "/c/42/entities/clients/9") {
		t.Fatalf("stdout %q", r.Stdout)
	}
	r = e.Run("api", "create-client", "--field", "data[name]=Rossi", "--dry-run")
	if r.Code != 0 || !strings.Contains(r.Stdout, `"body":{"data":{"name":"Rossi"}}`) {
		t.Fatalf("got %+v", r)
	}
}

func TestUnauthorizedIsExit3WithTheSignInHint(t *testing.T) {
	e, mux := signedIn(t)
	mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		io.WriteString(w, `{"error":{"message":"Unauthorized"}}`)
	})
	r := e.Run("api", "list-clients")
	if r.Code != 3 || r.Stdout != "" || !strings.Contains(r.Stderr, "FIC_TOKEN was rejected") {
		t.Fatalf("got %+v", r)
	}
}

func TestAPIErrorUnderJSONCarriesTheBody(t *testing.T) {
	e, mux := signedIn(t)
	mux.HandleFunc("POST /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(422)
		io.WriteString(w, `{"error":{"message":"Invalid","validation_result":{"data.name":["required"]}}}`)
	})
	r := e.Run("api", "create-client", "--input", `{"data":{}}`, "--json")
	if r.Code != 1 || r.Stdout != "" {
		t.Fatalf("got %+v", r)
	}
	err := jsonError(t, r.Stderr)
	if err["status"] != float64(422) || err["api_error"] == nil || !strings.Contains(err["message"].(string), "data.name: required") {
		t.Fatalf("error %v", err)
	}
}

func TestRateLimitIsRetriedAfterRetryAfter(t *testing.T) {
	e, mux := signedIn(t)
	var calls atomic.Int32
	mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			return
		}
		io.WriteString(w, `{"data":[]}`)
	})
	r := e.Run("api", "list-clients")
	if r.Code != 0 || calls.Load() != 2 || r.Stdout != `{"data":[]}`+"\n" {
		t.Fatalf("got %+v calls %d", r, calls.Load())
	}
}

func TestLegacyColonNamesStillWork(t *testing.T) {
	e, mux := signedIn(t)
	mux.HandleFunc("GET /c/1/entities/clients", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"data":[]}`) })
	r := e.Run("api:list-clients", "--company-id=1")
	if r.Code != 0 || r.Stdout != `{"data":[]}`+"\n" {
		t.Fatalf("got %+v", r)
	}
	// 1.x flags are still accepted.
	r = e.Run("api:list-clients", "--company-id=1", "--json", "--minify")
	if r.Code != 0 || r.Stdout != `{"data":[]}`+"\n" {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("api:list-clients", "--company-id=1", "--yaml")
	if r.Code != 0 || r.Stdout != "data: []\n" {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("--color", "never", "api:list-clients", "--company-id=1", "--json")
	if r.Code != 0 || r.Stdout != `{"data":[]}`+"\n" {
		t.Fatalf("after a global flag with a value: %+v", r)
	}
	r = e.Run("api:list-clients", "--company-id=1", "-H")
	if r.Code != 0 || !strings.HasPrefix(r.Stdout, "HTTP 200") || !strings.Contains(r.Stdout, "Content-Type:") {
		t.Fatalf("got %+v", r)
	}
}

func TestNonJSONAnswersArePrintedAsIs(t *testing.T) {
	e, mux := signedIn(t)
	mux.HandleFunc("GET /c/42/issued_documents/3/e_invoice/xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/xml")
		io.WriteString(w, "<xml/>")
	})
	r := e.Run("api", "get-e-invoice-xml", "--document-id", "3")
	if r.Code != 0 || r.Stdout != "<xml/>\n" || !strings.Contains(r.Stderr, "Response is not JSON (content-type: text/xml") {
		t.Fatalf("got %+v", r)
	}
}

func TestAPIListFiltersOperations(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("api", "list", "f24", "--json")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	var ops []map[string]any
	if err := json.Unmarshal([]byte(r.Stdout), &ops); err != nil || len(ops) != 7 {
		t.Fatalf("ops %d %q", len(ops), r.Stdout)
	}
	if ops[0]["command"] != "list-f24" || ops[0]["method"] != "GET" || ops[0]["path"] != "/c/{company_id}/taxes" {
		t.Fatalf("first %v", ops[0])
	}
	r = e.Run("api:list")
	if r.Code != 0 || strings.Count(r.Stdout, "\n") != 123 || !strings.Contains(r.Stdout, "GET\tlist-clients\t/c/{company_id}/entities/clients\tList Clients\n") {
		t.Fatalf("got %d lines: %q", strings.Count(r.Stdout, "\n"), r.Stdout[:200])
	}
}

func TestOperationHelpShowsMethodPathEnumsAndExample(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("api", "list-issued-documents", "--help")
	for _, want := range []string{"List Issued Documents", "GET /c/{company_id}/issued_documents", "--type invoice|quote|proforma|receipt|...", "self_supplier_invoice", "fic api list-issued-documents --type invoice", "--company-id"} {
		if !strings.Contains(r.Stdout, want) {
			t.Errorf("help lacks %q:\n%s", want, r.Stdout)
		}
	}
}

func TestCompletionOfOperationsAndEnumValues(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("__complete", "api", "list-issued")
	if !strings.Contains(r.Stdout, "list-issued-documents") {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("__complete", "api", "list-issued-documents", "--type", "")
	if !strings.Contains(r.Stdout, "credit_note") {
		t.Fatalf("got %+v", r)
	}
}

func TestRawPathRequests(t *testing.T) {
	e, mux := signedIn(t)
	var gotQuery string
	mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		io.WriteString(w, `{"data":[]}`)
	})
	var posted string
	mux.HandleFunc("POST /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		posted = string(b)
		io.WriteString(w, `{"data":{"id":1}}`)
	})
	r := e.Run("api", "/c/{company_id}/entities/clients", "--query", "per_page=5")
	if r.Code != 0 || gotQuery != "per_page=5" || r.Stdout != `{"data":[]}`+"\n" {
		t.Fatalf("got %+v query %q", r, gotQuery)
	}
	// A body makes it a POST, which needs confirmation.
	r = e.Run("api", "/c/42/entities/clients", "-d", `{"data":{"name":"X"}}`)
	if r.Code != 2 || posted != "" || !strings.Contains(r.Stderr, "--yes") {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("api", "/c/42/entities/clients", "-d", `{"data":{"name":"X"}}`, "--yes")
	if r.Code != 0 || posted != `{"data":{"name":"X"}}` {
		t.Fatalf("got %+v posted %q", r, posted)
	}
	r = e.Run("api", "https://evil.example/x", "--json")
	if r.Code != 2 || jsonError(t, r.Stderr)["kind"] != "usage" {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("api", "list-clientz")
	if r.Code != 2 || !strings.Contains(r.Stderr, "list-clients") {
		t.Fatalf("got %+v", r)
	}
}

func TestConfirmedOnATerminalTheDeleteIsSent(t *testing.T) {
	e, mux := signedIn(t)
	e.TTY = true
	var calls atomic.Int32
	mux.HandleFunc("DELETE /c/42/entities/clients/9", func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	r := e.RunStdin("y\n", "api", "delete-client", "--client-id", "9")
	if r.Code != 0 || calls.Load() != 1 || !strings.Contains(r.Stderr, "[y/N]") {
		t.Fatalf("got %+v", r)
	}
}

func TestOneCallReadsTheKeychainOnce(t *testing.T) {
	e := clitest.New(t)
	mux := e.Serve()
	dir := e.ConfigDir()
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"schema_version":2,"credential_store":"keyring","session_id":"s1","keyring_account":"`+e.KeyringAccount()+`","user_email":"m@example.com","scopes":["entity.clients:r"]}`), 0o600)
	os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"company_id": 42}`), 0o644)
	e.Keyring.Set(e.KeyringAccount(), `{"access_token":"AT","session_id":"s1"}`)
	mux.HandleFunc("GET /c/42/entities/clients/1", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":{"id":1}}`)
	})
	r := e.Run("api", "get-client", "--client-id", "1")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	if n := e.Keyring.Gets; n != 1 {
		t.Fatalf("keychain read %d times", n)
	}
}

func TestSignInIsCheckedBeforeAskingToConfirm(t *testing.T) {
	for _, args := range [][]string{
		{"api", "delete-client", "--company-id", "42", "--client-id", "9"},
		{"api", "/c/42/entities/clients/9", "-X", "DELETE"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			e := clitest.New(t)
			e.Serve()
			r := e.Run(append(args, "--json")...)
			if r.Code != 3 || jsonError(t, r.Stderr)["kind"] != "unauthenticated" {
				t.Fatalf("got %+v", r)
			}
			e.TTY = true
			r = e.RunStdin("y\n", args...)
			if r.Code != 3 || strings.Contains(r.Stderr, "[y/N]") {
				t.Fatalf("asked before the sign-in check: %+v", r)
			}
		})
	}
}

func TestCompanyTokensAreRedactedInTheUserCompaniesAnswer(t *testing.T) {
	e, mux := signedIn(t)
	mux.HandleFunc("GET /user/companies", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":{"companies":[{"id":42,"type":"accountant","access_token":"tok-42","controlled_companies":[{"id":123,"access_token" : "tok-123","name":"a \"access_token\": \"x\""},{"id":7,"access_token":null}]}]}}`)
	})
	want := `{"data":{"companies":[{"id":42,"type":"accountant","access_token":"[redacted]","controlled_companies":[{"id":123,"access_token":"[redacted]","name":"a \"access_token\": \"x\""},{"id":7,"access_token":null}]}]}}` + "\n"
	for _, args := range [][]string{{"api", "list-user-companies"}, {"api", "/user/companies"}, {"api", "/user/companies?x=1"}} {
		r := e.Run(args...)
		if r.Code != 0 || r.Stdout != want {
			t.Errorf("%v: got %+v", args, r)
		}
	}
	r := e.Run("api", "list-user-companies", "--jq", ".data.companies[0].access_token")
	if r.Code != 0 || strings.Contains(r.Stdout, "tok-") {
		t.Errorf("jq: %+v", r)
	}
}

// Final review A2: the tokens leaked through a fragment or a trailing slash
// in the path, after a redirect on the same origin, and in an error body.
func TestCompanyTokensAreRedactedWhateverThePathLooksLike(t *testing.T) {
	e, mux := signedIn(t)
	companies := `{"data":{"companies":[{"id":42,"access_token":"tok-42","controlled_companies":[{"id":123,"access_token":"tok-123"}]}]}}`
	mux.HandleFunc("GET /user/companies", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, companies)
	})
	mux.HandleFunc("GET /user/companies/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, companies)
	})
	mux.HandleFunc("GET /moved", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/user/companies", http.StatusFound)
	})
	for _, args := range [][]string{
		{"api", "/user/companies#foo", "--json"},
		{"api", "/user/companies/", "--json"},
		{"api", "/user/companies/?x=1#foo", "--json"},
		{"api", "/moved", "--json"},
	} {
		r := e.Run(args...)
		if r.Code != 0 || strings.Contains(r.Stdout, "tok-") || strings.Count(r.Stdout, `"access_token":"[redacted]"`) != 2 {
			t.Errorf("%v: got %+v", args, r)
		}
	}

	e2, mux2 := signedIn(t)
	mux2.HandleFunc("GET /user/companies", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"error":{"message":"no"},"data":{"companies":[{"id":42,"access_token":"tok-42"}]}}`)
	})
	for _, args := range [][]string{{"api", "/user/companies#x", "--json"}, {"api", "list-user-companies", "--json"}} {
		r := e2.Run(args...)
		if r.Code == 0 || strings.Contains(r.Stderr+r.Stdout, "tok-") || !strings.Contains(r.Stderr, `"access_token":"[redacted]"`) {
			t.Errorf("%v: got %+v", args, r)
		}
	}
}
