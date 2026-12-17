// Package ficapi is the HTTP client for the Fatture in Cloud API: auth
// header, retries that are safe to repeat, rate limits and error decoding.
package ficapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
)

// TokenSource gives the access token for each request.
type TokenSource interface {
	// Token returns a valid access token, refreshing it first when it is
	// about to expire.
	Token(ctx context.Context) (string, error)
	// Refresh is called after a 401 with the token that was rejected. It
	// returns a newer token (refreshed here or by another process) or an
	// error when none is available.
	Refresh(ctx context.Context, rejected string) (string, error)
}

// Client calls the API.
type Client struct {
	BaseURL   string
	HTTP      *http.Client
	UserAgent string
	Tokens    TokenSource
	// MaxAttempts per request (default 5) and MaxWait across retries
	// (default 2 minutes).
	MaxAttempts int
	MaxWait     time.Duration
	// Timeout of a single attempt (default 60 s; uploads 5 min).
	Timeout time.Duration
	// Debugf prints redacted debug lines (optional).
	Debugf func(format string, args ...any)
	// Sleep waits between retries; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error

	// pauseUntil is when a rate limit met by any request ends: requests
	// sent meanwhile on the same client (e.g. pages fetched at the same
	// time) wait for it too.
	pauseMu    sync.Mutex
	pauseUntil time.Time
}

// Request is one API call.
type Request struct {
	Method string
	// Path relative to the API origin, e.g. "/c/123/entities/clients".
	Path  string
	Query url.Values
	// JSON body (marshalled), or Body with ContentType.
	JSON        any
	Body        []byte
	ContentType string
	// Files to send as multipart/form-data (field -> local path), with
	// Fields as extra form values.
	Files  map[string]string
	Fields map[string]string
	Accept string
	// NoAuth skips the Authorization header.
	NoAuth bool
	// Secret marks a body that carries credentials (OAuth): it is sent only
	// over https or to this computer.
	Secret bool
}

// Response is the API answer.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
	// Attempts made.
	Attempts int
	// Method and Path of the request, for error messages.
	Method string
	Path   string
}

// OK reports a 2xx status.
func (r *Response) OK() bool { return r.Status >= 200 && r.Status < 300 }

// Decode unmarshals the body into v.
func (r *Response) Decode(v any) error { return json.Unmarshal(r.Body, v) }

func (c *Client) debugf(format string, args ...any) {
	if c.Debugf != nil {
		c.Debugf(format, args...)
	}
}

