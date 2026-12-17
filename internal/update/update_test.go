package update

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/config"
	"github.com/16bitsrl/fattureincloud-cli/internal/release"
)

type fixture struct {
	t      *testing.T
	vars   map[string]string
	now    time.Time
	calls  atomic.Int32
	status int
	latest string
	stderr bytes.Buffer
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, now: time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC), status: 200, latest: "2.1.0"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		if f.status != 200 {
			w.WriteHeader(f.status)
			return
		}
		asset := release.ArchiveName("linux", runtime.GOARCH)
		json.NewEncoder(w).Encode([]map[string]any{{"tag_name": "v" + f.latest,
			"assets": []map[string]string{{"name": asset}, {"name": "checksums.txt"}}}})
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	f.vars = map[string]string{
		"HOME":                   dir,
		"FIC_CONFIG_DIR":         dir + "/config",
		"FIC_STATE_DIR":          dir + "/state",
		"FIC_RELEASES_API":       srv.URL,
		"FIC_UPGRADE_EXECUTABLE": dir + "/bin/fic",
	}
	return f
}

func (f *fixture) app(mod ...func(*app.App)) *app.App {
	a := app.New("2.0.0", "", strings.NewReader(""), &bytes.Buffer{}, &f.stderr)
	a.Getenv = func(k string) string { return f.vars[k] }
	a.Now = func() time.Time { return f.now }
	a.Keyring = &config.MemoryKeyring{}
	a.GOOS = "linux"
	a.InTTY, a.OutTTY, a.ErrTTY = true, true, true
	a.ResolveColor()
	for _, m := range mod {
		m(a)
	}
	return a
}

// run simulates one command and waits for its background check, as if the
// next command started after it ended.
func (f *fixture) run(command string, mod ...func(*app.App)) string {
	f.stderr.Reset()
	finish, done := start(context.Background(), f.app(mod...), command)
	finish()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		f.t.Fatal("background check did not end")
	}
	return f.stderr.String()
}

func TestNoticeAppearsOnTheRunAfterTheCheck(t *testing.T) {
	f := newFixture(t)
	if out := f.run("search"); out != "" {
		t.Fatalf("first run printed %q (must not wait for the check)", out)
	}
	if f.calls.Load() != 1 {
		t.Fatalf("calls = %d", f.calls.Load())
	}
	out := f.run("search")
	if !strings.Contains(out, "fic 2.1.0 is available (installed: 2.0.0). Upgrade with: fic upgrade") || strings.Count(out, "\n") != 1 {
		t.Fatalf("notice %q", out)
	}
	if f.calls.Load() != 1 {
		t.Fatal("checked twice in a day")
	}
	// Once a day: not again an hour later.
	f.now = f.now.Add(time.Hour)
	if out := f.run("search"); out != "" {
		t.Fatalf("notice repeated: %q", out)
	}
	// A day later: new check, and the cached notice is due again.
	f.now = f.now.Add(Interval)
	if out := f.run("search"); !strings.Contains(out, "2.1.0 is available") {
		t.Fatalf("no notice the next day: %q", out)
	}
	if f.calls.Load() != 2 {
		t.Fatalf("calls = %d, want a daily check", f.calls.Load())
	}
	// Shown once: the background check must not erase that it was shown.
	if out := f.run("search"); out != "" {
		t.Fatalf("notice repeated the same day: %q", out)
	}
}

func TestNoNoticeWhenUpToDate(t *testing.T) {
	f := newFixture(t)
	f.latest = "2.0.0"
	f.run("search")
	if out := f.run("search"); out != "" {
		t.Fatalf("got %q", out)
	}
}

func TestFailuresBackOff(t *testing.T) {
	f := newFixture(t)
	f.status = 500
	f.run("search")
	f.now = f.now.Add(Interval)
	f.run("search") // second failure
	f.now = f.now.Add(Interval)
	f.run("search") // waits 48h after two failures
	if got := f.calls.Load(); got != 2 {
		t.Fatalf("calls = %d, want 2 (backoff)", got)
	}
	f.now = f.now.Add(Interval)
	f.status = 200
	f.run("search")
	if got := f.calls.Load(); got != 3 {
		t.Fatalf("calls = %d", got)
	}
	if out := f.run("search"); !strings.Contains(out, "2.1.0 is available") {
		t.Fatalf("no notice after recovery: %q", out)
	}
}

