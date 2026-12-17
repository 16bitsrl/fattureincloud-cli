package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/cli"
	"github.com/16bitsrl/fattureincloud-cli/internal/clitest"
)

func TestVersionWorksOfflineWithoutCredentials(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("--version")
	if r.Code != 0 || r.Stdout != "fic 2.0.0-test\n" || r.Stderr != "" {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("version", "--json")
	var v map[string]string
	if err := json.Unmarshal([]byte(r.Stdout), &v); err != nil || v["version"] != "2.0.0-test" {
		t.Fatalf("version --json: %+v", r)
	}
}

func TestBareCommandShowsNextStepWithoutANSIInAPipe(t *testing.T) {
	e := clitest.New(t)
	r := e.Run()
	if r.Code != 0 || !strings.Contains(r.Stdout, "Not signed in yet. Start with: fic auth login") {
		t.Fatalf("got %+v", r)
	}
	if strings.Contains(r.Stdout, "\x1b[") {
		t.Fatalf("ANSI codes in a pipe: %q", r.Stdout)
	}
}

func TestUnknownCommandIsAUsageErrorAsJSONOnStderr(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("nope", "--json")
	if r.Code != 2 || r.Stdout != "" {
		t.Fatalf("got %+v", r)
	}
	var env struct{ Error map[string]any }
	if err := json.Unmarshal([]byte(r.Stderr), &env); err != nil || env.Error["kind"] != "usage" {
		t.Fatalf("stderr is not one JSON error: %q", r.Stderr)
	}
}

func TestUnknownFlagIsUsageInPlainText(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("version", "--bogus")
	if r.Code != 2 || !strings.HasPrefix(r.Stderr, "error: ") {
		t.Fatalf("got %+v", r)
	}
}

func TestMigratesA1xSignInIntoTheKeychain(t *testing.T) {
	e := clitest.New(t)
	dir := e.ConfigDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := `{"access_token":"AT","refresh_token":"RT","token_type":"bearer","expires_in":86400,"client_id":"cid","client_secret":null,"user_name":"Mario Rossi","user_email":"mario@example.com","scopes":["entity.clients:r"],"expires_at":1797580988}`
	os.WriteFile(filepath.Join(dir, "auth.json"), []byte(legacy), 0o600)
	os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"company_id": 90792}`), 0o644)
	os.WriteFile(filepath.Join(dir, "update-check.json"), []byte(`{}`), 0o644)

	r := e.Run("--json")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	var s map[string]any
	json.Unmarshal([]byte(r.Stdout), &s)
	if s["signed_in"] != true || s["user_email"] != "mario@example.com" || s["company_id"] != float64(90792) {
		t.Fatalf("status: %v", s)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	if strings.Contains(string(data), `"AT"`) || strings.Contains(string(data), `"RT"`) {
		t.Fatalf("tokens left in auth.json: %s", data)
	}
	if !strings.Contains(string(data), `"credential_store": "keyring"`) {
		t.Fatalf("credential store not recorded: %s", data)
	}
	if v, err := e.Keyring.Get(e.KeyringAccount()); err != nil || !strings.Contains(v, `"AT"`) {
		t.Fatalf("keychain: %q %v", v, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "update-check.json")); !os.IsNotExist(err) {
		t.Fatalf("1.x update-check.json still there")
	}
}

func TestMigrationKeepsTokensInTheFileWhenTheKeychainIsUnavailable(t *testing.T) {
	e := clitest.New(t)
	e.Keyring.Fail = true
	dir := e.ConfigDir()
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"access_token":"AT","user_email":"m@example.com"}`), 0o600)
	r := e.Run()
	if r.Code != 0 || !strings.Contains(r.Stdout, "Signed in") {
		t.Fatalf("got %+v", r)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	if !strings.Contains(string(data), `"AT"`) || !strings.Contains(string(data), `"credential_store": "file"`) {
		t.Fatalf("auth.json: %s", data)
	}
}

