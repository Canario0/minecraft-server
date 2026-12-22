// SPDX-License-Identifier: GPL-3.0-only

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
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/state"
)

const (
	modsCall   = time.Minute // the most that reading the mods takes: the service reads each jar
	modName    = 22          // the most columns of a name in the table
	modVersion = 11          // and of a version
	shownMost  = 300         // the most columns of anything that a jar or Modrinth says
)

// modsScreen is the tab of the mods. The changes marked here are only in it:
// the service keeps none, and they go when the panel does.
type modsScreen struct {
	service Mods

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

	filter    textField // the mods shown are those whose name or file has what it has
	filtering bool      // it has the focus

	changes []state.ModChange // marked and not applied: at most the box and an update, or a removal, for each jar
	dropped []string          // the names of those taken out as their file changed, until the next mark

	found  map[string]state.ModUpdate // what a check found now, by file
	chosen map[string]api.ModVersion  // the versions marked from a card, by id

	why string // why the last changes asked for from here lacked room

	changesRow int // where the row of the changes was drawn, in the tab; 0 if it was not
}

type (
	modsMsg struct {
		gen  int
		list api.Mods
		err  error
	}
	modCheckMsg struct {
		d   *modCheck
		c   api.ModCheck
		err error
	}
)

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
// have changed and they are seen; a list that could not be read, only then or on opening.
// Without a server there are none, nor changes marked.
func (s *modsScreen) refresh(m *model) tea.Cmd {
	if m.st.Setup != "" {
		*s = modsScreen{service: s.service}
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
	case !s.loaded && s.err == nil, changed && seen:
		return s.reload(m)
	}
	return nil
}

