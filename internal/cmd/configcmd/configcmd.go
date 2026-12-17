// Package configcmd implements `fic config`: read and change the settings
// in config.json, show the folders, reset the configuration.
package configcmd

import (
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/config"
)

// Sources of a value, in --json output.
const (
	sourceEnv     = "env"
	sourceConfig  = "config"
	sourceDefault = "default"
)

// overrides are the environment variables that take precedence over a key,
// and the built-in defaults.
var overrides = map[string]struct {
	env      string
	envValue func(v string) string // value the variable stands for
	def      string
}{
	"company_id": {env: "FIC_COMPANY_ID", envValue: strings.TrimSpace},
	"updates": {env: "FIC_NO_UPDATE_CHECK", def: "notify", envValue: func(v string) string {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "", "0", "false", "no":
			return ""
		}
		return "off"
	}},
}

type value struct {
	Key    string `json:"key"`
	Value  any    `json:"value"`
	Source string `json:"source"`
	// Env names the variable when Source is "env".
	Env string `json:"env,omitempty"`
}

// Register adds the commands of this package to root.
func Register(root *cobra.Command, a *app.App) {
	cmd := &cobra.Command{
		Use:     "config",
		Short:   "Show and change settings",
		GroupID: "more",
		Long: `Show and change the settings in config.json.

Settings:
` + settingsHelp() + `
A value is taken from, in order: the environment variable (FIC_COMPANY_ID,
FIC_NO_UPDATE_CHECK), config.json, the default. "fic config get" says which.`,
		Args: cobra.NoArgs,
		Example: `  fic config list
  fic config get company_id
  fic config set updates off
  fic config unset company_id
  fic config path`,
	}
	cmd.AddCommand(getCmd(a), setCmd(a), unsetCmd(a), listCmd(a), pathCmd(a), resetCmd(a))
	root.AddCommand(cmd)
}

func settingsHelp() string {
	var b strings.Builder
	for _, s := range config.Settings {
		b.WriteString("  " + s.Key)
		if len(s.Values) > 0 {
			b.WriteString(" (" + strings.Join(s.Values, "|") + ")")
		}
		b.WriteString("\n      " + s.Description + "\n")
	}
	return b.String()
}

func keyNames() string {
	names := make([]string, 0, len(config.Settings))
	for _, s := range config.Settings {
		names = append(names, s.Key)
	}
	return strings.Join(names, ", ")
}

func lookup(key string) (config.Setting, error) {
	s, ok := config.LookupSetting(key)
	if !ok {
		e := app.UsageError("Valid keys: "+keyNames()+". Run: fic config list", "Unknown setting %q.", key)
		return s, e
	}
	return s, nil
}

// resolve returns the effective value of a key and where it comes from.
func resolve(a *app.App, st *config.Store, key string) (value, error) {
	v := value{Key: key, Source: sourceDefault}
	o := overrides[key]
	if o.env != "" {
		if raw := a.Env(o.env); raw != "" {
			if ev := o.envValue(raw); ev != "" {
				v.Value, v.Source, v.Env = typed(key, ev), sourceEnv, o.env
				return v, nil
			}
		}
	}
	cfg, err := st.Config()
	if err != nil {
		return v, app.ConfigError(err)
	}
	if raw, ok := cfg[key]; ok && string(raw) != "null" {
		s, err := st.ConfigString(key)
		if err != nil {
			return v, app.ConfigError(err)
		}
		v.Value, v.Source = typed(key, s), sourceConfig
		return v, nil
	}
	if o.def != "" {
		v.Value = o.def
	}
	return v, nil
}

// typed returns numbers for numeric keys so JSON output keeps their type.
func typed(key, s string) any {
	if key == "company_id" {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n
		}
	}
	return s
}

func display(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case int64:
		return strconv.FormatInt(x, 10)
	case string:
		return x
	}
	return ""
}

func getCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "get KEY",
		Short: "Print the value of a setting and where it comes from",
		Long: `Print the value of a setting on stdout. Where it comes from (environment
variable, config file or default) is shown on stderr, or in "source" with
--json. Exit code 1 when the setting has no value.`,
		Example: `  fic config get company_id
  fic config get updates --json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := lookup(args[0]); err != nil {
				return err
			}
			st, err := a.Store()
			if err != nil {
				return err
			}
			v, err := resolve(a, st, args[0])
			if err != nil {
				return err
			}
			if a.JSON {
				return a.PrintJSON(v)
			}
			if v.Value == nil {
				return app.Errorf(app.KindFailed, "Set it with: fic config set "+v.Key+" VALUE", "%s is not set.", v.Key)
			}
			a.Println(display(v.Value))
			switch v.Source {
			case sourceEnv:
				a.Info("(from %s)", v.Env)
			case sourceDefault:
				a.Info("(default)")
			}
			return nil
		},
	}
}

func setCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "set KEY VALUE",
		Short: "Change a setting",
		Example: `  fic config set company_id 1234567
  fic config set updates off`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := lookup(args[0])
			if err != nil {
				return err
			}
			raw := strings.TrimSpace(args[1])
			var stored any = raw
			switch {
			case len(s.Values) > 0:
				ok := false
				for _, allowed := range s.Values {
					ok = ok || allowed == raw
				}
				if !ok {
					return app.UsageError("Valid values: "+strings.Join(s.Values, "|"), "%q is not a valid value for %s.", raw, s.Key)
				}
			case s.Validate != nil:
				if stored, err = s.Validate(raw); err != nil {
					return app.UsageError("Run: fic config set "+s.Key+" VALUE", "%s.", upperFirst(err.Error()))
				}
			}
			st, err := a.Store()
			if err != nil {
				return err
			}
			if err := st.SetConfig(s.Key, stored); err != nil {
				return app.ConfigError(err)
			}
			if a.JSON {
				return a.PrintJSON(value{Key: s.Key, Value: stored, Source: sourceConfig})
			}
			a.Success("%s set to %s.", s.Key, raw)
			if o := overrides[s.Key]; o.env != "" && a.Env(o.env) != "" && o.envValue(a.Env(o.env)) != "" {
				a.Warn("%s is set and takes precedence over this setting until you unset it.", o.env)
			}
			return nil
		},
	}
}

func unsetCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:     "unset KEY",
		Short:   "Remove a setting (back to the default)",
		Example: `  fic config unset company_id`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := lookup(args[0])
			if err != nil {
				return err
			}
			st, err := a.Store()
			if err != nil {
				return err
			}
			if err := st.SetConfig(s.Key, nil); err != nil {
				return app.ConfigError(err)
			}
			if a.JSON {
				v, err := resolve(a, st, s.Key)
				if err != nil {
					return err
				}
				return a.PrintJSON(v)
			}
			a.Success("%s removed.", s.Key)
			return nil
		},
	}
}

func listCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List every setting with its value and source",
		Example: `  fic config list
  fic config list --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := a.Store()
			if err != nil {
				return err
			}
			type item struct {
				value
				Description   string   `json:"description"`
				AllowedValues []string `json:"allowed_values"`
			}
			var items []item
			var rows [][]string
			for _, s := range config.Settings {
				v, err := resolve(a, st, s.Key)
				if err != nil {
					return err
				}
				allowed := s.Values
				if allowed == nil {
					allowed = []string{}
				}
				items = append(items, item{value: v, Description: s.Description, AllowedValues: allowed})
				src := v.Source
				if v.Source == sourceEnv {
					src = v.Env
				}
				if v.Value == nil {
					src = "not set"
				}
				rows = append(rows, []string{s.Key, display(v.Value), src})
			}
			if a.JSON {
				return a.PrintJSON(items)
			}
			a.Table([]string{"key", "value", "source"}, rows)
			return nil
		},
	}
}

func pathCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "path",
		Short: "Print the config folder (--json for every folder and file)",
		Example: `  fic config path
  fic config path --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p := a.Paths()
			if a.JSON {
				return a.PrintJSON(map[string]string{
					"config_dir":  p.ConfigDir,
					"config_file": p.ConfigFile(),
					"auth_file":   p.AuthFile(),
					"state_dir":   p.StateDir,
					"cache_dir":   p.CacheDir,
				})
			}
			a.Println(p.ConfigDir)
			return nil
		},
	}
}

func resetCmd(a *app.App) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "reset",
		Short: "Start over: move config.json and auth.json aside and sign out",
		Long: `Move config.json and auth.json aside (renamed to *.broken-TIMESTAMP, so
nothing is lost) and remove the sign-in from the system keychain. Use it
when a file is damaged or to start from scratch; then run fic auth login.

Exit code 1 when the sign-in could not be removed from the keychain (e.g.
locked): nothing is moved; unlock it and run the command again. A keychain
entry another folder's sign-in uses is left alone. With --json an error
after some files were moved lists them in "moved".`,
		Example: `  fic config reset
  fic config reset --yes`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.Confirm(cmd.Context(), "Move config.json and auth.json aside and sign out?", yes, "fic config reset --yes"); err != nil {
				return err
			}
			// Not through a.Store(): reset must work when the files do not parse.
			moved, err := config.Reset(a.Paths(), a.Keyring, a.Now(), a.EnvBool("FIC_NO_KEYRING"))
			if err != nil {
				e := app.ConfigError(err)
				if len(moved) > 0 {
					e.Details = map[string]any{"moved": moved}
					if !a.JSON {
						for _, m := range moved {
							a.Info("Moved aside: %s", m)
						}
					}
				}
				return e
			}
			if a.JSON {
				if moved == nil {
					moved = []string{}
				}
				return a.PrintJSON(map[string]any{"moved": moved})
			}
			for _, m := range moved {
				a.Info("Moved aside: %s", m)
			}
			a.Success("Configuration reset.")
			a.Hint("Sign in again with: fic auth login")
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Do not ask for confirmation")
	return cmd
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
