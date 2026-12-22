package tui

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/state"
)

const (
	modsCall     = time.Minute // the most that reading the mods takes: the service reads each jar
	modName      = 22          // the most columns of a name in the table
	modVersion   = 11          // and of a version
	planRows     = 3           // the rows under the list for what the changes marked would do
	shownMost    = 300         // the most columns of anything that a jar or Modrinth says
	versionsMost = 8           // the games shown of a mod
)

// modsScreen is the tab of the mods, or the plugins. The changes marked here are only in it:
// the service keeps none, and they go when the panel does.
type modsScreen struct {
	list   api.Mods
	loaded bool
	err    error // why they could not be read the last time
	asking bool
	gen    int    // only the answer to the last question counts
	seen   string // what the status said of the server when they were read: see markOf

	focus  string // the file of the mod with the focus
	button int    // of the buttons, from 1; 0 if the focus is on the list
	scroll int
	page   int

	changes  []state.ModChange // marked and not applied, one for each jar at most
	plan     *api.ModsPlan     // what they would do, once the service says it
	planErr  error
	planning bool
	planGen  int

	found map[string]state.ModUpdate // what a check found now, by file

	free *api.FreeOffer // what makes room, after a change that lacked it; why is what it said
	why  string
}

type (
	modsMsg struct {
		gen  int
		list api.Mods
		err  error
	}
	modsPlanMsg struct {
		gen  int
		plan api.ModsPlan
		err  error
	}
	modCheckMsg struct {
		d   *modCheck
		c   api.ModCheck
		err error
	}
	modVersionsMsg struct {
		d   *modVersions
		v   api.ModVersions
		err error
	}
)

// modsName is what the tab is called: Plugins with Paper.
func (m *model) modsName() string {
	if m.st.Loader == "paper" {
		return m.p.T("tui.plugins")
	}
	return m.p.T("tui.mods")
}

// open reads them again, as they may have changed while the tab was not seen.
func (s *modsScreen) open(m *model) tea.Cmd { return s.reload(m) }

// markOf changes when the mods may have: something was done to the server, or there was a look.
func markOf(st api.Status) string {
	mark := st.Loader + " " + st.GameVersion
	if len(st.History) > 0 {
		e := st.History[0]
		mark += " " + e.At.String() + " " + e.Action + " " + strconv.Itoa(e.Count)
	}
	if st.Updates != nil {
		mark += " " + st.Updates.Checked.String()
	}
	return mark
}

// refresh reads them first for the summary, and again when the status says that they may
// have changed and they are seen. Without a server there are none, nor changes marked.
func (s *modsScreen) refresh(m *model) tea.Cmd {
	if m.st.Setup != "" {
		*s = modsScreen{}
	}
	if !m.hasMods() {
		return nil
	}
	mark := markOf(m.st)
	changed := mark != s.seen
	s.seen = mark
	seen := m.screen == modsTab || m.screen == summary
	switch {
	case s.asking:
	case !s.loaded && s.err == nil, changed && seen, s.err != nil && m.screen == modsTab:
		return s.reload(m)
	}
	return nil
}

func (s *modsScreen) reload(m *model) tea.Cmd {
	s.gen++
	s.asking = true
	gen, b := s.gen, m.b
	return m.inServiceFor(modsCall, func(ctx context.Context) tea.Msg {
		list, err := b.Mods(ctx)
		return modsMsg{gen: gen, list: list, err: err}
	})
}

func (s *modsScreen) update(m *model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case modsMsg:
		if msg.gen != s.gen {
			return nil
		}
		s.asking = false
		if msg.err != nil {
			s.err = msg.err
			return nil
		}
		s.list, s.err, s.loaded = msg.list, nil, true
		for file := range s.found {
			if _, ok := s.find(file); !ok {
				delete(s.found, file)
			}
		}
		s.index()
		return s.replan(m) // the folder may not be what the plan was made with
	case modsPlanMsg:
		if msg.gen == s.planGen {
			s.planning, s.planErr = false, msg.err
			if msg.err == nil {
				s.plan = &msg.plan
			}
		}
	case modCheckMsg:
		msg.d.got(m, msg)
	case modVersionsMsg:
		msg.d.got(msg)
	}
	return nil
}

func (s *modsScreen) find(file string) (api.Mod, bool) {
	i := slices.IndexFunc(s.list.Installed, func(j api.Mod) bool { return j.File == file })
	if i < 0 {
		return api.Mod{}, false
	}
	return s.list.Installed[i], true
}

// index is where the focus is among the mods. If it is nowhere, it goes to the first one.
func (s *modsScreen) index() int {
	all := s.list.Installed
	if len(all) == 0 {
		s.focus = ""
		return -1
	}
	i := slices.IndexFunc(all, func(j api.Mod) bool { return j.File == s.focus })
	if i < 0 {
		i, s.focus = 0, all[0].File
	}
	return i
}

// pending is the change marked for a jar, if there is one.
func (s *modsScreen) pending(file string) (state.ModChange, bool) {
	i := slices.IndexFunc(s.changes, func(c state.ModChange) bool { return c.File == file })
	if i < 0 {
		return state.ModChange{}, false
	}
	return s.changes[i], true
}

