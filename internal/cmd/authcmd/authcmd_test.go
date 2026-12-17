package authcmd_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/16bitsrl/fattureincloud-cli/internal/clitest"
)

// fakeAPI is a scripted Fatture in Cloud: device code, token answers in
// sequence, user info and companies.
type fakeAPI struct {
	mu        sync.Mutex
	tokens    []tokenAnswer
	requests  []map[string]string // JSON bodies sent to /oauth/token
	device    []map[string]string // JSON bodies sent to /oauth/device
	companies string
	auths     []string // Authorization headers of /user/* calls
	// onToken, when set, runs after each answer of /oauth/token.
	onToken func()
}

type tokenAnswer struct {
	status int
	body   string
}

func pending() tokenAnswer { return tokenAnswer{400, `{"error":"authorization_pending"}`} }
func granted(at, rt string) tokenAnswer {
	return tokenAnswer{200, `{"access_token":"` + at + `","refresh_token":"` + rt + `","token_type":"bearer","expires_in":86400}`}
}

func newEnv(t *testing.T, f *fakeAPI) *clitest.Env {
	t.Helper()
	e := clitest.New(t)
	mux := e.Serve()
	e.Vars["FIC_POLL_INTERVAL_MS"] = "1"
	if f.companies == "" {
		f.companies = `[{"id":42,"name":"Rossi Srl","vat_number":"IT01234567890","type":"company"}]`
	}
	mux.HandleFunc("POST /oauth/device", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.device = append(f.device, body)
		f.mu.Unlock()
		io.WriteString(w, `{"data":{"device_code":"secret-device-code","user_code":"ABCD-1234","verification_uri":"https://fattureincloud.it/connetti","interval":1,"expires_in":300}}`)
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.requests = append(f.requests, body)
		ans := tokenAnswer{400, `{"error":"invalid_grant","error_description":"no more answers"}`}
		if len(f.tokens) > 0 {
			ans, f.tokens = f.tokens[0], f.tokens[1:]
		}
		f.mu.Unlock()
		if f.onToken != nil {
			f.onToken()
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(ans.status)
		io.WriteString(w, ans.body)
	})
	mux.HandleFunc("GET /user/info", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.mu.Unlock()
		if r.Header.Get("Authorization") == "Bearer bad-token" {
			w.WriteHeader(401)
			io.WriteString(w, `{"error":{"message":"Unauthorized"}}`)
			return
		}
		w.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
		io.WriteString(w, `{"data":{"name":"Mario","surname":"Rossi","email":"mario@example.com"}}`)
	})
	mux.HandleFunc("GET /user/companies", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":{"companies":`+f.companies+`}}`)
	})
	return e
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return m
}

func authFile(e *clitest.Env) string   { return filepath.Join(e.ConfigDir(), "auth.json") }
func configFile(e *clitest.Env) string { return filepath.Join(e.ConfigDir(), "config.json") }

func TestDeviceCodeLoginSignsInReadOnlyAndChoosesTheOnlyCompany(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{pending(), {400, `{"error":"slow_down"}`}, granted("device-token", "device-refresh")}}
	e := newEnv(t, f)
	r := e.Run("auth", "login")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	if r.Stdout != "" {
		t.Fatalf("human login wrote on stdout: %q", r.Stdout)
	}
	for _, want := range []string{"https://fattureincloud.it/connetti", "ABCD-1234", "Signed in as Mario Rossi (mario@example.com)", "Rossi Srl (ID 42)"} {
		if !strings.Contains(r.Stderr, want) {
			t.Errorf("stderr misses %q:\n%s", want, r.Stderr)
		}
	}
	if len(e.Browser) != 0 {
		t.Errorf("opened a browser without a terminal: %v", e.Browser)
	}
	if len(f.device) != 1 || f.device[0]["client_id"] != "m0FcQvQzJgkCegfxhaEqjESuQvZ9KONR" ||
		!strings.Contains(f.device[0]["scope"], "entity.clients:r") || strings.Contains(f.device[0]["scope"], ":a") {
		t.Errorf("device request: %v", f.device)
	}
	if len(f.requests) != 3 {
		t.Fatalf("polls: %d", len(f.requests))
	}
	last := f.requests[2]
	if last["grant_type"] != "urn:ietf:params:oauth:grant-type:device_code" || last["device_code"] != "secret-device-code" || last["client_secret"] != "" {
		t.Errorf("token request: %v", last)
	}
	md := readJSON(t, authFile(e))
	if md["credential_store"] != "keyring" || md["access_token"] != nil || md["user_email"] != "mario@example.com" || md["client_secret"] != nil {
		t.Errorf("auth.json: %v", md)
	}
	if md["expires_at"] == nil {
		t.Errorf("expires_at not saved: %v", md)
	}
	if v, err := e.Keyring.Get(e.KeyringAccount()); err != nil || !strings.Contains(v, "device-token") || !strings.Contains(v, "device-refresh") {
		t.Errorf("keychain: %q %v", v, err)
	}
	if cfg := readJSON(t, configFile(e)); cfg["company_id"] != float64(42) {
		t.Errorf("config: %v", cfg)
	}
}

func TestDeviceCodeLoginUnderJSONPrintsInstructionsAsOneJSONLineOnStderr(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{granted("at", "rt")}}
	e := newEnv(t, f)
	r := e.Run("auth", "login", "--json", "--grant", "issued_documents.invoices:a")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	lines := strings.Split(strings.TrimSpace(r.Stderr), "\n")
	if len(lines) != 1 {
		t.Fatalf("stderr must be one JSON line, got %q", r.Stderr)
	}
	var instr map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &instr); err != nil || instr["user_code"] != "ABCD-1234" || instr["verification_uri"] != "https://fattureincloud.it/connetti" || instr["expires_in"] != float64(300) {
		t.Fatalf("instructions: %q", lines[0])
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(r.Stdout), &out); err != nil {
		t.Fatalf("stdout: %q", r.Stdout)
	}
	if out["user_email"] != "mario@example.com" || out["company_id"] != float64(42) || out["credential_store"] != "keyring" {
		t.Errorf("result: %v", out)
	}
	scopes, _ := out["scopes"].([]any)
	var hasWrite, hasReadInvoices bool
	for _, s := range scopes {
		hasWrite = hasWrite || s == "issued_documents.invoices:a"
		hasReadInvoices = hasReadInvoices || s == "issued_documents.invoices:r"
	}
	if !hasWrite || hasReadInvoices {
		t.Errorf("scopes: %v", scopes)
	}
}

