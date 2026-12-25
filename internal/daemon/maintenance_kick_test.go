// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
)

func TestWhoComesBackIsKickedAgain(t *testing.T) {
	t.Parallel()
	back := 0
	m, r := maintained{playing: []string{"Ana", "Eva"}, prepare: func(m *machine) {
		m.o.cut = func(step string) bool {
			if step == "maintenance:kicked:Eva" && back < 1 || step == "maintenance:on" {
				back++
				m.game.have("Ana", "Eva")
			}
			return false
		}
	}}.boot(t)
	r.close()
	m.wantClosed()
	m.wantInside("Ana")
	if back != 2 {
		t.Errorf("back %d times", back)
	}
}

// An offline server lets in names that the console would read as something else.
func TestOddNamesAreKicked(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Ana", "@a", "Ana!", "x,", `b\y"q]`}}.boot(t)
	ps, err := r.maintenance(api.MaintenanceRequest{On: true, Reason: "new disk"})
	must(t, err)
	if len(ps) != 1 {
		t.Errorf("said %+v", ps)
	}
	m.wantInside("Ana")
	for _, name := range []string{"@a", "Ana!", "x,", `b\y"q]`} {
		if !strings.Contains(m.logsOfMinecraft(), name+" lost connection: new disk\n") {
			t.Errorf("%s did not read why", name)
		}
	}
}

func TestNamesThatCannotBeKickedAreSaid(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Ana", "Eva", "E\x1b[2Jva", "\u202eLuis"}}.boot(t)
	ps, err := r.maintenance(api.MaintenanceRequest{On: true})
	must(t, err)
	m.wantInside("Ana", "E\x1b[2Jva", "\u202eLuis") // and Luis is an administrator
	if len(ps) != 2 || ps[0].Warning.Key != "maintenance.still_in" || !slices.Equal(ps[0].Warning.Args, []string{`"E\x1b[2Jva", "\u202eLuis"`}) {
		t.Errorf("said %+v", ps)
	}
	if strings.Contains(m.logged(), "kick \u202e") {
		t.Error("it was sent")
	}
}

func TestNobodyKnownStillCloses(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Ana, the Great"}, prepare: func(m *machine) { m.o.rosterWait = 100 * time.Millisecond }}.boot(t)
	ps, err := r.maintenance(api.MaintenanceRequest{On: true})
	must(t, err)
	if len(ps) != 2 || ps[0].Warning.Key != "maintenance.players_unknown" {
		t.Errorf("said %+v", ps)
	}
	m.wantClosed()
}

// A plugin may replace list, and then nobody knows who is playing.
func TestMaintenanceWithAnotherList(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint("on ", on), func(t *testing.T) {
			t.Parallel()
			m, r := maintained{on: on, playing: []string{"Ana"}, prepare: func(m *machine) {
				m.o.rosterWait = time.Second
				m.fake("other-list", "0s")
			}}.boot(t)
			ps, err := r.maintenance(api.MaintenanceRequest{On: true})
			must(t, err)
			if len(ps) != 2 || ps[0].Warning.Key != "maintenance.players_unknown" {
				t.Errorf("said %+v", ps)
			}
			m.wantClosed()
			if ps, err = r.maintenance(api.MaintenanceRequest{}); err != nil || len(ps) != 1 {
				t.Errorf("said %+v, %v", ps, err)
			}
			m.wantOpen(on)
		})
	}
}