// nameOf is how a jar is called: by its file, if there is another of the same mod.
func nameOf(j api.Mod) string {
	if j.Copy || j.Name == "" {
		return plain(j.File)
	}
	return plain(j.Name)
}

// markAs marks action for a jar, instead of the change that it had.
func (s *modsScreen) markAs(m *model, j api.Mod, action string) tea.Cmd {
	s.set(j, action)
	return s.replan(m)
}

func (s *modsScreen) set(j api.Mod, action string) {
	c := state.ModChange{Action: action, File: j.File, SHA512: j.SHA512, Name: nameOf(j)}
	if i := slices.IndexFunc(s.changes, func(c state.ModChange) bool { return c.File == j.File }); i >= 0 {
		s.changes[i] = c
	} else {
		s.changes = append(s.changes, c)
	}
}

// unmark takes out the change of a jar.
func (s *modsScreen) unmark(m *model, file string) tea.Cmd {
	s.changes = slices.DeleteFunc(s.changes, func(c state.ModChange) bool { return c.File == file })
	return s.replan(m)
}

// toggle marks a jar to be turned on or off; marking the opposite takes that out.
func (s *modsScreen) toggle(m *model, j api.Mod) tea.Cmd {
	if c, ok := s.pending(j.File); ok && (c.Action == "enable" || c.Action == "disable") {
		return s.unmark(m, j.File)
	}
	if j.Disabled {
		return s.markAs(m, j, "enable")
	}
	return s.markAs(m, j, "disable")
}

// replan asks what the changes marked would do, so that it is seen before they are applied.
func (s *modsScreen) replan(m *model) tea.Cmd {
	s.planGen++
	s.plan, s.planErr, s.planning = nil, nil, len(s.changes) > 0
	if !s.planning {
		return nil
	}
	gen, b, changes := s.planGen, m.b, slices.Clone(s.changes)
	return m.inServiceFor(changeCall, func(ctx context.Context) tea.Msg {
		plan, err := b.ModsPlan(ctx, changes)
		return modsPlanMsg{gen: gen, plan: plan, err: err}
	})
}

// blamed are the mods that the last failure blames and that can be turned off, and are not
// marked so already.
func (s *modsScreen) blamed(m *model) []state.Blamed {
	all := m.st.Blamed
	if f := s.list.LastFailure; f != nil {
		all = f.Blamed
	}
	var offered []state.Blamed
	for _, b := range all {
		if c, ok := s.pending(b.File); b.Offer && (!ok || c.Action != "disable") {
			offered = append(offered, b)
		}
	}
	return offered
}

// buttons are the actions of the tab, in the order of Tab.
func (s *modsScreen) buttons(m *model) []tabButton {
	if !m.online() || !s.loaded {
		return nil
	}
	var all []tabButton
	free := m.st.Operation == nil
	if len(s.changes) > 0 && free {
		label := m.p.T("tui.mods.apply_start")
		if m.alive() {
			label = m.p.T("tui.mods.apply")
		}
		all = append(all, tabButton{label, func(m *model) tea.Cmd {
			return m.plan(&planning{mods: &modsAsk{changes: slices.Clone(s.changes)}})
		}})
	}
	if len(s.changes) > 0 {
		all = append(all, tabButton{m.p.T("tui.mods.discard"), func(m *model) tea.Cmd { return m.open(discardAsk{}) }})
	}
	if offered := s.blamed(m); len(offered) > 0 {
		label := m.p.T("tui.mods.blamed_off")
		if len(offered) == 1 {
			label = m.p.T("tui.mods.blamed_off_one", fit(plain(offered[0].Name), modName))
		}
		all = append(all, tabButton{label, func(m *model) tea.Cmd { return s.turnOff(m, offered) }})
	}
	if s.list.Undo && free {
		all = append(all, tabButton{m.p.T("tui.mods.undo"), func(m *model) tea.Cmd {
			return m.plan(&planning{mods: &modsAsk{undo: true}})
		}})
	}
	if s.free != nil {
		all = append(all, tabButton{m.p.T("tui.backups.free"), func(m *model) tea.Cmd { return m.open(freeAsk{offer: s.free}) }})
	}
	return all
}

// turnOff marks the mods that a failure blames to be turned off.
func (s *modsScreen) turnOff(m *model, blamed []state.Blamed) tea.Cmd {
	for _, b := range blamed {
		j, ok := s.find(b.File)
		if !ok {
			j = api.Mod{File: b.File, Name: b.Name}
		}
		j.SHA512 = b.SHA512
		s.set(j, "disable")
	}
	s.button = 0
	return s.replan(m)
}

func (s *modsScreen) do(m *model, a action) tea.Cmd {
	if !m.online() && a != modsBack {
		return nil
	}
	buttons := s.buttons(m)
	s.button = min(s.button, len(buttons))
	switch a {
	case leaveModButtons:
		s.button = 0
	case modsBack:
		if s.button == 0 {
			return m.do(goToTabs)
		}
		s.button--
	case modsZone:
		s.button = min(len(buttons), s.button+1)
	case modLeft:
		if s.button > 1 {
			s.button--
		}
	case modRight:
		if s.button > 0 {
			s.button = min(len(buttons), s.button+1)
		}
	case modEnter, modToggle:
		if s.button > 0 {
			return buttons[s.button-1].press(m)
		}
		if i := s.index(); i >= 0 && a == modEnter {
			return m.open(modMenu{s.focus})
		} else if i >= 0 {
			return s.toggle(m, s.list.Installed[i])
		}
	default:
		s.move(a)
	}
	return nil
}