func TestDeviceCodeLoginStopsWhenAccessIsDenied(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{{400, `{"error":"access_denied"}`}}}
	e := newEnv(t, f)
	r := e.Run("auth", "login", "--no-browser")
	if r.Code != 1 || !strings.Contains(r.Stderr, "denied") {
		t.Fatalf("got %+v", r)
	}
	if _, err := os.Stat(authFile(e)); !os.IsNotExist(err) {
		t.Fatalf("auth.json written after a denial")
	}
}

func TestDeviceCodeLoginReportsAnExpiredCode(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{{400, `{"error":"expired_token"}`}}}
	e := newEnv(t, f)
	r := e.Run("auth", "login", "--json")
	if r.Code != 1 || r.Stdout != "" || !strings.Contains(r.Stderr, "expired") {
		t.Fatalf("got %+v", r)
	}
}

func TestUnknownScopeIsAUsageErrorListingTheValidOnes(t *testing.T) {
	e := newEnv(t, &fakeAPI{})
	r := e.Run("auth", "login", "--grant", "entity.clients:a,nope:x")
	if r.Code != 2 || !strings.Contains(r.Stderr, "nope:x") || !strings.Contains(r.Stderr, "issued_documents.invoices:a") {
		t.Fatalf("got %+v", r)
	}
}

func TestLoginWithTokenFromStdinValidatesAndSavesWithUnknownScopes(t *testing.T) {
	f := &fakeAPI{companies: `[{"id":1,"name":"Uno"},{"id":2,"name":"Due"}]`}
	e := newEnv(t, f)
	r := e.RunStdin("manual-token\n", "auth", "login", "--with-token")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	if !strings.Contains(r.Stderr, "fic company set COMPANY_ID") || !strings.Contains(r.Stderr, "Due") {
		t.Errorf("several companies not listed: %s", r.Stderr)
	}
	if _, err := os.Stat(configFile(e)); !os.IsNotExist(err) {
		t.Errorf("a company was chosen without asking")
	}
	md := readJSON(t, authFile(e))
	if md["scopes"] != nil || md["client_id"] != nil || md["expires_at"] != nil {
		t.Errorf("auth.json: %v", md)
	}
	r = e.Run("auth", "status", "--json")
	var s map[string]any
	json.Unmarshal([]byte(r.Stdout), &s)
	if s["authenticated"] != true || s["scopes"] != nil || s["has_refresh_token"] != false || s["token_from"] != "keyring" || s["expires_at"] != nil {
		t.Errorf("status: %v", s)
	}
}

func TestLoginWithAnInvalidTokenExitsWithTheAuthCode(t *testing.T) {
	e := newEnv(t, &fakeAPI{})
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "tok"), []byte("bad-token\n"), 0o600)
	r := e.Run("auth", "login", "--token-file", filepath.Join(dir, "tok"))
	if r.Code != 3 || !strings.Contains(r.Stderr, "refused the token") {
		t.Fatalf("got %+v", r)
	}
}

func TestLegacyLoginWithTokenFlagStillWorks(t *testing.T) {
	f := &fakeAPI{}
	e := newEnv(t, f)
	r := e.Run("auth:login", "--token=legacy-token")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	if !strings.Contains(r.Stderr, "--token is deprecated") {
		t.Errorf("no deprecation warning: %s", r.Stderr)
	}
	if v, _ := e.Keyring.Get(e.KeyringAccount()); !strings.Contains(v, "legacy-token") {
		t.Errorf("keychain: %q", v)
	}
	// No warning in machine mode.
	r = e.Run("auth", "login", "--token", "legacy-token", "--json")
	if r.Code != 0 || r.Stderr != "" {
		t.Errorf("json mode: %+v", r)
	}
}

func TestKeychainUnavailableWithoutTerminalFailsWithTheFileCommand(t *testing.T) {
	e := newEnv(t, &fakeAPI{})
	e.Keyring.Fail = true
	r := e.RunStdin("tok", "auth", "login", "--with-token")
	if r.Code != 1 || !strings.Contains(r.Stderr, "FIC_NO_KEYRING=1 fic auth login --with-token") {
		t.Fatalf("got %+v", r)
	}
	if _, err := os.Stat(authFile(e)); !os.IsNotExist(err) {
		t.Fatalf("auth.json written")
	}
	e.Vars["FIC_NO_KEYRING"] = "1"
	r = e.RunStdin("tok", "auth", "login", "--with-token")
	if r.Code != 0 {
		t.Fatalf("with FIC_NO_KEYRING: %+v", r)
	}
	if md := readJSON(t, authFile(e)); md["access_token"] != "tok" || md["credential_store"] != "file" {
		t.Fatalf("auth.json: %v", md)
	}
}

func TestKeychainUnavailableInATerminalOffersAFile(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{granted("at", "rt")}}
	e := newEnv(t, f)
	e.Keyring.Fail = true
	e.TTY = true
	r := e.RunStdin("y\n", "auth", "login", "--no-browser")
	if r.Code != 0 || !strings.Contains(r.Stderr, "readable only by you instead?") {
		t.Fatalf("got %+v", r)
	}
	if md := readJSON(t, authFile(e)); md["access_token"] != "at" || md["credential_store"] != "file" {
		t.Fatalf("auth.json: %v", md)
	}
	if len(e.Browser) != 0 {
		t.Errorf("--no-browser opened %v", e.Browser)
	}
}

func TestOwnOAuthAppUsesTheLoopbackCallbackWithStateAndPKCE(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{granted("own-at", "own-rt")}}
	e := newEnv(t, f)
	e.TTY = true
	e.Vars["FIC_CLIENT_SECRET"] = "own-secret"
	var authURL *url.URL
	var stray, callback int
	var wg sync.WaitGroup
	e.OnBrowser = func(raw string) {
		authURL, _ = url.Parse(raw)
		q := authURL.Query()
		wg.Add(1)
		go func() {
			defer wg.Done()
			cb := q.Get("redirect_uri")
			// A request with the wrong state is refused and ignored.
			if resp, err := http.Get(cb + "?code=evil&state=wrong"); err == nil {
				stray = resp.StatusCode
				resp.Body.Close()
			}
			if resp, err := http.Get(cb + "?code=the-code&state=" + url.QueryEscape(q.Get("state"))); err == nil {
				callback = resp.StatusCode
				resp.Body.Close()
			}
		}()
	}
	r := e.Run("auth", "login", "--client-id", "own-client", "--port", "0")
	wg.Wait()
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	if authURL == nil || authURL.Path != "/oauth/authorize" {
		t.Fatalf("browser not opened: %v", e.Browser)
	}
	q := authURL.Query()
	if q.Get("client_id") != "own-client" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") == "" ||
		!strings.HasPrefix(q.Get("redirect_uri"), "http://localhost:") || !strings.HasSuffix(q.Get("redirect_uri"), "/callback") {
		t.Errorf("authorize URL: %s", authURL)
	}
	if !strings.Contains(r.Stderr, authURL.String()) {
		t.Errorf("URL not printed")
	}
	if stray != 400 || callback != 200 {
		t.Errorf("callback statuses: stray %d, real %d", stray, callback)
	}
	tr := f.requests[0]
	if tr["grant_type"] != "authorization_code" || tr["code"] != "the-code" || tr["client_secret"] != "own-secret" || tr["code_verifier"] == "" || tr["redirect_uri"] != q.Get("redirect_uri") {
		t.Errorf("token request: %v", tr)
	}
	if v, _ := e.Keyring.Get(e.KeyringAccount()); !strings.Contains(v, "own-secret") {
		t.Errorf("own app secret not stored: %q", v)
	}
	if md := readJSON(t, authFile(e)); md["client_id"] != "own-client" {
		t.Errorf("auth.json: %v", md)
	}
}

