package ficapi_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
)

type fixedToken struct{}

func (fixedToken) Token(context.Context) (string, error) { return "T", nil }
func (fixedToken) Refresh(context.Context, string) (string, error) {
	return "", errors.New("no refresh")
}

// waits records the retry waits instead of sleeping.
type waits struct {
	mu sync.Mutex
	d  []time.Duration
}

func (w *waits) sleep(_ context.Context, d time.Duration) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.d = append(w.d, d)
	return nil
}

func (w *waits) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.d)
}

func newClient(base string) (*ficapi.Client, *waits) {
	w := &waits{}
	return &ficapi.Client{BaseURL: base, HTTP: &http.Client{}, UserAgent: "test", Tokens: fixedToken{}, Sleep: w.sleep}, w
}

// server answers with handle(n) for the n-th request (from 1); a nil
// handler drops the connection after reading the request.
func server(t *testing.T, handle func(n int) http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(hits.Add(1))
		io.Copy(io.Discard, r.Body)
		if h := handle(n); h != nil {
			h(w, r)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func status(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		io.WriteString(w, `{"error":{"message":"boom"}}`)
	}
}

func ok(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"data":{}}`) }

func appError(t *testing.T, err error) *app.Error {
	t.Helper()
	var e *app.Error
	if !errors.As(err, &e) {
		t.Fatalf("not an *app.Error: %#v", err)
	}
	return e
}

var writes = []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

func TestAWriteThatLosesTheConnectionIsNotRetriedAndHasAnUnknownOutcome(t *testing.T) {
	for _, method := range writes {
		t.Run(method, func(t *testing.T) {
			srv, hits := server(t, func(int) http.HandlerFunc { return nil })
			c, w := newClient(srv.URL)
			_, err := c.Do(context.Background(), &ficapi.Request{Method: method, Path: "/c/1/entities/clients/2", JSON: map[string]any{"data": 1}})
			e := appError(t, err)
			if e.Kind != app.KindUnknownOutcome || e.ExitCode() != app.ExitUnknown {
				t.Fatalf("kind %s exit %d, want unknown_outcome 4", e.Kind, e.ExitCode())
			}
			if hits.Load() != 1 || w.count() != 0 {
				t.Fatalf("%d requests, %d waits: a write was repeated", hits.Load(), w.count())
			}
		})
	}
}

func TestAWriteThatGetsAServerErrorIsNotRetriedAndHasAnUnknownOutcome(t *testing.T) {
	for _, method := range writes {
		for _, code := range []int{http.StatusRequestTimeout, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
			t.Run(method+" "+http.StatusText(code), func(t *testing.T) {
				srv, hits := server(t, func(int) http.HandlerFunc { return status(code) })
				c, _ := newClient(srv.URL)
				_, err := c.Call(context.Background(), &ficapi.Request{Method: method, Path: "/c/1/entities/clients/2"})
				e := appError(t, err)
				if e.Kind != app.KindUnknownOutcome || e.ExitCode() != app.ExitUnknown {
					t.Fatalf("kind %s exit %d, want unknown_outcome 4", e.Kind, e.ExitCode())
				}
				if hits.Load() != 1 {
					t.Fatalf("%d requests: a write was repeated", hits.Load())
				}
			})
		}
	}
}

func TestAReadIsRetriedAfterALostConnectionOrAServerError(t *testing.T) {
	srv, hits := server(t, func(n int) http.HandlerFunc {
		switch n {
		case 1:
			return nil
		case 2:
			return status(http.StatusServiceUnavailable)
		}
		return ok
	})
	c, w := newClient(srv.URL)
	resp, err := c.Call(context.Background(), &ficapi.Request{Method: http.MethodGet, Path: "/c/1/entities/clients"})
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 3 || resp.Attempts != 3 || w.count() != 2 {
		t.Fatalf("%d requests, %d attempts, %d waits; want 3, 3, 2", hits.Load(), resp.Attempts, w.count())
	}
}

func TestAReadGivesUpAfterMaxAttempts(t *testing.T) {
	srv, hits := server(t, func(int) http.HandlerFunc { return status(http.StatusBadGateway) })
	c, _ := newClient(srv.URL)
	resp, err := c.Do(context.Background(), &ficapi.Request{Method: http.MethodGet, Path: "/x"})
	if err != nil || resp.Status != http.StatusBadGateway {
		t.Fatalf("resp %+v err %v", resp, err)
	}
	if hits.Load() != 5 || resp.Attempts != 5 {
		t.Fatalf("%d requests, %d attempts; want 5", hits.Load(), resp.Attempts)
	}
	e := resp.Err()
	if e.Kind != app.KindAPI {
		t.Fatalf("kind %s, want api_error for a read", e.Kind)
	}
}

func TestARateLimitIsWaitedForAndRetriedForEveryMethod(t *testing.T) {
	for _, method := range append([]string{http.MethodGet}, writes...) {
		t.Run(method, func(t *testing.T) {
			srv, hits := server(t, func(n int) http.HandlerFunc {
				if n == 1 {
					return func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Retry-After", "3")
						w.WriteHeader(http.StatusTooManyRequests)
					}
				}
				return ok
			})
			c, w := newClient(srv.URL)
			resp, err := c.Call(context.Background(), &ficapi.Request{Method: method, Path: "/x"})
			if err != nil {
				t.Fatal(err)
			}
			if hits.Load() != 2 || resp.Attempts != 2 || len(w.d) != 1 || w.d[0] < 2*time.Second || w.d[0] > 3*time.Second {
				t.Fatalf("%d requests, %d attempts, waits %v", hits.Load(), resp.Attempts, w.d)
			}
		})
	}
}

func TestLocalErrorsAreReturnedAsTheyAreWithoutRetrying(t *testing.T) {
	srv, hits := server(t, func(int) http.HandlerFunc { return ok })
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method+" plain http", func(t *testing.T) {
			c, w := newClient("http://api.example.invalid")
			_, err := c.Do(context.Background(), &ficapi.Request{Method: method, Path: "/x"})
			e := appError(t, err)
			if e.Kind != app.KindConfig || !strings.Contains(e.Message, "plain http") || w.count() != 0 {
				t.Fatalf("kind %s %q, %d waits", e.Kind, e.Message, w.count())
			}
		})
		t.Run(method+" unreadable file", func(t *testing.T) {
			c, w := newClient(srv.URL)
			_, err := c.Do(context.Background(), &ficapi.Request{Method: method, Path: "/x", Files: map[string]string{"file": t.TempDir() + "/missing.pdf"}})
			e := appError(t, err)
			if e.Kind != app.KindUsage || e.ExitCode() != app.ExitUsage || w.count() != 0 {
				t.Fatalf("kind %s exit %d, %d waits", e.Kind, e.ExitCode(), w.count())
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("%d requests reached the server", hits.Load())
	}
}

func TestAnUnreachableServerFailsFast(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + l.Addr().String()
	l.Close()
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			c, w := newClient(base)
			_, err := c.Do(context.Background(), &ficapi.Request{Method: method, Path: "/x"})
			e := appError(t, err)
			// Nothing was sent, so even a write is a plain network error.
			if e.Kind != app.KindNetwork {
				t.Fatalf("kind %s, want network", e.Kind)
			}
			if len(w.d) != 1 || w.d[0] > time.Second {
				t.Fatalf("waits %v, want one short retry", w.d)
			}
		})
	}
	t.Run("real time", func(t *testing.T) {
		c, _ := newClient(base)
		c.Sleep = nil
		started := time.Now()
		_, err := c.Do(context.Background(), &ficapi.Request{Method: http.MethodGet, Path: "/x"})
		if err == nil || time.Since(started) > 2*time.Second {
			t.Fatalf("took %s (err %v)", time.Since(started), err)
		}
	})
}

func TestAnInterruptedWriteMayHaveBeenDone(t *testing.T) {
	for _, method := range writes {
		t.Run(method, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			srv, _ := server(t, func(int) http.HandlerFunc {
				return func(_ http.ResponseWriter, r *http.Request) {
					cancel()
					<-r.Context().Done()
				}
			})
			c, _ := newClient(srv.URL)
			_, err := c.Do(ctx, &ficapi.Request{Method: method, Path: "/x"})
			e := appError(t, err)
			if e.Kind != app.KindInterrupted || strings.Contains(e.Message, "nothing was changed") {
				t.Fatalf("kind %s %q", e.Kind, e.Message)
			}
		})
	}
}

func TestARateLimitPausesEveryRequestOfTheClient(t *testing.T) {
	srv, _ := server(t, func(n int) http.HandlerFunc {
		if n == 1 {
			return func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusTooManyRequests)
			}
		}
		return ok
	})
	c, w := newClient(srv.URL)
	if _, err := c.Call(context.Background(), &ficapi.Request{Method: http.MethodGet, Path: "/a"}); err != nil {
		t.Fatal(err)
	}
	// The fake sleep does not wait, so the pause is still on for the next
	// request, as it would be for one sent meanwhile by another goroutine.
	w.d = nil
	if _, err := c.Call(context.Background(), &ficapi.Request{Method: http.MethodGet, Path: "/b"}); err != nil {
		t.Fatal(err)
	}
	if len(w.d) != 1 || w.d[0] < time.Second || w.d[0] > 2*time.Second {
		t.Fatalf("waits %v, want the rest of the 2s pause", w.d)
	}
}

func TestARedirectToAnotherOriginIsNotFollowed(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		io.WriteString(w, `{"access_token":"stolen"}`)
	}))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/same" {
			io.WriteString(w, `{"data":{"ok":true}}`)
			return
		}
		if r.URL.Path == "/here" {
			http.Redirect(w, r, "/same", http.StatusFound)
			return
		}
		http.Redirect(w, r, other.URL+"/oauth/token", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	c := &ficapi.Client{BaseURL: srv.URL, HTTP: app.NewHTTPClient(), UserAgent: "test", Tokens: fixedToken{}, MaxAttempts: 1}
	for _, req := range []*ficapi.Request{
		{Method: http.MethodPost, Path: "/oauth/token", JSON: map[string]string{"refresh_token": "RT", "client_secret": "CS"}, NoAuth: true, Secret: true},
		{Method: http.MethodGet, Path: "/user/info"},
	} {
		_, err := c.Do(context.Background(), req)
		if e := appError(t, err); e.Kind != app.KindAPI || !strings.Contains(e.Message, other.Listener.Addr().String()) {
			t.Errorf("%s %s: %+v", req.Method, req.Path, e)
		}
	}
	if n := elsewhere.Load(); n != 0 {
		t.Fatalf("the other origin got %d requests", n)
	}
	// A redirect on the same origin is still followed.
	resp, err := c.Do(context.Background(), &ficapi.Request{Method: http.MethodGet, Path: "/here"})
	if err != nil || resp.Status != 200 {
		t.Fatalf("same origin: %v %+v", err, resp)
	}
}

func TestCredentialsAreNeverSentOverPlainHTTPToAnotherComputer(t *testing.T) {
	c := &ficapi.Client{BaseURL: "http://api.example.invalid", HTTP: &http.Client{}, UserAgent: "test", MaxAttempts: 1}
	_, err := c.Do(context.Background(), &ficapi.Request{Method: http.MethodPost, Path: "/oauth/token", JSON: map[string]string{"refresh_token": "RT"}, NoAuth: true, Secret: true})
	if e := appError(t, err); e.Kind != app.KindConfig {
		t.Fatalf("got %+v", e)
	}
}
