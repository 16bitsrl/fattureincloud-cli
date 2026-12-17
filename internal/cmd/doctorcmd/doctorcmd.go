// Package doctorcmd implements `fic doctor`: checks of the installation,
// the sign-in and the connection, without changing anything.
package doctorcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/auth"
	"github.com/16bitsrl/fattureincloud-cli/internal/config"
	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
)

// Check statuses.
const (
	statusOK   = "ok"
	statusWarn = "warn"
	statusFail = "fail"
)

// Check is one line of the report.
type Check struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"message"`
	Hint    string `json:"hint"`
}

// Register adds the commands of this package to root.
func Register(root *cobra.Command, a *app.App) {
	root.AddCommand(&cobra.Command{
		Use:         "doctor",
		Annotations: map[string]string{app.AnnotationNoMigrate: "true"},
		Short:       "Check the installation, the sign-in and the connection",
		Long: `Check that fic can work: config files, stored sign-in, token expiry,
default company, connection to Fatture in Cloud and the computer clock.
It changes nothing (it does not even renew the sign-in).

Each check is ok, warn or fail, with the command that fixes it. Exit code 0
when nothing failed, 1 otherwise. --json prints
{"ok": bool, "checks": [{"name", "status", "message", "hint"}]} on stdout.

Checks: version, config_dir, config_file, auth_file, credential_store,
signed_in, token_expiry, refresh_token, company, api, clock. Checks that
depend on a failed one are left out.`,
		Example: `  fic doctor
  fic doctor --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			checks := run(cmd.Context(), a)
			failed := 0
			for _, c := range checks {
				if c.Status == statusFail {
					failed++
				}
			}
			if a.JSON {
				if err := a.PrintJSON(map[string]any{"ok": failed == 0, "checks": checks}); err != nil {
					return err
				}
			} else {
				printChecks(a, checks)
			}
			if failed > 0 {
				word := "check"
				if failed > 1 {
					word = "checks"
				}
				return &app.Error{Kind: app.KindFailed, Message: fmt.Sprintf("%d %s failed.", failed, word), Hint: "Run the commands shown above.", Reported: true}
			}
			return nil
		},
	})
}

func printChecks(a *app.App, checks []Check) {
	for _, c := range checks {
		var mark string
		switch {
		case a.OutTTY && c.Status == statusOK:
			mark = a.Green("✓")
		case a.OutTTY && c.Status == statusWarn:
			mark = "!"
		case a.OutTTY:
			mark = a.Red("✗")
		default:
			mark = c.Status
		}
		a.Printf("%s %s: %s\n", mark, c.Name, c.Message)
		if c.Hint != "" {
			a.Printf("    %s\n", c.Hint)
		}
	}
}

type doctor struct {
	a      *app.App
	checks []Check
}

func (d *doctor) add(name, status, hint, format string, args ...any) {
	d.checks = append(d.checks, Check{Name: name, Status: status, Message: fmt.Sprintf(format, args...), Hint: hint})
}

