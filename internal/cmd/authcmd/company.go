package authcmd

import (
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/auth"
)

func companySetCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "set [COMPANY_ID]",
		Short: "Set the default company",
		Long: `Set the company every command uses when you do not pass --company-id.
Without an id, fic lists your companies and asks which one to use (in a
terminal); otherwise it lists them and tells you the command to run.

FIC_COMPANY_ID, when set, takes precedence over this default.`,
		Example: `  fic company set
  fic company set 1234567
  fic company list`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			st, err := a.Store()
			if err != nil {
				return err
			}
			var id int64
			var name string
			if len(args) == 1 {
				n, err := strconv.ParseInt(strings.TrimSpace(args[0]), 10, 64)
				if err != nil || n <= 0 {
					return app.UsageError("Run: fic company list (for the ids), then: fic company set COMPANY_ID", "%q is not a company id: use the number shown by fic company list.", args[0])
				}
				id = n
			} else {
				client, err := auth.NewClient(a)
				if err != nil {
					return err
				}
				companies, err := auth.FetchCompanies(ctx, client)
				if err != nil {
					return err
				}
				if len(companies) == 0 {
					return app.Errorf(app.KindNotFound, "Check that you signed in with the right account: fic auth status", "This account has no companies.")
				}
				current, _ := st.CompanyID()
				switch {
				case len(companies) == 1:
					id, name = companies[0].ID, companies[0].Name
				case a.Interactive():
					c, err := promptCompany(ctx, a, companies, current)
					if err != nil {
						return err
					}
					id, name = c.ID, c.Name
				default:
					if !a.JSON {
						a.Info("Your companies:")
						printCompanies(a, companies)
					}
					e := app.InputRequired("Run: fic company set COMPANY_ID", "Choose the company: pass its id.")
					e.Details = map[string]any{"companies": companyList(companies)}
					return e
				}
			}
			if err := st.SetConfig("company_id", id); err != nil {
				return app.ConfigError(err)
			}
			if a.JSON {
				return a.PrintJSON(map[string]any{"company_id": id, "name": nullable(name)})
			}
			if name != "" {
				a.Success("Default company: %s (ID %d).", name, id)
			} else {
				a.Success("Default company: %d.", id)
			}
			if v := a.Env("FIC_COMPANY_ID"); v != "" {
				a.Warn("FIC_COMPANY_ID=%s is set and takes precedence over this default until you unset it.", v)
			}
			return nil
		},
	}
}

func companyCurrentCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "current",
		Short: "Print the default company id",
		Long: `Print the id of the default company: FIC_COMPANY_ID when set, otherwise the
one chosen with fic company set. Exit code 1 when none is set (with --json
"company_id" is null and the exit code is 0).`,
		Example: `  fic company current
  fic company current --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := a.Store()
			if err != nil {
				return err
			}
			id, from, err := effectiveCompany(a, st)
			if err != nil {
				return err
			}
			if a.JSON {
				out := map[string]any{"company_id": nil, "source": nullable(from)}
				if id > 0 {
					out["company_id"] = id
				}
				return a.PrintJSON(out)
			}
			if id == 0 {
				return app.Errorf(app.KindFailed, "Run: fic company set", "No default company set.")
			}
			a.Printf("%d\n", id)
			if from == "env" {
				a.Info("(from FIC_COMPANY_ID)")
			}
			return nil
		},
	}
}

func companyListCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the companies you can access",
		Long: `List the companies you can work on, with the default one marked: those of
your account and, for an accountant, the companies it manages.
--json prints one flat list of the companies as Fatture in Cloud returns
them, without their access tokens, each with two extra fields: "is_default"
and "controlled_by" (the id of the accountant company that manages it, null
for the companies of your account).`,
		Example: `  fic company list
  fic company list --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := a.Store()
			if err != nil {
				return err
			}
			client, err := auth.NewClient(a)
			if err != nil {
				return err
			}
			companies, err := auth.FetchCompanies(cmd.Context(), client)
			if err != nil {
				return err
			}
			current, _, err := effectiveCompany(a, st)
			if err != nil {
				return err
			}
			if a.JSON {
				out := make([]map[string]any, 0, len(companies))
				for _, c := range companies {
					c.Raw["is_default"] = c.ID == current
					out = append(out, c.Raw)
				}
				return a.PrintJSON(out)
			}
			if len(companies) == 0 {
				a.Info("This account has no companies.")
				return nil
			}
			rows := make([][]string, 0, len(companies))
			for _, c := range companies {
				def := ""
				if c.ID == current {
					def = "yes"
				}
				vat, _ := c.Raw["vat_number"].(string)
				if vat == "" {
					vat, _ = c.Raw["tax_code"].(string)
				}
				typ, _ := c.Raw["type"].(string)
				rows = append(rows, []string{strconv.FormatInt(c.ID, 10), c.Name, vat, typ, def})
			}
			a.Table([]string{"id", "name", "vat number", "type", "default"}, rows, 0)
			if current == 0 {
				a.Hint("Choose the default one with: fic company set COMPANY_ID")
			}
			return nil
		},
	}
}
