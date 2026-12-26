// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"context"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/present"
)

// The rows of the list, and what goes under one, fit in these columns.
const listWidth = 80

func (a *app) playersCmd() *cobra.Command {
	var asJSON bool
	cmd := a.branch("players", "cli.players_list", func(ctx context.Context) error {
		c, err := a.connect(ctx)
		if err != nil {
			return err
		}
		list, err := c.Players(ctx)
		if err != nil {
			return err
		}
		if asJSON {
			return a.printJSON(list)
		}
		a.showPlayers(list)
		return nil
	})
	cmd.Long = a.text.T("cli.players_long")
	cmd.Flags().BoolVar(&asJSON, "json", false, a.text.T("cli.flag.json"))
	whitelist := a.branch("whitelist", "cli.players_whitelist", nil)
	whitelist.AddCommand(
		a.playersChange("add", api.WhitelistAdd, func(p api.Player) bool { return !p.Listed }),
		a.playersChange("remove", api.WhitelistRemove, func(p api.Player) bool { return p.Listed }),
	)
	cmd.AddCommand(whitelist,
		a.playersChange("op", api.Op, func(api.Player) bool { return true }),
		a.playersChange("deop", api.Deop, func(p api.Player) bool { return p.Level > 0 }),
		a.playersChange("kick", api.Kick, func(p api.Player) bool { return p.Online }),
		a.playersChange("ban", api.Ban, func(p api.Player) bool { return !p.Banned }),
		a.playersChange("pardon", api.Pardon, func(p api.Player) bool { return p.Banned }),
	)
	return cmd
}

// showPlayers says how the whitelist is, then a row for each person.
func (a *app) showPlayers(l api.PlayerList) {
	a.say(present.WhitelistKey(l))
	for _, m := range l.Problems {
		a.line("! " + a.text.M(m))
	}
	if !l.OnlineKnown {
		a.say("cli.players_online_unknown")
	}
	if len(l.Players) == 0 {
		if len(l.Problems) == 0 { // or somebody may be in what could not be read
			a.say("cli.players_none")
		}
		return
	}
	a.playerRows(l)
	if present.LevelsNotice(l) {
		a.say("cli.players_notice")
	}
}

// playerRows writes the people in columns.
func (a *app) playerRows(l api.PlayerList) {
	rows := present.PlayerRows(a.text, l)
	var width [3]int // the last column takes what it needs
	for _, p := range rows {
		for c := range width {
			width[c] = max(width[c], ansi.StringWidth(p.Cells[c]))
		}
	}
	for _, p := range rows {
		row := p.Cells
		line := " "
		for c, text := range row[:3] {
			if width[c] > 0 {
				line += " " + text + strings.Repeat(" ", width[c]-ansi.StringWidth(text)+1)
			}
		}
		if ansi.StringWidth(line+" "+row[3]) <= listWidth {
			a.line(line + " " + row[3])
			continue
		}
		a.line(line)
		a.block("    ", ansi.Wrap(row[3], listWidth-4, ""))
	}
}

// changing are the options of a command that changes players.
type changing struct {
	level    int
	reason   string
	yes, now bool
	offline  bool
}

func (a *app) playersChange(name, action string, offer func(api.Player) bool) *cobra.Command {
	var f changing
	cmd := &cobra.Command{
		Use: name + " NAME...", Short: a.text.T("cli.players_" + action),
		ValidArgsFunction: a.playerNames(offer),
		RunE: func(cmd *cobra.Command, args []string) error {
			same := strings.EqualFold
			if f.offline { // each spelling is an account
				same = func(a, b string) bool { return a == b }
			}
			names := splitNames(args, same)
			if len(names) == 0 {
				return fail("cli.players_names", strings.TrimPrefix(cmd.CommandPath(), "mcsctl players "))
			}
			if cmd.Flags().Changed("level") && (f.level < 1 || f.level > 4) {
				return fail("players.bad_level")
			}
			changes := make([]api.PlayerChange, len(names))
			for i, n := range names {
				changes[i] = api.PlayerChange{Name: n, Action: action, Level: f.level, Reason: f.reason, Offline: f.offline}
			}
			return a.applyPlayers(cmd.Context(), f, changes)
		},
	}
	if action != api.Kick {
		cmd.Flags().BoolVar(&f.offline, "offline", false, a.text.T("cli.flag.offline"))
	}
	if listed := action == api.WhitelistAdd || action == api.WhitelistRemove; !listed && action != api.Kick { // they may restart
		cmd.Flags().BoolVar(&f.yes, "yes", false, a.text.T("cli.flag.yes"))
		cmd.Flags().BoolVar(&f.now, "now", false, a.text.T("cli.flag.now"))
	}
	switch action {
	case api.Op:
		cmd.Long = a.text.T("cli.players_op_long")
		cmd.Flags().IntVar(&f.level, "level", 0, a.text.T("cli.flag.op_level"))
	case api.Ban, api.Kick:
		cmd.Flags().StringVar(&f.reason, "reason", "", a.text.T("cli.flag.reason"))
	}
	return cmd
}

