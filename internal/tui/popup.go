// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
)

// dialog is what a pop-up is about. It only says what there is in it: where it goes, what
// can be pressed and when, and the focus are the same for all of them.
type dialog interface {
	// next is called after each change of the model. It returns itself, or another dialog
	// that takes its place, or nil to close the pop-up.
	next(m *model) dialog
	sheet(m *model) sheet
}

// sheet is what a dialog shows now.
type sheet struct {
	// id is what is being asked or told. If it changes, or the buttons do, whatever was
	// being pressed was for another thing, and the focus goes back to the first button.
	id      string
	title   string
	danger  bool // in red
	text    []para
	buttons []button // the first one has to be harmless: the focus begins there
	menu    bool     // the buttons go one under another
	closes  string   // what Esc does, if it is not to close
	foot    string   // what to say under the buttons, if anything
	brief   bool     // it closes by itself after a moment
	// players is for a sheet that says who is playing: while it is open, Minecraft is asked
	// now and then, which it writes in its log.
	players bool
	// field is a line to write in. The sheet begins on it.
	field *popupField
	wide  bool      // it is wider than the others, where there is room
	list  *pickList // under the field, and before under
	under []para
	keys  []hint // of the dialog's own: see keyed
}

// pickList is a list to choose from, a row each, of which those around the focus are seen.
type pickList struct {
	rows   []pickRow
	accept string                        // what Enter does on one
	clicks bool                          // a click on one is Enter; else it only takes the focus
	enter  func(m *model, i int) tea.Cmd // Enter on one
}

// pickRow is a row of a list: if there is no room, its text is cut, and not its tail.
type pickRow struct{ text, tail string }

// keyed is a dialog with keys of its own, which it is given before the pop-up's.
type keyed interface {
	key(m *model, key string) (tea.Cmd, bool)
}

// para is a paragraph. An empty one is a space, which goes away if there is no room.
type para struct {
	mark, text string
	style      func(...string) string // nil if it has none
	spare      bool                   // it can be left out if there is no room
	last       bool                   // likewise, but only once leaving out the spare ones is not enough
	short      bool                   // where there is no room, it is cut to one row
	cut        bool                   // always cut to one row
	tail       string                 // the end of its only row: if there is no room, the text is cut, and not this
	instead    bool                   // only where the spare ones are left out
	box        *boxField              // instead of the text
}

// boxField is a box to mark. A sheet has at most one, above what the focus begins on.
// With off, it is a choice of two: off, or label when marked.
type boxField struct {
	label, off string
	marked     bool
	toggle     func()
}

// box is the one of s, if it has any.
func (s *sheet) box() *boxField {
	for _, p := range s.text {
		if p.box != nil {
			return p.box
		}
	}
	return nil
}

// stops are the places of the focus, in order.
func (s *sheet) stops() (all []int) {
	if s.box() != nil {
		all = append(all, onBox)
	}
	if s.field != nil {
		all = append(all, onField)
	}
	if s.list != nil {
		all = append(all, onList)
	}
	for i := range s.buttons {
		all = append(all, i)
	}
	return all
}

type button struct {
	label  string
	danger bool // it acts on the server: in red
	loses  bool // it is not red, but it loses something, or lets in what could do harm
	press  func(*model) tea.Cmd
}

// grave is whether it has to be read before it is pressed.
func (b button) grave() bool { return b.danger || b.loses }

// popup is a box over everything else, which meanwhile gets no keys and no clicks.
type popup struct {
	dialog dialog
	shown  string // the identity of its sheet
	turn   int    // how many it has had, for its timer
	focus  int    // of the buttons, or onField or onBox
	// from is when Enter, Space and the clicks begin to count. Before that they can be of
	// something else: a word that somebody writes, a key that is held down, or the second
	// click of a double one. The keys start the wait again, but not the clicks: whoever
	// repeats one wants an answer.
	from time.Time
	// opener is the key that opened it, if one did, which can still be held down: until
	// opened it does not count. Any other key ends that.
	opener  string
	opened  time.Time
	early   time.Time // until when somebody who has pressed too soon is told so
	players bool      // its sheet says who is playing
	// text is until when Tab can be a part of something that is being written or pasted.
	text time.Time
	// Whether its sheet has a field, and one for any text; what is written in it; and
	// whether the red button was pressed before it was right, or why the text is refused.
	field, free bool
	input       textField
	wrong       bool
	refused     string
	// Whether its sheet has a list, which of it has the focus, the first seen, and how many are.
	list            bool
	item, top, seen int
}

