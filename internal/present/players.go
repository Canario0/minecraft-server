// SPDX-License-Identifier: GPL-3.0-only

package present

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/roster"
)

// PlayerRow is a person of the list of players.
type PlayerRow struct {
	api.Player
	// Cells are the name, playing, whitelist, and whether administrator, banned or only
	// known, ready to be shown. Each may be empty.
	Cells [4]string
	Known bool // only that: neither playing nor in any list that counts
}

// PlayerRows are the people of l in their order, but those only known, who go last. Who is
// in the whitelist is not said while it is off.
func PlayerRows(p *i18n.Printer, l api.PlayerList) []PlayerRow {
	showList, listUnread := WhitelistShown(l), Unread(l, roster.WhitelistFile)
	var rows, known []PlayerRow
	names := map[string]int{}
	for _, who := range l.Players {
		names[strings.ToLower(who.Name)]++
	}
	for _, who := range l.Players {
		row := PlayerRow{Player: who, Known: !who.Online && who.Level == 0 && !who.Banned && !(showList && who.Listed)}
		var role []string
		if repeated := who.Other || names[strings.ToLower(who.Name)] > 1; repeated || l.Offline && OfMojang(who) {
			role = append(role, account(who, repeated))
		}
		if who.Level > 0 {
			role = append(role, Admin(p, who.Level))
		}
		switch {
		case who.BanReason != "":
			role = append(role, p.T("cli.players_banned_for", who.BanReason))
		case who.Banned:
			role = append(role, p.T("cli.players_banned"))
		case row.Known:
			role = append(role, p.T("cli.players_known"))
		}
		row.Cells = [4]string{who.Name, "", "", strings.Join(role, "  ")}
		if who.Online {
			row.Cells[1] = p.T("cli.players_playing")
		}
		switch {
		case showList && who.Listed:
			row.Cells[2] = p.T("cli.players_listed")
		case showList && l.Whitelist && !listUnread && who.Level > 0:
			row.Cells[2] = p.T("cli.players_not_listed")
		}
		for c := range row.Cells {
			row.Cells[c] = logs.Sanitize(row.Cells[c])
		}
		if row.Known {
			known = append(known, row)
		} else {
			rows = append(rows, row)
		}
	}
	return append(rows, known...)
}

// account tells the account of who from others with their name. That of Mojang has a random
// UUID, and a server that does not check accounts makes one from the name.
func account(who api.Player, repeated bool) string {
	kind, id := "", []rune(who.UUID)
	switch {
	case !repeated:
		return "Mojang"
	case len(id) == 0:
		return "UUID ?"
	case strings.EqualFold(who.UUID, roster.OfflineUUID(who.Name)):
		return "offline"
	case OfMojang(who):
		kind = "Mojang "
	}
	return kind + string(id[:min(len(id), 4)]) + "…"
}

// OfMojang is whether the UUID of who is a random one, as Mojang gives.
func OfMojang(who api.Player) bool { return len(who.UUID) == 36 && who.UUID[14] == '4' }

// WhitelistKey is the text that says how the whitelist is, and what that means.
func WhitelistKey(l api.PlayerList) string {
	switch {
	case whitelistUnknown(l):
		return "cli.players_whitelist_unknown"
	case !l.Whitelist:
		return "cli.players_whitelist_off"
	case l.Enforced:
		return "cli.players_whitelist_enforced"
	}
	return "cli.players_whitelist_on"
}

// LevelsNotice is whether to say that mods or plugins may change what the levels shown allow.
func LevelsNotice(l api.PlayerList) bool {
	return l.Notice && slices.ContainsFunc(l.Players, func(p api.Player) bool { return p.Level > 0 })
}

// Admin says an administrator and the level.
func Admin(p *i18n.Printer, level int) string {
	if level < 1 || level > 4 {
		return p.T("cli.players_admin")
	}
	n := strconv.Itoa(level)
	return p.T("cli.players_admin_level", p.T("cli.players_level_"+n), n)
}

// WhitelistShown is whether to say who is in the whitelist: not while it is off, as it would
// not count.
func WhitelistShown(l api.PlayerList) bool { return l.Whitelist || whitelistUnknown(l) }

// OpGivesAccess is whether the service adds a new administrator to the whitelist.
func OpGivesAccess(l api.PlayerList) bool { return l.Whitelist && !l.Maintenance }

// LeftOut are those who play and could not join again with the whitelist on, as they are
// neither in it nor administrators: nobody, if that Minecraft has it on. known is whether l
// has what it takes to say so.
func LeftOut(l api.PlayerList) (names []string, known bool) {
	if !l.OnlineKnown || Unread(l, roster.WhitelistFile) || Unread(l, roster.OpsFile) {
		return nil, false
	}
	for _, p := range l.Players {
		if p.Online && !p.Listed && p.Level == 0 && !l.Whitelist {
			names = append(names, p.Name)
		}
	}
	return names, true
}

func whitelistUnknown(l api.PlayerList) bool { return Unread(l, "server.properties") }

// Unread is whether the file called name could not be read. During maintenance the whitelist is
// also in another one.
func Unread(l api.PlayerList, name string) bool {
	return slices.ContainsFunc(l.Problems, func(m i18n.Message) bool {
		if len(m.Args) == 0 {
			return false
		}
		file := filepath.Base(m.Args[0])
		return file == name || name == roster.WhitelistFile && file == roster.MaintenanceFile
	})
}
