package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/config"
	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
)

// User is who a token belongs to.
type User struct {
	Name  string
	Email string
}

// FetchUser validates token with GET /user/info. A refused token is an
// unauthenticated error (exit 3).
func FetchUser(ctx context.Context, a *app.App, token string) (*User, error) {
	c := NewClientWith(a, PlainToken(token))
	resp, err := c.Do(ctx, &ficapi.Request{Method: http.MethodGet, Path: "/user/info"})
	if err != nil {
		return nil, err
	}
	if resp.Status == http.StatusUnauthorized {
		return nil, &app.Error{
			Kind:    app.KindUnauthenticated,
			Message: "Fatture in Cloud refused the token: it is invalid, expired or revoked.",
			Hint:    "Create a new token at https://secure.fattureincloud.it/api, or run: fic auth login",
			Status:  resp.Status,
		}
	}
	if !resp.OK() {
		return nil, resp.Err()
	}
	var body struct {
		Data struct {
			Name    string `json:"name"`
			Surname string `json:"surname"`
			Email   string `json:"email"`
		} `json:"data"`
	}
	_ = resp.Decode(&body)
	return &User{
		Name:  strings.TrimSpace(body.Data.Name + " " + body.Data.Surname),
		Email: body.Data.Email,
	}, nil
}

// Company is one company of the account, as the API returns it.
type Company struct {
	ID   int64
	Name string
	// Raw is the API object for --json output, without access tokens and
	// without controlled_companies, plus "controlled_by": the id of the
	// accountant company that controls it, or nil for the account's own.
	Raw map[string]any
}

// FetchCompanies returns the companies the token can access
// (GET /user/companies): the account's own, then those controlled by its
// accountant companies, each once. Company access tokens are left out.
func FetchCompanies(ctx context.Context, c *ficapi.Client) ([]Company, error) {
	resp, err := c.Call(ctx, &ficapi.Request{Method: http.MethodGet, Path: "/user/companies"})
	if err != nil {
		return nil, err
	}
	var body struct {
		Data struct {
			Companies []map[string]any `json:"companies"`
		} `json:"data"`
	}
	dec := json.NewDecoder(bytes.NewReader(resp.Body))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		return nil, &app.Error{Kind: app.KindAPI, Message: "The API answered with something that is not JSON.", Err: err}
	}
	seen := map[int64]bool{}
	for _, raw := range body.Data.Companies {
		seen[companyID(raw)] = true
	}
	out := make([]Company, 0, len(body.Data.Companies))
	add := func(raw map[string]any, controlledBy any) {
		co := Company{ID: companyID(raw), Raw: raw}
		co.Name, _ = raw["name"].(string)
		co.Name = app.Sanitize(co.Name)
		delete(raw, "controlled_companies")
		stripAccessTokens(raw)
		raw["controlled_by"] = controlledBy
		out = append(out, co)
	}
	for _, raw := range body.Data.Companies {
		controlled, _ := raw["controlled_companies"].([]any)
		parent := companyID(raw)
		add(raw, nil)
		for _, v := range controlled {
			child, ok := v.(map[string]any)
			if !ok || seen[companyID(child)] {
				continue
			}
			seen[companyID(child)] = true
			add(child, parent)
		}
	}
	return out, nil
}

func companyID(raw map[string]any) int64 {
	n, _ := raw["id"].(json.Number)
	id, _ := n.Int64()
	return id
}

// stripAccessTokens removes every "access_token" key from v, at any depth.
func stripAccessTokens(v any) {
	switch t := v.(type) {
	case map[string]any:
		delete(t, "access_token")
		for _, x := range t {
			stripAccessTokens(x)
		}
	case []any:
		for _, x := range t {
			stripAccessTokens(x)
		}
	}
}

// companyTokenPattern matches an "access_token" key with a string value in
// a JSON document. Quotes inside JSON strings are escaped, so it cannot
// match text inside a value.
var companyTokenPattern = regexp.MustCompile(`"access_token"\s*:\s*"(?:[^"\\]|\\.)*"`)

// RedactCompanyTokens replaces the value of every "access_token" in the
// answer of GET /user/companies with "[redacted]", keeping everything else
// byte for byte, so the company tokens never reach the output.
func RedactCompanyTokens(path string, body []byte) []byte {
	if strings.Trim(path, "/") != "user/companies" {
		return body
	}
	return companyTokenPattern.ReplaceAll(body, []byte(`"access_token":"[redacted]"`))
}

// RefreshNow renews the stored access token under the credential lock and
// returns the saved session. Another process may have renewed it already:
// then that token is kept.
func RefreshNow(ctx context.Context, a *app.App) (*config.Session, error) {
	st, err := a.Store()
	if err != nil {
		return nil, err
	}
	sess, err := st.Session()
	if err != nil {
		return nil, app.ConfigError(err)
	}
	if !sess.SignedIn() {
		return nil, app.NotSignedIn()
	}
	if sess.RefreshToken == "" || sess.ClientID == "" {
		return nil, &app.Error{
			Kind:    app.KindUnauthenticated,
			Message: "This sign-in cannot be renewed: it was made with an access token.",
			Hint:    "Run: fic auth login",
		}
	}
	ts := &storeTokens{a: a, st: st, sess: sess}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if _, err := ts.refreshLocked(ctx, sess.AccessToken); err != nil {
		return nil, err
	}
	return ts.sess, nil
}

// BuiltInSecret returns FIC_CLIENT_SECRET when clientID is the built-in app
// (possibly overridden with FIC_CLIENT_ID).
func BuiltInSecret(a *app.App, clientID string) string { return builtInSecret(a, clientID) }