// The focus when it is on the field, the box or the list of the sheet, and not on a button.
const (
	onField = -1
	onBox   = -2
	onList  = -3
)

type popupMsg struct {
	p    *popup
	turn int
}

func (s *sheet) identity() string {
	all := []string{s.id, s.title}
	for _, b := range s.buttons {
		all = append(all, b.label)
	}
	return strings.Join(all, "\x00")
}

// open puts a dialog over everything, instead of the one that there is.
func (m *model) open(d dialog) tea.Cmd {
	var dropped tea.Cmd
	if m.sel.dragging {
		dropped = m.unselect()
	}
	m.popup, m.armed = &popup{dialog: d, input: newField("", wordMost)}, armed{}
	keep := m.keepPopup()
	return tea.Batch(dropped, keep, m.askPlayers(m.now().Sub(m.players.asked) >= m.t.again))
}

// openText is open for a dialog whose field takes any text, with the one that there is.
func (m *model) openText(d dialog, text string) tea.Cmd {
	cmd := m.open(d)
	m.popup.input = newField(text, textMost)
	return cmd
}

// close leaves everything as it was before the pop-up.
func (m *model) close() {
	m.popup, m.armed = nil, armed{}
}

// keepPopup looks at what the pop-up is about after a change.
func (m *model) keepPopup() tea.Cmd {
	p := m.popup
	if p == nil {
		return nil
	}
	if p.dialog = p.dialog.next(m); p.dialog == nil {
		m.close()
		m.release()
		return nil
	}
	s := p.dialog.sheet(m)
	p.players, p.field, p.free, p.list = s.players, s.field != nil, s.field != nil && s.field.enter > 0, s.list != nil
	if s.list != nil {
		p.item = min(max(p.item, 0), max(len(s.list.rows)-1, 0))
	}
	if !slices.Contains(s.stops(), p.focus) { // what had it is gone
		p.focus = p.home()
	}
	id := s.identity()
	if id == p.shown {
		return nil
	}
	p.shown, p.early = id, time.Time{}
	p.typed(m.now(), m.pause(s))
	p.opener, p.opened = m.hand.key, m.now().Add(m.t.answer)
	p.turn++
	if !s.brief {
		return nil
	}
	msg := popupMsg{p, p.turn}
	return tea.Tick(m.t.brief, func(time.Time) tea.Msg { return msg })
}

// pause is how long a sheet that has just come waits. One that comes by itself, or that has
// a grave button, waits until the person can have read it. In any other that the person has
// opened, only what opened it can still be going on: the double click, if it was one.
func (m *model) pause(s sheet) time.Duration {
	switch {
	case m.hand == hand{}, slices.ContainsFunc(s.buttons, button.grave):
		return m.t.answer
	case m.hand.mouse:
		return m.t.click
	}
	return m.t.settle
}

// expired is for the timer of a brief sheet.
func (m *model) expired(msg popupMsg) {
	if m.popup != nil && msg.p == m.popup && msg.turn == msg.p.turn {
		m.close()
		m.release()
	}
}

// tooSoon reports whether what has just been pressed does not count.
func (m *model) tooSoon() bool {
	p, now := m.popup, m.now()
	return now.Before(p.from) || p.opener != "" && p.opener == m.hand.key && now.Before(p.opened)
}

// clicks are those made on one place, one after another without a pause as long as
// t.answer: who makes them has not read what came under the pointer meanwhile.
type clicks struct {
	x, y int
	last time.Time
	// The pop-up that there was at the first one, and which of its sheets.
	popup *popup
	turn  int
}

// clicked takes note of a click. A hand that clicks again moves a little.
func (m *model) clicked(x, y int) {
	c, now := &m.clicks, m.now()
	near := max(x-c.x, c.x-x) <= 2 && max(y-c.y, c.y-y) <= 1
	if !near || now.Sub(c.last) >= m.t.answer {
		*c = clicks{popup: m.popup}
		if m.popup != nil {
			c.turn = m.popup.turn
		}
	}
	c.x, c.y, c.last = x, y, now
}

