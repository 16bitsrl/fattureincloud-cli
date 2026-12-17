package apicmd

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"strconv"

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

// fetchPages requests page 1, 2, ... until the last page (or limit items,
// when limit > 0) and returns the merged answer as JSON.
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
	out := merged{Data: []json.RawMessage{}}
	total := -1
	for n := 1; n <= maxPages; n++ {
		q.Set("page", strconv.Itoa(n))
		r := *req
		r.Query = q
		resp, err := client.Call(ctx, &r)
		if err != nil {
			return nil, err
		}
		var p page
		if err := json.Unmarshal(resp.Body, &p); err != nil {
			return nil, &app.Error{Kind: app.KindAPI, Message: "The API answered with something that is not a list page.", Err: err}
		}
		if p.Total != nil {
			total = *p.Total
		}
		out.Data = append(out.Data, p.Data...)
		if limit > 0 && len(out.Data) >= limit {
			out.Data = out.Data[:limit]
			break
		}
		if len(p.Data) == 0 {
			break
		}
		if p.LastPage != nil {
			cur := n
			if p.CurrentPage != nil {
				cur = *p.CurrentPage
			}
			if cur >= *p.LastPage {
				break
			}
		} else if p.NextPageURL == nil || *p.NextPageURL == "" {
			break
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
