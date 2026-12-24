// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/present"
)

// onboardingPage is all that the terminal shows while the onboarding is: the steps at
// the top, one of them in a frame, and the keys.
func (m *model) onboardingPage() block {
	w, h := m.width, m.height
	margin := m.margin()
	full := m.full()
	v := m.onboardingView()
	tall := h >= roomy
	var b block
	header := m.look.bold.Render("mcsctl") + "  " + m.p.T("tui.setup.header")
	steps := ""
	if v == viewForm {
		steps = m.stepsRow()
	}
	switch {
	case tall:
		b.add(header, "")
		if steps != "" {
			b.add(steps, "")
		}
	case steps != "":
		b.add(steps)
	default:
		b.add(header)
	}
	gap := 0
	if tall {
		gap = 1
	}
	// What has the focus may not fit: then the bar offers nothing that would act on it,
	// and neither do the keys. Without those hints the frame may be taller, and nothing
	// is offered either way.
	var keys block
	var frame int
	var title string
	var body block
	hidden := false
	top := 0
	if m.ob != nil {
		top = m.ob.top
	}
	for range 3 { // until the keys say what the step needs: whether it fits, and the focus
		overflow := m.ob != nil && m.ob.overflow
		if m.popup != nil {
			keys = m.look.row(m.popupHints(), full)
		} else {
			keys = m.look.row(m.onboardingHints(v, hidden), full)
		}
		frame = max(2, h-len(b.rows)-gap-len(keys.rows))
		title, body = m.onboardingBody(v, full-4, frame-2)
		if m.snug() {
			frame = min(frame, contentRows(body)+2) // as tall as the step, on a large terminal
		}
		// It scrolls to what has the focus; where nothing has it, or past the first or the
		// last that takes it, with ↑↓ and PgUp/PgDn.
		all := len(body.rows)
		body = m.scroll(body, frame-2, &top, focusing(v) && (m.ob == nil || !m.ob.free))
		if m.ob != nil {
			m.ob.rows, m.ob.overflow = frame-2, all > frame-2
		}
		cut := focusing(v) && (body.cursor == nil || body.cursor.Y >= frame-2)
		if cut == hidden && (m.ob == nil || m.ob.overflow == overflow) {
			break
		}
		hidden = cut
	}
	if m.ob != nil {
		m.ob.hidden, m.ob.top = hidden, top
	}
	b.place(m.look.frame(title, body, full, frame), margin)
	for len(b.rows) < h-len(keys.rows)-gap {
		b.add("") // the keys at the foot
	}
	if gap > 0 {
		b.add("")
	}
	m.barTop = len(b.rows)
	b.place(keys, margin)
	for i, row := range b.rows {
		b.rows[i] = fit(strings.Repeat(" ", margin)+row, w)
	}
	b.crop(h)
	b.dropHidden()
	return b
}

// stepsRow is ✓ for the steps that are done, ● for this one and ○ for the rest.
func (m *model) stepsRow() string {
	o := m.ob
	all := o.steps(m)
	var marks []string
	for i := range all {
		switch {
		case i < o.step:
			marks = append(marks, m.look.green.Render("✓"))
		case i == o.step:
			marks = append(marks, m.look.cyan.Render("●"))
		default:
			marks = append(marks, m.look.dim.Render("○"))
		}
	}
	return strings.Join(marks, " ") + "   " + m.p.T("tui.setup.step_of", strconv.Itoa(o.step+1), strconv.Itoa(len(all)))
}

// focusing tells the views where something has the focus, and the keys act on it.
func focusing(v onboardingView) bool {
	return v == viewForm || v == viewReady || v == viewConfigured || v == viewInterrupted
}

// onboardingHints are the keys of the bar, the most important first. How to leave is
// always there. If what has the focus is hidden, nothing that acts on it is.
func (m *model) onboardingHints(v onboardingView, hidden bool) []hint {
	hints := m.stepHints(v, hidden)
	// Where nothing, or only a button, has the focus, ↑↓ scroll the text; and wherever
	// it has been scrolled away from the focus. It goes before how to leave, the last.
	if o := m.ob; o != nil && o.overflow && (!focusing(v) || o.free || v != viewForm) {
		key := setupKeys.pair(setupUp, setupDown) + " " + setupKeys.shown(setupPageUp) + "/" + setupKeys.shown(setupPageDn)
		scroll := hint{key: key, label: m.p.T("tui.scroll"), do: setupPageDn}
		if o.free && hidden { // it is what the keys do now, and the first thing to say
			return append([]hint{scroll.kept()}, hints...)
		}
		hints = append(hints[:len(hints)-1], scroll, hints[len(hints)-1])
	}
	return hints
}