// insisting reports whether a click on z only goes on with those that began before what
// the pop-up shows, on a button that has to be read first.
func (m *model) insisting(z zone) bool {
	p, c := m.popup, m.clicks
	return z.do == pressButton && p.dialog.sheet(m).buttons[z.button].grave() && (c.popup != p || c.turn != p.turn)
}

// wait makes the next key or click wait again.
func (p *popup) wait(now time.Time, d time.Duration) {
	if from := now.Add(d); from.After(p.from) {
		p.from = from
	}
}

// typed is for what can be a part of some text. Whoever writes it has not chosen a button.
func (p *popup) typed(now time.Time, d time.Duration) {
	p.wait(now, d)
	p.text, p.focus, p.input.all = p.from, p.home(), false
}

// home is where the focus begins: on the field, if the sheet has one, else on its list,
// else on the first button.
func (p *popup) home() int {
	switch {
	case p.field:
		return onField
	case p.list:
		return onList
	}
	return 0
}

// wordMost is the most that is written in a field for a word: none is longer.
const wordMost = 24

// write gives a key to the field, and takes the focus there. It reports whether the key
// was for the field. A word is only written and rubbed out at its end.
func (p *popup) write(k tea.KeyPressMsg) bool {
	writes := k.String() == selectAllKey || typed(k)
	if p.free {
		writes = writes || p.focus == onField
	} else {
		writes = writes && !strings.ContainsFunc(k.Text, unicode.IsSpace)
	}
	if !writes {
		return false
	}
	p.input.take(k)
	p.focus, p.wrong, p.refused = onField, false, ""
	return true
}

// pasteInPopup writes a text in the field, and says if it leaves anything out.
func (m *model) pasteInPopup(text string) {
	p := m.popup
	if !p.free {
		for _, r := range text {
			p.write(tea.KeyPressMsg{Code: r, Text: string(r)})
		}
		return
	}
	line := oneLine(text)
	p.input.take(tea.PasteMsg{Content: line})
	p.focus, p.refused = onField, ""
	if !slices.Equal(strings.Fields(line), strings.Fields(text)) {
		p.refused = m.p.T(cmp.Or(p.dialog.sheet(m).field.cleaned, "tui.backups.name_cleaned")) + "."
	}
}

// refuse is for what was pressed too soon: a key makes it wait again.
func (m *model) refuse() tea.Cmd {
	p := m.popup
	if m.hand.key != "" {
		p.wait(m.now(), m.t.answer)
	}
	return m.tooEarly(p.from)
}

// tooEarly says that something was pressed too soon, until then.
func (m *model) tooEarly(until time.Time) tea.Cmd {
	m.popup.early = until
	return tea.Tick(until.Sub(m.now()), func(time.Time) tea.Msg { return popupMsg{} }) // only to draw it again
}

func (m *model) popupPressed(k tea.KeyPressMsg) tea.Cmd {
	p, key := m.popup, k.String()
	if key != p.opener {
		p.opener = ""
	}
	if d, ok := p.dialog.(keyed); ok {
		if cmd, done := d.key(m, key); done {
			return cmd
		}
	}
	if p.focus == onList && m.moveItem(key) {
		return nil
	}
	a := popupKeys.action(key)
	switch {
	case a != toggleBox:
	case p.focus == onField:
		a = none // it may be of something that is being written
	case p.focus != onBox:
		a = pressFocused
	}
	if p.free && p.focus == onField && (key == "left" || key == "right") {
		a = none // they move along the text
	}
	if p.field && a == none && p.write(k) {
		return nil
	}
	if a == none || (key == "tab" || key == "\t") && m.now().Before(p.text) {
		p.typed(m.now(), m.t.answer)
		return nil
	}
	return m.do(a)
}

