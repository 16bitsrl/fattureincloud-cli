package config_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/16bitsrl/fattureincloud-cli/internal/config"
)

// countingKeyring records every call, to prove a profile never touched it.
type countingKeyring struct {
	config.MemoryKeyring
	mu    sync.Mutex
	calls []string
}

func (k *countingKeyring) record(op, account string) {
	k.mu.Lock()
	k.calls = append(k.calls, op+" "+account)
	k.mu.Unlock()
}

func (k *countingKeyring) Get(account string) (string, error) {
	k.record("get", account)
	return k.MemoryKeyring.Get(account)
}

func (k *countingKeyring) Set(account, secret string) error {
	k.record("set", account)
	return k.MemoryKeyring.Set(account, secret)
}

func (k *countingKeyring) Delete(account string) error {
	k.record("delete", account)
	return k.MemoryKeyring.Delete(account)
}

func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

func pathsFor(t *testing.T, configDir string) config.Paths {
	t.Helper()
	home := t.TempDir()
	return config.ResolvePaths(env(map[string]string{"HOME": home, "FIC_CONFIG_DIR": configDir}), "linux")
}

func openStore(t *testing.T, p config.Paths, kr config.Keyring, noKeyring bool) *config.Store {
	t.Helper()
	st, err := config.Open(p, kr, config.Options{NoKeyring: noKeyring})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestKeyringAccountIsDefaultOnlyForTheDefaultFolder(t *testing.T) {
	home := t.TempDir()
	resolve := func(configDir string) config.Paths {
		return config.ResolvePaths(env(map[string]string{"HOME": home, "FIC_CONFIG_DIR": configDir}), "linux")
	}
	def := resolve("")
	if got := def.KeyringAccount(); got != "default" {
		t.Fatalf("default folder: %q", got)
	}
	same := resolve(filepath.Join(home, ".config", "fattureincloud-cli") + "/")
	if got := same.KeyringAccount(); got != "default" {
		t.Fatalf("FIC_CONFIG_DIR naming the default folder: %q", got)
	}
	a, b := resolve(filepath.Join(home, "a")), resolve(filepath.Join(home, "b"))
	if a.KeyringAccount() == "default" || b.KeyringAccount() == "default" || a.KeyringAccount() == b.KeyringAccount() {
		t.Fatalf("other folders must have their own account: %q %q", a.KeyringAccount(), b.KeyringAccount())
	}
	if again := resolve(filepath.Join(home, "a", ".", "x", "..")); again.KeyringAccount() != a.KeyringAccount() {
		t.Fatalf("the same folder written differently: %q != %q", again.KeyringAccount(), a.KeyringAccount())
	}
}

func TestProfilesInOtherFoldersKeepTheirOwnSignIn(t *testing.T) {
	kr := &config.MemoryKeyring{}
	root := t.TempDir()
	stA := openStore(t, pathsFor(t, filepath.Join(root, "a")), kr, false)
	stB := openStore(t, pathsFor(t, filepath.Join(root, "b")), kr, false)
	if err := stA.SaveSession(&config.Session{AccessToken: "TOKA", UserEmail: "a@example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := stB.SaveSession(&config.Session{AccessToken: "TOKB", UserEmail: "b@example.com"}); err != nil {
		t.Fatal(err)
	}
	sa, err := stA.Session()
	if err != nil || sa.AccessToken != "TOKA" {
		t.Fatalf("profile A reads %q (%v)", sa.AccessToken, err)
	}
	if err := stB.ClearSession(); err != nil {
		t.Fatal(err)
	}
	if sa, _ := stA.Session(); sa.AccessToken != "TOKA" {
		t.Fatalf("signing out of B signed out A: %q", sa.AccessToken)
	}
}

func TestFileStoreProfilesNeverTouchTheKeychain(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		name      string
		noKeyring bool
	}{{"FIC_NO_KEYRING", true}, {"credential_store file", false}} {
		t.Run(tc.name, func(t *testing.T) {
			kr := &countingKeyring{}
			p := pathsFor(t, filepath.Join(root, tc.name))
			st := openStore(t, p, kr, tc.noKeyring)
			sess := &config.Session{AccessToken: "AT", RefreshToken: "RT", CredentialStore: config.StoreFile}
			if err := st.SaveSession(sess); err != nil {
				t.Fatal(err)
			}
			if s, err := st.Session(); err != nil || s.AccessToken != "AT" {
				t.Fatalf("session: %+v %v", s, err)
			}
			sess.AccessToken = "AT2" // a refresh
			if err := st.SaveSession(sess); err != nil {
				t.Fatal(err)
			}
			if err := st.ClearSession(); err != nil {
				t.Fatal(err)
			}
			if err := st.SaveSession(sess); err != nil {
				t.Fatal(err)
			}
			if _, err := config.Reset(p, kr, time.Now(), tc.noKeyring); err != nil {
				t.Fatal(err)
			}
			if len(kr.calls) != 0 {
				t.Fatalf("keychain touched: %v", kr.calls)
			}
		})
	}
}

func TestMovingAKeychainSignInToAFileRemovesItsOwnKeychainCopy(t *testing.T) {
	kr := &config.MemoryKeyring{}
	root := t.TempDir()
	p := pathsFor(t, filepath.Join(root, "p"))
	st := openStore(t, p, kr, false)
	if err := st.SaveSession(&config.Session{AccessToken: "AT"}); err != nil {
		t.Fatal(err)
	}
	if _, err := kr.Get(p.KeyringAccount()); err != nil {
		t.Fatalf("not in the keychain: %v", err)
	}
	if err := st.SaveSession(&config.Session{AccessToken: "AT", CredentialStore: config.StoreFile}); err != nil {
		t.Fatal(err)
	}
	if _, err := kr.Get(p.KeyringAccount()); err == nil {
		t.Fatal("stale keychain copy left behind")
	}
}

func TestResetForgetsOnlyThisFoldersKeychainEntry(t *testing.T) {
	kr := &config.MemoryKeyring{}
	root := t.TempDir()
	pa, pb := pathsFor(t, filepath.Join(root, "a")), pathsFor(t, filepath.Join(root, "b"))
	stA, stB := openStore(t, pa, kr, false), openStore(t, pb, kr, false)
	stA.SaveSession(&config.Session{AccessToken: "TOKA"})
	stB.SaveSession(&config.Session{AccessToken: "TOKB"})
	if _, err := config.Reset(pb, kr, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := kr.Get(pb.KeyringAccount()); err == nil {
		t.Fatal("B still in the keychain")
	}
	if sa, _ := stA.Session(); sa.AccessToken != "TOKA" {
		t.Fatalf("reset of B signed out A")
	}
	if _, err := os.Stat(pa.AuthFile()); err != nil {
		t.Fatal(err)
	}
}

func TestReadOnlyStoreReadsA1xFolderWithoutMovingIt(t *testing.T) {
	root := t.TempDir()
	p := config.Paths{ConfigDir: filepath.Join(root, "new"), LegacyConfigDir: filepath.Join(root, "old")}
	os.MkdirAll(p.LegacyConfigDir, 0o700)
	legacyAuth := filepath.Join(p.LegacyConfigDir, "auth.json")
	os.WriteFile(legacyAuth, []byte(`{"access_token":"AT"}`), 0o600)
	kr := &countingKeyring{}
	st, err := config.Open(p, kr, config.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if s, err := st.Session(); err != nil || s.AccessToken != "AT" {
		t.Fatalf("session: %+v %v", s, err)
	}
	if _, err := os.Stat(p.ConfigDir); !os.IsNotExist(err) {
		t.Fatal("the 1.x folder was moved")
	}
	if data, _ := os.ReadFile(legacyAuth); string(data) != `{"access_token":"AT"}` {
		t.Fatalf("auth.json changed: %s", data)
	}
	if len(kr.calls) != 0 {
		t.Fatalf("keychain touched: %v", kr.calls)
	}
}

func TestResetReportsASignInLeftInTheKeychain(t *testing.T) {
	kr := &config.MemoryKeyring{}
	p := pathsFor(t, filepath.Join(t.TempDir(), "cfg"))
	st := openStore(t, p, kr, false)
	st.SaveSession(&config.Session{AccessToken: "TOK"})
	kr.Fail = true
	moved, err := config.Reset(p, kr, time.Now(), false)
	if !errors.Is(err, config.ErrKeyringUnavailable) || len(moved) != 1 {
		t.Fatalf("moved %v, err %v", moved, err)
	}
	// A second reset, once the keychain works, still removes the entry.
	kr.Fail = false
	if _, err := config.Reset(p, kr, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := kr.Get(p.KeyringAccount()); err == nil {
		t.Fatal("sign-in left in the keychain")
	}
}

func TestResetsInTheSameSecondKeepEveryBackup(t *testing.T) {
	p := pathsFor(t, filepath.Join(t.TempDir(), "cfg"))
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	var all []string
	for _, content := range []string{`{"a":1}`, `{"a":2}`, `{"a":3}`} {
		os.MkdirAll(p.ConfigDir, 0o700)
		os.WriteFile(p.ConfigFile(), []byte(content), 0o600)
		moved, err := config.Reset(p, &config.MemoryKeyring{}, now, true)
		if err != nil || len(moved) != 1 {
			t.Fatalf("moved %v, err %v", moved, err)
		}
		all = append(all, moved[0])
	}
	for i, path := range all {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != fmt.Sprintf(`{"a":%d}`, i+1) {
			t.Fatalf("backup %d (%s): %q %v (all: %v)", i, path, data, err, all)
		}
	}
}

func TestResetWaitsForTheSignInLock(t *testing.T) {
	kr := &config.MemoryKeyring{}
	p := pathsFor(t, filepath.Join(t.TempDir(), "cfg"))
	st := openStore(t, p, kr, false)
	st.SaveSession(&config.Session{AccessToken: "TOK"})
	lock, err := st.LockAuth()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := config.Reset(p, kr, time.Now(), false)
		done <- err
	}()
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(p.AuthFile()); err != nil {
		t.Fatal("reset moved auth.json while another process held the sign-in lock")
	}
	lock.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.AuthFile()); !os.IsNotExist(err) {
		t.Fatal("auth.json not moved")
	}
}

func TestMovingThe1xSignInToTheKeychainIsAnnouncedOnce(t *testing.T) {
	p := pathsFor(t, filepath.Join(t.TempDir(), "cfg"))
	os.MkdirAll(p.ConfigDir, 0o700)
	os.WriteFile(p.AuthFile(), []byte(`{"access_token":"AT","user_email":"m@example.com"}`), 0o600)
	var notices []string
	opts := config.Options{Notice: func(s string) { notices = append(notices, s) }}
	for range 2 {
		if _, err := config.Open(p, &config.MemoryKeyring{}, opts); err != nil {
			t.Fatal(err)
		}
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "keychain") {
		t.Fatalf("notices: %q", notices)
	}
}

func TestAFailedMoveOfThe1xFolderIsReportedWithBothPaths(t *testing.T) {
	// A folder cannot be moved inside itself: the rename fails.
	legacy := filepath.Join(t.TempDir(), "old")
	p := config.Paths{ConfigDir: filepath.Join(legacy, "inner", "fattureincloud-cli"), LegacyConfigDir: legacy}
	os.MkdirAll(p.LegacyConfigDir, 0o700)
	var warnings []string
	config.Open(p, &config.MemoryKeyring{}, config.Options{Warn: func(s string) { warnings = append(warnings, s) }})
	if len(warnings) != 1 || !strings.Contains(warnings[0], p.LegacyConfigDir) || !strings.Contains(warnings[0], p.ConfigDir) {
		t.Fatalf("warnings: %q", warnings)
	}
}
