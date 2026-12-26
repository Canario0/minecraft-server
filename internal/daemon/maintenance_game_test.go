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

func TestOpenedFromTheGameStaysOpen(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Ana"}}.boot(t)
	r.close()
	_, err := r.Command(t.Context(), "whitelist off")
	must(t, err)
	opened := func() bool { s := r.status().Maintenance; return s != nil && s.Open }
	eventually(t, "it is seen open", opened)
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	r.shutdown()
	r = m.boot()
	r.until("running")
	r.free()
	if m.wantWhitelist(false); !opened() {
		t.Error("it is not said")
	}
	m.game.have("Ana", "Eva")
	r.close()
	m.wantClosed()
	m.wantInside("Ana")
	if s := r.status().Maintenance; s.Open || s.Reason != "new disk" {
		t.Errorf("status %+v", s)
	}
	_, err = r.Command(t.Context(), "whitelist off")
	must(t, err)
	eventually(t, "it is open again", opened)
	_, err = r.maintenance(api.MaintenanceRequest{On: true})
	must(t, err)
	if s := r.status().Maintenance; s.Open || s.Reason != "new disk" {
		t.Errorf("the reason is lost: %+v", s)
	}
	r.open()
	m.wantOpen(false)
	m.maintenanceEvents()
}

func TestAddedInTheGameIsKept(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true, enforced: true, playing: []string{"Ana"}}.boot(t)
	r.close()
	for _, line := range []string{"whitelist add Zoe", "whitelist off"} {
		_, err := r.Command(t.Context(), line)
		must(t, err)
	}
	eventually(t, "it is open", func() bool { return r.status().Maintenance.Open })
	m.game.have("Ana", "Zoe", "Max")
	r.close() // again: she can stay
	m.wantInside("Ana", "Zoe")
	m.wantListed("Ana", "Luis", "Zoe")
	m.writeList(roster.OpsFile, strings.TrimSuffix(twoOps, "]")+`,{"uuid":"00000007-0000-4000-8000-000000000000","name":"Pep","level":2}]`) // /op Pep
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	m.wantListed("Ana", "Luis", "Pep", "Zoe")
	r.open()
	m.wantOpen(true, "Zoe")
}

// Eva is in the true whitelist too.
func TestAddedInTheGameFromTheTrueWhitelistIsKept(t *testing.T) {
	t.Parallel()
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprint("stopped ", stopped), func(t *testing.T) {
			t.Parallel()
			m, r := maintained{on: true, playing: []string{"Ana", "Eva"}, prepare: func(m *machine) {
				m.writeList(roster.KnownFile, `[{"uuid":"00000003-0000-4000-8000-000000000000","name":"Eva","expiresOn":"`+future+`"}]`)
			}}.boot(t)
			r.close()
			m.wantClosed()
			r.inTheGame("whitelist add Eva", "whitelist off")
			eventually(t, "it is open", func() bool { return r.status().Maintenance.Open })
			m.game.have("Ana", "Eva", "Max")
			if stopped {
				must(t, r.Stop(t.Context(), api.StopOptions{}))
			}
			r.close()
			m.wantListed("Ana", "Eva", "Luis")
			if !stopped {
				m.wantInside("Ana", "Eva")
			}
			r.open()
			m.wantOpen(true)
		})
	}
}

// Who was added in the game is so also if they are made an administrator later.
func TestAddedInTheGameAndThenAnAdministratorIsKept(t *testing.T) {
	t.Parallel()
	for _, again := range []string{"closing again", "cut", "a restart"} {
		t.Run(again, func(t *testing.T) {
			t.Parallel()
			m, r := maintained{playing: []string{"Ana"}}.boot(t)
			r.close()
			for _, line := range []string{"whitelist add Zoe", "op Zoe", "whitelist off"} {
				_, err := r.Command(t.Context(), line)
				must(t, err)
			}
			eventually(t, "it is open", func() bool { return r.status().Maintenance.Open })
			switch again {
			case "a restart":
				must(t, r.Restart(t.Context(), api.StopOptions{}))
			case "cut":
				m.o.cut = func(step string) bool { return step == "maintenance:listed" }
				r.shutdown()
				r = m.boot()
				r.until("running")
				r.free()
				if _, err := r.maintenance(api.MaintenanceRequest{On: true}); err == nil {
					t.Fatal("not cut")
				}
				r.shutdown()
				m.o.cut = nil
				r = m.boot()
				r.until("running")
				r.free()
			default:
				r.close()
			}
			m.wantListed("Ana", "Luis", "Zoe")
			r.open()
			m.wantOpen(false, "Zoe")
		})
	}
}

func TestEmptyWhitelistComesBackEmpty(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*machine){
		"empty":   func(m *machine) { m.writeList(roster.WhitelistFile, "[]") },
		"no file": func(m *machine) { must(m.t, os.Remove(filepath.Join(m.p.ServerDir, roster.WhitelistFile))) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, r := maintained{on: true, playing: []string{"Ana"}, prepare: prepare}.boot(t)
			r.close()
			m.wantWhitelist(true)
			m.wantListed("Ana", "Luis")
			r.open()
			if got := m.list(roster.WhitelistFile); got != "[]" {
				t.Errorf("whitelist %s", got)
			}
			// What Minecraft holds is what it writes.
			_, err := r.Command(t.Context(), "whitelist add Zoe")
			must(t, err)
			eventually(t, "Zoe", func() bool { return strings.Contains(m.list(roster.WhitelistFile), "Zoe") })
			m.wantListed("Zoe")
		})
	}
}