func run(ctx context.Context, a *app.App) []Check {
	d := &doctor{a: a}
	p := a.Paths()
	// The store opened for doctor reads nothing yet, but picks the folder:
	// a 1.x folder not moved yet is read where it is (Windows).
	st, storeErr := a.Store()
	if storeErr == nil {
		p = st.Paths()
	}
	d.add("version", statusOK, "", "fic %s (%s/%s)", a.Version, runtime.GOOS, runtime.GOARCH)

	// Folder and files, read directly: a damaged file must be reported, and
	// opening the store would refuse to start.
	filesOK := true
	if info, err := os.Stat(p.ConfigDir); errors.Is(err, fs.ErrNotExist) {
		d.add("config_dir", statusOK, "", "%s (not created yet)", p.ConfigDir)
	} else if err != nil {
		filesOK = false
		d.add("config_dir", statusFail, "Check its permissions, or set FIC_CONFIG_DIR.", "Cannot read %s: %v", p.ConfigDir, err)
	} else if !info.IsDir() {
		filesOK = false
		d.add("config_dir", statusFail, "Move it away, or set FIC_CONFIG_DIR.", "%s is not a folder.", p.ConfigDir)
	} else if _, err := os.ReadDir(p.ConfigDir); err != nil {
		filesOK = false
		d.add("config_dir", statusFail, "Check its permissions, or set FIC_CONFIG_DIR.", "Cannot read %s: %v", p.ConfigDir, err)
	} else {
		d.add("config_dir", statusOK, "", "%s", p.ConfigDir)
	}
	filesOK = d.checkFile("config_file", p.ConfigFile(), config.ConfigSchemaVersion) && filesOK
	filesOK = d.checkFile("auth_file", p.AuthFile(), config.AuthSchemaVersion) && filesOK
	if !filesOK {
		return d.checks
	}
	if storeErr != nil {
		e := app.AsError(storeErr)
		d.add("config_file", statusFail, e.Hint, "%s", e.Message)
		return d.checks
	}

	// Credentials.
	envToken := a.Env("FIC_TOKEN")
	md, err := st.Metadata()
	if err != nil {
		e := app.ConfigError(err)
		d.add("auth_file", statusFail, e.Hint, "%s", e.Message)
		return d.checks
	}
	var sess *config.Session
	switch {
	case md.CredentialStore == config.StoreKeyring && md.HasSignIn():
		// One keychain read: a missing entry is a signed-out session.
		s, err := st.Session()
		switch {
		case err != nil:
			cause := err
			if u := errors.Unwrap(err); u != nil {
				cause = u
			}
			d.add("credential_store", statusFail, "Unlock the keychain and try again, or sign in storing the tokens in a file: FIC_NO_KEYRING=1 fic auth login", "The system keychain is not available: %v", cause)
		case !s.SignedIn():
			d.add("credential_store", statusFail, "Run: fic auth login", "The system keychain has no sign-in for fic (auth.json says there should be one).")
		default:
			d.add("credential_store", statusOK, "", "Sign-in stored in the system keychain.")
			sess = s
		}
	case md.CredentialStore == config.StoreFile && md.HasSignIn():
		if fileMode(p.AuthFile())&0o077 != 0 && runtime.GOOS != "windows" {
			d.add("credential_store", statusWarn, "Run: chmod 600 "+p.AuthFile(), "Sign-in stored in %s, readable by other users.", p.AuthFile())
		} else {
			d.add("credential_store", statusOK, "", "Sign-in stored in %s (readable only by you).", p.AuthFile())
		}
		sess = md
	default:
		if a.EnvBool("FIC_NO_KEYRING") {
			d.add("credential_store", statusOK, "", "FIC_NO_KEYRING is set: the sign-in goes in %s.", p.AuthFile())
		} else {
			d.add("credential_store", statusOK, "", "The sign-in will be stored in the system keychain.")
		}
	}

	token := envToken
	// Why the sign-in is not checked against the API ("" when it is).
	unchecked := "no working sign-in"
	switch {
	case envToken != "":
		d.add("signed_in", statusOK, "", "Using the token in FIC_TOKEN.")
	case sess.SignedIn():
		who := sess.UserEmail
		if who == "" {
			who = sess.UserName
		}
		if who != "" {
			d.add("signed_in", statusOK, "", "Signed in as %s.", app.Sanitize(who))
		} else {
			d.add("signed_in", statusOK, "", "Signed in.")
		}
		token = sess.AccessToken
	default:
		e := app.NotSignedInFor(md)
		d.add("signed_in", statusFail, e.Hint, "%s", e.Message)
	}

	if envToken == "" && sess.SignedIn() {
		hasRefresh := sess.RefreshToken != "" && sess.ClientID != ""
		if sess.ExpiresAt == 0 {
			d.add("token_expiry", statusOK, "", "Expiry unknown (checked by Fatture in Cloud).")
		} else {
			left := time.Unix(sess.ExpiresAt, 0).Sub(a.Now())
			switch {
			case left > 0:
				d.add("token_expiry", statusOK, "", "Expires in %s.", rough(left))
			case hasRefresh:
				// Doctor changes nothing: the expired token is not sent (it
				// would only be refused) and not renewed here.
				d.add("token_expiry", statusWarn, "Renew it now with: fic auth refresh", "Expired %s ago: it is renewed automatically on the next command.", rough(-left))
				token = ""
				unchecked = "the sign-in is renewed on the next command"
			default:
				d.add("token_expiry", statusFail, "Run: fic auth login", "Expired %s ago.", rough(-left))
			}
		}
		if hasRefresh {
			d.add("refresh_token", statusOK, "", "Renewed automatically before it expires.")
		} else {
			d.add("refresh_token", statusWarn, "Sign in with the browser to renew it automatically: fic auth login", "Cannot be renewed: sign in again when it expires.")
		}
	}

	// Company and API.
	companyID, companyFrom, companyErr := company(a, st)
	if companyErr != nil {
		d.add("company", statusFail, "Set FIC_COMPANY_ID to a company id, or unset it.", "%s", companyErr.Error())
	}

	client := auth.NewClientWith(a, nil)
	client.MaxAttempts = 1
	client.Timeout = 15 * time.Second
	var resp *ficapi.Response
	if token != "" {
		client.Tokens = auth.PlainToken(token)
	}
	resp, err = client.Do(ctx, &ficapi.Request{Method: http.MethodGet, Path: "/user/info", NoAuth: token == ""})
	switch {
	case err != nil:
		e := app.AsError(err)
		d.add("api", statusFail, e.Hint, "%s", e.Message)
	case token != "" && resp.Status == http.StatusUnauthorized:
		hint := "Run: fic auth login"
		if envToken != "" {
			hint = "Set a valid token in FIC_TOKEN, or unset it and run: fic auth login"
		}
		d.add("api", statusFail, hint, "Fatture in Cloud is reachable but refused the sign-in.")
	case token != "" && !resp.OK():
		d.add("api", statusWarn, "", "Fatture in Cloud is reachable but answered HTTP %d.", resp.Status)
	default:
		d.add("api", statusOK, "", "%s is reachable.", hostOf(a.APIBase()))
	}

	if companyErr == nil {
		switch {
		case companyID == 0:
			d.add("company", statusWarn, "Run: fic company set (or pass --company-id to each command)", "No default company set.")
		case token == "" || err != nil || (resp != nil && !resp.OK()):
			d.add("company", statusOK, "", "Default company %d%s (not checked: %s).", companyID, fromText(companyFrom), unchecked)
		default:
			companies, cerr := auth.FetchCompanies(ctx, client)
			found := ""
			for _, c := range companies {
				if c.ID == companyID {
					found = c.Name
				}
			}
			switch {
			case cerr != nil:
				d.add("company", statusWarn, "", "Default company %d%s (could not list your companies: %s).", companyID, fromText(companyFrom), app.AsError(cerr).Message)
			case found == "":
				d.add("company", statusFail, "Run: fic company list, then: fic company set COMPANY_ID", "Default company %d%s is not one of your companies.", companyID, fromText(companyFrom))
			default:
				d.add("company", statusOK, "", "Default company: %s (ID %d)%s.", found, companyID, fromText(companyFrom))
			}
		}
	}

	if err == nil && resp != nil {
		if date, perr := http.ParseTime(resp.Header.Get("Date")); perr == nil {
			skew := a.Now().Sub(date)
			if skew < 0 {
				skew = -skew
			}
			if skew > 5*time.Minute {
				d.add("clock", statusWarn, "Set the date and time of this computer automatically.", "The computer clock differs from Fatture in Cloud by %s: sign-in expiry may be wrong.", rough(skew))
			} else {
				d.add("clock", statusOK, "", "The computer clock is right.")
			}
		}
	}
	return d.checks
}

