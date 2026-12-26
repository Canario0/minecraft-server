// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/roster"
)

// cutOnce is a cut of step, once it is armed, and only once.
func (m *machine) cutOnce(step string) *atomic.Bool {
	armed := new(atomic.Bool)
	m.o.cut = func(s string) bool { return s == step && armed.CompareAndSwap(true, false) }
	return armed
}

// Whom mcsctl put in the temporary list, and is no administrator, leaves it: at a launch, or
// when the command that was cut is repeated.
func TestWhoShouldHaveLeftTheTemporaryListLeaves(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		who, action string
		cut         bool // in the middle of the command; or else it is /deop in the game
	}{
		"remove, cut":   {"Zoe", api.WhitelistRemove, true},
		"deop, cut":     {"Luis", api.Deop, true},
		"/deop":         {"Luis", api.Deop, false},
		"/deop, remove": {"Luis", api.WhitelistRemove, false},
	} {
		for _, restart := range []bool{true, false} {
			t.Run(name+map[bool]string{true: ", restart", false: ", running"}[restart], func(t *testing.T) {
				t.Parallel()
				var cut *atomic.Bool
				m, r := maintained{on: true, playing: []string{"Ana"}, prepare: func(m *machine) { cut = m.cutOnce("maintenance:leaving") }}.boot(t)
				r.close()
				r.inTheGame("whitelist add Max")
				if c.who == "Zoe" {
					r.inTheGame("whitelist add Zoe")
				}
				eventually(t, "they are in", func() bool { return strings.Contains(m.list(roster.WhitelistFile), c.who) && r.player("Max").Listed })
				if c.cut {
					cut.Store(true)
					if _, err := r.changePlayers(changeOf(c.who, c.action)); err == nil {
						t.Fatal("not cut")
					}
				} else {
					r.inTheGame("deop Luis")
					eventually(t, "the /deop", func() bool { return r.player("Luis").Level == 0 })
				}
				if !strings.Contains(m.list(roster.WhitelistFile), c.who) {
					t.Fatal("they left already")
				}
				if restart {
					r.shutdown()
					r = m.boot()
					r.until("running")
					r.free()
				} else {
					m.game.have("Ana", c.who)
					if plan := r.playersPlan(changeOf(c.who, c.action)); plan.Same != nil || len(plan.Changes) != 1 {
						t.Errorf("plan %+v", plan)
					}
					r.change(changeOf(c.who, c.action))
					m.wantInside("Ana")
				}
				want := []string{"Ana", "Max"}
				if c.who == "Zoe" {
					want = []string{"Ana", "Luis", "Max"}
				}
				m.wantListed(want...)
				if plan := r.playersPlan(changeOf(c.who, c.action)); restart && len(plan.Same) != 1 {
					t.Errorf("then %+v", plan)
				}
				r.open()
				m.wantOpen(true, "Max")
			})
		}
	}
}

// They leave the list also with Minecraft stopped, before it starts.
func TestWhoShouldHaveLeftIsNotSameWhileStopped(t *testing.T) {
	t.Parallel()
	var cut *atomic.Bool
	m, r := maintained{on: true, stopped: true, prepare: func(m *machine) { cut = m.cutOnce("maintenance:leaving") }}.boot(t)
	r.close()
	cut.Store(true)
	if _, err := r.changePlayers(changeOf("Luis", api.Deop)); err == nil {
		t.Fatal("not cut")
	}
	m.wantListed("Ana", "Luis")
	r.change(changeOf("Luis", api.Deop))
	m.wantListed("Ana")
}

func TestWhoJoinsWhileTheirAccountIsLookedForIsKicked(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]api.PlayerChange{"whitelist": changeOf("Zoe", api.WhitelistAdd), "level": opTo("Zoe", 3)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, r := maintained{on: true, playing: []string{"Ana"}, prepare: func(m *machine) {
				m.o.cut = func(step string) bool {
					if step == "maintenance:found" {
						m.game.have("Ana", "Zoe")
					}
					return false
				}
			}}.boot(t)
			r.close()
			r.change(change)
			m.wantInside("Ana")
			if !strings.Contains(m.allLogsOfMinecraft(), "Zoe lost connection: new disk\n") {
				t.Error("she was not told why")
			}
		})
	}
}

func TestKickWithoutAnAnswerAfterASearchIsSaid(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true, stopped: true, prepare: func(m *machine) {
		m.o.maxReply = 200 * time.Millisecond
		m.fake("silent-kick", "0s")
	}}.boot(t)
	r.close()
	must(t, r.Start(t.Context()))
	r.until("running")
	ps, err := r.changePlayers(changeOf("Zoe", api.WhitelistAdd))
	must(t, err)
	if !slices.ContainsFunc(ps, func(p api.Progress) bool { return p.Warning.Key == "maintenance.still_in" }) {
		t.Errorf("said %+v", ps)
	}
	m.wantListed("Ana", "Luis")
}

