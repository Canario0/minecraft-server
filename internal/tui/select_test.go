package tui

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/state"
)

// highlighted returns what is reversed in each row inside the frame, and where it begins.
func (r *rig) highlighted() (text map[int]string, from map[int]int) {
	text, from = map[int]string{}, map[int]int{}
	inside := false
	for y, row := range strings.Split(r.raw(), "\n") {
		switch plain := ansi.Strip(row); {
		case strings.Contains(plain, "┌"):
			inside = true
			continue
		case strings.Contains(plain, "└"):
			inside = false
		}
		if !inside {
			continue
		}
		x, reversed := 0, false
		for state := byte(0); len(row) > 0; {
			seq, n, size, next := ansi.GraphemeWidth.DecodeSequenceInString(row, state, nil)
			row, state = row[size:], next
			if strings.HasPrefix(seq, "\x1b[") && strings.HasSuffix(seq, "m") {
				for _, p := range strings.Split(seq[2:len(seq)-1], ";") {
					switch p {
					case "", "0", "27":
						reversed = false
					case "7":
						reversed = true
					}
				}
				continue
			}
			if reversed {
				if text[y] == "" {
					from[y] = x
				}
				text[y] += seq
			}
			x += n
		}
	}
	return text, from
}

// selected is all that is highlighted, with a | between rows.
func (r *rig) selected() string {
	text, _ := r.highlighted()
	var rows []string
	for y := range 200 {
		if s, ok := text[y]; ok {
			rows = append(rows, s)
		}
	}
	return strings.Join(rows, "|")
}

// drags selects from the first cell of one text to the last one of another.
func (r *rig) drags(from, to string) {
	r.t.Helper()
	x, y := r.find(from)
	x1, y1 := r.find(to)
	x1 += ansi.StringWidth(to) - 1
	r.down(x, y)
	r.move(x1, y1)
	r.up(x1, y1)
}

// copies waits for something to be copied and returns it.
func (r *rig) copies() string {
	r.t.Helper()
	n := len(r.copied)
	r.until("copies", func() bool { return len(r.copied) > n })
	return r.copied[len(r.copied)-1]
}

func (r *rig) wants(what, want string) {
	r.t.Helper()
	if got := r.copies(); got != want {
		r.t.Errorf("%s: it copies %q, want %q\n%s", what, got, want, r.text())
	}
}

// nothing does act, and fails if something is copied or highlighted until all that it
// set going is over.
func (r *rig) nothing(what string, act func()) {
	r.t.Helper()
	n := len(r.copied)
	r.done(act)
	if len(r.copied) != n || r.selected() != "" {
		r.t.Errorf("%s: it copies %q and highlights %q", what, r.copied[n:], r.selected())
	}
}

func (r *rig) openLog(last string) {
	r.t.Helper()
	r.until("there is a status", func() bool { return r.m.known })
	r.keys("2")
	r.shows(last)
}

func TestSelectInTheLog(t *testing.T) {
	t.Parallel()
	long := strings.TrimSpace(strings.Repeat("palabra larga ", 12))
	for lang, tt := range map[string]struct{ chars, lines, repeat string }{
		"en": {"Sent to the clipboard: 4 characters. ", "Sent to the clipboard: 3 lines. ", "Not pasting? Press Ctrl+T and repeat."},
		"es": {"Enviado al portapapeles: 4 caracteres. ", "Enviado al portapapeles: 3 líneas. ", "¿No se pega? Pulsa Ctrl+T y repítelo."},
	} {
		s := newService()
		s.say(info("<Ana> hola 家族 aquí"), info("%s", long), info("the last one"))
		s.say("\tat net.example.Foo")
		r := newRig(t, s, lang, 80, 24)
		r.openLog("net.example")

		r.drags("hola", "hola")
		if got := r.selected(); got != "hola" {
			t.Errorf("%s: it highlights %q", lang, got)
		}
		r.wants("a word", "hola")
		r.shows(tt.chars, "Ctrl+T")
		r.fits(80, 24)
		r.leaves() // the key is the same there
		r.shows(tt.chars, tt.repeat)
		r.keys("2")
		r.shows(tt.chars + tt.repeat)

		r.drags("18:41:07 <Ana>", "the last")
		r.wants("three lines", "18:41:07 <Ana> hola 家族 aquí\n18:41:07 "+long+"\n18:41:07 the last")
		r.shows(tt.lines)
		if got := r.selected(); strings.ContainsAny(got, "│") || !strings.HasPrefix(got, "18:41:07 <Ana> hola 家族 aquí|18:41:07 palabra") {
			t.Errorf("%s: it highlights %q", lang, got)
		}

		// Upwards is the same, and without the hour.
		x, y := r.find("the last")
		x1, y1 := r.find("<Ana>")
		r.down(x+7, y)
		r.move(x1, y1)
		r.up(x1, y1)
		r.wants("upwards", "<Ana> hola 家族 aquí\n18:41:07 "+long+"\n18:41:07 the last")

		// Half of a wide character is all of it.
		x, y = r.find("家")
		r.down(x+1, y)
		r.move(x+2, y)
		r.up(x+2, y)
		r.wants("wide", "家族")

		// What has no text is nothing, and neither is the space where a row ends.
		x, y = r.find("aquí")
		r.nothing("after the text", func() {
			r.down(x+10, y)
			r.move(x+20, y)
			r.up(x+20, y)
		})
		r.down(x+10, y)
		r.move(x+10, y+1)
		r.up(x+10, y+1)
		if got := r.copies(); !strings.HasPrefix(got, "18:41:07 palabra") {
			t.Errorf("%s: %q", lang, got)
		}
		x, y = r.find("at net")
		r.down(x-9, y)
		r.move(x+1, y)
		r.up(x+1, y)
		r.wants("the space of the hour", "    at")

		// A click takes the selection away.
		r.nothing("a click", func() { r.click("the last") })
		if s.called("stop")+s.called("restart") != 0 || len(r.s.sent()) != 0 {
			t.Errorf("%v", s.all())
		}
	}
}