// checkFile parses a JSON file. A missing file is fine.
func (d *doctor) checkFile(name, path string, maxSchema int) bool {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		d.add(name, statusOK, "", "%s (not created yet)", path)
		return true
	}
	if err != nil {
		d.add(name, statusFail, "Check its permissions.", "Cannot read %s: %v", path, err)
		return false
	}
	obj := map[string]json.RawMessage{}
	if len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &obj); err != nil {
			d.add(name, statusFail, "Fix the file, or move it aside with: fic config reset", "%s is not valid JSON: %v", path, err)
			return false
		}
	}
	var v int
	_ = json.Unmarshal(obj["schema_version"], &v)
	if v > maxSchema {
		d.add(name, statusWarn, "Run: fic upgrade", "%s was written by a newer fic: this version cannot change it.", path)
		return true
	}
	d.add(name, statusOK, "", "%s", path)
	return true
}

func company(a *app.App, st *config.Store) (int64, string, error) {
	if v := a.Env("FIC_COMPANY_ID"); v != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || n <= 0 {
			return 0, "", fmt.Errorf("FIC_COMPANY_ID is not a valid company id: %q", v)
		}
		return n, "env", nil
	}
	id, err := st.CompanyID()
	if err != nil {
		return 0, "", err
	}
	return id, "config", nil
}

func fromText(from string) string {
	if from == "env" {
		return " from FIC_COMPANY_ID"
	}
	return ""
}

func fileMode(path string) fs.FileMode {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Mode().Perm()
}

func hostOf(base string) string {
	base = strings.TrimPrefix(strings.TrimPrefix(base, "https://"), "http://")
	host, _, _ := strings.Cut(base, "/")
	return host
}

func rough(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d seconds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()))
	default:
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	}
}
