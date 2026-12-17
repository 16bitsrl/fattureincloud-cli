package authcmd

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/auth"
	"github.com/16bitsrl/fattureincloud-cli/internal/config"
)

func statusCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:         "status",
		Annotations: map[string]string{app.AnnotationNoMigrate: "true"},
		Short:       "Show who is signed in, the permissions and the default company",
		Long: `Show who is signed in, the granted permissions, when the sign-in expires
and the default company. It reads only local data (and the system keychain).

Exit code 3 when not signed in. With --json it always exits 0: check
"authenticated". "scopes" is null when the permissions are unknown (a sign-in
made with an access token), "token_from" says where the token comes from:
FIC_TOKEN, keyring or file. With FIC_TOKEN the stored sign-in is ignored:
user, permissions, expiry and "credential_store" are null.`,
		Example: `  fic auth status
  fic auth status --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := a.Store()
			if err != nil {
				return err
			}
			lc, err := auth.ResolveLocal(a, st, true)
			if err != nil {
				return err
			}
			sess, companyID, companyFrom := lc.Session, lc.CompanyID, lc.CompanyFrom
			envToken := lc.TokenFrom == "FIC_TOKEN"
			out := map[string]any{
				"authenticated":     lc.TokenFrom != "",
				"user_name":         nil,
				"user_email":        nil,
				"has_refresh_token": false,
				"scopes":            nil,
				"company_id":        nil,
				"company_from":      nullable(companyFrom),
				"config_dir":        st.Paths().ConfigDir,
				"credential_store":  nil,
				"expires_at":        nil,
				"token_from":        nil,
			}
			if companyID > 0 {
				out["company_id"] = companyID
			}
			if sess.SignedIn() {
				out["user_name"] = nullable(sess.UserName)
				out["user_email"] = nullable(sess.UserEmail)
				out["has_refresh_token"] = sess.RefreshToken != ""
				if sess.Scopes != nil {
					out["scopes"] = sess.Scopes
				}
				out["credential_store"] = sess.CredentialStore
				if sess.ExpiresAt > 0 {
					out["expires_at"] = time.Unix(sess.ExpiresAt, 0).UTC().Format(time.RFC3339)
				}
			}
			out["token_from"] = nullable(lc.TokenFrom)
			if a.JSON {
				return a.PrintJSON(out)
			}
			if !envToken && !sess.SignedIn() {
				return app.NotSignedInFor(sess)
			}
			printStatus(a, st, sess, envToken, companyID, companyFrom)
			return nil
		},
	}
}

func printStatus(a *app.App, st *config.Store, sess *config.Session, envToken bool, companyID int64, companyFrom string) {
	rows := [][2]string{}
	add := func(k, v string) { rows = append(rows, [2]string{k, v}) }
	if envToken {
		a.Printf("%s with the token in FIC_TOKEN\n", a.Green("Signed in"))
	} else {
		who := sess.UserEmail
		if sess.UserName != "" && sess.UserEmail != "" {
			who = sess.UserName + " (" + sess.UserEmail + ")"
		} else if sess.UserName != "" {
			who = sess.UserName
		}
		if who == "" {
			a.Printf("%s\n", a.Green("Signed in"))
		} else {
			a.Printf("%s as %s\n", a.Green("Signed in"), app.Sanitize(who))
		}
	}
	a.Println()
	switch companyFrom {
	case "env":
		add("Company", fmt.Sprintf("%d (from FIC_COMPANY_ID)", companyID))
	case "config":
		add("Company", fmt.Sprintf("%d", companyID))
	default:
		add("Company", "not set (choose one with: fic company set)")
	}
	if !envToken {
		switch {
		case sess.Scopes == nil:
			add("Permissions", "unknown (those of the token)")
		case len(sess.Scopes) == 0:
			add("Permissions", "none")
		default:
			add("Permissions", describeScopes(sess.Scopes))
		}
		if sess.ExpiresAt > 0 {
			exp := time.Unix(sess.ExpiresAt, 0)
			left := exp.Sub(a.Now())
			when := exp.Local().Format("2006-01-02 15:04")
			if left <= 0 {
				when += " (expired)"
			} else {
				when += " (in " + roughDuration(left) + ")"
			}
			add("Expires", when)
		} else {
			add("Expires", "unknown")
		}
		if sess.RefreshToken != "" {
			add("Renewal", "automatic")
		} else {
			add("Renewal", "not possible: sign in again when it expires")
		}
		if sess.CredentialStore == config.StoreFile {
			add("Stored in", st.Paths().AuthFile())
		} else {
			add("Stored in", "system keychain")
		}
	}
	add("Config", st.Paths().ConfigDir)
	for _, r := range rows {
		a.Printf("  %-12s %s\n", r[0]+":", r[1])
	}
}

func roughDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "less than a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()))
	default:
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	}
}

func refreshCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "refresh",
		Short: "Renew the sign-in now",
		Long: `Renew the access token now. fic already renews it by itself before it
