// Package app holds the state shared by every command: streams, terminal
// detection, global flags, output helpers, errors and lazy access to the
// config, the credentials and the API client.
package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/16bitsrl/fattureincloud-cli/internal/config"
)

// APIBaseURL is the Fatture in Cloud API origin. FIC_API_BASE overrides it
// (tests only).
const APIBaseURL = "https://api-v2.fattureincloud.it"

// App is created once per run. Tests build their own with fake streams.
type App struct {
	Version string
	Commit  string

	In  io.Reader
	Out io.Writer
	Err io.Writer

	InTTY  bool
	OutTTY bool
	ErrTTY bool

	Getenv func(string) string
	Now    func() time.Time
	GOOS   string

	// HTTP is the client used for every request (API, OAuth, releases).
	HTTP *http.Client
	// OpenBrowser opens a URL in the user's browser.
	OpenBrowser func(url string) error
	// Keyring stores secrets; tests use an in-memory one.
	Keyring config.Keyring

	// Global flags.
	JSON    bool
	Quiet   bool
	NoInput bool
	Verbose bool
	Color   string // auto|always|never

	// Command is the canonical name of the running command ("auth login").
	Command string

	colorOut bool
	colorErr bool

	// errMu serializes writes to Err: parallel requests of one command
	// print debug lines and warnings at once.
	errMu sync.Mutex

	pathsOnce sync.Once
	paths     config.Paths
	storeOnce sync.Once
	store     *config.Store
	storeErr  error

	// NoMigrate opens the store without migrating the 1.x files: set for
	// commands annotated with AnnotationNoMigrate, which change nothing.
	NoMigrate bool

	// UsedLegacyName is set when the command was invoked with its 1.x name.
	UsedLegacyName string

	// Args are the command line arguments after the 1.x rewrite, available
	// while the command tree is built (commands registered lazily use them).
	Args []string
}

// New returns an App wired to the real process.
func New(version, commit string, in io.Reader, out, errw io.Writer) *App {
	a := &App{
		Version: version,
		Commit:  commit,
		In:      in,
		Out:     out,
		Err:     errw,
		Getenv:  os.Getenv,
		Now:     time.Now,
		GOOS:    runtime.GOOS,
		Keyring: config.SystemKeyring(),
		Color:   "auto",
	}
	a.InTTY = isTerminal(in)
	a.OutTTY = isTerminal(out)
	a.ErrTTY = isTerminal(errw)
	a.HTTP = NewHTTPClient()
	a.OpenBrowser = openBrowser
	return a
}

// Env returns an environment variable.
func (a *App) Env(key string) string {
	if a.Getenv == nil {
		return ""
	}
	return a.Getenv(key)
}

// EnvBool reports whether an environment variable is set to a true value.
func (a *App) EnvBool(key string) bool {
	v := strings.ToLower(strings.TrimSpace(a.Env(key)))
	return v != "" && v != "0" && v != "false" && v != "no"
}

// APIBase returns the API origin.
func (a *App) APIBase() string {
	if v := a.Env("FIC_API_BASE"); v != "" {
		return strings.TrimRight(v, "/")
	}
	return APIBaseURL
}

// UserAgent is sent with every request.
func (a *App) UserAgent() string {
	return fmt.Sprintf("fic/%s (%s; %s)", a.Version, a.GOOS, runtime.GOARCH)
}

// Interactive reports whether the CLI may prompt: stdin and stderr are
// terminals and nothing disabled prompts.
func (a *App) Interactive() bool {
	return a.InTTY && a.ErrTTY && !a.NoInput && !a.JSON &&
		!a.EnvBool("FIC_NO_INPUT") && a.Env("CI") == ""
}

// ResolveColor decides colors per stream. Call after flags are parsed.
func (a *App) ResolveColor() {
	decide := func(tty bool) bool {
		switch a.Color {
		case "always":
			return true
		case "never":
			return false
		}
		if a.Env("NO_COLOR") != "" {
			return false
		}
		if v := a.Env("FORCE_COLOR"); v != "" && v != "0" {
			return true
		}
		if a.Env("TERM") == "dumb" {
			return false
		}
		return tty
	}
	a.colorOut = decide(a.OutTTY)
	a.colorErr = decide(a.ErrTTY)
}

