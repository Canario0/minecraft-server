package tui

import (
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	"charm.land/lipgloss/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/present"
)

// onboardingPage is all that the terminal shows while the onboarding is: the steps at
// the top, one of them in a frame, and the keys.
func (m *model) onboardingPage() block {
	w, h := m.width, m.height
	margin := m.margin()
	full := w - 2*margin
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
	if o := m.ob; o != nil && o.overflow && (!focusing(v) || o.free || v != viewForm) { // where only a button has the focus, they scroll // before how to leave, which is the last
		key := setupKeys.pair(setupUp, setupDown) + " " + setupKeys.shown(setupPageUp) + "/" + setupKeys.shown(setupPageDn)
		scroll := hint{key: key, label: m.p.T("tui.scroll"), do: setupPageDn}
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
	case f.kind == fieldSlider:
		hints = append(hints, hint{key: setupKeys.pair(setupLess, setupMore), label: m.p.T("tui.setup.change"), do: setupMore}.kept(), way,
			setupKeys.hint(setupNext, next)) // the way on is named already
	case f.kind == fieldTests, f.kind == fieldHardcore, f.kind == fieldEULA: // Enter marks it too
		mark := setupKeys.hint(setupToggle, m.p.T("tui.setup.mark")).kept()
		mark.short = m.p.T("tui.setup.mark_short") // "☐/☑" where "marcar" leaves no room for the way on
		hints = append(hints, mark, way)
	case f.kind == fieldBack:
		hints = append(hints, enter(m.p.T("tui.back")), way)
	case f.kind == fieldInstall && o.current(m) != stepSummary:
		hints = append(hints, enter(next))
	case f.kind == fieldInstall && m.recovering():
		hints = append(hints, enter(m.p.T("tui.setup.recover_short")))
	case f.kind == fieldInstall:
		hints = append(hints, enter(m.p.T("tui.setup.install_short")))
	default: // a field to write in
		hints = append(hints, enter(next), way)
	}
	all := o.fields(m)
	switch {
	case f.onButtons() && len(all) > 0:
		hints = append(hints, setupKeys.hint(setupBack, m.p.T("tui.back")))
	case o.step > 0:
		hints = append(hints, setupKeys.hint(setupBack, m.p.T("tui.setup.step_before")))
	}
	if f.onButtons() && o.hasBack() {
		hints = append(hints, hint{key: setupKeys.pair(setupLess, setupMore), label: m.p.T("tui.popup.choose"), do: setupMore})
	} else if !f.onButtons() && len(all) > 1 {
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
			text += " · " + present.Duration(m.now().Sub(op.Since), " ")
		}
		para("◐ "+text, m.look.yellow)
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
		title, step = m.p.T("tui.setup.version"), m.versionStep(w)
	case stepMemory:
		title, step = m.p.T("tui.setup.memory"), m.memoryStep(w)
	case stepAccess:
		title, step = m.p.T("tui.setup.access"), m.accessStep(w)
	default:
		title, step = m.p.T("tui.setup.summary"), m.summaryStep(w)
	}
	b.place(step, 0)
	if o.current(m) != stepSummary { // the last step draws its own, after what it says
		b.add("")
		b.place(m.stepButtons(m.p.T("tui.setup.next_button"), true, w), 0)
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
	shown, drawn := m.item(mark+" "+pad(label, labelWidth), focused, style)
	b.zones = append(b.zones, zone{x0: 0, y: len(b.rows), text: drawn, do: setupClick, button: t})
	if focused {
		b.cursor = underline(1, len(b.rows))
	}
	row := shown
	if note != "" {
		row += "  " + fit(note, max(0, w-width(drawn)-2))
	}
	b.add(row)
}

// checkbox adds a box to mark, with its label and what is said of it.
func (m *model) checkbox(b *block, t int, marked, focused bool, label, note string, w int) {
	mark, style := "☐", lipgloss.NewStyle()
	if marked {
		mark, style = "☑", m.look.green
	}
	shown, drawn := m.item(mark+" "+label, focused, style)
	b.zones = append(b.zones, zone{x0: 0, y: len(b.rows), text: drawn, do: setupClick, button: t})
	if focused {
		b.cursor = underline(1, len(b.rows))
	}
	row := shown
	if note != "" {
		row += "  " + fit(note, max(0, w-width(drawn)-2))
	}
	b.add(row)
}

