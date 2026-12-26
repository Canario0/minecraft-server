// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/present"
)

// whileKnown keeps d open while there is a list of players: what it does is for a name, and
// not for a row.
func whileKnown(m *model, d dialog) dialog {
	if !m.roster.loaded {
		return nil
	}
	return d
}

// playerMenu is what is known of a person, and what can be marked for them.
type playerMenu struct{ name string }

func (d playerMenu) next(m *model) dialog { return whileKnown(m, d) }

func (d playerMenu) sheet(m *model) sheet {
	s := &m.roster
	p := s.person(d.name)
	sh := sheet{id: "player " + d.name, title: fit(plain(p.Name), playerName), menu: true, text: append(d.facts(m, p), para{}), buttons: []button{closing(m)}}
	if p.Other && !s.offline(p) || !instance.ValidPlayerName(p.Name) {
		return sh
	}
	opens := func(label string, press func(m *model) tea.Cmd) {
		sh.buttons = append(sh.buttons, button{label: m.p.T(label), press: press})
	}
	marks := func(label, action string) {
		opens(label, func(m *model) tea.Cmd {
			m.close()
			s.mark(d.name, api.PlayerChange{Action: action})
			return nil
		})
	}
	undo := func(c api.PlayerChange) {
		opens("tui.players.undo_"+c.Action, func(m *model) tea.Cmd {
			m.close()
			s.unmark(d.name, func(a string) bool { return a == c.Action })
			return nil
		})
	}
	kick := func() {
		if s.canKick(m, p) {
			opens("tui.players.kick", func(m *model) tea.Cmd { return m.openText(reasonDialog{d.name, api.Kick}, "") })
		}
	}
	ban := s.markOfKind(d.name, kindBan)
	if ban.Action == api.Ban { // it took the place of the others
		undo(ban)
		kick()
		return sh
	}
	after := s.after(p) // nothing is given to who is banned

	switch access := s.markOfKind(d.name, kindAccess); {
	case access.Action != "": // also with the whitelist off, so that it can be taken out
		undo(access)
	case !present.WhitelistShown(s.list):
	case p.Listed:
		marks("tui.players.remove", api.WhitelistRemove)
	case !after.Banned && !after.Listed:
		marks("tui.players.add", api.WhitelistAdd)
	}

	admin := s.markOfKind(d.name, kindAdmin)
	levels := func(m *model) tea.Cmd { return openLevels(m, d.name) }
	switch {
	case after.Banned:
	case p.Level > 0 || admin.Action == api.Op:
		opens("tui.players.level", levels)
	default:
		opens("tui.players.op", levels)
	}
	if p.Level > 0 && admin.Action != api.Deop {
		marks("tui.players.deop", api.Deop)
	}
	switch {
	case admin.Action == api.Op && p.Level > 0:
		opens("tui.players.undo_level", func(m *model) tea.Cmd {
			m.close()
			s.unmark(d.name, func(a string) bool { return a == api.Op })
			return nil
		})
	case admin.Action != "":
		undo(admin)
	}

	switch {
	case ban.Action != "":
		undo(ban)
	case p.Banned:
		marks("tui.players.pardon", api.Pardon)
	default:
		opens("tui.players.ban", func(m *model) tea.Cmd { return m.openText(reasonDialog{d.name, api.Ban}, "") })
	}
	switch {
	case s.turnsOffline(p):
		opens("tui.players.undo_offline", func(m *model) tea.Cmd {
			m.close()
			s.unmarkOffline(p.Name)
			return nil
		})
	case s.list.Offline && !s.offline(p):
		opens("tui.players.offline", func(m *model) tea.Cmd { return m.openText(offlineDialog{d.name}, "") })
	}
	kick()
	return sh
}

// offlineDialog asks how a name is written, to put its offline account in the lists where
// the one that Minecraft took for it is.
type offlineDialog struct{ name string }

func (d offlineDialog) next(m *model) dialog { return whileKnown(m, d) }