// ColorOut reports whether stdout may contain ANSI colors.
func (a *App) ColorOut() bool { return a.colorOut }

// ColorErr reports whether stderr may contain ANSI colors.
func (a *App) ColorErr() bool { return a.colorErr }

// Paths returns the config, state and cache folders.
func (a *App) Paths() config.Paths {
	a.pathsOnce.Do(func() { a.paths = config.ResolvePaths(a.Getenv, a.GOOS) })
	return a.paths
}

// AnnotationNoMigrate marks a command that must change no file (doctor,
// auth status): the store is opened without migrating the 1.x files.
const AnnotationNoMigrate = "fic:no-migrate"

// Store opens the config and credential store (migrating 1.x files once,
// unless NoMigrate).
func (a *App) Store() (*config.Store, error) {
	a.storeOnce.Do(func() {
		a.store, a.storeErr = config.Open(a.Paths(), a.Keyring, config.Options{
			NoKeyring: a.EnvBool("FIC_NO_KEYRING"),
			ReadOnly:  a.NoMigrate,
			Now:       a.Now,
			Warn: func(msg string) {
				a.Warn("%s", msg)
			},
			Notice: func(msg string) {
				a.Info("%s", msg)
			},
		})
	})
	if a.storeErr != nil {
		return nil, ConfigError(a.storeErr)
	}
	return a.store, nil
}

// ConfigError turns a config failure into an *Error naming the file.
func ConfigError(err error) *Error {
	if e, ok := err.(*Error); ok {
		return e
	}
	if errors.Is(err, config.ErrSignInChanged) {
		return SignInChanged()
	}
	var hint string
	if ce, ok := err.(*config.FileError); ok {
		hint = ce.Hint
	}
	return &Error{Kind: KindConfig, Message: err.Error(), Hint: hint, Err: err}
}

// --- output -----------------------------------------------------------------

const (
	ansiReset  = "\x1b[0m"
	ansiBold   = "\x1b[1m"
	ansiDim    = "\x1b[2m"
	ansiRed    = "\x1b[31m"
	ansiGreen  = "\x1b[32m"
	ansiYellow = "\x1b[33m"
	ansiCyan   = "\x1b[36m"
)

func paint(on bool, code, s string) string {
	if !on || s == "" {
		return s
	}
	return code + s + ansiReset
}

// Bold, Dim, Green, ... style text for stdout.
func (a *App) Bold(s string) string  { return paint(a.colorOut, ansiBold, s) }
func (a *App) Dim(s string) string   { return paint(a.colorOut, ansiDim, s) }
func (a *App) Green(s string) string { return paint(a.colorOut, ansiGreen, s) }
func (a *App) Red(s string) string   { return paint(a.colorOut, ansiRed, s) }
func (a *App) Cyan(s string) string  { return paint(a.colorOut, ansiCyan, s) }

// machine reports whether status lines must be suppressed.
func (a *App) machine() bool { return a.JSON }

// Status prints a progress line on stderr ("• ...") unless --quiet or --json.
func (a *App) Status(format string, args ...any) {
	if a.Quiet || a.machine() {
		return
	}
	a.statusLine("•", "", ansiDim, format, args...)
}

// Success prints "✓ ..." on stderr unless --quiet or --json.
func (a *App) Success(format string, args ...any) {
	if a.Quiet || a.machine() {
		return
	}
	a.statusLine("✓", "", ansiGreen, format, args...)
}

// Warn prints a warning on stderr. Suppressed under --json: warnings that
// matter belong in the JSON result.
func (a *App) Warn(format string, args ...any) {
	if a.machine() {
		return
	}
	a.statusLine("!", "warning:", ansiYellow, format, args...)
}

// Hint prints a hint line on stderr (suppressed under --json and --quiet).
func (a *App) Hint(format string, args ...any) {
	if a.Quiet || a.machine() {
		return
	}
	a.statusLine("→", "hint:", ansiCyan, format, args...)
}

// Info prints a plain line on stderr (suppressed under --json and --quiet).
func (a *App) Info(format string, args ...any) {
	if a.Quiet || a.machine() {
		return
	}
	a.errf(format+"\n", args...)
}

func (a *App) statusLine(symbol, plainPrefix, color, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if a.ErrTTY {
		a.errf("%s %s\n", paint(a.colorErr, color, symbol), msg)
		return
	}
	if plainPrefix != "" {
		a.errf("%s %s\n", plainPrefix, msg)
		return
	}
	a.errf("%s\n", msg)
}