// safe reports a method that only reads, so repeating it after the request
// was sent cannot change anything. PUT and DELETE are idempotent in theory,
// but repeating one whose answer was lost turns "done" into a 404 or
// overwrites a newer edit: they are treated like any other write.
func safe(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// sendError is a failure of the HTTP exchange itself (connection, timeout),
// as opposed to an error met while preparing the request, before anything
// was sent.
type sendError struct{ err error }

func (e *sendError) Error() string { return e.err.Error() }
func (e *sendError) Unwrap() error { return e.err }

// dialRetryWait is the single short wait before trying again a server that
// could not be reached at all (connection refused, DNS failure).
const dialRetryWait = 500 * time.Millisecond

// Do sends the request. Non-2xx answers are returned as a Response with a
// nil error; network failures become *app.Error. Use (*Response).Err or
// Client.Call to turn API errors into *app.Error.
func (c *Client) Do(ctx context.Context, req *Request) (*Response, error) {
	maxAttempts := c.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	maxWait := c.MaxWait
	if maxWait <= 0 {
		maxWait = 2 * time.Minute
	}
	sleep := c.Sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	started := time.Now()
	refreshed := false
	var token string
	if !req.NoAuth && c.Tokens != nil {
		t, err := c.Tokens.Token(ctx)
		if err != nil {
			return nil, err
		}
		token = t
	}
	dialRetried := false
	for attempt := 1; ; attempt++ {
		if wait := c.paused(); wait > 0 {
			if sleep(ctx, wait) != nil {
				return nil, c.interrupted(req)
			}
		}
		resp, err := c.once(ctx, req, token)
		if err != nil {
			var se *sendError
			if !errors.As(err, &se) {
				// Met before sending anything: retrying cannot help.
				return nil, err
			}
			if ctx.Err() != nil {
				return nil, c.interrupted(req)
			}
			var wait time.Duration
			retryable := false
			switch {
			case isDialError(err):
				// Nothing was sent: safe for any method, but an offline
				// machine should know quickly.
				retryable, wait = !dialRetried, dialRetryWait
				dialRetried = true
			case safe(req.Method):
				retryable, wait = true, backoff(attempt)
			}
			if retryable && attempt < maxAttempts && time.Since(started) < maxWait {
				c.debugf("%s %s: %v; retrying in %s", req.Method, req.Path, err, wait)
				if sleep(ctx, wait) != nil {
					return nil, c.interrupted(req)
				}
				continue
			}
			return nil, c.networkError(req, err)
		}
		resp.Attempts = attempt
		resp.Method, resp.Path = strings.ToUpper(req.Method), req.Path

		if resp.Status == http.StatusUnauthorized && !refreshed && !req.NoAuth && c.Tokens != nil {
			// A 401 means the request was rejected before running: safe to
			// repeat once with a newer token.
			refreshed = true
			t, err := c.Tokens.Refresh(ctx, token)
			if err == nil && t != "" && t != token {
				token = t
				attempt--
				continue
			}
			// The token source knows the right fix (e.g. FIC_TOKEN rejected).
			// Any other failure of the renewal (keychain, lock, network, a
			// server error) is the real problem, not an expired sign-in.
			if e, ok := err.(*app.Error); ok {
				if e.Kind == app.KindUnauthenticated {
					e.Status = resp.Status
				}
				return nil, e
			}
		}

		if wait, ok := retryAfter(resp); ok && attempt < maxAttempts {
			if time.Since(started)+wait > maxWait {
				return resp, nil
			}
			c.debugf("%s %s: HTTP %d, waiting %s", req.Method, req.Path, resp.Status, wait)
			// Waited for at the top of the loop, by this request and by
			// any other sent on this client meanwhile.
			c.pauseFor(wait)
			continue
		}
		switch resp.Status {
		case http.StatusRequestTimeout, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			if safe(req.Method) && attempt < maxAttempts && time.Since(started) < maxWait {
				if sleep(ctx, backoff(attempt)) != nil {
					return nil, c.interrupted(req)
				}
				continue
			}
		}
		return resp, nil
	}
}

func (c *Client) pauseFor(d time.Duration) {
	c.pauseMu.Lock()
	defer c.pauseMu.Unlock()
	if until := time.Now().Add(d); until.After(c.pauseUntil) {
		c.pauseUntil = until
	}
}

func (c *Client) paused() time.Duration {
	c.pauseMu.Lock()
	defer c.pauseMu.Unlock()
	return time.Until(c.pauseUntil)
}

// Call sends the request and turns a non-2xx answer into an *app.Error.
func (c *Client) Call(ctx context.Context, req *Request) (*Response, error) {
	resp, err := c.Do(ctx, req)
	if err != nil {
		return nil, err
	}
	if !resp.OK() {
		return resp, resp.Err()
	}
	return resp, nil
}

// GetJSON is a GET that decodes the answer into v.
func (c *Client) GetJSON(ctx context.Context, path string, query url.Values, v any) error {
	resp, err := c.Call(ctx, &Request{Method: http.MethodGet, Path: path, Query: query})
	if err != nil {
		return err
	}
	if v == nil {
		return nil
	}
	if err := resp.Decode(v); err != nil {
		return &app.Error{Kind: app.KindAPI, Message: "The API answered with something that is not JSON.", Err: err}
	}
	return nil
}

func (c *Client) once(ctx context.Context, req *Request, token string) (*Response, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
		if len(req.Files) > 0 {
			timeout = 5 * time.Minute
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	u := strings.TrimRight(c.BaseURL, "/") + "/" + strings.TrimLeft(req.Path, "/")
	if len(req.Query) > 0 {
		u += "?" + req.Query.Encode()
	}
	var body io.Reader
	contentType := req.ContentType
	switch {
	case len(req.Files) > 0:
		buf := &bytes.Buffer{}
		mw := multipart.NewWriter(buf)
		for field, path := range req.Files {
			f, err := os.Open(path)
			if err != nil {
				return nil, &app.Error{Kind: app.KindUsage, Message: fmt.Sprintf("Cannot read %s: %v", path, err), Code: app.ExitUsage}
			}
			part, err := mw.CreateFormFile(field, filepath.Base(path))
			if err == nil {
				_, err = io.Copy(part, f)
			}
			f.Close()
			if err != nil {
				return nil, err
			}
		}
		for k, v := range req.Fields {
			_ = mw.WriteField(k, v)
		}
		_ = mw.Close()
		body = buf
		contentType = mw.FormDataContentType()
	case req.JSON != nil:
		b, err := json.Marshal(req.JSON)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
		contentType = "application/json"
	case req.Body != nil:
		body = bytes.NewReader(req.Body)
	}
	hreq, err := http.NewRequestWithContext(ctx, strings.ToUpper(req.Method), u, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		hreq.Header.Set("Content-Type", contentType)
	}
	accept := req.Accept
	if accept == "" {
		accept = "application/json"
	}
	hreq.Header.Set("Accept", accept)
	hreq.Header.Set("User-Agent", c.UserAgent)
	plain := !strings.HasPrefix(u, "https://") && !isLocal(hreq.URL)
	if req.Secret && plain {
		return nil, &app.Error{Kind: app.KindConfig, Message: "Refusing to send the sign-in credentials over plain http."}
	}
	if token != "" {
		if plain {
			return nil, &app.Error{Kind: app.KindConfig, Message: "Refusing to send the access token over plain http."}
		}
		hreq.Header.Set("Authorization", "Bearer "+token)
	}
	c.debugf("%s %s", hreq.Method, hreq.URL.Redacted())
	// Redirects are followed only on the same origin: a request carries a
	// token or credentials (in its body too, replayed by 307 and 308).
	hc := *c.HTTP
	hc.CheckRedirect = sameOrigin(c.HTTP.CheckRedirect)
	hresp, err := hc.Do(hreq)
	if err != nil {
		return nil, &sendError{err}
	}
	defer hresp.Body.Close()
	if loc, err := hresp.Location(); err == nil && hresp.StatusCode >= 300 && hresp.StatusCode < 400 && !sameURLOrigin(loc, hresp.Request.URL) {
		return nil, &app.Error{
			Kind:    app.KindAPI,
			Message: fmt.Sprintf("%s %s was redirected to another site (%s): fic does not follow it.", hreq.Method, req.Path, loc.Host),
			Hint:    "Check FIC_API_BASE and your proxy settings.",
			Status:  hresp.StatusCode,
		}
	}
	data, err := io.ReadAll(io.LimitReader(hresp.Body, 256<<20))
	if err != nil {
		return nil, &sendError{err}
	}
	c.debugf("→ HTTP %d (%d bytes)", hresp.StatusCode, len(data))
	return &Response{Status: hresp.StatusCode, Header: hresp.Header, Body: data}, nil
}

// sameOrigin wraps a redirect policy so that a redirect to another scheme,
// host or port is not followed: the redirect answer is returned instead.
func sameOrigin(next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if !sameURLOrigin(req.URL, via[0].URL) {
			return http.ErrUseLastResponse
		}
		if next != nil {
			return next(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
}

func sameURLOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && a.Host == b.Host
}

func isLocal(u *url.URL) bool {
	h := u.Hostname()
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

func isDialError(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

func (c *Client) networkError(req *Request, err error) *app.Error {
	host := c.BaseURL
	if u, perr := url.Parse(c.BaseURL); perr == nil {
		host = u.Host
	}
	if !safe(req.Method) && !isDialError(err) {
		// The request may have reached the API: do not repeat it blindly.
		return &app.Error{
			Kind:    app.KindUnknownOutcome,
			Message: fmt.Sprintf("The connection to %s failed during %s %s: it may or may not have been done.", host, strings.ToUpper(req.Method), req.Path),
			Hint:    "Check in Fatture in Cloud (or with a list command) before running it again.",
			Err:     err,
		}
	}
	return &app.Error{
		Kind:    app.KindNetwork,
		Message: fmt.Sprintf("Could not reach %s.", host),
		Hint:    "Check your connection (and HTTPS_PROXY if you use a proxy), then try again.",
		Err:     err,
	}
}

func (c *Client) interrupted(req *Request) *app.Error {
	if safe(req.Method) {
		return &app.Error{Kind: app.KindInterrupted, Message: "Interrupted: nothing was changed."}
	}
	return &app.Error{
		Kind:    app.KindInterrupted,
		Message: fmt.Sprintf("Interrupted during %s %s: it may have been done.", strings.ToUpper(req.Method), req.Path),
		Hint:    "Check in Fatture in Cloud before running it again.",
	}
}

// retryAfter reports whether the answer is a rate limit to wait for: 429, or
// the 403 Fatture in Cloud sends when a quota is exhausted (with Retry-After).
// Both mean the request was not executed, so repeating it is safe.
func retryAfter(r *Response) (time.Duration, bool) {
	ra := r.Header.Get("Retry-After")
	switch {
	case r.Status == http.StatusTooManyRequests:
	case r.Status == http.StatusForbidden && ra != "":
	default:
		return 0, false
	}
	d := parseRetryAfter(ra)
	if d <= 0 {
		d = 2 * time.Second
	}
	if d > 60*time.Second {
		// Quotas that reset in more than a minute: give up and say so.
		return d, false
	}
	return d, true
}

func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return time.Until(t)
	}
	return 0
}

func backoff(attempt int) time.Duration {
	base := time.Duration(1<<min(attempt-1, 4)) * time.Second
	return base/2 + time.Duration(rand.Int64N(int64(base)))
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
