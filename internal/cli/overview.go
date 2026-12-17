package cli

import (
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/auth"
)

// statusJSON is the bare `fic --json` answer, from local data only.
func statusJSON(a *app.App) map[string]any {
	out := map[string]any{
		"version":    a.Version,
		"signed_in":  false,
		"user_name":  nil,
		"user_email": nil,
		"company_id": nil,
		"token_from": nil,
		"config_dir": a.Paths().ConfigDir,
		"next_step":  "fic auth login",
	}
	if a.Env("FIC_TOKEN") != "" {
		out["signed_in"] = true
		out["token_from"] = "FIC_TOKEN"
	}
	st, err := a.Store()
	if err != nil {
		out["config_error"] = app.AsError(err).Message
		return out
	}
	// Local data only: auth.json, never the keychain.
	lc, err := auth.ResolveLocal(a, st, false)
	if err != nil {
		out["config_error"] = app.AsError(err).Message
	}
	if lc.TokenFrom != "" {
		out["signed_in"] = true
		out["token_from"] = lc.TokenFrom
		out["user_name"] = nullable(lc.Session.UserName)
		out["user_email"] = nullable(lc.Session.UserEmail)
	}
	if lc.CompanyID > 0 {
		out["company_id"] = lc.CompanyID
	}
	switch {
	case out["signed_in"] == false:
		out["next_step"] = "fic auth login"
	case out["company_id"] == nil:
		out["next_step"] = "fic company set"
	default:
		out["next_step"] = nil
	}
	return out
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func statusLine(a *app.App) string {
	s := statusJSON(a)
	if msg, ok := s["config_error"].(string); ok {
		return "Cannot read the config: " + msg
	}
	if s["signed_in"] != true {
		return "Not signed in yet. Start with: fic auth login"
	}
	who := "with the token in FIC_TOKEN"
	if s["token_from"] != "FIC_TOKEN" {
		name, _ := s["user_name"].(string)
		email, _ := s["user_email"].(string)
		switch {
		case name != "" && email != "":
			who = "as " + name + " (" + email + ")"
		case email != "":
			who = "as " + email
		default:
			who = ""
		}
	}
	company := "no default company: run fic company set"
	if id, ok := s["company_id"].(int64); ok {
		company = "default company " + itoa(id)
	}
	return strings.TrimSpace(a.Green("●")+" Signed in "+who) + ", " + company
}

func itoa(n int64) string {
	b := []byte{}
	if n == 0 {
		return "0"
	}
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func overviewText(a *app.App) string {
	d := a.Dim
	return a.Bold("Get started") + `
  fic auth login               Sign in (read-only; add permissions later)
  fic auth grant SCOPE         Add a permission when a command asks for it
  fic company set [ID]         Choose the default company
  fic auth status --json       Sign-in, permissions and default company

` + a.Bold("Work with Fatture in Cloud") + `
  fic api list                 Every API command with its HTTP method and path
  fic api list-issued-documents --type invoice --sort -date
  fic api get-client --client-id 42
  fic clients search "Rossi"   Find clients by name, VAT number or tax code
  fic einvoice import FOLDER --dry-run
                               Recreate e-invoices from XML files

` + a.Bold("Learn more") + `
  fic skill                    Full usage guide: filters, pagination, workflows
  fic skill install            Install the guide as a skill for your AI agent
  fic doctor                   Check sign-in, permissions and connection
  fic upgrade                  Install the latest version
  ` + d("Run `fic help <command>` for flags and examples; add --json for machine output.") + `
`
}

func helpTopics() []*cobra.Command {
	return []*cobra.Command{
		{
			Use:   "exit-codes",
			Short: "Exit codes and what to do next",
			Long: `Exit codes are stable: scripts and agents can rely on them.

  0    done
  1    failed: the API refused, network error, not found, confirmation declined
  2    usage: unknown command or flag, invalid value, or input needed without
       a terminal (the error names the flag to add, e.g. --yes)
  3    not signed in, sign-in expired, or a permission is missing
       (run the command in the hint: fic auth login / fic auth grant SCOPE)
  4    the outcome is unknown (connection lost during a write, HTTP 408 or
       5xx to a write, or an unreadable answer to an import): check in
       Fatture in Cloud before running it again
  5    partial: a batch where some items failed (report on stdout)
  130  interrupted (Ctrl-C)
  143  terminated (SIGTERM)

With --json, errors are one JSON object on stderr:
  {"error": {"kind": "missing_scope", "message": "...", "hint": "...", "status": 403}}`,
		},
		{
			Use:   "environment",
			Short: "Environment variables fic reads",
			Long: `Settings are applied in this order: flag > environment > config file > default.

  FIC_TOKEN            Access token to use instead of the stored sign-in (CI)
  FIC_COMPANY_ID       Default company, instead of the one in config.json
  FIC_CONFIG_DIR       Config folder (default ~/.config/fattureincloud-cli,
                       %AppData%\fattureincloud-cli on Windows)
  FIC_STATE_DIR        State folder (default ~/.local/state/fattureincloud-cli)
  FIC_CACHE_DIR        Cache folder (default ~/.cache/fattureincloud-cli)
  FIC_NO_KEYRING       Store the sign-in in auth.json (0600) instead of the
                       system keychain
  FIC_NO_INPUT         Never prompt, like --no-input
  FIC_NO_BROWSER       Print sign-in links without opening the browser
  FIC_NO_UPDATE_CHECK  Never check for a newer version
  FIC_CLIENT_ID        Use another OAuth app for sign-in
  FIC_CLIENT_SECRET    Secret of that OAuth app
  FIC_DEBUG            Print debug details, like --verbose
  NO_COLOR, FORCE_COLOR, CI, HTTPS_PROXY, NO_PROXY, BROWSER are honored too.`,
		},
	}
}

func removeAll(dir string) error {
	if dir == "" {
		return nil
	}
	return os.RemoveAll(dir)
}
