package config

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	// AuthSchemaVersion is the auth.json layout written by this binary.
	// fic 1.x wrote no schema_version and kept tokens in the file.
	AuthSchemaVersion = 2
	// ConfigSchemaVersion is the config.json layout written by this binary.
	ConfigSchemaVersion = 1

	// StoreKeyring keeps tokens in the OS keychain (default).
	StoreKeyring = "keyring"
	// StoreFile keeps tokens in auth.json (0600), an explicit choice.
	StoreFile = "file"
)

// Options tune the store.
type Options struct {
	// NoKeyring (FIC_NO_KEYRING) keeps tokens in auth.json.
	NoKeyring bool
	Now       func() time.Time
	// Warn prints a one-line warning on stderr (human mode only).
	Warn func(string)
	// Notice prints a one-line notice on stderr (human mode only).
	Notice func(string)
	// ReadOnly opens the store without migrating the 1.x files, for
	// commands that must change nothing (doctor, auth status).
	ReadOnly bool
}

// Store reads and writes config.json and the sign-in.
type Store struct {
	paths Paths
	kr    Keyring
	opts  Options
	// account is this config folder's keychain account.
	account string
}

// Session is the sign-in: tokens plus what fic knows about them.
type Session struct {
	AccessToken  string
	RefreshToken string
	// ClientSecret is set only for the user's own OAuth app.
	ClientSecret string

	TokenType string
	ExpiresAt int64 // unix seconds, 0 when unknown
	ClientID  string
	UserName  string
	UserEmail string
	// Scopes granted at sign-in; nil when unknown (manual token, or a 1.x
	// login made before scopes were tracked).
	Scopes []string

	// CredentialStore is where the tokens live: StoreKeyring or StoreFile.
	CredentialStore string

	// SessionID identifies one sign-in: new at each login, kept by renewals,
	// so a process can tell a renewed token from another person's sign-in.
	SessionID string

	// Unusable, when set, says why the sign-in recorded in auth.json cannot
	// be used by this run (its tokens are not read), UnusableHint what to do.
	Unusable, UnusableHint string

	// keyringAccount is the keychain account the tokens were saved under
	// ("" when written by a release candidate of fic 2.0).
	keyringAccount string

	extra map[string]json.RawMessage
}

// SignedIn reports whether the session has an access token.
func (s *Session) SignedIn() bool { return s != nil && s.AccessToken != "" }

// Paths returns the store's folders.
func (st *Store) Paths() Paths { return st.paths }

// Open returns the store, migrating 1.x files on first use (unless
// opts.ReadOnly).
func Open(paths Paths, kr Keyring, opts Options) (*Store, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Warn == nil {
		opts.Warn = func(string) {}
	}
	if opts.Notice == nil {
		opts.Notice = func(string) {}
	}
	st := &Store{paths: paths, kr: kr, opts: opts, account: paths.KeyringAccount()}
	if opts.ReadOnly {
		// Read a 1.x folder not moved yet where it is (Windows).
		if legacy := paths.LegacyConfigDir; legacy != "" {
			if _, err := os.Stat(paths.ConfigDir); errors.Is(err, fs.ErrNotExist) {
				if _, err := os.Stat(legacy); err == nil {
					st.paths.ConfigDir = legacy
				}
			}
		}
		return st, nil
	}
	if err := st.migrate(); err != nil {
		return nil, err
	}
	return st, nil
}

// --- migration from 1.x -----------------------------------------------------

