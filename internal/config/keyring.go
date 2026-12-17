package config

import (
	"errors"
	"runtime"
	"sync"
	"time"

	"github.com/zalando/go-keyring"
)

// KeyringService is the service name of the keychain entry.
const KeyringService = "fattureincloud-cli"

// ErrKeyringNotFound means the keychain has no entry.
var ErrKeyringNotFound = errors.New("not found in the keychain")

// ErrKeyringUnavailable means the keychain could not be used (locked,
// headless, no Secret Service, timeout).
var ErrKeyringUnavailable = errors.New("the system keychain is not available")

// ErrSignInChanged reports that auth.json changed while a sign-in was being
// saved (fic 1.x ignores the lock): it was left as it is.
var ErrSignInChanged = errors.New("the sign-in changed while it was being saved")

// Keyring stores secrets.
type Keyring interface {
	Get(account string) (string, error)
	Set(account, secret string) error
	Delete(account string) error
}

// SystemKeyring returns the OS keychain (macOS Keychain, Windows Credential
// Manager, Secret Service), with a timeout so a locked or headless keychain
// cannot hang the CLI.
func SystemKeyring() Keyring { return systemKeyring{timeout: 8 * time.Second} }

type systemKeyring struct{ timeout time.Duration }

func (k systemKeyring) run(f func() (string, error)) (string, error) {
	type result struct {
		v   string
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := f()
		ch <- result{v, err}
	}()
	select {
	case r := <-ch:
		if errors.Is(r.err, keyring.ErrNotFound) {
			return "", ErrKeyringNotFound
		}
		if r.err != nil {
			return "", errors.Join(ErrKeyringUnavailable, r.err)
		}
		return r.v, nil
	case <-time.After(k.timeout):
		return "", errors.Join(ErrKeyringUnavailable, errors.New("timed out"))
	}
}

func (k systemKeyring) Get(account string) (string, error) {
	return k.run(func() (string, error) { return keyring.Get(KeyringService, account) })
}

func (k systemKeyring) Set(account, secret string) error {
	// Windows Credential Manager entries are limited to about 2.5 KB.
	if runtime.GOOS == "windows" && len(secret) > 2400 {
		return errors.Join(ErrKeyringUnavailable, errors.New("credentials too large for Windows Credential Manager"))
	}
	_, err := k.run(func() (string, error) { return "", keyring.Set(KeyringService, account, secret) })
	return err
}

func (k systemKeyring) Delete(account string) error {
	_, err := k.run(func() (string, error) { return "", keyring.Delete(KeyringService, account) })
	if errors.Is(err, ErrKeyringNotFound) {
		return nil
	}
	return err
}

// MemoryKeyring is an in-memory keyring for tests (FIC_TEST_KEYRING=memory
// is not supported on purpose: tests inject it).
type MemoryKeyring struct {
	mu   sync.Mutex
	data map[string]string
	// Fail makes every call return ErrKeyringUnavailable.
	Fail bool
	// Gets counts the calls to Get.
	Gets int
}

// SetFail sets Fail while other goroutines may be using the keyring.
func (m *MemoryKeyring) SetFail(fail bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Fail = fail
}

func (m *MemoryKeyring) Get(account string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Gets++
	if m.Fail {
		return "", ErrKeyringUnavailable
	}
	v, ok := m.data[account]
	if !ok {
		return "", ErrKeyringNotFound
	}
	return v, nil
}

func (m *MemoryKeyring) Set(account, secret string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail {
		return ErrKeyringUnavailable
	}
	if m.data == nil {
		m.data = map[string]string{}
	}
	m.data[account] = secret
	return nil
}

func (m *MemoryKeyring) Delete(account string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail {
		return ErrKeyringUnavailable
	}
	delete(m.data, account)
	return nil
}
