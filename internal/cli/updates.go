package cli

import (
	"context"
	"errors"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/state"
)

// freeUpdate is the option of backup free that makes room for an update.
const freeUpdate = "--update"

func (a *app) updates() *cobra.Command {
	cmd := &cobra.Command{
		Use: "updates", Short: a.text.T("cli.updates"), Long: a.text.T("cli.updates_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.connect(cmd.Context())
			if err != nil {
				return err
			}
			u, err := c.Updates(cmd.Context())
			if err != nil {
				return err
			}
			a.showUpdates(u)
			return nil
		},
	}
	cmd.AddCommand(a.updatesCheck(), a.updatesApply())
	return cmd
}

func (a *app) updatesCheck() *cobra.Command {
	return &cobra.Command{
		Use: "check", Short: a.text.T("cli.updates_check"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.connect(cmd.Context())
			if err != nil {
				return err
			}
			u, err := c.CheckUpdates(cmd.Context())
			if err != nil {
				return err
			}
			a.showUpdates(u)
			return nil
		},
	}
}

// showUpdates says what the last look found, and when the service looks again and
// applies them by itself.
func (a *app) showUpdates(u api.Updates) {
	switch {
	case u.Checked.IsZero() && u.Found != nil: // a check of one mod before any look
		a.say("cli.mods_some_checked")
	case u.Checked.IsZero():
		a.say("cli.updates_never")
	default:
		a.line(a.text.T("cli.updates_checked", when(u.Checked)))
	}
	for _, m := range u.Problem {
		a.line("! " + a.text.T("cli.updates_failed", a.text.M(m)))
	}
	if f := u.Found; f != nil {
		if !a.foundLines(f) {
			a.say("cli.updates_none")
		}
	} else if !u.Checked.IsZero() && len(u.Problem) == 0 {
		a.say("cli.updates_none")
	}
	if auto := present.Automatic(a.text, u); auto != "" {
		a.line(a.text.T("cli.updates_auto", u.Window, auto))
	} else if f := u.Found; f == nil || f.Hotfix == nil || f.Any() { // updates apply leaves the game as it is
		a.say("cli.updates_manual")
	}
	for _, m := range u.Held {
		a.line("! " + a.text.T("cli.updates_held", a.text.M(m)))
	}
	if !u.Next.IsZero() {
		a.line(a.text.T("cli.updates_next", when(u.Next)))
	}
}

// foundLines says each update found, and whether there was any.
func (a *app) foundLines(f *state.Found) bool {
	lines, any := present.FoundLines(a.text, f)
	for _, l := range lines {
		a.line("  " + l)
	}
	if f.Hotfix != nil {
		a.line("    " + a.text.T("cli.update_hotfix_how", f.Hotfix.Version))
	}
	return any
}

// showPlan says what a change would do.
func (a *app) showPlan(p api.ChangePlan) {
	lines, warnings := present.PlanLines(a.text, p)
	for _, l := range lines {
		a.line("  " + l)
	}
	for _, w := range warnings {
		a.line("! " + w)
	}
}

