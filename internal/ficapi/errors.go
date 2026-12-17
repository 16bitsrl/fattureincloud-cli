package ficapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
)

// Message extracts the human message from an API error body, with
// validation errors appended ("field: problem").
func (r *Response) Message() string {
	var payload map[string]any
	if json.Unmarshal(r.Body, &payload) == nil {
		var msg string
		if e, ok := payload["error"].(map[string]any); ok {
			msg, _ = e["message"].(string)
			if vr, ok := e["validation_result"].(map[string]any); ok {
				var details []string
				keys := make([]string, 0, len(vr))
				for k := range vr {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, field := range keys {
					if list, ok := vr[field].([]any); ok {
						for _, item := range list {
							if s, ok := item.(string); ok && s != "" {
								details = append(details, field+": "+s)
							}
						}
					}
				}
				if msg != "" && len(details) > 0 {
					msg += " (" + strings.Join(details, "; ") + ")"
				}
			}
		} else if s, ok := payload["error"].(string); ok {
			msg = s
			if d, ok := payload["error_description"].(string); ok && d != "" {
				msg = d
			}
		}
		if msg == "" {
			msg, _ = payload["message"].(string)
		}
		if msg != "" {
			return app.Sanitize(msg)
		}
	}
	return fmt.Sprintf("HTTP %d", r.Status)
}

// Err turns a non-2xx answer into an *app.Error whose hint says what to do.
// The decoded API error body is kept in Details["api_error"].
func (r *Response) Err() *app.Error {
	if r.OK() {
		return nil
	}
	e := &app.Error{Kind: app.KindAPI, Status: r.Status, Message: r.Message()}
	var body any
	if json.Unmarshal(r.Body, &body) == nil {
		e.Details = map[string]any{"api_error": body}
	}
	ra := parseRetryAfter(r.Header.Get("Retry-After"))
	switch {
	case r.Method != "" && !idempotent(r.Method) && (r.Status == http.StatusRequestTimeout || r.Status >= 500):
		// The server may have done the write before failing to answer.
		e.Kind = app.KindUnknownOutcome
		e.Message = fmt.Sprintf("Fatture in Cloud answered HTTP %d to %s %s: it may or may not have been done.", r.Status, r.Method, r.Path)
		e.Hint = "Check in Fatture in Cloud (or with a list command) before running it again."
	case r.Status == http.StatusUnauthorized:
		e.Kind = app.KindUnauthenticated
		e.Message = "The sign-in expired or was revoked."
		e.Hint = "Run: fic auth login"
	case r.Status == http.StatusTooManyRequests || (r.Status == http.StatusForbidden && r.Header.Get("Retry-After") != ""):
		e.Kind = app.KindRateLimited
		e.Message = "Fatture in Cloud rate limit or quota reached."
		e.Hint = "Try again in " + humanDuration(ra) + "."
		if e.Details == nil {
			e.Details = map[string]any{}
		}
		e.Details["retry_after_seconds"] = int(ra.Seconds())
	case r.Status == http.StatusForbidden:
		e.Kind = app.KindForbidden
		e.Message = "Permission denied: " + e.Message
		e.Hint = "Check the granted permissions with: fic auth status. Add one with: fic auth grant SCOPE. The user role or the company plan may also not allow this."
	case r.Status == http.StatusNotFound:
		e.Kind = app.KindNotFound
		e.Hint = "Check the ids (and --company-id) you passed."
	case r.Status == http.StatusUnprocessableEntity || r.Status == http.StatusBadRequest:
		e.Hint = "Fix the fields named above and try again."
	}
	return e
}

func humanDuration(d time.Duration) string {
	if d <= 0 {
		return "a minute"
	}
	if d < time.Minute {
		return fmt.Sprintf("%d seconds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d minutes", int(d.Minutes()+0.5))
	}
	return fmt.Sprintf("%.1f hours", d.Hours())
}