func (m *model) stepHints(v onboardingView, hidden bool) []hint {
	o := m.ob
	leave := alwaysKeys.hint(quit, m.p.T("tui.quit"))
	enter := func(label string) hint { return setupKeys.hint(setupNext, label).kept() }
	if hidden && v != viewForm {
		return []hint{leave}
	}
	switch v {
	case viewForm:
	case viewProgress:
		switch {
		case !o.run.ended:
			return []hint{leave}
		case o.run.err == nil:
			return []hint{enter(m.p.T("tui.setup.to_summary")), leave}
		}
		return []hint{enter(m.p.T("tui.back")), leave}
	case viewLoading:
		if l := o.lists[listKey{}]; l != nil && l.err != nil {
			return []hint{enter(m.p.T("tui.setup.retry_short")), leave}
		}
		return []hint{leave}
	case viewConfigured, viewReady:
		return []hint{enter(m.p.T("tui.setup.to_summary")), leave}
	case viewInterrupted:
		return []hint{enter(m.p.T("tui.setup.again_short")), leave}
	default:
		return []hint{leave}
	}
	leave.label, leave.short = m.p.T("tui.setup.quit"), leave.label
	var hints []hint
	f := o.focused(m)
	next := m.p.T("tui.setup.next")
	// The way on is named right after the key for the focus: Tab, to the button that goes
	// on, or from Back, ← to it. It is never shortened, as "Tab Install" would read as if
	// Tab installed: the others are, to make room for it.
	onward := m.p.T("tui.setup.to_next")
	switch {
	case o.current(m) == stepSummary && m.recovering():
		onward = m.p.T("tui.setup.to_recover")
	case o.current(m) == stepSummary:
		onward = m.p.T("tui.setup.to_install")
	}
	way := setupKeys.hint(setupZone, onward).kept()
	if f.kind == fieldBack {
		way = setupKeys.hint(setupLess, onward).kept()
	}
	switch {
	case hidden:
	case f.kind == fieldList:
		hints = append(hints, enter(next), way, setupKeys.hint(setupToggle, m.p.T("tui.popup.choose")))
	case f.kind == fieldSlider, f.kind == fieldEvery, f.kind == fieldKeep:
		hints = append(hints, hint{key: setupKeys.pair(setupLess, setupMore), label: m.p.T("tui.setup.change"), do: setupMore}.kept(), way,
			setupKeys.hint(setupNext, next)) // the way on is named already
	case f.kind == fieldSearch:
		hints = append(hints, enter(m.p.T("tui.popup.open")), way)
	case f.kind == fieldTests, f.kind == fieldHardcore, f.kind == fieldEULA, f.kind == fieldMod: // Enter marks it too
		mark := setupKeys.hint(setupToggle, m.p.T("tui.setup.mark")).kept()
		mark.short = m.p.T("tui.setup.mark_short") // "☐/☑" where "marcar" leaves no room for the way on
		hints = append(hints, mark, way)
	case f.kind == fieldBack: // "back", as the button: Esc is the step before
		hints = append(hints, enter(m.p.T("tui.setup.back_short")), way)
	case f.kind == fieldInstall && o.current(m) != stepSummary:
		hints = append(hints, enter(next))
	case f.kind == fieldInstall && m.recovering():
		hints = append(hints, enter(m.p.T("tui.setup.recover_short")))
	case f.kind == fieldInstall:
		hints = append(hints, enter(m.p.T("tui.setup.install_short")))
	default: // a field to write in
		hints = append(hints, enter(next), way)
	}
	// While the text is scrolled away from the focus the next key only brings it back:
	// neither Esc nor ↑↓ do what they would, and the bar says how it scrolls instead.
	all := o.fields(m)
	if o.step > 0 && !hidden {
		hints = append(hints, setupKeys.hint(setupBack, m.p.T("tui.setup.step_before")))
	}
	switch {
	case o.free:
	case f.onButtons() && o.hasBack():
		hints = append(hints, hint{key: setupKeys.pair(setupLess, setupMore), label: m.p.T("tui.popup.choose"), do: setupMore})
	case !f.onButtons() && (len(all) > 1 || f.kind == fieldList && o.count() > 1):
		hints = append(hints, hint{key: setupKeys.pair(setupUp, setupDown), label: m.p.T("tui.move"), do: setupDown})
	}
	return append(hints, setupKeys.hint(toggleMouse, m.mouseLabel()), leave)
}