func TestClipboardIsClean(t *testing.T) {
	t.Parallel()
	const bad = "\x1b[2J\x1b]52;c;eA==\x07\u202e\r\u009b31m\u200b"
	s := newService()
	s.say(info("<Ana> one%s two", bad), info("<Luis> three%s", bad))
	s.change(func() {
		s.log = append(s.log, logs.Line{Text: "say" + bad + " hi", By: "luis" + bad, At: logs.Cursor{File: s.epoch, Offset: 3}})
	})
	s.st.Reason = msg("error.other", "reason"+bad)
	r := newRig(t, s, "en", 80, 24)
	r.shows("reason")
	r.drags("reason", "reason")
	r.wants("the reason", "reason")
	r.openLog("sent by luis")
	r.drags("<Ana>", "sent by luis")
	// The spaces that put who sent it in a column are not text.
	got := regexp.MustCompile(`\d\d:\d\d:\d\d`).ReplaceAllString(r.copies(), "H")
	if want := "<Ana> one two\nH <Luis> three\nH › say hi  sent by luis"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

func TestDoubleAndTripleClick(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(info("<Ana> mira /etc/mcsctl/config.toml, ¿vale? 家"), info("%s", strings.Repeat("x", 100)+" end"))
	r := newRig(t, s, "en", 80, 24)
	r.openLog("<Ana>")
	for _, tt := range []struct{ on, word string }{
		{"Ana", "Ana"}, {"mcsctl", "/etc/mcsctl/config.toml"}, {"vale", "vale"}, {"18:41", "18:41:07"}, {"家", "家"}, {"xx", strings.Repeat("x", 100)},
	} {
		r.pass(time.Minute)
		r.nothing("one click", func() { r.click(tt.on) })
		r.pass(100 * time.Millisecond)
		r.click(tt.on)
		r.wants("two clicks on "+tt.on, tt.word)
		r.pass(100 * time.Millisecond)
		r.click(tt.on)
		want := "18:41:07 <Ana> mira /etc/mcsctl/config.toml, ¿vale? 家"
		if tt.on == "xx" {
			want = "18:41:07 " + tt.word + " end"
		}
		r.wants("three clicks", want)
		r.pass(100 * time.Millisecond)
		r.nothing("the fourth one", func() { r.click(tt.on) })
	}
	r.pass(time.Minute)
	r.click("mira")
	r.pass(time.Second)
	r.nothing("two slow clicks", func() { r.click("mira") })
	r.pass(time.Minute)
	x, y := r.find(" mira")
	r.nothing("a space", func() {
		for range 2 {
			r.down(x, y)
			r.up(x, y)
		}
	})

	// The text is the one of the first click, although it has moved.
	s.say(numbered(0, 30)...)
	r.shows("line 000029.")
	r.pass(time.Minute)
	x, y = r.find("000029")
	r.down(x, y)
	r.up(x, y)
	s.say(numbered(30, 33)...)
	r.shows("line 000032.")
	r.down(x, y)
	r.up(x, y)
	r.wants("a double click while it moves", "000029")
}

// The note about the second click takes rows from the log, and the text is not there for the
// third one.
func TestTripleClickOnTheNewestLine(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{60, 24}, {70, 24}, {80, 14}, {80, 12}, {80, 24}} {
		s := newService()
		s.say(numbered(0, 100)...)
		r := newRig(t, s, "es", size[0], size[1])
		r.openLog("line 000099.")
		x, y := r.find("000099")
		for range 2 {
			r.down(x, y)
			r.up(x, y)
		}
		r.wants("two clicks", "000099")
		r.down(x, y)
		r.up(x, y)
		r.wants(fmt.Sprintf("three clicks in %v", size), "18:41:07 line 000099.")
	}
}

