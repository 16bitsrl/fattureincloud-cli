package apicmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"sync"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
)

// maxPages bounds --all against an API that never says it is done.
const maxPages = 10000

type page struct {
	Data        []json.RawMessage `json:"data"`
	CurrentPage *int              `json:"current_page"`
	LastPage    *int              `json:"last_page"`
	Total       *int              `json:"total"`
	NextPageURL *string           `json:"next_page_url"`
}

// merged is the --all / --limit answer: every item, the total the API
// reports and how many items are here.
type merged struct {
	Data  []json.RawMessage `json:"data"`
	Total int               `json:"total"`
	Count int               `json:"count"`
}

// workers is how many pages --all asks for at the same time.
const workers = 4

// fetchPages requests page 1, then the following pages up to the last one
// (or limit items, when limit > 0) a few at a time, and returns the merged
// answer as JSON, in page order.
func fetchPages(ctx context.Context, client *ficapi.Client, req *ficapi.Request, limit int) ([]byte, error) {
	q := url.Values{}
	for k, v := range req.Query {
		q[k] = v
	}
	if q.Get("per_page") == "" {
		perPage := 100
		if limit > 0 && limit < perPage {
			perPage = limit
		}
		q.Set("per_page", strconv.Itoa(perPage))
	}
	get := func(ctx context.Context, n int) (*page, error) {
		pq := url.Values{}
		for k, v := range q {
			pq[k] = v
		}
		pq.Set("page", strconv.Itoa(n))
		r := *req
		r.Query = pq
		resp, err := client.Call(ctx, &r)
		if err != nil {
			return nil, err
		}
		var p page
		if err := json.Unmarshal(resp.Body, &p); err != nil {
			return nil, &app.Error{Kind: app.KindAPI, Message: "The API answered with something that is not a list page.", Err: err}
		}
		if p.Data == nil {
			return nil, &app.Error{Kind: app.KindAPI, Message: fmt.Sprintf("Page %d has no list of items: it is not a list page.", n)}
		}
		if p.CurrentPage != nil && *p.CurrentPage != n {
			return nil, &app.Error{Kind: app.KindAPI, Message: fmt.Sprintf("Asked for page %d, the API answered page %d.", n, *p.CurrentPage), Hint: "Run the command again."}
		}
		return &p, nil
	}

	out := merged{Data: []json.RawMessage{}}
	total := -1
	// add merges a page and reports whether the limit is reached.
	add := func(p *page) bool {
		if p.Total != nil {
			total = *p.Total
		}
		out.Data = append(out.Data, p.Data...)
		if limit > 0 && len(out.Data) >= limit {
			out.Data = out.Data[:limit]
			return true
		}
		return false
	}

	first, err := get(ctx, 1)
	if err != nil {
		return nil, err
	}
	full := add(first)
	switch {
	case full:
	case first.LastPage != nil:
		last := *first.LastPage
		cur := 1
		if first.CurrentPage != nil {
			cur = *first.CurrentPage
		}
		if cur < last && len(first.Data) == 0 {
			return nil, emptyPage(1, last)
		}
		for n := 2; cur < last && n <= last && !full; {
			// Ask only for the pages the limit needs, sized like page 1.
			to := last
			if limit > 0 {
				size := len(first.Data)
				to = min(last, n-1+(limit-len(out.Data)+size-1)/size)
			}
			if to > maxPages {
				return nil, tooManyPages()
			}
			pages, err := fetchRange(ctx, get, n, to)
			if err != nil {
				return nil, err
			}
			for i, p := range pages {
				if len(p.Data) == 0 && n+i < last {
					return nil, emptyPage(n+i, last)
				}
				if full = add(p); full {
					break
				}
			}
			n = to + 1
		}
	default:
		// No page count, only a link to the next page: one at a time.
		p := first
		for n := 2; hasNext(p); n++ {
			if len(p.Data) == 0 {
				return nil, emptyPage(n-1, 0)
			}
			if n > maxPages {
				return nil, tooManyPages()
			}
			if p, err = get(ctx, n); err != nil {
				return nil, err
			}
			if add(p) {
				break
			}
		}
	}
	out.Count = len(out.Data)
	out.Total = total
	if total < 0 {
		out.Total = out.Count
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(out); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func hasNext(p *page) bool { return p.NextPageURL != nil && *p.NextPageURL != "" }

// fetchRange gets pages from..to with up to `workers` requests at a time.
// The first failure cancels the others and is returned.
func fetchRange(ctx context.Context, get func(context.Context, int) (*page, error), from, to int) ([]*page, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pages := make([]*page, to-from+1)
	var (
		mu       sync.Mutex
		next     = from
		firstErr error
		wg       sync.WaitGroup
	)
	for range min(workers, len(pages)) {
		wg.Go(func() {
			for {
				mu.Lock()
				n := next
				next++
				stop := firstErr != nil || n > to
				mu.Unlock()
				if stop {
					return
				}
				p, err := get(ctx, n)
				mu.Lock()
				if err != nil && firstErr == nil {
					firstErr = err
					cancel()
				}
				pages[n-from] = p
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return pages, firstErr
}

func emptyPage(n, last int) *app.Error {
	msg := fmt.Sprintf("Page %d came back empty, but the API says more follow: the list changed while it was read.", n)
	if last > 0 {
		msg = fmt.Sprintf("Page %d of %d came back empty: the list changed while it was read.", n, last)
	}
	return &app.Error{Kind: app.KindAPI, Message: msg, Hint: "Run the command again."}
}

func tooManyPages() *app.Error {
	return &app.Error{
		Kind:    app.KindAPI,
		Message: fmt.Sprintf("The list has more than %d pages: fic does not read them all.", maxPages),
		Hint:    "Narrow it with a filter (--q) or read part of it with --limit.",
	}
}