func (s *modsScreen) reload(m *model) tea.Cmd {
	s.gen++
	s.asking = true
	gen, b := s.gen, s.service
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
		s.keepInStep()
		s.index()
	case modCheckMsg:
		msg.d.got(m, msg)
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

// shown are the mods that the filter lets through: by name or file, whatever the case.
func (s *modsScreen) shown() []api.Mod {
	q := strings.ToLower(s.filter.Value())
	if q == "" {
		return s.list.Installed
	}
	var all []api.Mod
	for _, j := range s.list.Installed {
		if strings.Contains(strings.ToLower(j.Name), q) || strings.Contains(strings.ToLower(j.File), q) {
			all = append(all, j)
		}
	}
	return all
}

// index is where the focus is among the mods shown. If it is nowhere, it goes to the first one.
func (s *modsScreen) index() int {
	all := s.shown()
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

// keepInStep takes out the changes whose file is gone or is no longer the one marked, and
// names each jar once.
func (s *modsScreen) keepInStep() {
	s.changes = slices.DeleteFunc(s.changes, func(c state.ModChange) bool {
		j, ok := s.find(c.File)
		if c.Action == "add" || ok && j.SHA512 == c.SHA512 {
			return false
		}
		if name := plain(c.Name); !slices.Contains(s.dropped, name) {
			s.dropped = append(s.dropped, name)
		}
		return true
	})
}

// marks are the changes marked for a jar.
func (s *modsScreen) marks(file string) []state.ModChange {
	var all []state.ModChange
	for _, c := range s.changes {
		if c.File == file {
			all = append(all, c)
		}
	}
	return all
}

// isMarked is whether a jar is marked for action.
func (s *modsScreen) isMarked(file, action string) bool {
	return slices.ContainsFunc(s.changes, func(c state.ModChange) bool { return c.File == file && c.Action == action })
}

// onOff is whether action is the one of the box.
func onOff(action string) bool { return action == "enable" || action == "disable" }

// staysOn is whether a jar stays enabled once the marks of the owner are applied.
func (s *modsScreen) staysOn(j api.Mod) bool {
	on := !j.Disabled
	for _, c := range s.marks(j.File) {
		if c.Action == "remove" {
			return false
		}
		if onOff(c.Action) {
			on = c.Action == "enable"
		}
	}
	return on
}

// nameOf is how a jar is called: by its file, if there is another of the same mod.
func nameOf(j api.Mod) string {
	if j.Copy || j.Name == "" {
		return plain(j.File)
	}
	return plain(j.Name)
}

// mark marks action for a jar. Enable and disable take each other's place and that of a
// removal; an update or a removal marked again is taken out, and a removal takes the place
// of every other mark.
func (s *modsScreen) mark(j api.Mod, action string) {
	again := s.isMarked(j.File, action)
	s.unmark(j.File, func(a string) bool {
		return action == "remove" || a == "remove" || a == action || onOff(a) && onOff(action)
	})
	if !again || onOff(action) {
		s.changes = append(s.changes, state.ModChange{Action: action, File: j.File, SHA512: j.SHA512, Name: nameOf(j)})
	}
}

// addMod is how the tab marks version v of the mod of card: to be added, or for its jar to
// change to it. An add of a mod marked already takes the place of the first.
func addMod(m *model, card api.ModCard, v api.ModVersion) tea.Cmd {
	s := &m.mods
	defer func() {
		if s.button > 0 { // on «Add…», which is the last whatever comes before it
			s.button = len(s.buttons(m))
		}
	}()
	if s.chosen == nil {
		s.chosen = map[string]api.ModVersion{}
	}
	s.chosen[v.ID] = v
	s.dropped = nil
	if card.File == "" {
		s.changes = slices.DeleteFunc(s.changes, func(c state.ModChange) bool { return c.Action == "add" && c.Project == card.Project })
		s.changes = append(s.changes, state.ModChange{Action: "add", Project: card.Project, Version: v.ID, Name: card.Title})
		return nil
	}
	j, ok := s.find(card.File)
	if !ok {
		return nil
	}
	s.unmark(j.File, func(a string) bool { return a == "update" || a == "remove" })
	if !v.Installed {
		s.changes = append(s.changes, state.ModChange{Action: "update", Project: card.Project, File: j.File, SHA512: j.SHA512, Name: nameOf(j), Version: v.ID})
	}
	return nil
}

// said is a change as the tab says it: an add with what it brings, a version by its number.
func (s *modsScreen) said(m *model, c state.ModChange) string {
	name := plain(c.Name)
	v, chosen := s.chosen[c.Version]
	switch {
	case c.Action == "add" && chosen && len(v.Needs) > 0:
		return "+ " + name + " (" + m.p.T("tui.mods.with", strings.Join(v.Needs, ", ")) + ")"
	case c.Action == "add":
		return "+ " + name
	case c.Action == "update" && chosen:
		return name + " → " + v.Number
	}
	return present.Action(m.p, c.Action) + " " + name
}

// unmark takes out the marks of a jar whose action is one of those.
func (s *modsScreen) unmark(file string, those func(action string) bool) {
	s.dropped = nil
	s.changes = slices.DeleteFunc(s.changes, func(c state.ModChange) bool { return c.File == file && those(c.Action) })
}

// toggle flips the box of a jar: where that is what it is now, it is not marked.
func (s *modsScreen) toggle(j api.Mod) {
	on := !s.staysOn(j)
	s.unmark(j.File, func(a string) bool { return a == "remove" || onOff(a) })
	switch {
	case on == !j.Disabled:
	case on:
		s.mark(j, "enable")
	default:
		s.mark(j, "disable")
	}
}

// blamed are the mods that the last failure blames and that can be turned off; with all,
// also those marked already to be disabled or deleted.
func (s *modsScreen) blamed(m *model, all bool) []state.Blamed {
	named := m.st.Blamed
	if f := s.list.LastFailure; f != nil {
		named = f.Blamed
	}
	var offered []state.Blamed
	for _, b := range named {
		if b.Offer && (all || !s.isMarked(b.File, "disable") && !s.isMarked(b.File, "remove")) {
			offered = append(offered, b)
		}
	}
	return offered
}

// blamedLabel is the button that turns them off.
func (m *model) blamedLabel(offered []state.Blamed) string {
	if len(offered) == 1 {
		return m.p.T("tui.mods.blamed_off_one", bounded(offered[0].Name))
	}
	return m.p.T("tui.mods.blamed_off")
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
	if offered := s.blamed(m, false); len(offered) > 0 {
		all = append(all, tabButton{m.blamedLabel(offered), func(m *model) tea.Cmd { s.turnOff(offered); return nil }})
	}
	return append(all, tabButton{m.p.T("tui.mods.add"), func(m *model) tea.Cmd {
		d := newModSearch(m.mods.service, api.ModQuery{}, addMod)
		d.marked = func(m *model, project string) bool {
			return slices.ContainsFunc(m.mods.changes, func(c state.ModChange) bool { return c.Project == project && c.Version != "" })
		}
		return m.openSearch(d, "")
	}})
}

// turnOff marks the mods that a failure blames to be turned off.
func (s *modsScreen) turnOff(blamed []state.Blamed) {
	for _, b := range blamed {
		j, ok := s.find(b.File)
		if !ok {
			j = api.Mod{File: b.File, Name: b.Name}
		}
		j.SHA512 = b.SHA512
		s.mark(j, "disable")
	}
	s.button = 0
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
			s.toggle(s.shown()[i])
		}
	case modUpdate, modDelete:
		if j, ok := s.markable(a); ok && s.button == 0 {
			s.mark(j, map[action]string{modUpdate: "update", modDelete: "remove"}[a])
		}
	case modFilter:
		if s.loaded && len(s.list.Installed) > 0 {
			s.button, s.filtering, s.filter = 0, true, newField(s.filter.Value(), shownMost)
		}
	case modFilterBack:
		if s.filter.Value() == "" {
			s.filtering = false
		}
		s.filter.SetValue("")
		s.filtered()
	default:
		s.move(a)
	}
	return nil
}