func (st *Store) migrate() error {
	// Windows: fic 1.x kept its folder in %USERPROFILE%\.config.
	if legacy := st.paths.LegacyConfigDir; legacy != "" {
		if _, err := os.Stat(legacy); err == nil {
			if _, err := os.Stat(st.paths.ConfigDir); errors.Is(err, fs.ErrNotExist) {
				err := ensureDir(filepath.Dir(st.paths.ConfigDir))
				if err == nil {
					err = os.Rename(legacy, st.paths.ConfigDir)
				}
				if err != nil {
					st.opts.Warn(fmt.Sprintf("Could not move the fic 1.x settings from %s to %s (%v): move the folder there yourself, or fic starts signed out with no default company.", legacy, st.paths.ConfigDir, errors.Unwrap(err)))
				}
			}
		}
	}
	// 1.x kept the update check and a spec cache in the config folder. Only
	// those files go; the cache folder too when nothing else is left in it.
	removeRegular(filepath.Join(st.paths.ConfigDir, "update-check.json"))
	cache := filepath.Join(st.paths.ConfigDir, "cache")
	if info, err := os.Lstat(cache); err == nil && info.IsDir() {
		removeRegular(filepath.Join(cache, "fattureincloud-normalized.yaml"))
		_ = os.Remove(cache) // fails unless empty
	}

	obj, exists, err := readObject(st.paths.AuthFile())
	if err != nil || !exists {
		return err
	}
	if !needsMigration(obj) {
		return nil
	}
	lock, err := st.LockAuth()
	if err != nil {
		return err
	}
	defer lock.Unlock()
	// Re-read under the lock: another process may have migrated already.
	obj, exists, err = readObject(st.paths.AuthFile())
	if err != nil || !exists {
		return err
	}
	if !needsMigration(obj) {
		return nil
	}
	sess := decodeSession(obj)
	// 1.x stored expires_in next to expires_at; only expires_at is kept.
	delete(sess.extra, "expires_in")
	if !sess.SignedIn() {
		sess.CredentialStore = StoreFile
		return st.writeSession(sess, false)
	}
	sess.SessionID = NewSessionID()
	sess.CredentialStore = StoreKeyring
	if st.opts.NoKeyring {
		sess.CredentialStore = StoreFile
	}
	if err := st.writeSession(sess, false); err != nil {
		if errors.Is(err, ErrKeyringUnavailable) {
			sess.CredentialStore = StoreFile
			st.opts.Warn("The system keychain is not available: the sign-in stays in " + st.paths.AuthFile() + " (readable only by you).")
			return st.writeSession(sess, false)
		}
		return err
	}
	if sess.CredentialStore == StoreKeyring {
		st.opts.Notice("Your sign-in moved to the system keychain: fic 1.x, if still installed, is now signed out.")
	}
	return nil
}

// needsMigration reports whether auth.json was last written by fic 1.x: it
// has no schema version, or fic 1.x signed in again after the move and left
// its tokens in a file whose sign-in is in the keychain.
func needsMigration(obj map[string]json.RawMessage) bool {
	if _, versioned := obj["schema_version"]; !versioned {
		return true
	}
	var store string
	_ = json.Unmarshal(obj["credential_store"], &store)
	return store == StoreKeyring && decodeSession(obj).AccessToken != ""
}

// tokenCheck is a short digest of the access token saved next to it, so a
// token rewritten by fic 1.x is told apart from one fic 2 saved.
func tokenCheck(accessToken string) string {
	sum := sha256.Sum256([]byte(accessToken))
	return hex.EncodeToString(sum[:8])
}

// removeRegular removes path when it is a regular file.
func removeRegular(path string) {
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
		_ = os.Remove(path)
	}
}

// --- sign-in ----------------------------------------------------------------

// LockAuth takes the lock that guards the sign-in (refresh, login, logout).
func (st *Store) LockAuth() (*Lock, error) {
	return lockFile(filepath.Join(st.paths.ConfigDir, "auth.lock"), 30*time.Second)
}

// Session returns the stored sign-in. A missing sign-in is an empty Session
// (SignedIn() == false), not an error.
func (st *Store) Session() (*Session, error) {
	obj, _, err := readObject(st.paths.AuthFile())
	if err != nil {
		return nil, err
	}
	sess := st.decodeSession(obj)
	if sess.CredentialStore == StoreKeyring && sess.Unusable == "" {
		raw, err := st.kr.Get(st.account)
		switch {
		case errors.Is(err, ErrKeyringNotFound):
			// Metadata without tokens: treated as signed out.
		case err != nil:
			return nil, &FileError{
				Msg:  "Could not read the sign-in from the system keychain: " + err.Error(),
				Hint: "Unlock the keychain and try again, or sign in again storing the tokens in a file: FIC_NO_KEYRING=1 fic auth login",
				Err:  err,
			}
		default:
			var sec secrets
			if json.Unmarshal([]byte(raw), &sec) != nil {
				break
			}
			// Every keychain sign-in of fic 2.0 has a session id, in both
			// places: an entry of another sign-in, or of a release
			// candidate (none), is never paired with this one.
			if sec.SessionID != sess.SessionID {
				sess.SessionID = ""
				sess.Unusable = "The sign-in saved in " + st.paths.ConfigDir + " does not match the one in the system keychain: sign in again."
				sess.UnusableHint = "Run: fic auth login"
				break
			}
			sess.AccessToken, sess.RefreshToken, sess.ClientSecret = sec.AccessToken, sec.RefreshToken, sec.ClientSecret
		}
	}
	return sess, nil
}