func TestCorruptConfigIsReportedAndNeverOverwritten(t *testing.T) {
	e := clitest.New(t)
	dir := e.ConfigDir()
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"access_token": `), 0o600)
	r := e.Run("--json")
	data, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	if string(data) != `{"access_token": ` {
		t.Fatalf("corrupt file changed: %q", data)
	}
	if !strings.Contains(r.Stdout+r.Stderr, "auth.json") {
		t.Fatalf("path not named: %+v", r)
	}
}

func TestLegacyColonNamesAreRewritten(t *testing.T) {
	e := clitest.New(t)
	// "help:exit-codes" is not a 1.x name, but the rewrite is generic:
	// a namespace:name first argument becomes "namespace name".
	r := e.Run("help:exit-codes")
	if r.Code != 0 || !strings.Contains(r.Stdout, "130") {
		t.Fatalf("got %+v", r)
	}
}

func TestLegacyColonNamesAreRewrittenAfterAGlobalFlagWithAValue(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("--color", "never", "auth:status", "--json")
	if r.Code != 0 || !strings.Contains(r.Stdout, `"authenticated"`) {
		t.Fatalf("got %+v", r)
	}
}

func TestHelpOfALegacyColonName(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("help", "auth:login")
	if r.Code != 0 || !strings.Contains(r.Stdout, "fic auth login") {
		t.Fatalf("got %+v", r)
	}
	if strings.Contains(r.Stderr, "is now") {
		t.Fatalf("reminder for help: %q", r.Stderr)
	}
}

func TestInvalidColorValueIsAUsageError(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("version", "--color", "blue")
	if r.Code != 2 || !strings.Contains(r.Stderr, "--color") {
		t.Fatalf("got %+v", r)
	}
}

func TestLogoutKeepsTheSignInWhenTheKeychainCannotBeCleared(t *testing.T) {
	e := clitest.New(t)
	dir := e.ConfigDir()
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"schema_version":2,"credential_store":"keyring","keyring_account":"`+e.KeyringAccount()+`","session_id":"s1","user_email":"m@example.com"}`), 0o600)
	e.Keyring.Set(e.KeyringAccount(), `{"access_token":"AT"}`)
	e.Keyring.Fail = true
	r := e.Run("auth", "logout")
	if r.Code == 0 || !strings.Contains(r.Stderr, "keychain") {
		t.Fatalf("got %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "auth.json")); err != nil {
		t.Fatalf("auth.json removed although the keychain still holds the tokens")
	}
}

func TestWithoutSignInAndCompanyTheSignInComesFirst(t *testing.T) {
	e := clitest.New(t)
	for _, args := range [][]string{{"api", "get-client", "--client-id", "1"}, {"clients", "search", "rossi"}} {
		r := e.Run(args...)
		if r.Code != 3 || !strings.Contains(r.Stderr, "fic auth login") {
			t.Fatalf("%v: got %+v", args, r)
		}
	}
}

func TestThe1xSignInOfTheDefaultFolderMovesToItsOwnKeychainAccount(t *testing.T) {
	e := clitest.New(t)
	delete(e.Vars, "FIC_CONFIG_DIR")
	dir := filepath.Join(e.Vars["HOME"], ".config", "fattureincloud-cli")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"access_token":"AT","user_email":"m@example.com"}`), 0o600)
	if r := e.Run(); r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	account := e.KeyringAccount()
	if v, err := e.Keyring.Get(account); err != nil || !strings.Contains(v, `"AT"`) {
		t.Fatalf("1.x sign-in not moved to %s: %q %v", account, v, err)
	}
}

func TestAScratchFolderWithoutKeyringLeavesTheRealSignInAlone(t *testing.T) {
	e := clitest.New(t)
	// The real sign-in, in the default folder.
	e.Keyring.Set("default", `{"access_token":"REAL"}`)
	e.Vars["FIC_NO_KEYRING"] = "1"
	dir := e.ConfigDir()
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"schema_version":2,"credential_store":"file","access_token":"SCRATCH"}`), 0o600)
	for _, args := range [][]string{{"auth", "logout"}, {"config", "reset", "--yes"}} {
		if r := e.Run(args...); r.Code != 0 {
			t.Fatalf("%v: %+v", args, r)
		}
	}
	if v, err := e.Keyring.Get("default"); err != nil || v != `{"access_token":"REAL"}` {
		t.Fatalf("the real keychain entry was touched: %q %v", v, err)
	}
}

func TestDoctorAndAuthStatusChangeNoFile(t *testing.T) {
	for _, args := range [][]string{{"doctor", "--json"}, {"auth", "status", "--json"}, {"auth", "status"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			e := clitest.New(t)
			e.Serve()
			dir := e.ConfigDir()
			os.MkdirAll(filepath.Join(dir, "cache"), 0o700)
			files := map[string]string{
				"auth.json":                            `{"access_token":"AT","user_email":"m@example.com","expires_at":1797580988}`,
				"update-check.json":                    `{"checked_at":1,"latest":"1.4.2"}`,
				"cache/fattureincloud-normalized.yaml": "openapi: 3.0.0\n",
				"cache/mine.txt":                       "keep me",
			}
			for name, data := range files {
				os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600)
			}
			r := e.Run(args...)
			if !strings.Contains(r.Stdout, "m@example.com") {
				t.Fatalf("the 1.x sign-in is not reported: %+v", r)
			}
			for name, data := range files {
				if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != data {
					t.Fatalf("%s changed: %q %v", name, got, err)
				}
			}
			if _, err := e.Keyring.Get(e.KeyringAccount()); err == nil {
				t.Fatal("tokens moved to the keychain")
			}
		})
	}
}

