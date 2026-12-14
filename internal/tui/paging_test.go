package tui

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// whole fails if the lines in memory are not a piece of the log.
func (r *rig) whole(what string) {
	r.t.Helper()
	lines := r.m.console.log.lines
	if len(lines) > maxLines {
		r.t.Fatalf("%s: %d lines in memory", what, len(lines))
	}
	number := func(l line) int {
		n, err := strconv.Atoi(l.text[len("line "):len("line 000000")])
		if err != nil {
			r.t.Fatalf("%s: %q", what, l.text)
		}
		return n
	}
	for i := 1; i < len(lines); i++ {
		if number(lines[i]) != number(lines[i-1])+1 {
			r.t.Fatalf("%s: %q comes after %q", what, lines[i].text, lines[i-1].text)
		}
	}
}

// late opens a console whose question for an older page does not get an answer until
// the result is called.
func late(t *testing.T, first int) (r *rig, answer func()) {
	t.Helper()
	s := newService()
	s.say(numbered(0, first)...)
	r = newRig(t, s, "en", 80, 24)
	r.keys("2")
	r.shows(fmt.Sprintf("line %06d.", first-1))
	wait := make(chan struct{})
	s.change(func() { s.waits["older"] = wait })
	for r.m.console.asking == 0 {
		r.keys("pgup")
	}
	return r, func() {
		s.change(func() { delete(s.waits, "older") })
		close(wait)
		r.idle(30 * time.Millisecond)
	}
}

// What the page goes before is dropped while it is on its way.
func TestLateOlderPage(t *testing.T) {
	r, answer := late(t, 3000)
	r.s.say(numbered(3000, 4500)...)
	r.until("it is full", func() bool { return len(r.m.console.log.lines) == maxLines })
	for r.m.console.log.last < 1500 {
		r.keys("pgdown")
	}
	r.s.say(numbered(4500, 5000)...)
	r.until("lines are dropped", func() bool { return r.m.console.log.end.Offset == 5000 })
	answer()
	r.whole("after the late page")
}

// The page comes after asking for the end, and before it.
func TestLateOlderPageAfterEnd(t *testing.T) {
	r, answer := late(t, 3000)
	r.s.say(numbered(3000, 4500)...)
	r.until("it is full", func() bool { return len(r.m.console.log.lines) == maxLines })
	r.s.say(numbered(4500, 6000)...)
	r.until("the end is dropped", func() bool { return r.m.console.log.cut })
	before := *r.m.console.log.top
	id := r.m.console.asking
	end := r.m.do(scrollToEnd)
	for range 200 { // what is there now is going away
		r.keys("pgup")
	}
	if r.m.console.asking != 0 {
		t.Error("it asks for what goes before lines that are going away")
	}
	r.s.change(func() { delete(r.s.waits, "older") })
	older, err := r.s.Logs(t.Context(), &before, pageLines)
	if err != nil {
		t.Fatal(err)
	}
	r.send(olderMsg{id: id, page: older})
	r.run(end)
	r.shows("line 005999.", "Console · live")
	r.whole("at the end")
	answer()
	r.whole("after everything")
}

func TestRandomPaging(t *testing.T) {
	for seed := range uint64(6) {
		rnd := rand.New(rand.NewPCG(seed, 1))
		s := newService()
		total := 3000
		s.say(numbered(0, total)...)
		r := newRig(t, s, "en", 80, 24)
		r.keys("2")
		r.shows("line 002999.")
		var late chan struct{}
		for step := range 150 {
			what := fmt.Sprintf("seed %d, step %d", seed, step)
			switch n := rnd.IntN(20); {
			case n < 6:
				for range 1 + rnd.IntN(30) {
					r.keys("pgup")
				}
			case n < 10:
				for range 1 + rnd.IntN(30) {
					r.keys("pgdown")
				}
			case n < 12:
				r.keys("end")
			case n < 15:
				more := 1 + rnd.IntN(700)
				s.say(numbered(total, total+more)...)
				total += more
			case n < 17:
				r.send(tea.WindowSizeMsg{Width: 20 + rnd.IntN(100), Height: 8 + rnd.IntN(40)})
			case late == nil:
				late = make(chan struct{})
				s.change(func() { s.waits["older"] = late })
			default:
				s.change(func() { delete(s.waits, "older") })
				close(late)
				late = nil
			}
			r.whole(what)
			r.idle(time.Duration(rnd.IntN(2000)) * time.Microsecond)
			r.whole(what)
		}
		if s.change(func() { delete(s.waits, "older") }); late != nil {
			close(late)
		}

		// All of it can still be read, from the end to the beginning.
		r.send(tea.WindowSizeMsg{Width: 80, Height: 24})
		r.keys("end")
		r.shows(fmt.Sprintf("line %06d.", total-1))
		for low, end := total, time.Now().Add(patience); low > 0; {
			ns := r.numbers()
			if len(ns) == 0 || ns[len(ns)-1] < low-1 || time.Now().After(end) {
				t.Fatalf("seed %d: after %d comes %v", seed, low, ns)
			}
			low = min(low, ns[0])
			r.keys("pgup")
			r.idle(200 * time.Microsecond)
			r.whole("going up")
		}
	}
}

// The place is still there when the window is big again.
func TestShortTerminalKeepsThePlace(t *testing.T) {
	s := newService()
	s.say(numbered(0, 400)...)
	r := newRig(t, s, "en", 80, 24)
	r.keys("2")
	r.shows("line 000399.")
	for range 5 {
		r.keys("pgup")
	}
	before := r.numbers()
	for _, size := range [][2]int{{80, 8}, {80, 7}, {80, 5}, {80, 3}, {80, 1}, {10, 24}, {3, 2}} {
		r.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		r.text()
		r.send(tea.WindowSizeMsg{Width: 80, Height: 24})
		if got := r.numbers(); len(got) == 0 || got[len(got)-1] != before[len(before)-1] {
			t.Errorf("%v: it was at %v and is at %v", size, before, got)
		}
	}
	if !strings.Contains(r.text(), "End") {
		t.Errorf("it is not scrolled up any more\n%s", r.text())
	}
}
