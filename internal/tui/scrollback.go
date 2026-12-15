package tui

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Canario0/minecraft-server/internal/logs"
)

const (
	maxLines = 2000
	maxText  = 8 << 10 // bytes of a line that are kept; a mod can write a megabyte
	// margin is how many lines there should be around what is shown, so that scrolling
	// does not wait, and keep how many are not dropped at least.
	margin = 200
	keep   = 500
	// sentColumn is where it says who sent a command, unless it is long.
	sentColumn = 36
	logRoom    = 1 << 40 // numbers for the lines of one log; nobody reads so many
)

// line is one of the log, ready to be shown.
type line struct {
	clock string // empty if the line does not say it
	text  string
	level string
	by    string      // who sent it, in words, if it is a command
	at    logs.Cursor // just after it
}

var logPrefix = regexp.MustCompile(`^\[(\d\d:\d\d:\d\d)\] \[[^\]]*/[A-Z]+\]: `)

func (s *scrollback) newLine(l logs.Line, now time.Time) line {
	text, cut := shorten(l.Text)
	n := line{text: plain(text), level: l.Level, at: l.At}
	if l.By != "" {
		n.by, n.clock = s.say("tui.sent_by", plain(l.By)), now.Format(time.TimeOnly)
	} else if l.Level == logs.Damaged {
		n.text = s.say("cli.damaged", n.text)
	} else if m := logPrefix.FindStringSubmatch(n.text); m != nil {
		n.clock, n.text = strings.Clone(m[1]), strings.TrimPrefix(n.text[len(m[0]):], "System chat: ")
	}
	if n.text = strings.Clone(n.text); cut {
		n.text += "…"
	}
	return n
}

// shorten drops what is past maxText, which can be a lot.
func shorten(s string) (short string, cut bool) {
	if len(s) <= maxText {
		return s, false
	}
	i := maxText
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return strings.Clone(s[:i]), true
}

// scrollback is a part of the log, in one piece, and the place of it that is shown. The
// place is the last visible line, not a row, so it does not depend on the width.
type scrollback struct {
	lines []line
	first int          // the number of the first line; each one keeps its own
	top   *logs.Cursor // where the lines before these end; nil if there are none
	end   logs.Cursor  // where these end
	cut   bool         // the ones after these were dropped, so new ones cannot be added
	live  bool         // always at the end

	// seen is the number of the last line that there was while it was live.
	seen int

	last int // index of the last visible line
	skip int // rows of it that are below the last visible one

	// While text is being selected the place does not change by itself, and the lines from
	// anchor to what is shown are not dropped.
	held   bool
	anchor int  // a number of line
	resume bool // it was live before

	w, h int // of the view
	say  func(key string, args ...any) string
}

// reset starts again with the last page of the log.
func (s *scrollback) reset(p logs.Page, now time.Time) {
	// The numbers of before are not used again, so nobody takes one line for another. The
	// older lines of this log have lower numbers, so there has to be room for them.
	first := s.first + len(s.lines) + logRoom
	*s = scrollback{first: first, top: p.Prev, end: p.Next, live: true, w: s.w, h: s.h, say: s.say}
	for _, l := range p.Lines {
		s.lines = append(s.lines, s.newLine(l, now))
	}
	s.settle()
}

// add puts new lines after the last one.
func (s *scrollback) add(ls []logs.Line, now time.Time) {
	for _, l := range ls {
		s.lines = append(s.lines, s.newLine(l, now))
		s.end = l.At
	}
	over := len(s.lines) - maxLines
	if over > 0 {
		if !s.live {
			over = min(over, s.spareFirst())
		}
		s.dropFirst(over)
		s.dropLast(len(s.lines) - maxLines)
	}
	s.settle()
}

// prepend puts an older page before the first line.
func (s *scrollback) prepend(p logs.Page, now time.Time) {
	older := make([]line, 0, len(p.Lines)+len(s.lines))
	for _, l := range p.Lines {
		older = append(older, s.newLine(l, now))
	}
	s.last += len(older)
	s.first -= len(older)
	s.lines, s.top = append(older, s.lines...), p.Prev
	if over := len(s.lines) - maxLines; over > 0 {
		// The ones after what is shown make room. If they are not enough, this page came
		// late, and a part of it is dropped instead.
		last := 0
		if !s.live {
			last = min(over, s.spareLast())
		}
		s.dropLast(last)
		s.dropFirst(over - last)
	}
	s.settle()
}

