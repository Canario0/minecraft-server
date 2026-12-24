// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/present"
)

const (
	playerName = 22 // the most columns of a name: those of Minecraft have 16
	playerRole = 32 // what the last column needs for the others to be in line
)

// playersScreen is the tab of the players: who can join, who administers and who is banned.
type playersScreen struct {
	service Players

	list   api.PlayerList
	loaded bool
	err    error // why they could not be read the last time
	asking bool
	asked  time.Time
	gen    int    // only the answer to the last question counts
	seen   string // what the status said of the server when they were asked for: see markOf

	focus  string // the name of who has the focus
	scroll int
	page   int
}

type rosterMsg struct {
	gen  int
	list api.PlayerList
	err  error
}

// open reads them again, as they may have changed while the tab was not seen.
func (s *playersScreen) open(m *model) tea.Cmd { return s.reload(m) }

// refresh reads them again while they are seen: when the status says that something was
// done, and from time to time, as people come and go.
func (s *playersScreen) refresh(m *model) tea.Cmd {
	if m.st.Setup != "" && s.loaded { // they were of a server that is not there any more
		*s = playersScreen{service: s.service, gen: s.gen + 1}
	}
	if m.screen != playersTab || s.asking || markOf(m.st) == s.seen && m.now().Sub(s.asked) < m.t.players {
		return nil
	}
	return s.reload(m)
}

func (s *playersScreen) reload(m *model) tea.Cmd {
	s.gen++
	s.asking, s.asked, s.seen = true, m.now(), markOf(m.st)
	gen, b := s.gen, s.service
	return m.inService(func(ctx context.Context) tea.Msg {
		list, err := b.Players(ctx)
		return rosterMsg{gen: gen, list: list, err: err}
	})
}

func (s *playersScreen) update(m *model, msg rosterMsg) {
	if msg.gen != s.gen {
		return
	}
	s.asking, s.err = false, msg.err
	if msg.err == nil {
		s.list, s.loaded = msg.list, true
		s.index(s.rows(m))
	}
}

// rows are the people as they are shown.
func (s *playersScreen) rows(m *model) []present.PlayerRow { return present.PlayerRows(m.p, s.list) }

// index is where the person with the focus is, wherever their row goes. If they are not
// there any more, the focus goes to the first one.
func (s *playersScreen) index(rows []present.PlayerRow) int {
	if len(rows) == 0 {
		s.focus = ""
		return -1
	}
	i := max(0, slices.IndexFunc(rows, func(p present.PlayerRow) bool { return strings.EqualFold(p.Name, s.focus) }))
	s.focus = rows[i].Name
	return i
}

func (s *playersScreen) do(m *model, a action) tea.Cmd {
	if a == playersBack {
		return m.do(goToTabs)
	}
	rows := s.rows(m)
	i := s.index(rows)
	if i < 0 || !m.online() {
		return nil
	}
	switch a {
	case playerUp:
		i--
	case playerDown:
		i++
	case playerPageUp:
		i -= max(1, s.page)
	case playerPageDn:
		i += max(1, s.page)
	case playerHome:
		i = 0
	case playerEnd:
		i = len(rows) - 1
	}
	s.focus = rows[min(max(i, 0), len(rows)-1)].Name
	return nil
}

// pick is a click on a person, who gets the focus.
func (s *playersScreen) pick(m *model, i int) {
	if rows := s.rows(m); i >= 0 && i < len(rows) {
		s.focus, m.tabbing = rows[i].Name, false
	}
}

func (s *playersScreen) hints(m *model) []hint {
	var hints []hint
	if m.online() && len(s.list.Players) > 0 {
		hints = append(hints, hint{key: playersKeys.pair(playerUp, playerDown), label: m.p.T("tui.move"), do: playerDown, keep: true})
	}
	hints = append(hints, m.escapeHint()...)
	return append(hints,
		hint{key: m.tabSpan(playersKeys), label: m.p.T("tui.tabs"), do: goToTabs},
		everywhereKeys.hint(toggleMouse, m.mouseLabel()),
		everywhereKeys.hint(openMenu, m.p.T("tui.server")),
		alwaysKeys.hint(quit, m.p.T("tui.quit")),
	)
}