// move takes the focus along the mods.
func (s *modsScreen) move(a action) {
	s.button = 0 // ↑↓ never stay on a button
	i, n := s.index(), len(s.list.Installed)
	if i < 0 {
		return
	}
	switch a {
	case modUp:
		i--
	case modDown:
		i++
	case modPageUp:
		i -= max(1, s.page)
	case modPageDn:
		i += max(1, s.page)
	case modHome:
		i = 0
	case modEnd:
		i = n - 1
	}
	s.focus = s.list.Installed[min(max(i, 0), n-1)].File
}

// pick is a click on a mod: on its mark it turns it on or off, elsewhere it opens its actions.
func (s *modsScreen) pick(m *model, i int, mark bool) tea.Cmd {
	if i < 0 || i >= len(s.list.Installed) {
		return nil
	}
	s.focus, s.button, m.tabbing = s.list.Installed[i].File, 0, false
	if mark {
		return s.do(m, modToggle)
	}
	return s.do(m, modEnter)
}

// clicked is a click on a button: the same as the focus on it and Enter.
func (s *modsScreen) clicked(m *model, i int) tea.Cmd {
	m.tabbing, s.button = false, i
	return s.do(m, modEnter)
}

// finish is for the end of the changes, or of the undo, asked for from here. Those applied
// leave the list; if they failed, the list stays to be put right.
func (s *modsScreen) finish(m *model, err error) tea.Cmd {
	run := m.run
	if run == nil || run.mods == nil {
		return nil
	}
	if offer, why := m.roomFor(err, "mods.no_space", "backup.no_space"); offer != nil {
		s.free, s.why = offer, why
	} else if err == nil {
		s.free = nil
	}
	if err == nil {
		s.changes = slices.DeleteFunc(s.changes, func(c state.ModChange) bool { return slices.Contains(run.mods.changes, c) })
	}
	seen := m.popupIs(run)
	say := m.ended(run, err)
	if seen && errors.Is(err, api.ErrPlanChanged) { // the new plan is shown, and asked for
		say = m.plan(&planning{mods: run.mods.again(), changed: true})
	}
	if !m.hasMods() {
		return say
	}
	return tea.Batch(say, s.reload(m))
}

// beforeLeaving does then, after asking whether to leave the changes that are not applied,
// if there are any: only this panel has them.
func (s *modsScreen) beforeLeaving(m *model, then func(*model) tea.Cmd) tea.Cmd {
	if len(s.changes) == 0 {
		return then(m)
	}
	if p := m.popup; p != nil {
		if _, asking := p.dialog.(unapplied); asking {
			return nil
		}
	}
	return m.open(unapplied{then})
}

func (s *modsScreen) hints(m *model) []hint {
	server, quitting := everywhereKeys.hint(openMenu, m.p.T("tui.server")), alwaysKeys.hint(quit, m.p.T("tui.quit"))
	mouse := everywhereKeys.hint(toggleMouse, m.mouseLabel())
	tabs := hint{key: m.tabSpan(modsKeys), label: m.p.T("tui.tabs"), do: goToTabs}
	if !m.online() || !s.loaded {
		return []hint{tabs, mouse, server, quitting}
	}
	buttons := s.buttons(m)
	var hints []hint
	switch {
	case s.button > 0 && s.button <= len(buttons):
		hints = append(hints, modsKeys.hint(modEnter, buttons[s.button-1].label).kept())
	case len(s.list.Installed) > 0:
		hints = append(hints, modsKeys.hint(modToggle, m.p.T("tui.mods.toggle")).kept(), modsKeys.hint(modEnter, m.p.T("tui.mods.actions")).kept())
	}
	hints = append(hints, m.escapeHint()...)
	if len(buttons) > 0 && s.button == 0 {
		hints = append(hints, modsKeys.hint(modsZone, buttons[0].label))
	}
	if len(buttons) > 1 && s.button > 0 {
		hints = append(hints, hint{key: modsKeys.pair(modLeft, modRight), label: m.p.T("tui.popup.choose"), do: modRight, keep: true})
	}
	if len(s.list.Installed) > 0 {
		hints = append(hints, hint{key: modsKeys.pair(modUp, modDown), label: m.p.T("tui.move"), do: modDown})
	}
	return append(hints, tabs, mouse, server, quitting)
}