func (s *scrollback) dropFirst(n int) {
	if n <= 0 {
		return
	}
	at := s.lines[n-1].at
	s.top = &at
	s.lines = slices.Delete(s.lines, 0, n)
	s.last = max(0, s.last-n)
	s.first += n
}

func (s *scrollback) dropLast(n int) {
	if n <= 0 {
		return
	}
	s.lines = slices.Delete(s.lines, len(s.lines)-n, len(s.lines))
	s.end, s.cut = s.lines[len(s.lines)-1].at, true
}

// spareFirst is how many of the first lines can be dropped while this is not live, and
// spareLast how many of the last ones.
func (s *scrollback) spareFirst() int {
	n := s.last - keep
	if s.held {
		n = min(n, s.anchor-s.first)
	}
	return max(0, n)
}

func (s *scrollback) spareLast() int {
	n := s.below() - margin
	if s.held {
		n = min(n, s.first+len(s.lines)-1-s.anchor)
	}
	return max(0, n)
}

// room reports whether there is a place for more lines if those can be dropped. A few are
// not enough: they would be asked for again and again.
func (s *scrollback) room(spare int) bool {
	return !s.held || len(s.lines) < maxLines || spare >= margin
}

func (s *scrollback) wantsOlder() bool {
	return s.top != nil && s.last < margin && s.room(s.spareLast())
}

func (s *scrollback) wantsNewer() bool {
	return s.cut && s.below() < margin && s.room(s.spareFirst())
}

// full reports whether there are more lines up, or down, that have no place because of
// what is being selected.
func (s *scrollback) full(rows int) bool {
	if rows < 0 {
		return s.top != nil && !s.room(s.spareLast())
	}
	return s.cut && !s.room(s.spareFirst())
}

func (s *scrollback) below() int { return len(s.lines) - 1 - s.last }

// news is how many of the lines that are below came after this stopped being live.
func (s *scrollback) news() int {
	return min(s.below(), max(0, s.first+len(s.lines)-1-s.seen))
}

func (s *scrollback) has(number int) bool {
	return number >= s.first && number < s.first+len(s.lines)
}

// hold keeps the place while text is selected from a line on.
func (s *scrollback) hold(number int) {
	s.held, s.anchor, s.resume, s.live = true, number, s.live, false
}

// atEnd reports whether the last line is seen and the next ones will be too.
func (s *scrollback) atEnd() bool {
	return s.live || s.held && s.resume && !s.cut && s.below() == 0 && s.skip == 0
}

func (s *scrollback) resize(w, h int) {
	s.w, s.h = w, h
	s.settle()
}

// rows is how many line i takes.
func (s *scrollback) rows(i int) int { return len(s.lines[i].wrapped(s.w)) }

// settle corrects the place after a change.
func (s *scrollback) settle() {
	if s.live || s.last >= len(s.lines) {
		s.last, s.skip = max(0, len(s.lines)-1), 0
		if s.live {
			s.seen = s.first + s.last
		}
		return
	}
	if s.w <= 0 || s.h <= 0 { // the place is for when there is room again
		return
	}
	s.skip = min(s.skip, s.rows(s.last)-1)
	// There is nothing above the first line.
	above := -s.skip
	for i := s.last; i >= 0 && above < s.h; i-- {
		above += s.rows(i)
	}
	if above < s.h {
		s.down(s.h - above)
	}
}

// scroll moves the view some rows, up if they are negative, and reports whether it has
// moved.
func (s *scrollback) scroll(rows int) bool {
	if len(s.lines) == 0 || s.w <= 0 {
		return false
	}
	last, skip := s.last, s.skip
	if rows > 0 {
		s.down(rows)
		return s.last != last || s.skip != skip
	}
	s.live = false
	for s.skip -= rows; s.skip >= s.rows(s.last); {
		if s.last == 0 {
			s.skip = s.rows(0) - 1
			break
		}
		s.skip -= s.rows(s.last)
		s.last--
	}
	s.settle()
	return s.last != last || s.skip != skip
}

