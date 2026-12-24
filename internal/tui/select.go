// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/logs"
)

// maxCopy is the most bytes that are sent to the clipboard. They become 100 000 when they
// are encoded, and some terminals ignore more than that.
const maxCopy = 74_994

// passage is a text that can be selected, whatever rows it takes.
type passage struct {
	id   string // the same while it is the same text, wherever it is
	text string
	// head is how many of its first bytes say when it was. They can change.
	head int
}

// piece is the part of a passage, or of a line of the log, that is seen in a row.
type piece struct {
	x, y    int
	text    string
	line    int // the passage of the block, or the number of the line
	at, end int // which bytes of it are seen; all together if text is another thing
}

// mark is what there is under a cell: some bytes of a line, or none.
type mark struct{ line, at, end int }

// under returns what a person points at. Where there is no text it is the end of the text
// before it, or the beginning of the one after it.
func (b *block) under(x, y int) (m mark, ok bool) {
	var last *piece
	for i := range b.pieces {
		p := &b.pieces[i]
		if p.y < y || p.y == y && p.x+width(p.text) <= x {
			last = p
			continue
		}
		switch {
		case p.y == y && p.x <= x:
			return p.under(x - p.x), true
		case last != nil && last.y == p.y && last.line == p.line: // the space between two
			return mark{p.line, last.end, p.at}, true
		case last != nil && p.y > y:
			return mark{last.line, last.end, last.end}, true
		}
		return mark{p.line, p.at, p.at}, true
	}
	if last == nil {
		return mark{}, false
	}
	return mark{last.line, last.end, last.end}, true
}

// under returns the whole character that has the cell x of the piece.
func (p *piece) under(x int) mark {
	if len(p.text) != p.end-p.at {
		return mark{p.line, p.at, p.end}
	}
	from, col := 0, 0
	for i := 0; i < len(p.text); {
		cluster, n := ansi.FirstGraphemeCluster(p.text[i:], ansi.GraphemeWidth)
		if n > 0 { // the ones without width go with the one before
			if col > x {
				return mark{p.line, p.at + from, p.at + i}
			}
			if col > 0 {
				from = i
			}
		}
		col += n
		i += len(cluster)
	}
	return mark{p.line, p.at + from, p.end}
}

// within returns the cells of the piece that show the bytes from a to b of its line.
func (p *piece) within(a, b int) (x0, x1 int) {
	a, b = max(a, p.at), min(b, p.end)
	if a >= b {
		return 0, 0
	}
	if len(p.text) != p.end-p.at {
		return p.x, p.x + width(p.text)
	}
	return p.x + width(p.text[:a-p.at]), p.x + width(p.text[:b-p.at])
}

// selection is the text that is selected, and what the left button is doing with it. It
// is about the text and not about the screen, which can change.
type selection struct {
	on       bool
	from, to mark // where it began and where it goes, in any order
	// The lines of the marks are numbers of the log, or else indexes of texts, which are
	// those of this tab.
	log    bool
	screen screen
	texts  []passage

	dragging bool // the button is down
	moved    bool // to another cell, since it was pressed
	x, y     int  // where it is
	creeping bool // there is a timer, because it is past an edge

	// For double and triple clicks.
	clicks         int
	at             time.Time
	clickX, clickY int
	clicked        mark
}

// armed is the button of the screen that is being pressed. It does its work when it is
// released there, if it is still about the same.
type armed struct {
	do     action
	button int
	popup  *popup
	shown  string // by the pop-up, or the name of the person
}

// arm is for a click on z now.
func (m *model) arm(z zone) armed {
	a := armed{do: z.do, button: z.button, popup: m.popup}
	if m.popup != nil {
		a.shown = m.popup.shown
	} else if z.do == pickPlayer { // others may take their row before it is released
		a.shown = m.roster.rows(m)[z.button].Name
	}
	return a
}

type creepMsg int

// ends returns where the selection begins and ends, in order.
func (s *selection) ends() (from, to mark) {
	from, to = s.from, s.to
	if to.line < from.line || to.line == from.line && to.at < from.at {
		from, to = to, from
	}
	if from.line == to.line {
		to.end = max(from.end, to.end)
	}
	return from, to
}

