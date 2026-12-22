// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/present"
)

func (a *app) deleteServer() *cobra.Command {
	var confirm string
	var now bool
	cmd := &cobra.Command{
		Use: "delete-server", Short: a.text.T("cli.delete_server"), Long: a.text.T("cli.delete_server_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			r := api.DeleteRequest{ID: api.NewID(), Now: now}
			if word := a.text.T("delete.word"); confirm != "" && !api.DeleteWord(confirm) {
				return fail("cli.delete_needs_confirm", word, shellWord(word))
			}
			ctx := cmd.Context()
			ask := func(c *api.Client) error {
				plan, err := c.DeletePlan(ctx)
				if err != nil {
					return err
				}
				if len(plan.Problems) > 0 {
					return a.refuse(plan.Problems, plan.Free)
				}
				r.Confirm = confirm
				if r.Confirm != "" {
					a.sayUnsaved(plan.Unsaved)
					return nil
				}
				word := a.text.T("delete.word")
				if !a.terminal() {
					return fail("cli.delete_needs_confirm", word, shellWord(word))
				}
				a.line(a.text.T("cli.delete_info", plan.Dir, plan.Backups))
				a.sayUnsaved(plan.Unsaved)
				if plan.Players != nil {
					a.line(present.Connected(a.text, plan.Players))
				}
				if r.Confirm = a.ask("cli.delete_type", word); r.Confirm != word {
					return fail("cli.nothing_deleted")
				}
				return nil
			}
			_, err := a.perform(ctx, r.ID, "", ask, func(ctx context.Context, c *api.Client, on func(api.Progress)) error {
				return c.DeleteServer(ctx, r, on)
			})
			return err
		},
	}
	cmd.Flags().StringVar(&confirm, "confirm", "", a.text.T("cli.flag.confirm_word"))
	cmd.Flags().BoolVar(&now, "now", false, a.text.T("cli.flag.now"))
	return cmd
}
