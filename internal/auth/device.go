package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
)

// DeviceGrantType is the OAuth grant type of the device code flow (RFC 8628).
const DeviceGrantType = "urn:ietf:params:oauth:grant-type:device_code"

// DeviceCode is the answer of POST /oauth/device.
type DeviceCode struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int64  `json:"expires_in"`
	// Interval in seconds between polls; nil when the server sent none.
	Interval *int64 `json:"interval"`
}

// StartDevice asks for a device code and the code the person types in the
// browser.
func StartDevice(ctx context.Context, a *app.App, clientID string, scopes []string) (*DeviceCode, error) {
	c := NewClientWith(a, nil)
	resp, err := c.Do(ctx, &ficapi.Request{
		Method: http.MethodPost,
		Path:   "/oauth/device",
		JSON:   map[string]string{"client_id": clientID, "scope": strings.Join(scopes, " ")},
		NoAuth: true,
	})
	if err != nil {
		return nil, err
	}
	if !resp.OK() {
		return nil, &app.Error{
			Kind:    app.KindAPI,
			Message: "Could not start the sign-in: " + resp.Message(),
			Hint:    "Try again later, or sign in with a token: fic auth login --with-token < token.txt",
			Status:  resp.Status,
		}
	}
	var wrapped struct {
		Data *DeviceCode `json:"data"`
	}
	var d DeviceCode
	if json.Unmarshal(resp.Body, &wrapped) == nil && wrapped.Data != nil && wrapped.Data.DeviceCode != "" {
		d = *wrapped.Data
	} else if err := json.Unmarshal(resp.Body, &d); err != nil || d.DeviceCode == "" {
		return nil, &app.Error{Kind: app.KindAPI, Message: "Fatture in Cloud answered the sign-in request with something unexpected.", Hint: "Try again later, or sign in with a token: fic auth login --with-token < token.txt"}
	}
	if d.ExpiresIn <= 0 {
		d.ExpiresIn = 300
	}
	return &d, nil
}

// PollInterval is the wait between polls: the server's interval (5 s when it
// sends none). FIC_POLL_INTERVAL_MS overrides it (tests only).
func (d *DeviceCode) PollInterval() time.Duration {
	if d.Interval == nil {
		return 5 * time.Second
	}
	return time.Duration(max(*d.Interval, 0)) * time.Second
}

// DevicePoller waits for the person to approve the device code.
type DevicePoller struct {
	A        *app.App
	ClientID string
	Code     *DeviceCode
	// Sleep waits between polls; nil means a real timer. Tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
	// Now is the clock for the expiry; nil means time.Now.
	Now func() time.Time
}

// Poll polls /oauth/token until the code is approved, denied or expired. It
// handles authorization_pending, slow_down (+5 s), access_denied and
// expired_token. Network errors while polling are retried until expiry.
func (p *DevicePoller) Poll(ctx context.Context) (*TokenResponse, error) {
	now := p.Now
	if now == nil {
		now = time.Now
	}
	sleep := p.Sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	interval := p.Code.PollInterval()
	var override time.Duration
	if ms, err := strconv.Atoi(p.A.Env("FIC_POLL_INTERVAL_MS")); err == nil && ms >= 0 {
		override = time.Duration(ms) * time.Millisecond
		interval = override
	}
	deadline := now().Add(time.Duration(p.Code.ExpiresIn) * time.Second)
	for now().Before(deadline) {
		if err := sleep(ctx, interval); err != nil {
			return nil, &app.Error{Kind: app.KindInterrupted, Message: "Interrupted: you are not signed in.", Err: err}
		}
		tok, err := PostToken(ctx, p.A, map[string]string{
			"grant_type":  DeviceGrantType,
			"client_id":   p.ClientID,
			"device_code": p.Code.DeviceCode,
		})
		if err == nil {
			return tok, nil
		}
		var e *app.Error
		if !errors.As(err, &e) {
			return nil, err
		}
		if e.Kind == app.KindNetwork || e.Kind == app.KindUnknownOutcome || (e.Kind == app.KindAPI && e.Status >= 500) {
			// Temporary (connection, 5xx): the code is still valid, keep
			// polling. Anything else (a refused redirect) stops at once.
			p.A.Debugf("polling for the sign-in: %v", err)
			continue
		}
		if e.Kind == app.KindRateLimited {
			p.A.Debugf("polling for the sign-in: %v", err)
			if override > 0 {
				interval += override
			} else {
				interval += 5 * time.Second
			}
			continue
		}
		if e.Kind == app.KindInterrupted {
			return nil, &app.Error{Kind: app.KindInterrupted, Message: "Interrupted: you are not signed in.", Err: err}
		}
		code, _ := e.Details["oauth_error"].(string)
		switch code {
		case "authorization_pending":
			continue
		case "slow_down":
			if override > 0 {
				interval += override
			} else {
				interval += 5 * time.Second
			}
			continue
		case "access_denied":
			return nil, &app.Error{Kind: app.KindDeclined, Message: "Access was denied in the browser: you are not signed in.", Hint: "Run: fic auth login"}
		case "expired_token":
			return nil, expiredCode()
		}
		return nil, err
	}
	return nil, expiredCode()
}

func expiredCode() *app.Error {
	return &app.Error{Kind: app.KindFailed, Message: "The code expired before it was approved.", Hint: "Run: fic auth login"}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