// view shows how the whitelist is, what could not be known, and then the people.
func (s *playersScreen) view(m *model, w, h int) (title string, b block) {
	title = m.p.T("cli.players")
	switch {
	case !m.online():
		return title, m.problem(w)
	case !s.loaded && s.err != nil:
		m.marked(&b, m.look.red.Render("✗"), sentence(m.explain(s.err)), w)
		return title, b
	case !s.loaded:
		b.add(m.look.dim.Render(m.p.T("tui.loading")))
		return title, b
	}
	top, notice := s.above(m, w, false), []string(nil)
	if present.LevelsNotice(s.list) {
		notice = wrap(oneLine(m.p.T("cli.players_notice")), w)
	}
	// The people matter more than what is around them.
	list := func() int { return h - len(top.rows) - len(notice) }
	if list() < 3 {
		notice = nil
	}
	if list() < 3 {
		top = s.above(m, w, true)
	}
	if list() < 3 {
		top.crop(max(0, h-3))
	}
	room := max(0, list())
	s.page = max(1, room-2)
	b.place(top, 0)
	if room > 0 {
		b.place(m.scroll(s.table(m, w), room, &s.scroll, true), 0)
	}
	for len(b.rows) < h-len(notice) { // it goes at the foot of the box
		b.add("")
	}
	for _, row := range notice {
		b.add(m.look.dim.Render(row))
	}
	return title, b
}

// above is how the whitelist is, and what could not be read. brief is for little room.
func (s *playersScreen) above(m *model, w int, brief bool) (b block) {
	whitelist := m.p.T(present.WhitelistKey(s.list))
	if brief {
		whitelist, _, _ = strings.Cut(whitelist, "\n")
	}
	whitelist = oneLine(whitelist)
	b.write(passage{id: whitelist, text: whitelist}, paragraph(whitelist, w), "", unstyled)
	if s.err != nil { // the last time they were read
		m.marked(&b, m.look.red.Render("✗"), sentence(m.explain(s.err)), w)
	}
	for _, p := range s.list.Problems {
		m.marked(&b, m.look.yellow.Render("!"), sentence(bounded(m.p.M(p))), w)
	}
	if !s.list.OnlineKnown {
		m.marked(&b, m.look.yellow.Render("!"), m.p.T("cli.players_online_unknown"), w)
	}
	return b
}

// table is a row for each person, in columns where they fit.
func (s *playersScreen) table(m *model, w int) (b block) {
	rows := s.rows(m)
	if len(rows) == 0 {
		if len(s.list.Problems) == 0 { // or somebody may be in what could not be read
			b.add(m.look.dim.Render(fit(m.p.T("cli.players_none"), w)))
		}
		return b
	}
	var widths [4]int
	for i := range rows {
		cells := &rows[i].Cells
		for c := range cells {
			cells[c] = bounded(cells[c])
			widths[c] = max(widths[c], width(cells[c]))
		}
	}
	widths[0], widths[3] = min(widths[0], playerName), min(widths[3], playerRole)
	columns := 2 // the lead
	for _, n := range widths {
		if n > 0 {
			columns += n + 2
		}
	}
	inLine := columns-2 <= w // nothing goes after the last one
	for i, p := range rows {
		s.row(m, &b, i, p, widths, inLine, w)
	}
	return b
}

// row adds a person. Where the columns do not fit it only has what there is to say of them,
// so that less of it is cut.
func (s *playersScreen) row(m *model, b *block, i int, p present.PlayerRow, widths [4]int, inLine bool, w int) {
	focused := p.Name == s.focus && !m.tabbing && m.popup == nil
	lead, name, after := "  ", fit(p.Cells[0], playerName), " "
	if focused { // without colours the brackets say where the focus is
		lead = m.look.cyan.Render("▸") + " "
		if m.look.plainButtons {
			lead, after = "▸[", "]"
		}
		name = m.look.bold.Render(name)
	}
	line := lead + name + after
	if inLine {
		line = pad(line, 2+widths[0]+1)
	}
	for c := 1; c < len(p.Cells); c++ {
		switch text := p.Cells[c]; {
		case inLine && c < 3 && widths[c] > 0:
			line += " " + pad(text, widths[c]) + " "
		case text != "":
			line += " " + text + " "
		}
	}
	line = strings.TrimRight(fit(strings.TrimRight(line, " "), w), " ")
	if p.Known && !focused {
		line = m.look.dim.Render(line)
	}
	y := len(b.rows)
	b.add(line)
	b.zones = append(b.zones, zone{y: y, text: ansi.Strip(line), do: pickPlayer, button: i})
	if focused {
		b.cursor = underline(2, y)
	}
}