func TestOwnOAuthAppTimesOut(t *testing.T) {
	e := newEnv(t, &fakeAPI{})
	e.Vars["FIC_CLIENT_SECRET"] = "s"
	r := e.Run("auth", "login", "--client-id", "own", "--port", "0", "--timeout", "1", "--json")
	if r.Code != 1 || !strings.Contains(r.Stderr, "No answer from the browser") || r.Stdout != "" {
		t.Fatalf("got %+v", r)
	}
	if !strings.Contains(r.Stderr, `"authorization_url"`) {
		t.Errorf("URL not shown as JSON: %s", r.Stderr)
	}
}

func TestClientSecretStdinAndDeprecatedFlag(t *testing.T) {
	f := &fakeAPI{}
	e := newEnv(t, f)
	r := e.Run("auth", "login", "--client-secret-stdin")
	if r.Code != 2 {
		t.Fatalf("--client-secret-stdin without --client-id: %+v", r)
	}
	r = e.RunStdin("x", "auth", "login", "--with-token", "--client-secret-stdin", "--client-id", "c")
	if r.Code != 2 {
		t.Fatalf("two stdin readers: %+v", r)
	}
	r = e.Run("auth", "login", "--client-id", "c", "--client-secret", "s", "--port", "0", "--timeout", "1")
	if r.Code != 1 || !strings.Contains(r.Stderr, "--client-secret is deprecated") {
		t.Fatalf("deprecated --client-secret: %+v", r)
	}
}

func TestGrantMergesCurrentScopesAndKeepsTheCompany(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{granted("at1", "rt1"), granted("at2", "rt2")}, companies: `[{"id":1,"name":"Uno"},{"id":2,"name":"Due"}]`}
	e := newEnv(t, f)
	if r := e.Run("auth", "login"); r.Code != 0 {
		t.Fatalf("login: %+v", r)
	}
	if r := e.Run("company", "set", "2"); r.Code != 0 {
		t.Fatalf("company set: %+v", r)
	}
	r := e.Run("auth", "grant")
	if r.Code != 2 {
		t.Fatalf("grant without args: %+v", r)
	}
	r = e.Run("auth", "grant", "entity.clients:a", "--json")
	if r.Code != 0 {
		t.Fatalf("grant: %+v", r)
	}
	scope := f.device[1]["scope"]
	if !strings.Contains(scope, "entity.clients:a") || strings.Contains(scope, "entity.clients:r") || !strings.Contains(scope, "entity.suppliers:r") {
		t.Errorf("grant scope: %s", scope)
	}
	if cfg := readJSON(t, configFile(e)); cfg["company_id"] != float64(2) {
		t.Errorf("company changed: %v", cfg)
	}
	if v, _ := e.Keyring.Get(e.KeyringAccount()); !strings.Contains(v, "at2") {
		t.Errorf("keychain: %q", v)
	}
}

func TestStatusExitCodesAndJSONShape(t *testing.T) {
	e := newEnv(t, &fakeAPI{})
	r := e.Run("auth", "status")
	if r.Code != 3 || !strings.Contains(r.Stderr, "fic auth login") {
		t.Fatalf("not signed in: %+v", r)
	}
	r = e.Run("auth:status", "--json")
	var s map[string]any
	if err := json.Unmarshal([]byte(r.Stdout), &s); err != nil || r.Code != 0 {
		t.Fatalf("json: %+v", r)
	}
	for _, k := range []string{"authenticated", "user_name", "user_email", "has_refresh_token", "scopes", "company_id", "config_dir", "credential_store", "expires_at", "token_from"} {
		if _, ok := s[k]; !ok {
			t.Errorf("missing key %q in %v", k, s)
		}
	}
	if s["authenticated"] != false {
		t.Errorf("status: %v", s)
	}
	e.Vars["FIC_TOKEN"] = "env-token"
	e.Vars["FIC_COMPANY_ID"] = "77"
	r = e.Run("auth", "status", "--json")
	json.Unmarshal([]byte(r.Stdout), &s)
	if s["authenticated"] != true || s["token_from"] != "FIC_TOKEN" || s["company_id"] != float64(77) {
		t.Errorf("env status: %v", s)
	}
	r = e.Run("auth", "status")
	if r.Code != 0 || !strings.Contains(r.Stdout, "FIC_TOKEN") {
		t.Errorf("human env status: %+v", r)
	}
}

func TestRefreshUnderTheLockAndLogout(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{granted("at1", "rt1"), granted("at2", "rt2")}}
	e := newEnv(t, f)
	if r := e.Run("auth", "login"); r.Code != 0 {
		t.Fatalf("login: %+v", r)
	}
	r := e.Run("auth", "refresh", "--json")
	if r.Code != 0 || !strings.Contains(r.Stdout, `"refreshed":true`) {
		t.Fatalf("refresh: %+v", r)
	}
	if last := f.requests[len(f.requests)-1]; last["grant_type"] != "refresh_token" || last["refresh_token"] != "rt1" || last["client_secret"] != "" {
		t.Errorf("refresh request: %v", last)
	}
	if v, _ := e.Keyring.Get(e.KeyringAccount()); !strings.Contains(v, "at2") || !strings.Contains(v, "rt2") {
		t.Errorf("keychain: %q", v)
	}
	r = e.Run("auth:logout")
	if r.Code != 0 || !strings.Contains(r.Stderr, "Signed out") {
		t.Fatalf("logout: %+v", r)
	}
	if _, err := e.Keyring.Get(e.KeyringAccount()); err == nil {
		t.Errorf("keychain entry left")
	}
	if _, err := os.Stat(authFile(e)); !os.IsNotExist(err) {
		t.Errorf("auth.json left")
	}
	if _, err := os.Stat(configFile(e)); err != nil {
		t.Errorf("logout removed the settings")
	}
	r = e.Run("auth", "logout")
	if r.Code != 0 || !strings.Contains(r.Stderr, "Not signed in") {
		t.Fatalf("second logout: %+v", r)
	}
	r = e.Run("auth", "refresh")
	if r.Code != 3 {
		t.Fatalf("refresh signed out: %+v", r)
	}
}