// Three clicks on a command take all of it and nothing else, wherever it is in the text.
func TestTripleClickOnACommand(t *testing.T) {
	t.Parallel()
	const edit, restart, join = "sudo systemctl edit mcsctl", "sudo systemctl restart mcsctl", "sudo usermod -aG minecraft $USER"
	thrice := func(r *rig, on, want string) {
		t.Helper()
		r.pass(time.Minute)
		r.click(on)
		r.click(on)
		r.copies()
		r.click(on)
		r.wants("on "+on, want)
	}
	for _, lang := range []string{"en", "es"} {
		s := newService()
		quoted := "/srv/it's, mine"
		s.st.Warnings = []i18n.Message{msg("daemon.wrong_user", "minecraft", "minecraft"), msg("daemon.fix_config", `'/srv/it'\''s, mine. And; more'`)}
		r := newRig(t, s, lang, 140, 30)
		r.shows("Ana", quoted[:7])
		thrice(r, "edit", edit)
		thrice(r, "systemctl restart", restart)
		whole := i18n.New(lang).M(s.st.Warnings[0])
		thrice(r, "User=", whole)
		thrice(r, "Minecraft: sudo", whole)
		thrice(r, "sudoedit", `sudoedit '/srv/it'\''s, mine. And; more'`)

		s = newService()
		s.err = api.ErrPermission
		r = newRig(t, s, lang, 80, 24)
		r.shows(join)
		thrice(r, "usermod", join)
	}
}

// What arrives while text is being selected waits, and then the log goes on.
func TestSelectWhileLinesArrive(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(numbered(0, 100)...)
	r := newRig(t, s, "en", 80, 24)
	r.openLog("line 000099.")
	before := r.numbers()
	x, y := r.find("000095")
	r.down(x, y)
	for i := range 20 {
		s.say(numbered(100+i*10, 110+i*10)...)
		r.until("they arrive", func() bool { return len(r.m.console.log.lines) == 110+i*10 })
		r.move(x+i%6, y)
	}
	if after := r.numbers(); !slices.Equal(before, after) {
		t.Errorf("it moved from %v to %v", before, after)
	}
	r.shows("200 new lines")
	x1, y1 := r.find("000097")
	r.move(x1+5, y1)
	if got := r.selected(); got != "000095.|18:41:07 line 000096.|18:41:07 line 000097" {
		t.Errorf("it highlights %q", got)
	}
	r.up(x1+5, y1)
	r.wants("while they arrive", "000095.\n18:41:07 line 000096.\n18:41:07 line 000097")
	r.shows("Console · live", "line 000299.")

	// Whoever scrolls meanwhile stays there.
	x, y = r.find("line")
	r.down(x, y)
	r.move(x+1, y)
	r.send(tea.MouseWheelMsg{X: x + 1, Y: y, Button: tea.MouseWheelUp})
	top := r.numbers()[0]
	r.up(x+1, y)
	if got := r.copies(); r.numbers()[0] != top || top != 281 || strings.Count(got, "\n") != 3 {
		t.Errorf("it is at %v and copies %q", r.numbers(), got)
	}
	r.keys("ctrl+end")

	// In the history it stays there.
	r.keys("pgup", "pgup")
	before = r.numbers()
	first := fmt.Sprintf("line %06d", before[len(before)-2])
	r.drags(first, first)
	r.wants("in the history", first)
	s.say(numbered(300, 400)...)
	r.until("they arrive", func() bool { l := &r.m.console.log; return l.cut || len(l.lines) >= 400 })
	after := r.numbers()
	if after[len(after)-1] != before[len(before)-1] || r.selected() != first {
		t.Errorf("it was at %v and is at %v, with %q selected", before, after, r.selected())
	}

	// Scrolling and other sizes do not change what is selected.
	r.keys("pgup", "pgup", "pgup")
	if got := r.selected(); got != "" {
		t.Errorf("%q is still seen", got)
	}
	r.keys("pgdown", "pgdown", "pgdown")
	n := len(r.copied)
	for _, size := range [][2]int{{40, 20}, {22, 24}, {200, 60}, {80, 24}} {
		r.done(func() { r.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]}) }) // that a new size does not copy again
		if got := strings.ReplaceAll(r.selected(), "|", " "); got != first {
			t.Errorf("%v: %q is selected", size, got)
		}
	}
	if len(r.copied) != n {
		t.Errorf("it copies again: %q", r.copied)
	}
}

