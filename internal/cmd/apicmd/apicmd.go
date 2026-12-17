// Package apicmd is `fic api`: one command per API operation, generated at
// runtime from the embedded description (internal/openapi), `fic api list`,
// and raw requests (`fic api /c/{company_id}/...`) like `gh api`.
package apicmd

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/openapi"
)

// Register adds `fic api` to root. The 123 operation commands are only built
// when the command line is about `api` (run, help or completion), so other
// commands never decode the API description.
func Register(root *cobra.Command, a *app.App) {
	api := newAPICmd(a)
	root.AddCommand(api)
	if wantsOperations(a.Args) {
		if err := addOperations(api, a); err != nil {
			api.RunE = func(*cobra.Command, []string) error { return err }
		}
	}
}

// wantsOperations reports whether args run, ask help for or complete
// `fic api ...`.
func wantsOperations(args []string) bool {
	var words []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if arg == "--color" {
			i++
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		words = append(words, arg)
		if len(words) == 2 {
			break
		}
	}
	if len(words) == 0 {
		return false
	}
	switch words[0] {
	case "api":
		return true
	case "help", cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
		return len(words) > 1 && words[1] == "api"
	}
	return false
}

const apiUsageTemplate = `Usage:
  fic api <operation> [flags]
  fic api list [filter]
  fic api <path> [-X METHOD] [-d JSON|@file|@-] [--query key=value]

Run "fic api list" for every operation, "fic api <operation> --help" for its options.
{{if .HasAvailableLocalFlags}}
Flags for raw requests:
{{.LocalFlags.FlagUsages | trimTrailingWhitespaces}}
{{end}}{{if .HasAvailableInheritedFlags}}
Global flags:
{{.InheritedFlags.FlagUsages | trimTrailingWhitespaces}}
{{end}}{{if .HasExample}}
Examples:
{{.Example}}
{{end}}`