func TestRefreshOfAManualTokenSaysToSignIn(t *testing.T) {
	e := newEnv(t, &fakeAPI{})
	e.RunStdin("tok", "auth", "login", "--with-token")
	r := e.Run("auth", "refresh")
	if r.Code != 3 || !strings.Contains(r.Stderr, "fic auth login") {
		t.Fatalf("got %+v", r)
	}
}

func TestCompanySetCurrentAndPrecedence(t *testing.T) {
	e := newEnv(t, &fakeAPI{})
	r := e.Run("company", "current")
	if r.Code != 1 || !strings.Contains(r.Stderr, "fic company set") {
		t.Fatalf("unset: %+v", r)
	}
	r = e.Run("company", "current", "--json")
	if r.Code != 0 || strings.TrimSpace(r.Stdout) != `{"company_id":null,"source":null}` {
		t.Fatalf("unset json: %+v", r)
	}
	r = e.Run("company:set", "123")
	if r.Code != 0 {
		t.Fatalf("legacy set: %+v", r)
	}
	r = e.Run("company", "current")
	if r.Code != 0 || r.Stdout != "123\n" {
		t.Fatalf("current: %+v", r)
	}
	e.Vars["FIC_COMPANY_ID"] = "456"
	r = e.Run("company", "current", "--json")
	if strings.TrimSpace(r.Stdout) != `{"company_id":456,"source":"env"}` {
		t.Fatalf("env precedence: %+v", r)
	}
	r = e.Run("company", "set", "abc")
	if r.Code != 2 {
		t.Fatalf("bad id: %+v", r)
	}
}

func TestCompanySetWithoutIDListsChoicesWithoutTerminal(t *testing.T) {
	f := &fakeAPI{companies: `[{"id":1,"name":"Uno"},{"id":2,"name":"Due"}]`}
	e := newEnv(t, f)
	r := e.Run("company", "set")
	if r.Code != 3 {
		t.Fatalf("signed out: %+v", r)
	}
	e.RunStdin("tok", "auth", "login", "--with-token")
	r = e.Run("company", "set")
	if r.Code != 2 || !strings.Contains(r.Stderr, "Due") || !strings.Contains(r.Stderr, "fic company set COMPANY_ID") {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("company", "set", "--json")
	var env struct{ Error map[string]any }
	if err := json.Unmarshal([]byte(r.Stderr), &env); err != nil || env.Error["companies"] == nil {
		t.Fatalf("json: %+v", r)
	}
	e.TTY = true
	r = e.RunStdin("2\n", "company", "set")
	if r.Code != 0 {
		t.Fatalf("interactive: %+v", r)
	}
	if cfg := readJSON(t, configFile(e)); cfg["company_id"] != float64(2) {
		t.Errorf("config: %v", cfg)
	}
}

func TestCompanyListMarksTheDefault(t *testing.T) {
	f := &fakeAPI{companies: `[{"id":1,"name":"Uno","vat_number":"IT1"},{"id":2,"name":"Due"}]`}
	e := newEnv(t, f)
	e.RunStdin("tok", "auth", "login", "--with-token")
	e.Run("company", "set", "2")
	r := e.Run("company", "list", "--json")
	var list []map[string]any
	if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil || len(list) != 2 {
		t.Fatalf("got %+v", r)
	}
	if list[0]["is_default"] != false || list[1]["is_default"] != true || list[0]["vat_number"] != "IT1" {
		t.Errorf("list: %v", list)
	}
	r = e.Run("company", "list")
	if r.Code != 0 || r.Stdout != "1\tUno\tIT1\t\t\n2\tDue\t\t\tyes\n" {
		t.Errorf("tsv: %q", r.Stdout)
	}
}

func TestStatusWithFICTokenReportsNothingOfTheStoredSignIn(t *testing.T) {
	e := newEnv(t, &fakeAPI{})
	os.MkdirAll(e.ConfigDir(), 0o700)
	os.WriteFile(filepath.Join(e.ConfigDir(), "auth.json"), []byte(`{"schema_version":2,"credential_store":"keyring","keyring_account":"`+e.KeyringAccount()+`","session_id":"s1","user_email":"stored@example.com","scopes":["entity.clients:r"],"expires_at":1797580988,"client_id":"cid"}`), 0o600)
	e.Keyring.Set(e.KeyringAccount(), `{"access_token":"AT","refresh_token":"RT"}`)
	e.Keyring.Fail = true // the keychain must not be read
	e.Vars["FIC_TOKEN"] = "env-token"
	r := e.Run("auth", "status", "--json")
	var s map[string]any
	if err := json.Unmarshal([]byte(r.Stdout), &s); err != nil || r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	want := map[string]any{"authenticated": true, "token_from": "FIC_TOKEN", "user_name": nil, "user_email": nil, "scopes": nil, "expires_at": nil, "credential_store": nil, "has_refresh_token": false}
	for k, v := range want {
		if s[k] != v {
			t.Errorf("%s: %v, want %v", k, s[k], v)
		}
	}
	if r := e.Run("auth", "status"); r.Code != 0 || strings.Contains(r.Stdout, "stored@example.com") {
		t.Errorf("human: %+v", r)
	}
}

func TestSecretAtATerminalIsNotAskedWhenPromptsAreOff(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		args []string
		file string
	}{
		{nil, []string{"auth", "login", "--with-token", "--no-input"}, "< token.txt"},
		{map[string]string{"FIC_NO_INPUT": "1"}, []string{"auth", "login", "--with-token"}, "< token.txt"},
		{map[string]string{"CI": "true"}, []string{"auth", "login", "--with-token"}, "< token.txt"},
		{nil, []string{"auth", "login", "--client-id", "c", "--client-secret-stdin", "--no-input"}, "< secret.txt"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			e := newEnv(t, &fakeAPI{})
			e.TTY = true
			for k, v := range tc.env {
				e.Vars[k] = v
			}
			r := e.RunStdin("typed-secret\n", tc.args...)
			if r.Code != 2 || !strings.Contains(r.Stderr, tc.file) || strings.Contains(r.Stderr, "Paste") {
				t.Fatalf("got %+v", r)
			}
		})
	}
	// Redirected stdin still works without prompts.
	e := newEnv(t, &fakeAPI{})
	if r := e.RunStdin("good-token\n", "auth", "login", "--with-token", "--no-input"); r.Code != 0 {
		t.Fatalf("redirected stdin: %+v", r)
	}
}