func TestResizeWhileDragging(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(info("%s", strings.Repeat("abcdefgh ", 20)), info("the second"), info("the third"))
	r := newRig(t, s, "en", 80, 24)
	r.openLog("the third")
	x, y := r.find("second")
	r.down(x, y)
	x, y = r.find("third")
	r.move(x+4, y)
	for _, size := range [][2]int{{45, 12}, {20, 8}, {10, 3}, {120, 40}, {80, 24}} {
		r.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		r.fits(size[0], size[1])
	}
	if got := r.selected(); got != "second|18:41:07 the third" {
		t.Errorf("%q", got)
	}
	x, y = r.find("third")
	r.up(x+4, y)
	r.wants("after the sizes", "second\n18:41:07 the third")
}

// lineRange checks that text has the numbered lines in order, and returns the ends.
func lineRange(t *testing.T, text string) (first, last int) {
	t.Helper()
	for i, l := range strings.Split(text, "\n") {
		var n int
		if _, err := fmt.Sscanf(l[strings.Index(l, "line "):], "line %d.", &n); err != nil {
			t.Fatalf("%q", l)
		}
		if i == 0 {
			first = n
		} else if n != last+1 {
			t.Fatalf("%d comes after %d", n, last)
		}
		last = n
	}
	return first, last
}

// creeps waits for what, while the mouse is past an edge. The view moves a few rows each
// step, so it can take long if the machine is slow: it only fails if the view stops.
func (r *rig) creeps(what string, cond func() bool) {
	r.t.Helper()
	for !cond() {
		was := r.numbers()
		r.until(what, func() bool { return cond() || !slices.Equal(r.numbers(), was) })
	}
}

// Past the edges it goes on, and asks for the lines that are not in memory.
func TestDragPastTheEdges(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(numbered(0, 5000)...)
	r := newRig(t, s, "en", 80, 24)
	r.openLog("line 004999.")
	x, y := r.find("004990")
	r.down(x+6, y)
	r.move(x, 0)
	r.creeps("it asks for older lines", func() bool { return s.called("older") > 1 && len(r.m.console.log.lines) >= 1000 })
	r.creeps("it goes up", func() bool { return r.numbers()[0] < 4300 })
	x, y = r.find("line")
	r.move(x, y+3)
	top := r.numbers()
	r.until("it stops creeping", func() bool { return !r.m.sel.creeping }) // while the mouse is still
	if now := r.numbers(); !slices.Equal(now, top) {
		t.Errorf("it goes on inside: from %v to %v", top, now)
	}
	r.up(x, y+3)
	if first, last := lineRange(t, r.copies()); first != top[3] || last != 4990 {
		t.Errorf("%d to %d, want from %d", first, last, top[3])
	}
	r.shows("Console · live", "line 004999.")

	// Downwards, from the history.
	for r.numbers()[0] > 2000 {
		r.keys("pgup")
		r.consoleSettled()
	}
	from := r.numbers()[0]
	x, y = r.find("line")
	r.down(x, y)
	r.move(x, 23)
	r.creeps("it goes down", func() bool { return r.numbers()[0] > from+700 })
	_, y = r.find("└")
	at := r.numbers()
	r.move(x+11, y-3)
	r.up(x+11, y-3)
	if first, last := lineRange(t, r.copies()); first != from || last != at[len(at)-1] {
		t.Errorf("%d to %d, want %d to %d", first, last, from, at[len(at)-1])
	}
	r.whole("at the end")
}

// The lines that are selected are not dropped: what does not fit in memory cannot be
// selected, and that is said.
func TestSelectionInAFullMemory(t *testing.T) {
	t.Parallel()
	langs := map[string]string{"en": "cannot be longer", "es": "no puede ser más larga"}
	if !longTests() {
		delete(langs, "es") // the other one only says it in other words
	}
	for lang, full := range langs {
		t.Run(lang, func(t *testing.T) {
			t.Parallel()
			s := newService()
			s.say(numbered(0, 6000)...)
			r := newRig(t, s, lang, 80, 24)
			r.openLog("line 005999.")
			x, y := r.find("line 005990")
			r.down(x+11, y)
			r.move(x, 0)
			s.say(numbered(6000, 9000)...)
			r.untilFull(full)
			asked := s.called("older") + s.called("follow")
			creeps := r.m.creeps // that it asks for nothing more, while it creeps on
			r.until("it creeps on", func() bool { return r.m.creeps >= creeps+5 })
			if n := s.called("older") + s.called("follow"); n != asked {
				t.Errorf("it asks %d times more", n-asked)
			}
			r.whole("full")
			top := r.numbers()[0]
			if top < 3990 || top > 4200 {
				t.Errorf("it stops at %d", top)
			}
			x, y = r.find("line")
			r.up(x, y)
			got := r.copies()
			first, last := lineRange(t, got)
			if first != top || last < first+100 || len(got) > maxCopy || len(got) < maxCopy*9/10 && last != 5990 {
				t.Errorf("%d to %d, %d bytes", first, last, len(got))
			}
			r.shows("line 008999.")
			r.whole("after it")

			// The same downwards.
			for r.numbers()[0] > 5000 {
				r.keys("pgup")
				r.consoleSettled()
			}
			from := r.numbers()[0]
			x, y = r.find("line")
			r.down(x, y)
			r.move(x, 23)
			r.untilFull(full)
			r.whole("full")
			at := r.numbers()
			if end := at[len(at)-1]; end < from+1500 || end >= from+maxLines {
				t.Errorf("from %d it stops at %d", from, end)
			}
			r.up(x, 23)
			if first, _ := lineRange(t, r.copies()); first != from {
				t.Errorf("from %d, not %d", first, from)
			}
		})
	}
}