func (a *app) updatesApply() *cobra.Command {
	var yes, now bool
	cmd := &cobra.Command{
		Use: "apply", Short: a.text.T("cli.updates_apply"), Long: a.text.T("cli.updates_apply_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, r := cmd.Context(), api.ApplyRequest{Now: now}
			ask := func(c *api.Client) (err error) {
				r.Plan, err = a.planUpdate(ctx, c, yes)
				return err
			}
			return a.untilAgreed(!yes, func() error {
				r.ID = api.NewID()
				_, err := a.perform(ctx, r.ID, "", freeUpdate, ask, func(ctx context.Context, c *api.Client, on func(api.Progress)) error {
					return c.ApplyUpdates(ctx, r, on)
				})
				return err
			})
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, a.text.T("cli.flag.yes"))
	cmd.Flags().BoolVar(&now, "now", false, a.text.T("cli.flag.now"))
	return cmd
}

// untilAgreed is do, which shows a plan and asks, again while what it would do is not what
// it showed any more. Without somebody to ask, that is an error.
func (a *app) untilAgreed(asks bool, do func() error) error {
	for {
		err := do()
		if !asks || !errors.Is(err, api.ErrPlanChanged) {
			return err
		}
		a.line("! " + a.text.M(api.First(err)))
	}
}

// planUpdate shows what applying the updates would do, gets the agreement of the person
// and returns the ID of the plan.
func (a *app) planUpdate(ctx context.Context, c *api.Client, yes bool) (string, error) {
	plan, err := c.UpdatePlan(ctx)
	if err != nil {
		return "", err
	}
	if len(plan.Problems) > 0 {
		return "", a.refuse(plan.Problems, plan.Free, freeUpdate)
	}
	a.showPlan(plan)
	a.sayUnsaved(plan.Unsaved)
	if plan.Players != nil && !yes && a.terminal() {
		a.line(present.Connected(a.text, plan.Players))
	}
	return plan.ID, a.agreed(yes, "cli.nothing_updated", "cli.update_ask")
}

func (a *app) upgrade() *cobra.Command {
	var check, list, unstable, now bool
	var confirm string
	cmd := &cobra.Command{
		Use: "upgrade VERSION", Short: a.text.T("cli.upgrade"), Long: a.text.T("cli.upgrade_long"),
		Args: func(_ *cobra.Command, args []string) error {
			if list && len(args) > 0 || !list && len(args) != 1 {
				return fail("cli.upgrade_args")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if list {
				return a.upgradeList(ctx, unstable)
			}
			r := api.UpgradeRequest{Version: args[0], Unstable: unstable, Now: now}
			if check {
				c, err := a.connect(ctx)
				if err != nil {
					return err
				}
				_, err = a.planUpgrade(ctx, c, r)
				return err
			}
			ask := func(c *api.Client) error {
				plan, err := a.planUpgrade(ctx, c, r)
				if err != nil {
					return err
				}
				r.Plan = plan.ID
				r.Confirm, err = a.upgradeAgreed(plan, confirm)
				return err
			}
			return a.untilAgreed(confirm == "", func() error {
				r.ID = api.NewID()
				_, err := a.perform(ctx, r.ID, "", "--upgrade "+r.Version, ask, func(ctx context.Context, c *api.Client, on func(api.Progress)) error {
					return c.Upgrade(ctx, r, on)
				})
				return err
			})
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, a.text.T("cli.flag.upgrade_check"))
	cmd.Flags().BoolVar(&list, "list", false, a.text.T("cli.flag.upgrade_list"))
	cmd.Flags().StringVar(&confirm, "confirm", "", a.text.T("cli.flag.confirm_upgrade"))
	cmd.Flags().BoolVar(&unstable, "unstable", false, a.text.T("cli.flag.unstable"))
	cmd.Flags().BoolVar(&now, "now", false, a.text.T("cli.flag.now"))
	return cmd
}

// upgradeList says the game versions that the loader has, and which one is installed.
func (a *app) upgradeList(ctx context.Context, unstable bool) error {
	c, err := a.connect(ctx)
	if err != nil {
		return err
	}
	st, err := c.Status(ctx)
	if err != nil {
		return err
	}
	if !st.Configured {
		return fail("daemon.not_configured")
	}
	v, err := c.SetupVersions(ctx, st.Loader, unstable)
	if err != nil {
		return err
	}
	for _, version := range v.Versions {
		if version == st.GameVersion {
			version += "  " + a.text.T("cli.upgrade_installed")
		}
		a.line(version)
	}
	return nil
}

// planUpgrade shows what changing the game would do, or refuses if it cannot begin.
func (a *app) planUpgrade(ctx context.Context, c *api.Client, r api.UpgradeRequest) (api.ChangePlan, error) {
	plan, err := c.UpgradePlan(ctx, r.Version, r.Unstable)
	if err != nil {
		return plan, err
	}
	if len(plan.Problems) > 0 {
		return plan, a.refuse(plan.Problems, plan.Free, "--upgrade "+r.Version)
	}
	a.showPlan(plan)
	if plan.Unstable {
		a.line("! " + a.text.T("cli.upgrade_unstable"))
	}
	if plan.Down {
		a.line("! " + a.text.T("cli.upgrade_down"))
	}
	if plan.JavaFound {
		a.line("  " + a.text.T("cli.upgrade_java", strconv.Itoa(plan.JavaMajor)))
	} else {
		missing := a.text.T("cli.upgrade_java_missing", strconv.Itoa(plan.JavaMajor))
		if plan.JavaHint != "" {
			missing += ": " + plan.JavaHint
		}
		a.line("! " + missing)
	}
	a.sayUnsaved(plan.Unsaved)
	return plan, nil
}

// upgradeAgreed returns the version that the person typed, exactly, as the request's
// Confirm. A yes never counts for changing the game.
func (a *app) upgradeAgreed(plan api.ChangePlan, given string) (string, error) {
	if given == "" && a.terminal() {
		if plan.Players != nil {
			a.line(present.Connected(a.text, plan.Players))
		}
		given = a.askExact("cli.upgrade_type", plan.Confirm)
	}
	if given != plan.Confirm {
		return "", fail("cli.upgrade_needs_confirm", plan.Confirm)
	}
	return given, nil
}