func TestTokenEndpointServerErrorsAreRetryableNotASignInRefusal(t *testing.T) {
	for _, status := range []int{503, 429} {
		f := &fakeAPI{tokens: []tokenAnswer{granted("at1", "rt1"), {status, `{"error":"server_error"}`}}}
		e := newEnv(t, f)
		if r := e.Run("auth", "login"); r.Code != 0 {
			t.Fatalf("login: %+v", r)
		}
		r := e.Run("auth", "refresh", "--json")
		if r.Code != 1 {
			t.Fatalf("HTTP %d: %+v", status, r)
		}
		if kind := jsonErr(t, r.Stderr)["kind"]; kind == "unauthenticated" || strings.Contains(r.Stderr, "refused the sign-in") {
			t.Fatalf("HTTP %d reported as a refused sign-in: %s", status, r.Stderr)
		}
	}
	// A real OAuth refusal still asks to sign in again (exit 3).
	f := &fakeAPI{tokens: []tokenAnswer{granted("at1", "rt1"), {400, `{"error":"invalid_grant"}`}}}
	e := newEnv(t, f)
	e.Run("auth", "login")
	if r := e.Run("auth", "refresh"); r.Code != 3 || !strings.Contains(r.Stderr, "fic auth login") {
		t.Fatalf("invalid_grant: %+v", r)
	}
}

func TestDeviceCodeLoginKeepsPollingAfterAServerError(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{pending(), {502, `<html>Bad Gateway</html>`}, {503, `{}`}, granted("device-token", "device-refresh")}}
	e := newEnv(t, f)
	if r := e.Run("auth", "login"); r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	if len(f.requests) != 4 {
		t.Fatalf("polls: %d", len(f.requests))
	}
}

func jsonErr(t *testing.T, stderr string) map[string]any {
	t.Helper()
	var env struct{ Error map[string]any }
	if err := json.Unmarshal([]byte(stderr), &env); err != nil || env.Error == nil {
		t.Fatalf("stderr is not one JSON error: %q", stderr)
	}
	return env.Error
}

func TestAFailedRenewalAfterA401ShowsTheRealError(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{granted("at1", "rt1"), {503, `{}`}}}
	e := newEnv(t, f)
	if r := e.Run("auth", "login"); r.Code != 0 {
		t.Fatalf("login: %+v", r)
	}
	e.Mux.HandleFunc("GET /c/42/entities/clients/1", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		io.WriteString(w, `{"error":{"message":"Unauthorized"}}`)
	})
	r := e.Run("api", "get-client", "--client-id", "1", "--json")
	if r.Code != 1 || strings.Contains(r.Stderr, "expired") || jsonErr(t, r.Stderr)["kind"] != "api_error" {
		t.Fatalf("got %+v", r)
	}
}

// accountantCompanies is an accountant account (42) that controls 123 and 7;
// 7 is also one of its own companies. Every level carries an access token.
const accountantCompanies = `[
	{"id":7,"name":"Own Srl","type":"company","access_token":"tok-7","controlled_companies":[]},
	{"id":42,"name":"Studio","type":"accountant","access_token":"tok-42","controlled_companies":[
		{"id":123,"name":"Client Srl","type":"company","vat_number":"IT123","access_token":"tok-123","controlled_companies":[]},
		{"id":7,"name":"Own Srl","type":"company","access_token":"tok-7b"}
	]}
]`

func TestCompanyListIsFlatWithControlledCompaniesAndNoTokens(t *testing.T) {
	e := newEnv(t, &fakeAPI{companies: accountantCompanies})
	e.RunStdin("tok", "auth", "login", "--with-token")
	e.Run("company", "set", "123")
	r := e.Run("company", "list", "--json")
	if r.Code != 0 || strings.Contains(r.Stdout, "tok-") || strings.Contains(r.Stdout, "access_token") || strings.Contains(r.Stdout, "controlled_companies") {
		t.Fatalf("got %+v", r)
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil || len(list) != 3 {
		t.Fatalf("got %+v", r)
	}
	want := []struct {
		id           float64
		controlledBy any
		isDefault    bool
	}{{7, nil, false}, {42, nil, false}, {123, float64(42), true}}
	for i, w := range want {
		got := list[i]
		if got["id"] != w.id || got["controlled_by"] != w.controlledBy || got["is_default"] != w.isDefault {
			t.Errorf("row %d: %v, want id %v controlled_by %v is_default %v", i, got, w.id, w.controlledBy, w.isDefault)
		}
		if _, ok := got["controlled_by"]; !ok {
			t.Errorf("row %d has no controlled_by: %v", i, got)
		}
	}
	if list[2]["vat_number"] != "IT123" {
		t.Errorf("controlled company lost its fields: %v", list[2])
	}
	r = e.Run("company", "list")
	if r.Code != 0 || !strings.Contains(r.Stdout, "123\tClient Srl\tIT123\tcompany\tyes\n") || strings.Contains(r.Stdout, "tok-") {
		t.Errorf("tsv: %q", r.Stdout)
	}
}

func TestCompanySetAndLoginOfferControlledCompanies(t *testing.T) {
	// An accountant controlling one company has two choices, not one.
	f := &fakeAPI{companies: `[{"id":42,"name":"Studio","type":"accountant","access_token":"tok-42","controlled_companies":[{"id":123,"name":"Client Srl","type":"company","access_token":"tok-123"}]}]`}
	e := newEnv(t, f)
	r := e.RunStdin("tok", "auth", "login", "--with-token", "--json")
	if r.Code != 0 || strings.Contains(r.Stdout, "tok-") {
		t.Fatalf("login: %+v", r)
	}
	var out map[string]any
	json.Unmarshal([]byte(r.Stdout), &out)
	if out["company_id"] != nil || len(out["companies"].([]any)) != 2 {
		t.Fatalf("login chose a company by itself: %v", out)
	}
	r = e.Run("company", "set")
	if r.Code != 2 || !strings.Contains(r.Stderr, "Client Srl") {
		t.Fatalf("set: %+v", r)
	}
	e.TTY = true
	if r = e.RunStdin("2\n", "company", "set"); r.Code != 0 {
		t.Fatalf("interactive: %+v", r)
	}
	if cfg := readJSON(t, configFile(e)); cfg["company_id"] != float64(123) {
		t.Errorf("config: %v", cfg)
	}
}

func TestRenewalNeverSendsTheRefreshTokenOverPlainHTTP(t *testing.T) {
	e := newEnv(t, &fakeAPI{tokens: []tokenAnswer{granted("at1", "rt1")}})
	if r := e.Run("auth", "login"); r.Code != 0 {
		t.Fatalf("login: %+v", r)
	}
	e.Vars["FIC_API_BASE"] = "http://api.example.invalid"
	r := e.Run("auth", "refresh", "--json")
	if r.Code != 1 || jsonErr(t, r.Stderr)["kind"] != "config" {
		t.Fatalf("got %+v", r)
	}
}

// signInAgainDuringTheRequest answers 401 to the first request after
// running fic again in the same environment (another process), then records
// the Authorization header of the next requests.
func signInAgainDuringTheRequest(t *testing.T, e *clitest.Env, stdin string, args ...string) *[]string {
	var seen []string
	var mu sync.Mutex
	e.Mux.HandleFunc("POST /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if len(seen) == 0 {
			seen = append(seen, r.Header.Get("Authorization"))
			if res := e.RunStdin(stdin, args...); res.Code != 0 {
				t.Errorf("other process: %+v", res)
			}
			w.WriteHeader(401)
			io.WriteString(w, `{"error":{"message":"Unauthorized"}}`)
			return
		}
		seen = append(seen, r.Header.Get("Authorization"))
		io.WriteString(w, `{"data":{"id":1}}`)
	})
	return &seen
}