// UsableSession returns the stored sign-in for a command that uses it. A
// sign-in saved without a session id (fic 1.x, 2.0 release candidates) gets
// one first, under the sign-in lock, so a later renewal can tell it from
// another sign-in. A read-only store changes nothing.
func (st *Store) UsableSession() (*Session, error) {
	sess, err := st.Session()
	if err != nil || !sess.SignedIn() || sess.SessionID != "" || st.opts.ReadOnly {
		return sess, err
	}
	lock, err := st.LockAuth()
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()
	// Re-read under the lock: another process may have done it already.
	sess, err = st.Session()
	if err != nil || !sess.SignedIn() || sess.SessionID != "" {
		return sess, err
	}
	sess.SessionID = NewSessionID()
	if err := st.writeSession(sess, false); err != nil {
		return nil, err
	}
	return sess, nil
}

// KeyringUsable returns an error wrapping ErrKeyringUnavailable when tokens
// would go to the keychain and it cannot be used. It only reads.
func (st *Store) KeyringUsable() error {
	if st.opts.NoKeyring {
		return nil
	}
	if _, err := st.kr.Get(st.account); errors.Is(err, ErrKeyringUnavailable) {
		return err
	}
	return nil
}

// SaveSession stores sess. Tokens go to the keychain unless
// sess.CredentialStore is StoreFile or FIC_NO_KEYRING is set. When the
// keychain is unavailable it returns an error wrapping ErrKeyringUnavailable
// and writes nothing: the caller decides whether to fall back to a file.
// Callers hold LockAuth when they read-modify-write.
func (st *Store) SaveSession(sess *Session) error {
	return st.save(sess, false)
}

// SaveRenewal saves renewed tokens of the sign-in auth.json still names. If
// another sign-in replaced it meanwhile (fic 1.x ignores the lock), nothing
// is saved and the error is ErrSignInChanged.
func (st *Store) SaveRenewal(sess *Session) error {
	return st.save(sess, true)
}

func (st *Store) save(sess *Session, renewal bool) error {
	if sess.CredentialStore == "" {
		sess.CredentialStore = StoreKeyring
		if prev, err := st.storedCredentialStore(); err == nil && prev == StoreFile {
			sess.CredentialStore = StoreFile
		}
	}
	if st.opts.NoKeyring {
		sess.CredentialStore = StoreFile
	}
	return st.writeSession(sess, renewal)
}

func (st *Store) storedCredentialStore() (string, error) {
	obj, _, err := readObject(st.paths.AuthFile())
	if err != nil {
		return "", err
	}
	var v string
	_ = json.Unmarshal(obj["credential_store"], &v)
	return v, nil
}

