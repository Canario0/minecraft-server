// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/tui"
)

func (a *app) setup() *cobra.Command {
	var r api.SetupRequest
	var keep int
	var picks []string
	cmd := &cobra.Command{
		Use: "setup --accept-eula", Short: a.text.T("cli.setup"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().NFlag() == 0 {
				if !a.hasScreen() {
					return fail("cli.setup_needs_screen")
				}
				return a.tui(cmd.Context(), tui.Options{Setup: true})
			}
			if r.Recover && !cmd.Flags().Changed("loader") {
				r.Loader = "" // it keeps the one that is there
			}
			if cmd.Flags().Changed("backups-keep") {
				r.BackupsKeep = &keep
			}
			for _, p := range picks {
				r.Mods = append(r.Mods, api.ModPick{Project: p})
			}
			if !r.AcceptEULA && !r.Recover {
				return fail("setup.eula")
			}
			c, err := a.connect(cmd.Context())
			if err != nil {
				return err
			}
			stopped := false
			err = c.Setup(cmd.Context(), r, func(p api.Progress) {
				stopped = stopped || p.Warning.Key == "daemon.stays_forced"
				if p.Warning.Key != "" {
					fmt.Fprintln(a.err, logs.Sanitize(a.text.T("cli.warning", a.text.M(p.Warning))))
				}
				if p.Step.Key != "" {
					fmt.Fprintln(a.out, logs.Sanitize(a.text.M(p.Step)))
				}
			})
			switch {
			case err != nil:
				return err
			case r.Recover:
				return nil
			}
			if stopped {
				a.say("cli.installed")
			} else {
				a.say("cli.ready")
			}
			if r.Open {
				a.say("cli.open")
			} else {
				a.say("cli.whitelist")
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.BoolVar(&r.AcceptEULA, "accept-eula", false, a.text.T("cli.flag.accept_eula"))
	f.StringVar(&r.Loader, "loader", "fabric", a.text.T("cli.flag.loader"))
	f.StringVar(&r.Version, "version", "", a.text.T("cli.flag.version_game"))
	f.StringVar(&r.Memory, "memory", "", a.text.T("cli.flag.memory"))
	f.StringVar(&r.BackupsEvery, "backups-every", "", a.text.T("cli.flag.backups_every"))
	f.IntVar(&keep, "backups-keep", 0, a.text.T("cli.flag.backups_keep", strconv.Itoa(config.KeepMax)))
	f.StringVar(&r.Admin, "admin", "", a.text.T("cli.flag.admin"))
	f.BoolVar(&r.Open, "no-whitelist", false, a.text.T("cli.flag.no_whitelist"))
	f.BoolVar(&r.Unstable, "unstable", false, a.text.T("cli.flag.unstable"))
	f.BoolVar(&r.Hardcore, "hardcore", false, a.text.T("cli.flag.hardcore"))
	f.BoolVar(&r.Recover, "recover", false, a.text.T("cli.flag.recover"))
	f.StringSliceVar(&picks, "mods", nil, a.text.T("cli.flag.mods"))
	return cmd
}
