package cli

import (
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/daemon"
)

func (a *app) serve() *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use: "serve", Short: a.text.T("cli.serve"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if check {
				return daemon.Check(a.p)
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGTERM, syscall.SIGINT)
			defer stop()
			return daemon.Run(ctx, a.p, a.version)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, a.text.T("cli.flag.check"))
	return cmd
}
