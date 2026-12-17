// Package searchcmd implements `fic clients search`, `fic suppliers search`
// and `fic products search`: plain-text search without the Fatture in
// Cloud query syntax.
package searchcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/auth"
	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
)

// kind describes one searchable list.
type kind struct {
	Name     string // clients
	Singular string // client
	Short    string
	Fields   []string // searched one at a time
	Path     func(companyID int64) string
	Headers  []string
	Columns  []string // keys shown, in header order
	Right    []int
	Hint     string // empty state
}

var kinds = []kind{
	{
		Name: "clients", Singular: "client",
		Short:   "Search clients by name, VAT number or tax code",
		Fields:  []string{"name", "vat_number", "tax_code"},
		Path:    func(id int64) string { return fmt.Sprintf("/c/%d/entities/clients", id) },
		Headers: []string{"ID", "Name", "VAT number", "Tax code", "City", "Email"},
		Columns: []string{"id", "name", "vat_number", "tax_code", "address_city", "email"},
		Right:   []int{0},
		Hint:    "Try a shorter term, part of the name or of the VAT number.",
	},
	{
		Name: "suppliers", Singular: "supplier",
		Short:   "Search suppliers by name, VAT number or tax code",
		Fields:  []string{"name", "vat_number", "tax_code"},
		Path:    func(id int64) string { return fmt.Sprintf("/c/%d/entities/suppliers", id) },
		Headers: []string{"ID", "Name", "VAT number", "Tax code", "City", "Email"},
		Columns: []string{"id", "name", "vat_number", "tax_code", "address_city", "email"},
		Right:   []int{0},
		Hint:    "Try a shorter term, part of the name or of the VAT number.",
	},
	{
		Name: "products", Singular: "product",
		Short:   "Search products by name or code",
		Fields:  []string{"name", "code"},
		Path:    func(id int64) string { return fmt.Sprintf("/c/%d/products", id) },
		Headers: []string{"ID", "Name", "Code", "Category", "Net price", "Stock"},
		Columns: []string{"id", "name", "code", "category", "net_price", "stock_quantity"},
		Right:   []int{0, 4, 5},
		Hint:    "Try a shorter term, part of the name or of the product code.",
	},
}

// Register adds the commands of this package to root.
func Register(root *cobra.Command, a *app.App) {
	for _, k := range kinds {
		parent := findOrCreate(root, k.Name, "Work with "+k.Name)
		parent.AddCommand(searchCmd(a, k))
	}
}

// findOrCreate returns the top-level command name, creating it (in the API
// group) when no other package registered it.
func findOrCreate(root *cobra.Command, name, short string) *cobra.Command {
	for _, c := range root.Commands() {
		if c.Name() == name {
			return c
		}
	}
	c := &cobra.Command{Use: name, Short: short, GroupID: "api", Args: cobra.NoArgs}
	root.AddCommand(c)
	return c
}

type searchOptions struct {
	CompanyID int64
	Page      int
	PerPage   int
}

func searchCmd(a *app.App, k kind) *cobra.Command {
	var o searchOptions
	fields := strings.Join(k.Fields, ", ")
	cmd := &cobra.Command{
		Use:   "search TERM",
		Short: k.Short,
		Long: fmt.Sprintf(`Search %s with plain text, without writing the Fatture in Cloud query
syntax. TERM is looked for inside %s (one request per field) and the
matches are merged by id.

With --json the output is {"data": [...], "count": N}: count is the number
of %s on this page of results; more may exist on later pages (--page).`, k.Name, fields, k.Name),
		Example: fmt.Sprintf("  fic %s search rossi\n  fic %s search \"l'arte\" --json\n  fic %s search acme --page 2 --per-page 50", k.Name, k.Name, k.Name),
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("company-id") && o.CompanyID <= 0 {
				return app.UsageError("Pass a positive company id, or leave --company-id out to use the configured company.", "Invalid --company-id %d.", o.CompanyID)
			}
			return runSearch(cmd.Context(), a, k, o, args[0])
		},
	}
	f := cmd.Flags()
	f.Int64Var(&o.CompanyID, "company-id", 0, "Company ID (default: the configured company)")
	f.IntVar(&o.Page, "page", 1, "Page number")
	f.IntVar(&o.PerPage, "per-page", 25, "Results per page")
	return cmd
}

// Queries returns the Fatture in Cloud queries for term: one "like" per
// field, single quotes doubled.
func Queries(fields []string, term string) []string {
	escaped := strings.ReplaceAll(term, "'", "''")
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = fmt.Sprintf("%s like '%%%s%%'", f, escaped)
	}
	return out
}