// untilFull waits until the selection cannot grow, and then it must be said. It grows in
// many steps, so it only fails if the view stops before that.
func (r *rig) untilFull(full string) {
	r.t.Helper()
	r.creeps("the selection is full", func() bool { return strings.Contains(r.m.note.text, full) })
	r.shows(full)
}

func TestCopyIsLimited(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string]string{"en": "Only the first 15 of 30 lines", "es": "Solo se han enviado"} {
		s := newService()
		for range 30 {
			s.say(info("%s", strings.Repeat("x", 5000)))
		}
		s.say(info("the last"))
		r := newRig(t, s, lang, 200, 60)
		r.openLog("the last")
		x, y := r.find("the last")
		r.down(x, y-1)
		r.move(x, 4)
		for range 30 {
			r.keys("pgup")
		}
		r.up(x, 4)
		got := r.copies()
		if n := strings.Count(got, "\n") + 1; n != 15 || len(got) > maxCopy || !strings.HasSuffix(got, "x") {
			t.Errorf("%d lines and %d bytes", n, len(got))
		}
		r.shows(want)
	}
}

// Lines that go away take the selection with them.
func TestSelectionLeavesTheMemory(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(numbered(0, 100)...)
	r := newRig(t, s, "en", 80, 24)
	r.openLog("line 000099.")
	r.drags("line 000095", "line 000096.")
	r.copies()
	s.say(numbered(100, 4000)...)
	r.shows("line 003999.")
	if r.m.sel.on {
		t.Error("it is still selected")
	}
	for range 5 {
		r.keys("pgup")
	}
	r.drags("line", "line")
	r.copies()
	r.keys("ctrl+l") // another log
	r.shows("No line matches")
	n := len(r.copied)
	r.keys("esc") // the log is followed again, which does not end: there is no done
	r.shows("line 003999.")
	r.polled() // a poll that comes after
	if len(r.copied) != n || r.selected() != "" {
		t.Errorf("after a filter: it copies %q and highlights %q", r.copied[n:], r.selected())
	}

	// Another log has other lines in the same places.
	r.drags("line 003990", "line 003990")
	r.copies()
	s.change(func() {
		s.epoch += "x"
		for i := range s.log {
			s.log[i] = logs.Line{Text: info("line %06d.", 5000+i), Level: "INFO", At: logs.Cursor{File: s.epoch, Offset: int64(i + 1)}}
		}
	})
	r.shows("line 008999.")
	if got := r.selected(); r.m.sel.on || got != "" {
		t.Errorf("%q is selected", got)
	}

	// And while dragging.
	for what, change := range map[string]func(){
		"a filter": func() { r.keys("ctrl+l") },
		"the end":  func() { r.keys("ctrl+end") },
		"a tab":    func() { r.leaves() },
		"no mouse": func() { r.keys("ctrl+t", "ctrl+t") },
		"another": func() {
			s.change(func() { s.log, s.epoch = nil, s.epoch+"x" })
			s.say(numbered(0, 50)...)
			r.shows("line 000049.")
		},
	} {
		r.run(r.m.do(openSummary))
		r.run(r.m.do(clearFilter))
		r.keys("2")
		r.consoleSettled()
		r.until("the newest lines", func() bool { return r.m.console.log.live })
		r.shows("line")
		x, y := r.find("line")
		r.down(x, y)
		r.move(x+5, y+1)
		if r.selected() == "" {
			t.Fatalf("%s: nothing is selected", what)
		}
		change()
		r.nothing(what, func() {
			r.move(x+7, y+1)
			r.up(x+7, y+1)
		})
		if !r.m.console.log.live {
			t.Errorf("%s: it does not go back to the newest lines", what)
		}
	}
}