func (st *Store) writeSession(sess *Session, renewal bool) error {
	obj, _, err := readObject(st.paths.AuthFile())
	if err != nil {
		// Never overwrite a file we cannot read; the caller reports it.
		return err
	}
	if renewal && decodeSession(obj).SessionID != sess.SessionID {
		return ErrSignInChanged
	}
	if v := schemaVersion(obj); v > AuthSchemaVersion {
		return &FileError{Path: st.paths.AuthFile(), Msg: st.paths.AuthFile() + " was written by a newer fic.", Hint: "Run: fic upgrade"}
	}
	if err := ensureDir(st.paths.ConfigDir); err != nil {
		return err
	}
	out := map[string]json.RawMessage{}
	for k, v := range sess.extra {
		out[k] = v
	}
	set := func(k string, v any) { out[k] = mustJSON(v) }
	set("schema_version", AuthSchemaVersion)
	set("credential_store", sess.CredentialStore)
	set("token_type", nullIfEmpty(sess.TokenType))
	if sess.ExpiresAt > 0 {
		set("expires_at", sess.ExpiresAt)
	} else {
		set("expires_at", nil)
	}
	set("client_id", nullIfEmpty(sess.ClientID))
	set("user_name", nullIfEmpty(sess.UserName))
	set("user_email", nullIfEmpty(sess.UserEmail))
	if sess.Scopes != nil {
		set("scopes", sess.Scopes)
	} else {
		set("scopes", nil)
	}
	if sess.CredentialStore == StoreKeyring && sess.SessionID == "" {
		// A keychain sign-in without id reads as a release candidate's.
		sess.SessionID = NewSessionID()
	}
	set("session_id", nullIfEmpty(sess.SessionID))
	delete(out, "keyring_account")
	if sess.CredentialStore == StoreKeyring {
		set("keyring_account", st.account)
	}
	delete(out, "access_token")
	delete(out, "refresh_token")
	delete(out, "client_secret")
	delete(out, "expires_in")
	delete(out, "token_check")

	sec := secrets{AccessToken: sess.AccessToken, RefreshToken: sess.RefreshToken, ClientSecret: sess.ClientSecret, SessionID: sess.SessionID}
	if sess.CredentialStore == StoreFile {
		set("access_token", nullIfEmpty(sec.AccessToken))
		set("refresh_token", nullIfEmpty(sec.RefreshToken))
		set("client_secret", nullIfEmpty(sec.ClientSecret))
		if sec.AccessToken != "" {
			set("token_check", tokenCheck(sec.AccessToken))
		}
		if err := writeObject(st.paths.AuthFile(), out, 0o600); err != nil {
			return err
		}
		// Tokens moved from the keychain to the file: drop the stale copy.
		// A profile already in the file never touches the keychain.
		var prev string
		_ = json.Unmarshal(obj["credential_store"], &prev)
		if prev == StoreKeyring && !st.opts.NoKeyring {
			_ = st.kr.Delete(st.account)
			// A release candidate's entry is no one's once auth.json is replaced.
			_ = removeReleaseCandidateEntryOf(obj, st.kr)
		}
		return nil
	}
	if sec.AccessToken == "" && sec.RefreshToken == "" {
		if err := st.kr.Delete(st.account); err != nil && !errors.Is(err, ErrKeyringNotFound) {
			return err
		}
		return writeObject(st.paths.AuthFile(), out, 0o600)
	}
	// The keychain first: a 1.x file being moved is still unversioned, so
	// other runs wait for the move. Until auth.json is saved the two session
	// ids differ, and the tokens are used by no one.
	prev, prevErr := st.kr.Get(st.account)
	if prevErr != nil && !errors.Is(prevErr, ErrKeyringNotFound) {
		return prevErr
	}
	if err := st.kr.Set(st.account, string(mustJSON(sec))); err != nil {
		return err
	}
	// fic 1.x ignores the lock: if it wrote auth.json meanwhile, its
	// sign-in is the newest and stays.
	if now, _, err := readObject(st.paths.AuthFile()); err != nil || !sameObject(now, obj) {
		return ErrSignInChanged
	}
	if err := writeObject(st.paths.AuthFile(), out, 0o600); err != nil {
		// A new sign-in: put the previous entry back, so the sign-in
		// auth.json still names keeps working. A renewal keeps the new
		// tokens: the old refresh token may be used up.
		var old secrets
		if prevErr == nil && json.Unmarshal([]byte(prev), &old) == nil && old.SessionID == sess.SessionID {
			return err
		}
		if prevErr != nil {
			_ = st.kr.Delete(st.account)
		} else {
			_ = st.kr.Set(st.account, prev)
		}
		return err
	}
	// A release candidate's entry is no one's once auth.json is replaced.
	_ = removeReleaseCandidateEntryOf(obj, st.kr)
	return nil
}