// errf writes to stderr, one call at a time.
func (a *App) errf(format string, args ...any) {
	a.errMu.Lock()
	defer a.errMu.Unlock()
	fmt.Fprintf(a.Err, format, args...)
}

// PrintJSON writes v to stdout: indented on a terminal, compact in a pipe.
func (a *App) PrintJSON(v any) error {
	return a.writeJSON(a.Out, v, a.OutTTY)
}

// PrintJSONIndent writes v to stdout, always indented.
func (a *App) PrintJSONIndent(v any) error { return a.writeJSON(a.Out, v, true) }

func (a *App) writeJSON(w io.Writer, v any, indent bool) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(v)
}

// Println writes a result line to stdout.
func (a *App) Println(args ...any) { fmt.Fprintln(a.Out, args...) }

// Printf writes a result to stdout.
func (a *App) Printf(format string, args ...any) { fmt.Fprintf(a.Out, format, args...) }

// Report prints err on stderr and returns the exit code. Under --json it
// prints exactly one JSON envelope.
func (a *App) Report(err error) int {
	e := AsError(err)
	if e == nil {
		return ExitOK
	}
	a.errMu.Lock()
	defer a.errMu.Unlock()
	if a.JSON {
		if e.Reported {
			return e.ExitCode()
		}
		env := map[string]any{"kind": e.Kind, "message": e.Message}
		if e.Hint != "" {
			env["hint"] = e.Hint
		}
		if e.Status != 0 {
			env["status"] = e.Status
		}
		for k, v := range e.Details {
			if _, taken := env[k]; !taken {
				env[k] = v
			}
		}
		_ = a.writeJSON(a.Err, map[string]any{"error": env}, false)
		return e.ExitCode()
	}
	if a.ErrTTY {
		fmt.Fprintf(a.Err, "%s %s\n", paint(a.colorErr, ansiRed, "✗"), e.Message)
		if e.Hint != "" {
			fmt.Fprintf(a.Err, "  %s\n", paint(a.colorErr, ansiCyan, e.Hint))
		}
	} else {
		fmt.Fprintf(a.Err, "error: %s\n", e.Message)
		if e.Hint != "" {
			fmt.Fprintf(a.Err, "hint: %s\n", e.Hint)
		}
	}
	if a.Verbose && e.Err != nil {
		fmt.Fprintf(a.Err, "debug: %s\n", Redact(e.Err.Error()))
	}
	return e.ExitCode()
}

// Debugf prints a redacted debug line on stderr with --verbose or FIC_DEBUG.
func (a *App) Debugf(format string, args ...any) {
	if !a.Verbose && !a.EnvBool("FIC_DEBUG") {
		return
	}
	a.errf("debug: %s\n", Redact(fmt.Sprintf(format, args...)))
}

// --- prompts ----------------------------------------------------------------

// Confirm asks a yes/no question that defaults to No. With yes=true it
// returns nil at once. Without a terminal it returns an InputRequired error
// whose hint is fixCommand (the same command with --yes).
func (a *App) Confirm(ctx context.Context, question string, yes bool, fixCommand string) error {
	if yes {
		return nil
	}
	if !a.Interactive() {
		return InputRequired("Run: "+fixCommand, "%s Confirmation needed: add --yes to confirm.", question)
	}
	answer, err := a.Prompt(ctx, question+" [y/N] ")
	if err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes", "s", "si", "sì":
		return nil
	}
	return &Error{Kind: KindDeclined, Message: "Cancelled: nothing was changed."}
}

// Prompt prints question on stderr and reads one line from stdin. It must
// only be called when Interactive() is true.
func (a *App) Prompt(ctx context.Context, question string) (string, error) {
	a.errf("%s", question)
	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := bufio.NewReader(a.In).ReadString('\n')
		ch <- result{line, err}
	}()
	select {
	case <-ctx.Done():
		a.errf("\n")
		return "", ctx.Err()
	case r := <-ch:
		if r.err != nil && r.line == "" {
			return "", &Error{Kind: KindDeclined, Message: "No answer: nothing was changed."}
		}
		return strings.TrimRight(r.line, "\r\n"), nil
	}
}