// view shows the mods over the changes marked and what they would do, and the buttons: those
// are always in the same rows, so the list does not move when something is marked.
func (s *modsScreen) view(m *model, w, h int) (title string, b block) {
	title = m.modsName()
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
	title += " · " + present.Server(m.st)
	buttons := s.buttons(m)
	s.button = min(s.button, len(buttons))
	foot := m.tabButtonRow(buttons, s.button, modButton, w)
	reserved := len(m.tabButtonRow(s.anyButtons(m), 0, none, w).rows)
	line, info, plan := m.height >= roomy, 1, planRows
	top := s.above(m, w)
	list := func() int { return h - max(len(foot.rows), reserved) - btoi(line) - 1 - plan - info - len(top.rows) }
	if list() < 3 { // the mods matter more than what is over them
		top.crop(max(0, len(top.rows)-(3-list())))
	}
	for _, less := range []func(){func() { plan = 1 }, func() { info = 0 }, func() { plan = 0 }, func() { line = false }} {
		if list() < 3 {
			less()
		}
	}
	rows := max(0, list())
	s.page = max(1, rows-2)
	b.place(top, 0)
	if rows > 0 {
		b.place(m.scroll(s.table(m, w), rows, &s.scroll, true), 0)
	}
	for len(b.rows) < len(top.rows)+rows && !m.snug() {
		b.add("")
	}
	if info > 0 {
		b.add(m.look.dim.Render(fit(s.facts(m), w)))
	}
	if line {
		b.add(separator)
	}
	b.add(s.marked(m, w))
	under := s.under(m, w, plan)
	for len(under.rows) < plan && !m.snug() {
		under.add("")
	}
	b.place(under, 0)
	b.place(foot, 0)
	return title, b
}

// anyButtons are the most buttons that the tab can have, for the rows that they take.
func (s *modsScreen) anyButtons(m *model) []tabButton {
	return []tabButton{{label: m.p.T("tui.mods.apply")}, {label: m.p.T("tui.mods.discard")}, {label: m.p.T("tui.mods.undo")}}
}

// above is why something could not be done, and the last failure with the mods it blames.
func (s *modsScreen) above(m *model, w int) (b block) {
	red, yellow := m.look.red.Render("✗"), m.look.yellow.Render("!")
	if s.free != nil {
		m.marked(&b, red, s.why, w)
	}
	if s.err != nil { // the last time it was read
		m.marked(&b, red, sentence(m.explain(s.err)), w)
	}
	if s.list.Cut {
		m.marked(&b, yellow, sentence(m.p.T("cli.update_cut")), w)
	}
	blamed := m.st.Blamed
	switch f := s.list.LastFailure; {
	case f != nil:
		m.marked(&b, yellow, m.p.T("cli.mods_failed", m.whenAt(f.At)), w)
		for _, r := range f.Reason {
			m.marked(&b, " ", sentence(bounded(m.p.M(r))), w)
		}
		blamed = f.Blamed
	case m.st.BlamedNote.Key != "":
		m.marked(&b, yellow, sentence(bounded(m.p.M(m.st.BlamedNote))), w)
		blamed = nil // the note names them
	}
	for _, j := range blamed {
		m.marked(&b, "·", sentence(bounded(m.p.M(j.Message()))), w)
	}
	return b
}

// bounded is what a jar or Modrinth says, as it can be shown: no controls, and not too long.
func bounded(s string) string { return fit(plain(s), shownMost) }

// table is a row for each mod.
func (s *modsScreen) table(m *model, w int) (b block) {
	all := s.list.Installed
	if len(all) == 0 {
		b.add(m.look.dim.Render(fit(m.p.T("cli.mods_none"), w)))
		return b
	}
	names, versions := 0, 0
	for _, j := range all {
		names = max(names, min(modName, width(nameOf(j))))
		versions = max(versions, min(modVersion, width(plain(j.Version))))
	}
	for i, j := range all {
		s.row(m, &b, i, j, names, versions, w)
	}
	return b
}

// row adds a mod: whether it is on, its name and version, what is known of it and the change
// marked. Where there is no room, what is known goes first.
func (s *modsScreen) row(m *model, b *block, i int, j api.Mod, names, versions, w int) {
	focused := j.File == s.focus && s.button == 0 && !m.tabbing && m.popup == nil
	lead, after := "  ", " "
	if focused { // without colours the brackets say where the focus is
		lead = m.look.cyan.Render("▸") + " "
		if m.look.plainButtons {
			lead, after = "▸[", "]"
		}
	}
	mark := m.look.green.Render("●")
	if j.Disabled {
		mark = m.look.dim.Render("○")
	}
	name := pad(nameOf(j), names)
	if focused {
		name = m.look.bold.Render(name)
	}
	version, note := pad(plain(j.Version), versions), s.note(m, j)
	if u, ok := s.newer(j); ok {
		from, to := plain(j.Version), plain(u.To)
		version, note = pad(clipFrom(from, to, versions), versions), m.look.cyan.Render("→ "+clipFrom(to, from, modVersion))
	}
	tail := ""
	if c, ok := s.pending(j.File); ok {
		tail = "  " + m.look.yellow.Render("["+present.Action(m.p, c.Action)+"]")
	}
	line := lead + mark + " " + name + after + " " + version + "  " + note
	if room := w - width(tail); width(line) > room {
		line = fit(line, room)
	}
	line = fit(line+tail, w)
	y := len(b.rows)
	b.add(line)
	markX := width(lead)
	b.zones = append(b.zones, zone{x0: markX, y: y, text: ansi.Strip(mark), do: markMod, button: i},
		zone{x0: markX + 2, y: y, text: strings.TrimRight(ansi.Cut(ansi.Strip(line), markX+2, width(line)), " "), do: pickMod, button: i})
	if focused {
		b.cursor = underline(markX, y)
	}
}

