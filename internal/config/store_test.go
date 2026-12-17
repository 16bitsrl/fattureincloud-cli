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

func TestKeyringAccountFollowsTheFolder(t *testing.T) {
	home := t.TempDir()
	resolve := func(configDir string) config.Paths {
		return config.ResolvePaths(env(map[string]string{"HOME": home, "FIC_CONFIG_DIR": configDir}), "linux")
	}
	def := resolve("")
	if got := def.KeyringAccount(); got == "default" || !strings.HasPrefix(got, "dir-") {
		t.Fatalf("default folder: %q", got)
	}
	same := resolve(filepath.Join(home, ".config", "fattureincloud-cli") + "/")
	if got := same.KeyringAccount(); got != def.KeyringAccount() {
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
	if !errors.Is(err, config.ErrKeyringUnavailable) || len(moved) != 0 {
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

func TestKeyringAccountOfXDGAndWindowsFolders(t *testing.T) {
	home := t.TempDir()
	resolve := func(vars map[string]string) config.Paths {
		vars["HOME"] = home
		return config.ResolvePaths(env(vars), "linux")
	}
	alice := resolve(map[string]string{"XDG_CONFIG_HOME": filepath.Join(home, "alice")})
	bob := resolve(map[string]string{"XDG_CONFIG_HOME": filepath.Join(home, "bob")})
	if alice.KeyringAccount() == "default" || bob.KeyringAccount() == "default" || alice.KeyringAccount() == bob.KeyringAccount() {
		t.Fatalf("other XDG_CONFIG_HOME roots share an account: %q %q", alice.KeyringAccount(), bob.KeyringAccount())
	}
	if got := resolve(map[string]string{"XDG_CONFIG_HOME": filepath.Join(home, ".config")}).KeyringAccount(); got != resolve(map[string]string{}).KeyringAccount() {
		t.Fatalf("XDG_CONFIG_HOME naming ~/.config: %q", got)
	}
	appData := filepath.Join(home, "AppData", "Roaming")
	win := config.ResolvePaths(env(map[string]string{"USERPROFILE": home, "APPDATA": appData}), "windows")
	if got := win.KeyringAccount(); !strings.HasPrefix(got, "dir-") {
		t.Fatalf("Windows default folder: %q", got)
	}
}

func TestKeyringAccountFollowsSymlinks(t *testing.T) {
	home := t.TempDir()
	real := filepath.Join(home, "real")
	os.MkdirAll(real, 0o700)
	link := filepath.Join(home, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	resolve := func(dir string) config.Paths {
		return config.ResolvePaths(env(map[string]string{"HOME": home, "FIC_CONFIG_DIR": dir}), "linux")
	}
	if a, b := resolve(real).KeyringAccount(), resolve(link).KeyringAccount(); a != b {
		t.Fatalf("a folder and a link to it: %q != %q", a, b)
	}
	// Not created yet, below a link: the same account before and after.
	before := resolve(filepath.Join(link, "sub")).KeyringAccount()
	os.MkdirAll(filepath.Join(real, "sub"), 0o700)
	if after := resolve(filepath.Join(real, "sub")).KeyringAccount(); before != after {
		t.Fatalf("before and after creating the folder: %q != %q", before, after)
	}
	// The default folder is a link: it shares its target's account.
	os.MkdirAll(filepath.Join(home, ".config"), 0o700)
	os.Symlink(real, filepath.Join(home, ".config", "fattureincloud-cli"))
	if got := resolve("").KeyringAccount(); got != resolve(real).KeyringAccount() {
		t.Fatalf("the default folder as a link: %q", got)
	}
}

func TestFICNoKeyringNeverReadsAKeychainSignIn(t *testing.T) {
	kr := &countingKeyring{}
	p := pathsFor(t, filepath.Join(t.TempDir(), "cfg"))
	if err := openStore(t, p, kr, false).SaveSession(&config.Session{AccessToken: "AT", UserEmail: "m@example.com"}); err != nil {
		t.Fatal(err)
	}
	kr.calls = nil
	st := openStore(t, p, kr, true)
	md, err := st.Metadata()
	if err != nil || md.HasSignIn() {
		t.Fatalf("metadata: %+v %v", md, err)
	}
	s, err := st.Session()
	if err != nil || s.SignedIn() {
		t.Fatalf("session: %+v %v", s, err)
	}
	if !strings.Contains(s.Unusable, "FIC_NO_KEYRING") || !strings.Contains(s.UnusableHint, "FIC_NO_KEYRING=1 fic auth login") {
		t.Fatalf("explanation: %q %q", s.Unusable, s.UnusableHint)
	}
	if len(kr.calls) != 0 {
		t.Fatalf("keychain touched: %v", kr.calls)
	}
}

func TestAReleaseCandidateSignInOfAnotherFolderMustBeRenewed(t *testing.T) {
	// fic 2.0.0-rc kept the tokens of every folder under "default".
	kr := &countingKeyring{}
	kr.MemoryKeyring.Set("default", `{"access_token":"DEFAULT-AT"}`)
	rcAuth := `{"schema_version":2,"credential_store":"keyring","user_email":"rc@example.com","client_id":"cid"}`
	p := pathsFor(t, filepath.Join(t.TempDir(), "custom"))
	os.MkdirAll(p.ConfigDir, 0o700)
	os.WriteFile(p.AuthFile(), []byte(rcAuth), 0o600)
	st := openStore(t, p, kr, false)
	md, err := st.Metadata()
	if err != nil || md.HasSignIn() {
		t.Fatalf("metadata says signed in: %+v %v", md, err)
	}
	s, err := st.Session()
	if err != nil || s.SignedIn() || !strings.Contains(s.UnusableHint, "fic auth login") {
		t.Fatalf("session: %+v %v", s, err)
	}
	for _, c := range kr.calls {
		if c == "get default" {
			t.Fatalf("read another folder's sign-in: %v", kr.calls)
		}
	}
	// Signing in again makes it usable. "default" goes, as with logout:
	// no release candidate keychain sign-in can use it.
	if err := st.SaveSession(&config.Session{AccessToken: "NEW", UserEmail: "rc@example.com"}); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Session(); s.AccessToken != "NEW" || s.Unusable != "" {
		t.Fatalf("after signing in: %+v", s)
	}
	if _, err := kr.MemoryKeyring.Get("default"); err == nil {
		t.Fatal("the release candidate entry is left")
	}
}

func TestAReleaseCandidateKeychainSignInMustBeRenewedEvenInTheStandardFolder(t *testing.T) {
	// The entry may hold the tokens of a release candidate sign-in made in
	// another folder: nothing tells them apart.
	home := t.TempDir()
	p := config.ResolvePaths(env(map[string]string{"HOME": home}), "linux")
	kr := &config.MemoryKeyring{}
	kr.Set("default", `{"access_token":"AT"}`)
	os.MkdirAll(p.ConfigDir, 0o700)
	os.WriteFile(p.AuthFile(), []byte(`{"schema_version":2,"credential_store":"keyring","user_email":"m@example.com"}`), 0o600)
	st := openStore(t, p, kr, false)
	if md, _ := st.Metadata(); md.HasSignIn() {
		t.Fatalf("metadata: %+v", md)
	}
	if s, err := st.Session(); err != nil || s.SignedIn() || !strings.Contains(s.UnusableHint, "fic auth login") {
		t.Fatalf("session: %+v %v", s, err)
	}
}

func TestThe1xCleanupRemovesOnlyItsOwnFiles(t *testing.T) {
	p := pathsFor(t, filepath.Join(t.TempDir(), "cfg"))
	os.MkdirAll(p.ConfigDir, 0o700)
	cache := filepath.Join(p.ConfigDir, "cache")
	os.WriteFile(cache, []byte("mine"), 0o600)
	openStore(t, p, &config.MemoryKeyring{}, false)
	if data, err := os.ReadFile(cache); err != nil || string(data) != "mine" {
		t.Fatalf("a file named cache was removed: %v", err)
	}

	// A cache folder: the 1.x spec goes, the folder only when then empty.
	os.Remove(cache)
	os.MkdirAll(cache, 0o700)
	os.WriteFile(filepath.Join(cache, "fattureincloud-normalized.yaml"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(cache, "other"), []byte("x"), 0o600)
	openStore(t, p, &config.MemoryKeyring{}, false)
	if _, err := os.Stat(filepath.Join(cache, "fattureincloud-normalized.yaml")); !os.IsNotExist(err) {
		t.Fatal("the 1.x spec cache was kept")
	}
	if _, err := os.Stat(filepath.Join(cache, "other")); err != nil {
		t.Fatal("another file in the cache folder was removed")
	}
	os.Remove(filepath.Join(cache, "other"))
	openStore(t, p, &config.MemoryKeyring{}, false)
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatal("the empty 1.x cache folder was kept")
	}
}

func TestA1xSignInAfterTheMoveReplacesTheKeychainOne(t *testing.T) {
	home := t.TempDir()
	p := config.ResolvePaths(env(map[string]string{"HOME": home}), "linux")
	kr := &config.MemoryKeyring{}
	kr.Set("default", `{"access_token":"mario-at","refresh_token":"mario-rt"}`)
	os.MkdirAll(p.ConfigDir, 0o700)
	// fic 1.x signed in as Anna on top of the moved file, keeping its keys.
	os.WriteFile(p.AuthFile(), []byte(`{"schema_version":2,"credential_store":"keyring","session_id":"mario","user_email":"anna@example.com","access_token":"anna-at","refresh_token":"anna-rt","expires_in":86400}`), 0o600)
	st := openStore(t, p, kr, false)
	s, err := st.Session()
	if err != nil || s.AccessToken != "anna-at" || s.RefreshToken != "anna-rt" || s.UserEmail != "anna@example.com" || s.SessionID == "" || s.SessionID == "mario" {
		t.Fatalf("session: %+v %v", s, err)
	}
	raw, _ := os.ReadFile(p.AuthFile())
	if strings.Contains(string(raw), "anna-at") || strings.Contains(string(raw), "expires_in") {
		t.Fatalf("auth.json still holds the tokens: %s", raw)
	}
}

func TestStatusReadsA1xSignInAfterTheMoveLikeTheNextCommand(t *testing.T) {
	for _, noKeyring := range []bool{false, true} {
		home := t.TempDir()
		p := config.ResolvePaths(env(map[string]string{"HOME": home}), "linux")
		kr := &config.MemoryKeyring{}
		kr.Set("default", `{"access_token":"mario-at","refresh_token":"mario-rt"}`)
		os.MkdirAll(p.ConfigDir, 0o700)
		os.WriteFile(p.AuthFile(), []byte(`{"schema_version":2,"credential_store":"keyring","keyring_account":"default","session_id":"mario","user_email":"anna@example.com","access_token":"anna-at","refresh_token":null}`), 0o600)
		st, err := config.Open(p, kr, config.Options{ReadOnly: true, NoKeyring: noKeyring})
		if err != nil {
			t.Fatal(err)
		}
		s, err := st.Session()
		if err != nil || s.AccessToken != "anna-at" || s.RefreshToken != "" || s.CredentialStore != config.StoreFile || s.Unusable != "" || !s.SignedIn() {
			t.Fatalf("no keyring %v: %+v %v", noKeyring, s, err)
		}
	}
}

func TestAKeychainEntryOfAnotherSignInIsNeverUsed(t *testing.T) {
	kr := &config.MemoryKeyring{}
	p := config.ResolvePaths(env(map[string]string{"HOME": t.TempDir()}), "linux")
	if err := openStore(t, p, kr, false).SaveSession(&config.Session{AccessToken: "mario-at", UserEmail: "mario@example.com", CredentialStore: config.StoreKeyring, SessionID: config.NewSessionID()}); err != nil {
		t.Fatal(err)
	}
	// The entry now holds another sign-in's tokens.
	kr.Set(p.KeyringAccount(), `{"access_token":"anna-at","session_id":"anna"}`)
	s, err := openStore(t, p, kr, false).Session()
	if err != nil || s.SignedIn() || s.AccessToken != "" || s.Unusable == "" || !strings.Contains(s.UnusableHint, "fic auth login") {
		t.Fatalf("session: %+v %v", s, err)
	}
}

func TestAReleaseCandidateSignInNeverUsesTheEntryOfANewerSignIn(t *testing.T) {
	kr := &config.MemoryKeyring{}
	mario := config.ResolvePaths(env(map[string]string{"HOME": t.TempDir()}), "linux")
	// fic 2.0.0-rc saved Mario's sign-in under "default", without session ids.
	kr.Set("default", `{"access_token":"mario-at","refresh_token":"mario-rt"}`)
	os.MkdirAll(mario.ConfigDir, 0o700)
	os.WriteFile(mario.AuthFile(), []byte(`{"schema_version":2,"credential_store":"keyring","user_email":"mario@example.com"}`), 0o600)
	// Anna signs in with 2.0 in another home folder sharing the entry.
	anna := config.ResolvePaths(env(map[string]string{"HOME": t.TempDir()}), "linux")
	if err := openStore(t, anna, kr, false).SaveSession(&config.Session{AccessToken: "anna-at", CredentialStore: config.StoreKeyring, SessionID: config.NewSessionID()}); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(t, mario, kr, false).Session()
	if err != nil || s.SignedIn() || s.Unusable == "" {
		t.Fatalf("session: %+v %v", s, err)
	}
}

func TestASignInWhoseFileCannotBeSavedKeepsThePreviousOne(t *testing.T) {
	kr := &config.MemoryKeyring{}
	p := config.ResolvePaths(env(map[string]string{"HOME": t.TempDir()}), "linux")
	st := openStore(t, p, kr, false)
	if err := st.SaveSession(&config.Session{AccessToken: "mario-at", UserEmail: "mario@example.com", CredentialStore: config.StoreKeyring, SessionID: config.NewSessionID()}); err != nil {
		t.Fatal(err)
	}
	os.Chmod(p.ConfigDir, 0o500)
	err := st.SaveSession(&config.Session{AccessToken: "anna-at", UserEmail: "anna@example.com", CredentialStore: config.StoreKeyring, SessionID: config.NewSessionID()})
	os.Chmod(p.ConfigDir, 0o700)
	if err == nil {
		t.Skip("the folder stayed writable (running as root?)")
	}
	s, err := openStore(t, p, kr, false).Session()
	if err != nil || s.AccessToken != "mario-at" || s.UserEmail != "mario@example.com" {
		t.Fatalf("session: %+v %v", s, err)
	}
}

func TestSigningOutNeverRemovesTheKeychainEntryOfAnotherFolder(t *testing.T) {
	for _, how := range []string{"logout", "reset"} {
		t.Run(how, func(t *testing.T) {
			kr := &config.MemoryKeyring{}
			homes := []string{t.TempDir(), t.TempDir()}
			for i, who := range []string{"mario", "anna"} {
				p := config.ResolvePaths(env(map[string]string{"HOME": homes[i]}), "linux")
				if err := openStore(t, p, kr, false).SaveSession(&config.Session{AccessToken: who + "-at", CredentialStore: config.StoreKeyring, SessionID: config.NewSessionID()}); err != nil {
					t.Fatal(err)
				}
			}
			mario := openStore(t, config.ResolvePaths(env(map[string]string{"HOME": homes[0]}), "linux"), kr, false)
			var err error
			if how == "logout" {
				err = mario.ClearSession()
			} else {
				_, err = mario.Reset()
			}
			if err != nil {
				t.Fatal(err)
			}
			s, err := openStore(t, config.ResolvePaths(env(map[string]string{"HOME": homes[1]}), "linux"), kr, false).Session()
			if err != nil || s.AccessToken != "anna-at" {
				t.Fatalf("anna: %+v %v", s, err)
			}
		})
	}
}

func TestEveryHomeFolderHasItsOwnKeychainEntry(t *testing.T) {
	a := config.ResolvePaths(env(map[string]string{"HOME": t.TempDir()}), "linux")
	b := config.ResolvePaths(env(map[string]string{"HOME": t.TempDir()}), "linux")
	if a.KeyringAccount() == b.KeyringAccount() || a.KeyringAccount() == "default" {
		t.Fatalf("accounts: %q %q", a.KeyringAccount(), b.KeyringAccount())
	}
}

func TestARenewalWhoseFileCannotBeSavedKeepsTheNewTokens(t *testing.T) {
	kr := &config.MemoryKeyring{}
	p := config.ResolvePaths(env(map[string]string{"HOME": t.TempDir()}), "linux")
	st := openStore(t, p, kr, false)
	id := config.NewSessionID()
	if err := st.SaveSession(&config.Session{AccessToken: "at0", RefreshToken: "rt0", CredentialStore: config.StoreKeyring, SessionID: id}); err != nil {
		t.Fatal(err)
	}
	os.Chmod(p.ConfigDir, 0o500)
	err := st.SaveSession(&config.Session{AccessToken: "at1", RefreshToken: "rt1", CredentialStore: config.StoreKeyring, SessionID: id})
	os.Chmod(p.ConfigDir, 0o700)
	if err == nil {
		t.Skip("the folder stayed writable (running as root?)")
	}
	// The old refresh token was used up: the renewed one must survive.
	s, err := openStore(t, p, kr, false).Session()
	if err != nil || s.RefreshToken != "rt1" {
		t.Fatalf("session: %+v %v", s, err)
	}
}

func TestASaveNeverOverwritesASignInFic1xWroteMeanwhile(t *testing.T) {
	p := config.ResolvePaths(env(map[string]string{"HOME": t.TempDir()}), "linux")
	kr := &hookKeyring{}
	st := openStore(t, p, kr, false)
	id := config.NewSessionID()
	if err := st.SaveSession(&config.Session{AccessToken: "mario-at", CredentialStore: config.StoreKeyring, SessionID: id}); err != nil {
		t.Fatal(err)
	}
	kr.onSet = func() {
		// fic 1.x ignores the lock and signs in as Anna during the save.
		os.WriteFile(p.AuthFile(), []byte(`{"access_token":"anna-at","user_email":"anna@example.com"}`), 0o600)
	}
	if err := st.SaveSession(&config.Session{AccessToken: "mario-at2", CredentialStore: config.StoreKeyring, SessionID: id}); !errors.Is(err, config.ErrSignInChanged) {
		t.Fatalf("save: %v", err)
	}
	if raw, _ := os.ReadFile(p.AuthFile()); !strings.Contains(string(raw), "anna-at") {
		t.Fatalf("auth.json: %s", raw)
	}
}

type hookKeyring struct {
	config.MemoryKeyring
	onSet func()
}

func (k *hookKeyring) Set(account, secret string) error {
	err := k.MemoryKeyring.Set(account, secret)
	if k.onSet != nil {
		k.onSet()
	}
	return err
}

func TestSigningOutOfAReleaseCandidateSignInRemovesItsDefaultEntry(t *testing.T) {
	for _, how := range []string{"logout", "reset"} {
		t.Run(how, func(t *testing.T) {
			kr := &config.MemoryKeyring{}
			kr.Set("default", `{"access_token":"rc-at"}`)
			p := config.ResolvePaths(env(map[string]string{"HOME": t.TempDir()}), "linux")
			os.MkdirAll(p.ConfigDir, 0o700)
			os.WriteFile(p.AuthFile(), []byte(`{"schema_version":2,"credential_store":"keyring","user_email":"m@example.com"}`), 0o600)
			st := openStore(t, p, kr, false)
			var err error
			if how == "logout" {
				err = st.ClearSession()
			} else {
				_, err = st.Reset()
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := kr.Get("default"); err == nil {
				t.Fatal("the release candidate entry is left")
			}
		})
	}
}

func TestARenewalNeverOverwritesASignInFic1xFinishedBeforeTheSave(t *testing.T) {
	p := pathsFor(t, t.TempDir())
	kr := &config.MemoryKeyring{}
	st := openStore(t, p, kr, false)
	id := config.NewSessionID()
	if err := st.SaveSession(&config.Session{AccessToken: "mario-at", CredentialStore: config.StoreKeyring, SessionID: id}); err != nil {
		t.Fatal(err)
	}
	// fic 1.x signs in as Anna after the renewal checked the sign-in.
	os.WriteFile(p.AuthFile(), []byte(`{"access_token":"anna-at","user_email":"anna@example.com"}`), 0o600)
	if err := st.SaveRenewal(&config.Session{AccessToken: "mario-at2", CredentialStore: config.StoreKeyring, SessionID: id}); !errors.Is(err, config.ErrSignInChanged) {
		t.Fatalf("save: %v", err)
	}
	if raw, _ := os.ReadFile(p.AuthFile()); !strings.Contains(string(raw), "anna-at") {
		t.Fatalf("auth.json: %s", raw)
	}
}

type denyDefaultKeyring struct{ config.MemoryKeyring }

func (k *denyDefaultKeyring) Delete(account string) error {
	if account == "default" {
		return config.ErrKeyringUnavailable
	}
	return k.MemoryKeyring.Delete(account)
}

func TestSigningOutStopsWhenTheReleaseCandidateEntryCannotBeRemoved(t *testing.T) {
	for _, how := range []string{"logout", "reset"} {
		t.Run(how, func(t *testing.T) {
			kr := &denyDefaultKeyring{}
			kr.Set("default", `{"access_token":"rc-at"}`)
			p := config.ResolvePaths(env(map[string]string{"HOME": t.TempDir()}), "linux")
			os.MkdirAll(p.ConfigDir, 0o700)
			os.WriteFile(p.AuthFile(), []byte(`{"schema_version":2,"credential_store":"keyring","user_email":"m@example.com"}`), 0o600)
			st := openStore(t, p, kr, false)
			var err error
			if how == "logout" {
				err = st.ClearSession()
			} else {
				_, err = st.Reset()
			}
			if err == nil {
				t.Fatal("the failure was ignored")
			}
			if _, err := os.Stat(p.AuthFile()); err != nil {
				t.Fatalf("auth.json is gone while the entry is left: %v", err)
			}
		})
	}
}

func TestSigningInAgainRemovesTheReleaseCandidateEntry(t *testing.T) {
	kr := &config.MemoryKeyring{}
	kr.Set("default", `{"access_token":"rc-at"}`)
	p := config.ResolvePaths(env(map[string]string{"HOME": t.TempDir()}), "linux")
	os.MkdirAll(p.ConfigDir, 0o700)
	os.WriteFile(p.AuthFile(), []byte(`{"schema_version":2,"credential_store":"keyring","user_email":"m@example.com"}`), 0o600)
	st := openStore(t, p, kr, false)
	if err := st.SaveSession(&config.Session{AccessToken: "new-at", CredentialStore: config.StoreKeyring, SessionID: config.NewSessionID()}); err != nil {
		t.Fatal(err)
	}
	if _, err := kr.Get("default"); err == nil {
		t.Fatal("the release candidate entry is left")
	}
}
