package apicmd_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// Review finding: a gateway error on a write may have created the object,
// so it must say "check before retrying" (exit 4), not a plain failure.
func TestServerErrorOnAWriteIsAnUnknownOutcome(t *testing.T) {
	e, mux := signedIn(t)
	calls := 0
	mux.HandleFunc("POST /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(504)
	})
	r := e.Run("api", "create-client", "--input", `{"data":{"name":"x"}}`, "--json")
	if r.Code != 4 || r.Stdout != "" || calls != 1 {
		t.Fatalf("got %+v after %d calls", r, calls)
	}
	var env struct{ Error map[string]any }
	if json.Unmarshal([]byte(r.Stderr), &env) != nil || env.Error["kind"] != "unknown_outcome" {
		t.Fatalf("stderr: %q", r.Stderr)
	}
}

// Review finding: under --json a non-JSON answer exited 0 with nothing.
func TestNonJSONAnswerUnderJSONIsAnError(t *testing.T) {
	e, mux := signedIn(t)
	mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html>maintenance</html>")
	})
	r := e.Run("api", "list-clients", "--json")
	if r.Code == 0 || r.Stdout != "" || !strings.Contains(r.Stderr, `"kind":"api_error"`) {
		t.Fatalf("got %+v", r)
	}
}

// Review finding: a rejected FIC_TOKEN must not suggest fic auth login alone.
func TestRejectedFICTokenNamesTheVariable(t *testing.T) {
	e, mux := signedIn(t)
	mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })
	r := e.Run("api", "list-clients")
	if r.Code != 3 || !strings.Contains(r.Stderr, "FIC_TOKEN") {
		t.Fatalf("got %+v", r)
	}
}