// newer is the new version known of a jar: found by a check now, or by the last look.
func (s *modsScreen) newer(j api.Mod) (state.ModUpdate, bool) {
	if u, ok := s.found[j.File]; ok {
		return u, true
	}
	if j.Update != nil {
		return *j.Update, true
	}
	return state.ModUpdate{}, false
}

// note is what is known of a jar besides its version: where it is from, if not Modrinth, and
// whether a change of version turned it off.
func (s *modsScreen) note(m *model, j api.Mod) string {
	var notes []string
	if j.ByChange {
		notes = append(notes, m.p.T("tui.mods.by_change"))
	}
	switch {
	case j.Unreadable:
		notes = append(notes, m.p.T("cli.mods_src_unreadable"))
	case j.Project != "":
	case j.Own:
		notes = append(notes, m.p.T("tui.mods.own"))
	default:
		notes = append(notes, m.p.T("cli.mods_src_unknown"))
	}
	return m.look.dim.Render(strings.Join(notes, ", "))
}

// clipFrom is version in width columns, from where it begins to differ from other.
func clipFrom(version, other string, width int) string {
	if ansi.StringWidth(version) <= width {
		return version
	}
	r, o := []rune(version), []rune(other)
	same := 0
	for same < min(len(r), len(o)) && r[same] == o[same] {
		same++
	}
	for i := same - 1; i > 0; i-- {
		if strings.ContainsRune("-+._", r[i]) {
			r = append([]rune("…"), r[i+1:]...)
			break
		}
	}
	return fit(string(r), width)
}

// facts is what else is known of the mod with the focus: its file, what it needs and what
// needs it.
func (s *modsScreen) facts(m *model) string {
	j, ok := s.find(s.focus)
	if !ok {
		return ""
	}
	parts := []string{plain(j.File)}
	refs := func(key string, all []api.ModRef) {
		if len(all) > 0 {
			names := make([]string, len(all))
			for i, r := range all {
				names[i] = plain(r.Name)
			}
			parts = append(parts, m.p.T(key, strings.Join(names, ", ")))
		}
	}
	refs("tui.mods.needs", j.Needs)
	refs("tui.mods.needed_by", j.NeededBy)
	return bounded(strings.Join(parts, " · "))
}

// marked is the row of the changes marked, or of how to mark them.
func (s *modsScreen) marked(m *model, w int) string {
	if len(s.changes) == 0 {
		return m.look.dim.Render(fit(m.p.T("tui.mods.nothing_marked"), w))
	}
	all := make([]string, len(s.changes))
	for i, c := range s.changes {
		all[i] = present.Action(m.p, c.Action) + " " + plain(c.Name)
	}
	return fit(m.look.yellow.Render(m.plural("tui.mods.marked", len(s.changes)))+" "+strings.Join(all, " · "), w)
}

// under is what the changes marked would do and warn of, in rows at most; with nothing marked,
// the last look and why there is no undo.
func (s *modsScreen) under(m *model, w, rows int) (b block) {
	var text []para
	switch {
	case len(s.changes) == 0:
		text = s.idle(m)
	case s.planning:
		text = []para{{mark: m.spinner(), text: m.p.T("tui.word.checking")}}
	case s.planErr != nil:
		text = []para{{mark: m.look.red.Render("✗"), text: sentence(m.explain(s.planErr))}}
	case s.plan != nil:
		for _, p := range s.plan.NoBackup.Problems {
			text = append(text, para{mark: m.look.red.Render("✗"), text: sentence(bounded(m.p.M(p)))})
		}
		lines, warnings := m.modsPlanText(*s.plan)
		text = append(append(text, warnings...), lines...)
	}
	for i, p := range text {
		if i == rows-1 && len(text) > rows {
			b.add(m.look.dim.Render(fit("  "+m.p.T("tui.mods.more", strconv.Itoa(len(text)-i)), w)))
			break
		}
		if i == rows {
			break
		}
		mark := p.mark
		if mark == "" {
			mark = " "
		}
		text := fit(p.text, w-2)
		if p.style != nil {
			text = p.style(text)
		}
		b.add(mark + " " + text)
	}
	return b
}

// idle is what is said under the list with nothing marked: when the updates were looked for,
// and why the last changes cannot be undone.
func (s *modsScreen) idle(m *model) []para {
	l, dim := s.list, m.look.dim.Render
	look := m.p.T("tui.updates.never")
	switch {
	case !l.Checked.IsZero():
		look = m.p.T("cli.updates_checked", m.p.T("tui.backup.ago", present.Duration(m.now().Sub(l.Checked), " ")))
	case l.SomeChecked:
		look = m.p.T("tui.mods.some_checked")
	}
	text := []para{{text: look, style: dim}}
	for _, why := range l.NoUndo {
		text = append(text, para{text: sentence(plain(m.p.M(why))), style: dim})
	}
	return text
}