// onboardingBody is what goes in the frame, w by h, and its title.
func (m *model) onboardingBody(v onboardingView, w, h int) (title string, b block) {
	o := m.ob
	para := func(text string, style lipgloss.Style) {
		for _, row := range wrap(text, w) {
			b.add(style.Render(row))
		}
	}
	plainStyle := lipgloss.NewStyle()
	switch v {
	case viewOffline:
		return "mcsctl", m.problem(w)
	case viewLoading:
		if l := o.lists[listKey{}]; l != nil && l.err != nil {
			para("✗ "+sentence(m.explain(l.err)), m.look.red)
			return "mcsctl", b
		}
		para(m.p.T("tui.setup.asking"), m.look.dim)
		return "mcsctl", b
	case viewWatching:
		op := m.st.Operation
		text := m.p.T("tui.setup.installing")
		if op.User != "" {
			text = m.p.T("tui.setup.busy", plain(op.User))
		}
		if !op.Since.IsZero() {
			text += " · " + elapsed(m.now().Sub(op.Since))
		}
		for i, row := range wrap(text, w-2) {
			mark := m.spinner()
			if i > 0 {
				mark = " "
			}
			b.add(mark + " " + m.look.yellow.Render(row))
		}
		b.add("")
		para(m.p.T("tui.setup.goes_on"), m.look.dim)
		return m.p.T("tui.setup.installing"), b
	case viewReady:
		para("✓ "+m.p.T("cli.ready"), m.look.green)
		b.add("")
		b.place(m.buttonRow([]setupButton{{m.p.T("tui.setup.to_summary_button"), 0, true, true}}, w), 0)
		return "mcsctl", b
	case viewConfigured:
		para("✓ "+m.p.T("tui.setup.exists", present.Server(m.st)), m.look.green)
		para(m.p.T("tui.setup.nothing_to_do"), plainStyle)
		b.add("")
		b.place(m.buttonRow([]setupButton{{m.p.T("tui.setup.to_summary_button"), 0, true, true}}, w), 0)
		return "mcsctl", b
	case viewForeign:
		dir := m.p.T("tui.setup.the_folder")
		if o.base != nil {
			dir = plain(o.base.Dir)
		}
		para(m.p.T("tui.setup.foreign.text", dir), plainStyle)
		if o.base != nil && len(o.base.Entries) > 0 {
			names := make([]string, len(o.base.Entries))
			for i, n := range o.base.Entries {
				names[i] = plain(n)
			}
			text := strings.Join(names, ", ")
			if more := o.base.EntryCount - len(names); more > 0 {
				text += " " + m.p.T("tui.and_more", strconv.Itoa(more))
			}
			for _, row := range wrap(text, w-2) {
				b.add("  " + m.look.bold.Render(row))
			}
		}
		b.add("")
		para(m.p.T("tui.setup.foreign.untouched"), plainStyle)
		para(m.p.T("tui.setup.foreign.how"), plainStyle)
		return m.p.T("tui.setup.foreign"), b
	case viewInterrupted:
		dir := m.p.T("tui.setup.the_folder")
		if o.base != nil {
			dir = plain(o.base.Dir)
		}
		para("! "+m.p.T("tui.setup.interrupted.text", dir), m.look.yellow)
		b.add("")
		para(m.p.T("tui.setup.interrupted.again"), plainStyle)
		b.add("")
		b.place(m.buttonRow([]setupButton{{m.p.T("tui.setup.again"), 0, true, true}}, w), 0)
		return m.p.T("tui.setup.interrupted"), b
	case viewProgress:
		return m.progressBody(w, h)
	}
	if o.ended != "" {
		para("! "+o.ended, m.look.yellow)
		b.add("")
	}
	var step block
	switch o.current(m) {
	case stepType:
		title, step = m.p.T("tui.setup.type"), m.typeStep(w)
	case stepVersion:
		title, step = m.p.T("tui.setup.version"), m.versionStep(w, h)
	case stepMods:
		title, step = m.modsTitle(), m.modsStep(w)
	case stepMemory:
		title, step = m.p.T("tui.setup.memory"), m.memoryStep(w)
	case stepAccess:
		title, step = m.p.T("tui.setup.access"), m.accessStep(w)
	case stepBackups:
		title, step = m.p.T("tui.backups"), m.backupsStep(w)
	default:
		title, step = m.p.T("tui.setup.summary"), m.summaryStep(w)
	}
	b.place(step, 0)
	if o.current(m) != stepSummary { // the last step draws its own, after what it says
		b.add("")
		waits := o.current(m) == stepMods && o.modsAsking
		b.place(m.stepButtons(m.p.T("tui.setup.next_button"), !waits, w), 0)
	}
	return title, b
}

// stepButtons are those of a step: the one that goes on first, and Back after it, as the
// buttons of the draft in the settings.
func (m *model) stepButtons(label string, enabled bool, w int) block {
	o := m.ob
	f := o.focused(m)
	all := []setupButton{{label, clickInstall, f.kind == fieldInstall, enabled}}
	if o.hasBack() {
		all = append(all, setupButton{m.p.T("tui.setup.back"), clickBack, f.kind == fieldBack, true})
	}
	return m.buttonRow(all, w)
}