// span returns the bytes of a line that are selected.
func (s *selection) span(line int) (a, b int, ok bool) {
	from, to := s.ends()
	if !s.on || line < from.line || line > to.line {
		return 0, 0, false
	}
	a, b = 0, math.MaxInt
	if line == from.line {
		a = from.at
	}
	if line == to.line {
		b = to.end
	}
	return a, b, true
}

// logShown reports whether what can be selected is the log.
func (m *model) logShown() bool { return m.screen == console && len(m.console.log.lines) > 0 }

// mouseDown is for the left button, like the next two.
func (m *model) mouseDown(x, y int) tea.Cmd {
	m.clicked(x, y)
	if m.popup != nil { // the rest of the screen is as if it was not there
		page := m.page()
		z := page.at(x, y)
		if z.do != none && m.tooSoon() {
			return m.refuse()
		}
		if m.insisting(z) {
			return m.tooEarly(m.now().Add(m.t.answer))
		}
		m.armed = m.arm(z)
		return nil
	}
	before := m.sel
	cmd := m.unselect()
	page := m.page()
	s := selection{
		dragging: true, x: x, y: y, log: m.logShown(), screen: m.screen, texts: page.texts,
		clicks: 1, at: m.now(), clickX: x, clickY: y,
	}
	again := before.clicks > 0 && before.clicks < 3 && !before.moved && before.clickX == x && before.clickY == y
	if again && s.at.Sub(before.at) <= m.t.click {
		// Whatever is there now: new lines, or the note about the click before, may have
		// moved the text.
		s.clicks, s.clicked = before.clicks+1, before.clicked
	} else {
		m.armed = m.arm(page.at(x, y))
		if a := m.armed.do; a != chooseCandidate && a != undoCompletion {
			m.console.comp.close() // as with a key: the candidate that is written stays
		}
		if m.armed.do != none {
			return cmd
		}
		m.tabbing = m.screen == summary // a click elsewhere takes the focus from the tabs, if there is somewhere
		under, ok := page.under(x, y)
		if first, last := page.textRows(); !ok || y < first || y > last {
			return cmd
		}
		s.clicked = under
	}
	under := s.clicked
	m.sel = s
	switch s.clicks {
	case 2:
		under = m.word(s.clicked)
	case 3:
		under = m.entire(s.clicked)
	}
	m.sel.from, m.sel.to, m.sel.on = under, under, s.clicks > 1 && under.at < under.end
	if s.log {
		m.console.log.hold(under.line)
	}
	return cmd
}

func (m *model) mouseMoved(x, y int) tea.Cmd {
	s := &m.sel
	if !s.dragging || !s.moved && x == s.x && y == s.y {
		return nil
	}
	s.x, s.y, s.moved = x, y, true
	m.extend()
	if s.creeping || m.beyond() == 0 {
		return nil
	}
	s.creeping = true
	return m.creepLater()
}

func (m *model) mouseUp(x, y int) tea.Cmd {
	if a := m.armed; a.do != none {
		m.armed = armed{}
		page := m.page()
		if m.arm(page.at(x, y)) != a {
			return nil
		}
		switch a.do {
		case pressButton:
			return m.press(a.button)
		case pickItem:
			return m.pickItem(a.button)
		case chooseCandidate:
			m.console.pick(a.button)
			return nil
		case pickBackup:
			return m.backups.pick(m, a.button)
		case backupButton:
			return m.backups.clicked(m, a.button)
		case updateButton:
			return m.updates.clicked(m, a.button)
		case pickPlayer:
			return m.roster.pick(m, a.button)
		case playerButton:
			return m.roster.clicked(m, a.button)
		case pickMod, markMod:
			return m.mods.pick(m, a.button, a.do == markMod)
		case modButton:
			return m.mods.clicked(m, a.button)
		case pickSetting:
			return m.settings.pick(m, a.button)
		case draftButton:
			m.settings.button, m.tabbing = a.button, false // the focus, and then Enter
			return m.settings.press(m, a.button)
		case setupClick:
			return m.onboardingClick(a.button)
		}
		return m.do(a.do)
	}
	if !m.sel.dragging {
		return nil
	}
	m.mouseMoved(x, y)
	m.sel.dragging = false
	var say tea.Cmd
	if m.sel.on {
		say = m.copy()
	}
	return tea.Batch(say, m.console.letGo(m))
}