func (m *model) popupDo(a action) tea.Cmd {
	p := m.popup
	if p == nil {
		return nil
	}
	s := p.dialog.sheet(m)
	stops := s.stops()
	at := slices.Index(stops, p.focus)
	p.input.all = false
	if a == pressFocused && p.focus == onBox {
		a = toggleBox
	}
	switch a {
	case previousButton: // never round: one too many is never the other end
		p.focus = stops[max(0, at-1)]
	case nextButton:
		p.focus = stops[min(len(stops)-1, at+1)]
	case toggleBox:
		if !m.seen(func(z zone) bool { return z.do == toggleBox }) {
			return nil
		}
		s.box().toggle()
		cmd := m.keepPopup() // now, as other buttons take the focus from the box
		p.focus = onBox
		p.early = time.Time{}
		p.wait(m.now(), m.t.settle)
		return cmd
	case pressFocused:
		if p.focus == onList && s.list != nil {
			if m.tooSoon() {
				return m.refuse()
			}
			m.release()
			return s.list.enter(m, p.item)
		}
		button := p.focus
		if p.focus == onField {
			if button = s.field.enter; button == 0 { // it never acts: it only goes to the harmless button
				p.focus = 0
				break
			}
			if s.field.stops { // and the same Enter, held down, does not press it
				p.focus = button
				p.wait(m.now(), m.t.answer)
				break
			}
		}
		if m.tooSoon() {
			return m.refuse()
		}
		m.release() // if this closes it, what is under it gets the next one
		return m.press(button)
	case closePopup:
		if p.focus == onField && !p.free && p.input.Value() != "" {
			p.input.SetValue("")
			p.wrong = false
			return nil
		}
		m.close()
		return nil
	}
	p.early = time.Time{}
	p.wait(m.now(), m.t.settle)
	return nil
}

// moveItem moves the focus along the list for ↑↓, PgUp and PgDn, and reports whether it
// did: at its ends, the arrows go on to what is before or after it.
func (m *model) moveItem(key string) bool {
	p, l := m.popup, m.popup.dialog.sheet(m).list
	if l == nil {
		return false
	}
	n := len(l.rows)
	page := max(1, p.seen-1)
	to, ok := map[string]int{"up": p.item - 1, "down": p.item + 1, "pgup": p.item - page, "pgdown": p.item + page}[key]
	if !ok || (key == "up" || key == "down") && (to < 0 || to >= n) {
		return false
	}
	p.item = min(max(to, 0), max(n-1, 0))
	return true
}

// popupItem is the row of the list of the pop-up with the focus.
func (m *model) popupItem() int {
	if m.popup == nil {
		return 0
	}
	return m.popup.item
}

// pickItem is a click on a row of the list: the focus, and Enter if the list says so.
func (m *model) pickItem(i int) tea.Cmd {
	p := m.popup
	if p == nil || !p.list {
		return nil
	}
	p.focus, p.item = onList, i
	if l := p.dialog.sheet(m).list; l != nil && l.clicks {
		return l.enter(m, i)
	}
	return nil
}

// seen is whether the person can see a zone that is what is asked.
func (m *model) seen(is func(zone) bool) bool {
	page := m.page()
	return slices.ContainsFunc(page.zones, is)
}

// press does what a button says, if the person can see it.
func (m *model) press(i int) tea.Cmd {
	if !m.seen(func(z zone) bool { return z.do == pressButton && z.button == i }) {
		return nil
	}
	s := m.popup.dialog.sheet(m)
	if f := s.field; f != nil && f.enter == 0 && s.buttons[i].danger && (f.want == "" || f.typed != f.want) {
		m.popup.wrong = true // the red button does nothing until the word is right
		return nil
	}
	return s.buttons[i].press(m)
}

const (
	popupWidth = 48
	wideWidth  = 72 // of a wide one
)

// across is how wide a sheet is in a screen w wide.
func (s sheet) across(w int) int {
	if s.wide {
		return min(w, wideWidth)
	}
	return min(w, popupWidth)
}

// popupSide is the border and what is empty after it, on each side, in a pop-up w wide.
func popupSide(w int) int {
	if w <= 40 {
		return 2
	}
	return 3
}

