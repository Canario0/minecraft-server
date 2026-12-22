// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// zone is where a click does something: from x0, as long as text, which is what has to
// be seen there.
type zone struct {
	x0, y int
	text  string
	do    action
	// button is which one of a pop-up, if it does pressButton.
	button int
}

func (z zone) x1() int { return z.x0 + width(z.text) }

// block is some rows with what can be clicked and selected in them.
type block struct {
	rows   []string
	zones  []zone
	texts  []passage
	pieces []piece // from left to right and from top to bottom
	cursor *tea.Cursor
}

func (b *block) add(rows ...string) { b.rows = append(b.rows, rows...) }

// place adds another block, moved to the right.
func (b *block) place(o block, dx int) {
	dy := len(b.rows)
	for _, z := range o.zones {
		z.x0, z.y = z.x0+dx, z.y+dy
		b.zones = append(b.zones, z)
	}
	for _, p := range o.pieces {
		p.x, p.y, p.line = p.x+dx, p.y+dy, p.line+len(b.texts)
		b.pieces = append(b.pieces, p)
	}
	b.texts = append(b.texts, o.texts...)
	if o.cursor != nil {
		c := *o.cursor
		c.X, c.Y = c.X+dx, c.Y+dy
		b.cursor = &c
	}
	b.add(o.rows...)
}

// write adds the rows of a text that can be selected, after mark in the first one.
func (b *block) write(text passage, rows []row, mark string, style func(...string) string) {
	x := width(mark)
	for _, r := range rows {
		b.pieces = append(b.pieces, piece{x, len(b.rows), r.text, len(b.texts), r.at, r.end})
		b.add(mark + style(r.text))
		mark = strings.Repeat(" ", x)
	}
	b.texts = append(b.texts, text)
}

// crop leaves the first n rows.
func (b *block) crop(n int) {
	b.rows = b.rows[:min(len(b.rows), max(n, 0))]
	b.pieces = slices.DeleteFunc(b.pieces, func(p piece) bool { return p.y >= len(b.rows) })
	// What is not seen cannot be selected.
	for len(b.texts) > 0 && (len(b.pieces) == 0 || b.pieces[len(b.pieces)-1].line < len(b.texts)-1) {
		b.texts = b.texts[:len(b.texts)-1]
	}
}

// textRows returns the first and the last row with something to select.
func (b *block) textRows() (first, last int) {
	if len(b.pieces) == 0 {
		return 0, -1
	}
	return b.pieces[0].y, b.pieces[len(b.pieces)-1].y
}

// at returns what there is to click on at a cell. It does nothing if there is nothing.
func (b *block) at(x, y int) zone {
	for _, z := range b.zones {
		if y == z.y && x >= z.x0 && x < z.x1() {
			return z
		}
	}
	return zone{}
}

// dropHidden takes away the zones of what has been cut or covered.
func (b *block) dropHidden() {
	b.zones = slices.DeleteFunc(b.zones, func(z zone) bool {
		return z.y < 0 || z.y >= len(b.rows) || ansi.Cut(ansi.Strip(b.rows[z.y]), z.x0, z.x1()) != z.text
	})
}

// row lays out some hints, the most important first, in one row. The last ones are left out
// if they do not fit, but before that they go closer to each other. The first, which is
// the key for what has the focus, and how to leave, the last, never are.
func (l look) row(hints []hint, w int) block {
	gaps := []int{2, 1}
	if l.plainButtons { // the keys may look like their words, and only a wide space parts them
		gaps = gaps[:1]
	}
	// Two keys that do the same are named once, by the first: the bar never says
	// "Enter close" and "Esc close".
	var seen []string
	hints = slices.DeleteFunc(slices.Clone(hints), func(h hint) bool {
		if slices.Contains(seen, h.label) {
			return true
		}
		seen = append(seen, h.label)
		return false
	})
	for {
		for _, gap := range gaps {
			if b := l.spaced(hints, gap, w); len(b.rows) == 1 && width(b.rows[0]) <= w {
				return b
			}
		}
		i := spare(hints)
		// Before one that is kept goes, the short labels may make room for it: first that
		// of how to leave, as "quit" for "quit without changes", then the others.
		if (i < 0 || hints[i].keep) && (shortened(hints, quit) || shortened(hints, none)) {
			continue
		}
		if i < 0 && bared(hints) { // only those that never go are left
			continue
		}
		if i < 0 {
			return l.spaced(hints, 1, w)
		}
		hints = slices.Delete(hints, i, i+1)
	}
}

// shortened gives its short label to the last hint that has one, of only those that do
// a, unless a is none, and says whether one had.
func shortened(hints []hint, a action) bool {
	for i := len(hints) - 1; i >= 0; i-- {
		if h := hints[i]; h.short != "" && h.short != h.label && (a == none || h.do == a) {
			hints[i].label = h.short
			return true
		}
	}
	return false
}

