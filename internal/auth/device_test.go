package auth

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
)

func testApp(t *testing.T, h http.Handler) *app.App {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	a := app.New("test", "test", strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	env := map[string]string{"FIC_API_BASE": srv.URL}
	a.Getenv = func(k string) string { return env[k] }
	a.HTTP = srv.Client()
	return a
}

func TestStartDeviceAcceptsWrappedAndPlainAnswers(t *testing.T) {
	for name, body := range map[string]string{
		"wrapped": `{"data":{"device_code":"dc","user_code":"UC","verification_uri":"https://x","expires_in":600}}`,
		"plain":   `{"device_code":"dc","user_code":"UC","verification_uri":"https://x"}`,
	} {
		t.Run(name, func(t *testing.T) {
			a := testApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
			d, err := StartDevice(context.Background(), a, "cid", []string{"entity.clients:r"})
			if err != nil || d.DeviceCode != "dc" || d.UserCode != "UC" {
				t.Fatalf("%+v %v", d, err)
			}
			if d.PollInterval() != 5*time.Second {
				t.Errorf("default interval: %s", d.PollInterval())
			}
			if name == "plain" && d.ExpiresIn != 300 {
				t.Errorf("default expiry: %d", d.ExpiresIn)
			}
		})
	}
}

func TestDevicePollerSlowsDownAndHonorsTheInterval(t *testing.T) {
	answers := []string{`{"error":"authorization_pending"}`, `{"error":"slow_down"}`, `{"error":"authorization_pending"}`}
	a := testApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(answers) == 0 {
			io.WriteString(w, `{"access_token":"at","expires_in":60}`)
			return
		}
		w.WriteHeader(400)
		io.WriteString(w, answers[0])
		answers = answers[1:]
	}))
	two := int64(2)
	var waits []time.Duration
	p := &DevicePoller{A: a, ClientID: "cid", Code: &DeviceCode{DeviceCode: "dc", ExpiresIn: 300, Interval: &two},
		Sleep: func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }}
	tok, err := p.Poll(context.Background())
	if err != nil || tok.AccessToken != "at" {
		t.Fatalf("%+v %v", tok, err)
	}
	want := []time.Duration{2 * time.Second, 2 * time.Second, 7 * time.Second, 7 * time.Second}
	if len(waits) != len(want) {
		t.Fatalf("waits: %v", waits)
	}
	for i := range want {
		if waits[i] != want[i] {
			t.Fatalf("waits: %v, want %v", waits, want)
		}
	}
}

func TestDevicePollerGivesUpWhenTheCodeExpires(t *testing.T) {
	a := testApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		io.WriteString(w, `{"error":"authorization_pending"}`)
	}))
	now := time.Unix(1_000_000, 0)
	p := &DevicePoller{A: a, ClientID: "cid", Code: &DeviceCode{DeviceCode: "dc", ExpiresIn: 10},
		Now:   func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }}
	_, err := p.Poll(context.Background())
	if e := app.AsError(err); e == nil || !strings.Contains(e.Message, "expired") || e.ExitCode() != 1 {
		t.Fatalf("got %v", err)
	}
}

func TestDevicePollerStopsAtARedirectToAnotherSite(t *testing.T) {
	polls := 0
	a := testApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		polls++
		http.Redirect(w, r, "https://elsewhere.example/oauth/token", http.StatusTemporaryRedirect)
	}))
	now := time.Unix(1_000_000, 0)
	p := &DevicePoller{A: a, ClientID: "cid", Code: &DeviceCode{DeviceCode: "dc", ExpiresIn: 60},
		Now:   func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }}
	_, err := p.Poll(context.Background())
	if e := app.AsError(err); e == nil || !strings.Contains(e.Message, "another site") || polls != 1 {
		t.Fatalf("got %v after %d polls", err, polls)
	}
}
