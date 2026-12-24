// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/roster"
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
	unknown := slices.ContainsFunc(l.Problems, about("server.properties"))
	switch {
	case unknown:
		a.say("cli.players_whitelist_unknown")
	case !l.Whitelist:
		a.say("cli.players_whitelist_off")
	case l.Enforced:
		a.say("cli.players_whitelist_enforced")
	default:
		a.say("cli.players_whitelist_on")
	}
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
	a.playerRows(l, unknown || l.Whitelist)
	if l.Notice && slices.ContainsFunc(l.Players, func(p api.Player) bool { return p.Level > 0 }) {
		a.say("cli.players_notice")
	}
}

// about reports whether a problem is with the file called name.
func about(name string) func(i18n.Message) bool {
	return func(m i18n.Message) bool { return len(m.Args) > 0 && filepath.Base(m.Args[0]) == name }
}

// playerRows writes the people in columns: name, playing, whitelist if it is shown, and
// whether administrator, banned or only known; those come last.
func (a *app) playerRows(l api.PlayerList, showList bool) {
	onlyKnown := func(p api.Player) bool {
		return !p.Online && p.Level == 0 && !p.Banned && !(showList && p.Listed)
	}
	last := func(p api.Player) int {
		if onlyKnown(p) {
			return 1
		}
		return 0
	}
	listUnread := slices.ContainsFunc(l.Problems, about(roster.WhitelistFile))
	players := slices.SortedStableFunc(slices.Values(l.Players), func(x, y api.Player) int { return last(x) - last(y) })

	rows := make([][4]string, len(players))
	var width [3]int // the last column takes what it needs
	for n, p := range players {
		var role []string
		if p.Level > 0 {
			role = append(role, a.admin(p.Level))
		}
		switch {
		case p.BanReason != "":
			role = append(role, a.text.T("cli.players_banned_for", p.BanReason))
		case p.Banned:
			role = append(role, a.text.T("cli.players_banned"))
		case onlyKnown(p):
			role = append(role, a.text.T("cli.players_known"))
		}
		row := [4]string{p.Name, "", "", strings.Join(role, "  ")}
		if p.Online {
			row[1] = a.text.T("cli.players_playing")
		}
		switch {
		case showList && p.Listed:
			row[2] = a.text.T("cli.players_listed")
		case showList && l.Whitelist && !listUnread && p.Level > 0:
			row[2] = a.text.T("cli.players_not_listed")
		}
		for c := range row {
			row[c] = logs.Sanitize(row[c])
		}
		for c := range width {
			width[c] = max(width[c], ansi.StringWidth(row[c]))
		}
		rows[n] = row
	}
	for _, row := range rows {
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

// admin says an administrator and the level.
func (a *app) admin(level int) string {
	if level < 1 || level > 4 {
		return a.text.T("cli.players_admin")
	}
	n := strconv.Itoa(level)
	return a.text.T("cli.players_admin_level", a.text.T("cli.players_level_"+n), n)
}

// changing are the options of a command that changes players.
type changing struct {
	level    int
	reason   string
	yes, now bool
}

func (a *app) playersChange(name, action string, offer func(api.Player) bool) *cobra.Command {
	var f changing
	cmd := &cobra.Command{
		Use: name + " NAME...", Short: a.text.T("cli.players_" + action),
		ValidArgsFunction: a.playerNames(offer),
		RunE: func(cmd *cobra.Command, args []string) error {
			names := splitNames(args)
			if len(names) == 0 {
				return fail("cli.players_names", strings.TrimPrefix(cmd.CommandPath(), "mcsctl players "))
			}
			if cmd.Flags().Changed("level") && (f.level < 1 || f.level > 4) {
				return fail("players.bad_level")
			}
			changes := make([]api.PlayerChange, len(names))
			for i, n := range names {
				changes[i] = api.PlayerChange{Name: n, Action: action, Level: f.level, Reason: f.reason}
			}
			return a.applyPlayers(cmd.Context(), f, changes)
		},
	}
	switch action {
	case api.Op:
		cmd.Long = a.text.T("cli.players_op_long")
		cmd.Flags().IntVar(&f.level, "level", 0, a.text.T("cli.flag.op_level"))
		cmd.Flags().BoolVar(&f.yes, "yes", false, a.text.T("cli.flag.yes"))
		cmd.Flags().BoolVar(&f.now, "now", false, a.text.T("cli.flag.now"))
	case api.Ban:
		cmd.Flags().BoolVar(&f.yes, "yes", false, a.text.T("cli.flag.yes"))
		fallthrough
	case api.Kick:
		cmd.Flags().StringVar(&f.reason, "reason", "", a.text.T("cli.flag.reason"))
	}
	return cmd
}

// splitNames are the names in args, separated by spaces or commas, each one once.
func splitNames(args []string) []string {
	var names []string
	for _, arg := range args {
		for name := range strings.SplitSeq(arg, ",") {
			name = strings.TrimSpace(name)
			if name != "" && !slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) }) {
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

// showPlayersPlan says who gets which level.
func (a *app) showPlayersPlan(p api.PlayersPlan) {
	a.say("cli.mods_plan")
	for _, c := range p.Changes {
		if c.Action == api.Op {
			a.line("  " + c.Name + ": " + a.admin(c.Level))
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
		given := splitNames(append(slices.Clip(args), before))
		for _, p := range list.Players {
			taken := slices.ContainsFunc(given, func(n string) bool { return strings.EqualFold(n, p.Name) })
			// A name that cannot be typed as it is would be run by bash, so it is left out.
			if offer(p) && !taken && shellWord(p.Name) == p.Name && strings.HasPrefix(strings.ToLower(p.Name), last) {
				all = append(all, before+p.Name)
			}
		}
		return all, cobra.ShellCompDirectiveNoFileComp
	}
}