// cover draws the pop-up over b, above its keys, which are those of the pop-up; or over
// them too, if that is the only way that it fits. It is not ok if what matters does not.
func (m *model) cover(b block) (all block, ok bool) {
	s := m.popup.dialog.sheet(m)
	w, h := m.width, min(m.height, m.barTop)
	across := s.across(w)
	top, rows := 0, h // where it goes
	box, ok := block{}, false
	if r := m.room; s.wide && r[1] > r[0] { // inside the tab, if it fits there
		if box, ok = m.box(s, across, r[1]-r[0]); ok {
			top, rows = r[0], r[1]-r[0]
		}
	}
	if !ok {
		box, ok = m.box(s, across, h)
	}
	if !ok {
		h, rows = m.height, m.height
		if box, ok = m.box(s, across, h); !ok {
			return all, false
		}
	}
	x, y := (w-across)/2, top+(rows-len(box.rows))/2
	canvas := lipgloss.NewCanvas(w, m.height)
	canvas.Compose(lipgloss.NewLayer(strings.Join(b.rows, "\n")))
	m.each(canvas, 0, 0, w, h, m.look.fade)
	canvas.Compose(lipgloss.NewCompositor(lipgloss.NewLayer(strings.Join(box.rows, "\n")).X(x).Y(y)))
	m.each(canvas, x, y, x+across, y+len(box.rows), m.look.paper)
	all.rows = strings.Split(canvas.Render(), "\n")
	for _, z := range b.zones {
		if z.y >= h {
			all.zones = append(all.zones, z) // the keys
		}
	}
	for _, z := range box.zones {
		z.x0, z.y = z.x0+x, z.y+y
		all.zones = append(all.zones, z)
	}
	if c := box.cursor; c != nil {
		c.X, c.Y = c.X+x, c.Y+y
		all.cursor = c
	}
	seen := len(all.zones)
	all.dropHidden()
	return all, len(all.zones) == seen
}

func (m *model) each(c *lipgloss.Canvas, x0, y0, x1, y1 int, change func(*uv.Cell)) {
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			if cell := c.CellAt(x, y); cell != nil {
				change(cell)
			}
		}
	}
}

// What goes first where a sheet has no room: the spaces, then the keys, then the names are
// cut, then what is spare goes, and then what goes last.
const (
	lessSpaces = 1 + iota
	lessKeys
	lessShort
	lessSpare
	lessLast
)

// box draws a sheet in w columns and at most h rows, with less of it until it fits; the
// rest has to be there.
func (m *model) box(s sheet, w, h int) (b block, ok bool) {
	side := popupSide(w)
	inside := w - 2*side
	if inside < 10 || width(s.title) > w-6 {
		return b, false
	}
	for less := 0; less <= lessLast; less++ {
		in, fits := m.inside(s, less, inside, h)
		if !fits {
			return b, false
		}
		if len(in.rows)+2 <= h {
			return m.popupFrame(s, in, w, side), true
		}
	}
	return b, false
}

// inside is what goes in the frame of a sheet, w wide. Its list has the rows that are left
// of h, if it can have a few.
func (m *model) inside(s sheet, less, w, h int) (block, bool) {
	const fewest = 3
	if s.list == nil {
		return m.drawn(s, less, w, 0)
	}
	n := len(s.list.rows)
	in, ok := m.drawn(s, less, w, n)
	if over := len(in.rows) + 2 - h; ok && over > 0 && n-over >= min(n, fewest) {
		return m.drawn(s, less, w, n-over)
	}
	return in, ok
}

// drawn is what goes in the frame of a sheet, w wide, with rows of its list.
func (m *model) drawn(s sheet, less, w, rows int) (in block, ok bool) {
	gap := func() {
		if less < lessSpaces && len(in.rows) > 0 && in.rows[len(in.rows)-1] != "" {
			in.add("")
		}
	}
	paras := func(all []para) {
		for _, p := range all {
			switch {
			case p.box != nil:
				in.place(m.boxRows(p.box, w), 0)
			case p.text == "":
				gap()
			case p.spare && less >= lessSpare, p.last && less >= lessLast, p.instead && less < lessSpare:
			case p.short && less >= lessShort, p.cut:
				if p.mark != "" {
					p.text = fit(p.text, w-width(p.mark)-1)
				}
				p.text = fit(p.text, w)
				in.add(p.draw(w)...)
			default:
				in.add(p.draw(w)...)
			}
		}
	}
	paras(s.text)
	if s.field != nil {
		in.place(m.fieldRow(s.field, w), 0)
	}
	if s.list != nil {
		in.place(m.listRows(s.list, w, rows), 0)
	}
	paras(s.under)
	gap()
	buttons, fits := m.buttons(s, w)
	if !fits {
		return in, false
	}
	in.place(buttons, 0)
	if s.foot != "" && less < lessKeys {
		gap()
		in.add(m.look.dim.Render(fit(s.foot, w)))
	}
	if less < lessSpaces {
		in.rows = append([]string{""}, in.rows...)
		for i := range in.zones {
			in.zones[i].y++
		}
		if in.cursor != nil {
			in.cursor.Y++
		}
	}
	return in, true
}

