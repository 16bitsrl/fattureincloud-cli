package apicmd

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/auth"
	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
)

type rawOptions struct {
	method string
	input  string
	query  []string
	output outputOptions
	yes    bool
	dryRun bool
}

var rawMethods = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

// runRaw sends a request to a path of the API, like `gh api`. Only paths on
// the API origin are accepted; every method but GET needs confirmation.
func runRaw(cmd *cobra.Command, a *app.App, o *rawOptions, path string) error {
	if strings.HasPrefix(path, "//") || strings.Contains(path, "://") {
		return app.UsageError("Pass a path on the API, e.g.: fic api /c/{company_id}/entities/clients", "Only paths on the Fatture in Cloud API are accepted: %q.", path)
	}
	if err := o.output.validate(a); err != nil {
		return err
	}
	method := strings.ToUpper(o.method)
	if method == "" {
		method = http.MethodGet
		if o.input != "" {
			method = http.MethodPost
		}
	}
	valid := false
	for _, m := range rawMethods {
		valid = valid || m == method
	}
	if !valid {
		return app.UsageError("Use one of: "+strings.Join(rawMethods, "|"), "Invalid method %q.", o.method)
	}

	// A fragment is never sent.
	path, _, _ = strings.Cut(path, "#")
	path, rawQuery, _ := strings.Cut(path, "?")
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return app.UsageError("", "Invalid query string in %q: %v", path, err)
	}
	for _, kv := range o.query {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return app.UsageError("Use --query key=value, e.g. --query per_page=5", "Invalid --query %q: expected key=value.", kv)
		}
		query.Add(k, v)
	}
	if strings.Contains(path, "{company_id}") {
		id, err := auth.ResolveCompany(a, 0)
		if err != nil {
			return err
		}
		path = strings.ReplaceAll(path, "{company_id}", strconv.FormatInt(id, 10))
	}
	if strings.ContainsAny(path, "{}") {
		return app.UsageError("Replace every {placeholder} with its value.", "The path %q still has a placeholder.", path)
	}

	body, err := buildBody(a, o.input, nil, false)
	if err != nil {
		return err
	}
	req := &ficapi.Request{Method: method, Path: path, Query: query}
	body.apply(req)
	o.output.write = method != http.MethodGet
	if o.dryRun {
		return printDryRun(a, req, body)
	}
	// Sign-in first: never ask to confirm a call that cannot be made.
	client, err := auth.NewClient(a)
	if err != nil {
		return err
	}
	redactCompanyTokens(client)
	if method != http.MethodGet {
		if err := a.Confirm(cmd.Context(), "Send "+describe(method, path)+"?", o.yes, commandWithYes(a)); err != nil {
			return err
		}
	}
	resp, err := client.Do(cmd.Context(), req)
	if err != nil {
		return err
	}
	if !resp.OK() {
		return resp.Err()
	}
	return o.output.printResponse(a, resp, "")
}