// item draws something that can be chosen, with the focus or not. Without colours the
// brackets say where the focus is, and only that.
func (m *model) item(text string, focused bool, style lipgloss.Style) (shown string, drawn string) {
	switch {
	case focused && m.look.plainButtons:
		drawn = "[" + text + "]"
		return m.look.tab.Bold(true).Render(drawn), drawn
	case focused:
		drawn = " " + text + " "
		return m.look.tab.Bold(true).Render(drawn), drawn
	}
	drawn = " " + text + " "
	return style.Render(drawn), drawn
}

// option adds a row of a list: its mark, its label, and what is said of it after a
// column of labelWidth. The mark says whether it is chosen, and the focus is apart:
// moving it over an option does not choose it.
func (m *model) option(b *block, t int, selected, focused bool, label string, labelWidth int, note string, w int) {
	mark, style := "○", lipgloss.NewStyle()
	if selected {
		mark, style = "●", m.look.green
	}
	m.choiceRow(b, t, focused, mark+" "+pad(label, labelWidth), style, note, w)
}

// choiceRow adds a row that can be clicked and has the cursor when it has the focus,
// with a note after it.
func (m *model) choiceRow(b *block, t int, focused bool, text string, style lipgloss.Style, note string, w int) {
	shown, drawn := m.item(text, focused, style)
	b.zones = append(b.zones, zone{x0: 0, y: len(b.rows), text: drawn, do: setupClick, button: t})
	if focused {
		b.cursor = underline(1, len(b.rows))
	}
	if note != "" {
		shown += "  " + fit(note, max(0, w-width(drawn)-2))
	}
	b.add(shown)
}

// checkbox adds a box to mark, with its label and what is said of it.
func (m *model) checkbox(b *block, t int, marked, focused bool, label, note string, w int) {
	mark, style := "☐", lipgloss.NewStyle()
	if marked {
		mark, style = "☑", m.look.green
	}
	m.choiceRow(b, t, focused, mark+" "+label, style, note, w)
}

// input adds a field to write in, after a label.
func (m *model) input(b *block, t int, in *textField, before string, focused bool, w int) {
	lead := before + "› "
	value := in.fitTo(max(1, w-width(lead)-3))
	shown, drawn := m.item(lead+value, focused, m.look.cyan)
	shown = in.marked(shown, value, 1+width(lead), focused)
	if focused {
		if c := in.Cursor(); c != nil {
			c.X, c.Y = min(c.X+1+width(lead), w-1), len(b.rows)
			b.cursor = c
		}
	}
	b.zones = append(b.zones, zone{x0: 0, y: len(b.rows), text: drawn, do: setupClick, button: t})
	b.add(shown)
}

func (m *model) dimRows(b *block, text string, w int) {
	for _, row := range wrap(text, w) {
		b.add(m.look.dim.Render(row))
	}
}

func (m *model) problemRows(b *block, text string, w int) {
	if text == "" {
		return
	}
	for _, row := range wrap(text, w-2) {
		b.add("  " + m.look.red.Render(row))
	}
}

// what the loaders are for, as the approved screens say it.
var loaderNotes = map[string]string{"fabric": "tui.setup.fabric", "paper": "tui.setup.paper", "vanilla": "tui.setup.vanilla"}

func (m *model) typeStep(w int) (b block) {
	o := m.ob
	b.add(m.p.T("tui.setup.type.ask"), "")
	f := o.focused(m)
	size := 8
	for _, name := range o.loaders() {
		size = max(size, width(name))
	}
	for i, name := range o.loaders() {
		focused := f.is(field{kind: fieldList, option: i})
		note := ""
		if key, ok := loaderNotes[name]; ok {
			note = m.p.T(key)
		}
		if name == "fabric" {
			note = m.look.bold.Render(m.p.T("tui.setup.recommended")) + " " + note
		}
		m.option(&b, i, name == o.loader, focused, present.Capital(name), size, note, w)
	}
	b.add("")
	m.dimRows(&b, m.p.T("tui.setup.type.later"), w)
	return b
}

// clickVersion is added to the place of a version in its list, for a click on it.
const clickVersion = 1 << 12

// aSeries is how a version begins in its series: 26.3 for 26.3.1 and 26.3-rc-1, 1.21 for
// 1.21.4; and the year for a snapshot such as 24w14a.
var aSeries = regexp.MustCompile(`^(\d+\.\d+|\d+w)`)

func series(v string) string {
	if s := aSeries.FindString(v); s != "" {
		return s
	}
	return v
}

// listRow is a row of the list of the versions: the name of a series, a version, or what
// says that more are coming.
type listRow struct {
	series  string
	entry   int // the option, or -1
	loading bool
}

