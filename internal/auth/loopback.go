package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
)

// DefaultCallbackPort is the port of the redirect registered for OAuth apps
// (http://localhost:8511/callback).
const DefaultCallbackPort = 8511

// CodeFlow is the authorization code flow with PKCE (S256) on a loopback
// callback, for the person's own OAuth app.
type CodeFlow struct {
	A            *app.App
	ClientID     string
	ClientSecret string
	Scopes       []string
	Port         int
	Timeout      time.Duration
	// Show is called with the authorization URL once the callback listens.
	Show func(authURL string)
}

// Run listens on the callback, shows the URL, waits for the redirect and
// exchanges the code.
func (f *CodeFlow) Run(ctx context.Context) (*TokenResponse, error) {
	listeners, port, err := listenLoopback(f.Port)
	if err != nil {
		return nil, err
	}
	redirectURI := "http://localhost:" + strconv.Itoa(port) + "/callback"
	state := randomString(16)
	verifier := randomString(32)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", f.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", strings.Join(f.Scopes, " "))
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	authURL := f.A.APIBase() + "/oauth/authorize?" + q.Encode()

	type result struct {
		code string
		err  error
	}
	results := make(chan result, 1)
	deliver := func(r result) {
		select {
		case results <- r:
		default:
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		v := r.URL.Query()
		if subtle.ConstantTimeCompare([]byte(v.Get("state")), []byte(state)) != 1 {
			// Not our request (or a stale tab): keep waiting.
			writePage(w, http.StatusBadRequest, "Sign-in failed", "This link does not match the sign-in in progress. Run fic auth login again.")
			return
		}
		if e := v.Get("error"); e != "" {
			msg := v.Get("error_description")
			if msg == "" {
				msg = e
			}
			writePage(w, http.StatusOK, "Sign-in cancelled", "You can close this window and return to the terminal.")
			if e == "access_denied" {
				deliver(result{err: &app.Error{Kind: app.KindDeclined, Message: "Access was denied in the browser: you are not signed in.", Hint: "Run: fic auth login"}})
				return
			}
			deliver(result{err: &app.Error{Kind: app.KindUnauthenticated, Message: "Fatture in Cloud refused the sign-in: " + app.Sanitize(msg), Hint: "Run: fic auth login"}})
			return
		}
		code := v.Get("code")
		if code == "" {
			writePage(w, http.StatusBadRequest, "Sign-in failed", "The answer from Fatture in Cloud has no authorization code. Run fic auth login again.")
			return
		}
		writePage(w, http.StatusOK, "Signed in", "You can close this window and return to the terminal.")
		deliver(result{code: code})
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	for _, l := range listeners {
		go func(l net.Listener) { _ = srv.Serve(l) }(l)
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()

	if f.Show != nil {
		f.Show(authURL)
	}

	timeout := f.Timeout
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var code string
	select {
	case <-ctx.Done():
		return nil, &app.Error{Kind: app.KindInterrupted, Message: "Interrupted: you are not signed in."}
	case <-timer.C:
		return nil, &app.Error{
			Kind:    app.KindFailed,
			Message: fmt.Sprintf("No answer from the browser within %s: you are not signed in.", timeout),
			Hint:    "Run fic auth login again (add --timeout SECONDS for more time).",
		}
	case r := <-results:
		if r.err != nil {
			return nil, r.err
		}
		code = r.code
	}

	body := map[string]string{
		"grant_type":    "authorization_code",
		"client_id":     f.ClientID,
		"redirect_uri":  redirectURI,
		"code":          code,
		"code_verifier": verifier,
	}
	if f.ClientSecret != "" {
		body["client_secret"] = f.ClientSecret
	}
	return PostToken(ctx, f.A, body)
}

// listenLoopback listens on 127.0.0.1 and, when possible, ::1 (browsers may
// resolve localhost to either). Port 0 picks a free port.
func listenLoopback(port int) ([]net.Listener, int, error) {
	l4, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return nil, 0, &app.Error{
			Kind:    app.KindFailed,
			Message: fmt.Sprintf("Could not listen on port %d for the browser callback (is another program using it?).", port),
			Hint:    "Close the program using it, or pass --port PORT matching the redirect URL registered for your OAuth app.",
			Err:     err,
		}
	}
	actual := l4.Addr().(*net.TCPAddr).Port
	ls := []net.Listener{l4}
	if l6, err := net.Listen("tcp", net.JoinHostPort("::1", strconv.Itoa(actual))); err == nil {
		ls = append(ls, l6)
	}
	return ls, actual, nil
}

func writePage(w http.ResponseWriter, status int, title, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "close")
	w.WriteHeader(status)
	fmt.Fprintf(w, "<!doctype html><html><head><meta charset=\"utf-8\"><title>fic: %s</title></head>"+
		"<body style=\"font-family: system-ui, sans-serif; margin: 4rem auto; max-width: 32rem\"><h1>%s</h1><p>%s</p></body></html>",
		html.EscapeString(title), html.EscapeString(title), html.EscapeString(text))
}

func randomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
