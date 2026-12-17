package apicmd

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/auth"
	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
	"github.com/16bitsrl/fattureincloud-cli/internal/openapi"
)

type opOptions struct {
	params map[string]*string // by flag name
	fields []string
	input  string
	output outputOptions
	all    bool
	limit  int
	yes    bool
	dryRun bool
}

// paramValue is a string flag whose placeholder in help is the list of
// allowed values (or the type).
type paramValue struct {
	v           *string
	placeholder string
}

func (p *paramValue) String() string     { return *p.v }
func (p *paramValue) Set(s string) error { *p.v = s; return nil }
func (p *paramValue) Type() string       { return p.placeholder }

func placeholder(p *openapi.Param) string {
	switch {
	case len(p.Enum) > 0:
		return enumPlaceholder(p.Enum)
	case p.Type == "boolean":
		return "true|false"
	case p.Type == "integer" && strings.HasSuffix(p.Name, "id"):
		return "ID"
	case p.Type == "integer":
		return "N"
	}
	return "string"
}

// maxPlaceholder keeps long value lists from widening every help line; the
// full list then goes in the description.
const maxPlaceholder = 32

func enumPlaceholder(values []string) string {
	all := strings.Join(values, "|")
	if len(all) <= maxPlaceholder {
		return all
	}
	out := values[0]
	for _, v := range values[1:] {
		if len(out)+len(v)+3 > maxPlaceholder {
			break
		}
		out += "|" + v
	}
	return out + "|..."
}

func companyParam(p *openapi.Param) bool { return p.In == "path" && p.Name == "company_id" }

func operationCmd(a *app.App, op *openapi.Operation) *cobra.Command {
	o := &opOptions{params: map[string]*string{}}
	cmd := &cobra.Command{
		Use:     op.Command,
		Short:   op.Summary,
		Long:    longHelp(op),
		Example: example(op),
		Args:    cobra.NoArgs,
		ValidArgsFunction: func(*cobra.Command, []string, string) ([]cobra.Completion, cobra.ShellCompDirective) {
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runOperation(cmd.Context(), cmd, a, op, o)
		},
	}
	cmd.SetUsageTemplate(opUsageTemplate)
	f := cmd.Flags()
	f.SortFlags = false
	for _, p := range op.Params {
		v := new(string)
		o.params[p.Flag] = v
		usage := p.Description
		if len(p.Enum) > 0 && strings.HasSuffix(enumPlaceholder(p.Enum), "...") {
			usage += " One of: " + strings.Join(p.Enum, ", ") + "."
		}
		switch {
		case companyParam(p):
			usage += " Default: the configured company."
		case p.Required:
			usage += " Required."
		case p.Default != "":
			usage += " Default: " + p.Default + "."
		}
		f.Var(&paramValue{v: v, placeholder: placeholder(p)}, p.Flag, strings.TrimSpace(usage))
		if p.Required && !companyParam(p) {
			_ = cmd.MarkFlagRequired(p.Flag)
		}
		if len(p.Enum) > 0 {
			_ = cmd.RegisterFlagCompletionFunc(p.Flag, cobra.FixedCompletions(p.Enum, cobra.ShellCompDirectiveNoFileComp))
		} else if p.Type == "boolean" {
			_ = cmd.RegisterFlagCompletionFunc(p.Flag, cobra.FixedCompletions([]string{"true", "false"}, cobra.ShellCompDirectiveNoFileComp))
		} else {
			_ = cmd.RegisterFlagCompletionFunc(p.Flag, cobra.NoFileCompletions)
		}
	}
	if op.Body != nil {
		f.StringArrayVar(&o.fields, "field", nil, "Body field `key=value` (repeatable); data[name]=x nests, key=@path uploads a file")
		f.StringVar(&o.input, "input", "", "Raw JSON body: inline, `@file` or @- for stdin")
	} else {
		// Accepted for compatibility with fic 1.x, which had them on every command.
		f.StringArrayVar(&o.fields, "field", nil, "")
		f.StringVar(&o.input, "input", "", "")
		_ = f.MarkHidden("field")
		_ = f.MarkHidden("input")
	}
	if op.Paginated() {
		f.BoolVar(&o.all, "all", false, "Fetch every page and print one merged list")
		f.IntVar(&o.limit, "limit", 0, "Fetch pages until `N` items, then stop")
	}
	o.output.register(cmd, true)
	if dangerous(op) {
		f.BoolVarP(&o.yes, "yes", "y", false, "Confirm without a prompt (needed without a terminal)")
	}
	if op.Method != http.MethodGet {
		f.BoolVar(&o.dryRun, "dry-run", false, "Print the request that would be sent and send nothing")
	}
	return cmd
}

