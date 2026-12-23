// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestConsoleLines(t *testing.T) {
	long := strings.Repeat("x", 3*maxLine)
	in := "one\r\n\n" + long + "\ntwo\n" + long[:maxLine-1] + "\nlast"
	for name, c := range map[string]*console{
		"whole":       newConsole(strings.NewReader(in)),
		"byte a time": newConsole(iotest.OneByteReader(strings.NewReader(in))),
	} {
		var got []string
		c.read(func(l string) { got = append(got, l) })
		want := []string{"one", "", long[:maxLine], "two", long[:maxLine-1], "last"}
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %d lines", name, len(got))
		}
	}
}

func TestConsoleEndsInALongLine(t *testing.T) {
	var got []string
	newConsole(strings.NewReader(strings.Repeat("x", 2*maxLine+1))).read(func(l string) { got = append(got, l) })
	if len(got) != 1 || len(got[0]) != maxLine {
		t.Errorf("%d lines", len(got))
	}
}

// A handoff interrupts the reader with a deadline and needs the half line.
func TestConsoleInterrupted(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	w.WriteString("one\ntw")
	c := newConsole(r)
	var got []string
	r.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	err = c.read(func(l string) { got = append(got, l) })
	if !errors.Is(err, os.ErrDeadlineExceeded) || !slices.Equal(got, []string{"one"}) || string(c.pending) != "tw" {
		t.Fatalf("got %q, pending %q, %v", got, c.pending, err)
	}
	if c.r != nil { // else a detached Supervisor would keep it
		t.Error("the buffer is kept")
	}
}