// listRows draws rows of a list, those around the one with the focus.
func (m *model) listRows(l *pickList, w, rows int) (b block) {
	p := m.popup
	rows = min(rows, len(l.rows))
	p.seen = rows
	p.top = min(max(p.top, p.item-rows+1), p.item, max(len(l.rows)-rows, 0))
	p.top = max(p.top, 0)
	for i := p.top; i < p.top+rows; i++ {
		focused := p.focus == onList && i == p.item
		mark := "  "
		if i == p.item {
			mark = m.look.dim.Render("›") + " "
		}
		r := l.rows[i]
		shown, drawn := m.item(fit(pad(r.text, w-4-width(r.tail))+r.tail, w-4), focused, lipgloss.NewStyle())
		if focused {
			b.cursor = underline(3, len(b.rows))
		}
		b.zones = append(b.zones, zone{x0: 2, y: len(b.rows), text: drawn, do: pickItem, button: i})
		b.add(mark + shown)
	}
	return b
}

// boxRows draws the box as those of the settings and the onboarding, in as many rows as
// its label needs.
func (m *model) boxRows(f *boxField, w int) (b block) {
	focused := m.popup.focus == onBox
	if f.off != "" {
		one, other := "● "+f.off, "○ "+f.label
		if f.marked {
			one, other = "○ "+f.off, "● "+f.label
		}
		rows := []string{one + "   " + other}
		if width(rows[0]) > w-2 { // one under another, so that both are seen
			widest := max(width(one), width(other))
			rows = []string{pad(one, widest), pad(other, widest)}
		}
		if focused {
			b.cursor = underline(1, 0)
		}
		for _, row := range rows {
			shown, drawn := m.item(fit(row, w-2), focused, lipgloss.NewStyle())
			b.zones = append(b.zones, zone{x0: 0, y: len(b.rows), text: drawn, do: toggleBox})
			b.add(shown)
		}
		return b
	}
	mark, style := "☐ ", lipgloss.NewStyle()
	if f.marked {
		mark, style = "☑ ", m.look.green
	}
	if focused {
		b.cursor = underline(1, 0)
	}
	rows := wrap(f.label, w-2-width(mark))
	widest := 0
	for _, row := range rows {
		widest = max(widest, width(row))
	}
	for i, row := range rows {
		if i > 0 {
			mark = strings.Repeat(" ", width(mark))
		}
		shown, drawn := m.item(mark+pad(row, widest), focused, style)
		b.zones = append(b.zones, zone{x0: 0, y: len(b.rows), text: drawn, do: toggleBox})
		b.add(shown)
	}
	return b
}

func (p para) draw(w int) (rows []string) {
	x := 0
	if p.mark != "" {
		x = width(p.mark) + 1
	}
	lines := wrap(p.text, w-x)
	if p.tail != "" {
		lines = []string{fit(p.text, w-x-width(p.tail)) + p.tail}
	}
	for i, row := range lines {
		if p.style != nil {
			row = p.style(row)
		}
		switch {
		case x > 0 && i == 0:
			row = p.mark + " " + row
		case x > 0:
			row = strings.Repeat(" ", x) + row
		}
		rows = append(rows, row)
	}
	return rows
}

// buttons draws them side by side, or one under another if it is a menu or they do not fit.
func (m *model) buttons(s sheet, w int) (b block, ok bool) {
	total, widest := 0, 0
	for _, it := range s.buttons {
		total += width(it.label) + 4
		widest = max(widest, width(it.label)+4)
	}
	if widest > w {
		return b, false
	}
	x, between, column := spacing(s, w)
	row := strings.Repeat(" ", x)
	for i, it := range s.buttons {
		focused := i == m.popup.focus
		text := "  " + it.label + "  "
		if focused && m.look.plainButtons { // the brackets say where one is, as on the tabs
			text = "[ " + it.label + " ]"
		}
		if s.menu {
			text = pad(text, w)
		}
		style := m.look.button(focused, it.danger)
		if s.menu && !focused {
			style = lipgloss.NewStyle()
		}
		b.zones = append(b.zones, zone{x0: x, y: len(b.rows), text: text, do: pressButton, button: i})
		if focused {
			b.cursor = underline(x+2, len(b.rows))
		}
		row += style.Render(text)
		if column {
			b.add(row)
			row = ""
			continue
		}
		row += strings.Repeat(" ", between)
		x += width(text) + between
	}
	if !column {
		b.add(strings.TrimRight(row, " "))
	}
	return b, true
}

