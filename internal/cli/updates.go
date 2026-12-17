package cli

import (
	"context"
	"slices"
	"strconv"
	"strings"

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
	if u.Checked.IsZero() {
		a.say("cli.updates_never")
	} else {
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
	if auto := a.automatic(u); auto != "" {
		a.line(a.text.T("cli.updates_auto", u.Window, auto))
	} else {
		a.say("cli.updates_manual")
	}
	for _, m := range u.Held {
		a.line("! " + a.text.T("cli.updates_held", a.text.M(m)))
	}
	if !u.Next.IsZero() {
		a.line(a.text.T("cli.updates_next", when(u.Next)))
	}
}

// automatic says what the service applies by itself, or is empty if nothing.
func (a *app) automatic(u api.Updates) string {
	switch {
	case u.AutoMods && u.AutoHotfix:
		return a.text.T("cli.updates_auto_both")
	case u.AutoMods:
		return a.text.T("cli.updates_auto_mods")
	case u.AutoHotfix:
		return a.text.T("cli.updates_auto_hotfix")
	}
	return ""
}

// foundLines says each update found, and whether there was any.
func (a *app) foundLines(f *state.Found) bool {
	lines, any := present.FoundLines(a.text, f)
	for _, l := range lines {
		a.line("  " + l)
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
	var yes, disableMissing, now bool
	cmd := &cobra.Command{
		Use: "apply", Short: a.text.T("cli.updates_apply"), Long: a.text.T("cli.updates_apply_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, r := cmd.Context(), api.ApplyRequest{ID: api.NewID(), Now: now}
			ask := func(c *api.Client) (err error) {
				r.Game, r.DisableMissing, err = a.planUpdate(ctx, c, yes, disableMissing)
				return err
			}
			_, err := a.perform(ctx, r.ID, "", freeUpdate, ask, func(ctx context.Context, c *api.Client, on func(api.Progress)) error {
				return c.ApplyUpdates(ctx, r, on)
			})
			return err
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, a.text.T("cli.flag.yes"))
	cmd.Flags().BoolVar(&disableMissing, "disable-missing", false, a.text.T("cli.flag.disable_missing"))
	cmd.Flags().BoolVar(&now, "now", false, a.text.T("cli.flag.now"))
	return cmd
}

// planUpdate shows what applying the updates would do and gets the agreement of the
// person. It returns the hotfix to apply, if any, and whether the mods that lack it are
// turned off. The game version only changes with a hotfix that nothing lacks, or that
// the person turns the mods off for.
func (a *app) planUpdate(ctx context.Context, c *api.Client, yes, disableMissing bool) (game string, disable bool, err error) {
	plan, err := c.UpdatePlan(ctx, false, false)
	if err != nil {
		return "", false, err
	}
	shown, agreed := false, false
	if h := plan.Hotfix; h != nil {
		switch {
		case len(h.Missing) == 0 || disableMissing:
			game, disable = h.Version, disableMissing
		case !yes && a.terminal():
			a.showPlan(plan)
			shown = true
			switch a.hotfixChoice() {
			case "disable":
				game, disable, agreed = h.Version, true, true
			case "wait":
				agreed = true
			default:
				return "", false, fail("cli.nothing_updated")
			}
		}
		if game != "" {
			if plan, err = c.UpdatePlan(ctx, true, disable); err != nil {
				return "", false, err
			}
		}
	}
	if len(plan.Problems) > 0 {
		return "", false, a.refuse(plan.Problems, plan.Free, freeUpdate)
	}
	if !shown || game != "" {
		a.showPlan(plan)
	}
	if agreed {
		return game, disable, nil
	}
	if plan.Players != nil && !yes && a.terminal() {
		a.line(present.Connected(a.text, plan.Players))
	}
	ask := "cli.update_ask"
	if game != "" {
		ask = "cli.update_ask_game"
	}
	return game, disable, a.agreed(yes, "cli.nothing_updated", ask)
}

// hotfixChoice asks whether to wait for the mods that lack the hotfix, or to turn them
// off to apply it. Anything else is no.
func (a *app) hotfixChoice() string {
	answer := strings.ToLower(a.ask("cli.update_hotfix_ask"))
	switch {
	case answer != "" && slices.Contains(strings.Fields(a.text.T("cli.update_wait_words")), answer):
		return "wait"
	case answer != "" && slices.Contains(strings.Fields(a.text.T("cli.update_disable_words")), answer):
		return "disable"
	}
	return ""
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
			r := api.UpgradeRequest{ID: api.NewID(), Version: args[0], Unstable: unstable, Now: now}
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
				r.Confirm, err = a.upgradeAgreed(plan, confirm)
				return err
			}
			_, err := a.perform(ctx, r.ID, "", "--upgrade "+r.Version, ask, func(ctx context.Context, c *api.Client, on func(api.Progress)) error {
				return c.Upgrade(ctx, r, on)
			})
			return err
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