// modsPlanText is what a plan of changes to mods would do, and what it warns of: "may" where
// that is not certain.
func (m *model) modsPlanText(plan api.ModsPlan) (lines, warnings []para) {
	did, warned := present.ModsPlanLines(m.p, plan)
	for _, l := range did {
		lines = append(lines, para{mark: "·", text: bounded(l)})
	}
	for _, j := range plan.Waiting {
		lines = append(lines, para{mark: "·", text: bounded(m.p.T("tui.mods.waiting", present.JarName(j), j.Needs))})
	}
	for _, w := range warned {
		warnings = append(warnings, para{mark: m.look.yellow.Render("!"), text: sentence(bounded(w))})
	}
	return lines, warnings
}

// modMenu is what can be done with a mod.
type modMenu struct{ file string }

func (d modMenu) next(m *model) dialog {
	if _, ok := m.mods.find(d.file); !ok {
		return nil
	}
	return d
}

func (d modMenu) sheet(m *model) sheet {
	s := &m.mods
	j, _ := s.find(d.file)
	c, marked := s.pending(j.File)
	facts := []string{plain(j.File)}
	if j.Version != "" {
		facts = append(facts, plain(j.Version))
	}
	text := []para{{text: bounded(strings.Join(facts, " · "))}}
	if marked {
		text = append(text, para{text: m.p.T("tui.mods.marked_as", present.Action(m.p, c.Action)), style: m.look.yellow.Render})
	}
	sh := sheet{id: "mod " + d.file, title: fit(nameOf(j), shownMost), menu: true, text: append(text, para{}), buttons: []button{closing(m)}}
	mark := func(label string, loses bool, press func(m *model) tea.Cmd) {
		sh.buttons = append(sh.buttons, button{label: label, loses: loses, press: func(m *model) tea.Cmd {
			m.close()
			return press(m)
		}})
	}
	as := func(action string) func(m *model) tea.Cmd {
		return func(m *model) tea.Cmd { return s.markAs(m, j, action) }
	}
	unmark := func(m *model) tea.Cmd { return s.unmark(m, j.File) }
	switch {
	case marked && (c.Action == "enable" || c.Action == "disable"):
		mark(m.p.T("tui.mods.unmark"), false, unmark)
	case j.Disabled:
		mark(m.p.T("tui.mods.turn_on"), false, as("enable"))
		if j.ByChange {
			mark(m.p.T("tui.mods.keep_off"), false, as("disable"))
		}
	default:
		mark(m.p.T("tui.mods.turn_off"), false, as("disable"))
	}
	if u, ok := s.newer(j); ok && !(marked && c.Action == "update") {
		mark(m.p.T("tui.mods.update_to", clipFrom(plain(u.To), plain(j.Version), modVersion)), false, as("update"))
	} else if marked && c.Action == "update" {
		mark(m.p.T("tui.mods.no_update"), false, unmark)
	}
	sh.buttons = append(sh.buttons,
		button{label: m.p.T("tui.mods.check"), press: func(m *model) tea.Cmd { d := &modCheck{j: j, asking: true}; return tea.Batch(m.open(d), d.ask(m)) }},
		button{label: m.p.T("tui.mods.versions"), press: func(m *model) tea.Cmd { d := &modVersions{j: j, asking: true}; return tea.Batch(m.open(d), d.ask(m)) }})
	if marked && c.Action == "remove" {
		mark(m.p.T("tui.mods.no_delete"), false, unmark)
	} else {
		mark(m.p.T("tui.mods.delete"), true, as("remove"))
	}
	return sh
}

// modCheck asks Modrinth now for a newer version of a mod, which can then be marked.
type modCheck struct {
	j      api.Mod
	asking bool
	c      api.ModCheck
	err    error
}

func (d *modCheck) ask(m *model) tea.Cmd {
	b, file := m.b, d.j.File
	return m.inServiceFor(changeCall, func(ctx context.Context) tea.Msg {
		c, err := b.CheckMod(ctx, file)
		return modCheckMsg{d: d, c: c, err: err}
	})
}

func (d *modCheck) got(m *model, msg modCheckMsg) {
	d.asking, d.c, d.err = false, msg.c, msg.err
	if u := msg.c.Update; msg.err == nil && u != nil {
		if m.mods.found == nil {
			m.mods.found = map[string]state.ModUpdate{}
		}
		m.mods.found[d.j.File] = *u
	}
}

func (d *modCheck) next(*model) dialog { return d }

func (d *modCheck) sheet(m *model) sheet {
	s := sheet{id: "check " + d.j.File, title: m.p.T("tui.mods.check_title", fit(nameOf(d.j), modName)), buttons: []button{closing(m)}}
	c, yellow := d.c, m.look.yellow.Render("!")
	switch {
	case d.asking:
		s.text = []para{{text: m.p.T("tui.word.checking"), style: m.look.dim.Render}}
	case d.err != nil:
		s.text = []para{{mark: m.look.red.Render("✗"), text: sentence(m.explain(d.err))}}
	case c.Update != nil:
		s.text = []para{{mark: "·", text: bounded(present.ModLine(m.p, *c.Update))}}
		for _, w := range c.With {
			s.text = append(s.text, para{mark: "·", text: bounded(m.p.T("cli.mods_with", present.ModLine(m.p, w)))})
		}
		for _, w := range present.Conflicts(m.p, c.Broken, c.Missing) {
			s.text = append(s.text, para{mark: yellow, text: sentence(bounded(w))})
		}
		for _, j := range c.Off {
			s.text = append(s.text, para{mark: yellow, text: sentence(bounded(present.OffLine(m.p, j)))})
		}
		if p, ok := m.mods.pending(d.j.File); !ok || p.Action != "update" {
			s.buttons = append(s.buttons, button{label: m.p.T("tui.mods.mark_update"), press: func(m *model) tea.Cmd {
				m.close()
				return m.mods.markAs(m, d.j, "update")
			}})
		}
	case c.Why != "":
		s.text = []para{{text: sentence(bounded(present.Why(m.p, c.Why, c.Needs)))}}
	default:
		s.text = []para{{text: bounded(m.p.T("cli.mods_newest", nameOf(d.j)))}}
	}
	s.text = append(s.text, para{})
	return s
}

