// Package auth signs in to Fatture in Cloud and gives the API client a fresh
// access token: built-in OAuth app, refresh under a lock, scopes.
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/config"
	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
)

// DefaultClientID is the built-in OAuth app ("CLI" by 16bit). It is a public
// client: no secret ships with the binary, sign-in uses the device code flow.
const DefaultClientID = "m0FcQvQzJgkCegfxhaEqjESuQvZ9KONR"

// ClientID returns the built-in app id (FIC_CLIENT_ID overrides it).
func ClientID(a *app.App) string {
	if v := a.Env("FIC_CLIENT_ID"); v != "" {
		return v
	}
	return DefaultClientID
}

// builtInSecret returns FIC_CLIENT_SECRET for the built-in app, if set.
func builtInSecret(a *app.App, clientID string) string {
	if clientID == ClientID(a) {
		return a.Env("FIC_CLIENT_SECRET")
	}
	return ""
}

// NewClient returns an API client authenticated with FIC_TOKEN or the
// stored sign-in. It fails with "Not signed in" when neither exists.
func NewClient(a *app.App) (*ficapi.Client, error) {
	ts, err := NewTokenSource(a)
	if err != nil {
		return nil, err
	}
	return NewClientWith(a, ts), nil
}

// NewClientWith returns an API client using ts (nil for anonymous calls).
func NewClientWith(a *app.App, ts ficapi.TokenSource) *ficapi.Client {
	return &ficapi.Client{
		BaseURL:   a.APIBase(),
		HTTP:      a.HTTP,
		UserAgent: a.UserAgent(),
		Tokens:    ts,
		Debugf:    a.Debugf,
	}
}

// NewTokenSource returns the token source for this run.
func NewTokenSource(a *app.App) (ficapi.TokenSource, error) {
	if tok := a.Env("FIC_TOKEN"); tok != "" {
		return StaticToken(tok), nil
	}
	st, err := a.Store()
	if err != nil {
		return nil, err
	}
	sess, err := st.UsableSession()
	if err != nil {
		return nil, app.ConfigError(err)
	}
	if !sess.SignedIn() {
		return nil, app.NotSignedInFor(sess)
	}
	return &storeTokens{a: a, st: st, sess: sess}, nil
}

// PlainToken is a token being checked (login --with-token, doctor): a 401
// is returned to the caller as a response, not turned into an error.
type PlainToken string

func (t PlainToken) Token(context.Context) (string, error) { return string(t), nil }
func (t PlainToken) Refresh(context.Context, string) (string, error) {
	return "", errors.New("this token cannot be refreshed")
}

// StaticToken is a token that cannot be refreshed (FIC_TOKEN).
type StaticToken string

func (t StaticToken) Token(context.Context) (string, error) { return string(t), nil }
func (t StaticToken) Refresh(context.Context, string) (string, error) {
	return "", &app.Error{Kind: app.KindUnauthenticated, Message: "The token in FIC_TOKEN was rejected.", Hint: "Set a valid token in FIC_TOKEN, or unset it and run: fic auth login"}
}

type storeTokens struct {
	a    *app.App
	st   *config.Store
	mu   sync.Mutex
	sess *config.Session
}

func (s *storeTokens) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.expiring(s.sess) || s.sess.RefreshToken == "" || s.sess.ClientID == "" {
		return s.sess.AccessToken, nil
	}
	tok, err := s.refreshLocked(ctx, s.sess.AccessToken)
	if err == errSignInChanged {
		return "", err
	}
	if err != nil {
		// Let the API decide: the old token may still work, and a 401 ends
		// with a clear message.
		s.a.Debugf("token refresh failed: %v", err)
		return s.sess.AccessToken, nil
	}
	return tok, nil
}

func (s *storeTokens) Refresh(ctx context.Context, rejected string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshLocked(ctx, rejected)
}

func (s *storeTokens) expiring(sess *config.Session) bool {
	return sess.ExpiresAt > 0 && s.a.Now().Unix() >= sess.ExpiresAt-60
}

