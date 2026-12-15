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
// if they do not fit, but before that they go closer to each other. How to leave, the
// server and what the focus is on always stay.
func (l look) row(hints []hint, w int) block {
	gaps := []int{2, 1}
	if l.plainButtons { // the keys may look like their words, and only a wide space parts them
		gaps = gaps[:1]
	}
	hints = slices.Clone(hints)
	for {
		for _, gap := range gaps {
			if b := l.spaced(hints, gap, w); len(b.rows) == 1 && width(b.rows[0]) <= w {
				return b
			}
		}
		i := last(hints, hint.stays)
		if i < 0 { // where even those do not fit, how to leave is the last to go
			i = last(hints, func(h hint) bool { return h.do == quit })
		}
		if i < 0 || len(hints) == 1 {
			return l.spaced(hints, 2, w)
		}
		hints = slices.Delete(hints, i, i+1)
	}
}

// bar lays out some hints, in more than one row if they do not fit. If there are more
// than most rows it leaves out the last hints, but never those that always stay.
func (l look) bar(hints []hint, w, most int) block {
	for {
		b := l.spaced(hints, 2, w)
		if len(b.rows) <= most || len(hints) == 1 {
			return b
		}
		i := last(hints, hint.stays)
		if i < 0 {
			i = last(hints, func(h hint) bool { return h.do == quit })
		}
		if i < 0 {
			return b
		}
		hints = slices.Delete(slices.Clone(hints), i, i+1)
	}
}

// last is where the last hint is that is not one of those, or -1.
func last(hints []hint, not func(hint) bool) int {
	i := len(hints) - 1
	for i >= 0 && not(hints[i]) {
		i--
	}
	return i
}

func (l look) spaced(hints []hint, gap, w int) (b block) {
	row, x := "", 0
	for _, h := range hints {
		size := width(h.key) + 1 + width(h.label)
		if x > 0 && x+gap+size > w {
			b.add(row)
			row, x = "", 0
		}
		if x > 0 {
			row += strings.Repeat(" ", gap)
			x += gap
		}
		b.zones = append(b.zones, zone{x0: x, y: len(b.rows), text: h.key + " " + h.label, do: h.do})
		row += l.key.Render(h.key) + " " + h.label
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