// extend takes the selection to what is under the mouse now.
func (m *model) extend() {
	if !m.sel.dragging || !m.sel.moved {
		return
	}
	page := m.base()
	if under, ok := page.under(m.sel.x, m.sel.y); ok {
		m.sel.to, m.sel.on = under, true
	}
}

// beyond is how many rows the mouse is past the edge of the log, negative if it is above.
func (m *model) beyond() int {
	if !m.sel.dragging || !m.sel.moved || !m.sel.log {
		return 0
	}
	top := m.frameRow() + 1
	if m.sel.y < top {
		return m.sel.y - top
	}
	return max(0, m.sel.y-(top+m.console.log.h)+1)
}

func (m *model) creepLater() tea.Cmd {
	m.creeps++
	id := creepMsg(m.creeps)
	return tea.Tick(m.t.creep, func(time.Time) tea.Msg { return id })
}

// creep scrolls while the mouse is past an edge, faster if it is further.
func (m *model) creep(id creepMsg) tea.Cmd {
	if int(id) != m.creeps || !m.sel.creeping {
		return nil
	}
	rows := m.beyond()
	if rows == 0 {
		m.sel.creeping = false
		return nil
	}
	var say tea.Cmd
	log, full := &m.console.log, m.p.T("tui.selection_full", strconv.Itoa(maxLines))
	if !log.scroll(rows) && log.full(rows) && m.note.text != full {
		say = m.tell(note{text: full, warn: true}, m.t.note)
	}
	m.extend()
	return tea.Batch(say, m.console.load(m), m.creepLater())
}

// unselect forgets the selection. If it was being made, the log goes on.
func (m *model) unselect() tea.Cmd {
	m.sel = selection{}
	return m.console.letGo(m)
}

// keepSelection looks for what is selected after a change. If it is not there any more
// there is no selection.
func (m *model) keepSelection() tea.Cmd {
	s := &m.sel
	if s.clicks == 0 {
		return nil
	}
	if s.screen != m.screen || s.log != m.logShown() {
		return m.unselect()
	}
	if s.log {
		for _, line := range []int{s.from.line, s.to.line, s.clicked.line} {
			if !m.console.log.has(line) {
				return m.unselect()
			}
		}
		return nil
	}
	texts := m.base().texts
	if m.width < minWidth || m.height < minHeight {
		return nil // it is only that there is no room
	}
	for _, at := range []*mark{&s.from, &s.to, &s.clicked} {
		old := s.texts[at.line]
		if at.line = slices.IndexFunc(texts, func(p passage) bool { return p.id == old.id }); at.line < 0 {
			return m.unselect()
		}
		if head := texts[at.line].head; head != old.head && at.at >= old.head {
			at.at, at.end = at.at+head-old.head, at.end+head-old.head
		} else if head != old.head {
			at.at, at.end = 0, head
		}
	}
	s.texts = texts
	return nil
}

// text returns all of a line that can be selected, from which byte it is shown, and which
// bytes are only there to put the rest in a column.
func (m *model) text(line int) (text string, from int, gap [2]int) {
	if !m.sel.log {
		return m.sel.texts[line].text, 0, gap
	}
	log := &m.console.log
	l := log.lines[line-log.first]
	text, body := l.whole()
	if indent(log.w) == 0 {
		from = body
	}
	if l.by != "" {
		gap = [2]int{body + len("› ") + len(l.text) + 2, len(text) - len(l.by)}
	}
	return text, from, gap
}

// selected returns what is selected, line by line.
func (m *model) selected() (lines []string) {
	from, to := m.sel.ends()
	for i := from.line; i <= to.line; i++ {
		text, start, gap := m.text(i)
		a, b, _ := m.sel.span(i)
		a, b = max(a, start), min(b, len(text))
		// At one end there can be a line of which nothing has been selected.
		if a >= b && from.line != to.line && len(text) > start && (i == from.line || i == to.line) {
			continue
		}
		part := ""
		if a < b {
			part = text[a:b]
			if x, y := max(a, gap[0]), min(b, gap[1]); x < y {
				part = text[a:x] + text[y:b]
			}
		}
		lines = append(lines, logs.Sanitize(part))
	}
	return lines
}

