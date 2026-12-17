package apicmd_test

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// Review finding A19: --json with --yaml or --headers printed non-JSON and
// exited 0. It is a usage error, found before anything is sent.
func TestJSONWithYAMLOrHeadersIsAUsageError(t *testing.T) {
	for _, flag := range []string{"--yaml", "--headers", "-H"} {
		t.Run(flag, func(t *testing.T) {
			e, mux := signedIn(t)
			var calls atomic.Int32
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				io.WriteString(w, `{"data":[]}`)
			})
			for _, args := range [][]string{
				{"api", "list-clients", flag, "--json"},
				{"api", "/c/{company_id}/entities/clients", flag, "--json"},
			} {
				r := e.Run(args...)
				if r.Code != 2 || r.Stdout != "" || calls.Load() != 0 {
					t.Fatalf("%v: got %+v after %d calls", args, r, calls.Load())
				}
				if jsonError(t, r.Stderr)["kind"] != "usage" {
					t.Fatalf("%v: stderr %q", args, r.Stderr)
				}
			}
		})
	}
}

// Review finding A19: with an explicit --json, --jq prints JSON values
// (strings quoted); without it strings stay raw, like gh.
func TestJQPrintsJSONValuesUnderJSON(t *testing.T) {
	e, mux := signedIn(t)
	mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"id":1,"name":"Rossi"},{"id":2,"name":"Bianchi"}]}`)
	})
	r := e.Run("api", "list-clients", "--jq", ".data[].name", "--json")
	if r.Code != 0 || r.Stdout != "\"Rossi\"\n\"Bianchi\"\n" {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("api", "list-clients", "--jq", ".data[].name")
	if r.Code != 0 || r.Stdout != "Rossi\nBianchi\n" {
		t.Fatalf("got %+v", r)
	}
}

// Review finding A19: a filter that fails halfway printed its first results
// and then an error. Nothing goes to stdout unless the whole filter succeeds.
func TestFailingJQPrintsNothing(t *testing.T) {
	e, mux := signedIn(t)
	mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"id":1},{"id":2}]}`)
	})
	r := e.Run("api", "list-clients", "--jq", `.data[].id, error("boom")`)
	if r.Code != 1 || r.Stdout != "" || !strings.Contains(r.Stderr, "boom") {
		t.Fatalf("got %+v", r)
	}
}

// Review finding A19: after a create, a failing filter suggested running the
// command again without --jq, which would create the object twice.
func TestFailingJQAfterAWriteNeverSuggestsSendingItAgain(t *testing.T) {
	e, mux := signedIn(t)
	var calls atomic.Int32
	mux.HandleFunc("POST /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"data":{"id":77}}`)
	})
	for _, args := range [][]string{
		{"api", "create-client", "--input", `{"data":{"name":"x"}}`, "--jq", `.data.id, error("boom")`, "--json"},
		{"api", "/c/{company_id}/entities/clients", "-d", `{"data":{"name":"x"}}`, "--yes", "--jq", `.data.id, error("boom")`, "--json"},
	} {
		r := e.Run(args...)
		if r.Code != 1 || r.Stdout != "" {
			t.Fatalf("%v: got %+v", args, r)
		}
		env := jsonError(t, r.Stderr)
		text := strings.ToLower(env["message"].(string) + " " + env["hint"].(string))
		if strings.Contains(text, "run without") || !strings.Contains(text, "do not send it again") {
			t.Fatalf("%v: error %v", args, env)
		}
		// The answer of the write is kept, so the created id is not lost.
		if resp, _ := env["response"].(map[string]any); resp == nil || resp["data"].(map[string]any)["id"] != float64(77) {
			t.Fatalf("%v: the answer of the write is missing: %v", args, env)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("%d calls", calls.Load())
	}
}

// Review finding A22: an explicit --limit 0 returned an ordinary first page.
func TestLimitZeroIsAUsageError(t *testing.T) {
	e, mux := signedIn(t)
	var calls atomic.Int32
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	r := e.Run("api", "list-clients", "--limit", "0", "--json")
	if r.Code != 2 || r.Stdout != "" || calls.Load() != 0 {
		t.Fatalf("got %+v after %d calls", r, calls.Load())
	}
	jsonError(t, r.Stderr)
}

// Final review A19: after a write, any answer that cannot be printed (not
// JSON, invalid JSON, a failing filter) must say the request succeeded and
// keep the answer, never suggest sending it again.
func TestUnprintableAnswerOfAWriteNeverSuggestsSendingItAgain(t *testing.T) {
	for _, c := range []struct{ ctype, body string }{
		{"text/html", "<html>created 77</html>"},
		{"application/json", `{"data":{"id":77}`},
	} {
		e, mux := signedIn(t)
		var calls atomic.Int32
		mux.HandleFunc("POST /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", c.ctype)
			io.WriteString(w, c.body)
		})
		for _, args := range [][]string{
			{"api", "create-client", "--input", `{"data":{"name":"x"}}`, "--json", "--jq", ".id"},
			{"api", "create-client", "--input", `{"data":{"name":"x"}}`, "--json"},
			{"api", "/c/{company_id}/entities/clients", "-d", `{"data":{"name":"x"}}`, "--yes", "--json"},
		} {
			r := e.Run(args...)
			if r.Code == 0 || r.Stdout != "" {
				t.Fatalf("%s %v: got %+v", c.ctype, args, r)
			}
			env := jsonError(t, r.Stderr)
			hint, _ := env["hint"].(string)
			text := strings.ToLower(env["message"].(string) + " " + hint)
			if strings.Contains(text, "run again") || strings.Contains(text, "run without") || !strings.Contains(text, "do not send it again") {
				t.Fatalf("%s %v: error %v", c.ctype, args, env)
			}
			if resp, _ := env["response"].(string); !strings.Contains(resp, "77") {
				t.Fatalf("%s %v: the answer of the write is missing: %v", c.ctype, args, env)
			}
		}
		if calls.Load() != 3 {
			t.Fatalf("%d calls", calls.Load())
		}
	}
}

// Final review A19: --headers printed the headers before a failing filter.
func TestFailingJQWithHeadersPrintsNothing(t *testing.T) {
	e, mux := signedIn(t)
	mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"id":1}]}`)
	})
	r := e.Run("api", "list-clients", "--headers", "--jq", `error("oops")`)
	if r.Code != 1 || r.Stdout != "" || !strings.Contains(r.Stderr, "oops") {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("api", "list-clients", "--headers", "--jq", `.data[0].id`)
	if r.Code != 0 || !strings.HasPrefix(r.Stdout, "HTTP 200 OK\n") || !strings.HasSuffix(r.Stdout, "\n\n1\n") {
		t.Fatalf("got %+v", r)
	}
}

// Final review A19: an HTML answer to a write told the person to add
// --output-html, i.e. to send the write again.
func TestHTMLAnswerOfAWriteDoesNotSuggestSendingItAgain(t *testing.T) {
	e, mux := signedIn(t)
	mux.HandleFunc("POST /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html>created</html>")
	})
	r := e.Run("api", "create-client", "--input", `{"data":{"name":"x"}}`)
	if r.Code != 0 || !strings.Contains(r.Stderr, "do not send it again") {
		t.Fatalf("got %+v", r)
	}
}
