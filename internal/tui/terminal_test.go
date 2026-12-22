// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"io"
	"os"
	"testing"

	"charm.land/cvt"
)

// A row down keeps the column, even where the terminal takes a line feed as a new line.
func TestIndexedKeepsTheColumn(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	go func() { indexed{w}.WriteString("\x1b[1;5Hx\n\x1b[1Dy"); w.Close() }()
	got, _ := io.ReadAll(r)
	term := cvt.NewEmulator(10, 3)
	go io.Copy(io.Discard, term)
	defer term.Close()
	term.WriteString("\x1b[20h") // LNM: a line feed is also a carriage return
	term.Write(got)
	if c := term.CellAt(4, 1); c == nil || c.Content != "y" {
		t.Errorf("screen:\n%s", term.String())
	}
}
