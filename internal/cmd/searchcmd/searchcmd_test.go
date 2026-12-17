package searchcmd_test

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/16bitsrl/fattureincloud-cli/internal/clitest"
)

type call struct{ Path, Q, Page, PerPage string }

func newEnv(t *testing.T, answers map[string]string) (*clitest.Env, *[]call) {
	t.Helper()
	e := clitest.New(t)
	mux := e.Serve()
	e.Vars["FIC_TOKEN"] = "test-token"
	e.Vars["FIC_COMPANY_ID"] = "123"
	var mu sync.Mutex
	var calls []call
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		mu.Lock()
		calls = append(calls, call{r.URL.Path, q.Get("q"), q.Get("page"), q.Get("per_page")})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if body, ok := answers[q.Get("q")]; ok {
			io.WriteString(w, body)
			return
		}
		io.WriteString(w, `{"current_page":1,"last_page":1,"data":[]}`)
	})
	return e, &calls
}

func TestClientsSearchQueriesEveryFieldAndMergesByID(t *testing.T) {
	e, calls := newEnv(t, map[string]string{
		"name like '%rossi%'":       `{"current_page":1,"last_page":1,"data":[{"id":1,"name":"Mario Rossi","vat_number":"IT111"},{"id":2,"name":"Rossi Srl","address_city":"Roma"}]}`,
		"vat_number like '%rossi%'": `{"data":[{"id":2,"name":"Rossi Srl (updated)","address_city":"Roma"}]}`,
		"tax_code like '%rossi%'":   `{"data":[{"id":3,"name":"Anna","tax_code":"RSSNNA"}]}`,
	})
	r := e.Run("clients", "search", "rossi", "--json")
	if r.Code != 0 || r.Stderr != "" {
		t.Fatalf("got %+v", r)
	}
	var out struct {
		Data  []map[string]any `json:"data"`
		Count int              `json:"count"`
	}
	if err := json.Unmarshal([]byte(r.Stdout), &out); err != nil {
		t.Fatal(err)
	}
	var ids []float64
	for _, d := range out.Data {
		ids = append(ids, d["id"].(float64))
	}
	if out.Count != 3 || !reflect.DeepEqual(ids, []float64{1, 2, 3}) || out.Data[1]["name"] != "Rossi Srl (updated)" {
		t.Fatalf("out = %+v", out)
	}
	want := []call{
		{"/c/123/entities/clients", "name like '%rossi%'", "1", "25"},
		{"/c/123/entities/clients", "tax_code like '%rossi%'", "1", "25"},
		{"/c/123/entities/clients", "vat_number like '%rossi%'", "1", "25"},
	}
	if got := sorted(*calls); !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %+v", got)
	}
}

// sorted orders the calls by query: the queries of one search are sent at
// the same time.
func sorted(calls []call) []call {
	c := append([]call(nil), calls...)
	sort.Slice(c, func(i, j int) bool { return c[i].Q < c[j].Q })
	return c
}

func TestSearchSendsTheFieldQueriesAtTheSameTime(t *testing.T) {
	e := clitest.New(t)
	mux := e.Serve()
	e.Vars["FIC_TOKEN"] = "test-token"
	e.Vars["FIC_COMPANY_ID"] = "123"
	var arrived sync.WaitGroup
	arrived.Add(3)
	all := make(chan struct{})
	go func() { arrived.Wait(); close(all) }()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		arrived.Done()
		select {
		case <-all:
		case <-time.After(2 * time.Second):
			w.WriteHeader(http.StatusTeapot)
			return
		}
		io.WriteString(w, `{"data":[{"id":1,"name":"Rossi"}]}`)
	})
	r := e.Run("clients", "search", "rossi", "--json")
	if r.Code != 0 || !strings.Contains(r.Stdout, `"count":1`) {
		t.Fatalf("the three queries were not sent together: %+v", r)
	}
}

