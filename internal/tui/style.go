// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"image/color"
	"regexp"
	"strings"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/logs"
)

// look is how things are shown. A colour never says anything that a word or a mark does
// not say too.
type look struct {
	green, yellow, red, cyan, dim, bold lipgloss.Style
	// They are reversed, so they can still be told apart without colours.
	tab, key lipgloss.Style

	// For the pop-ups. A nil colour is the one of the terminal.
	ink, sheet       color.Color // what is written in them, and behind it
	faded, fadedKey  color.Color // what is under them, and behind its tabs and keys
	plainButtons     bool        // without colours behind the text: buttons need brackets, keys room
	buttonBackground lipgloss.Style
}

// newLook picks the colours for a dark or light terminal. With 16 colours they are
// those that can be read in the usual themes, not the nearest ones.
func newLook(dark bool, complete lipgloss.CompleteFunc) look {
	style := func(dark16, darkTrue, light16, lightTrue string) lipgloss.Style {
		few, full := light16, lightTrue
		if dark {
			few, full = dark16, darkTrue
		}
		return lipgloss.NewStyle().Foreground(complete(lipgloss.Color(few), lipgloss.Color(full), lipgloss.Color(full)))
	}
	l := look{
		green:  style("10", "#8fd46a", "2", "#2f7a1c"),
		yellow: style("11", "#e8c15a", "1", "#855900"),
		red:    style("9", "#f08a76", "1", "#b3321b"),
		cyan:   style("14", "#7fc8d8", "4", "#1d6a80"),
		dim:    style("7", "#8c907f", "8", "#6b6358"),
		bold:   lipgloss.NewStyle().Bold(true),
	}
	l.tab = l.green.Reverse(true)
	l.key = style("7", "#b9bdaa", "8", "#5f564b").Reverse(true)

	// With 16 colours nobody knows what the ones behind the text look like.
	pick := func(few color.Color, onDark, onLight string) color.Color {
		full := lipgloss.Color(onLight)
		if dark {
			full = lipgloss.Color(onDark)
		}
		c := complete(few, full, full)
		if _, none := c.(lipgloss.NoColor); none {
			return nil
		}
		return c
	}
	l.ink, l.sheet = pick(lipgloss.NoColor{}, "#dfe3d6", "#23261f"), pick(lipgloss.NoColor{}, "#20251b", "#f1f3ea")
	l.faded, l.fadedKey = pick(lipgloss.Color("8"), "#5a5f52", "#a3a79b"), pick(lipgloss.NoColor{}, "#262a21", "#e6e8e0")
	l.plainButtons = l.sheet == nil
	l.buttonBackground = lipgloss.NewStyle()
	if !l.plainButtons {
		l.buttonBackground = l.buttonBackground.Background(pick(nil, "#3a4033", "#d9ddcd"))
	}
	return l
}

func (l look) button(focused, danger bool) lipgloss.Style {
	switch {
	case focused && danger:
		return l.red.Reverse(true).Bold(true)
	case focused:
		return l.tab.Bold(true)
	case danger:
		return l.buttonBackground.Foreground(l.red.GetForeground())
	}
	return l.buttonBackground
}

// fade is for a cell that is under a pop-up.
func (l look) fade(c *uv.Cell) {
	solid := c.Style.Attrs&uv.AttrReverse != 0
	c.Style = uv.Style{Fg: l.faded}
	if l.faded == nil {
		c.Style.Attrs = uv.AttrFaint
	}
	if solid {
		c.Style.Bg = l.fadedKey
	}
}

// paper is for a cell of a pop-up.
func (l look) paper(c *uv.Cell) {
	if c.Style.Fg == nil {
		c.Style.Fg = l.ink
	}
	if c.Style.Bg == nil {
		c.Style.Bg = l.sheet
	}
}

// plain returns s ready to be shown. What terminals draw with different widths, like
// emoji made of several, is taken apart: otherwise the rest of the line would move.
func plain(s string) string {
	s = logs.Sanitize(s)
	if isASCII(s) {
		return s
	}
	var b strings.Builder
	for len(s) > 0 {
		cluster, width := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
		s = s[len(cluster):]
		if ansi.StringWidthWc(cluster) != width || strings.ContainsRune(cluster, '\u200d') {
			cluster = strings.Map(func(r rune) rune {
				if r == '\u200d' || r >= '\ufe00' && r <= '\ufe0f' || r >= 0x1f3fb && r <= 0x1f3ff { // joiner, variants, skin tones
					return -1
				}
				return r
			}, cluster)
		}
		if ansi.StringWidthWc(cluster) == ansi.StringWidth(cluster) {
			b.WriteString(cluster)
		} else {
			b.WriteRune('\ufffd')
		}
	}
	return b.String()
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func width(s string) int { return ansi.StringWidth(s) }

// fit cuts s if it is wider than w.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	return ansi.TruncateWc(ansi.Truncate(s, w, "…"), w, "…")
}

// pad makes s exactly w wide.
func pad(s string, w int) string {
	s = fit(s, w)
	return s + strings.Repeat(" ", max(0, w-width(s)))
}

// row is what is seen of a text in one row: its bytes from at to end. The spaces where the
// text is broken are not in any.
type row struct {
	text    string
	at, end int
}

// wrap splits s, which has no styles, into rows of at most w cells. It breaks at spaces
// when it can.
func wrap(s string, w int) []string { return texts(wrapRows(s, w)) }

func texts(rows []row) []string {
	var all []string
	for _, r := range rows {
		all = append(all, r.text)
	}
	return all
}

func wrapRows(s string, w int) []row {
	if w <= 0 {
		return nil
	}
	var rows []row
	add := func(from int, text string) { rows = append(rows, row{text, from, from + len(text)}) }
	start, col := 0, 0
	space, spaceCol := 0, 0 // after the last space of the row
	for i := 0; i < len(s); {
		cluster, n := s[i:i+1], 1
		if s[i] >= 0x80 || i+1 < len(s) && s[i+1] >= 0x80 {
			cluster, n = ansi.FirstGraphemeCluster(s[i:], ansi.GraphemeWidth)
		}
		if col+n <= w {
			i += len(cluster)
			if col += n; cluster == " " {
				space, spaceCol = i, col
			}
			continue
		}
		switch {
		case cluster == " ":
			add(start, s[start:i])
			i++
			start, col = i, 0
		case space > start && strings.TrimSpace(s[start:space]) != "":
			add(start, strings.TrimRight(s[start:space], " "))
			start, col = space, col-spaceCol
		case col == 0: // one character that does not fit
			return append(rows, row{"…", i, len(s)})
		default:
			add(start, s[start:i])
			start, col = i, 0
		}
		space = start
	}
	add(start, s[start:])
	return rows
}

// command is one to copy, which ends with the sentence or with a punctuation mark that is
// not between quotes.
var command = regexp.MustCompile(`: ((?:sudo|sudoedit|mcsctl|journalctl) (?:'[^']*'|"[^"]*"|\\.|[,.;][^ '"]|[^'"\\,.;])+)`)

// paragraph is wrap, but if it takes several rows a command to copy starts its own.
func paragraph(s string, w int) []row {
	rows := wrapRows(s, w)
	if at := command.FindStringIndex(s); at != nil && len(rows) > 1 {
		rows = wrapRows(s[:at[0]+1], w)
		for _, r := range wrapRows(s[at[0]+2:], w) {
			rows = append(rows, row{r.text, r.at + at[0] + 2, r.end + at[0] + 2})
		}
	}
	return rows
}