// spacing is how the buttons of a sheet go in w columns: from x, with between columns
// between them, or one under another.
func spacing(s sheet, w int) (x, between int, column bool) {
	total := 0
	for _, it := range s.buttons {
		total += width(it.label) + 4
	}
	between, x = 4, 2
	n := len(s.buttons)
	if total+between*(n-1)+x > w {
		x = 0
	}
	if total+between*(n-1)+x > w {
		between = 2
	}
	column = s.menu || total+between*(n-1) > w
	if column {
		x = 0
	}
	return x, between, column
}

// underline is the cursor of the terminal where there is no text to write.
func underline(x, y int) *tea.Cursor {
	c := tea.NewCursor(x, y)
	c.Shape, c.Blink = tea.CursorUnderline, false
	return c
}

// popupHints are the keys of the bar while there is a pop-up: its own, and none of what
// is under it. The arrows go as its buttons do: across, or up and down.
func (m *model) popupHints() []hint {
	s := m.popup.dialog.sheet(m)
	across := s.across(m.width)
	choose, accept := popupKeys.pair(previousButton, nextButton), m.p.T("tui.popup.accept")
	if _, _, column := spacing(s, across-2*popupSide(across)); column {
		choose = popupKeys.of("up") + popupKeys.of("down")
	}
	closes := s.closes
	if closes == "" {
		closes = m.p.T("tui.popup.close")
	}
	if m.popup.focus == onField {
		switch {
		case m.popup.free:
			choose, accept = popupKeys.of("tab"), s.buttons[s.field.enter].label // the arrows move along the text
			if s.field.stops {
				accept = m.p.T("tui.popup.to_button", accept)
			}
		default:
			accept = m.p.T("tui.popup.to_cancel")
			if m.popup.input.Value() != "" {
				closes = m.p.T("tui.popup.clear")
			}
		}
	}
	if m.popup.focus == onList && s.list != nil {
		choose, accept = popupKeys.of("up")+popupKeys.of("down"), s.list.accept
	}
	if s.menu { // on its Close, Enter closes it
		accept = m.p.T("tui.popup.open")
		if f := m.popup.focus; f >= 0 && f < len(s.buttons) && s.buttons[f].label == closing(m).label {
			accept = closes
		}
	}
	hints := []hint{popupKeys.hint(pressFocused, accept).kept()}
	if m.popup.focus == onBox {
		hints[0] = popupKeys.hint(toggleBox, m.p.T("tui.setup.mark")).kept()
	}
	if len(s.buttons) > 1 {
		hints = append(hints, hint{key: choose, label: m.p.T("tui.popup.choose"), do: nextButton, keep: true})
	}
	hints = append(hints, s.keys...)
	return append(hints, popupKeys.hint(closePopup, closes), popupKeys.hint(toggleMouse, m.mouseLabel()))
}

// popupFrame draws the box around b. What was pressed too soon is said in its lower edge,
// which is always there: a row for it would move the buttons.
func (m *model) popupFrame(s sheet, b block, w, side int) (out block) {
	line := m.look.green
	if s.danger {
		line = m.look.red
	}
	out.add(line.Render("╭─ ") + line.Bold(true).Render(s.title) + line.Render(" "+strings.Repeat("─", w-5-width(s.title))+"╮"))
	inner := block{zones: b.zones, cursor: b.cursor}
	blank := strings.Repeat(" ", side-1)
	for _, row := range b.rows {
		inner.add(pad(row, w-2*side))
	}
	out.place(inner, side)
	for i := 1; i < len(out.rows); i++ {
		out.rows[i] = line.Render("│") + blank + out.rows[i] + blank + line.Render("│")
	}
	if m.now().Before(m.popup.early) {
		text := fit(m.p.T("tui.popup.early"), w-6)
		out.add(line.Render("╰─ ") + m.look.yellow.Render(text) + line.Render(" "+strings.Repeat("─", w-5-width(text))+"╯"))
		return out
	}
	out.add(line.Render("╰" + strings.Repeat("─", w-2) + "╯"))
	return out
}
