// Package cli builds the command tree and runs it.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/cmd/apicmd"
	"github.com/16bitsrl/fattureincloud-cli/internal/cmd/authcmd"
	"github.com/16bitsrl/fattureincloud-cli/internal/cmd/configcmd"
	"github.com/16bitsrl/fattureincloud-cli/internal/cmd/doctorcmd"
	"github.com/16bitsrl/fattureincloud-cli/internal/cmd/einvoicecmd"
	"github.com/16bitsrl/fattureincloud-cli/internal/cmd/searchcmd"
	"github.com/16bitsrl/fattureincloud-cli/internal/cmd/skillcmd"
	"github.com/16bitsrl/fattureincloud-cli/internal/cmd/upgradecmd"
	"github.com/16bitsrl/fattureincloud-cli/internal/update"
)

// Build carries the build information.
type Build struct {
	Version string
	Commit  string
}

// Command groups, in help order.
const (
	GroupStart = "start"
	GroupAPI   = "api"
	GroupMore  = "more"
)

// Run runs the CLI with the given arguments and streams and returns the
// exit code. Tests call it in-process; configure lets them replace
// dependencies (HTTP client, keyring, environment, clock).
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, b Build, configure ...func(*app.App)) int {
	a := app.New(b.Version, b.Commit, stdin, stdout, stderr)
	for _, f := range configure {
		f(a)
	}
	return RunApp(ctx, a, args)
}

// RunApp runs the CLI on a prepared App.
func RunApp(ctx context.Context, a *app.App, args []string) int {
	// Output mode flags are read from the raw arguments too, so errors met
	// before cobra parses them (unknown command, bad flag) use the right mode.
	preScan(a, args)
	a.ResolveColor()

	args, legacy := rewriteLegacy(args)
	a.UsedLegacyName = legacy
	a.Args = args

	root := NewRoot(a)
	root.SetArgs(args)
	root.SetIn(a.In)
	root.SetOut(a.Out)
	root.SetErr(a.Err)

	var finish func()
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		switch a.Color {
		case "auto", "always", "never":
		default:
			return app.UsageError("Use --color auto, always or never.", "Invalid --color value %q.", a.Color)
		}
		a.ResolveColor()
		a.Command = strings.TrimPrefix(cmd.CommandPath(), "fic ")
		a.NoMigrate = cmd.Annotations[app.AnnotationNoMigrate] != ""
		if a.UsedLegacyName != "" && !a.JSON && a.ErrTTY && !a.Quiet {
			a.Warn("`fic %s` is now `fic %s`. The old name keeps working until fic 3.0.", a.UsedLegacyName, a.Command)
		}
		finish = update.Start(ctx, a, a.Command)
		return nil
	}

	err := root.ExecuteContext(ctx)
	if finish != nil {
		finish()
	}
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return a.Report(normalizeCobraError(err))
	}
	return app.ExitOK
}

// preScan reads --json, --color, --no-color, -q and --no-input before
// cobra runs.
func preScan(a *app.App, args []string) {
	for i, arg := range args {
		if arg == "--" {
			break
		}
		switch {
		case arg == "--json" || arg == "--json=true":
			a.JSON = true
		case arg == "--no-color" || arg == "--color=never":
			a.Color = "never"
		case arg == "--color=always":
			a.Color = "always"
		case arg == "--color" && i+1 < len(args):
			a.Color = args[i+1]
		case arg == "--no-input":
			a.NoInput = true
		case arg == "-q" || arg == "--quiet":
			a.Quiet = true
		}
	}
}

// legacyRenames maps fic 1.x command names whose new name is not simply the
// colon replaced by a space.
var legacyRenames = map[string][]string{
	"install-skill": {"skill", "install"},
	"guide":         {},
}

// globalValueFlags are the global flags whose value can follow as a
// separate argument.
var globalValueFlags = map[string]bool{"--color": true}

