// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/logs"
)

func TestScrollbackShowsUnknownLinesRaw(t *testing.T) {
	s := scrollback{say: func(string, ...any) string { return "" }}
	for _, tt := range []struct{ in, clock, text string }{
		{"hello [12:00:01] world", "", "hello [12:00:01] world"},
		{"[12:00:01] [Server thread/INFO]: System chat: hi", "12:00:01", "hi"},
	} {
		got := s.newLine(logs.Line{Text: tt.in}, time.Time{})
		if got.clock != tt.clock || got.text != tt.text {
			t.Errorf("%q: got clock %q text %q", tt.in, got.clock, got.text)
		}
	}
}
