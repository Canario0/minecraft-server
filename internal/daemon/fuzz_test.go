// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/logs"
)

// The names of the players come from the game: they can be shown as they are.
func FuzzListAnswer(f *testing.F) {
	f.Add("[12:00:00] [Server thread/INFO]: There are 2 of a max of 20 players online: Ana, Bob")
	f.Add("[12:00:00 INFO]: There are 1 of a max of 20 players online: \x1b[31mAna")
	f.Add("[12:00:00] [Server thread/INFO]: There are 0 of a max of 20 players online:")
	f.Fuzz(func(t *testing.T, line string) {
		names, ok := listAnswer(line)
		if !ok && names != nil {
			t.Errorf("%q is no answer, but gives %q", line, names)
		}
		for _, n := range shownNames(names) {
			if n == "" || n != strings.TrimSpace(n) || n != logs.Sanitize(n) {
				t.Errorf("%q gives %q", line, n)
			}
		}
	})
}