// modVersions says the games for which a mod has a version with the loader of the server.
type modVersions struct {
	j      api.Mod
	asking bool
	v      api.ModVersions
	err    error
}

func (d *modVersions) ask(m *model) tea.Cmd {
	b, file := m.b, d.j.File
	return m.inServiceFor(changeCall, func(ctx context.Context) tea.Msg {
		v, err := b.ModVersions(ctx, file)
		return modVersionsMsg{d: d, v: v, err: err}
	})
}

func (d *modVersions) got(msg modVersionsMsg) { d.asking, d.v, d.err = false, msg.v, msg.err }

func (d *modVersions) next(*model) dialog { return d }

func (d *modVersions) sheet(m *model) sheet {
	s := sheet{id: "versions " + d.j.File, title: m.p.T("tui.mods.versions_title", fit(nameOf(d.j), modName)), buttons: []button{closing(m)}}
	v, name := d.v, bounded(nameOf(d.j))
	say := func(text string) { s.text = append(s.text, para{text: text}) }
	switch {
	case d.asking:
		s.text = []para{{text: m.p.T("tui.word.checking"), style: m.look.dim.Render}}
	case d.err != nil:
		s.text = []para{{mark: m.look.red.Render("✗"), text: sentence(m.explain(d.err))}}
	case v.Own && v.Declared == "":
		say(m.p.T("cli.mods_declares_none", name))
	case v.Own && v.OrLater:
		say(m.p.T("cli.mods_declares_later", name, bounded(v.Declared)))
	case v.Own:
		say(m.p.T("cli.mods_declares", name, bounded(v.Declared)))
	case len(v.Games) == 0:
		say(m.p.T("cli.mods_no_games", name))
	}
	for i, g := range v.Games[:min(len(v.Games), versionsMost)] {
		line := bounded(g.Game) + "  " + bounded(g.Version)
		if g.Installed {
			line += "  " + m.p.T("cli.upgrade_installed")
		}
		if g.Beta {
			line += "  " + m.p.T("cli.mods_beta")
		}
		s.text = append(s.text, para{mark: "·", text: line, spare: i >= versionsMost/2 && !g.Installed})
	}
	if v.More || len(v.Games) > versionsMost {
		s.text = append(s.text, para{text: m.p.T("cli.mods_more"), style: m.look.dim.Render, spare: true})
	}
	if v.OwnOrder {
		s.text = append(s.text, para{mark: m.look.yellow.Render("!"), text: sentence(m.p.T("cli.mods_own_order")), spare: true})
	}
	s.text = append(s.text, para{})
	return s
}

// discardAsk asks before the changes marked are thrown away.
type discardAsk struct{}

func (discardAsk) next(m *model) dialog {
	if len(m.mods.changes) == 0 {
		return nil
	}
	return discardAsk{}
}

