// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/roster"
)

func TestWhoComesBackIsKickedAgain(t *testing.T) {
	t.Parallel()
	back := 0
	m, r := maintained{playing: []string{"Ana", "Eva"}, prepare: func(m *machine) {
		m.o.cut = func(step string) bool {
			if step == "maintenance:reloaded" || step == "maintenance:on" {
				back++
				m.game.have("Ana", "Eva")
			}
			return false
		}
	}}.boot(t)
	ps, err := r.maintenance(api.MaintenanceRequest{On: true})
	must(t, err)
	if len(ps) != 1 || back != 2 {
		t.Errorf("back %d times, and said %+v", back, ps)
	}
	m.wantClosed()
	m.wantInside("Ana")
}

// afterKicks are lines that the fake Minecraft does after each kick, before it answers.
func (m *machine) afterKicks(lines string) {
	m.t.Helper()
	must(m.t, os.WriteFile(filepath.Join(m.p.ServerDir, "after-kick.txt"), []byte(lines), 0o644))
}

func TestWhoAlwaysComesBackIsSaid(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Ana", "Eva"}, prepare: func(m *machine) { m.afterKicks("join Eva") }}.boot(t)
	ps, err := r.maintenance(api.MaintenanceRequest{On: true})
	must(t, err)
	if len(ps) != 2 || ps[0].Warning.Key != "maintenance.still_in" {
		t.Errorf("said %+v", ps)
	}
	m.wantClosed()
}

// The game takes ana for another account than Ana on an offline server. The one that joined last is
// the first of usercache.json.
func TestAdministratorStaysWhateverOthersAreCalled(t *testing.T) {
	t.Parallel()
	cached := func(uuid, name string) string {
		return fmt.Sprintf(`{"uuid":%q,"name":%q,"expiresOn":%q}`, uuid, name, future)
	}
	ana := roster.OfflineUUID("Ana")
	for name, c := range map[string]struct{ cache, playing, stay string }{
		"other capitals":            {cached(roster.OfflineUUID("ana"), "ana") + "," + cached(ana, "Ana"), "Ana ana", "Ana"},
		"the old name of Ana":       {cached("00000008-0000-4000-8000-000000000000", "Ana") + "," + cached(ana, "New_Ana"), "New_Ana Ana", "New_Ana"},
		"taken, and not seen since": {cached("00000008-0000-4000-8000-000000000000", "Ana"), "Ana", ""},
		"the one before had it":     {cached(ana, "Ana") + "," + cached("00000008-0000-4000-8000-000000000000", "Ana"), "Ana", "Ana"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, r := maintained{playing: strings.Fields(c.playing), prepare: func(m *machine) {
				m.writeList(roster.KnownFile, "["+c.cache+"]")
				m.writeList(roster.OpsFile, `[{"uuid":"`+ana+`","name":"Ana","level":4}]`)
			}}.boot(t)
			r.close()
			m.wantInside(strings.Fields(c.stay)...)
		})
	}
}

// Whoever joins after /whitelist off may stay, also while the others are being kicked.
func TestNobodyIsKickedOnceItIsOpened(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Ana"}, prepare: func(m *machine) {
		m.o.cut = func(step string) bool {
			if step == "maintenance:closed" { // the next kick is the first of those that go on until nobody is left
				m.game.have("Ana", "Eva")
				m.afterKicks("join New\nwhitelist off")
			}
			return false
		}
	}}.boot(t)
	r.close()
	m.wantInside("Ana", "New")
	if log := m.logsOfMinecraft(); !strings.Contains(log, "Eva lost connection") || strings.Contains(log, "New lost connection") {
		t.Errorf("who was kicked:\n%s", log)
	}
}

// An offline server lets in names that the console would read as something else. One that cannot
// be written there is of nobody who plays.
func TestOddNames(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Ana", "@a", "Ana!", "x,", `b\y"q]`, "@e"}, prepare: func(m *machine) {
		m.writeList(roster.OpsFile, strings.TrimSuffix(twoOps, "]")+
			`,{"uuid":"00000004-0000-4000-8000-000000000000","name":"b\\y\"q]","level":4},{"uuid":"00000005-0000-4000-8000-000000000000","name":"@e","level":4},{"uuid":"00000006-0000-4000-8000-000000000000","name":"E\u001b[2Jva","level":4}]`)
	}}.boot(t)
	ps, err := r.maintenance(api.MaintenanceRequest{On: true, Reason: "new disk"})
	must(t, err)
	if len(ps) != 1 {
		t.Errorf("said %+v", ps)
	}
	m.wantInside("Ana", `b\y"q]`, "@e")
	for _, name := range []string{"@a", "Ana!", "x,"} {
		if !strings.Contains(m.logsOfMinecraft(), name+" lost connection: new disk\n") {
			t.Errorf("%s did not read why", name)
		}
	}
}

// A plugin may replace list and kick on Paper, so those of Minecraft are used.
func TestMaintenanceWithPlugins(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint("on ", on), func(t *testing.T) {
			t.Parallel()
			m, r := maintained{on: on, paper: true, playing: []string{"Ana", "Eva"}, prepare: func(m *machine) {
				m.fake("other-list", "0s\nFAKE_FORMAT=paper")
			}}.boot(t)
			r.want(2, "Ana", "Eva")
			ps, err := r.maintenance(api.MaintenanceRequest{On: true})
			must(t, err)
			if len(ps) != 1 || !strings.Contains(m.logged(), `"minecraft:kick @a[`) {
				t.Errorf("said %+v", ps)
			}
			m.wantClosed()
			m.wantInside("Ana")
			if ps, err = r.maintenance(api.MaintenanceRequest{}); err != nil || len(ps) != 1 {
				t.Errorf("said %+v, %v", ps, err)
			}
			m.wantOpen(on)
		})
	}
}