// versionRows are the rows of the list from the option top, at most h: the name of the
// series of top first, so that where it is can be told, and that of each other series
// before its first version. Only those rows are looked at, however long the list is.
func (o *onboardingScreen) versionRows(top, h int) (rows []listRow) {
	l := o.list()
	n := o.count()
	known := 0
	if l != nil && !l.failed() {
		known = len(l.versions())
	}
	last := ""
	for i := top; len(rows) < h; i++ {
		switch {
		case i < known:
			v := l.versions()[i]
			if s := series(v); s != last {
				if rows = append(rows, listRow{series: s, entry: -1}); len(rows) == h {
					return rows
				}
				last = s
			}
			rows = append(rows, listRow{entry: i})
		case i < n: // asking again
			rows = append(rows, listRow{entry: i})
		case l != nil && (l.more() || l.fetching) && i == n:
			rows = append(rows, listRow{entry: -1, loading: true})
		default:
			return rows
		}
	}
	return rows
}

// shows reports whether the option i is in the rows.
func shows(rows []listRow, i int) bool {
	return slices.ContainsFunc(rows, func(r listRow) bool { return r.entry == i && !r.loading })
}

func (m *model) versionStep(w, h int) (b block) {
	o := m.ob
	b.add(m.p.T("tui.setup.version.ask"), "")
	l := o.list()
	f := o.focused(m)
	switch {
	case l == nil:
		m.dimRows(&b, m.p.T("tui.setup.looking", present.Capital(o.loader)), w)
	default:
		if l.failed() {
			msgs := l.o.VersionsError
			if l.err != nil {
				msgs = api.Messages(l.err)
			}
			for i, msg := range msgs {
				text := sentence(plain(m.p.M(msg)))
				if i == 0 {
					text = "✗ " + text
				}
				for _, row := range paragraph(text, w) {
					b.add(m.look.red.Render(row.text))
				}
			}
			b.add("")
		}
		// A window of the list, around where the focus is in it: about seven rows, fewer
		// where the screen is small; the rest of the step is seen under it.
		o.listRows = max(3, min(8, h-9))
		cur := o.cursor
		o.listTop = max(0, min(o.listTop, cur))
		rows := o.versionRows(o.listTop, o.listRows)
		if !shows(rows, cur) { // straight to where it is seen last, then a row or two more
			o.listTop = max(o.listTop, cur-o.listRows+1)
			rows = o.versionRows(o.listTop, o.listRows)
		}
		for !shows(rows, cur) && o.listTop < cur {
			o.listTop++
			rows = o.versionRows(o.listTop, o.listRows)
		}
		newest := ""
		if s := o.lists[listKey{o.loader, false}]; s != nil && !s.failed() && len(s.o.Versions) > 0 {
			newest = s.o.Versions[0]
		}
		size := 8
		for _, row := range rows {
			if row.entry >= 0 && !o.entry(row.entry).retry {
				size = max(size, width(plain(o.entry(row.entry).version)))
			}
		}
		for _, row := range rows {
			switch {
			case row.loading:
				b.add("  " + m.look.dim.Render(fit(m.p.T("tui.setup.loading_versions"), w-2)))
			case row.entry < 0:
				b.add(" " + m.look.bold.Render(fit(row.series, w-1)))
			default:
				i := row.entry
				c := o.entry(i)
				focused := f.kind == fieldList && f.option == i
				label, note := plain(c.version), ""
				switch {
				case c.retry: // a row of its own: nothing to choose in it
					shown, drawn := m.item(m.p.T("tui.setup.retry"), focused, m.look.cyan)
					b.zones = append(b.zones, zone{x0: 0, y: len(b.rows), text: drawn, do: setupClick, button: clickVersion + i})
					if focused {
						b.cursor = underline(1, len(b.rows))
					}
					row := shown
					if l.fetchErr != nil { // why the older ones could not be had
						note = "✗ " + sentence(plain(m.explain(l.fetchErr)))
						row += "  " + m.look.red.Render(fit(note, max(0, w-width(drawn)-2)))
					}
					b.add(row)
					continue
				case c.version == newest:
					note = m.look.bold.Render(m.p.T("tui.setup.recommended_version"))
				case !o.stable(c.version):
					note = m.look.yellow.Render(m.p.T("tui.setup.test"))
				}
				m.option(&b, clickVersion+i, i == o.choice && !c.retry, focused, label, size, note, w)
			}
		}
		if o.gaveWay != "" { // a choice never changes without a word
			for _, row := range wrap(o.gaveWay, w-2) {
				b.add("  " + m.look.yellow.Render(row))
			}
		}
		if o.planning != nil {
			b.add("  " + m.look.dim.Render(fit(m.p.T("tui.setup.checking", plain(o.planning.version)), w-2)))
		} else {
			m.problemRows(&b, o.problem, w)
		}
	}
	b.add("")
	m.checkbox(&b, o.slot(m, field{kind: fieldTests}), o.tests, f.kind == fieldTests, m.p.T("tui.setup.tests"), "", w)
	b.add("")
	m.dimRows(&b, m.p.T("tui.setup.same"), w)
	m.dimRows(&b, m.p.T("tui.setup.never"), w)
	return b
}