func (discardAsk) sheet(m *model) sheet {
	return sheet{id: "discard mods", title: m.p.T("tui.mods.discard_title"), text: m.changeParas(), buttons: []button{
		{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
		{label: m.p.T("tui.button.discard"), loses: true, press: func(m *model) tea.Cmd {
			m.close()
			m.mods.changes = nil
			return m.mods.replan(m)
		}},
	}}
}

// changeParas say the changes marked, and that only this panel has them.
func (m *model) changeParas() []para {
	text := []para{{text: m.plural("tui.mods.unapplied", len(m.mods.changes))}}
	for _, c := range m.mods.changes {
		text = append(text, para{mark: "·", text: present.Action(m.p, c.Action) + " " + plain(c.Name), spare: len(text) > 4})
	}
	return append(text, para{})
}

// unapplied asks before leaving the panel with changes marked and not applied.
type unapplied struct{ then func(*model) tea.Cmd }

func (u unapplied) next(m *model) dialog {
	if len(m.mods.changes) == 0 {
		return nil
	}
	return u
}

func (u unapplied) sheet(m *model) sheet {
	return sheet{id: "unapplied", title: m.p.T("tui.mods.unapplied_title"), text: m.changeParas(), buttons: []button{
		{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
		{label: m.p.T("tui.mods.leave"), loses: true, press: func(m *model) tea.Cmd {
			m.close()
			m.mods.changes = nil
			return u.then(m)
		}},
	}}
}

// modsAsk is the changes to apply, or the undo of the last ones, as they are asked for.
type modsAsk struct {
	changes []state.ModChange
	undo    bool
	first   *bool // the backup chosen, once it has been
}

// again is the same, with the backup to be chosen again.
func (a *modsAsk) again() *modsAsk { return &modsAsk{changes: a.changes, undo: a.undo} }

func (a *modsAsk) title(m *model) string {
	if a.undo {
		return m.p.T("tui.mods.undo_title")
	}
	return m.p.T("tui.mods.apply_title")
}

func (a *modsAsk) ask(ctx context.Context, b Backend) (api.ModsPlan, error) {
	if a.undo {
		return b.RevertPlan(ctx)
	}
	return b.ModsPlan(ctx, a.changes)
}

// gotMods becomes the window that asks for the changes, or the one that says why they cannot
// be asked for.
func (p *planning) gotMods(m *model, msg plannedMsg) {
	if msg.err != nil {
		free, _ := m.roomFor(msg.err, "mods.no_space", "backup.no_space")
		p.then = &blocked{title: p.mods.title(m), problems: api.Messages(msg.err), free: free, again: p}
		return
	}
	first := msg.mods.Backup
	if p.mods.first != nil {
		first = *p.mods.first
	}
	p.then = &modsDialog{ask: p.mods, plan: msg.mods, first: first, changed: p.changed}
}

// modsDialog asks before the changes are applied, as a restore is: with what they do, who is
// playing, and the backup first as a choice, marked where a mod that goes adds blocks.
type modsDialog struct {
	ask     *modsAsk
	plan    api.ModsPlan
	first   bool
	changed bool // it is not the plan that was agreed to before
}

func (d *modsDialog) next(*model) dialog { return d }

func (d *modsDialog) sheet(m *model) sheet {
	plan := d.plan
	s := sheet{title: d.ask.title(m)}
	cancel := button{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }}
	box := para{box: &boxField{label: m.p.T("tui.mods.backup_first"), marked: d.first, toggle: func() { d.first = !d.first }}}
	if d.changed {
		s.text = append(s.text, para{mark: m.look.yellow.Render("!"), text: sentence(m.p.T("update.plan_changed"))})
	}
	if u := plan.Undoes; u != nil {
		text := m.p.T("cli.mods_undoes_some", plain(u.User), m.whenAt(u.At))
		if u.Names != "" {
			text = m.p.T("cli.mods_undoes", plain(u.User), m.whenAt(u.At), bounded(u.Names))
		}
		s.text = append(s.text, para{text: text})
	}
	lines, warnings := m.modsPlanText(plan)
	s.text = append(append(s.text, lines...), warnings...)
	room := plan.NoBackup
	if d.first {
		room = api.BackupPlan{Problems: plan.Problems, Free: plan.Free}
	}
	if len(room.Problems) > 0 {
		s.id, s.buttons = "mods refused\x00"+plan.ID, []button{cancel}
		s.text = append(s.text, box)
		s.refused(m, room.Problems)
		s.text = append(s.text, para{})
		first := d.first
		s.offer(m, room.Free, &planning{mods: &modsAsk{changes: d.ask.changes, undo: d.ask.undo, first: &first}})
		return s
	}
	s.danger, s.players = true, true
	s.text = append(s.text, m.unsaved(plan.Unsaved)...)
	who, known := m.whoLeaves()
	s.text = append(s.text, spared(who)...)
	s.text = append(s.text, box, para{})
	s.id = strings.Join([]string{"mods", plan.ID, known}, "\x00")
	yes := m.p.T("tui.update.yes")
	if d.ask.undo {
		yes = m.p.T("tui.mods.undo_yes")
	}
	s.buttons = []button{cancel, {label: yes, danger: true, press: func(m *model) tea.Cmd { return m.applyMods(d.ask, plan.ID, d.first) }}}
	return s
}

// applyMods applies the changes, or undoes the last ones, as plan said, and follows it.
func (m *model) applyMods(ask *modsAsk, plan string, first bool) tea.Cmd {
	run, b := &opRun{kind: "mods", id: api.NewID(), mods: ask}, m.b
	req := api.ApplyModsRequest{ID: run.id, Plan: plan, Changes: ask.changes, Backup: &first}
	apply := b.ApplyMods
	if ask.undo {
		apply = b.RevertMods
	}
	return m.runOp(run, func(ctx context.Context) error { return apply(ctx, req, run.on) })
}

// modsBrief is how many mods are on and off, and the changes not applied, for the summary.
func (m *model) modsBrief() string {
	switch s := &m.mods; {
	case !s.loaded && s.err != nil:
		return m.look.dim.Render(m.p.T("cli.no_data"))
	case !s.loaded:
		return m.look.dim.Render(m.p.T("tui.loading"))
	case len(s.list.Installed) == 0:
		return m.p.T("tui.mods.none")
	}
	on, off := 0, 0
	for _, j := range m.mods.list.Installed {
		if j.Disabled {
			off++
		} else {
			on++
		}
	}
	text := m.p.T("tui.mods.count", strconv.Itoa(on), strconv.Itoa(off))
	if n := len(m.mods.changes); n > 0 {
		text += " · " + m.plural("tui.mods.not_applied", n)
	}
	return text
}