// rewriteLegacy turns fic 1.x names ("auth:login", "api:list-clients",
// "install-skill") into the 2.x command path. It only looks at the first
// argument that is not a flag or a flag value (or the one after "help"), so
// values are never touched.
func rewriteLegacy(args []string) ([]string, string) {
	help := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return args, ""
		}
		if strings.HasPrefix(arg, "-") {
			if globalValueFlags[arg] {
				i++
			}
			continue
		}
		if arg == "help" && !help {
			help = true
			continue
		}
		var repl []string
		if r, ok := legacyRenames[arg]; ok {
			repl = r
		} else if ns, name, ok := strings.Cut(arg, ":"); ok && ns != "" && name != "" && !strings.ContainsAny(arg, "/=") {
			repl = []string{ns, name}
		} else {
			return args, ""
		}
		out := make([]string, 0, len(args)+1)
		out = append(out, args[:i]...)
		out = append(out, repl...)
		out = append(out, args[i+1:]...)
		if help {
			// No reminder: help already shows the new name.
			return out, ""
		}
		return out, arg
	}
	return args, ""
}

func normalizeCobraError(err error) error {
	var e *app.Error
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, context.Canceled) {
		return &app.Error{Kind: app.KindInterrupted, Message: "Interrupted."}
	}
	msg := err.Error()
	switch {
	case strings.HasPrefix(msg, "unknown command"):
		name := msg
		if _, rest, ok := strings.Cut(msg, `"`); ok {
			name, _, _ = strings.Cut(rest, `"`)
		}
		hint := "Run: fic help"
		if i := strings.Index(msg, "Did you mean this?"); i >= 0 {
			if s := strings.Fields(msg[i+len("Did you mean this?"):]); len(s) > 0 {
				hint = "Did you mean: fic " + s[0] + "?"
			}
		}
		return app.UsageError(hint, "Unknown command %q.", name)
	case strings.HasPrefix(msg, "unknown flag"), strings.HasPrefix(msg, "unknown shorthand flag"),
		strings.HasPrefix(msg, "invalid argument"), strings.HasPrefix(msg, "flag needs an argument"),
		strings.Contains(msg, "accepts "), strings.Contains(msg, "requires at least"),
		strings.Contains(msg, "required flag"), strings.HasPrefix(msg, "bad flag syntax"):
		return app.UsageError("Run: fic help <command> for the valid flags.", "%s", upperFirst(msg))
	}
	return err
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:] + map[bool]string{true: "", false: "."}[strings.HasSuffix(s, ".")]
}

// NewRoot builds the command tree.
func NewRoot(a *app.App) *cobra.Command {
	root := &cobra.Command{
		Use:   "fic",
		Short: "CLI for Fatture in Cloud",
		Long: `fic is the command line client for Fatture in Cloud: invoices, clients,
suppliers, products, e-invoices and every other API, for people and AI agents.

Run fic without arguments for your sign-in status and the main commands.`,
		Version:       a.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return overview(cmd.Context(), a)
		},
		CompletionOptions: cobra.CompletionOptions{HiddenDefaultCmd: false},
	}
	root.SetVersionTemplate("fic {{.Version}}\n")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return app.UsageError("Run: fic help <command> for the valid flags.", "%s", upperFirst(err.Error()))
	})

	pf := root.PersistentFlags()
	pf.BoolVar(&a.JSON, "json", a.JSON, "Print machine-readable JSON on stdout (errors as JSON on stderr)")
	pf.BoolVarP(&a.Quiet, "quiet", "q", a.Quiet, "Print only the result, no status lines")
	pf.BoolVar(&a.NoInput, "no-input", a.NoInput, "Never prompt (also FIC_NO_INPUT=1 or CI); fail with the command to run instead")
	pf.BoolVarP(&a.Verbose, "verbose", "v", false, "Print debug details on stderr (tokens redacted)")
	pf.StringVar(&a.Color, "color", a.Color, "Use colors: auto|always|never")
	var noColor bool
	pf.BoolVar(&noColor, "no-color", false, "Same as --color=never")
	_ = pf.MarkHidden("no-color")
	root.Flags().Bool("version", false, "Print the version")

	root.AddGroup(
		&cobra.Group{ID: GroupStart, Title: "Get started:"},
		&cobra.Group{ID: GroupAPI, Title: "Work with Fatture in Cloud:"},
		&cobra.Group{ID: GroupMore, Title: "More:"},
	)
	root.SetHelpCommandGroupID(GroupMore)
	root.SetCompletionCommandGroupID(GroupMore)
	cobra.EnableCommandSorting = false

	authcmd.Register(root, a)
	apicmd.Register(root, a)
	searchcmd.Register(root, a)
	einvoicecmd.Register(root, a)
	skillcmd.Register(root, a)
	doctorcmd.Register(root, a)
	configcmd.Register(root, a)
	upgradecmd.Register(root, a)
	root.AddCommand(versionCmd(a), clearCacheCmd(a), update.Command(a))
	for _, t := range helpTopics() {
		root.AddCommand(t)
	}

	// Commands without a group go under "More".
	for _, c := range root.Commands() {
		if c.GroupID == "" && !c.Hidden && c.Name() != "help" && c.Name() != "completion" && c.Runnable() {
			c.GroupID = GroupMore
		}
	}
	root.InitDefaultCompletionCmd()
	requireSubcommand(root)
	return root
}