const opUsageTemplate = `Usage:
  {{.UseLine}}
{{if .HasAvailableLocalFlags}}
Flags:
{{.LocalFlags.FlagUsages | trimTrailingWhitespaces}}
{{end}}{{if .HasAvailableInheritedFlags}}
Global flags:
{{.InheritedFlags.FlagUsages | trimTrailingWhitespaces}}
{{end}}{{if .HasExample}}
Examples:
{{.Example}}
{{end}}`

func longHelp(op *openapi.Operation) string {
	var b strings.Builder
	b.WriteString(op.Summary)
	if d := strings.TrimSpace(op.Description); d != "" && !strings.EqualFold(strings.TrimSuffix(d, "."), op.Summary) {
		b.WriteString("\n\n" + d)
	}
	b.WriteString("\n\n  " + describe(op.Method, op.Path))
	if len(op.Scopes) > 0 {
		b.WriteString("\n\nPermission: " + strings.Join(op.Scopes, " or "))
	}
	if dangerous(op) {
		b.WriteString("\n\nThis cannot be undone: fic asks for confirmation, or needs --yes without a terminal.")
	}
	return b.String()
}

func example(op *openapi.Operation) string {
	line := "  fic api " + op.Command
	for _, p := range op.Params {
		if !p.Required || companyParam(p) {
			continue
		}
		v := p.Example
		switch {
		case len(p.Enum) > 0:
			v = p.Enum[0]
		case v != "":
		case p.Type == "integer":
			v = "123"
		case p.Type == "boolean":
			v = "true"
		case strings.Contains(p.Name, "date"):
			v = "2026-01-31"
		case p.Name == "year":
			v = "2026"
		default:
			v = "VALUE"
		}
		line += " --" + p.Flag + " " + shellQuote(v)
	}
	lines := []string{}
	switch {
	case op.Paginated():
		lines = append(lines, line+" --fields id --per-page 10", line+" --all --jq '.data[].id'")
	case op.Body != nil && slices.Contains(op.Body.ContentTypes, "multipart/form-data"):
		lines = append(lines, line+" --field filename=document.pdf --field attachment=@document.pdf")
	case op.Body != nil:
		lines = append(lines, line+" --input @body.json", line+` --input '{"data": {...}}' --dry-run`)
	default:
		lines = append(lines, line)
	}
	if dangerous(op) {
		lines = append(lines, line+" --yes")
	}
	return strings.Join(lines, "\n")
}