func newAPICmd(a *app.App) *cobra.Command {
	o := &rawOptions{}
	cmd := &cobra.Command{
		Use:     "api <operation>|<path>",
		Short:   "Call any Fatture in Cloud API operation",
		GroupID: "api",
		Long: `Call any operation of the Fatture in Cloud API. Every operation is a command
(fic api list-clients, fic api create-issued-document, ...); fic api list shows
them all. The company comes from --company-id or the default company.

A first argument starting with "/" sends a raw request to that path of the API
({company_id} is replaced with the default company).

Answers are JSON (indented on a terminal, compact in a pipe); --jq filters
them. Deleting and sending (e-invoices, emails) ask for confirmation, or
need --yes without a terminal.`,
		Example: `  fic api list clients
  fic api list-clients --fields id,name --all
  fic api get-client --client-id 123
  fic api create-client --input @client.json
  fic api /c/{company_id}/entities/clients --query per_page=5`,
		Args: cobra.ArbitraryArgs,
		ValidArgsFunction: func(*cobra.Command, []string, string) ([]cobra.Completion, cobra.ShellCompDirective) {
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return cmd.Help()
			}
			if !strings.HasPrefix(args[0], "/") {
				return unknownOperation(cmd, args[0])
			}
			if len(args) > 1 {
				return app.UsageError("Pass options after the path, e.g.: fic api /c/{company_id}/entities/clients --query per_page=5", "Unexpected argument %q.", args[1])
			}
			return runRaw(cmd, a, o, args[0])
		},
	}
	cmd.SetUsageTemplate(apiUsageTemplate)
	f := cmd.Flags()
	f.StringVarP(&o.method, "method", "X", "", "HTTP `method`: GET, POST, PUT, PATCH or DELETE (default GET, POST with a body)")
	f.StringVarP(&o.input, "input", "d", "", "JSON body: inline, `@file` or @- for stdin")
	f.StringArrayVar(&o.query, "query", nil, "Query parameter `key=value` (repeatable)")
	o.output.register(cmd, false)
	f.BoolVarP(&o.yes, "yes", "y", false, "Confirm writes (POST, PUT, PATCH, DELETE) without a prompt")
	f.BoolVar(&o.dryRun, "dry-run", false, "Print the request that would be sent and send nothing")
	_ = cmd.RegisterFlagCompletionFunc("method", cobra.FixedCompletions([]string{"GET", "POST", "PUT", "PATCH", "DELETE"}, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

func unknownOperation(cmd *cobra.Command, name string) error {
	hint := "Run: fic api list"
	if strings.Contains(name, "://") {
		return app.UsageError("Pass a path on the API, e.g.: fic api /c/{company_id}/entities/clients", "Only paths on the Fatture in Cloud API are accepted, not full URLs: %q.", name)
	}
	if s := cmd.SuggestionsFor(name); len(s) > 0 {
		hint = "Did you mean: fic api " + s[0] + "?"
	}
	return app.UsageError(hint, "Unknown API operation %q.", name)
}

func addOperations(api *cobra.Command, a *app.App) error {
	spec, err := openapi.Load()
	if err != nil {
		return &app.Error{Kind: app.KindInternal, Message: "The API description in fic is damaged.", Hint: "Reinstall fic.", Err: err}
	}
	api.AddCommand(listCmd(a, spec))
	for _, op := range spec.Operations {
		api.AddCommand(operationCmd(a, op))
	}
	api.SuggestionsMinimumDistance = 3
	return nil
}

// dangerous reports whether an operation needs confirmation: deletes, and
// calls that send something that cannot be taken back (e-invoices to the
// SDI, emails to clients).
func dangerous(op *openapi.Operation) bool {
	if op.Method == http.MethodDelete {
		return true
	}
	return slices.Contains(sendingOperations, op.ID)
}

// sendingOperations send e-invoices or emails.
var sendingOperations = []string{"sendEInvoice", "scheduleEmail"}

func listCmd(a *app.App, spec *openapi.Spec) *cobra.Command {
	return &cobra.Command{
		Use:   "list [filter]",
		Short: "List every API operation (filter by command, path or tag)",
		Long: `List every API operation: method, command, path and summary. The optional
filter keeps operations whose command, path or tag contains it.`,
		Example: `  fic api list
  fic api list issued
  fic api list --json`,
		Args: cobra.MaximumNArgs(1),
		ValidArgsFunction: func(*cobra.Command, []string, string) ([]cobra.Completion, cobra.ShellCompDirective) {
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			filter := ""
			if len(args) == 1 {
				filter = strings.ToLower(args[0])
			}
			type row struct {
				Command string   `json:"command"`
				Method  string   `json:"method"`
				Path    string   `json:"path"`
				Summary string   `json:"summary"`
				Tags    []string `json:"tags"`
			}
			rows := []row{}
			for _, op := range spec.Operations {
				if filter != "" && !matches(op, filter) {
					continue
				}
				tags := op.Tags
				if tags == nil {
					tags = []string{}
				}
				rows = append(rows, row{op.Command, op.Method, op.Path, op.Summary, tags})
			}
			if a.JSON {
				return a.PrintJSON(rows)
			}
			if len(rows) == 0 {
				a.Info("No operation matches %q. Run: fic api list", filter)
				return nil
			}
			table := make([][]string, len(rows))
			for i, r := range rows {
				table[i] = []string{r.Method, r.Command, r.Path, r.Summary}
			}
			a.Table([]string{"method", "command", "path", "summary"}, table)
			if a.OutTTY {
				a.Hint("Run: fic api <command> --help")
			}
			return nil
		},
	}
}

func matches(op *openapi.Operation, filter string) bool {
	if strings.Contains(op.Command, filter) || strings.Contains(strings.ToLower(op.Path), filter) {
		return true
	}
	for _, t := range op.Tags {
		if strings.Contains(strings.ToLower(t), filter) {
			return true
		}
	}
	return false
}

// shellQuote quotes an argument for the hint commands.
func shellQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'\"\\$`!*?[]{}()<>|&;#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// commandWithYes returns the current command line plus --yes.
func commandWithYes(a *app.App) string {
	parts := []string{"fic"}
	for _, arg := range a.Args {
		parts = append(parts, shellQuote(arg))
	}
	return strings.Join(append(parts, "--yes"), " ")
}

func describe(method, path string) string {
	return fmt.Sprintf("%s %s", method, path)
}