expires: use this only to check that renewal works.`,
		Example: `  fic auth refresh
  fic auth refresh --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a.Status("Renewing the sign-in...")
			sess, err := auth.RefreshNow(cmd.Context(), a)
			if err != nil {
				return err
			}
			var exp any
			if sess.ExpiresAt > 0 {
				exp = time.Unix(sess.ExpiresAt, 0).UTC().Format(time.RFC3339)
			}
			if a.JSON {
				return a.PrintJSON(map[string]any{"refreshed": true, "expires_at": exp})
			}
			if sess.ExpiresAt > 0 {
				a.Success("Sign-in renewed: valid until %s.", time.Unix(sess.ExpiresAt, 0).Local().Format("2006-01-02 15:04"))
			} else {
				a.Success("Sign-in renewed.")
			}
			return nil
		},
	}
}

func logoutCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Sign out and forget the stored sign-in",
		Long: `Remove the sign-in from the system keychain and from the config folder.
The default company and the other settings are kept.

With FIC_NO_KEYRING set, a sign-in kept in the system keychain is left
alone and the command exits 3: unset FIC_NO_KEYRING to sign out.`,
		Example: `  fic auth logout`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := a.Store()
			if err != nil {
				return err
			}
			lock, err := st.LockAuth()
			if err != nil {
				return app.ConfigError(err)
			}
			defer lock.Unlock()
			md, err := st.Metadata()
			if err != nil {
				return app.ConfigError(err)
			}
			// With FIC_NO_KEYRING the keychain is not touched: removing
			// auth.json would leave its tokens there with no record of them.
			if md.CredentialStore == config.StoreKeyring && a.EnvBool("FIC_NO_KEYRING") {
				return app.NotSignedInFor(md)
			}
			was := md.HasSignIn()
			if err := st.ClearSession(); err != nil {
				return app.ConfigError(err)
			}
			envToken := a.Env("FIC_TOKEN") != ""
			if a.JSON {
				return a.PrintJSON(map[string]any{
					"signed_out":       was,
					"user_email":       nullable(md.UserEmail),
					"fic_token_is_set": envToken,
				})
			}
			if was {
				who := md.UserEmail
				if who == "" {
					who = md.UserName
				}
				if who != "" {
					a.Success("Signed out (%s).", app.Sanitize(who))
				} else {
					a.Success("Signed out.")
				}
			} else {
				a.Info("Not signed in: nothing to do.")
			}
			if envToken {
				a.Warn("FIC_TOKEN is still set: commands keep using it until you unset it.")
			}
			return nil
		},
	}
}

// describeScopes summarizes the two common sets and lists the others.
func describeScopes(scopes []string) string {
	same := func(want []string) bool {
		if len(want) != len(scopes) {
			return false
		}
		have := map[string]bool{}
		for _, s := range scopes {
			have[s] = true
		}
		for _, w := range want {
			if !have[w] {
				return false
			}
		}
		return true
	}
	switch {
	case same(auth.ReadOnlyScopes()):
		return "read-only on everything (add more with: fic auth grant SCOPE)"
	case same(auth.FullScopes()):
		return "full access to everything"
	}
	return strings.Join(scopes, " ")
}