func TestARequestIsNeverRepeatedUnderAnotherSignIn(t *testing.T) {
	e := newEnv(t, &fakeAPI{tokens: []tokenAnswer{granted("alice-at", "alice-rt")}})
	if r := e.Run("auth", "login", "--grant", "entity.clients:a"); r.Code != 0 {
		t.Fatalf("login: %+v", r)
	}
	seen := signInAgainDuringTheRequest(t, e, "bob-token", "auth", "login", "--with-token")
	r := e.Run("api", "create-client", "--input", `{"data":{"name":"X"}}`, "--json")
	if r.Code != 3 || !strings.Contains(r.Stderr, "sign-in changed") {
		t.Fatalf("got %+v", r)
	}
	if len(*seen) != 1 || (*seen)[0] != "Bearer alice-at" {
		t.Fatalf("requests: %v", *seen)
	}
}

func TestARequestIsRepeatedWithATokenRenewedByAnotherProcess(t *testing.T) {
	e := newEnv(t, &fakeAPI{tokens: []tokenAnswer{granted("at1", "rt1"), granted("at2", "rt2")}})
	if r := e.Run("auth", "login", "--grant", "entity.clients:a"); r.Code != 0 {
		t.Fatalf("login: %+v", r)
	}
	seen := signInAgainDuringTheRequest(t, e, "", "auth", "refresh")
	r := e.Run("api", "create-client", "--input", `{"data":{"name":"X"}}`, "--json")
	if r.Code != 0 || len(*seen) != 2 || (*seen)[1] != "Bearer at2" {
		t.Fatalf("got %+v, requests %v", r, *seen)
	}
	if md := readJSON(t, authFile(e)); md["session_id"] == nil || md["session_id"] == "" {
		t.Errorf("no session id: %v", md)
	}
}

func TestWithoutKeychainAndTerminalLoginStopsBeforeAskingForApproval(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{granted("at", "rt")}}
	e := newEnv(t, f)
	e.Keyring.Fail = true
	for _, args := range [][]string{{"auth", "login", "--full"}, {"auth", "login", "--full", "--json"}} {
		r := e.Run(args...)
		if r.Code != 1 || !strings.Contains(r.Stderr, "FIC_NO_KEYRING=1 fic auth login --full") || strings.Contains(r.Stderr, "ABCD-1234") {
			t.Fatalf("%v: %+v", args, r)
		}
	}
	if len(f.device) != 0 || len(f.requests) != 0 {
		t.Fatalf("the sign-in started: %v %v", f.device, f.requests)
	}
	e.Vars["FIC_NO_KEYRING"] = "1"
	if r := e.Run("auth", "login"); r.Code != 0 {
		t.Fatalf("with FIC_NO_KEYRING: %+v", r)
	}
}

func TestGrantKeepsASignInStoredInAFile(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{granted("at1", "rt1"), granted("at2", "rt2")}}
	e := newEnv(t, f)
	e.Vars["FIC_NO_KEYRING"] = "1"
	if r := e.Run("auth", "login"); r.Code != 0 {
		t.Fatalf("login: %+v", r)
	}
	delete(e.Vars, "FIC_NO_KEYRING")
	e.Keyring.Fail = true
	r := e.Run("auth", "grant", "entity.clients:a")
	if r.Code != 0 {
		t.Fatalf("grant: %+v", r)
	}
	md := readJSON(t, authFile(e))
	if md["credential_store"] != "file" || md["access_token"] != "at2" || !strings.Contains(fmt.Sprint(md["scopes"]), "entity.clients:a") {
		t.Fatalf("auth.json: %v", md)
	}
}

func TestGrantHintKeepsThePermissions(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{granted("at1", "rt1"), granted("at2", "rt2")}}
	e := newEnv(t, f)
	if r := e.Run("auth", "login"); r.Code != 0 {
		t.Fatalf("login: %+v", r)
	}
	// The keychain stops working while the person approves.
	f.onToken = func() { e.Keyring.SetFail(true) }
	r := e.Run("auth", "grant", "entity.clients:a", "entity.suppliers:a")
	if r.Code != 1 || !strings.Contains(r.Stderr, "FIC_NO_KEYRING=1 fic auth grant entity.clients:a entity.suppliers:a") {
		t.Fatalf("got %+v", r)
	}
}