// modsTitle is that of the Mods step: Plugins with Paper.
func (m *model) modsTitle() string {
	if m.ob.loader == "paper" {
		return m.p.T("tui.setup.plugins")
	}
	return m.p.T("tui.setup.mods")
}

// modsStep is a box for each mod, the suggested first, and the search for more.
func (m *model) modsStep(w int) (b block) {
	o := m.ob
	f := o.focused(m)
	ask := "tui.setup.mods.ask"
	if o.loader == "paper" {
		ask = "tui.setup.plugins.ask"
	}
	b.add(wrap(m.p.T(ask), w)...)
	b.add("")
	switch {
	case o.modsAsking:
		m.dimRows(&b, m.p.T("tui.setup.mods.asking"), w)
	case o.modsErr != nil:
		for _, row := range wrap("! "+m.p.T("tui.setup.mods.offline"), w) {
			b.add(m.look.yellow.Render(row))
		}
	case len(o.mods) == 0:
		m.dimRows(&b, m.p.T("tui.setup.mods.none"), w)
	}
	size := 0
	for _, s := range o.mods {
		size = max(size, width(clean(s.Title, mods.MaxTitle)))
	}
	size = min(size, cardTitle, max(4, w/2))
	for i, s := range o.mods {
		note := clean(s.Version.Number, mods.MaxNumber)
		if s.Version.Beta {
			note += " " + m.p.T("cli.mods_beta")
		}
		at := field{kind: fieldMod, option: i}
		m.checkbox(&b, o.slot(m, at), s.Ticked, f.is(at), pad(fit(clean(s.Title, mods.MaxTitle), size), size), m.look.dim.Render(note), w)
	}
	if len(o.missing) > 0 && !o.modsAsking {
		names := make([]string, len(o.missing))
		for i, n := range o.missing {
			names[i] = clean(n, mods.MaxTitle)
		}
		for _, row := range wrap(m.p.T("tui.setup.mods.missing", plain(o.modsFor.game), strings.Join(names, ", ")), w) {
			b.add(m.look.yellow.Render(row))
		}
	}
	b.add("")
	m.choiceRow(&b, o.slot(m, field{kind: fieldSearch}), f.kind == fieldSearch, m.p.T("tui.setup.search_more"), m.look.cyan, "", w)
	m.problemRows(&b, o.problem, w)
	b.add("")
	m.dimRows(&b, m.p.T("tui.setup.mods.later"), w)
	return b
}

// modsLine is what the summary says of the mods that are installed.
func (m *model) modsLine() string {
	var all []string
	for _, s := range m.ob.ticked() {
		all = append(all, clean(s.Title, mods.MaxTitle)+" "+clean(s.Version.Number, mods.MaxNumber))
	}
	if len(all) == 0 {
		return m.p.T("tui.mods.none")
	}
	return strings.Join(all, ", ")
}

func (m *model) memoryStep(w int) (b block) {
	o := m.ob
	b.add(m.p.T("tui.setup.memory.ask"), "")
	most := o.most()
	unit := " " + m.p.T("unit.gb")
	low, high := "1"+unit, strconv.Itoa(most)+unit
	cells := max(4, min(40, w-6-width(low)-width(high)))
	at := 0
	if most > 1 {
		at = (o.memory - 1) * (cells - 1) / (most - 1)
	}
	knob := "●"
	if m.look.plainButtons {
		knob = "[●]"
	}
	bar := m.look.green.Render(strings.Repeat("━", at)) + m.look.tab.Bold(true).Render(knob) + m.look.dim.Render(strings.Repeat("─", cells-1-at))
	b.cursor = underline(3+width(low)+1+at, len(b.rows))
	b.add("  " + low + " " + bar + " " + high)
	b.add("")
	text := m.p.T("tui.setup.memory.unknown")
	if o.base != nil && o.base.MemoryTotal > 0 {
		text = m.p.T("tui.setup.memory.machine", m.p.Bytes(i18n.RoundedDown(o.base.MemoryTotal)))
	}
	value := strconv.Itoa(o.memory) + unit
	for i, row := range wrap(text, max(1, w-4-width(value)-3)) {
		lead := strings.Repeat(" ", width(value))
		if i == 0 {
			lead = m.look.bold.Render(value)
		}
		b.add("  " + lead + "   " + row)
	}
	return b
}