// requireSubcommand makes every group (a command with subcommands and no
// action of its own) print its help when called alone and fail with a usage
// error on an unknown subcommand: cobra would print the help and exit 0.
func requireSubcommand(c *cobra.Command) {
	for _, sub := range c.Commands() {
		if sub.HasSubCommands() && !sub.Runnable() {
			sub.Args = unknownSubcommand
			sub.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
			if sub.Annotations == nil {
				sub.Annotations = map[string]string{}
			}
			sub.Annotations[app.AnnotationNoMigrate] = "true"
			// Keep the usage of a group as it was: no "fic auth [flags]" line.
			sub.SetUsageTemplate(strings.Replace(sub.UsageTemplate(), "Usage:{{if .Runnable}}\n  {{.UseLine}}{{end}}", "Usage:", 1))
		}
		requireSubcommand(sub)
	}
}

func unknownSubcommand(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	path := cmd.CommandPath()
	hint := "Run: fic help " + strings.TrimPrefix(path, "fic ")
	if cmd.SuggestionsMinimumDistance <= 0 {
		cmd.SuggestionsMinimumDistance = 2
	}
	if s := cmd.SuggestionsFor(args[0]); len(s) > 0 {
		hint = "Did you mean: " + path + " " + s[0] + "?"
	}
	return app.UsageError(hint, "Unknown command %q for %s.", args[0], path)
}

func versionCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:     "version",
		Short:   "Print the version (--json for version, commit, os and arch)",
		Args:    cobra.NoArgs,
		GroupID: GroupMore,
		Example: "  fic version\n  fic version --json",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.JSON {
				return a.PrintJSON(map[string]string{
					"version": a.Version,
					"commit":  a.Commit,
					"os":      runtime.GOOS,
					"arch":    runtime.GOARCH,
				})
			}
			a.Printf("fic %s\n", a.Version)
			return nil
		},
	}
}

// clearCacheCmd keeps the 1.x `fic clear-cache` working.
func clearCacheCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:    "clear-cache",
		Short:  "Delete cached files",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir := a.Paths().CacheDir
			if err := removeAll(dir); err != nil {
				return app.Errorf(app.KindFailed, "", "Could not clear %s: %v", dir, err)
			}
			a.Success("Cache cleared (%s).", dir)
			return nil
		},
	}
}

func overview(ctx context.Context, a *app.App) error {
	_ = ctx
	w := a.Out
	if a.JSON {
		return a.PrintJSON(statusJSON(a))
	}
	fmt.Fprintf(w, "%s %s: CLI for Fatture in Cloud.\n\n", a.Bold("fic"), a.Version)
	fmt.Fprintf(w, "%s\n  %s\n\n", a.Bold("Status"), statusLine(a))
	fmt.Fprint(w, overviewText(a))
	return nil
}