// markable is the mod with the focus, if the key marks something on it: an update only
// where one is known or marked.
func (s *modsScreen) markable(a action) (api.Mod, bool) {
	i := s.index()
	if i < 0 {
		return api.Mod{}, false
	}
	j := s.shown()[i]
	if _, known := s.newer(j); a == modUpdate && !known && !s.isMarked(j.File, "update") {
		return api.Mod{}, false
	}
	return j, true
}

// move takes the focus along the mods.
func (s *modsScreen) move(a action) {
	s.button = 0 // ↑↓ never stay on a button
	shown := s.shown()
	i, n := s.index(), len(shown)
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
	s.focus = shown[min(max(i, 0), n-1)].File
}

// typed is a key while the filter has the focus: ↑↓ and Enter go back to the mods, Tab and
// Shift+Tab move on, and the rest is written.
func (s *modsScreen) typed(m *model, k tea.KeyPressMsg) tea.Cmd {
	switch a := modsKeys.action(k.String()); a {
	case modUp, modDown, modEnter:
		s.filtering = false
		return nil
	case modsZone, modsBack:
		s.filtering = false
		return m.do(a)
	}
	before := s.filter.Value()
	cmd := s.filter.take(k)
	if s.filter.Value() != before {
		s.filtered()
	}
	return cmd
}

// paste writes in the filter.
func (s *modsScreen) paste(text string) {
	s.filter.take(tea.PasteMsg{Content: oneLine(text)})
	s.filtered()
}

// filtered shows the mods that the filter has now, from the first: the focus goes to the
// first of them if the one that had it is not one.
func (s *modsScreen) filtered() {
	s.scroll = 0
	s.index()
}

