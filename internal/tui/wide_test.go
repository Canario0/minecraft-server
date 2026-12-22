// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"strings"
	"testing"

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

// On a large terminal a box is at most 90 columns wide, in the middle, and as tall as
// what it has; the keys stay at the foot. The Console takes all of it.
func TestLargeTerminal(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{120, 40}, {200, 60}, {93, 30}, {121, 40}, {201, 60}} {
		r := newRig(t, newService(), "es", size[0], size[1])
		r.until("a status", r.m.online)
		x, _, w, h := box(t, r)
		if w > boxWidth || w < boxWidth-1 || x != (size[0]-boxWidth)/2 || h > 20 {
			t.Errorf("%v summary: at %d, %dx%d", size, x, w, h)
		}
		rows := strings.Split(ansi.Strip(r.raw()), "\n")
		if len(rows) != size[1] || !strings.Contains(rows[len(rows)-1], "Ctrl+C") {
			t.Errorf("%v: the keys are not at the foot: %q", size, rows[len(rows)-1])
		}
		r.keys("6")
		r.until("the settings", func() bool { return r.m.settings.loaded })
		if x, _, w, _ := box(t, r); w > boxWidth || x != (size[0]-boxWidth)/2 {
			t.Errorf("%v settings: at %d, %d wide", size, x, w)
		}
		r.keys("3")
		r.until("the mods", func() bool { return r.m.mods.loaded })
		if x, _, w, _ := box(t, r); w > boxWidth || x != (size[0]-boxWidth)/2 {
			t.Errorf("%v mods: at %d, %d wide", size, x, w)
		}
		r.keys("2")
		if x, _, w, h := box(t, r); x > 1 || w < size[0]-2 || h < size[1]-6 {
			t.Errorf("%v console: at %d, %dx%d", size, x, w, h)
		}

		o := newRig(t, newSetupService(), "es", size[0], size[1])
		o.until("step 1", func() bool { return o.m.ob != nil && o.m.ob.base != nil })
		if x, _, w, h := box(t, o); w > boxWidth || x != (size[0]-boxWidth)/2 || h > 16 {
			t.Errorf("%v onboarding: at %d, %dx%d", size, x, w, h)
		}
	}
	// Where it is not larger, as before.
	r := newRig(t, newService(), "es", 80, 24)
	r.until("a status", r.m.online)
	if x, _, w, h := box(t, r); x != 1 || w != 78 || h < 18 {
		t.Errorf("80x24: at %d, %dx%d", x, w, h)
	}
}