// input adds a field to write in, after a label.
func (m *model) input(b *block, t int, in *textinput.Model, before string, focused bool, w int) {
	lead := before + "› "
	in.SetWidth(max(1, w-width(lead)-3))
	*in, _ = in.Update(nil) // so that it looks at the width
	value := strings.TrimRight(in.View(), " ")
	shown, drawn := m.item(lead+value, focused, m.look.cyan)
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
		m.option(&b, i, name == o.loader, focused, loaderTitle(name), size, note, w)
	}
	b.add("")
	m.dimRows(&b, m.p.T("tui.setup.type.later"), w)
	return b
}

// loaderTitle is the name of a loader for people.
func loaderTitle(name string) string {
	if name == "" {
		return name
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

func (m *model) versionStep(w int) (b block) {
	o := m.ob
	b.add(m.p.T("tui.setup.version.ask"), "")
	l := o.list()
	f := o.focused(m)
	switch {
	case l == nil:
		m.dimRows(&b, m.p.T("tui.setup.looking", loaderTitle(o.loader)), w)
	default:
		if l.err != nil || l.o.VersionsError != nil {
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
		all := o.choices()
		o.version() // it keeps the choice within the list
		stable := ""
		if s := o.lists[listKey{o.loader, false}]; s != nil && len(s.o.Versions) > 0 {
			stable = s.o.Versions[0]
		}
		labels := make([]string, len(all))
		size := 8
		for i, c := range all {
			switch {
			case c.retry:
				labels[i] = m.p.T("tui.setup.retry")
			case c.version == "":
				labels[i] = m.p.T("tui.setup.other")
			default:
				labels[i] = plain(c.version)
			}
			size = max(size, width(labels[i]))
		}
		for i, c := range all {
			label, note := labels[i], ""
			switch {
			case c.retry, c.version == "":
			case c.version == stable:
				note = m.look.bold.Render(m.p.T("tui.setup.recommended_version"))
			case !o.stable(c.version):
				note = m.look.yellow.Render(m.p.T("tui.setup.test"))
			}
			focused := f.is(field{kind: fieldList, option: i})
			if c.other() && (i == o.choice || focused) { // where the version is written
				mark := "○ "
				if i == o.choice {
					mark = "● "
				}
				m.input(&b, i, &o.other, mark+pad(label, size)+" ", focused, w)
				continue
			}
			m.option(&b, i, i == o.choice, focused, label, size, note, w)
		}
		switch {
		case o.planning != nil:
			b.add("  " + m.look.dim.Render(fit(m.p.T("tui.setup.checking", plain(o.planning.version)), w-2)))
		default:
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

func (m *model) memoryStep(w int) (b block) {
	o := m.ob
	b.add(m.p.T("tui.setup.memory.ask"), "")
	most := o.most()
	low, high := "1 GB", strconv.Itoa(most)+" GB"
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
		text = m.p.T("tui.setup.memory.machine", present.Gigabytes(m.p, o.base.MemoryTotal))
	}
	value := strconv.Itoa(o.memory) + " GB"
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
	labels := []string{m.p.T("tui.setup.server"), m.p.T("tui.setup.access"), m.p.T("tui.setup.mode"), "Java", m.p.T("tui.setup.memory")}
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
		gb = present.Gigabytes(m.p, memoryOf(o.base.MemoryDefault))
	}
	if m.recovering() {
		server := m.p.T("tui.setup.the_server")
		if o.base != nil && o.base.Found != nil {
			f := o.base.Found
			server = m.p.T("tui.setup.found", loaderTitle(plain(f.Loader)), plain(f.GameVersion), plain(f.World))
		}
		line(labels[0], server, plainStyle)
		line(labels[4], gb+" GB", plainStyle)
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
	server := m.p.T("tui.setup.server_line", loaderTitle(o.loader), plain(o.version()), gb)
	if p != nil && p.Unstable {
		server += " · " + m.p.T("tui.setup.test")
	}
	line(labels[0], server, plainStyle)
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
	switch {
	case p == nil:
		line(labels[3], "…", m.look.dim)
	case p.JavaFound:
		line(labels[3], m.p.T("tui.setup.java_found", strconv.Itoa(p.JavaMajor)), plainStyle)
	default:
		line(labels[3], m.p.T("tui.setup.java_missing", strconv.Itoa(p.JavaMajor), p.JavaHint), m.look.red)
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

// memoryOf is the bytes of a size like 6G or 1536M.
func memoryOf(size string) uint64 {
	if size == "" {
		return 0
	}
	n, err := strconv.ParseUint(size[:len(size)-1], 10, 64)
	if err != nil {
		return 0
	}
	if strings.HasSuffix(size, "G") {
		return n << 30
	}
	return n << 20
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
			mark = m.look.cyan.Render("●")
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