func sameObject(a, b map[string]json.RawMessage) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || string(v) != string(w) {
			return false
		}
	}
	return true
}

// ClearSession forgets the sign-in (keychain entry and auth.json).
func (st *Store) ClearSession() error {
	if err := removeReleaseCandidateEntry(st.paths, st.kr, st.opts.NoKeyring); err != nil {
		return err
	}
	if keyringEntryIsOurs(st.paths, st.kr, st.account, st.opts.NoKeyring) {
		if err := st.kr.Delete(st.account); err != nil && !errors.Is(err, ErrKeyringNotFound) {
			// Keep auth.json while the tokens may still be in the keychain,
			// so a later logout can find and remove them.
			return &FileError{Msg: "Could not remove the sign-in from the system keychain: " + err.Error(), Hint: "Unlock the keychain and run: fic auth logout", Err: err}
		}
	}
	if err := os.Remove(st.paths.AuthFile()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// removeReleaseCandidateEntry removes the keychain entry "default" when
// auth.json holds a keychain sign-in of a fic 2.0 release candidate (no
// keyring_account): those must be made again, so nothing is lost.
func removeReleaseCandidateEntry(paths Paths, kr Keyring, noKeyring bool) error {
	if noKeyring {
		return nil
	}
	obj, exists, err := readObject(paths.AuthFile())
	if err != nil || !exists {
		return nil
	}
	return removeReleaseCandidateEntryOf(obj, kr)
}

func removeReleaseCandidateEntryOf(obj map[string]json.RawMessage, kr Keyring) error {
	if s := decodeSession(obj); s.CredentialStore == StoreKeyring && s.keyringAccount == "" {
		if err := kr.Delete("default"); err != nil && !errors.Is(err, ErrKeyringNotFound) {
			return &FileError{Msg: "Could not remove the sign-in from the system keychain: " + err.Error(), Hint: "Unlock the keychain and try again.", Err: err}
		}
	}
	return nil
}

// keyringEntryIsOurs reports whether the keychain entry holds this folder's
// tokens, so signing out may remove it: never with FIC_NO_KEYRING or when
// auth.json keeps the tokens itself, and only when the entry carries the
// session id of auth.json (folders may share an entry). An entry that
// cannot be read is reported as ours, so removing it reports the error.
func keyringEntryIsOurs(paths Paths, kr Keyring, account string, noKeyring bool) bool {
	if noKeyring {
		return false
	}
	var local string
	obj, exists, err := readObject(paths.AuthFile())
	if err == nil && exists {
		s := decodeSession(obj)
		if s.CredentialStore == StoreFile {
			return false
		}
		local = s.SessionID
	}
	raw, err := kr.Get(account)
	if errors.Is(err, ErrKeyringNotFound) {
		return false
	}
	if err != nil {
		return true
	}
	var sec secrets
	if json.Unmarshal([]byte(raw), &sec) != nil {
		return false
	}
	return sec.SessionID == local
}

type secrets struct {
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
	// SessionID ties the entry to the sign-in recorded in auth.json: another
	// folder sharing the entry, or a sign-in whose auth.json was not saved,
	// writes another one.
	SessionID string `json:"session_id,omitempty"`
}

func decodeSession(obj map[string]json.RawMessage) *Session {
	s := &Session{extra: map[string]json.RawMessage{}}
	str := func(k string) string {
		var v string
		_ = json.Unmarshal(obj[k], &v)
		return v
	}
	for k, v := range obj {
		switch k {
		case "access_token", "refresh_token", "client_secret", "token_type", "expires_at",
			"client_id", "user_name", "user_email", "scopes", "credential_store", "schema_version", "session_id", "keyring_account", "token_check":
		default:
			s.extra[k] = v
		}
	}
	s.AccessToken = str("access_token")
	s.RefreshToken = str("refresh_token")
	s.ClientSecret = str("client_secret")
	s.TokenType = str("token_type")
	s.ClientID = str("client_id")
	s.UserName = str("user_name")
	s.UserEmail = str("user_email")
	s.CredentialStore = str("credential_store")
	s.SessionID = str("session_id")
	s.keyringAccount = str("keyring_account")
	if s.CredentialStore == "" {
		s.CredentialStore = StoreFile // 1.x layout: tokens in the file
	}
	if s.AccessToken != "" && str("token_check") != tokenCheck(s.AccessToken) {
		// The tokens in the file were not written by this fic: fic 1.x
		// signed in again, keeping the other keys. They are a new sign-in,
		// and they win over a copy in the keychain.
		s.SessionID = ""
		s.CredentialStore = StoreFile
	}
	var exp json.Number
	if raw, ok := obj["expires_at"]; ok && json.Unmarshal(raw, &exp) == nil {
		if n, err := exp.Int64(); err == nil {
			s.ExpiresAt = n
		} else if f, err := strconv.ParseFloat(string(exp), 64); err == nil {
			s.ExpiresAt = int64(f)
		}
	}
	if raw, ok := obj["scopes"]; ok && string(raw) != "null" {
		var scopes []string
		if json.Unmarshal(raw, &scopes) == nil {
			if scopes == nil {
				scopes = []string{}
			}
			s.Scopes = scopes
		}
	}
	return s
}

// --- config.json ------------------------------------------------------------

// Setting describes a key of config.json.
type Setting struct {
	Key         string
	Description string
	Values      []string // allowed values; empty means free (validated by Validate)
	Validate    func(string) (any, error)
}

// Settings are the keys `fic config set` accepts.
var Settings = []Setting{
	{
		Key:         "company_id",
		Description: "Default company for every command (same as fic company set)",
		Validate: func(v string) (any, error) {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("company_id must be a positive number")
			}
			return n, nil
		},
	},
	{
		Key:         "updates",
		Description: "Tell once a day when a newer fic is available",
		Values:      []string{"notify", "off"},
	},
}

// LookupSetting returns the setting for key.
func LookupSetting(key string) (Setting, bool) {
	for _, s := range Settings {
		if s.Key == key {
			return s, true
		}
	}
	return Setting{}, false
}

// Config returns config.json as raw values.
func (st *Store) Config() (map[string]json.RawMessage, error) {
	obj, _, err := readObject(st.paths.ConfigFile())
	return obj, err
}

// ConfigString returns a string setting ("" when unset).
func (st *Store) ConfigString(key string) (string, error) {
	obj, err := st.Config()
	if err != nil {
		return "", err
	}
	raw, ok := obj[key]
	if !ok || string(raw) == "null" {
		return "", nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	return string(raw), nil
}

// CompanyID returns the default company (0 when unset).
func (st *Store) CompanyID() (int64, error) {
	obj, err := st.Config()
	if err != nil {
		return 0, err
	}
	raw, ok := obj["company_id"]
	if !ok {
		return 0, nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		if v, err := n.Int64(); err == nil {
			return v, nil
		}
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if v, err := strconv.ParseInt(s, 10, 64); err == nil {
			return v, nil
		}
	}
	return 0, nil
}

// SetConfig sets (value != nil) or removes (value == nil) a key, keeping
// every other key, including ones this binary does not know.
func (st *Store) SetConfig(key string, value any) error {
	lock, err := lockFile(filepath.Join(st.paths.ConfigDir, "config.lock"), 10*time.Second)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	obj, _, err := readObject(st.paths.ConfigFile())
	if err != nil {
		return err
	}
	if v := schemaVersion(obj); v > ConfigSchemaVersion {
		return &FileError{Path: st.paths.ConfigFile(), Msg: st.paths.ConfigFile() + " was written by a newer fic.", Hint: "Run: fic upgrade"}
	}
	obj["schema_version"] = mustJSON(ConfigSchemaVersion)
	if value == nil {
		delete(obj, key)
	} else {
		obj[key] = mustJSON(value)
	}
	return writeObject(st.paths.ConfigFile(), obj, 0o600)
}

// Reset moves config.json and auth.json aside (when present) and forgets the
// keychain entry. It returns the paths of the moved files.
func (st *Store) Reset() ([]string, error) {
	return Reset(st.paths, st.kr, st.opts.Now(), st.opts.NoKeyring)
}

// Reset is Store.Reset without opening the store, so it works when the
// files do not parse. noKeyring (FIC_NO_KEYRING) leaves the keychain alone.
// It holds the settings lock and then the sign-in lock (always in this
// order), so no other fic writes the files meanwhile. When the keychain entry
// cannot be removed nothing is moved: running it again retries.
func Reset(paths Paths, kr Keyring, now time.Time, noKeyring bool) ([]string, error) {
	if _, err := os.Stat(paths.ConfigDir); err == nil {
		configLock, err := lockFile(filepath.Join(paths.ConfigDir, "config.lock"), 10*time.Second)
		if err != nil {
			return nil, err
		}
		defer configLock.Unlock()
		authLock, err := lockFile(filepath.Join(paths.ConfigDir, "auth.lock"), 30*time.Second)
		if err != nil {
			return nil, err
		}
		defer authLock.Unlock()
	}
	if err := removeReleaseCandidateEntry(paths, kr, noKeyring); err != nil {
		return nil, err
	}
	// The keychain entry first: auth.json says whether it is this folder's,
	// so it stays until the entry is gone and a retry can tell again.
	if keyringEntryIsOurs(paths, kr, paths.KeyringAccount(), noKeyring) {
		if err := kr.Delete(paths.KeyringAccount()); err != nil && !errors.Is(err, ErrKeyringNotFound) {
			return nil, &FileError{
				Msg:  "Could not remove the sign-in from the system keychain: " + err.Error(),
				Hint: "Unlock the keychain and run: fic config reset --yes",
				Err:  err,
			}
		}
	}
	var moved []string
	for _, p := range []string{paths.ConfigFile(), paths.AuthFile()} {
		dest, err := moveAside(p, now)
		if err != nil {
			return moved, err
		}
		if dest != "" {
			moved = append(moved, dest)
		}
	}
	return moved, nil
}

func schemaVersion(obj map[string]json.RawMessage) int {
	var v int
	_ = json.Unmarshal(obj["schema_version"], &v)
	return v
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// NewSessionID returns a random id for a new sign-in.
func NewSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func isWindows() bool { return os.PathSeparator == '\\' }

// Metadata returns the sign-in without reading the keychain: tokens are
// empty when they live there. Use it for status lines that must not touch
// the keychain or the network.
func (st *Store) Metadata() (*Session, error) {
	obj, _, err := readObject(st.paths.AuthFile())
	if err != nil {
		return nil, err
	}
	return st.decodeSession(obj), nil
}

// decodeSession decodes auth.json and marks a keychain sign-in this run
// cannot use: with FIC_NO_KEYRING the keychain is never read, and tokens
// saved under another keychain account (fic 2.0 release candidates used
// "default" for every folder) may belong to another folder's sign-in.
func (st *Store) decodeSession(obj map[string]json.RawMessage) *Session {
	s := decodeSession(obj)
	if s.CredentialStore != StoreKeyring {
		return s
	}
	account := s.keyringAccount
	if account == "" {
		account = "default"
	}
	switch {
	case st.opts.NoKeyring:
		s.Unusable = "The sign-in is in the system keychain, which fic does not use while FIC_NO_KEYRING is set."
		s.UnusableHint = "Sign in again with: FIC_NO_KEYRING=1 fic auth login, or unset FIC_NO_KEYRING"
	case account != st.account, s.SessionID == "":
		// Without a session id the sign-in was saved by a release
		// candidate, which shared one keychain entry among folders: the
		// tokens there may be another sign-in's.
		s.Unusable = "The sign-in saved in " + st.paths.ConfigDir + " cannot be used: sign in again."
		s.UnusableHint = "Run: fic auth login"
	}
	return s
}

// HasSignIn reports whether the metadata describes a sign-in (tokens in the
// file, or a keychain sign-in recorded in auth.json).
func (s *Session) HasSignIn() bool {
	if s == nil || s.Unusable != "" {
		return false
	}
	if s.AccessToken != "" {
		return true
	}
	return s.CredentialStore == StoreKeyring && (s.UserEmail != "" || s.ClientID != "" || s.UserName != "")
}