func TestSelectInTheSummary(t *testing.T) {
	t.Parallel()
	const reason, command = "el puerto 25565 ya está en uso por otro programa; ciérralo o cambia server-port", "sudo chown -R minecraft:minecraft /var/lib/mcsctl/minecraft"
	s := newService()
	s.st.Reason = msg("error.other", reason)
	s.st.Warnings = []i18n.Message{msg("daemon.foreign_files", "3", "minecraft", "minecraft:minecraft", "/var/lib/mcsctl/minecraft")}
	s.st.History = []state.Event{
		event(48*time.Hour, "pepe", "start", ""),
		event(49*time.Hour, "ana", "command", "say "+strings.Repeat("largo ", 20)+"fin"),
	}
	r := newRig(t, s, "es", 80, 24)
	r.shows("Lo último", "sudo chown")
	r.drags("sudo chown", "/var/lib/mcsctl/minecraft")
	r.wants("the command", command)
	r.shows("Enviado al portapapeles: 59 caracteres. ¿No se pega? Pulsa Ctrl+T y repítelo.")
	if got := r.selected(); got != command {
		t.Errorf("%q", got)
	}
	r.fits(80, 24)
	thrice := func(text string) {
		t.Helper()
		r.pass(time.Minute)
		r.click(text)
		r.click(text)
		r.copies()
		r.click(text)
	}
	thrice("chown")
	r.wants("three clicks on a command", command)
	thrice("ficheros")
	whole := i18n.New("es").M(s.st.Warnings[0])
	r.wants("three clicks before it", whole)
	r.drags("el puerto", "server-port")
	r.wants("the reason", reason)

	// From the reason to the actions: what is between that is not text is not copied.
	r.drags("server-port", "pepe")
	got := strings.Split(r.copies(), "\n")
	if len(got) != 3 || got[0] != "server-port" || got[1] != whole || !strings.HasSuffix(got[2], "  pepe") {
		t.Errorf("%q", got)
	}
	// The dots are the rest.
	x, y := r.find("ana ha")
	r.down(x, y)
	r.move(79, y)
	r.up(79, y)
	if got := r.copies(); !strings.HasPrefix(got, "ana ha escrito: say largo") || !strings.HasSuffix(got, "largo fin") {
		t.Errorf("%q", got)
	}

	// The selection is of the text, wherever it is now.
	r.drags("pepe", "pepe")
	r.copies()
	s.change(func() {
		s.st.Reason = i18n.Message{}
		s.st.History = append([]state.Event{event(0, "luis", "stop", "")}, s.st.History...)
	})
	r.shows("luis")
	if got := r.selected(); got != "pepe" {
		t.Errorf("%q", got)
	}
	s.change(func() { s.st.History = s.st.History[:1] })
	r.hides("pepe")
	if got := r.selected(); got != "" {
		t.Errorf("%q", got)
	}
	s.change(func() { s.st.Reason = msg("error.other", reason) })
	r.shows("el puerto")
	x, y = r.find("el puerto")
	r.ask("stop")   // a question is over the rest
	r.done(func() { // that nothing under the question is copied
		r.down(x, y)
		r.move(x+20, y)
		r.up(x+20, y)
	})
	if n := len(r.copied); r.m.sel.on || r.copied[n-1] != "pepe" {
		t.Errorf("under a question it copies %q", r.copied[n-1])
	}
}

// An action is the same one when the day changes, although its hour is not shown any more.
func TestSelectionAtMidnight(t *testing.T) {
	t.Parallel()
	s := newService()
	s.st.History = []state.Event{event(0, "pepe", "start", "")}
	r := newRig(t, s, "es", 80, 24)
	r.shows("pepe")
	r.drags("pepe ha", "pepe ha")
	r.wants("an action", "pepe ha")
	r.pass(24 * time.Hour)
	r.shows("ayer")
	r.polled() // that the selection is not lost when the day changes
	if got := r.selected(); got != "pepe ha" {
		t.Errorf("%q is selected\n%s", got, r.text())
	}
	r.pass(24 * time.Hour)
	r.hides("ayer")
	r.polled() // the same
	if got := r.selected(); got != "pepe ha" {
		t.Errorf("%q is selected\n%s", got, r.text())
	}
}

func TestSelectTheProblem(t *testing.T) {
	t.Parallel()
	const command = "sudo systemctl start mcsctl"
	s := newService()
	s.err = api.ErrNoDaemon
	r := newRig(t, s, "en", 80, 24)
	for _, tab := range []string{"1", "2"} {
		r.keys(tab)
		r.shows(command)
		r.drags(command, command)
		r.wants("in tab "+tab, command)
		r.polled() // it goes on failing: that the selection is not lost
		if got := r.selected(); got != command {
			t.Errorf("%q", got)
		}
	}
}

