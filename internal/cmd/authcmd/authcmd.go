// Package authcmd implements `fic auth` (login, grant, status, refresh,
// logout) and `fic company` (set, current, list).
package authcmd

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/auth"
	"github.com/16bitsrl/fattureincloud-cli/internal/config"
)

// groupStart is the help group of the commands people run first.
const groupStart = "start"

// Register adds the commands of this package to root.
func Register(root *cobra.Command, a *app.App) {
	authCmd := &cobra.Command{
		Use:     "auth",
		Short:   "Sign in, add permissions, check or end the sign-in",
		GroupID: groupStart,
		Args:    cobra.NoArgs,
		Example: `  fic auth login
  fic auth grant issued_documents.invoices:a
  fic auth status --json
  fic auth logout`,
	}
	authCmd.AddCommand(loginCmd(a), grantCmd(a), statusCmd(a), refreshCmd(a), logoutCmd(a))

	companyCmd := &cobra.Command{
		Use:     "company",
		Short:   "Choose the default company for every command",
		GroupID: groupStart,
		Args:    cobra.NoArgs,
		Example: `  fic company list
  fic company set 1234567
  fic company current`,
	}
	companyCmd.AddCommand(companySetCmd(a), companyCurrentCmd(a), companyListCmd(a))

	root.AddCommand(authCmd, companyCmd)
}

// parseScopes validates scopes given repeated and/or comma separated.
func parseScopes(values []string) ([]string, error) {
	var scopes, unknown []string
	seen := map[string]bool{}
	for _, v := range values {
		for _, s := range strings.Split(v, ",") {
			s = strings.TrimSpace(s)
			if s == "" || seen[s] {
				continue
			}
			seen[s] = true
			if !auth.IsKnownScope(s) {
				unknown = append(unknown, s)
				continue
			}
			scopes = append(scopes, s)
		}
	}
	if len(unknown) > 0 {
		word := "permission"
		if len(unknown) > 1 {
			word = "permissions"
		}
		e := app.UsageError(
			"Valid permissions (:r read, :a full access): "+strings.Join(auth.AllScopes(), " "),
			"Unknown %s: %s.", word, strings.Join(unknown, ", "))
		e.Details = map[string]any{"unknown_scopes": unknown, "valid_scopes": auth.AllScopes()}
		return nil, e
	}
	return scopes, nil
}

// fixCommand rebuilds the command line from the flags that were set, leaving
// out secrets, for hints such as "FIC_NO_KEYRING=1 fic auth login --full".
func fixCommand(cmd *cobra.Command, args []string) string {
	parts := []string{"fic", strings.TrimPrefix(cmd.CommandPath(), "fic ")}
	parts = append(parts, args...)
	cmd.Flags().Visit(func(f *pflag.Flag) {
		switch f.Name {
		case "token", "client-secret", "json", "quiet", "verbose", "no-input", "color", "no-color":
			return
		}
		if f.Value.Type() == "bool" {
			parts = append(parts, "--"+f.Name)
			return
		}
		if sv, ok := f.Value.(pflag.SliceValue); ok {
			for _, v := range sv.GetSlice() {
				parts = append(parts, "--"+f.Name, v)
			}
			return
		}
		parts = append(parts, "--"+f.Name, f.Value.String())
	})
	return strings.Join(parts, " ")
}

// effectiveCompany returns the default company and where it comes from
// ("env" for FIC_COMPANY_ID, "config", or "" when unset).
func effectiveCompany(a *app.App, st *config.Store) (int64, string, error) {
	if v := a.Env("FIC_COMPANY_ID"); v != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || n <= 0 {
			return 0, "", app.UsageError("Set FIC_COMPANY_ID to a company id, or unset it.", "FIC_COMPANY_ID is not a valid company id: %q", v)
		}
		return n, "env", nil
	}
	id, err := st.CompanyID()
	if err != nil {
		return 0, "", app.ConfigError(err)
	}
	if id > 0 {
		return id, "config", nil
	}
	return 0, "", nil
}

// promptCompany asks the person to pick a company by number.
func promptCompany(ctx context.Context, a *app.App, companies []auth.Company, current int64) (auth.Company, error) {
	fmt.Fprintln(a.Err, "Your companies:")
	for i, c := range companies {
		mark := ""
		if c.ID == current {
			mark = " (current default)"
		}
		fmt.Fprintf(a.Err, "  %d) %s (ID %d)%s\n", i+1, c.Name, c.ID, mark)
	}
	for range 3 {
		answer, err := a.Prompt(ctx, fmt.Sprintf("Choose the default company [1-%d]: ", len(companies)))
		if err != nil {
			return auth.Company{}, err
		}
		answer = strings.TrimSpace(answer)
		if n, err := strconv.Atoi(answer); err == nil && n >= 1 && n <= len(companies) {
			return companies[n-1], nil
		}
		// Accept the company id as well.
		if id, err := strconv.ParseInt(answer, 10, 64); err == nil {
			for _, c := range companies {
				if c.ID == id {
					return c, nil
				}
			}
		}
		fmt.Fprintf(a.Err, "Type a number from 1 to %d.\n", len(companies))
	}
	return auth.Company{}, app.UsageError("Run: fic company set COMPANY_ID", "No company chosen.")
}

// companyList is the short {id, name} list used in hints and JSON results.
func companyList(companies []auth.Company) []map[string]any {
	out := make([]map[string]any, 0, len(companies))
	for _, c := range companies {
		out = append(out, map[string]any{"id": c.ID, "name": c.Name})
	}
	return out
}

func printCompanies(a *app.App, companies []auth.Company) {
	for _, c := range companies {
		fmt.Fprintf(a.Err, "  %d  %s\n", c.ID, c.Name)
	}
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