func (s *scrollback) down(rows int) {
	for s.skip -= rows; s.skip < 0; {
		if s.last == len(s.lines)-1 {
			s.skip = 0
			break
		}
		s.last++
		s.skip += s.rows(s.last)
	}
	s.live = !s.held && !s.cut && s.skip == 0 && s.last == len(s.lines)-1
}

// view draws the visible rows, the first ones empty if they do not fill it.
func (s *scrollback) view(l look) (b block) {
	var rows []string // the last one first; likewise
	var pieces []piece
	for i := s.last; i >= 0 && i < len(s.lines) && len(rows) < s.h; i-- {
		wrapped := s.lines[i].wrapped(s.w)
		drawn := s.lines[i].draw(l, s.w, texts(wrapped))
		_, body := s.lines[i].whole()
		if i == s.last {
			drawn = drawn[:max(1, len(drawn)-s.skip)]
		}
		for j := len(drawn) - 1; j >= 0 && len(rows) < s.h; j-- {
			r := wrapped[j]
			pieces = append(pieces, piece{indent(s.w), len(rows), r.text, s.first + i, body + r.at, body + r.end})
			if clock := s.lines[i].clock; j == 0 && clock != "" && indent(s.w) > 0 {
				pieces = append(pieces, piece{0, len(rows), clock, s.first + i, 0, len(clock)})
			}
			rows = append(rows, drawn[j])
		}
	}
	slices.Reverse(rows)
	slices.Reverse(pieces)
	for i := range pieces {
		pieces[i].y = len(rows) - 1 - pieces[i].y
	}
	return block{rows: rows, pieces: pieces}
}

const clockWidth = 9 // with the space after it

func indent(w int) int {
	if w < 3*clockWidth {
		return 0
	}
	return clockWidth
}

// body is the text without the clock, and what it says apart from that.
func (l line) body() string {
	switch {
	case l.by != "":
		text := "› " + l.text
		return text + strings.Repeat(" ", max(2, sentColumn-width(text))) + l.by
	case l.level == logs.Damaged, l.clock == "":
		return l.text
	case l.level == "WARN", l.level == "ERROR", l.level == "FATAL":
		return l.level + "  " + l.text
	}
	return l.text
}

// whole is all the text of the line, and where the body begins in it.
func (l line) whole() (text string, body int) {
	if l.clock == "" {
		return l.body(), 0
	}
	return l.clock + " " + l.body(), len(l.clock) + 1
}

func (l line) wrapped(w int) []row { return wrapRows(l.body(), max(1, w-indent(w))) }

// draw gives its style to the rows of the line.
func (l line) draw(s look, w int, rows []string) []string {
	style := func(text string) string { return text }
	render := func(st interface{ Render(...string) string }) func(string) string {
		return func(text string) string { return st.Render(text) }
	}
	name := "" // of who writes in the chat
	switch {
	case l.by != "":
		style = render(s.cyan)
	case l.level == logs.Damaged, l.level == "WARN":
		style = render(s.yellow)
	case l.level == "ERROR", l.level == "FATAL":
		style = render(s.red)
	case strings.HasPrefix(l.text, "<"):
		if i := strings.IndexByte(l.text, '>'); i > 0 {
			name = l.text[:i+1]
		}
	case strings.HasSuffix(l.text, " joined the game"):
		style = render(s.green)
	}
	blank := strings.Repeat(" ", indent(w))
	for i, row := range rows {
		rest, named := strings.CutPrefix(row, name)
		if rows[i] = style(row); l.by != "" && strings.HasSuffix(row, l.by) {
			rows[i] = style(strings.TrimSuffix(row, l.by)) + s.dim.Render(l.by)
		} else if i == 0 && name != "" && named {
			rows[i] = "<" + s.bold.Render(name[1:len(name)-1]) + ">" + rest
		}
		clock := blank
		if i == 0 && blank != "" && l.clock != "" {
			clock = s.dim.Render(l.clock) + " "
		}
		rows[i] = clock + rows[i]
	}
	return rows
}