func TestWhoJoinsBeforeALateSearchIsUndoneIsKicked(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true, playing: []string{"Ana"}, prepare: func(m *machine) { m.o.rosterWait, m.o.maxReply = time.Second, 50*time.Millisecond }}.boot(t)
	r.close()
	release := r.holdMinecraft(m)
	m.game.have("Ana", "Zoe")
	done := make(chan error, 1)
	go func() { _, err := r.changePlayers(changeOf("Zoe", api.WhitelistAdd)); done <- err }()
	eventually(t, "the removal", func() bool { return slices.Contains(r.commanded(), "whitelist remove Zoe") })
	release()
	if why := wantFailed(t, <-done, "Zoe"); why[0].Key != "players.no_answer" {
		t.Errorf("why %+v", why)
	}
	m.wantInside("Ana")
	m.wantListed("Ana", "Luis")
}

// An enforced whitelist disconnects administrators too, and Minecraft looks at each removal.
func TestAdministratorOfTheGameIsNotDisconnected(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]api.PlayerChange{
		"a search": changeOf("New", api.WhitelistAdd), "a removal": changeOf("Zoe", api.WhitelistRemove), "a deop": changeOf("Luis", api.Deop),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, r := maintained{on: true, enforced: true, playing: []string{"Ana"}}.boot(t)
			r.close()
			r.inTheGame("whitelist add Zoe", "op Pep")
			eventually(t, "Pep", func() bool { return r.player("Pep").Level > 0 })
			m.game.have("Ana", "Pep")
			r.change(change)
			m.wantInside("Ana", "Pep")
			if list := m.list(roster.WhitelistFile); !strings.Contains(list, "Pep") {
				t.Errorf("he is not in the list: %s", list)
			}
			r.change(changeOf("Zoe", api.WhitelistRemove))
			_, err := r.maintenance(api.MaintenanceRequest{Agreed: true}) // that disconnects him
			must(t, err)
			m.wantListed(map[bool][]string{true: {"Ana", "Eva", "New"}, false: {"Ana", "Eva"}}[name == "a search"]...)
		})
	}
}

// Anybody can join then.
func TestNobodyIsKickedWithTheServerOpen(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true}.boot(t)
	r.close()
	r.inTheGame("whitelist add Zoe", "whitelist off")
	eventually(t, "it is open", func() bool { return r.status().Maintenance.Open })
	inside := []string{"Ana", "Luis", "Zoe", "New"}
	m.game.have(inside...)
	r.change(changeOf("Luis", api.Deop), changeOf("Zoe", api.WhitelistRemove), changeOf("New", api.WhitelistAdd))
	m.wantInside(inside...)
	m.wantListed("Ana")
}

func TestNobodyIsKickedIfItMayBeOpen(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true, playing: []string{"Ana", "Luis"}}.boot(t)
	r.close()
	properties := filepath.Join(m.p.ServerDir, "server.properties")
	must(t, os.Remove(properties))
	must(t, os.Mkdir(properties, 0o700)) // it cannot be read
	m.game.have("Ana", "Luis", "New")
	ps, err := r.changePlayers(changeOf("Luis", api.Deop))
	must(t, err)
	if !slices.ContainsFunc(ps, func(p api.Progress) bool { return p.Warning.Key == "maintenance.still_in" }) {
		t.Errorf("said %+v", ps)
	}
	m.wantInside("Ana", "Luis", "New")
}

// Who left the list, and is added in the game later, counts: also if the command was cut before
// it noted that they had left.
func TestAddedAgainInTheGameAfterACutIsKept(t *testing.T) {
	t.Parallel()
	var cut *atomic.Bool
	m, r := maintained{on: true, prepare: func(m *machine) { cut = m.cutOnce("maintenance:listed") }}.boot(t)
	r.close()
	add := func() {
		r.inTheGame("whitelist add Zoe")
		eventually(t, "Zoe", func() bool { return strings.Contains(m.list(roster.WhitelistFile), "Zoe") })
	}
	add()
	cut.Store(true)
	if _, err := r.changePlayers(changeOf("Zoe", api.WhitelistRemove)); err == nil {
		t.Fatal("not cut")
	}
	m.wantListed("Ana", "Luis")
	r.shutdown() // before it is noted
	saved, err := os.ReadFile(m.maintenancePath())
	must(t, err)
	if !strings.Contains(string(saved), "Zoe") {
		noted := strings.Replace(string(saved), `"temporary": [`, `"temporary": [{"uuid":"`+roster.OfflineUUID("zoe")+`","name":"Zoe"},`, 1)
		must(t, os.WriteFile(m.maintenancePath(), []byte(noted), 0o600))
	}
	r = m.boot()
	r.until("running")
	r.free()
	add()
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	r.open()
	m.wantOpen(true, "Zoe")
}
