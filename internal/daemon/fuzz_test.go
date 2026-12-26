// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/logs"
)

// The names of the players come from the game: they can be shown as they are.
func FuzzListAnswer(f *testing.F) {
	f.Add("[12:00:00] [Server thread/INFO]: There are 2 of a max of 20 players online: Ana (069a79f4-44e9-4726-a5be-fca90e38aaf5), Bob (b5818402-8af5-3f8b-8787-f636ab2dc42f)")
	f.Add("[12:00:00 INFO]: There are 1 of a max of 20 players online: \x1b[31mAna (069a79f4-44e9-4726-a5be-fca90e38aaf5)")
	f.Add("[12:00:00] [Server thread/INFO]: There are 0 of a max of 20 players online:")
	f.Fuzz(func(t *testing.T, line string) {
		who, ok := listAnswer(line)
		if !ok && who != nil {
			t.Errorf("%q is no answer, but gives %q", line, who)
		}
		for _, n := range who {
			if n.Name == "" || n.Name != strings.TrimSpace(n.Name) || n.Name != logs.Sanitize(n.Name) {
				t.Errorf("%q gives %q", line, n)
			}
		}
	})
}
