package app

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/cli/browser"
	"golang.org/x/term"
)

func isTerminal(v any) bool {
	f, ok := v.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// TerminalWidth returns the width of stdout, or 0 when it is not a terminal.
func (a *App) TerminalWidth() int {
	f, ok := a.Out.(*os.File)
	if !ok || !a.OutTTY {
		return 0
	}
	w, _, err := term.GetSize(int(f.Fd()))
	if err != nil {
		return 0
	}
	return w
}

// NewHTTPClient returns a client that honors proxy variables and the system
// CA store, with bounded connect and header timeouts. Callers set a context
// deadline per request.
func NewHTTPClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 90 * time.Second,
		IdleConnTimeout:       60 * time.Second,
		ForceAttemptHTTP2:     true,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
	return &http.Client{
		Transport: tr,
		// Never forward credentials to another origin on redirect.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return http.ErrUseLastResponse
			}
			prev := via[len(via)-1].URL
			if req.URL.Scheme != prev.Scheme || req.URL.Host != prev.Host {
				req.Header.Del("Authorization")
			}
			return nil
		},
	}
}

// openBrowser opens url only in a local graphical session.
func openBrowser(url string) error {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return errNoBrowser
	}
	if isLinuxLike() && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return errNoBrowser
	}
	browser.Stdout = io.Discard
	browser.Stderr = io.Discard
	return browser.OpenURL(url)
}

type browserError string

func (e browserError) Error() string { return string(e) }

const errNoBrowser = browserError("no graphical session")

var tokenPattern = regexp.MustCompile(`(?i)(bearer\s+|access_token["=:\s]+|refresh_token["=:\s]+|client_secret["=:\s]+|device_code["=:\s]+)[A-Za-z0-9._~+/=-]{8,}`)

// Redact removes tokens from text meant for debug output.
func Redact(s string) string {
	return tokenPattern.ReplaceAllString(s, "${1}[redacted]")
}

// Sanitize strips control characters and escape sequences from remote text
// before it is printed to a terminal.
func Sanitize(s string) string {
	if !strings.ContainsFunc(s, unicode.IsControl) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