func runOperation(ctx context.Context, cmd *cobra.Command, a *app.App, op *openapi.Operation, o *opOptions) error {
	if err := o.output.validate(a); err != nil {
		return err
	}
	if o.limit < 0 || (o.limit == 0 && cmd.Flags().Changed("limit")) {
		return app.UsageError("Pass a positive number, e.g. --limit 50.", "--limit must be positive.")
	}
	o.output.write = op.Method != http.MethodGet

	// Parameters.
	path := op.Path
	query := url.Values{}
	docType := ""
	for _, p := range op.Params {
		val := *o.params[p.Flag]
		set := cmd.Flags().Changed(p.Flag)
		if set && len(p.Enum) > 0 && !slices.Contains(p.Enum, val) {
			return app.UsageError("Use one of: "+strings.Join(p.Enum, "|"), "Invalid value %q for --%s.", val, p.Flag)
		}
		if set && p.Type == "integer" {
			if _, err := strconv.ParseInt(val, 10, 64); err != nil {
				return app.UsageError("Pass a whole number, e.g. --"+p.Flag+" 123", "--%s must be a number, not %q.", p.Flag, val)
			}
		}
		if p.In == "path" {
			if companyParam(p) && !set {
				id, err := auth.ResolveCompany(a, 0)
				if err != nil {
					return err
				}
				val = strconv.FormatInt(id, 10)
			}
			if val == "" {
				return app.UsageError("Run: fic api "+op.Command+" --help", "Missing --%s.", p.Flag)
			}
			path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(val))
			continue
		}
		if set {
			query.Set(p.Name, val)
			if p.Name == "type" {
				docType = val
			}
		}
	}

	if (o.all || o.limit > 0) && cmd.Flags().Changed("page") {
		return app.UsageError("Drop --page: --all and --limit start from the first page.", "--page cannot be combined with --all or --limit.")
	}

	req := &ficapi.Request{Method: op.Method, Path: path, Query: query}
	multipart := op.Body != nil && slices.Contains(op.Body.ContentTypes, "multipart/form-data") && !op.HasJSONBody()
	body, err := buildBody(a, o.input, o.fields, multipart)
	if err != nil {
		return err
	}
	body.apply(req)
	if docType == "" {
		docType = body.documentType()
	}

	if err := checkScopes(a, op.Scopes, docType); err != nil {
		return err
	}
	if o.dryRun {
		return printDryRun(a, req, body)
	}
	// Sign-in first: never ask to confirm a call that cannot be made.
	client, err := auth.NewClient(a)
	if err != nil {
		return err
	}
	if dangerous(op) {
		question := fmt.Sprintf("%s: %s?", op.Summary, describe(op.Method, path))
		if err := a.Confirm(ctx, question, o.yes, commandWithYes(a)); err != nil {
			return err
		}
	}
	if o.all || o.limit > 0 {
		merged, err := fetchPages(ctx, client, req, o.limit)
		if err != nil {
			return err
		}
		return o.output.printJSONBody(a, auth.RedactCompanyTokens(path, merged))
	}
	resp, err := client.Do(ctx, req)
	if err != nil {
		return err
	}
	if !resp.OK() {
		return resp.Err()
	}
	resp.Body = auth.RedactCompanyTokens(path, resp.Body)
	return o.output.printResponse(a, resp, op.NoContent)
}

// checkScopes stops before the call when the stored sign-in lacks every
// scope that authorizes the operation. Manual tokens (FIC_TOKEN) and sign-ins
// whose scopes are unknown are left to the API. The scopes are in auth.json:
// the keychain is not read here.
func checkScopes(a *app.App, specScopes []string, docType string) error {
	if len(specScopes) == 0 || a.Env("FIC_TOKEN") != "" {
		return nil
	}
	st, err := a.Store()
	if err != nil {
		return err
	}
	sess, err := st.Metadata()
	if err != nil || !sess.HasSignIn() || sess.Scopes == nil {
		return nil
	}
	missing := auth.MissingScopes(auth.RequiredScopes(specScopes, docType), sess.Scopes)
	if len(missing) == 0 {
		return nil
	}
	msg := "Missing permission: this command needs " + missing[0] + "."
	if len(missing) > 1 {
		msg = "Missing permission: this command needs one of " + strings.Join(missing, ", ") + "."
	}
	return &app.Error{
		Kind:    app.KindMissingScope,
		Message: msg,
		Hint:    "Grant it with: fic auth grant " + missing[0] + ", approve it with the link and code it prints, then run this command again.",
		Details: map[string]any{"required_scopes": missing},
	}
}
