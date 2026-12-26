// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/present"
)

func (a *app) maintenance() *cobra.Command {
	cmd := a.branch("maintenance", "cli.maintenance", nil)
	cmd.AddCommand(a.maintenanceOn(), a.maintenanceOff())
	return cmd
}

func (a *app) maintenanceOn() *cobra.Command {
	r := api.MaintenanceRequest{On: true}
	var warn time.Duration
	var yes bool
	cmd := &cobra.Command{
		Use: "on [REASON...]", Short: a.text.T("cli.maintenance_on"),
		ValidArgsFunction: cobra.NoFileCompletions,
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("warn") {
				if r.Now {
					return fail("cli.warn_and_now")
				}
				// The limits of the setting, said of the option.
				if config.Check("server.warn_players", warn.String()) != nil {
					return fail("cli.bad_warn")
				}
				r.Warn = &warn
			}
			r.Reason = strings.Join(args, " ")
			if err := api.CheckReason(r.Reason); err != nil {
				return err
			}
			return a.applyMaintenance(cmd.Context(), r, yes)
		},
	}
	cmd.Flags().DurationVar(&warn, "warn", 0, a.text.T("cli.flag.warn"))
	cmd.Flags().BoolVar(&r.Now, "now", false, a.text.T("cli.flag.now"))
	cmd.Flags().BoolVar(&yes, "yes", false, a.text.T("cli.flag.yes"))
	return cmd
}

func (a *app) maintenanceOff() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use: "off", Short: a.text.T("cli.maintenance_off"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.applyMaintenance(cmd.Context(), api.MaintenanceRequest{}, yes)
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, a.text.T("cli.flag.yes"))
	return cmd
}

// applyMaintenance asks for what r has to agree to and does it, asking again if there is
// something new by then. Nothing to do is said, and is not a failure.
func (a *app) applyMaintenance(ctx context.Context, r api.MaintenanceRequest, yes bool) error {
	question := "cli.maintenance_ask_off"
	if r.On {
		question = "cli.maintenance_ask_on"
	}
	agree := func(c *api.Client) error {
		p, err := c.MaintenancePlan(ctx, r.On)
		if err != nil {
			return err
		}
		for _, m := range p.Asks {
			a.line("! " + a.text.M(m))
		}
		r.Agreed = yes || len(p.Asks) > 0
		if len(p.Asks) == 0 {
			return nil
		}
		return a.agreed(yes, "cli.nothing_changed_players", question)
	}
	err := a.untilAgreed(!yes, api.ErrMaintenanceAsks, func() error {
		r.ID = api.NewID()
		_, err := a.perform(ctx, r.ID, "", agree, func(ctx context.Context, c *api.Client, on func(api.Progress)) error {
			return c.SetMaintenance(ctx, r, on)
		})
		return err
	})
	for _, done := range []error{api.ErrMaintenanceAlready, api.ErrMaintenanceNone} {
		if errors.Is(err, done) {
			a.say(api.First(done).Key)
			return nil
		}
	}
	return err
}

// maintenanceLine says since when only the administrators can join, or that the server
// is open. Half way, the warnings say who can.
func (a *app) maintenanceLine(st api.Status) {
	m, half := st.Maintenance, present.LeftHalfWay(st)
	if m.Open && !half {
		a.say("cli.maintenance_open")
		return
	}
	key, at := "cli.maintenance_since", m.Since.Local().Format("15:04")
	if m.Since.Local().Format(time.DateOnly) != time.Now().Format(time.DateOnly) {
		key, at = "cli.maintenance_since_day", when(m.Since)
	}
	parts := []string{a.text.T(key, at, m.User)}
	if !half {
		parts = append(parts, a.text.T("cli.maintenance_admins"))
	}
	if reason := logs.Sanitize(m.Reason); strings.TrimSpace(reason) != "" {
		parts = append(parts, reason)
	}
	a.line(strings.Join(parts, " · "))
}