func (m *model) accessStep(w int) (b block) {
	o := m.ob
	f := o.focused(m)
	b.add(m.p.T("tui.setup.access.ask"), "")
	invited := m.p.T("tui.setup.invited")
	anybody := m.p.T("tui.setup.anybody")
	size := max(width(invited), width(anybody))
	m.option(&b, 0, !o.open, f.is(field{kind: fieldList}), invited, size,
		m.p.T("tui.setup.whitelist")+" "+m.look.bold.Render(m.p.T("tui.setup.recommended")), w)
	m.option(&b, 1, o.open, f.is(field{kind: fieldList, option: 1}), anybody, size, "", w)
	b.add("")
	for _, row := range wrap(m.p.T("tui.setup.admin"), w) {
		b.add(row)
	}
	m.input(&b, 2, &o.admin, "", f.kind == fieldAdmin, w)
	if f.kind == fieldAdmin {
		m.problemRows(&b, o.problem, w)
	}
	b.add("")
	m.checkbox(&b, 3, o.hardcore, f.kind == fieldHardcore, m.p.T("tui.setup.hardcore"), m.p.T("tui.setup.hardcore_info"), w)
	b.add("")
	m.dimRows(&b, m.p.T("tui.setup.group"), w)
	return b
}

// summaryStep says what is going to be done, and asks for the EULA if a server is
// created.
func (m *model) summaryStep(w int) (b block) {
	o := m.ob
	f := o.focused(m)
	b.add(m.p.T("tui.setup.plan"), "")
	labels := []string{m.p.T("tui.setup.server"), m.p.T("tui.setup.access"), m.p.T("tui.setup.mode"), "Java", m.p.T("tui.setup.memory"), m.p.T("tui.backups"), m.modsTitle()}
	size := 0
	for _, l := range labels {
		size = max(size, width(l))
	}
	line := func(label, value string, style lipgloss.Style) {
		rows := wrap(value, max(1, w-size-5))
		for i, row := range rows {
			lead := strings.Repeat(" ", size)
			if i == 0 {
				lead = pad(label, size)
			}
			b.add("  " + lead + "   " + style.Render(row))
		}
	}
	plainStyle := lipgloss.NewStyle()
	gb := strconv.Itoa(o.memory)
	if !o.moved && o.base != nil {
		bytes, _ := config.MemoryBytes(cmp.Or(o.memNow, o.base.MemoryDefault))
		gb = present.Gigabytes(m.p, bytes)
	}
	if m.recovering() {
		server := m.p.T("tui.setup.the_server")
		if o.base != nil && o.base.Found != nil {
			f := o.base.Found
			server = m.p.T("tui.setup.found", present.Capital(plain(f.Loader)), plain(f.GameVersion), plain(f.World))
		}
		line(labels[0], server, plainStyle)
		line(labels[4], gb+" "+m.p.T("unit.gb"), plainStyle)
		b.add("")
		para := func(text string, style lipgloss.Style) {
			for _, row := range wrap(text, w) {
				b.add(style.Render(row))
			}
		}
		para("! "+m.p.T("tui.setup.no_settings"), m.look.yellow)
		para(m.p.T("tui.setup.cli", "mcsctl setup --recover"), plainStyle)
		b.add("")
		m.dimRows(&b, m.p.T("tui.setup.nothing_yet"), w)
		b.add("")
		b.place(m.stepButtons(m.p.T("tui.setup.recover"), true, w), 0)
		return b
	}
	p := o.planned()
	server := m.p.T("tui.setup.server_line", present.Capital(o.loader), plain(o.version()), gb)
	if p != nil && p.Unstable {
		server += " · " + m.p.T("tui.setup.test")
	}
	line(labels[0], server, plainStyle)
	if o.hasMods() {
		line(labels[6], m.modsLine(), plainStyle)
	}
	access := m.p.T("tui.setup.access_invited")
	if o.open {
		access = m.p.T("tui.setup.access_anybody")
	}
	if name := strings.TrimSpace(o.admin.Value()); name != "" {
		access += " · " + m.p.T("tui.setup.admin_is", plain(name))
	}
	line(labels[1], access, plainStyle)
	mode := m.p.T("tui.setup.no")
	if o.hardcore {
		mode = m.p.T("tui.setup.yes")
	}
	line(labels[2], mode, plainStyle)
	line(labels[5], m.backupsLine(), plainStyle)
	switch {
	case p == nil:
		line(labels[3], "…", m.look.dim)
	case p.JavaFound:
		line(labels[3], m.p.T("tui.setup.java_found", strconv.Itoa(p.JavaMajor)), plainStyle)
	default:
		line(labels[3], m.p.T("tui.setup.java_missing", strconv.Itoa(p.JavaMajor), plain(p.JavaHint)), m.look.red)
	}
	b.add("")
	m.checkbox(&b, 0, o.eula, f.kind == fieldEULA, m.p.T("tui.setup.eula"), m.look.cyan.Render("aka.ms/MinecraftEULA"), w)
	b.add("")
	if m.st.Setup == api.SetupInterrupted {
		for _, row := range wrap("! "+m.p.T("tui.setup.clears"), w) {
			b.add(m.look.yellow.Render(row))
		}
	}
	m.dimRows(&b, m.p.T("tui.setup.nothing_yet"), w)
	if o.hint != "" {
		for _, row := range wrap(o.hint, w) {
			b.add(m.look.yellow.Render(row))
		}
	}
	b.add("")
	b.place(m.stepButtons(m.p.T("tui.setup.install"), o.ready(m), w), 0)
	return b
}

