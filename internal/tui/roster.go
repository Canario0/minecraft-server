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
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/roster"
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

	focus  string // who has the focus: see key
	at     int    // the row that they had
	button int    // of the buttons, from 1; 0 if the focus is on the list
	scroll int
	page   int

	loader   string             // of the server that they are of
	offlines map[string]string  // the names of the offline accounts asked for, by key
	changes  []api.PlayerChange // marked and not applied: at most one of each kind for each person
	dropped  []string           // the names of those taken out as somebody else did them, until the next mark
	failed   []i18n.Message     // why the last changes applied were not done, while they are marked and until the next ones
	unseen   bool               // they do not fit whole over the list
	applying *opRun             // until the list is read after it: what it does is not said to be so already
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
	if s.loaded && (m.st.Setup != "" || m.st.Loader != s.loader) { // they were of a server that is not there any more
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

func (s *playersScreen) update(m *model, msg rosterMsg) tea.Cmd {
	if msg.gen != s.gen {
		return nil
	}
	s.asking, s.err = false, msg.err
	if msg.err != nil {
		return nil
	}
	was := s.list
	s.list, s.loaded, s.loader = msg.list, true, m.st.Loader
	for _, p := range s.list.Players { // what is marked for them stays theirs if they leave the list
		if s.offline(p) {
			s.asOffline(p.Name)
		}
	}
	s.keepInStep()
	if s.applying != nil {
		s.dropped = nil
		if s.applying.over {
			if s.applying.err == nil { // another account with the name may still have what was taken away
				s.changes = slices.DeleteFunc(s.changes, func(c api.PlayerChange) bool { return slices.Contains(s.applying.players, c) })
			}
			s.applying = nil
		}
	}
	s.index(s.rows(m))
	return s.askAgain(m, was)
}

// rows are the people as they are shown. Who is not in the list has a row, the last ones,
// while something is marked for them.
func (s *playersScreen) rows(m *model) []present.PlayerRow {
	rows := present.PlayerRows(m.p, s.list)
	for _, c := range s.changes {
		if !slices.ContainsFunc(rows, func(p present.PlayerRow) bool { return strings.EqualFold(s.marker(p.Player), s.accountOf(c)) }) {
			rows = append(rows, s.newRow(c))
		}
	}
	return rows
}

// newRow is who c is for, when nothing else is known of them.
func (s *playersScreen) newRow(c api.PlayerChange) present.PlayerRow {
	row := present.PlayerRow{Player: api.Player{Name: c.Name}, Cells: [4]string{c.Name}}
	if c.Offline {
		row.UUID, row.Cells[3] = s.accountOf(c), "offline"
	}
	return row
}

// index is where the person with the focus is, wherever their row goes. If they are not
// there any more, the focus goes to who takes their place, or to the last one.
func (s *playersScreen) index(rows []present.PlayerRow) int {
	if len(rows) == 0 {
		s.focus, s.at = "", 0
		return -1
	}
	who := s.person(s.focus)
	i := slices.IndexFunc(rows, func(p present.PlayerRow) bool { return p.Player == who })
	if i < 0 {
		i = min(s.at, len(rows)-1)
	}
	s.focus, s.at = s.key(rows[i].Player), i
	return i
}

// key is the row of p: their name, or their account if it is an offline one or others have that name.
func (s *playersScreen) key(p api.Player) string {
	if p.UUID != "" && slices.ContainsFunc(s.list.Players, func(o api.Player) bool { return o.UUID != p.UUID && strings.EqualFold(o.Name, p.Name) }) {
		return strings.ToLower(p.UUID)
	}
	return s.marker(p)
}

// marker is whose marks p has: those of a name, whoever has it, or of an offline account.
func (s *playersScreen) marker(p api.Player) string {
	if s.offline(p) {
		return strings.ToLower(p.UUID)
	}
	return p.Name
}

// accountOf is the marker of who c is for.
func (s *playersScreen) accountOf(c api.PlayerChange) string {
	if c.Offline {
		return roster.OfflineUUID(c.Name)
	}
	return s.marker(s.person(c.Name))
}

// offline is whether p is the account that this server makes from their name. The commands
// may take another one for them until they join, so what is marked says so.
func (s *playersScreen) offline(p api.Player) bool {
	return s.list.Offline && strings.EqualFold(p.UUID, roster.OfflineUUID(p.Name))
}

// asOffline is the key of the offline account of name, which may be in no list.
func (s *playersScreen) asOffline(name string) string {
	key := roster.OfflineUUID(name)
	if s.offlines == nil {
		s.offlines = map[string]string{}
	}
	s.offlines[key] = name
	return key
}

// turnsOffline is whether an offline account is marked to take the place of p.
func (s *playersScreen) turnsOffline(p api.Player) bool {
	return !s.offline(p) && slices.ContainsFunc(s.changes, func(c api.PlayerChange) bool {
		return c.Offline && strings.EqualFold(c.Name, p.Name) && (c.Action == api.WhitelistAdd && p.Listed || c.Action == api.Op && p.Level > 0 || c.Action == api.Ban && p.Banned)
	})
}

// buttons are the actions of the tab, in the order of Tab.
func (s *playersScreen) buttons(m *model) (all []tabButton) {
	if !m.online() || !s.loaded {
		return nil
	}
	if len(s.changes) > 0 && s.free(m) {
		all = append(all, tabButton{m.p.T("tui.updates.apply"), func(m *model) tea.Cmd { return s.planMarks(m, false) }})
	}
	if len(s.changes) > 0 {
		all = append(all, tabButton{m.p.T("tui.marks.discard"), func(m *model) tea.Cmd { return m.open(discardAsk{s}) }})
	}
	all = append(all, tabButton{m.p.T("tui.marks.add"), openAddPlayer})
	if len(s.failed) > 0 && s.unseen { // the last, so that the focus is not on another when it comes
		all = append(all, tabButton{m.p.T("tui.players.why"), func(m *model) tea.Cmd { return m.open(whyNot{}) }})
	}
	return all
}

func (s *playersScreen) do(m *model, a action) tea.Cmd {
	if !m.online() && a != playersBack {
		return nil
	}
	buttons := s.buttons(m)
	s.button = min(s.button, len(buttons))
	switch a {
	case leavePlayerButtons:
		s.button = 0
	case playersBack:
		if s.button == 0 {
			return m.do(goToTabs)
		}
		s.button--
	case playersZone:
		s.button = min(len(buttons), s.button+1)
	case playerLeft:
		if s.button > 1 {
			s.button--
		}
	case playerRight:
		if s.button > 0 {
			s.button = min(len(buttons), s.button+1)
		}
	case playerEnter, playerPress:
		if s.button > 0 {
			return buttons[s.button-1].press(m)
		}
		if a == playerEnter && s.index(s.rows(m)) >= 0 {
			return m.open(playerMenu{s.focus})
		}
	default:
		s.move(m, a)
	}
	return nil
}

// move takes the focus along the people.
func (s *playersScreen) move(m *model, a action) {
	s.button = 0 // ↑↓ never stay on a button
	rows := s.rows(m)
	i := s.index(rows)
	if i < 0 {
		return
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
	s.focus, s.at = s.key(rows[i].Player), i
}

// pick is a click on a person: the focus, and Enter.
func (s *playersScreen) pick(m *model, i int) tea.Cmd {
	rows := s.rows(m)
	if i < 0 || i >= len(rows) {
		return nil
	}
	s.focus, s.at, s.button, m.tabbing = s.key(rows[i].Player), i, 0, false
	return s.do(m, playerEnter)
}

// clicked is a click on a button: the same as the focus on it and Enter.
func (s *playersScreen) clicked(m *model, i int) tea.Cmd {
	m.tabbing, s.button = false, i
	return s.do(m, playerEnter)
}

func (s *playersScreen) hints(m *model) []hint {
	var hints []hint
	buttons, people := s.buttons(m), m.online() && len(s.rows(m)) > 0
	switch {
	case s.button > 0 && s.button <= len(buttons):
		hints = append(hints, playersKeys.hint(playerEnter, buttons[s.button-1].label).kept())
	case people:
		hints = append(hints, playersKeys.hint(playerEnter, m.p.T("tui.popup.open")).kept())
	}
	hints = append(hints, m.escapeHint()...)
	if len(buttons) > 0 && s.button == 0 {
		hints = append(hints, playersKeys.hint(playersZone, buttons[0].label).kept())
	}
	if len(buttons) > 1 && s.button > 0 {
		hints = append(hints, hint{key: playersKeys.pair(playerLeft, playerRight), label: m.p.T("tui.popup.choose"), do: playerRight, keep: true})
	}
	if people {
		hints = append(hints, hint{key: playersKeys.pair(playerUp, playerDown), label: m.p.T("tui.move"), do: playerDown, keep: true})
	}
	return append(hints,
		hint{key: m.tabSpan(playersKeys), label: m.p.T("tui.tabs"), do: goToTabs},
		everywhereKeys.hint(toggleMouse, m.mouseLabel()),
		everywhereKeys.hint(openMenu, m.p.T("tui.server")),
		alwaysKeys.hint(quit, m.p.T("tui.quit")),
	)
}

// view shows how the whitelist is, what could not be known, and then the people, over the
// row of the changes marked and the buttons.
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
	people := s.table(m, w)
	s.unseen = false
	top, notice, foot := s.around(m, w, h, len(people.rows))
	if s.unseen = !s.saysWhy(m, top); s.unseen {
		top, notice, foot = s.around(m, w, h, len(people.rows))
	}
	s.button = min(s.button, len(s.buttons(m)))
	h -= len(foot.rows)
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
	b.place(foot, 0)
	return title, b
}

// around is what goes over the people and under them, in h rows with them.
func (s *playersScreen) around(m *model, w, h, people int) (top block, notice []string, foot block) {
	foot = s.foot(m, w, h)
	h -= len(foot.rows)
	top = s.above(m, w)
	if present.LevelsNotice(s.list) {
		notice = wrap(oneLine(m.p.T("cli.players_notice")), w)
	}
	// Some of the people matter more than what is around them, and only take what they need.
	least := min(3, people)
	if h-len(top.rows)-len(notice) < least {
		notice = nil
	}
	if h-len(top.rows) < least {
		signs := 1 + btoi(s.err != nil) + btoi(m.inMaintenance()) + btoi(len(s.failed) > 0) + btoi(len(s.list.Problems) > 0) + btoi(!s.list.OnlineKnown)
		top = s.brief(m, w, max(h-least, min(signs, h-btoi(least > 0))))
	}
	return top, notice, foot
}

// saysWhy is whether each of the reasons is whole in top.
func (s *playersScreen) saysWhy(m *model, top block) bool {
	words := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	said := words(ansi.Strip(strings.Join(top.rows, " ")))
	return !slices.ContainsFunc(s.failed, func(f i18n.Message) bool { return !strings.Contains(said, words(m.aboutPlayer(f))) })
}

// foot is the row of the changes marked and the buttons, in the rows that they can ever need
// of the h that there are, so that the list does not move when something is marked. In little
// room they only have those that they need now. The place of the button for the reasons is kept
// only while there are some: it can be a row more, and they move the list as they come.
func (s *playersScreen) foot(m *model, w, h int) (b block) {
	const list = 6 // the rows that the list and what is over it need
	buttons := s.buttons(m)
	row := m.tabButtonRow(buttons, s.button, playerButton, w)
	most := []tabButton{{label: m.p.T("tui.updates.apply")}, {label: m.p.T("tui.marks.discard")}, {label: m.p.T("tui.marks.add")}}
	if len(s.failed) > 0 {
		most = append(most, tabButton{label: m.p.T("tui.players.why")})
	}
	all := m.tabButtonRow(most, 0, none, w)
	room := h - list - 1 - len(all.rows)
	if room > 0 {
		b.add(separator)
	}
	if room >= 0 || len(s.changes)+len(s.dropped) > 0 {
		b.add(s.marked(m, w))
	}
	empty := len(all.rows) - len(row.rows)
	b.place(row, 0)
	for range empty * btoi(room >= 0) {
		b.add("")
	}
	return b
}

// marked is the row of the changes marked, of those that were done meanwhile, or of how to
// mark them.
func (s *playersScreen) marked(m *model, w int) string {
	dropped := ""
	if len(s.dropped) > 0 {
		dropped = m.p.T("tui.players.dropped", strings.Join(s.dropped, ", "))
	}
	_, said := s.unapplied(m)
	return m.markRow(said, dropped, m.p.T("tui.players.nothing_marked"), w)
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

// brief is above in h rows: first a row for each warning, or more if there is room, with the
// changes that failed in one, and the files that cannot be read in another, and then what fits of how the whitelist is.
func (s *playersScreen) brief(m *model, w, h int) (b block) {
	warnings, first := s.warnings(m), btoi(s.err != nil)+btoi(m.inMaintenance())
	inOne := func(n int, mark, key string) {
		if n > 1 {
			warnings = slices.Replace(warnings, first, first+n, para{mark: mark, text: m.p.T(key, strconv.Itoa(n))})
		}
		first += min(n, 1)
	}
	inOne(len(s.failed), m.look.red.Render("✗"), "tui.players.failed")
	inOne(len(s.list.Problems), m.look.yellow.Render("!"), "tui.players.unread")
	rows := wrap(oneLine(m.p.T(present.WhitelistKey(s.list))), w)
	spare := max(0, h-len(warnings)-len(rows))
	if m.inMaintenance() { // that it does not count yet is worth more than how it is
		spare = max(0, h-len(warnings)-1)
	}
	for _, n := range warnings {
		said := wrap(n.text, w-2)
		if len(said) > 1+spare {
			said = append(said[:spare], fit(strings.Join(said[spare:], " "), w-2))
		}
		spare -= len(said) - 1
		for i, row := range said {
			b.add([]string{n.mark, " "}[min(i, 1)] + " " + row)
		}
	}
	if left := max(0, h-len(b.rows)); left > 0 && left < len(rows) {
		rows[left-1] = fit(rows[left-1]+" "+rows[left], w) // it does not fit, so it ends in "…"
	}
	b.add(rows...)
	b.crop(h)
	return b
}

// warnings are why they could not be read the last time, that the whitelist waits for the
// maintenance, the changes that failed, the files that cannot be, and that it is not known who
// plays.
func (s *playersScreen) warnings(m *model) (all []para) {
	if s.err != nil {
		all = append(all, para{mark: m.look.red.Render("✗"), text: sentence(m.explain(s.err))})
	}
	if m.inMaintenance() {
		all = append(all, para{mark: m.look.yellow.Render("◆"), text: m.p.T("tui.maintenance.whitelist_waits")})
	}
	for _, f := range s.failed {
		all = append(all, para{mark: m.look.red.Render("✗"), text: bounded(m.aboutPlayer(f))})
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
	s.index(rows)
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
	focused := i == s.at && s.button == 0 && !m.tabbing && m.popup == nil
	lead, name, after := "  ", fit(p.Cells[0], playerName), " "
	if focused { // without colours the brackets say where the focus is
		lead = m.look.cyan.Render("▸") + " "
		if m.look.plainButtons {
			lead, after = "▸[", "]"
		}
		name = m.look.bold.Render(name)
	}
	who := strings.TrimRight(lead+name+after, " ")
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
	marks := ""
	for _, c := range s.marks(s.marker(p.Player)) {
		marks += " " + m.look.yellow.Render("["+markWord(m, c)+"]")
	}
	if s.turnsOffline(p.Player) {
		marks += " " + m.look.yellow.Render("[offline]")
	}
	if marks == "" || width(line+marks) > w { // first who it is, then what is marked, then the rest
		line = strings.TrimRight(line, " ")
		if room := w - width(marks); room > width(who)+2 || width(line) <= room {
			line = strings.TrimRight(fit(line, room), " ")
		} else {
			line = who
		}
	}
	if p.Known && !focused {
		line = m.look.dim.Render(line)
	}
	line = fit(line+marks, w)
	y := len(b.rows)
	b.add(line)
	b.zones = append(b.zones, zone{y: y, text: ansi.Strip(line), do: pickPlayer, button: i})
	if focused {
		b.cursor = underline(2, y)
	}
}

// The kinds of changes: of each, a person has at most one marked.
const (
	kindAccess = 1 + iota
	kindAdmin
	kindBan
)

func kindOf(action string) int {
	switch action {
	case api.WhitelistAdd, api.WhitelistRemove:
		return kindAccess
	case api.Op, api.Deop:
		return kindAdmin
	}
	return kindBan
}

// person is what the list says of name, or of a key: nothing else, if they are not in it.
func (s *playersScreen) person(name string) api.Player {
	named := func(p api.Player) bool { return strings.EqualFold(p.Name, name) }
	i := slices.IndexFunc(s.list.Players, func(p api.Player) bool {
		return p.UUID != "" && strings.EqualFold(p.UUID, name) || named(p) && !s.offline(p)
	})
	if i < 0 {
		i = slices.IndexFunc(s.list.Players, named)
	}
	if i < 0 {
		if exact, ok := s.offlines[name]; ok {
			return api.Player{Name: exact, UUID: name}
		}
		return api.Player{Name: name}
	}
	return s.list.Players[i]
}

// marks are the changes marked for name, or for a key.
func (s *playersScreen) marks(name string) (all []api.PlayerChange) {
	key := s.marker(s.person(name))
	for _, c := range s.changes {
		if strings.EqualFold(s.accountOf(c), key) {
			all = append(all, c)
		}
	}
	return all
}

// markOfKind is the change of a kind marked for name, or one without an action.
func (s *playersScreen) markOfKind(name string, kind int) (none api.PlayerChange) {
	for _, c := range s.marks(name) {
		if kindOf(c.Action) == kind {
			return c
		}
	}
	return none
}

// mark marks c for name, in the place of the one of its kind; or only takes that out, if it
// is already so, and says it. A ban takes the place of all of them.
func (s *playersScreen) mark(name string, c api.PlayerChange) {
	p := s.person(name)
	c.Name, c.Offline, s.focus = p.Name, s.offline(p), s.key(p) // who is not in the list gets a row, and the focus
	already := s.already(c)
	s.takeOut(name, func(a string) bool { return kindOf(a) == kindOf(c.Action) || c.Action == api.Ban && !already })
	if !already {
		s.putIn(c)
	}
	s.keepInStep() // only now: without the new level, there may be no access to take away
	s.dropped = nil
	if already {
		s.dropped = []string{plain(p.Name)}
	}
}

// unmarkOffline undoes what is given to the offline accounts of name.
func (s *playersScreen) unmarkOffline(name string) {
	for _, c := range slices.Clone(s.changes) {
		if c.Offline && strings.EqualFold(c.Name, name) {
			s.unmark(s.accountOf(c), given)
		}
	}
}

// putIn adds c, which has the place of no other.
func (s *playersScreen) putIn(c api.PlayerChange) {
	at := len(s.changes)
	if c.Action == api.Op { // it may give access too: if that is to be taken away, it has to be after
		if i := slices.IndexFunc(s.changes, func(o api.PlayerChange) bool {
			return o.Action == api.WhitelistRemove && strings.EqualFold(s.accountOf(o), s.accountOf(c))
		}); i >= 0 {
			at = i
		}
	}
	s.changes = slices.Insert(s.changes, at, c)
}

// unmark is to undo the marks of name whose action is one of those.
func (s *playersScreen) unmark(name string, those func(action string) bool) {
	s.takeOut(name, those)
	s.keepInStep()
	s.dropped = nil
}

// takeOut takes out the marks of name whose action is one of those, and the ones that made no
// sense without them.
func (s *playersScreen) takeOut(name string, those func(action string) bool) {
	key := s.marker(s.person(name))
	unpardoned := s.markOfKind(name, kindBan).Action == api.Pardon && those(api.Pardon) && s.person(name).Banned
	s.changes = slices.DeleteFunc(s.changes, func(c api.PlayerChange) bool {
		given := c.Action == api.Op || c.Action == api.WhitelistAdd // nothing is, to who is banned
		return strings.EqualFold(s.accountOf(c), key) && (those(c.Action) || unpardoned && given)
	})
}

// already is whether c would change nothing, whichever account with that name it reaches.
func (s *playersScreen) already(c api.PlayerChange) bool {
	who := s.accountOf(c)
	return s.alreadyOf(s.person(who), c) &&
		!slices.ContainsFunc(s.list.Players, func(p api.Player) bool { return strings.EqualFold(s.marker(p), who) && !s.alreadyOf(p, c) })
}

// alreadyOf is already for p. Of a file that cannot be read it is not known.
func (s *playersScreen) alreadyOf(p api.Player, c api.PlayerChange) bool {
	file, so := roster.BansFile, p.Banned == (c.Action == api.Ban)
	switch c.Action {
	case api.WhitelistAdd, api.WhitelistRemove:
		file, so = roster.WhitelistFile, p.Listed == (c.Action == api.WhitelistAdd)
		if c.Action == api.WhitelistRemove && !s.list.Maintenance && s.markOfKind(s.accountOf(c), kindAdmin).Action == api.Op {
			so = false // the level gives it, if the whitelist is on by then
		}
	case api.Op:
		file, so = roster.OpsFile, p.Level == c.Level
	case api.Deop:
		file, so = roster.OpsFile, p.Level == 0
	}
	return so && !present.Unread(s.list, file)
}

// keepInStep takes out the changes that are already so, and names each person once. One by
// one, as without a level there may be no access to take away. The reasons of who has none
// left go too.
func (s *playersScreen) keepInStep() {
	for i := slices.IndexFunc(s.changes, s.already); i >= 0; i = slices.IndexFunc(s.changes, s.already) {
		if name := plain(s.changes[i].Name); !slices.Contains(s.dropped, name) {
			s.dropped = append(s.dropped, name)
		}
		s.changes = slices.Delete(s.changes, i, i+1)
	}
	s.failed = slices.DeleteFunc(s.failed, func(f i18n.Message) bool {
		return len(f.Args) > 0 && !slices.ContainsFunc(s.changes, func(c api.PlayerChange) bool { return strings.EqualFold(c.Name, f.Args[0]) })
	})
}

// after is p once what is marked for them is applied.
func (s *playersScreen) after(p api.Player) api.Player {
	for _, c := range s.marks(s.marker(p)) {
		switch c.Action {
		case api.WhitelistAdd, api.WhitelistRemove:
			p.Listed = c.Action == api.WhitelistAdd
		case api.Op:
			p.Level, p.Listed = c.Level, p.Listed || present.OpGivesAccess(s.list) // as the service does
		case api.Deop:
			p.Level = 0
		case api.Ban, api.Pardon:
			p.Banned, p.BanReason = c.Action == api.Ban, c.Reason
		}
	}
	return p
}

func (s *playersScreen) unapplied(m *model) (string, []string) {
	said := make([]string, len(s.changes))
	for i, c := range s.changes {
		said[i] = plain(c.Name) + ": " + saidMark(m, c) + ofAccount(c)
	}
	return "tui.players.unapplied", said
}

func (s *playersScreen) discard() { s.changes, s.dropped, s.failed, s.button = nil, nil, nil, 0 }

// ofAccount tells an offline account after its name, or after what is done with it.
func ofAccount(c api.PlayerChange) string {
	if c.Offline {
		return " (offline)"
	}
	return ""
}

// markWord is a change in the row of its person.
func markWord(m *model, c api.PlayerChange) string {
	switch c.Action {
	case api.WhitelistAdd:
		return m.p.T("cli.players_listed")
	case api.Op:
		return levelName(m, c.Level)
	}
	return m.p.T("tui.players.mark_" + c.Action)
}

// saidMark is markWord with the reason, if it has one.
func saidMark(m *model, c api.PlayerChange) string {
	if c.Reason != "" {
		return m.p.T("tui.players.mark_reason", markWord(m, c), plain(c.Reason))
	}
	return markWord(m, c)
}

// levelName is a level from 1 to 4: moderator (1).
func levelName(m *model, level int) string {
	n := strconv.Itoa(level)
	return m.p.T("cli.players_level_"+n) + " (" + n + ")"
}