// A button is what is pressed and released in the same one.
func TestButtonsWhileDragging(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(numbered(0, 100)...)
	r := newRig(t, s, "en", 80, 24)
	r.shows("Ctrl+S server", "Ana")
	x, y := r.find("Ctrl+S server")
	r.down(x, y)
	if r.m.popup != nil {
		t.Error("it does not wait for the release")
	}
	r.move(x, y-5)
	r.up(x, y-5)
	if r.m.popup != nil {
		t.Error("it is pressed although it is released in another place")
	}
	r.down(x, y)
	r.move(x, y-5)
	r.move(x+1, y)
	r.up(x+1, y)
	r.until("the menu", func() bool { return r.m.popup != nil && r.m.popup.dialog == dialog(menu{}) })
	r.keys("esc")
	r.ask("stop")
	r.shows("Stop Minecraft?")
	// The press of a double click, held for a long time.
	r.pass(100 * time.Millisecond)
	x, y = r.find("  Stop  ")
	r.down(x, y)
	r.pass(time.Minute)
	r.up(x, y)
	// A press of before the question.
	r.keys("esc")
	r.down(x, y)
	r.ask("stop")
	r.pass(time.Minute)
	r.up(x, y)
	// And one of another question.
	r.down(x, y)
	r.keys("esc")
	r.ask("restart")
	r.pass(time.Minute)
	r.up(x, y)
	r.keys("esc")
	r.ask("stop")
	r.done(func() { r.up(x, y) }) // that no click answered a question
	if dangerous(s) != 0 {
		t.Errorf("%v", s.all())
	}
	r.keys("esc", "2")
	r.shows("line 000099.")
	x, y = r.find("000097")
	r.down(x, y)
	x, y = r.find("Shift+Tab")
	r.move(x, y)
	r.up(x, y)
	if r.m.tabbing {
		t.Error("a selection that ends on a button presses it")
	}
	if got := r.copies(); !strings.HasPrefix(got, "000097.\n") {
		t.Errorf("%q", got)
	}
}

func TestMouseFromTheConsole(t *testing.T) {
	t.Parallel()
	for lang, tt := range map[string]struct{ on, off string }{"en": {"Ctrl+T mouse: on", "Ctrl+T mouse: off"}, "es": {"Ctrl+T ratón: sí", "Ctrl+T ratón: no"}} {
		s := newService()
		s.say(info("hello there"))
		r := newRig(t, s, lang, 80, 24)
		r.openLog("hello there")
		r.keys("ctrl+t")
		if r.m.View().MouseMode != tea.MouseModeNone {
			t.Errorf("%s: it does not free the mouse", lang)
		}
		r.keys("ctrl+t")
		if r.m.View().MouseMode != tea.MouseModeCellMotion {
			t.Errorf("%s: it does not take it again", lang)
		}
		if strings.Contains(r.text(), "Ctrl+T") || !strings.Contains(r.text(), "Ctrl+S ") {
			t.Errorf("%s: there is no room for it\n%s", lang, r.text())
		}
		r.send(tea.WindowSizeMsg{Width: 150, Height: 24})
		r.shows(tt.on)
		r.keys("ctrl+t")
		r.shows(tt.off)
		rows := strings.Split(r.text(), "\n")
		if bar := rows[len(rows)-1]; !strings.Contains(bar, tt.off) || !strings.Contains(bar, "Shift+Tab") {
			t.Errorf("%s: %q", lang, bar)
		}
	}
}

// Colours are not needed to see what is selected.
func TestSelectionWithoutColours(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(strings.Replace(info("careful now"), "INFO", "WARN", 1))
	r := newRig(t, s, "en", 80, 24)
	for _, profile := range []colorprofile.Profile{colorprofile.ANSI, colorprofile.ASCII} {
		r.send(tea.ColorProfileMsg{Profile: profile})
		r.openLog("careful")
		r.drags("careful", "careful")
		r.wants("a word", "careful")
		if got := r.selected(); got != "careful" {
			t.Errorf("%v: %q", profile, got)
		}
		r.leaves()
	}
}

// cells returns what there is in row from one cell to another, both included, with the
// wide characters that are only half in.
func cells(row string, from, to int) string {
	text, x, in := "", 0, false
	for len(row) > 0 {
		cluster, n := ansi.FirstGraphemeCluster(row, ansi.GraphemeWidth)
		row = row[len(cluster):]
		if n > 0 {
			in = x+n > from && x <= to
		}
		if in {
			text += cluster
		}
		x += n
	}
	return text
}

