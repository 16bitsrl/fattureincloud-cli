package configcmd_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/16bitsrl/fattureincloud-cli/internal/clitest"
)

func TestConfigSetGetShowsTheSourceAndPrecedence(t *testing.T) {
	e := clitest.New(t)
	delete(e.Vars, "FIC_NO_UPDATE_CHECK")
	r := e.Run("config", "get", "company_id")
	if r.Code != 1 || !strings.Contains(r.Stderr, "fic config set company_id") {
		t.Fatalf("unset: %+v", r)
	}
	r = e.Run("config", "get", "updates", "--json")
	if strings.TrimSpace(r.Stdout) != `{"key":"updates","value":"notify","source":"default"}` {
		t.Fatalf("default: %+v", r)
	}
	if r = e.Run("config", "set", "company_id", "42"); r.Code != 0 {
		t.Fatalf("set: %+v", r)
	}
	r = e.Run("config", "get", "company_id")
	if r.Code != 0 || r.Stdout != "42\n" {
		t.Fatalf("get: %+v", r)
	}
	// The value written by fic config set is the one fic company uses.
	if r = e.Run("company", "current"); r.Stdout != "42\n" {
		t.Fatalf("company current: %+v", r)
	}
	e.Vars["FIC_COMPANY_ID"] = "7"
	r = e.Run("config", "get", "company_id", "--json")
	if strings.TrimSpace(r.Stdout) != `{"key":"company_id","value":7,"source":"env","env":"FIC_COMPANY_ID"}` {
		t.Fatalf("env: %+v", r)
	}
	r = e.Run("config", "get", "company_id")
	if r.Stdout != "7\n" || !strings.Contains(r.Stderr, "FIC_COMPANY_ID") {
		t.Fatalf("env human: %+v", r)
	}
	delete(e.Vars, "FIC_COMPANY_ID")
	if r = e.Run("config", "unset", "company_id"); r.Code != 0 {
		t.Fatalf("unset: %+v", r)
	}
	if r = e.Run("config", "get", "company_id"); r.Code != 1 {
		t.Fatalf("after unset: %+v", r)
	}
}

func TestConfigSetAcceptsOnlyKnownKeysAndValues(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("config", "set", "colour", "red")
	if r.Code != 2 || !strings.Contains(r.Stderr, "company_id, updates") {
		t.Fatalf("unknown key: %+v", r)
	}
	r = e.Run("config", "set", "updates", "sometimes")
	if r.Code != 2 || !strings.Contains(r.Stderr, "notify|off") {
		t.Fatalf("bad value: %+v", r)
	}
	r = e.Run("config", "set", "company_id", "-3")
	if r.Code != 2 {
		t.Fatalf("bad id: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(e.ConfigDir(), "config.json")); !os.IsNotExist(err) {
		t.Fatalf("config written after invalid input")
	}
}

func TestConfigSetKeepsUnknownKeys(t *testing.T) {
	e := clitest.New(t)
	os.MkdirAll(e.ConfigDir(), 0o700)
	path := filepath.Join(e.ConfigDir(), "config.json")
	os.WriteFile(path, []byte(`{"future_key": true}`), 0o600)
	if r := e.Run("config", "set", "updates", "off"); r.Code != 0 {
		t.Fatalf("%+v", r)
	}
	data, _ := os.ReadFile(path)
	var m map[string]any
	json.Unmarshal(data, &m)
	if m["future_key"] != true || m["updates"] != "off" {
		t.Fatalf("config.json: %s", data)
	}
}

func TestConfigListAndPath(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("config", "list")
	if r.Code != 0 || r.Stdout != "company_id\t\tnot set\nupdates\toff\tFIC_NO_UPDATE_CHECK\n" {
		t.Fatalf("list: %q", r.Stdout)
	}
	delete(e.Vars, "FIC_NO_UPDATE_CHECK")
	e.Run("config", "set", "updates", "off")
	r = e.Run("config", "list")
	if r.Code != 0 || r.Stdout != "company_id\t\tnot set\nupdates\toff\tconfig\n" {
		t.Fatalf("list: %q", r.Stdout)
	}
	r = e.Run("config", "list", "--json")
	var items []map[string]any
	if err := json.Unmarshal([]byte(r.Stdout), &items); err != nil || len(items) != 2 || items[0]["value"] != nil || items[1]["allowed_values"] == nil {
		t.Fatalf("list json: %+v", r)
	}
	r = e.Run("config", "path")
	if r.Stdout != e.ConfigDir()+"\n" {
		t.Fatalf("path: %+v", r)
	}
}

func TestConfigResetNeedsConfirmationAndWorksOnCorruptFiles(t *testing.T) {
	e := clitest.New(t)
	os.MkdirAll(e.ConfigDir(), 0o700)
	auth := filepath.Join(e.ConfigDir(), "auth.json")
	os.WriteFile(auth, []byte(`{broken`), 0o600)
	r := e.Run("config", "reset")
	if r.Code != 2 || !strings.Contains(r.Stderr, "fic config reset --yes") {
		t.Fatalf("no confirmation: %+v", r)
	}
	if _, err := os.Stat(auth); err != nil {
		t.Fatalf("file moved without confirmation")
	}
	r = e.Run("config", "reset", "--yes", "--json")
	var out struct{ Moved []string }
	if err := json.Unmarshal([]byte(r.Stdout), &out); err != nil || r.Code != 0 || len(out.Moved) != 1 || !strings.Contains(out.Moved[0], "auth.json.broken-") {
		t.Fatalf("reset: %+v", r)
	}
	if _, err := os.Stat(auth); !os.IsNotExist(err) {
		t.Fatalf("auth.json still there")
	}
	e.TTY = true
	r = e.RunStdin("n\n", "config", "reset")
	if r.Code != 1 {
		t.Fatalf("declined: %+v", r)
	}
}

func TestConfigResetFailsWhenTheKeychainKeepsTheSignIn(t *testing.T) {
	e := clitest.New(t)
	os.MkdirAll(e.ConfigDir(), 0o700)
	os.WriteFile(filepath.Join(e.ConfigDir(), "auth.json"), []byte(`{"schema_version":2,"credential_store":"keyring","keyring_account":"`+e.KeyringAccount()+`","session_id":"s1","user_email":"m@example.com"}`), 0o600)
	e.Keyring.Set(e.KeyringAccount(), `{"access_token":"AT","session_id":"s1"}`)
	e.Keyring.Fail = true
	r := e.Run("config", "reset", "--yes", "--json")
	var env struct{ Error map[string]any }
	if err := json.Unmarshal([]byte(r.Stderr), &env); err != nil || r.Code != 1 || r.Stdout != "" {
		t.Fatalf("got %+v", r)
	}
	if !strings.Contains(env.Error["message"].(string), "keychain") || !strings.Contains(env.Error["hint"].(string), "fic config reset --yes") {
		t.Errorf("error: %v", env.Error)
	}
	if _, ok := env.Error["moved"]; ok {
		t.Errorf("files moved although the keychain kept the sign-in: %v", env.Error)
	}
	r = e.Run("config", "reset", "--yes")
	if r.Code != 1 || !strings.Contains(r.Stderr, "keychain") {
		t.Fatalf("human: %+v", r)
	}
	e.Keyring.Fail = false
	if r = e.Run("config", "reset", "--yes"); r.Code != 0 {
		t.Fatalf("retry: %+v", r)
	}
	if _, err := e.Keyring.Get(e.KeyringAccount()); err == nil {
		t.Fatal("sign-in left in the keychain")
	}
}