func TestMigrationRemovesOnlyThe1xFiles(t *testing.T) {
	e := clitest.New(t)
	dir := e.ConfigDir()
	os.MkdirAll(filepath.Join(dir, "cache"), 0o700)
	os.WriteFile(filepath.Join(dir, "update-check.json"), []byte(`{}`), 0o600)
	os.WriteFile(filepath.Join(dir, "cache", "fattureincloud-normalized.yaml"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(dir, "cache", "mine.txt"), []byte("keep me"), 0o600)
	if r := e.Run(); r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "cache", "fattureincloud-normalized.yaml")); !os.IsNotExist(err) {
		t.Fatal("1.x spec cache left behind")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "cache", "mine.txt")); err != nil || string(data) != "keep me" {
		t.Fatalf("unrelated file removed: %v", err)
	}
	os.Remove(filepath.Join(dir, "cache", "mine.txt"))
	os.WriteFile(filepath.Join(dir, "cache", "fattureincloud-normalized.yaml"), []byte("x"), 0o600)
	if r := e.Run(); r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "cache")); !os.IsNotExist(err) {
		t.Fatal("empty 1.x cache folder left behind")
	}
}

func TestOverviewReflectsFICTokenAndFICCompanyID(t *testing.T) {
	e := clitest.New(t)
	dir := e.ConfigDir()
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"schema_version":2,"credential_store":"keyring","keyring_account":"`+e.KeyringAccount()+`","session_id":"s1","user_email":"stored@example.com","user_name":"Stored"}`), 0o600)
	os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"schema_version":1,"company_id":1}`), 0o600)
	e.Keyring.Fail = true // the keychain must not be read
	e.Vars["FIC_TOKEN"] = "env-token"
	e.Vars["FIC_COMPANY_ID"] = "90792"
	r := e.Run("--json")
	var s map[string]any
	if err := json.Unmarshal([]byte(r.Stdout), &s); err != nil || r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	if s["signed_in"] != true || s["token_from"] != "FIC_TOKEN" || s["user_email"] != nil || s["user_name"] != nil || s["company_id"] != float64(90792) || s["next_step"] != nil {
		t.Fatalf("status: %v", s)
	}
	if r := e.Run(); !strings.Contains(r.Stdout, "with the token in FIC_TOKEN, default company 90792") {
		t.Fatalf("human: %+v", r)
	}

	// FIC_COMPANY_ID alone: the company is known, the sign-in is missing.
	e2 := clitest.New(t)
	e2.Vars["FIC_COMPANY_ID"] = "90792"
	r = e2.Run("--json")
	json.Unmarshal([]byte(r.Stdout), &s)
	if s["signed_in"] != false || s["company_id"] != float64(90792) || s["next_step"] != "fic auth login" {
		t.Fatalf("status: %v", s)
	}
}

// Review finding A27: `fic auth bogus --json` printed help and exited 0.
// An unknown subcommand of any group is a usage error: exit 2, nothing on
// stdout, one JSON error.
func TestUnknownSubcommandOfEveryGroupIsAUsageError(t *testing.T) {
	var io bytes.Buffer
	root := cli.NewRoot(app.New("test", "", strings.NewReader(""), &io, &io))
	var groups [][]string
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			if sub.HasSubCommands() {
				groups = append(groups, strings.Fields(strings.TrimPrefix(sub.CommandPath(), "fic ")))
				walk(sub)
			}
		}
	}
	walk(root)
	groups = append(groups, []string{"completion"})
	if len(groups) < 5 {
		t.Fatalf("only %d groups found: %v", len(groups), groups)
	}
	e := clitest.New(t)
	for _, g := range groups {
		args := append(append([]string{}, g...), "bogus", "--json")
		r := e.Run(args...)
		if r.Code != 2 || r.Stdout != "" {
			t.Errorf("fic %s: got %+v", strings.Join(args, " "), r)
			continue
		}
		var env struct{ Error map[string]any }
		if err := json.Unmarshal([]byte(r.Stderr), &env); err != nil || env.Error["kind"] != "usage" {
			t.Errorf("fic %s: stderr %q", strings.Join(args, " "), r.Stderr)
		}
	}
	r := e.Run("auth", "logn")
	if r.Code != 2 || !strings.Contains(r.Stderr, "fic auth login") {
		t.Fatalf("fic auth logn: %+v", r)
	}
	// Without arguments a group still prints its help and succeeds.
	r = e.Run("auth")
	if r.Code != 0 || !strings.Contains(r.Stdout, "fic auth [command]") || strings.Contains(r.Stdout, "fic auth [flags]") {
		t.Fatalf("fic auth: %+v", r)
	}
}

func TestMovingThe1xSignInIsAnnouncedOnlyToPeople(t *testing.T) {
	for _, args := range [][]string{{"--json"}, {}} {
		e := clitest.New(t)
		os.MkdirAll(e.ConfigDir(), 0o700)
		os.WriteFile(filepath.Join(e.ConfigDir(), "auth.json"), []byte(`{"access_token":"AT","user_email":"m@example.com"}`), 0o600)
		r := e.Run(args...)
		announced := strings.Contains(r.Stderr, "moved to the system keychain")
		if r.Code != 0 || announced != (len(args) == 0) {
			t.Fatalf("%v: %+v", args, r)
		}
		if r = e.Run(args...); strings.Contains(r.Stderr, "keychain") {
			t.Fatalf("announced twice: %+v", r)
		}
	}
}