// For any text, size and drag, what is highlighted are the cells from one end to the
// other, and what is copied is the same once the rows of a line are joined.
func TestRandomSelection(t *testing.T) {
	t.Parallel()
	pieces := []string{"a", "palabra", " ", " ", "  ", "家", "家族", "한국어", "e\u0301", "n\u0303", "👍🏽", "👨‍👩‍👧‍👦", "❤️", "🇪🇸", "🇪", "ก็", "\u0301", "/etc/x:1", strings.Repeat("z", 90), "\t", "…", "✓"}
	solid := func(s string) string { return strings.Join(strings.Fields(s), "") }
	var copies atomic.Int64
	seeds := uint64(10) // the first ones
	if longTests() {
		seeds = 30
	}
	t.Run("seeds", func(t *testing.T) {
		for seed := range seeds {
			t.Run(fmt.Sprint(seed), func(t *testing.T) {
				t.Parallel()
				rnd := rand.New(rand.NewPCG(seed, 5))
				s := newService()
				var with, without []string // the log, with the hour and without it
				for range 60 {
					text := "."
					for range rnd.IntN(25) {
						text += pieces[rnd.IntN(len(pieces))]
					}
					without = append(without, plain(text))
					if rnd.IntN(5) > 0 {
						s.say(info("%s", text))
						with = append(with, "18:41:07 "+plain(text))
					} else {
						s.say(text)
						with = append(with, plain(text))
					}
				}
				r := newRig(t, s, "en", 80, 24)
				r.until("there is a status", func() bool { return r.m.known })
				r.keys("2")
				r.until("there is a log", func() bool { return len(r.m.console.log.lines) == 60 })
				for step := range 25 {
					w, h := 20+rnd.IntN(100), 12+rnd.IntN(30)
					r.m.note.text = "" // it takes rows
					r.send(tea.WindowSizeMsg{Width: w, Height: h})
					for range rnd.IntN(3) {
						r.keys([]string{"pgup", "pgdown"}[rnd.IntN(2)])
					}
					rows := strings.Split(r.text(), "\n")
					top := slices.IndexFunc(rows, func(s string) bool { return strings.Contains(s, "┌") }) + 1
					edge := strings.Index(rows[top], "│") + 2
					x, y, x1, y1 := rnd.IntN(w), top+rnd.IntN(r.m.console.log.h), rnd.IntN(w), top+rnd.IntN(r.m.console.log.h)
					what := fmt.Sprintf("seed %d, step %d, %dx%d from %d,%d to %d,%d", seed, step, w, h, x, y, x1, y1)
					r.down(x, y)
					r.move(x1, y1)
					endX, endY := x1, y1
					text, _ := r.highlighted()
					if x == x1 && y == y1 {
						r.nothing(what, func() { r.up(x, y) })
						continue
					}
					if y > y1 || y == y1 && x > x1 {
						x, y, x1, y1 = x1, y1, x, y
					}
					all := ""
					for i := top; i < top+r.m.console.log.h; i++ {
						want := ""
						if i >= y && i <= y1 {
							from, to := edge, w-edge-1
							if i == y {
								from = max(from, x)
							}
							if i == y1 {
								to = min(to, x1)
							}
							want = strings.TrimSpace(cells(rows[i], from, to))
						}
						if got := strings.TrimSpace(text[i]); got != want {
							t.Fatalf("%s: row %d has %q highlighted, want %q\n%s", what, i, got, want, r.text())
						}
						all += want
					}
					n := len(r.copied)
					if solid(all) == "" { // nothing to copy, and that is what is checked
						r.done(func() { r.up(endX, endY) })
					} else { // however busy this machine is
						r.up(endX, endY)
						r.until("a copy", func() bool { return len(r.copied) > n })
					}
					got := ""
					if len(r.copied) > n {
						got = r.copied[n]
						copies.Add(1)
					}
					log := with
					if w < 60 && w-4 < 3*clockWidth {
						log = without
					}
					if !strings.Contains(strings.Join(log, "\n"), got) {
						t.Fatalf("%s: it copies %q, which is not in the log\n%s", what, got, r.text())
					}
					if solid(got) != solid(all) {
						t.Fatalf("%s: it copies %q and highlights %q\n%s", what, got, all, r.text())
					}
				}
			})
		}
	})
	if want := int64(seeds) * 25 * 2 / 3; copies.Load() < want {
		t.Errorf("only %d copies, want %d", copies.Load(), want)
	}
}

// What people do with the list of changes to mods is said in both languages.
func TestHistoryOfMods(t *testing.T) {
	for _, lang := range []string{"en", "es"} {
		m := &model{p: i18n.New(lang)}
		for _, action := range []string{"enable", "disable", "remove", "update", "keep_off", "discard", "discard_all"} {
			got := m.happened(state.Event{User: "ana", Action: "mod_" + action, Detail: "Lithium"})
			if !strings.HasPrefix(got, "ana ") || !strings.Contains(got, "Lithium") || strings.Contains(got, "mod_") {
				t.Errorf("%s: %q", action, got)
			}
		}
	}
}
