// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"slices"
	"testing"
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
			line  string
			names []string
			ok    bool
		}{
			{"[12:00:01] [Server thread/INFO]: There are 1/20 players online: a", nil, false},
			{"[12:00:01] [Server thread/INFO]: System chat: There are 0 of a max of 20 players online: ", []string{}, true},
			{"[12:00:01] [Server thread/NOTICE]: There are 1 of a max of 20 players online: a", []string{"a"}, true},
			{"[12:00:01] [Worker/INFO]: There are 1 of a max of 20 players online: a", nil, false},
			{"garbage", nil, false},
		} {
			names, ok := listAnswer(tt.line)
			if ok != tt.ok || !slices.Equal(names, tt.names) || (names == nil) != (tt.names == nil) {
				t.Errorf("%q: %q %v", tt.line, names, ok)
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
