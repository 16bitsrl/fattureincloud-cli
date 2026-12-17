// Package einvoicecmd implements `fic einvoice import`: FatturaPA XML files
// (plain or signed .p7m) recreated as Fatture in Cloud documents.
package einvoicecmd

import (
	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
)

// Register adds the commands of this package to root.
func Register(root *cobra.Command, a *app.App) {
	parent := findOrCreate(root, "einvoice", "Import FatturaPA e-invoice XML files")
	parent.AddCommand(importCmd(a))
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
