// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/daemon"
)

func (a *app) serve() *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use: "serve", Short: a.text.T("cli.serve"), Args: noArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if check {
				return daemon.Check(a.p, a.out, a.err)
			}
			return daemon.Run(a.p, a.version)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, a.text.T("cli.flag.check"))
	return cmd
}