// copy sends what is selected to the clipboard of the terminal, which does not say
// whether it takes it.
func (m *model) copy() tea.Cmd {
	lines := m.selected()
	fits, size := 0, 0
	for ; fits < len(lines); fits++ {
		if size += len(lines[fits]) + 1; size-1 > maxCopy {
			break
		}
	}
	text := strings.Join(lines[:fits], "\n")
	if text == "" {
		return nil
	}
	n := note{text: m.p.T("tui.copied_lines", strconv.Itoa(fits))}
	if len(lines) == 1 {
		count := characters(text)
		if n.text = m.p.T("tui.copied_characters", strconv.Itoa(count)); count == 1 {
			n.text = m.p.T("tui.copied_character")
		}
	}
	if fits < len(lines) {
		n = note{text: m.p.T("tui.copied_part", strconv.Itoa(fits), strconv.Itoa(len(lines))), warn: true}
	}
	n.copied = true
	return tea.Batch(tea.SetClipboard(text), m.tell(n, m.t.copied))
}

// notPasted says what to do if the terminal has not taken what was copied.
func (m *model) notPasted() string {
	return m.p.T("tui.not_pasted", everywhereKeys.shown(toggleMouse))
}

func characters(s string) (n int) {
	for len(s) > 0 {
		cluster, _ := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
		s = s[len(cluster):]
		n++
	}
	return n
}

// word widens a mark to the word that it is in, which can be a path or an address.
func (m *model) word(at mark) mark {
	text, from, _ := m.text(at.line)
	part := func(r rune) bool {
		return unicode.In(r, unicode.L, unicode.N, unicode.M) || strings.ContainsRune("_-./:@~+%#=&?$", r)
	}
	if at.at >= at.end {
		return at
	}
	if r, _ := utf8.DecodeRuneInString(text[at.at:]); !part(r) {
		if unicode.IsSpace(r) {
			at.end = at.at
		}
		return at
	}
	first := at
	for at.at > from {
		r, size := utf8.DecodeLastRuneInString(text[from:at.at])
		if !part(r) {
			break
		}
		at.at -= size
	}
	for at.end < len(text) {
		r, size := utf8.DecodeRuneInString(text[at.end:])
		if !part(r) {
			break
		}
		at.end += size
	}
	for at.end > first.end && strings.IndexByte(".:?", text[at.end-1]) >= 0 { // of the sentence
		at.end--
	}
	return at
}

// entire widens a mark to all its line, or to the command if it is in one.
func (m *model) entire(at mark) mark {
	text, from, _ := m.text(at.line)
	if !m.sel.log {
		for _, c := range command.FindAllStringSubmatchIndex(text, -1) {
			if at.at >= c[2] && at.at < c[3] {
				return mark{at.line, c[2], c[3]}
			}
		}
	}
	return mark{at.line, from, len(text)}
}

// highlight reverses what is selected.
func (m *model) highlight(b *block) {
	if !m.sel.on {
		return
	}
	reverse := lipgloss.NewStyle().Reverse(true)
	ranges := map[int][]lipgloss.Range{}
	for i, p := range b.pieces {
		from, to, ok := m.sel.span(p.line)
		if !ok {
			continue
		}
		if x0, x1 := p.within(from, to); x0 < x1 {
			ranges[p.y] = append(ranges[p.y], lipgloss.NewRange(x0, x1, reverse))
		}
		if i+1 == len(b.pieces) {
			break
		}
		// The space between two pieces of the same line.
		next, end := b.pieces[i+1], p.x+width(p.text)
		if next.y == p.y && next.line == p.line && end < next.x && from <= p.end && to >= next.at {
			ranges[p.y] = append(ranges[p.y], lipgloss.NewRange(end, next.x, reverse))
		}
	}
	for y, r := range ranges {
		b.rows[y] = lipgloss.StyleRanges(b.rows[y], r...)
	}
}
