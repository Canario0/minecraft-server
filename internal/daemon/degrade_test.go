// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"slices"
	"testing"

	"github.com/Canario0/minecraft-server/internal/roster"
)

func TestUnknownLinesDegrade(t *testing.T) {
	t.Run("saved", func(t *testing.T) {
		for line, want := range map[string]bool{
			"[12:00:01 INFO]: Saved the game":                   true,
			"garbage":                                           false,
			"Saved the game":                                    false,
			"[12:00:01] [Worker/INFO]: Saved the game":          false,
			"[12:00:01] [Server thread/NOTICE]: Saved the game": true,
		} {
			if got := saved(line); got != want {
				t.Errorf("%q: %v", line, got)
			}
		}
	})
	t.Run("listAnswer", func(t *testing.T) {
		for _, tt := range []struct {
			line string
			who  []roster.Entry
			ok   bool
		}{
			{"[12:00:01] [Server thread/INFO]: There are 1/20 players online: a", nil, false},
			{"[12:00:01] [Server thread/INFO]: System chat: There are 0 of a max of 20 players online: ", []roster.Entry{}, true},
			{"[12:00:01] [Server thread/NOTICE]: There are 1 of a max of 20 players online: a (1a2b3c4d-0000-3000-8000-000000000001)", []roster.Entry{{UUID: "1a2b3c4d-0000-3000-8000-000000000001", Name: "a"}}, true},
			{"[12:00:01] [Worker/INFO]: There are 1 of a max of 20 players online: a (1a2b3c4d-0000-3000-8000-000000000001)", nil, false},
			{"garbage", nil, false},
		} {
			who, ok := listAnswer(tt.line)
			if ok != tt.ok || !slices.Equal(who, tt.who) || (who == nil) != (tt.who == nil) {
				t.Errorf("%q: %q %v", tt.line, who, ok)
			}
		}
	})
	t.Run("unrelated", func(t *testing.T) {
		for _, tt := range []struct {
			line            string
			prefixed, other bool
		}{
			{"garbage", false, false},
			{"[12:00:01] [Worker/INFO]: x", true, true},
			{"[12:00:01] [Server thread/INFO]: There are 0 of a max of 20 players online: ", true, false},
			{"[12:00:01 INFO]: Saving chunks for level 'x'", true, true},
		} {
			prefixed, other := unrelated(tt.line)
			if prefixed != tt.prefixed || other != tt.other {
				t.Errorf("%q: %v %v", tt.line, prefixed, other)
			}
		}
	})
}
