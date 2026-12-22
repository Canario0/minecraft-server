// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/logs"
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
	held := *r.m.console.log.top // what that page goes before
	return r, func() {
		s.change(func() { delete(s.waits, "older") })
		close(wait)
		r.until("the late page comes", func() bool { return slices.Contains(r.older, held) })
	}
}

// What the page goes before is dropped while it is on its way.
func TestLateOlderPage(t *testing.T) {
	t.Parallel()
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

// The place is near the end of a full memory when the older page comes.
func TestLateOlderPageKeepsThePlace(t *testing.T) {
	t.Parallel()
	r, answer := late(t, 3000)
	r.s.say(numbered(3000, 4500)...)
	r.until("it is full", func() bool { return len(r.m.console.log.lines) == maxLines })
	for r.m.console.log.last < 1900 {
		r.keys("pgdown")
	}
	before := r.numbers()
	answer()
	r.until("the page comes", func() bool { return r.m.console.asking == 0 })
	if after := r.numbers(); !slices.Equal(before, after) {
		t.Errorf("it moved from %v to %v", before, after)
	}
	r.whole("after the late page")
}

// The page comes after asking for the end, and before it.
func TestLateOlderPageAfterEnd(t *testing.T) {
	t.Parallel()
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

// still lets the model work for a moment, and fails if the log moves by itself in the
// screen of somebody who is not at the end.
func (r *rig) still(what string, d time.Duration) {
	r.t.Helper()
	log := &r.m.console.log
	shown := func() (rows []string) {
		for _, row := range log.view(r.m.look).rows {
			rows = append(rows, ansi.Strip(row))
		}
		return rows
	}
	for end := time.After(d); ; {
		select {
		case q := <-r.msgs:
			m := q.msg
			r.text() // the notices share out the rows when it is drawn
			live, h, before := log.live, log.h, shown()
			r.take(q)
			if fed, ok := m.(feedMsg); live || ok && fed.page != nil {
				continue // at the end, or going there
			}
			r.text()
			after := shown()
			if log.live {
				r.t.Fatalf("%s: %T takes it to the end", what, m)
			}
			// The last row is the one that stays if there is room for more or fewer.
			n := min(len(before), len(after))
			if h == log.h && len(before) != len(after) || !slices.Equal(before[len(before)-n:], after[len(after)-n:]) {
				r.t.Fatalf("%s: %T moves it from\n%s\nto\n%s", what, m, strings.Join(before, "\n"), strings.Join(after, "\n"))
			}
		case <-end:
			return
		}
	}
}

func TestRandomPaging(t *testing.T) {
	t.Parallel()
	seeds := [][2]uint64{{18, 77}} // it found a jump with a late page
	n := uint64(2)                 // the first ones
	if longTests() {
		n = 12
	}
	for seed := range n {
		seeds = append(seeds, [2]uint64{seed, 1}, [2]uint64{seed, 77})
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			readRandomly(t, rand.New(rand.NewPCG(seed[0], seed[1])))
		})
	}
}

func readRandomly(t *testing.T, rnd *rand.Rand) {
	t.Helper()
	s := newService()
	total := 3000
	s.say(numbered(0, total)...)
	r := newRig(t, s, "en", 80, 24)
	r.keys("2")
	r.shows("line 002999.")
	var late chan struct{}
	for step := range 150 {
		what := fmt.Sprintf("step %d", step)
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
			r.keys("ctrl+end")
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
		r.still(what, time.Duration(rnd.IntN(2000))*time.Microsecond)
		r.whole(what)
	}
	if s.change(func() { delete(s.waits, "older") }); late != nil {
		close(late)
	}

	// All of it can still be read, from the end to the beginning.
	r.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	r.keys("ctrl+end")
	r.shows(fmt.Sprintf("line %06d.", total-1))
	for low, still := total, time.Now().Add(patience); low > 0; {
		ns := r.numbers()
		if len(ns) == 0 || ns[len(ns)-1] < low-1 {
			t.Fatalf("after %d comes %v", low, ns)
		}
		if ns[0] < low {
			low, still = ns[0], time.Now().Add(patience)
		} else if time.Now().After(still) {
			t.Fatalf("it does not go above %d", low)
		}
		r.keys("pgup")
		r.step() // fast on purpose: whole holds whatever has come
		r.whole("going up")
	}
}

// The place is still there when the window is big again.
func TestShortTerminalKeepsThePlace(t *testing.T) {
	t.Parallel()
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
	if !strings.Contains(r.text(), "lines below") {
		t.Errorf("it is not scrolled up any more\n%s", r.text())
	}
}

// Nobody can take a line of one log for one of another, however far back each one goes.
func TestLineNumbersAreOfOneLog(t *testing.T) {
	t.Parallel()
	s := scrollback{live: true, w: 40, h: 5, say: func(string, ...any) string { return "" }}
	page := func(n int) logs.Page {
		return logs.Page{Lines: make([]logs.Line, n), Prev: &logs.Cursor{File: "x"}}
	}
	seen := map[int]bool{}
	for range 3 {
		s.reset(page(10), time.Now())
		for range 3 {
			s.prepend(page(500), time.Now())
		}
		for i := range s.lines {
			if n := s.first + i; seen[n] {
				t.Fatalf("%d is also of another log", n)
			}
		}
		for i := range s.lines {
			seen[s.first+i] = true
		}
	}
}