// splitNames are the names in args, separated by spaces or commas, each one once.
func splitNames(args []string, same func(a, b string) bool) []string {
	var names []string
	for _, arg := range args {
		for name := range strings.SplitSeq(arg, ",") {
			name = strings.TrimSpace(name)
			if name != "" && !slices.ContainsFunc(names, func(n string) bool { return same(n, name) }) {
				names = append(names, name)
			}
		}
	}
	return names
}

// applyPlayers shows what the changes warn of, asks if they need a restart or ban somebody,
// and does them. If they turn out to need a restart, it asks again.
func (a *app) applyPlayers(ctx context.Context, f changing, changes []api.PlayerChange) error {
	r := api.ApplyPlayersRequest{Now: f.now, Changes: changes}
	agree := func(c *api.Client) error {
		p, err := c.PlayersPlan(ctx, changes)
		if err != nil {
			return err
		}
		r.Restart = p.Restart
		for _, w := range p.Warnings {
			a.line("! " + a.text.M(w))
		}
		var banned []string
		for _, ch := range p.Changes {
			if ch.Action == api.Ban {
				banned = append(banned, ch.Name)
			}
		}
		switch {
		case p.Restart:
			a.showPlayersPlan(p)
			if f.yes || !a.terminal() { // else the question says it
				a.line(a.text.T("tui.players.restarts"))
			}
			return a.agreed(f.yes, "cli.nothing_changed_players", "cli.players_ask_restart")
		case len(banned) > 0:
			return a.agreed(f.yes, "cli.nothing_changed_players", "cli.players_ask_ban", strings.Join(banned, ", "))
		}
		return nil
	}
	return a.untilAgreed(!f.yes, api.ErrNeedsRestart, func() error {
		r.ID = api.NewID()
		_, err := a.perform(ctx, r.ID, "", agree, func(ctx context.Context, c *api.Client, on func(api.Progress)) error {
			return c.ApplyPlayers(ctx, r, on)
		})
		return err
	})
}

// showPlayersPlan says what the restart is for.
func (a *app) showPlayersPlan(p api.PlayersPlan) {
	a.say("cli.mods_plan")
	for _, c := range p.Changes {
		name := c.Name
		if c.Offline {
			name += " (offline)"
		}
		switch {
		case c.Action == api.Op:
			a.line("  " + name + ": " + present.Admin(a.text, c.Level))
		case c.Offline:
			a.line("  " + a.text.T("players.did_"+c.Action, name))
		}
	}
}

// playerNames completes the names of those that offer takes, but those given already. What
// is typed may be several names with commas: it completes the last one.
func (a *app) playerNames(offer func(api.Player) bool) cobra.CompletionFunc {
	return func(_ *cobra.Command, args []string, start string) (all []cobra.Completion, _ cobra.ShellCompDirective) {
		ctx, cancel := context.WithTimeout(context.Background(), completionWait)
		defer cancel()
		list, err := api.Dial(a.p.Socket).Players(ctx)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		comma := strings.LastIndex(start, ",") + 1
		before, last := start[:comma], strings.ToLower(start[comma:])
		given := splitNames(append(slices.Clip(args), before), strings.EqualFold)
		for _, p := range list.Players {
			taken := slices.ContainsFunc(given, func(n string) bool { return strings.EqualFold(n, p.Name) })
			// The others are refused, and bash could run them.
			if offer(p) && !taken && instance.ValidPlayerName(p.Name) && strings.HasPrefix(strings.ToLower(p.Name), last) {
				all = append(all, before+p.Name)
			}
		}
		return all, cobra.ShellCompDirectiveNoFileComp
	}
}