func (d offlineDialog) sheet(m *model) sheet {
	p := m.roster.person(d.name)
	s := sheet{id: "offline " + d.name, title: fit(m.p.T("tui.players.offline_title", plain(p.Name)), m.width-6), field: m.textFieldOf(1),
		text: []para{{text: m.p.T("tui.players.offline_what")}}}
	s.text = append(s.text, m.refusal()...)
	s.buttons = []button{
		{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
		{label: m.p.T("tui.players.mark"), press: func(m *model) tea.Cmd { return d.turn(m, p, strings.TrimSpace(s.field.typed)) }},
	}
	return s
}

func given(action string) bool {
	return action == api.WhitelistAdd || action == api.Op || action == api.Ban
}

func (offlineDialog) turn(m *model, p api.Player, name string) tea.Cmd {
	if !strings.EqualFold(name, p.Name) {
		m.popup.refused = m.p.T("tui.players.offline_other", plain(p.Name))
		return nil
	}
	s := &m.roster
	key := s.asOffline(name)
	p = s.after(p) // what was marked for them is for the offline account now, but what is taken away
	s.takeOut(s.key(p), given)
	if p.Banned { // nothing is given to who is banned
		s.mark(key, api.PlayerChange{Action: api.Ban, Reason: p.BanReason})
	} else {
		if p.Listed {
			s.mark(key, api.PlayerChange{Action: api.WhitelistAdd})
		}
		if p.Level > 0 {
			s.mark(key, api.PlayerChange{Action: api.Op, Level: p.Level})
		}
	}
	if len(s.marks(key)) == 0 { // they are in no list yet
		return m.open(playerMenu{key})
	}
	m.close()
	return nil
}

// facts are all that is known of p, whole, as the rows may be cut; and what is marked.
func (d playerMenu) facts(m *model, p api.Player) (text []para) {
	s, yellow := &m.roster, m.look.yellow.Render
	if width(plain(p.Name)) > playerName {
		text = append(text, para{text: bounded(p.Name), short: true})
	}
	var known []string
	for _, row := range s.rows(m) {
		if s.key(row.Player) == s.key(p) {
			known = slices.DeleteFunc(row.Cells[1:], func(cell string) bool { return cell == "" })
		}
	}
	if len(known) == 0 && len(s.list.Problems) == 0 {
		known = []string{m.p.T("tui.players.in_none")}
	}
	if len(known) > 0 {
		text = append(text, para{text: sentence(bounded(strings.Join(known, " · "))), short: true})
	}
	if p.Level >= 1 && p.Level <= 4 {
		text = append(text, para{text: m.p.T("tui.players.can_" + strconv.Itoa(p.Level)), style: m.look.dim.Render, spare: true})
	}
	if s.list.Whitelist && p.Level > 0 && !p.Banned {
		key := "tui.players.joins_as_admin"
		if p.Listed {
			key = "tui.players.joins_as_both"
		}
		text = append(text, para{text: m.p.T(key), style: m.look.dim.Render, spare: true})
	}
	if p.Other && !s.offline(p) {
		return append(text, para{mark: yellow("!"), text: m.p.T("tui.players.other")})
	}
	if s.list.Offline && present.OfMojang(p) && !s.turnsOffline(p) {
		text = append(text, para{text: m.p.T("tui.players.of_mojang"), style: m.look.dim.Render, spare: true})
	}
	if !instance.ValidPlayerName(p.Name) {
		text = append(text, para{mark: yellow("!"), text: m.p.T("tui.players.odd_name")})
	}
	if marks := s.marks(s.key(p)); len(marks) > 0 {
		said := make([]string, len(marks))
		for i, c := range marks {
			said[i] = saidMark(m, c)
		}
		text = append(text, para{text: m.p.T("tui.marks.marked_as", strings.Join(said, ", ")), style: yellow, short: true})
	}
	if s.after(p).Listed && !p.Listed && s.markOfKind(s.key(p), kindAccess).Action == "" {
		text = append(text, para{text: m.p.T("tui.players.op_gives_access"), short: true})
	}
	return text
}

// levelPick chooses the level of an administrator, or of who is going to be one.
type levelPick struct{ name string }

// openLevels begins on the level that /op gives.
func openLevels(m *model, name string) tea.Cmd {
	cmd := m.open(levelPick{name})
	m.popup.item = max(m.roster.list.OpLevel, 1) - 1
	return cmd
}

func (d levelPick) next(m *model) dialog { return whileKnown(m, d) }

func (d levelPick) sheet(m *model) sheet {
	s, dim := &m.roster, m.look.dim.Render
	p, label := s.person(d.name), m.p.T("tui.players.mark")
	choose := func(m *model, i int) tea.Cmd {
		m.close()
		s.mark(d.name, api.PlayerChange{Action: api.Op, Level: i + 1})
		return nil
	}
	sh := sheet{id: "level " + d.name, title: fit(m.p.T("tui.players.level_title", plain(p.Name)), m.width-6),
		list: &pickList{accept: label, clicks: true, enter: choose},
		buttons: []button{
			{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
			{label: label, press: func(m *model) tea.Cmd { return choose(m, m.popupItem()) }},
		}}
	for level := 1; level <= 4; level++ {
		row := pickRow{text: levelName(m, level)}
		switch level {
		case p.Level:
			row.tail = "  " + m.p.T("tui.players.level_now")
		case s.list.OpLevel:
			row.tail = "  " + m.p.T("tui.players.level_op")
		}
		sh.list.rows = append(sh.list.rows, row)
	}
	sh.under = []para{{text: m.p.T("tui.players.can_" + strconv.Itoa(min(m.popupItem(), 3)+1))}}
	if present.OpGivesAccess(s.list) && !p.Listed && s.markOfKind(d.name, kindAccess).Action == "" {
		sh.under = append(sh.under, para{text: m.p.T("tui.players.op_gives_access"), short: true})
	}
	if s.list.Notice {
		sh.under = append(sh.under, para{}, para{text: oneLine(m.p.T("cli.players_notice")), style: dim, spare: true})
	}
	sh.under = append(sh.under, para{})
	return sh
}

// reasonDialog asks for the reason of action, which it can do without. A ban is marked, and a
// kick is for now.
type reasonDialog struct{ name, action string }

func (d reasonDialog) next(m *model) dialog { return whileKnown(m, d) }

func (d reasonDialog) sheet(m *model) sheet {
	s := sheet{id: d.action + " " + d.name, title: fit(m.p.T("tui.players.title_"+d.action, plain(m.roster.person(d.name).Name)), m.width-6), field: m.textFieldOf(1),
		text: []para{{text: m.p.T("tui.players.what_" + d.action), spare: true}, {text: m.p.T("tui.players.reason")}}}
	s.field.cleaned = "tui.players.reason_cleaned"
	s.text = append(s.text, m.refusal()...)
	s.danger = d.action == api.Kick
	s.field.stops = s.danger
	label := "tui.players.mark"
	if s.danger {
		label = "tui.players.kick_yes"
	}
	s.buttons = []button{
		{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
		{label: m.p.T(label), danger: s.danger, press: func(m *model) tea.Cmd {
			reason := strings.TrimSpace(s.field.typed)
			if utf8.RuneCountInString(reason) > api.MaxReason || logs.Sanitize(reason) != reason {
				m.popup.refused = sentence(m.p.T("players.bad_reason", strconv.Itoa(api.MaxReason))) + "."
				return nil
			}
			if d.action == api.Kick {
				return m.roster.kick(m, m.roster.person(d.name).Name, reason)
			}
			m.close()
			m.roster.mark(d.name, api.PlayerChange{Action: d.action, Reason: reason})
			return nil
		}},
	}
	return s
}

// addPlayer asks for the name of somebody, completed with those known. With the whitelist
// on it marks their access; else, or if that is not what they lack, it opens their actions.
type addPlayer struct{}

func openAddPlayer(m *model) tea.Cmd {
	return tea.Batch(m.openText(addPlayer{}, ""), m.console.askKnown(m))
}

func (d addPlayer) next(m *model) dialog { return whileKnown(m, d) }

// names are the known ones that begin as typed, without those who have access already
// where that is what is given.
func (addPlayer) names(m *model, typed string) (all []string) {
	s := &m.roster
	add := func(name string) {
		if len(name) < len(typed) || !strings.EqualFold(name[:len(typed)], typed) || !instance.ValidPlayerName(name) ||
			slices.ContainsFunc(all, func(n string) bool { return strings.EqualFold(n, name) }) ||
			present.WhitelistShown(s.list) && s.after(s.person(name)).Listed {
			return
		}
		all = append(all, name)
	}
	for _, p := range s.list.Players {
		add(p.Name)
	}
	for _, name := range m.console.names(m) {
		add(name)
	}
	slices.SortFunc(all, func(x, y string) int { return strings.Compare(strings.ToLower(x), strings.ToLower(y)) })
	return all
}

func (d addPlayer) sheet(m *model) sheet {
	label, info := "tui.mods.card_add", "tui.players.add_on"
	if !present.WhitelistShown(m.roster.list) {
		label, info = "tui.players.actions", "tui.players.add_off"
	}
	s := sheet{id: "add player", title: m.p.T("tui.players.add_title"), field: m.textFieldOf(1), text: []para{{text: m.p.T(info)}}}
	s.text = append(s.text, m.refusal()...)
	s.buttons = []button{
		{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
		{label: m.p.T(label), press: func(m *model) tea.Cmd { return d.add(m, strings.TrimSpace(s.field.typed), false) }},
	}
	offline := m.roster.list.Offline
	if offline { // first, for Enter: Minecraft may take the other for an account of Mojang, which cannot join
		label = "tui.players.add_offline"
		s.buttons = slices.Insert(s.buttons, 1, button{label: m.p.T(label), press: func(m *model) tea.Cmd { return d.add(m, strings.TrimSpace(s.field.typed), true) }})
		s.text = append(s.text, para{text: m.p.T("tui.players.add_offline_what"), style: m.look.dim.Render, spare: true})
	}
	if names := d.names(m, strings.TrimSpace(s.field.typed)); len(names) > 0 {
		s.list = &pickList{accept: m.p.T(label), clicks: true, enter: func(m *model, i int) tea.Cmd { return d.add(m, names[i], offline) }}
		for _, name := range names {
			s.list.rows = append(s.list.rows, pickRow{text: name})
		}
		s.under = []para{{}}
	}
	return s
}

func (addPlayer) add(m *model, name string, offline bool) tea.Cmd {
	if !instance.ValidPlayerName(name) {
		m.popup.refused = sentence(m.p.T("tui.players.bad_name")) + "."
		return nil
	}
	s := &m.roster
	for _, known := range m.console.names(m) { // as Minecraft writes it
		if !offline && strings.EqualFold(known, name) {
			name = known
		}
	}
	if offline {
		name = s.asOffline(name)
	}
	p := s.person(name)
	s.focus, s.button = s.key(p), 0
	if after := s.after(p); present.WhitelistShown(s.list) && !after.Listed && !after.Banned {
		m.close()
		s.mark(s.focus, api.PlayerChange{Action: api.WhitelistAdd})
		return nil
	}
	return m.open(playerMenu{s.focus})
}
