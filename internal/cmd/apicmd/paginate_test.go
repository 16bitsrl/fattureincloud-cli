package apicmd_test

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// clientPages serves `items` clients, per_page at a time, like the API,
// after calling before(page) (which may answer instead by returning true).
type clientPages struct {
	items int

	mu        sync.Mutex
	requested []int
	inFlight  atomic.Int32
	maxFlight atomic.Int32
}

func (c *clientPages) handler(t *testing.T, before func(w http.ResponseWriter, page int) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		c.mu.Lock()
		c.requested = append(c.requested, page)
		c.mu.Unlock()
		n := c.inFlight.Add(1)
		defer c.inFlight.Add(-1)
		for {
			m := c.maxFlight.Load()
			if n <= m || c.maxFlight.CompareAndSwap(m, n) {
				break
			}
		}
		if before != nil && before(w, page) {
			return
		}
		last := (c.items + perPage - 1) / perPage
		var data []string
		for id := (page-1)*perPage + 1; id <= min(page*perPage, c.items); id++ {
			data = append(data, fmt.Sprintf(`{"id":%d}`, id))
		}
		next := "null"
		if page < last {
			next = fmt.Sprintf(`"/c/42/entities/clients?page=%d"`, page+1)
		}
		fmt.Fprintf(w, `{"current_page":%d,"data":[%s],"last_page":%d,"per_page":%d,"total":%d,"next_page_url":%s}`,
			page, strings.Join(data, ","), last, perPage, c.items, next)
	}
}

func (c *clientPages) pages() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := append([]int(nil), c.requested...)
	sort.Ints(p)
	return p
}

func sequence(from, to int) []int {
	var s []int
	for i := from; i <= to; i++ {
		s = append(s, i)
	}
	return s
}

func TestAllFetchesThePagesConcurrentlyAndMergesThemInOrder(t *testing.T) {
	e, mux := signedIn(t)
	srv := &clientPages{items: 1234}
	mux.HandleFunc("GET /c/42/entities/clients", srv.handler(t, func(http.ResponseWriter, int) bool {
		time.Sleep(20 * time.Millisecond)
		return false
	}))
	r := e.Run("api", "list-clients", "--all")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	var want strings.Builder
	want.WriteString(`{"data":[`)
	for id := 1; id <= 1234; id++ {
		if id > 1 {
			want.WriteString(",")
		}
		fmt.Fprintf(&want, `{"id":%d}`, id)
	}
	want.WriteString(`],"total":1234,"count":1234}` + "\n")
	if r.Stdout != want.String() {
		t.Fatalf("output differs: %.200q...", r.Stdout)
	}
	if got := fmt.Sprint(srv.pages()); got != fmt.Sprint(sequence(1, 13)) {
		t.Fatalf("pages requested %s", got)
	}
	if m := srv.maxFlight.Load(); m < 2 || m > 4 {
		t.Fatalf("%d requests at once, want 2 to 4", m)
	}
}

func TestLimitAsksOnlyForThePagesItNeeds(t *testing.T) {
	e, mux := signedIn(t)
	srv := &clientPages{items: 1234}
	mux.HandleFunc("GET /c/42/entities/clients", srv.handler(t, nil))
	r := e.Run("api", "list-clients", "--limit", "250", "--jq", "[.count, .total, .data[-1].id]")
	if r.Code != 0 || strings.Join(strings.Fields(r.Stdout), "") != "[250,1234,250]" {
		t.Fatalf("got %+v", r)
	}
	if got := fmt.Sprint(srv.pages()); got != "[1 2 3]" {
		t.Fatalf("pages requested %s", got)
	}
}

func TestAllFailsOnAnEmptyPageBeforeTheLastOne(t *testing.T) {
	e, mux := signedIn(t)
	srv := &clientPages{items: 1234}
	mux.HandleFunc("GET /c/42/entities/clients", srv.handler(t, func(w http.ResponseWriter, page int) bool {
		if page == 5 {
			fmt.Fprint(w, `{"current_page":5,"data":[],"last_page":13,"total":1234,"next_page_url":"/c/42/entities/clients?page=6"}`)
			return true
		}
		return false
	}))
	r := e.Run("api", "list-clients", "--all", "--json")
	if r.Code != 1 || r.Stdout != "" {
		t.Fatalf("got %+v", r)
	}
	if msg, _ := jsonError(t, r.Stderr)["message"].(string); !strings.Contains(msg, "5") {
		t.Fatalf("message %q", msg)
	}
}