// refreshLocked takes the credential lock, re-reads the store (another
// process may have refreshed already), refreshes and saves. Two processes
// refreshing a rotating refresh token at once would sign each other out.
func (s *storeTokens) refreshLocked(ctx context.Context, stale string) (string, error) {
	lock, err := s.st.LockAuth()
	if err != nil {
		return "", app.ConfigError(err)
	}
	defer lock.Unlock()
	cur, err := s.st.Session()
	if err != nil {
		return "", app.ConfigError(err)
	}
	if !cur.SignedIn() {
		return "", app.NotSignedIn()
	}
	if cur.SessionID == "" || cur.SessionID != s.sess.SessionID {
		// Someone signed in again meanwhile, maybe with another account:
		// never repeat a request under that sign-in.
		return "", errSignInChanged
	}
	if cur.AccessToken != stale && !s.expiring(cur) {
		s.sess = cur
		return cur.AccessToken, nil
	}
	if cur.RefreshToken == "" || cur.ClientID == "" {
		return "", &app.Error{Kind: app.KindUnauthenticated, Message: "The sign-in expired and cannot be renewed automatically.", Hint: "Run: fic auth login"}
	}
	tok, err := RefreshToken(ctx, s.a, cur)
	if err != nil {
		return "", err
	}
	// fic 1.x ignores the lock: it may have signed in during the renewal.
	if now, err := s.st.Session(); err != nil || now.SessionID != cur.SessionID {
		return "", errSignInChanged
	}
	cur.AccessToken = tok.AccessToken
	if tok.RefreshToken != "" {
		cur.RefreshToken = tok.RefreshToken
	}
	cur.ExpiresAt = 0
	if tok.ExpiresIn > 0 {
		cur.ExpiresAt = s.a.Now().Unix() + tok.ExpiresIn
	}
	if err := s.st.SaveSession(cur); err != nil {
		if errors.Is(err, config.ErrSignInChanged) {
			return "", errSignInChanged
		}
		return "", app.ConfigError(err)
	}
	s.sess = cur
	return cur.AccessToken, nil
}

var errSignInChanged = &app.Error{
	Kind:    app.KindUnauthenticated,
	Message: "The sign-in changed while this command was running, so the request was not repeated.",
	Hint:    "Check who is signed in with: fic auth status, then run the command again.",
}

// TokenResponse is the OAuth token endpoint answer.
type TokenResponse struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	TokenType        string `json:"token_type"`
	ExpiresIn        int64  `json:"expires_in"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// RefreshToken exchanges the session's refresh token. Device code logins
// (public clients) refresh without a client secret. It does not save.
func RefreshToken(ctx context.Context, a *app.App, sess *config.Session) (*TokenResponse, error) {
	secret := sess.ClientSecret
	if secret == "" {
		secret = builtInSecret(a, sess.ClientID)
	}
	body := map[string]string{
		"grant_type":    "refresh_token",
		"client_id":     sess.ClientID,
		"refresh_token": sess.RefreshToken,
	}
	if secret != "" {
		body["client_secret"] = secret
	}
	return PostToken(ctx, a, body)
}

// PostToken calls /oauth/token with a JSON body and decodes the answer. An
// OAuth error answer is returned as *app.Error with Details["oauth_error"].
// A server error (5xx) or a rate limit (429) is a temporary failure (exit 1),
// not a refused sign-in.
func PostToken(ctx context.Context, a *app.App, body map[string]string) (*TokenResponse, error) {
	c := NewClientWith(a, nil)
	c.MaxAttempts = 1
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	resp, err := c.Do(ctx, &ficapi.Request{Method: http.MethodPost, Path: "/oauth/token", JSON: body, NoAuth: true, Secret: true})
	if err != nil {
		return nil, err
	}
	var tok TokenResponse
	_ = json.Unmarshal(resp.Body, &tok)
	if resp.Status >= 500 || resp.Status == http.StatusTooManyRequests {
		kind := app.KindAPI
		if resp.Status == http.StatusTooManyRequests {
			kind = app.KindRateLimited
		}
		return &tok, &app.Error{
			Kind:    kind,
			Message: fmt.Sprintf("Fatture in Cloud could not complete the sign-in right now (HTTP %d).", resp.Status),
			Hint:    "Try again in a few minutes.",
			Status:  resp.Status,
		}
	}
	if !resp.OK() || tok.AccessToken == "" {
		msg := tok.ErrorDescription
		if msg == "" {
			msg = tok.Error
		}
		if msg == "" {
			msg = resp.Message()
		}
		return &tok, &app.Error{
			Kind:    app.KindUnauthenticated,
			Message: "Fatture in Cloud refused the sign-in: " + app.Sanitize(msg),
			Hint:    "Run: fic auth login",
			Status:  resp.Status,
			Details: map[string]any{"oauth_error": tok.Error},
		}
	}
	return &tok, nil
}

// ResolveCompany returns the company to use: the flag value when given,
// otherwise the default from config (FIC_COMPANY_ID overrides it). It fails
// with the command to run when none is set.
func ResolveCompany(a *app.App, flagValue int64) (int64, error) {
	if flagValue > 0 {
		return flagValue, nil
	}
	if n, err := envCompany(a); err != nil || n > 0 {
		return n, err
	}
	st, err := a.Store()
	if err != nil {
		return 0, err
	}
	id, err := st.CompanyID()
	if err != nil {
		return 0, app.ConfigError(err)
	}
	if id > 0 {
		return id, nil
	}
	// Choosing a company needs a sign-in: ask for that first.
	if _, err := NewTokenSource(a); err != nil {
		return 0, err
	}
	return 0, app.InputRequired("Pass --company-id ID, or choose a default with: fic company set", "No company selected.")
}