// bared leaves a hint that may be its key alone without its label: the first, then the
// last, how to leave, then the rest. It says whether there was one.
func bared(hints []hint) bool {
	order := []int{0, len(hints) - 1}
	for i := 1; i < len(hints)-1; i++ {
		order = append(order, i)
	}
	for _, i := range order {
		if h := hints[i]; h.bare && h.label != "" {
			hints[i].label, hints[i].short = "", ""
			return true
		}
	}
	return false
}

// spare is the hint to leave out first, or -1 if only those that always stay are left:
// the last of the rest, then the server, then the last of those that are kept. The first
// one, how to leave and the way out of the Console never go.
func spare(hints []hint) int {
	for _, can := range []func(hint) bool{
		func(h hint) bool { return !h.stays() },
		func(h hint) bool { return h.do == openMenu },
		func(h hint) bool { return h.do != quit && h.do != goToTabs }, // nor the way out of the Console
	} {
		for i := len(hints) - 1; i > 0; i-- {
			if can(hints[i]) {
				return i
			}
		}
	}
	return -1
}

func (l look) spaced(hints []hint, gap, w int) (b block) {
	row, x := "", 0
	for _, h := range hints {
		text := h.key // a key alone, where there was no room for what it does
		if h.label != "" {
			text += " " + h.label
		}
		size := width(text)
		if x > 0 && x+gap+size > w {
			b.add(row)
			row, x = "", 0
		}
		if x > 0 {
			row += strings.Repeat(" ", gap)
			x += gap
		}
		b.zones = append(b.zones, zone{x0: x, y: len(b.rows), text: text, do: h.do})
		row += l.key.Render(h.key) + strings.TrimPrefix(text, h.key)
		x += size
	}
	b.add(row)
	return b
}

// frame draws a box of exactly w by h cells around b.
func (l look) frame(title string, b block, w, h int) block {
	title = fit(title, w-6)
	b.crop(h - 2)
	out := block{rows: []string{"┌─ " + l.bold.Render(title) + " " + strings.Repeat("─", max(0, w-5-width(title))) + "┐"}}
	inner := block{zones: b.zones, cursor: b.cursor, texts: b.texts, pieces: b.pieces}
	for y := range max(0, h-2) {
		row := ""
		if y < len(b.rows) {
			row = b.rows[y]
		}
		inner.add(pad(row, w-4))
	}
	out.place(inner, 2)
	for i := 1; i < len(out.rows); i++ {
		if strings.HasPrefix(strings.TrimLeft(out.rows[i], " "), separator) {
			out.rows[i] = "├" + strings.Repeat("─", max(0, w-2)) + "┤"
			continue
		}
		out.rows[i] = "│ " + out.rows[i] + " │"
	}
	out.add("└" + strings.Repeat("─", max(0, w-2)) + "┘")
	return out
}

// seenRows are the first and the last of n rows that scroll shows from top in h rows,
// where n is more than h: the others say whether there is more above or below.
func seenRows(n, h, top int) (first, last int) {
	first, last = top, top+h-1
	if h >= 3 && top > 0 {
		first++
	}
	if h >= 3 && top+h < n {
		last--
	}
	return first, last
}

// scroll is the part of b that fits in h rows, from *top if that can be, which it changes.
// The first and the last rows say whether there is more above or below, if there is room
// for them. It goes to the cursor if follow says so: else it stays at *top, and the
// cursor is left out if it is not seen.
func (m *model) scroll(b block, h int, top *int, follow bool) block {
	n := len(b.rows)
	if n <= h || h <= 0 {
		*top = 0
		return b
	}
	marks := h >= 3
	seen := func(t int) (first, last int) { return seenRows(n, h, t) }
	t := min(max(*top, 0), n-h)
	if c := b.cursor; c != nil && follow {
		if first, _ := seen(t); c.Y < first {
			if t = c.Y; t > 0 && marks {
				t--
			}
		}
		if _, last := seen(t); c.Y > last {
			if t = c.Y - h + 1; t+h < n && marks {
				t++
			}
		}
		t = min(max(t, 0), n-h)
	}
	*top = t
	first, last := seen(t)
	out := block{rows: slices.Clone(b.rows[t : t+h]), texts: b.texts}
	if first > t {
		out.rows[0] = m.look.dim.Render("↑ " + m.p.T("tui.settings.more_above"))
	}
	if last < t+h-1 {
		out.rows[h-1] = m.look.dim.Render("↓ " + m.p.T("tui.settings.more_below"))
	}
	for _, z := range b.zones {
		if z.y >= first && z.y <= last {
			z.y -= t
			out.zones = append(out.zones, z)
		}
	}
	for _, p := range b.pieces {
		if p.y >= first && p.y <= last {
			p.y -= t
			out.pieces = append(out.pieces, p)
		}
	}
	if c := b.cursor; c != nil && c.Y >= first && c.Y <= last {
		moved := *c
		moved.Y -= t
		out.cursor = &moved
	}
	return out
}
