// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// box is where the frame of the content is: its first column and row, its width and
// height. The keys are on the last row.
func box(t *testing.T, r *rig) (x, y, w, h int) {
	t.Helper()
	rows := strings.Split(ansi.Strip(r.raw()), "\n")
	y = -1
	for i, row := range rows {
		if j := strings.Index(row, "┌"); j >= 0 && y < 0 {
			x, y = len([]rune(row[:j])), i
			w = len([]rune(strings.TrimRight(row, " "))) - x
		}
		if y >= 0 && strings.Contains(row, "└") {
			return x, y, w, i - y + 1
		}
	}
	t.Fatalf("no frame\n%s", strings.Join(rows, "\n"))
	return
}

// tabsOf opens every tab, with what it shows loaded, and calls f on each.
func tabsOf(t *testing.T, r *rig, f func(tab string)) {
	t.Helper()
	r.until("a status", r.m.online)
	for _, tab := range []struct {
		key    string
		loaded func() bool
	}{
		{"1", r.m.online},
		{"3", func() bool { return r.m.roster.loaded }},
		{"4", func() bool { return r.m.mods.loaded }},
		{"5", func() bool { return r.m.backups.loaded }},
		{"6", func() bool { return r.m.updates.loaded }},
		{"7", func() bool { return r.m.settings.loaded }},
		{"2", r.m.online}, // the last: there the numbers are text
	} {
		r.keys(tab.key)
		r.until("tab "+tab.key, tab.loaded)
		f(tab.key)
	}
}

// The frame is the same in every tab: going through them moves nothing but what is
// inside. On a larger terminal it has a largest size, in the middle.
func TestOneFrame(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{
		{30, 20}, {40, 24}, {45, 40}, {50, 18}, {60, 20}, {70, 16}, {80, 24}, {80, 30}, {100, 40}, {120, 40}, {121, 41}, {200, 60},
		{320, 45}, {426, 60}, {640, 90}, {640, 24}, {80, 150}, // ultrawide, and very tall
	} {
		for _, lang := range []string{"es", "en"} {
			r := newRig(t, newService(), lang, size[0], size[1])
			var first [4]int
			var names int
			tabsOf(t, r, func(tab string) {
				x, y, w, h := box(t, r)
				got := [4]int{x, y, w, h}
				if tab == "1" {
					first = got
				}
				// The last tab ends where it did, with the numbers or without them.
				tabs := strings.TrimRight(strings.Split(r.text(), "\n")[max(0, (size[1]-maxHeight)/2)], " ")
				if tab == "1" {
					names = width(tabs)
				}
				if width(tabs) != names {
					t.Errorf("%v %s tab %s: the tabs have moved: %q", size, lang, tab, tabs)
				}
				if got != first {
					t.Errorf("%v %s tab %s: the frame is at %v, and in the first tab at %v", size, lang, tab, got, first)
				}
				if w > maxWidth || h > maxHeight {
					t.Errorf("%v %s tab %s: the frame is %dx%d", size, lang, tab, w, h)
				}
				if right := size[0] - x - w; right < x || right > x+1 {
					t.Errorf("%v %s tab %s: %d columns at the left and %d at the right", size, lang, tab, x, right)
				}
				r.fits(size[0], size[1])
			})
		}
	}
}

// In the middle of a large terminal, the mouse and the cursor are where they are seen.
func TestMouseOnALargeTerminal(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{120, 40}, {426, 60}, {640, 90}} {
		r := newRig(t, newService(), "en", size[0], size[1])
		r.until("a status", r.m.online)
		r.click("Settings")
		r.until("the settings", func() bool { return r.m.screen == settingsTab && r.m.settings.loaded })
		r.click("Console")
		if r.m.screen != console {
			t.Fatalf("%v: a click on Console opened %v", size, r.m.screen)
		}
		r.types("list")
		x, y := r.find("list")
		if c := r.m.View().Cursor; c == nil || c.X != x+4 || c.Y != y {
			t.Errorf("%v: the cursor is at %+v, and the text ends at %d,%d", size, c, x+4, y)
		}
		// From the frame out to every corner of the terminal.
		for _, to := range [][2]int{{0, 0}, {size[0] - 1, 0}, {0, size[1] - 1}, {size[0] - 1, size[1] - 1}} {
			r.down(x, y)
			r.move(to[0], to[1])
			r.up(to[0], to[1])
		}
	}
}

// The steps of the setup have the same frame too.
func TestSetupOnALargeTerminal(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{120, 40}, {426, 60}, {640, 90}} {
		r := newRig(t, newSetupService(), "es", size[0], size[1])
		r.until("step 1", func() bool { return r.m.ob != nil && r.m.ob.base != nil })
		if x, _, w, h := box(t, r); w > maxWidth || h > maxHeight || x != (size[0]-w)/2 {
			t.Errorf("%v: at %d, %dx%d", size, x, w, h)
		}
		r.fits(size[0], size[1])
	}
}

// Resizing the terminal while the panel is open breaks nothing, and at the size that it
// had it is as it was, whatever sizes came between.
func TestResizeLive(t *testing.T) {
	t.Parallel()
	sizes := [][2]int{{426, 60}, {121, 41}, {120, 40}, {119, 39}, {80, 24}, {60, 16}, {59, 15}, {40, 12}, {20, 8}, {19, 7}, {5, 2}, {1, 1}, {0, 0}, {30, 60}, {640, 9}}
	for _, lang := range []string{"es", "en"} {
		r := newRig(t, newService(), lang, 140, 45)
		resize := func(w, h int) { r.send(tea.WindowSizeMsg{Width: w, Height: h}) }
		through := func(what string) {
			before := r.text()
			for _, s := range sizes {
				resize(s[0], s[1])
				r.fits(s[0], s[1])
				if s[0] >= minWidth && s[1] >= minHeight && !strings.ContainsAny(r.text(), "┌╭") && !r.says(r.m.p.T("tui.small_popup")[:12]) {
					t.Errorf("%s %s at %v: no frame\n%s", lang, what, s, r.text())
				}
			}
			resize(140, 45)
			if after := r.text(); after != before {
				t.Errorf("%s %s: it is not as it was before resizing\n%s\n--- before\n%s", lang, what, after, before)
			}
		}
		tabsOf(t, r, func(tab string) { through("tab " + tab) })
		r.types("say hello")
		through("what is written in the Console")
		r.keys("ctrl+s")
		if r.m.popup == nil {
			t.Fatal("no pop-up")
		}
		through("a pop-up")
	}
}