func TestRateLimitIsNoNews(t *testing.T) {
	f := newFixture(t)
	f.status = 429
	f.run("search")
	data, _ := os.ReadFile(filepath.Join(f.vars["FIC_STATE_DIR"], CacheFile))
	var c cache
	json.Unmarshal(data, &c)
	if c.Failures != 0 || c.Latest != "" {
		t.Fatalf("cache %s", data)
	}
	if out := f.run("search"); out != "" {
		t.Fatalf("got %q", out)
	}
}

func TestSuppressed(t *testing.T) {
	cases := map[string]struct {
		command string
		mod     func(*fixture, *app.App)
	}{
		"not a terminal": {"search", func(_ *fixture, a *app.App) { a.ErrTTY = false }},
		"--json":         {"search", func(_ *fixture, a *app.App) { a.JSON = true }},
		"--quiet":        {"search", func(_ *fixture, a *app.App) { a.Quiet = true }},
		"CI":             {"search", func(f *fixture, _ *app.App) { f.vars["CI"] = "true" }},
		"env opt-out":    {"search", func(f *fixture, _ *app.App) { f.vars["FIC_NO_UPDATE_CHECK"] = "1" }},
		"dev build":      {"search", func(_ *fixture, a *app.App) { a.Version = "dev" }},
		"composer":       {"search", func(f *fixture, _ *app.App) { f.vars["FIC_INSTALLED_WITH"] = "composer" }},
		"config off": {"search", func(f *fixture, _ *app.App) {
			os.MkdirAll(f.vars["FIC_CONFIG_DIR"], 0o700)
			os.WriteFile(filepath.Join(f.vars["FIC_CONFIG_DIR"], "config.json"), []byte(`{"updates":"off"}`), 0o600)
		}},
		"bare overview": {"fic", nil},
		"help":          {"help", nil},
		"version":       {"version", nil},
		"completion":    {"completion zsh", nil},
		"__complete":    {"__complete", nil},
		"config":        {"config set", nil},
		"upgrade":       {"upgrade", nil},
		"api list":      {"api list", nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			// A newer version is already cached: still nothing.
			os.MkdirAll(f.vars["FIC_STATE_DIR"], 0o700)
			cached, _ := json.Marshal(cache{CheckedAt: f.now.Add(-48 * time.Hour), Latest: "2.1.0"})
			os.WriteFile(filepath.Join(f.vars["FIC_STATE_DIR"], CacheFile), cached, 0o600)
			out := f.run(c.command, func(a *app.App) {
				if c.mod != nil {
					c.mod(f, a)
				}
			})
			if out != "" || f.calls.Load() != 0 {
				t.Fatalf("stderr %q, calls %d", out, f.calls.Load())
			}
		})
	}
}

func TestAnAbandonedCheckIsRetriedAnHourLater(t *testing.T) {
	f := newFixture(t)
	// The previous command ended before its check finished.
	os.MkdirAll(f.vars["FIC_STATE_DIR"], 0o700)
	cached, _ := json.Marshal(cache{AttemptedAt: f.now.Add(-30 * time.Minute)})
	os.WriteFile(filepath.Join(f.vars["FIC_STATE_DIR"], CacheFile), cached, 0o600)
	f.run("search")
	if f.calls.Load() != 0 {
		t.Fatal("retried within the hour")
	}
	f.now = f.now.Add(31 * time.Minute)
	f.run("search")
	if f.calls.Load() != 1 {
		t.Fatal("not retried after an hour")
	}
}

func TestDueBackoff(t *testing.T) {
	now := time.Now()
	if !due(cache{}, now) {
		t.Fatal("never checked must be due")
	}
	if due(cache{CheckedAt: now.Add(-23 * time.Hour)}, now) || !due(cache{CheckedAt: now.Add(-25 * time.Hour)}, now) {
		t.Fatal("daily cadence")
	}
	if due(cache{CheckedAt: now.Add(-48 * time.Hour), AttemptedAt: now.Add(-time.Minute)}, now) {
		t.Fatal("an attempt a minute ago must wait")
	}
	if due(cache{CheckedAt: now.Add(-6 * 24 * time.Hour), Failures: 10}, now) || !due(cache{CheckedAt: now.Add(-8 * 24 * time.Hour), Failures: 10}, now) {
		t.Fatal("backoff capped at a week")
	}
}
