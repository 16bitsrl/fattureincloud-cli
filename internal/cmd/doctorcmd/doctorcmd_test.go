package doctorcmd_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/16bitsrl/fattureincloud-cli/internal/clitest"
)

type report struct {
	OK     bool `json:"ok"`
	Checks []struct {
		Name, Status, Message, Hint string
	} `json:"checks"`
}

func (r report) status(name string) string {
	for _, c := range r.Checks {
		if c.Name == name {
			return c.Status
		}
	}
	return ""
}

func serve(e *clitest.Env, date time.Time) {
	mux := e.Serve()
	mux.HandleFunc("GET /user/info", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", date.UTC().Format(http.TimeFormat))
		if r.Header.Get("Authorization") != "Bearer good" {
			w.WriteHeader(401)
			io.WriteString(w, `{"error":{"message":"Unauthorized"}}`)
			return
		}
		io.WriteString(w, `{"data":{"name":"Mario","surname":"Rossi","email":"mario@example.com"}}`)
	})
	mux.HandleFunc("GET /user/companies", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":{"companies":[{"id":42,"name":"Rossi Srl"}]}}`)
	})
}

func doctor(t *testing.T, e *clitest.Env) (report, clitest.Result) {
	t.Helper()
	r := e.Run("doctor", "--json")
	var rep report
	if err := json.Unmarshal([]byte(r.Stdout), &rep); err != nil {
		t.Fatalf("stdout is not the report: %+v", r)
	}
	if r.Stderr != "" {
		t.Fatalf("stderr under --json: %q", r.Stderr)
	}
	return rep, r
}

func TestDoctorFailsWhenNotSignedInButReportsOnStdout(t *testing.T) {
	e := clitest.New(t)
	serve(e, time.Now())
	rep, r := doctor(t, e)
	if r.Code != 1 || rep.OK || rep.status("signed_in") != "fail" || rep.status("api") != "ok" || rep.status("version") != "ok" {
		t.Fatalf("got %+v %+v", r, rep)
	}
	r = e.Run("doctor")
	if r.Code != 1 || !strings.Contains(r.Stdout, "fic auth login") || !strings.Contains(r.Stderr, "1 check failed") {
		t.Fatalf("human: %+v", r)
	}
}

func TestDoctorPassesWithAWorkingSignInAndCompany(t *testing.T) {
	e := clitest.New(t)
	serve(e, time.Now())
	if r := e.RunStdin("good", "auth", "login", "--with-token"); r.Code != 0 {
		t.Fatalf("login: %+v", r)
	}
	rep, r := doctor(t, e)
	if r.Code != 0 || !rep.OK {
		t.Fatalf("got %+v", rep)
	}
	for name, want := range map[string]string{"credential_store": "ok", "signed_in": "ok", "token_expiry": "ok", "refresh_token": "warn", "company": "ok", "api": "ok", "clock": "ok"} {
		if got := rep.status(name); got != want {
			t.Errorf("%s: %s, want %s (%+v)", name, got, want, rep)
		}
	}
	// A default company the account cannot access fails.
	e.Vars["FIC_COMPANY_ID"] = "99"
	rep, r = doctor(t, e)
	if r.Code != 1 || rep.status("company") != "fail" {
		t.Fatalf("got %+v", rep)
	}
}

func TestDoctorReportsAClockSkewAndARefusedToken(t *testing.T) {
	e := clitest.New(t)
	serve(e, time.Now().Add(-time.Hour))
	e.Vars["FIC_TOKEN"] = "revoked"
	rep, r := doctor(t, e)
	if r.Code != 1 || rep.status("api") != "fail" || rep.status("clock") != "warn" {
		t.Fatalf("got %+v", rep)
	}
}

func TestDoctorReportsACorruptFileWithoutChangingIt(t *testing.T) {
	e := clitest.New(t)
	serve(e, time.Now())
	os.MkdirAll(e.ConfigDir(), 0o700)
	path := filepath.Join(e.ConfigDir(), "config.json")
	os.WriteFile(path, []byte(`{"company_id": `), 0o600)
	rep, r := doctor(t, e)
	if r.Code != 1 || rep.status("config_file") != "fail" {
		t.Fatalf("got %+v", rep)
	}
	if data, _ := os.ReadFile(path); string(data) != `{"company_id": ` {
		t.Fatalf("file changed: %q", data)
	}
}