func TestAllFailsOnAnEmptyPageWhenOnlyTheNextLinkIsGiven(t *testing.T) {
	e, mux := signedIn(t)
	mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "1":
			fmt.Fprint(w, `{"data":[{"id":1}],"next_page_url":"/c/42/entities/clients?page=2"}`)
		default:
			fmt.Fprint(w, `{"data":[],"next_page_url":"/c/42/entities/clients?page=3"}`)
		}
	})
	r := e.Run("api", "list-clients", "--all", "--json")
	if r.Code != 1 || r.Stdout != "" {
		t.Fatalf("got %+v", r)
	}
}

func TestAllRefusesAListBeyondThePageCap(t *testing.T) {
	e, mux := signedIn(t)
	var calls atomic.Int32
	mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"current_page":1,"data":[{"id":1}],"last_page":20000,"total":20000}`)
	})
	r := e.Run("api", "list-clients", "--all", "--json")
	if r.Code != 1 || r.Stdout != "" || calls.Load() != 1 {
		t.Fatalf("got %+v after %d calls", r, calls.Load())
	}
}

func TestAllStopsAtTheFirstFailedPage(t *testing.T) {
	e, mux := signedIn(t)
	srv := &clientPages{items: 1234}
	mux.HandleFunc("GET /c/42/entities/clients", srv.handler(t, func(w http.ResponseWriter, page int) bool {
		if page == 3 {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"message":"gone"}}`)
			return true
		}
		if page > 1 {
			time.Sleep(50 * time.Millisecond)
		}
		return false
	}))
	r := e.Run("api", "list-clients", "--all", "--json")
	if r.Code != 1 || r.Stdout != "" || jsonError(t, r.Stderr)["kind"] != "not_found" {
		t.Fatalf("got %+v", r)
	}
	if n := len(srv.pages()); n > 5 {
		t.Fatalf("%d pages requested after a failure: %v", n, srv.pages())
	}
}

func TestAllWaitsForARateLimitOnEveryWorker(t *testing.T) {
	e, mux := signedIn(t)
	srv := &clientPages{items: 5000}
	var (
		mu      sync.Mutex
		limited time.Time
		starts  []time.Time
	)
	mux.HandleFunc("GET /c/42/entities/clients", srv.handler(t, func(w http.ResponseWriter, page int) bool {
		mu.Lock()
		starts = append(starts, time.Now())
		first := page == 2 && limited.IsZero()
		if first {
			limited = time.Now().Add(30 * time.Millisecond)
		}
		mu.Unlock()
		if first {
			// The other workers keep going until the rate limit arrives.
			time.Sleep(30 * time.Millisecond)
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return true
		}
		time.Sleep(5 * time.Millisecond)
		return false
	}))
	r := e.Run("api", "list-clients", "--all", "--jq", ".count")
	if r.Code != 0 || r.Stdout != "5000\n" {
		t.Fatalf("got %+v", r)
	}
	mu.Lock()
	defer mu.Unlock()
	waited := 0
	for _, s := range starts {
		// Requests already on their way when the 429 was sent may arrive
		// a moment after it.
		d := s.Sub(limited)
		if d > 20*time.Millisecond && d < 900*time.Millisecond {
			t.Fatalf("a request started %s after the rate limit, want at least 1s", d)
		}
		if d >= 900*time.Millisecond {
			waited++
		}
	}
	if waited < 10 {
		t.Fatalf("only %d requests after the rate limit", waited)
	}
}

// Final review C12/A22: a page that answers another page number (here page 1
// again for page 2) or is not a list must fail, not merge duplicate rows.
func TestAllFailsOnAPageThatIsNotTheOneRequested(t *testing.T) {
	for name, second := range map[string]string{
		"other page": `{"current_page":1,"data":[{"id":1}],"last_page":2,"total":2}`,
		"no data":    `{"current_page":2,"last_page":2,"total":2}`,
		"null data":  `{"current_page":2,"data":null,"last_page":2,"total":2}`,
	} {
		e, mux := signedIn(t)
		mux.HandleFunc("GET /c/42/entities/clients", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "1" {
				fmt.Fprint(w, `{"current_page":1,"data":[{"id":1}],"last_page":2,"total":2}`)
				return
			}
			fmt.Fprint(w, second)
		})
		r := e.Run("api", "list-clients", "--all", "--json")
		if r.Code != 1 || r.Stdout != "" {
			t.Fatalf("%s: got %+v", name, r)
		}
		jsonError(t, r.Stderr)
	}
}