type setupButton struct {
	label   string
	target  int
	focused bool
	enabled bool
}

// buttonRow draws buttons side by side, as in a pop-up, or one under the other where they
// do not fit in w. One that cannot be pressed yet is dim, and says why when it is.
func (m *model) buttonRow(all []setupButton, w int) (b block) {
	total := 0
	for _, it := range all {
		total += width(it.label) + 6
	}
	column := total-2 > w
	row, x := "", 0
	for _, it := range all {
		text := "  " + it.label + "  "
		if it.focused && m.look.plainButtons {
			text = "[ " + it.label + " ]"
		}
		style := m.look.button(it.focused, false)
		if !it.enabled {
			style = m.look.dim
			if it.focused {
				style = m.look.dim.Reverse(true)
			}
		}
		if column && x > 0 {
			b.add(strings.TrimRight(row, " "))
			row, x = "", 0
		}
		y := len(b.rows)
		b.zones = append(b.zones, zone{x0: x, y: y, text: text, do: setupClick, button: it.target})
		if it.focused {
			b.cursor = underline(x+2, y)
		}
		row += style.Render(text) + "  "
		x += width(text) + 2
	}
	b.add(strings.TrimRight(row, " "))
	return b
}

// progressBody is how the installation asked from here goes: what has been done, what
// is being done, and how it ended. If it does not fit, the last of it.
func (m *model) progressBody(w, h int) (string, block) {
	r := m.ob.run
	title := m.p.T("tui.setup.installing")
	if r.recover {
		title = m.p.T("tui.setup.recovering")
	}
	var rows []string
	last := -1
	for i, l := range r.lines {
		if !l.warning {
			last = i
		}
	}
	for i, l := range r.lines {
		mark := m.look.green.Render("✓")
		switch {
		case l.warning:
			mark = m.look.yellow.Render("!")
		case i == last && !r.ended:
			mark = m.spinner()
		case i == last && r.err != nil:
			mark = m.look.red.Render("✗")
		}
		style := lipgloss.NewStyle()
		if l.warning {
			style = m.look.yellow
		}
		for j, row := range wrap(l.text, w-2) {
			lead := mark
			if j > 0 {
				lead = " "
			}
			rows = append(rows, lead+" "+style.Render(row))
		}
	}
	steps := len(rows) // what comes after them is how it ended, which is seen first
	rows = append(rows, "")
	switch {
	case !r.ended:
		for _, row := range wrap(m.p.T("tui.setup.goes_on"), w) {
			rows = append(rows, m.look.dim.Render(row))
		}
	case r.err == nil:
		rows = append(rows, m.look.green.Bold(true).Render("✓ "+m.p.T("cli.ready")))
		then := "cli.whitelist"
		if r.req.Open {
			then = "cli.open"
		}
		if !r.recover {
			for _, row := range paragraph(m.p.T(then), w) {
				rows = append(rows, row.text)
			}
		}
	default:
		rows = append(rows, m.look.red.Bold(true).Render("✗ "+m.p.T("tui.setup.failed")))
		for _, row := range paragraph(sentence(m.explain(r.err)), w) {
			rows = append(rows, m.look.red.Render(row.text))
		}
	}
	// Once it ends, Enter goes on: to the summary, or back to the steps. The button says so.
	var next block
	if r.ended {
		label := m.p.T("tui.setup.to_summary_button")
		if r.err != nil {
			label = m.p.T("tui.back")
		}
		next = m.buttonRow([]setupButton{{label, 0, true, true}}, w)
		rows = append(rows, "")
		h = max(1, h-len(next.rows)-1)
	}
	if len(rows) > h && h > 0 { // the first steps go, and then the end of what it says
		end := rows[steps:]
		if len(end) > 0 && len(end) >= h {
			end = end[1:] // the space before it
		}
		end = end[:min(len(end), h)]
		cut := []string{m.look.dim.Render("…")}
		if room := h - len(end) - 1; room > 0 {
			cut = append(cut, rows[steps-room:steps]...)
		} else if room < 0 {
			cut = nil
		}
		rows = append(cut, end...)
	}
	b := block{rows: rows}
	b.place(next, 0)
	return title, b
}
