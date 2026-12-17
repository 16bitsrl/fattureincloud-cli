// Package clitest runs the real CLI in-process for end-to-end tests:
// isolated folders, an in-memory keychain, a fake Fatture in Cloud API.
package clitest

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/cli"
	"github.com/16bitsrl/fattureincloud-cli/internal/config"
)

// Env is one isolated environment. Several Run calls share its folders and
// keychain, like successive commands on one machine.
type Env struct {
	T       *testing.T
	Vars    map[string]string
	Keyring *config.MemoryKeyring
	// API is the fake Fatture in Cloud server (nil until Serve is called).
	API *httptest.Server
	Mux *http.ServeMux
	// TTY makes stdin, stdout and stderr look like terminals.
	TTY     bool
	Version string
	// GOOS is the operating system fic believes it runs on ("linux" when
	// empty), e.g. "windows" to test its folders.
	GOOS string
	Now  func() time.Time
	// Browser records URLs the CLI tried to open.
	Browser []string
	// OnBrowser, when set, is called with each URL the CLI opens (e.g. to
	// complete a loopback sign-in from the test).
	OnBrowser func(url string)
}

// New returns an environment with empty temp folders.
func New(t *testing.T) *Env {
	t.Helper()
	dir := t.TempDir()
	return &Env{
		T: t,
		Vars: map[string]string{
			"HOME":                dir,
			"FIC_CONFIG_DIR":      dir + "/config",
			"FIC_STATE_DIR":       dir + "/state",
			"FIC_CACHE_DIR":       dir + "/cache",
			"FIC_NO_UPDATE_CHECK": "1",
			"TZ":                  "UTC",
		},
		Keyring: &config.MemoryKeyring{},
		Version: "2.0.0-test",
	}
}

// Serve starts the fake API; handlers are added to e.Mux. FIC_API_BASE
// points at it.
func (e *Env) Serve() *http.ServeMux {
	e.Mux = http.NewServeMux()
	e.API = httptest.NewServer(e.Mux)
	e.T.Cleanup(e.API.Close)
	e.Vars["FIC_API_BASE"] = e.API.URL
	return e.Mux
}

// Result of one run.
type Result struct {
	Stdout string
	Stderr string
	Code   int
}

// Run runs fic with args and no stdin.
func (e *Env) Run(args ...string) Result { return e.RunStdin("", args...) }

// RunStdin runs fic with the given stdin.
func (e *Env) RunStdin(stdin string, args ...string) Result {
	e.T.Helper()
	var out, errb bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	code := cli.Run(ctx, args, strings.NewReader(stdin), &out, &errb, cli.Build{Version: e.Version, Commit: "test"}, func(a *app.App) {
		a.Getenv = func(k string) string { return e.Vars[k] }
		a.Keyring = e.Keyring
		a.InTTY, a.OutTTY, a.ErrTTY = e.TTY, e.TTY, e.TTY
		a.GOOS = "linux"
		if e.GOOS != "" {
			a.GOOS = e.GOOS
		}
		if e.Now != nil {
			a.Now = e.Now
		}
		a.OpenBrowser = func(u string) error {
			e.Browser = append(e.Browser, u)
			if e.OnBrowser != nil {
				e.OnBrowser(u)
			}
			return nil
		}
		if e.API != nil {
			a.HTTP = e.API.Client()
		}
		_ = io.Discard
	})
	return Result{Stdout: out.String(), Stderr: errb.String(), Code: code}
}

// KeyringAccount returns the keychain account of the config folder.
func (e *Env) KeyringAccount() string {
	return config.ResolvePaths(func(k string) string { return e.Vars[k] }, "linux").KeyringAccount()
}

// ConfigDir returns the isolated config folder.
func (e *Env) ConfigDir() string { return e.Vars["FIC_CONFIG_DIR"] }