func TestSearchReportsTheErrorOfTheFirstFieldThatFailed(t *testing.T) {
	e := clitest.New(t)
	mux := e.Serve()
	e.Vars["FIC_TOKEN"] = "test-token"
	e.Vars["FIC_COMPANY_ID"] = "123"
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch q := r.URL.Query().Get("q"); {
		case strings.HasPrefix(q, "name"):
			io.WriteString(w, `{"data":[]}`)
		case strings.HasPrefix(q, "vat_number"):
			time.Sleep(50 * time.Millisecond)
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"message":"bad vat"}}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"message":"bad tax code"}}`)
		}
	})
	r := e.Run("clients", "search", "rossi", "--json")
	if r.Code != 1 || !strings.Contains(r.Stderr, "bad vat") {
		t.Fatalf("got %+v", r)
	}
}

func TestSearchEscapesQuotesByDoublingThem(t *testing.T) {
	e, calls := newEnv(t, nil)
	r := e.Run("suppliers", "search", " L'Arte ", "--company-id", "77", "--page", "2", "--per-page", "50", "--json")
	if r.Code != 0 || strings.TrimSpace(r.Stdout) != `{"data":[],"count":0}` {
		t.Fatalf("got %+v", r)
	}
	want := []call{
		{"/c/77/entities/suppliers", "name like '%L''Arte%'", "2", "50"},
		{"/c/77/entities/suppliers", "tax_code like '%L''Arte%'", "2", "50"},
		{"/c/77/entities/suppliers", "vat_number like '%L''Arte%'", "2", "50"},
	}
	if got := sorted(*calls); !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %+v", got)
	}
}

func TestProductsSearchShowsATableAndTheNextPage(t *testing.T) {
	e, calls := newEnv(t, map[string]string{
		"name like '%vite%'": `{"current_page":1,"last_page":3,"data":[{"id":5,"name":"Vite M4","code":"V4","category":"Ferramenta","net_price":0.12,"stock_quantity":300}]}`,
	})
	r := e.Run("products", "search", "vite")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	// Not a terminal: TSV rows without headers on stdout.
	if r.Stdout != "5\tVite M4\tV4\tFerramenta\t0.12\t300\n" {
		t.Errorf("stdout = %q", r.Stdout)
	}
	if !strings.Contains(r.Stderr, "Results: 1") || !strings.Contains(r.Stderr, "fic products search vite --page 2") {
		t.Errorf("stderr = %q", r.Stderr)
	}
	if got := sorted(*calls); len(got) != 2 || got[0].Path != "/c/123/products" || got[0].Q != "code like '%vite%'" || got[1].Q != "name like '%vite%'" {
		t.Errorf("calls = %+v", got)
	}
	e.TTY = true
	r = e.Run("products", "search", "vite")
	if !strings.Contains(r.Stdout, "NET PRICE") || !strings.Contains(r.Stdout, "Vite M4") {
		t.Errorf("tty stdout = %q", r.Stdout)
	}
}

func TestEmptyResultsSayWhatToTryNext(t *testing.T) {
	e, _ := newEnv(t, nil)
	r := e.Run("clients", "search", "zzz")
	if r.Code != 0 || r.Stdout != "" || !strings.Contains(r.Stderr, `No clients found for "zzz".`) || !strings.Contains(r.Stderr, "Try a shorter term") {
		t.Fatalf("got %+v", r)
	}
}

func TestSearchErrors(t *testing.T) {
	e, calls := newEnv(t, nil)
	r := e.Run("clients", "search", "   ")
	if r.Code != 2 || !strings.Contains(r.Stderr, "cannot be empty") || len(*calls) != 0 {
		t.Fatalf("empty term: %+v", r)
	}
	r = e.Run("clients:search", "x", "--page", "0", "--json")
	if r.Code != 2 || r.Stdout != "" || !strings.Contains(r.Stderr, `"kind":"usage"`) {
		t.Fatalf("bad page: %+v", r)
	}
	// The API refusing the query is reported with its message.
	e2 := clitest.New(t)
	mux := e2.Serve()
	e2.Vars["FIC_TOKEN"] = "t"
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":{"message":"Invalid query syntax"}}`)
	})
	r = e2.Run("clients", "search", "x", "--company-id", "1")
	if r.Code != 1 || !strings.Contains(r.Stderr, "Invalid query syntax") {
		t.Fatalf("api error: %+v", r)
	}
}

func TestLegacyNameWorks(t *testing.T) {
	e, calls := newEnv(t, nil)
	r := e.Run("products:search", "abc", "--json")
	if r.Code != 0 || len(*calls) != 2 {
		t.Fatalf("got %+v", r)
	}
}

func TestAnExplicitCompanyIDMustBePositive(t *testing.T) {
	for _, v := range []string{"0", "-1"} {
		e, calls := newEnv(t, nil)
		r := e.Run("clients", "search", "rossi", "--company-id", v, "--json")
		if r.Code != 2 || r.Stdout != "" || !strings.Contains(r.Stderr, "--company-id") || len(*calls) != 0 {
			t.Errorf("--company-id %s: %+v, calls %v", v, r, *calls)
		}
	}
}

func TestVerboseSearchWritesItsDebugLinesWhole(t *testing.T) {
	// The three queries run at once and each prints debug lines.
	e, _ := newEnv(t, nil)
	r := e.Run("clients", "search", "foo", "--verbose")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	if n := strings.Count(r.Stderr, "\ndebug: ") + 1; !strings.HasPrefix(r.Stderr, "debug: ") || n != 6 {
		t.Fatalf("%d debug lines: %q", n, r.Stderr)
	}
}
