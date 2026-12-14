package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
)

func (a *app) setup() *cobra.Command {
	var r api.SetupRequest
	cmd := &cobra.Command{
		Use: "setup --accept-eula", Short: a.text.T("cli.setup"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !r.AcceptEULA {
				return fail("setup.eula")
			}
			c, err := a.connect(cmd.Context())
			if err != nil {
				return err
			}
			err = c.Setup(cmd.Context(), r, func(p api.Progress) {
				if p.Warning.Key != "" {
					fmt.Fprintln(a.err, clean(a.text.T("cli.warning", a.text.M(p.Warning))))
				}
				if p.Step.Key != "" {
					fmt.Fprintln(a.out, clean(a.text.M(p.Step)))
				}
			})
			if err != nil {
				return err
			}
			a.say("cli.ready")
			a.say("cli.whitelist")
			return nil
		},
	}
	f := cmd.Flags()
	f.BoolVar(&r.AcceptEULA, "accept-eula", false, a.text.T("cli.flag.accept_eula"))
	f.StringVar(&r.Loader, "loader", "fabric", a.text.T("cli.flag.loader"))
	f.StringVar(&r.Version, "version", "", a.text.T("cli.flag.version_game"))
	f.StringVar(&r.Memory, "memory", "", a.text.T("cli.flag.memory"))
	f.StringVar(&r.Admin, "admin", "", a.text.T("cli.flag.admin"))
	return cmd
}