func TestDoctorAcceptsACompanyControlledByAnAccountant(t *testing.T) {
	e := clitest.New(t)
	mux := e.Serve()
	mux.HandleFunc("GET /user/info", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":{"name":"Studio","email":"studio@example.com"}}`)
	})
	mux.HandleFunc("GET /user/companies", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":{"companies":[{"id":42,"name":"Studio","type":"accountant","controlled_companies":[{"id":123,"name":"Client Srl","type":"company"}]}]}}`)
	})
	e.Vars["FIC_TOKEN"] = "tok"
	e.Vars["FIC_COMPANY_ID"] = "123"
	rep, r := doctor(t, e)
	if r.Code != 0 || rep.status("company") != "ok" {
		t.Fatalf("got %+v", rep)
	}
}

func TestDoctorWithAnExpiredRenewableTokenSaysItIsRenewed(t *testing.T) {
	e := clitest.New(t)
	var sent []string
	var renewals int
	mux := e.Serve()
	mux.HandleFunc("GET /user/info", func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Header.Get("Authorization"))
		w.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
		w.WriteHeader(401)
		io.WriteString(w, `{"error":{"message":"Unauthorized"}}`)
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) { renewals++ })
	os.MkdirAll(e.ConfigDir(), 0o700)
	auth := filepath.Join(e.ConfigDir(), "auth.json")
	content := fmt.Sprintf(`{"schema_version":2,"credential_store":"keyring","keyring_account":"`+e.KeyringAccount()+`","session_id":"s1","client_id":"cid","user_email":"m@example.com","expires_at":%d}`, time.Now().Add(-3*time.Hour).Unix())
	os.WriteFile(auth, []byte(content), 0o600)
	e.Keyring.Set(e.KeyringAccount(), `{"access_token":"expired","refresh_token":"RT","session_id":"s1"}`)
	e.Vars["FIC_COMPANY_ID"] = "42"

	rep, r := doctor(t, e)
	if r.Code != 0 || !rep.OK || rep.status("token_expiry") != "warn" || rep.status("api") != "ok" {
		t.Fatalf("got %+v", rep)
	}
	for _, c := range rep.Checks {
		if strings.Contains(c.Hint, "fic auth login") {
			t.Errorf("%s says to sign in again: %+v", c.Name, c)
		}
	}
	for _, h := range sent {
		if h != "" {
			t.Errorf("sent the expired token: %q", h)
		}
	}
	if renewals != 0 {
		t.Error("doctor renewed the sign-in")
	}
	if data, _ := os.ReadFile(auth); string(data) != content {
		t.Errorf("auth.json changed: %s", data)
	}
}

func TestDoctorChecksThe1xFolderItReadsOnWindows(t *testing.T) {
	e := clitest.New(t)
	serve(e, time.Now())
	home := e.Vars["HOME"]
	delete(e.Vars, "FIC_CONFIG_DIR")
	e.GOOS = "windows"
	e.Vars["USERPROFILE"] = home
	e.Vars["APPDATA"] = filepath.Join(home, "AppData", "Roaming")
	e.Vars["LOCALAPPDATA"] = filepath.Join(home, "AppData", "Local")
	// Only the 1.x folder exists, with a damaged sign-in.
	legacy := filepath.Join(home, ".config", "fattureincloud-cli")
	os.MkdirAll(legacy, 0o700)
	os.WriteFile(filepath.Join(legacy, "auth.json"), []byte("{"), 0o600)

	rep, r := doctor(t, e)
	if r.Code != 1 || rep.status("auth_file") != "fail" {
		t.Fatalf("got %+v", rep)
	}
	for _, c := range rep.Checks {
		if c.Name == "auth_file" && !strings.Contains(c.Message, legacy) {
			t.Errorf("auth_file does not name the 1.x file: %+v", c)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "AppData")); !os.IsNotExist(err) {
		t.Error("doctor created the new folder")
	}
}