func TestASignInThatCannotBeUsedIsSignedOutEverywhere(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(e *clitest.Env)
		hint  string
	}{
		{"release candidate folder", func(e *clitest.Env) {
			// fic 2.0.0-rc kept every folder's tokens under "default".
			e.Keyring.Set("default", `{"access_token":"someone-else"}`)
			os.MkdirAll(e.ConfigDir(), 0o700)
			os.WriteFile(authFile(e), []byte(`{"schema_version":2,"credential_store":"keyring","user_email":"rc@example.com","client_id":"cid"}`), 0o600)
		}, "fic auth login"},
		{"FIC_NO_KEYRING", func(e *clitest.Env) {
			if r := e.Run("auth", "login"); r.Code != 0 {
				t.Fatalf("login: %+v", r)
			}
			e.Vars["FIC_NO_KEYRING"] = "1"
		}, "FIC_NO_KEYRING=1 fic auth login"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, &fakeAPI{tokens: []tokenAnswer{granted("at", "rt")}})
			var reached bool
			e.Mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) { reached = true })
			tc.setup(e)
			if r := e.Run("--json"); !strings.Contains(r.Stdout, `"signed_in":false`) {
				t.Errorf("overview: %+v", r)
			}
			if r := e.Run("auth", "status", "--json"); !strings.Contains(r.Stdout, `"authenticated":false`) {
				t.Errorf("status --json: %+v", r)
			}
			if r := e.Run("auth", "status"); r.Code != 3 || !strings.Contains(r.Stderr, tc.hint) {
				t.Errorf("status: %+v", r)
			}
			if r := e.Run("api", "list-clients", "--company-id", "42"); r.Code != 3 || !strings.Contains(r.Stderr, tc.hint) || reached {
				t.Errorf("request: %+v (reached %v)", r, reached)
			}
			if r := e.Run("doctor"); !strings.Contains(r.Stdout, tc.hint) {
				t.Errorf("doctor: %+v", r)
			}
		})
	}
}

func TestASignInWithoutSessionIDIsNeverSwappedForAnother(t *testing.T) {
	// fic 1.x and the 2.0 release candidates wrote no session_id.
	legacy := func(who string) []byte {
		return []byte(`{"schema_version":2,"credential_store":"file","access_token":"` + who + `-at","refresh_token":"` + who + `-rt","client_id":"cid","scopes":["entity.clients:a"]}`)
	}
	e := newEnv(t, &fakeAPI{})
	os.MkdirAll(e.ConfigDir(), 0o700)
	os.WriteFile(authFile(e), legacy("alice"), 0o600)
	e.Vars["FIC_COMPANY_ID"] = "42"
	var seen []string
	e.Mux.HandleFunc("POST /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		if len(seen) == 1 {
			os.WriteFile(authFile(e), legacy("bob"), 0o600)
			w.WriteHeader(401)
			io.WriteString(w, `{"error":{"message":"Unauthorized"}}`)
			return
		}
		io.WriteString(w, `{"data":{"id":1}}`)
	})
	r := e.Run("api", "create-client", "--input", `{"data":{"name":"X"}}`, "--json")
	if r.Code != 3 || !strings.Contains(r.Stderr, "sign-in changed") || len(seen) != 1 {
		t.Fatalf("got %+v, requests %v", r, seen)
	}
}

func TestASignInWithoutSessionIDGetsOneWhenFirstUsed(t *testing.T) {
	e := newEnv(t, &fakeAPI{})
	os.MkdirAll(e.ConfigDir(), 0o700)
	os.WriteFile(authFile(e), []byte(`{"schema_version":2,"credential_store":"file","access_token":"at","user_email":"m@example.com"}`), 0o600)
	e.Mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"data":[]}`) })
	if r := e.Run("api", "list-clients", "--company-id", "42"); r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	md := readJSON(t, authFile(e))
	if id, _ := md["session_id"].(string); id == "" || md["access_token"] != "at" || md["user_email"] != "m@example.com" {
		t.Fatalf("auth.json: %v", md)
	}
}

func TestCompanyListShowsACompanyListedTwiceOnce(t *testing.T) {
	e := newEnv(t, &fakeAPI{companies: `[
		{"id":42,"name":"Studio","controlled_companies":[{"id":5,"name":"Five"}]},
		{"id":42,"name":"Studio","controlled_companies":[{"id":6,"name":"Six"}]},
		{"id":7,"name":"Seven"}]`})
	e.RunStdin("tok", "auth", "login", "--with-token")
	r := e.Run("company", "list", "--json")
	var list []map[string]any
	if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil {
		t.Fatalf("got %+v", r)
	}
	var ids []string
	for _, c := range list {
		ids = append(ids, fmt.Sprintf("%v/%v", c["id"], c["controlled_by"]))
	}
	if got := strings.Join(ids, " "); got != "42/<nil> 5/42 6/42 7/<nil>" {
		t.Fatalf("companies: %s", got)
	}
}

func TestFICCompanyIDIsReadAlikeEverywhere(t *testing.T) {
	e := newEnv(t, &fakeAPI{})
	e.RunStdin("tok", "auth", "login", "--with-token")
	var reached string
	e.Mux.HandleFunc("GET /c/{id}/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		reached = r.PathValue("id")
		io.WriteString(w, `{"data":[]}`)
	})
	e.Vars["FIC_COMPANY_ID"] = "0123"
	if r := e.Run("--json"); !strings.Contains(r.Stdout, `"company_id":123`) {
		t.Errorf("overview: %+v", r)
	}
	if r := e.Run("api", "list-clients"); r.Code != 0 || reached != "123" {
		t.Errorf("request: %+v (company %q)", r, reached)
	}
	e.Vars["FIC_COMPANY_ID"] = "12x"
	r1, r2 := e.Run("--json"), e.Run("api", "list-clients")
	if strings.Contains(r1.Stdout, `"company_id":12`) || r2.Code != 2 {
		t.Errorf("invalid value: overview %+v, request %+v", r1, r2)
	}
}

func TestRefreshRenewsASignInWithoutSessionID(t *testing.T) {
	for name, body := range map[string]string{
		"1.x":               `{"access_token":"old-at","refresh_token":"old-rt","client_id":"cid","expires_at":1000,"expires_in":86400}`,
		"release candidate": `{"schema_version":2,"credential_store":"file","access_token":"old-at","refresh_token":"old-rt","client_id":"cid","expires_at":1000}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeAPI{tokens: []tokenAnswer{granted("new-at", "new-rt")}}
			e := newEnv(t, f)
			e.Vars["FIC_NO_KEYRING"] = "1"
			os.MkdirAll(e.ConfigDir(), 0o700)
			os.WriteFile(authFile(e), []byte(body), 0o600)
			r := e.Run("auth", "refresh", "--json")
			if r.Code != 0 || !strings.Contains(r.Stdout, `"refreshed":true`) || len(f.requests) != 1 {
				t.Fatalf("got %+v, requests %v", r, f.requests)
			}
			md := readJSON(t, authFile(e))
			if id, _ := md["session_id"].(string); id == "" || md["access_token"] != "new-at" {
				t.Fatalf("auth.json: %v", md)
			}
		})
	}
}