// pick is a click on a mod: on its mark it turns it on or off, elsewhere it opens its actions.
func (s *modsScreen) pick(m *model, i int, mark bool) tea.Cmd {
	shown := s.shown()
	if i < 0 || i >= len(shown) {
		return nil
	}
	s.focus, s.button, s.filtering, m.tabbing = shown[i].File, 0, false, false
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

// startFailed reports whether err is of changes to mods whose jars moved, and Minecraft did not
// start with them.
func startFailed(err error) bool {
	has := func(keys ...string) bool {
		return slices.ContainsFunc(api.Messages(err), func(m i18n.Message) bool { return slices.Contains(keys, m.Key) })
	}
	return has("mods.blamed_failed", "mods.stays_stopped", "mods.start_not_stopped") && !has("mods.put_back", "mods.lost")
}

// underTitle is err, a start that failed, as said under the title that says so: its culprits
// without saying it again.
func underTitle(err error) error {
	msgs := slices.Clone(api.Messages(err))
	if len(msgs) > 0 && msgs[0].Key == "mods.blamed_failed" {
		msgs[0].Key = "tui.mods.stays_stopped_by"
	}
	return &api.Error{Msgs: msgs}
}

// finish is for the end of the changes, or of the undo, asked for from here. Those applied
// leave the list, also when Minecraft did not start with them; any other failure keeps them
// to be put right.
func (s *modsScreen) finish(m *model, err error) tea.Cmd {
	run := m.run
	if run == nil || run.mods == nil {
		return nil
	}
	if offer, why := m.roomFor(err, "mods.no_space", "backup.no_space"); offer != nil {
		s.why = why
	} else if err == nil {
		s.why = ""
	}
	if err == nil || startFailed(err) {
		s.changes = slices.DeleteFunc(s.changes, func(c state.ModChange) bool { return slices.Contains(run.mods.changes, c) })
		s.dropped, s.button = nil, 0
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
	if s.filtering { // the digits are written in it
		tabs.key = modsKeys.shown(modsBack)
	}
	if !m.online() || !s.loaded {
		return []hint{tabs, mouse, server, quitting}
	}
	buttons := s.buttons(m)
	var hints []hint
	onList := s.button == 0 && !s.filtering
	shown := len(s.shown()) > 0
	// Where there is no room, the last of the keys kept goes first: Enter goes before the
	// keys that mark and the filter.
	switch {
	case s.button > 0 && s.button <= len(buttons):
		hints = append(hints, modsKeys.hint(modEnter, buttons[s.button-1].label).kept())
	case s.filtering:
		hints = append(hints, modsKeys.hint(modEnter, m.p.T("tui.back")).kept())
	case shown:
		hints = append(hints, modsKeys.hint(modToggle, m.p.T("tui.mods.toggle")).kept())
		if _, ok := s.markable(modUpdate); ok {
			hints = append(hints, modsKeys.hint(modUpdate, m.p.T("tui.mods.update")).kept())
		}
		hints = append(hints, modsKeys.hint(modDelete, m.p.T("tui.mods.delete_key")).kept())
	}
	if onList && len(s.list.Installed) > 0 {
		hints = append(hints, modsKeys.hint(modFilter, m.p.T("tui.filter")).kept())
	}
	if onList && shown {
		hints = append(hints, modsKeys.hint(modEnter, m.p.T("tui.mods.more")).kept())
	}
	for _, h := range m.escapeHint() {
		h.keep = h.keep && (h.do != modFilterBack || s.filtering) // the title says the filter
		hints = append(hints, h)
	}
	if len(buttons) > 0 && s.button == 0 {
		hints = append(hints, modsKeys.hint(modsZone, buttons[0].label))
	}
	if len(buttons) > 1 && s.button > 0 {
		hints = append(hints, hint{key: modsKeys.pair(modLeft, modRight), label: m.p.T("tui.popup.choose"), do: modRight, keep: true})
	}
	if onList && shown {
		hints = append(hints, hint{key: modsKeys.pair(modUp, modDown), label: m.p.T("tui.move"), do: modDown})
	}
	return append(hints, tabs, mouse, server, quitting)
}

// view shows the mods over the row of the changes marked, and the buttons: those are always
// in the same rows, so the list does not move when something is marked.
func (s *modsScreen) view(m *model, w, h int) (title string, b block) {
	s.changesRow = 0
	title = m.p.T("tui.mods")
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
	if q := s.filter.Value(); q != "" {
		title += " · " + m.p.T("tui.mods.filter", plain(q))
	}
	buttons := s.buttons(m)
	s.button = min(s.button, len(buttons))
	foot := m.tabButtonRow(buttons, s.button, modButton, w)
	reserved := len(m.tabButtonRow(s.anyButtons(m), 0, none, w).rows)
	line, info := m.height >= roomy, 1
	top := s.above(m, w)
	note := btoi(slices.ContainsFunc(s.list.Installed, func(j api.Mod) bool { return j.Root }))
	list := func() int { return h - max(len(foot.rows), reserved) - btoi(line) - 1 - info - note - len(top.rows) }
	if list() < 3 { // the mods matter more than what is over them
		top.crop(max(0, len(top.rows)-(3-list())))
	}
	for _, less := range []func(){func() { info = btoi(s.filtering) }, func() { note = 0 }, func() { line = false }} {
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
		b.place(s.info(m, w, rows), 0)
	}
	if note > 0 {
		b.add(m.look.yellow.Render("!") + " " + fit(m.p.T("tui.mods.root_note"), w-2))
	}
	if line {
		b.add(separator)
	}
	s.changesRow = len(b.rows)
	b.add(s.marked(m, w))
	b.place(foot, 0)
	return title, b
}

// anyButtons are the most buttons that the tab can have now, for the rows that they take.
func (s *modsScreen) anyButtons(m *model) []tabButton {
	apply := m.p.T("tui.mods.apply")
	if start := m.p.T("tui.mods.apply_start"); width(start) > width(apply) {
		apply = start
	}
	all := []tabButton{{label: apply}, {label: m.p.T("tui.mods.discard")}}
	if offered := s.blamed(m, true); len(offered) > 0 {
		all = append(all, tabButton{label: m.blamedLabel(offered)})
	}
	return append(all, tabButton{label: m.p.T("tui.mods.add")})
}

// above is why something could not be done, the last failure, whose first reason names the mods
// it blames, and when the updates were looked for.
func (s *modsScreen) above(m *model, w int) (b block) {
	red, yellow := m.look.red.Render("✗"), m.look.yellow.Render("!")
	if s.why != "" {
		m.marked(&b, red, s.why, w)
		m.marked(&b, " ", m.p.T("tui.mods.free_in_backups"), w)
	}
	if s.err != nil { // the last time it was read
		m.marked(&b, red, sentence(m.explain(s.err)), w)
	}
	if s.list.Cut {
		m.marked(&b, yellow, sentence(m.p.T("cli.update_cut")), w)
	}
	switch f := s.list.LastFailure; {
	case f != nil:
		m.marked(&b, yellow, m.p.T("cli.mods_failed", m.whenAt(f.At)), w)
		for _, r := range f.Reason {
			m.marked(&b, " ", sentence(bounded(m.p.M(panel(r)))), w)
		}
	case m.st.BlamedNote.Key != "":
		m.marked(&b, yellow, sentence(bounded(m.p.M(m.st.BlamedNote))), w)
	}
	for _, p := range s.idle(m) {
		b.add(p.style(fit(p.text, w)))
	}
	return b
}

// panel is msg as the panel says it, also in the messages it embeds: the backup by its id, not
// with the command of the CLI.
func panel(msg i18n.Message) i18n.Message {
	if msg.Key == "mods.backup_made" {
		msg.Key = "tui.mods.backup_made"
	}
	msg.Args = slices.Clone(msg.Args)
	for i, a := range msg.Args {
		if inner, ok := i18n.Embedded(a); ok {
			for j := range inner {
				inner[j] = panel(inner[j])
			}
			msg.Args[i] = i18n.Embed(inner...)
		}
	}
	return msg
}

// bounded is what a jar or Modrinth says, as it can be shown: no controls, and not too long.
func bounded(s string) string { return fit(plain(s), shownMost) }

// modColumns are how wide the columns of the table are. The games are a column only where
// all of the rest fits with them, the widest marks too.
type modColumns struct {
	names, versions, notes, marks int
	games                         bool
}

// table is a row for each mod shown. The columns are as wide as all of the mods need, so
// they do not move with the filter.
func (s *modsScreen) table(m *model, w int) (b block) {
	all := s.list.Installed
	if len(all) == 0 {
		b.add(m.look.dim.Render(fit(m.p.T("cli.mods_none"), w)))
		return b
	}
	var c modColumns
	games := 0
	for _, j := range all {
		c.names = max(c.names, min(modName, width(nameOf(j))))
		c.versions = max(c.versions, min(modVersion, width(plain(j.Version))))
		games = max(games, width(s.games(m, j)))
	}
	for _, j := range all {
		_, note := s.cells(m, j, c.versions)
		c.notes = max(c.notes, width(note))
	}
	for _, a := range []string{"update", "remove"} {
		c.marks = max(c.marks, width("  ["+present.Action(m.p, a)+"]"))
	}
	c.games = games > 0 && c.rest()+c.marks+2+games <= w
	shown := s.shown()
	if len(shown) == 0 {
		b.add(m.look.dim.Render(fit(m.p.T("tui.mods.no_match"), w)))
	}
	for i, j := range shown {
		s.row(m, &b, i, j, c, w)
	}
	return b
}

// rest is how wide a row is up to its marks: the lead, the box, the name, the version and the note.
func (c modColumns) rest() int { return 2 + 3 + 1 + c.names + 1 + 1 + c.versions + 2 + c.notes }

// row adds a mod: its box, its name and version, what is known of it, the update or the
// removal marked and, where they fit, its games. Where there is no room, what is known goes first.
func (s *modsScreen) row(m *model, b *block, i int, j api.Mod, c modColumns, w int) {
	focused := j.File == s.focus && s.button == 0 && !s.filtering && !m.tabbing && m.popup == nil
	lead, after := "  ", " "
	if focused { // without colours the brackets say where the focus is
		lead = m.look.cyan.Render("▸") + " "
		if m.look.plainButtons {
			lead, after = "▸[", "]"
		}
	}
	box := "[ ]"
	if s.staysOn(j) {
		box = "[x]"
	}
	if slices.ContainsFunc(s.marks(j.File), func(c state.ModChange) bool { return c.Action != "update" }) {
		box = m.look.yellow.Render(box)
	}
	name := pad(nameOf(j), c.names)
	if focused {
		name = m.look.bold.Render(name)
	}
	version, note := s.cells(m, j, c.versions)
	tail := ""
	for _, c := range s.marks(j.File) {
		if !onOff(c.Action) {
			tail += "  " + m.look.yellow.Render("["+present.Action(m.p, c.Action)+"]")
		}
	}
	line := lead + box + " " + name + after + " " + version + "  " + note
	switch room := w - width(tail); {
	case c.games:
		line = pad(line, c.rest()) + pad(tail, c.marks) + "  " + s.games(m, j)
	case width(line) > room:
		line = fit(line, room) + tail
	default:
		line += tail
	}
	line = fit(line, w)
	y := len(b.rows)
	b.add(line)
	markX, nameX := width(lead), width(lead+box)+1
	b.zones = append(b.zones, zone{x0: 0, y: y, text: ansi.Strip(lead + box), do: markMod, button: i}, // the lead too, to be easy to hit
		zone{x0: nameX, y: y, text: strings.TrimRight(ansi.Cut(ansi.Strip(line), nameX, width(line)), " "), do: pickMod, button: i})
	if focused {
		b.cursor = underline(markX, y)
	}
}

// cells are the version of a jar, as wide as versions, and its note: the new version
// known, or else what is known of it.
func (s *modsScreen) cells(m *model, j api.Mod, versions int) (version, note string) {
	if u, ok := s.newer(j); ok {
		from, to := plain(j.Version), plain(u.To)
		return pad(present.Differing(from, to, versions), versions), m.look.cyan.Render("→ " + present.Differing(to, from, modVersion))
	}
	return pad(plain(j.Version), versions), s.note(m, j)
}

// gameRange is the oldest and the newest game that the version of a jar is for.
func gameRange(j api.Mod) string {
	if len(j.Games) == 0 {
		return ""
	}
	newest, oldest := fit(plain(j.Games[0]), modVersion), fit(plain(j.Games[len(j.Games)-1]), modVersion)
	if newest == oldest {
		return newest
	}
	return oldest + " – " + newest
}

// otherGame is whether the version of a jar is known not to be for the game of the server.
func (s *modsScreen) otherGame(j api.Mod) bool {
	return len(j.Games) > 0 && s.list.Game != "" && !slices.Contains(j.Games, s.list.Game)
}

// games is the column of the games of a jar, with a yellow "!" if none is the server's.
func (s *modsScreen) games(m *model, j api.Mod) string {
	if s.otherGame(j) {
		return gameRange(j) + " " + m.look.yellow.Render("!")
	}
	return gameRange(j)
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

// info is the row under the mods: the filter while it is written, or else what is known of
// the mod with the focus; and at its right, which of the mods shown are seen.
func (s *modsScreen) info(m *model, w, rows int) (b block) {
	page := ""
	if n := len(s.shown()); n > 0 && rows > 0 {
		first, last := 0, n-1
		if n > rows {
			first, last = seenRows(n, rows, s.scroll)
		}
		page = "  " + m.p.T("tui.mods.page", strconv.Itoa(first+1), strconv.Itoa(last+1), strconv.Itoa(n))
	}
	room := max(0, w-width(page))
	left := m.look.dim.Render(fit(s.facts(m), room))
	if s.filtering {
		field := s.filter.prompt(m.look.cyan.Render(m.p.T("tui.filter_prompt")+" › "), room)
		left, b.cursor = field.rows[0], field.cursor
	}
	b.add(fit(pad(left, room)+m.look.dim.Render(page), w))
	return b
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

// marked is the row of the changes marked, of those taken out, or of how to mark them.
func (s *modsScreen) marked(m *model, w int) string {
	dropped := ""
	if len(s.dropped) > 0 {
		dropped = m.look.yellow.Render("!") + " " + m.p.T("tui.mods.dropped", strings.Join(s.dropped, ", "))
	}
	if len(s.changes) == 0 {
		if dropped != "" {
			return fit(dropped, w)
		}
		return m.look.dim.Render(fit(m.p.T("tui.mods.nothing_marked"), w))
	}
	all := make([]string, len(s.changes))
	for i, c := range s.changes {
		all[i] = s.said(m, c)
	}
	if dropped != "" { // after the count, so that it is always seen
		all = append(all, dropped)
	}
	return fit(m.look.yellow.Render(m.plural("tui.mods.marked", len(s.changes)))+" "+strings.Join(all, " · "), w)
}

// idle is when the updates were looked for.
func (s *modsScreen) idle(m *model) []para {
	l, dim := s.list, m.look.dim.Render
	look := m.p.T("tui.updates.never")
	switch {
	case !l.Checked.IsZero():
		look = m.p.T("cli.updates_checked", m.p.T("tui.backup.ago", present.Duration(m.now().Sub(l.Checked), " ")))
	case l.SomeChecked:
		look = m.p.T("tui.mods.some_checked")
	}
	return []para{{text: look, style: dim}}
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
		warnings = append(warnings, para{mark: m.look.yellow.Render("!"), text: sentence(bounded(w)), style: m.look.yellow.Render})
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
	now := m.p.T("tui.mods.enabled")
	if j.Disabled {
		now = m.p.T("tui.mods.disabled")
	}
	if j.ByChange {
		now += " · " + m.p.T("tui.mods.by_change")
	}
	facts := []string{plain(j.File)}
	if j.Version != "" {
		facts = append(facts, plain(j.Version))
	}
	text := []para{{text: now}, {text: bounded(strings.Join(facts, " · "))}}
	if games := gameRange(j); games != "" {
		text = append(text, para{text: m.p.T("tui.mods.games", games)})
	}
	if s.otherGame(j) {
		text = append(text, para{mark: m.look.yellow.Render("!"), text: m.p.T("tui.mods.other_game", plain(s.list.Game))})
	}
	if j.Partial {
		text = append(text, para{mark: m.look.yellow.Render("!"), text: m.p.T("tui.mods.not_whole")})
	}
	if marks := s.marks(j.File); len(marks) > 0 {
		actions := make([]string, len(marks))
		for i, c := range marks {
			actions[i] = present.Action(m.p, c.Action)
		}
		text = append(text, para{text: m.p.T("tui.mods.marked_as", strings.Join(actions, ", ")), style: m.look.yellow.Render})
	}
	sh := sheet{id: "mod " + d.file, title: fit(nameOf(j), shownMost), menu: true, text: append(text, para{}), buttons: []button{closing(m)}}
	mark := func(label string, loses bool, press func(m *model) tea.Cmd) {
		sh.buttons = append(sh.buttons, button{label: label, loses: loses, press: func(m *model) tea.Cmd {
			m.close()
			return press(m)
		}})
	}
	as := func(action string) func(m *model) tea.Cmd {
		return func(m *model) tea.Cmd { s.mark(j, action); return nil }
	}
	switch {
	case slices.ContainsFunc(s.marks(j.File), func(c state.ModChange) bool { return onOff(c.Action) }):
		mark(m.p.T("tui.mods.unmark"), false, func(m *model) tea.Cmd { s.unmark(j.File, onOff); return nil })
	case j.Disabled:
		mark(m.p.T("tui.mods.turn_on"), false, as("enable"))
		if j.ByChange {
			mark(m.p.T("tui.mods.keep_off"), false, as("disable"))
		}
	default:
		mark(m.p.T("tui.mods.turn_off"), false, as("disable"))
	}
	if u, ok := s.newer(j); ok && !s.isMarked(j.File, "update") {
		mark(m.p.T("tui.mods.update_to", present.Differing(plain(u.To), plain(j.Version), modVersion)), false, as("update"))
	} else if s.isMarked(j.File, "update") {
		mark(m.p.T("tui.mods.no_update"), false, as("update"))
	}
	sh.buttons = append(sh.buttons,
		button{label: m.p.T("tui.mods.change_version"), press: func(m *model) tea.Cmd { return openVersions(m, j) }},
		button{label: m.p.T("tui.mods.check"), press: func(m *model) tea.Cmd { d := &modCheck{j: j, asking: true}; return tea.Batch(m.open(d), d.ask(m)) }})
	if s.isMarked(j.File, "remove") {
		mark(m.p.T("tui.mods.no_delete"), false, as("remove"))
	} else {
		mark(m.p.T("tui.mods.delete"), true, as("remove"))
	}
	return sh
}

// openVersions opens the card of an installed mod, to choose its version.
func openVersions(m *model, j api.Mod) tea.Cmd {
	c := &modCard{catalog: m.mods.service, hit: api.ModHit{Project: j.File, Title: nameOf(j)}, add: addMod, asking: true}
	return tea.Batch(m.open(c), c.ask(m))
}

// modCheck asks Modrinth now for a newer version of a mod, which can then be marked.
type modCheck struct {
	j      api.Mod
	asking bool
	c      api.ModCheck
	err    error
}

func (d *modCheck) ask(m *model) tea.Cmd {
	b, file := m.mods.service, d.j.File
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
		if !m.mods.isMarked(d.j.File, "update") {
			s.buttons = append(s.buttons, button{label: m.p.T("tui.mods.mark_update"), press: func(m *model) tea.Cmd {
				m.close()
				m.mods.mark(d.j, "update")
				return nil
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
			m.mods.changes, m.mods.dropped, m.mods.button = nil, nil, 0
			return nil
		}},
	}}
}

// changeParas say the changes marked, and that only this panel has them.
func (m *model) changeParas() []para {
	text := []para{{text: m.plural("tui.mods.unapplied", len(m.mods.changes))}}
	for _, c := range m.mods.changes {
		text = append(text, para{mark: "·", text: m.mods.said(m, c), spare: len(text) > 4})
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

// modsAsk is the changes to apply, as they are asked for.
type modsAsk struct{ changes []state.ModChange }

// again is the same, with the backup to be chosen again: ticked.
func (a *modsAsk) again() *modsAsk { return &modsAsk{changes: a.changes} }

func (a *modsAsk) title(m *model) string { return m.p.T("tui.mods.apply_title") }

func (a *modsAsk) ask(ctx context.Context, b Mods) (api.ModsPlan, error) {
	return b.ModsPlan(ctx, a.changes)
}

// gotMods becomes the window that asks for the changes, or the one that says why they cannot
// be asked for.
func (p *planning) gotMods(m *model, msg plannedMsg) {
	if msg.err != nil {
		problems := api.Messages(msg.err)
		if free, _ := m.roomFor(msg.err, "mods.no_space", "backup.no_space"); free != nil {
			problems = append(problems, i18n.Message{Key: "tui.mods.free_in_backups"})
		}
		p.then = &blocked{title: p.mods.title(m), problems: problems, again: p}
		return
	}
	p.then = &modsDialog{ask: p.mods, plan: msg.mods, first: msg.mods.Restart, changed: p.changed}
}

// modsDialog asks before the changes are applied, as a restore is: with what they do, who is
// playing and, where files move, the backup first as a box, always ticked to begin with.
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
	var backup []para
	if plan.Restart {
		backup = append(backup, para{box: &boxField{label: m.p.T("tui.mods.backup_first"), marked: d.first, toggle: func() { d.first = !d.first }}})
	}
	if plan.Restart && !d.first {
		yellow := m.look.yellow.Render
		backup = append(backup, para{mark: yellow("!"), text: m.p.T("mods.no_backup"), style: yellow})
	}
	if d.changed {
		s.text = append(s.text, para{mark: m.look.yellow.Render("!"), text: sentence(m.p.T("update.plan_changed"))})
	}
	lines, warnings := m.modsPlanText(plan)
	s.text = append(append(s.text, lines...), warnings...)
	room := plan.NoBackup
	if d.first {
		room = api.BackupPlan{Problems: plan.Problems, Free: plan.Free}
	}
	if len(room.Problems) > 0 {
		s.id, s.buttons = "mods refused\x00"+plan.ID, []button{cancel}
		s.text = append(s.text, backup...)
		s.refused(m, room.Problems)
		if room.Free != nil {
			s.text = append(s.text, para{text: m.p.T("tui.mods.free_in_backups")})
		}
		if d.first && len(plan.NoBackup.Problems) == 0 {
			s.text = append(s.text, para{text: m.p.T("tui.mods.fits_without_backup")})
		}
		s.text = append(s.text, para{})
		return s
	}
	s.danger, s.players = true, true
	s.text = append(s.text, m.unsaved(plan.Unsaved)...)
	who, known := m.whoLeaves()
	s.text = append(s.text, spared(who)...)
	s.text = append(append(s.text, backup...), para{})
	s.id = strings.Join([]string{"mods", plan.ID, known}, "\x00")
	s.buttons = []button{cancel, {label: m.p.T("tui.update.yes"), danger: true, press: func(m *model) tea.Cmd { return m.applyMods(d.ask, plan.ID, d.first) }}}
	return s
}

// applyMods applies the changes as plan said, and follows it.
func (m *model) applyMods(ask *modsAsk, plan string, first bool) tea.Cmd {
	run, b := &opRun{kind: "mods", id: api.NewID(), mods: ask}, m.mods.service
	req := api.ApplyModsRequest{ID: run.id, Plan: plan, Changes: ask.changes, Backup: &first}
	return m.runOp(run, func(ctx context.Context) error { return b.ApplyMods(ctx, req, run.on) })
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
