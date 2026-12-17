package ficapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
)

type refreshFails struct{ err error }

func (r refreshFails) Token(context.Context) (string, error) { return "old", nil }
func (r refreshFails) Refresh(context.Context, string) (string, error) {
	return "", r.err
}

func TestA401KeepsTheRealReasonTheRefreshFailed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"message":"Unauthorized"}}`)
	}))
	defer srv.Close()
	call := func(err error) (*Response, error) {
		c := &Client{BaseURL: srv.URL, HTTP: srv.Client(), Tokens: refreshFails{err}}
		return c.Do(context.Background(), &Request{Method: http.MethodGet, Path: "/user/info"})
	}

	for _, kind := range []string{app.KindConfig, app.KindNetwork, app.KindAPI} {
		_, err := call(&app.Error{Kind: kind, Message: "real reason"})
		var e *app.Error
		if !errors.As(err, &e) || e.Kind != kind || e.Message != "real reason" {
			t.Fatalf("%s: got %v", kind, err)
		}
	}

	// A refused refresh is the sign-in error, with the API status.
	_, err := call(&app.Error{Kind: app.KindUnauthenticated, Message: "expired"})
	if e := app.AsError(err); e.Kind != app.KindUnauthenticated || e.Status != 401 {
		t.Fatalf("unauthenticated: %+v", e)
	}

	// A token that cannot be refreshed (being checked) gets the 401 back.
	resp, err := call(errors.New("this token cannot be refreshed"))
	if err != nil || resp.Status != 401 {
		t.Fatalf("plain token: %+v %v", resp, err)
	}
}