type result struct {
	Data  []json.RawMessage `json:"data"`
	Count int               `json:"count"`
}

func runSearch(ctx context.Context, a *app.App, k kind, o searchOptions, rawTerm string) error {
	term := strings.TrimSpace(rawTerm)
	if term == "" {
		return app.UsageError(fmt.Sprintf("Pass a word to look for, e.g. fic %s search rossi", k.Name), "The search term cannot be empty.")
	}
	if o.Page < 1 {
		return app.UsageError("Pages start at 1, e.g. --page 2", "Invalid --page %d.", o.Page)
	}
	if o.PerPage < 1 {
		return app.UsageError("Pass a positive number, e.g. --per-page 50", "Invalid --per-page %d.", o.PerPage)
	}
	companyID, err := auth.ResolveCompany(a, o.CompanyID)
	if err != nil {
		return err
	}
	api, err := auth.NewClient(a)
	if err != nil {
		return err
	}

	res, more, err := search(ctx, api, k, companyID, o, term)
	if err != nil {
		return err
	}
	if a.JSON {
		return a.PrintJSON(res)
	}
	if len(res.Data) == 0 {
		if o.Page > 1 {
			a.Info("No %s found for %q on page %d.", k.Name, term, o.Page)
			a.Hint("Run: fic %s search %s", k.Name, shellQuote(term))
			return nil
		}
		a.Info("No %s found for %q.", k.Name, term)
		a.Hint("%s", k.Hint)
		return nil
	}
	rows := make([][]string, 0, len(res.Data))
	for _, raw := range res.Data {
		var m map[string]any
		_ = decodeNumbers(raw, &m)
		row := make([]string, len(k.Columns))
		for i, c := range k.Columns {
			row[i] = cell(m[c])
		}
		rows = append(rows, row)
	}
	a.Table(k.Headers, rows, k.Right...)
	a.Info("Results: %d", res.Count)
	if more {
		next := fmt.Sprintf("fic %s search %s --page %d", k.Name, shellQuote(term), o.Page+1)
		if o.PerPage != 25 {
			next += " --per-page " + strconv.Itoa(o.PerPage)
		}
		a.Hint("More results may exist. Run: %s", next)
	}
	return nil
}

// search runs one request per field, all at once, and merges the results by
// id in field order, keeping the order in which they were first seen (a
// later copy replaces the data). The first field that failed, in field
// order, gives the error.
func search(ctx context.Context, api *ficapi.Client, k kind, companyID int64, o searchOptions, term string) (*result, bool, error) {
	queries := Queries(k.Fields, term)
	resps := make([]*ficapi.Response, len(queries))
	errs := make([]error, len(queries))
	var wg sync.WaitGroup
	for i, q := range queries {
		wg.Go(func() {
			query := url.Values{
				"q":        {q},
				"page":     {strconv.Itoa(o.Page)},
				"per_page": {strconv.Itoa(o.PerPage)},
			}
			resps[i], errs[i] = api.Call(ctx, &ficapi.Request{Method: http.MethodGet, Path: k.Path(companyID), Query: query})
		})
	}
	wg.Wait()

	var order []string
	byID := map[string]json.RawMessage{}
	more := false
	for i, resp := range resps {
		if errs[i] != nil {
			return nil, false, errs[i]
		}
		var page struct {
			Data        []json.RawMessage `json:"data"`
			CurrentPage json.Number       `json:"current_page"`
			LastPage    json.Number       `json:"last_page"`
		}
		if err := decodeNumbers(resp.Body, &page); err != nil {
			return nil, false, &app.Error{Kind: app.KindAPI, Message: "The API answered with something that is not JSON.", Err: err}
		}
		if cur, err1 := page.CurrentPage.Int64(); err1 == nil {
			if last, err2 := page.LastPage.Int64(); err2 == nil && cur < last {
				more = true
			}
		}
		for _, raw := range page.Data {
			var item struct {
				ID any `json:"id"`
			}
			if decodeNumbers(raw, &item) != nil || item.ID == nil {
				continue
			}
			key := fmt.Sprint(item.ID)
			if _, seen := byID[key]; !seen {
				order = append(order, key)
			}
			byID[key] = raw
		}
	}
	res := &result{Data: make([]json.RawMessage, 0, len(order))}
	for _, key := range order {
		res.Data = append(res.Data, byID[key])
	}
	res.Count = len(res.Data)
	return res, more, nil
}

func decodeNumbers(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode(v)
}

func cell(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case bool:
		if t {
			return "yes"
		}
		return "no"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func shellQuote(s string) string {
	safe := s != ""
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_.-/@%+=,:", r)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
