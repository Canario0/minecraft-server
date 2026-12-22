// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/mcout"
)

// What a Java that does not start wrote is kept until the next session; what a halted one
// wrote, and what came before Done, is not.
func TestFailedStart(t *testing.T) {
	h := newHarness(t, "incompatible-mod")
	h.start()
	h.until(Failed)
	lines := h.FailedStart()
	if len(lines) == 0 || !slices.Contains(lines, "\t - Mod 'Foo Mod' (foo) 1.0.0 requires version 0.100 or later of fabric-api, which is missing!") {
		t.Fatalf("lines %q", lines)
	}
	if h.StartOutput() != nil {
		t.Error("output of a Java that does not run")
	}
	h.mode.Store("")
	h.running()
	if h.FailedStart() != nil {
		t.Errorf("kept %q", h.FailedStart())
	}
	if out := h.StartOutput(); len(out) == 0 || !strings.Contains(out[len(out)-1], `Preparing level "world"`) {
		t.Errorf("output %q", out)
	}
	must(t, h.Halt(t.Context()))
	if h.FailedStart() != nil {
		t.Errorf("a halt kept %q", h.FailedStart())
	}
}

// Only the last lines, each cut, and not too many bytes.
func TestTailBounds(t *testing.T) {
	var tl tail
	for range tailLines + 10 {
		tl.add(strings.Repeat("x", 10))
	}
	if got := tl.get(); len(got) != tailLines {
		t.Errorf("%d lines", len(got))
	}
	for range tailLines {
		tl.add(strings.Repeat("y", 10*tailLine))
	}
	got, size := tl.get(), 0
	for _, l := range got {
		size += len(l)
		if len(l) > tailLine {
			t.Fatalf("a line of %d bytes", len(l))
		}
	}
	if size > tailBytes || len(got) < tailBytes/tailLine-1 {
		t.Errorf("%d lines, %d bytes", len(got), size)
	}
}

// A line that a rule knows stays from early in a long start, before the last lines.
func TestTailKeepsKnownLines(t *testing.T) {
	var tl tail
	known := func(i int) string {
		return fmt.Sprintf("[12:00:02 ERROR]: [LegacyPluginLoadingStrategy] Could not load 'plugins/P%d.jar' in folder 'plugins'", i)
	}
	for i := range mcout.MaxKept + 5 {
		tl.add(known(i))
	}
	for range 2 * tailLines {
		tl.add("[12:00:03 INFO]: noise")
	}
	got := tl.get()
	if len(got) != mcout.MaxKept+tailLines || got[0] != known(5) || got[mcout.MaxKept-1] != known(mcout.MaxKept+4) || got[mcout.MaxKept] != "[12:00:03 INFO]: noise" {
		t.Errorf("%d lines, %q", len(got), got[:mcout.MaxKept+1])
	}
}
