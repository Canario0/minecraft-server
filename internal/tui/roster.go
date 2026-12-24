// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"slices"
	"strconv"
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
	at     int    // the row that they had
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
// there any more, the focus goes to who takes their place, or to the last one.
func (s *playersScreen) index(rows []present.PlayerRow) int {
	if len(rows) == 0 {
		s.focus, s.at = "", 0
		return -1
	}
	i := slices.IndexFunc(rows, func(p present.PlayerRow) bool { return strings.EqualFold(p.Name, s.focus) })
	if i < 0 {
		i = min(s.at, len(rows)-1)
	}
	s.focus, s.at = rows[i].Name, i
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
	i = min(max(i, 0), len(rows)-1)
	s.focus, s.at = rows[i].Name, i
	return nil
}

// pick is a click on a person, who gets the focus.
func (s *playersScreen) pick(m *model, i int) {
	if rows := s.rows(m); i >= 0 && i < len(rows) {
		s.focus, s.at, m.tabbing = rows[i].Name, i, false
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
	top, people := s.above(m, w), s.table(m, w)
	var notice []string
	if present.LevelsNotice(s.list) {
		notice = wrap(oneLine(m.p.T("cli.players_notice")), w)
	}
	// Some of the people matter more than what is around them, and only take what they need.
	least := min(3, len(people.rows))
	if h-len(top.rows)-len(notice) < least {
		notice = nil
	}
	if h-len(top.rows) < least {
		top = s.brief(m, w, h-least)
	}
	room := max(0, h-len(top.rows)-len(notice))
	s.page = max(1, room-2)
	b.place(top, 0)
	if room > 0 {
		b.place(m.scroll(people, room, &s.scroll, true), 0)
	}
	for len(b.rows) < h-len(notice) { // it goes at the foot of the box
		b.add("")
	}
	for _, row := range notice {
		b.add(m.look.dim.Render(row))
	}
	return title, b
}

// above is how the whitelist is, and what could not be read.
func (s *playersScreen) above(m *model, w int) (b block) {
	whitelist := oneLine(m.p.T(present.WhitelistKey(s.list)))
	b.write(passage{id: whitelist, text: whitelist}, paragraph(whitelist, w), "", unstyled)
	for _, n := range s.warnings(m) {
		m.marked(&b, n.mark, n.text, w)
	}
	return b
}

// brief is above in h rows: first a row for each warning, with the files that cannot be read
// in one, and then what fits of how the whitelist is.
func (s *playersScreen) brief(m *model, w, h int) (b block) {
	warnings := s.warnings(m)
	if n := len(s.list.Problems); n > 1 {
		files := para{mark: m.look.yellow.Render("!"), text: m.p.T("tui.players.unread", strconv.Itoa(n))}
		first := btoi(s.err != nil)
		warnings = slices.Replace(warnings, first, first+n, files)
	}
	for _, n := range warnings {
		b.add(n.mark + " " + fit(n.text, w-2))
	}
	rows := wrap(oneLine(m.p.T(present.WhitelistKey(s.list))), w)
	if left := max(0, h-len(b.rows)); left > 0 && left < len(rows) {
		rows[left-1] = fit(rows[left-1]+" "+rows[left], w) // it does not fit, so it ends in "…"
	}
	b.add(rows...)
	b.crop(h)
	return b
}

// warnings are why they could not be read the last time, the files that cannot be, and
// that it is not known who plays.
func (s *playersScreen) warnings(m *model) (all []para) {
	if s.err != nil {
		all = append(all, para{mark: m.look.red.Render("✗"), text: sentence(m.explain(s.err))})
	}
	yellow := m.look.yellow.Render("!")
	for _, p := range s.list.Problems {
		all = append(all, para{mark: yellow, text: sentence(bounded(m.p.M(p)))})
	}
	if !s.list.OnlineKnown {
		all = append(all, para{mark: yellow, text: m.p.T("cli.players_online_unknown")})
	}
	return all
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