func TestAKeychainSignInHiddenByFICNoKeyringIsLeftAlone(t *testing.T) {
	e := newEnv(t, &fakeAPI{tokens: []tokenAnswer{granted("at", "rt")}})
	if r := e.Run("auth", "login"); r.Code != 0 {
		t.Fatalf("login: %+v", r)
	}
	e.Vars["FIC_NO_KEYRING"] = "1"
	r := e.Run("auth", "status", "--json")
	s := map[string]any{}
	json.Unmarshal([]byte(r.Stdout), &s)
	if s["authenticated"] != false || s["user_email"] != nil || s["user_name"] != nil || s["scopes"] != nil || s["has_refresh_token"] != false {
		t.Errorf("status: %+v", r)
	}
	for _, args := range [][]string{{"auth", "refresh"}, {"auth", "grant", "entity.clients:a"}, {"auth", "logout"}} {
		if r := e.Run(args...); r.Code != 3 || !strings.Contains(r.Stderr, "FIC_NO_KEYRING=1 fic auth login") {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if _, err := os.Stat(authFile(e)); err != nil {
		t.Errorf("auth.json removed: %v", err)
	}
	if _, err := e.Keyring.Get(e.KeyringAccount()); err != nil {
		t.Errorf("keychain entry removed: %v", err)
	}
}

func TestARequestIsNeverRepeatedAfterFic1xSignsInAgain(t *testing.T) {
	for _, store := range []string{"file", "keyring"} {
		t.Run(store, func(t *testing.T) {
			e := newEnv(t, &fakeAPI{tokens: []tokenAnswer{granted("mario-at", "mario-rt")}})
			if store == "file" {
				e.Vars["FIC_NO_KEYRING"] = "1"
			}
			if r := e.Run("auth", "login", "--grant", "entity.clients:a"); r.Code != 0 {
				t.Fatalf("login: %+v", r)
			}
			var seen []string
			e.Mux.HandleFunc("POST /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
				seen = append(seen, r.Header.Get("Authorization"))
				if len(seen) == 1 {
					// fic 1.x signs in as Anna: it rewrites the tokens and keeps every other key.
					md := readJSON(t, authFile(e))
					md["access_token"], md["refresh_token"], md["user_email"] = "anna-at", "anna-rt", "anna@example.com"
					b, _ := json.Marshal(md)
					os.WriteFile(authFile(e), b, 0o600)
					w.WriteHeader(401)
					io.WriteString(w, `{"error":{"message":"Unauthorized"}}`)
					return
				}
				io.WriteString(w, `{"data":{"id":1}}`)
			})
			r := e.Run("api", "create-client", "--input", `{"data":{"name":"X"}}`, "--json")
			if r.Code != 3 || !strings.Contains(r.Stderr, "sign-in changed") || len(seen) != 1 {
				t.Fatalf("got %+v, requests %v", r, seen)
			}
			// Status and later commands follow Anna, the newest sign-in.
			r = e.Run("auth", "status", "--json")
			if !strings.Contains(r.Stdout, "anna@example.com") {
				t.Fatalf("status: %+v", r)
			}
			e.Mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
				seen = append(seen, r.Header.Get("Authorization"))
				io.WriteString(w, `{"data":[]}`)
			})
			if r := e.Run("api", "list-clients"); r.Code != 0 || seen[len(seen)-1] != "Bearer anna-at" {
				t.Fatalf("list: %+v, requests %v", r, seen)
			}
		})
	}
}

func TestARenewalIsNotSavedWhenFic1xSignsInDuringIt(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{granted("mario-at", "mario-rt"), granted("mario-at2", "mario-rt2")}}
	e := newEnv(t, f)
	e.Vars["FIC_NO_KEYRING"] = "1"
	if r := e.Run("auth", "login", "--grant", "entity.clients:a"); r.Code != 0 {
		t.Fatalf("login: %+v", r)
	}
	f.onToken = func() {
		// fic 1.x ignores the lock: it signs in as Anna while the renewal runs.
		md := readJSON(t, authFile(e))
		md["access_token"], md["refresh_token"], md["user_email"] = "anna-at", "anna-rt", "anna@example.com"
		b, _ := json.Marshal(md)
		os.WriteFile(authFile(e), b, 0o600)
	}
	var seen []string
	e.Mux.HandleFunc("POST /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		w.WriteHeader(401)
		io.WriteString(w, `{"error":{"message":"Unauthorized"}}`)
	})
	r := e.Run("api", "create-client", "--input", `{"data":{"name":"X"}}`, "--json")
	if r.Code != 3 || !strings.Contains(r.Stderr, "sign-in changed") || len(seen) != 1 {
		t.Fatalf("got %+v, requests %v", r, seen)
	}
	if md := readJSON(t, authFile(e)); md["access_token"] != "anna-at" {
		t.Fatalf("Anna's sign-in was overwritten: %v", md)
	}
}

func TestGrantNeverKeepsTheNameOfThePreviousAccount(t *testing.T) {
	f := &fakeAPI{tokens: []tokenAnswer{granted("at1", "rt1"), granted("bad-token", "rt2")}}
	e := newEnv(t, f)
	if r := e.Run("auth", "login"); r.Code != 0 {
		t.Fatalf("login: %+v", r)
	}
	e.Run("auth", "grant", "entity.clients:a")
	md := readJSON(t, authFile(e))
	if md["user_email"] != nil || md["user_name"] != nil {
		t.Fatalf("auth.json keeps the previous account: %v", md)
	}
}

func TestARequestIsNeverRepeatedWithAKeychainEntryOfAnotherSignIn(t *testing.T) {
	e := newEnv(t, &fakeAPI{tokens: []tokenAnswer{granted("mario-at", "mario-rt")}})
	if r := e.Run("auth", "login", "--grant", "entity.clients:a"); r.Code != 0 {
		t.Fatalf("login: %+v", r)
	}
	var seen []string
	e.Mux.HandleFunc("POST /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		if len(seen) == 1 {
			// A release candidate signs in as Anna in another folder sharing the entry.
			e.Keyring.Set(e.KeyringAccount(), `{"access_token":"anna-at","refresh_token":"anna-rt"}`)
			w.WriteHeader(401)
			io.WriteString(w, `{"error":{"message":"Unauthorized"}}`)
			return
		}
		io.WriteString(w, `{"data":{"id":1}}`)
	})
	r := e.Run("api", "create-client", "--input", `{"data":{"name":"X"}}`, "--json")
	if r.Code != 3 || len(seen) != 1 {
		t.Fatalf("got %+v, requests %v", r, seen)
	}
}
