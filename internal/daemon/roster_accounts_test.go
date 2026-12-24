// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/roster"
)

const (
	past   = "2020-01-01 00:00:00 +0000"
	future = "2099-01-01 00:00:00 +0000"
)

func cached(uuid, name, expires string) string {
	return fmt.Sprintf(`[{"uuid":%q,"name":%q,"expiresOn":%q}]`, uuid, name, expires)
}

// withLists is a server with those files, running or stopped, and the whitelist off.
func withLists(t *testing.T, stopped bool, files map[string]string) (*machine, *running) {
	t.Helper()
	m := newMachine(t)
	m.install()
	m.whitelistOff()
	for file, content := range files {
		m.writeList(file, content)
	}
	if stopped {
		m.saveState(stoppedNow(t))
		return m, m.boot()
	}
	r := m.boot()
	r.until("running")
	return m, r
}

func bothWays(t *testing.T, f func(t *testing.T, stopped bool)) {
	t.Parallel()
	for name, stopped := range map[string]bool{"running": false, "stopped": true} {
		t.Run(name, func(t *testing.T) { t.Parallel(); f(t, stopped) })
	}
}

func (m *machine) ops() []roster.Op {
	m.t.Helper()
	ops, err := roster.Ops(m.p.ServerDir)
	must(m.t, err)
	return ops
}

func TestAnExpiredAccountGetsNoLevel(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		for _, expires := range []string{past, "", "soon"} {
			m, r := withLists(t, stopped, map[string]string{roster.KnownFile: cached("former", "Ana", expires)})
			got := <-r.withRestart(opTo("Ana", 3))
			if stopped {
				if why := wantFailed(t, got.err, "Ana"); why[0].Key != "players.start_first" {
					t.Errorf("%q: why %+v", expires, why)
				}
				m.wantLevels()
				continue
			}
			must(t, got.err)
			if ops := m.ops(); len(ops) != 1 || ops[0].UUID == "former" || ops[0].Level != 3 {
				t.Errorf("%q: %+v", expires, ops)
			}
			m.wantListed()
		}
	})
}

// A list with the name of who has another one now does not say whose it is.
func TestAFormerNameInAListIsNoAccount(t *testing.T) {
	t.Parallel()
	m, r := withLists(t, true, map[string]string{
		roster.WhitelistFile: `[{"uuid":"1","name":"Ana"}]`, roster.KnownFile: cached("1", "Eva", future),
	})
	_, err := r.changePlayers(opTo("Ana", 3))
	if why := wantFailed(t, err, "Ana"); why[0].Key != "players.start_first" {
		t.Errorf("why %+v", why)
	}
	m.wantLevels()
}

func TestWhoHasAnotherName(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m, r := withLists(t, stopped, map[string]string{
			roster.OpsFile:       `[{"uuid":"1","name":"Before","level":4}]`,
			roster.WhitelistFile: `[{"uuid":"1","name":"Before"}]`,
			roster.BansFile:      `[{"uuid":"1","name":"Before","reason":"x"}]`,
			roster.KnownFile:     cached("1", "After", future),
		})
		want := []api.Player{{Name: "After", Listed: true, Level: 4, Banned: true, BanReason: "x"}}
		if got := r.roster().Players; !slices.Equal(got, want) {
			t.Errorf("players %+v", got)
		}
		same := r.playersPlan(opTo("after", 0), api.PlayerChange{Name: "after", Action: api.WhitelistAdd}, api.PlayerChange{Name: "after", Action: api.Ban})
		if !slices.Equal(same.Same, []string{"After"}) || len(same.Changes) != 0 {
			t.Errorf("already so: %+v", same)
		}
		got := <-r.withRestart(opTo("After", 1))
		must(t, got.err)
		if ops := m.ops(); len(ops) != 1 || ops[0].Level != 1 {
			t.Errorf("another level: %+v", ops)
		}
		ps, err := r.changePlayers(api.PlayerChange{Name: "After", Action: api.Deop}, api.PlayerChange{Name: "After", Action: api.WhitelistRemove},
			api.PlayerChange{Name: "After", Action: api.Pardon})
		if err != nil || !slices.Equal(did(ps), []string{"players.did_deop After", "players.did_whitelist_remove After", "players.did_pardon After"}) {
			t.Errorf("said %q, %v", did(ps), err)
		}
		m.wantLevels()
		m.wantListed()
		if r.player("After").Banned {
			t.Error("still banned")
		}
	})
}

func TestSomebodyElseWithTheSameName(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		roster.OpsFile:       `[{"uuid":"former","name":"Ana","level":4}]`,
		roster.WhitelistFile: `[{"uuid":"former","name":"Ana"}]`,
		roster.KnownFile:     cached("now", "Ana", future),
	}
	m, r := withLists(t, true, files)
	_, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.WhitelistAdd}, opTo("Ana", 1))
	must(t, err)
	if ops := m.ops(); len(ops) != 1 || ops[0].UUID != "now" || ops[0].Level != 1 {
		t.Errorf("%+v", ops)
	}
	m.wantListed("Ana", "Ana")

	m, r = withLists(t, true, files)
	ps, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Deop}, api.PlayerChange{Name: "Ana", Action: api.WhitelistRemove})
	if err != nil || !slices.Equal(did(ps), []string{"players.did_deop Ana", "players.did_whitelist_remove Ana"}) {
		t.Errorf("said %q, %v", did(ps), err)
	}
	m.wantLevels()
	m.wantListed()

	m, r = withLists(t, false, files)
	_, err = r.changePlayers(opTo("Ana", 0))
	must(t, err)
	if ops := m.ops(); len(ops) != 2 || ops[1].UUID != "now" || ops[1].Level != 2 {
		t.Errorf("%+v", ops)
	}
}

// Minecraft only takes away what is of the account, so it is not said to be done.
func TestDeopLeavesSomebodyElseWithThatName(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.rosterWait = 50 * time.Millisecond
	m.install()
	m.writeList(roster.OpsFile, `[{"uuid":"former","name":"Ana","level":4}]`)
	m.writeList(roster.KnownFile, cached("now", "Ana", future))
	r := m.boot()
	r.until("running")
	_, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Deop})
	if why := wantFailed(t, err, "Ana"); why[0].Key != "players.not_seen" {
		t.Errorf("why %+v", why)
	}
}

func TestBansWithAnEnd(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		for _, tt := range []struct {
			expires            string
			banned, noBan, new bool
		}{{past, false, true, true}, {future, true, false, true}, {"forever", true, false, false}, {"some day", true, false, false}} {
			m, r := withLists(t, stopped, map[string]string{
				roster.BansFile:  fmt.Sprintf(`[{"uuid":"1","name":"Ana","reason":"old","expires":%q}]`, tt.expires),
				roster.KnownFile: cached("1", "Ana", future),
			})
			if got := r.player("Ana").Banned; got != tt.banned {
				t.Errorf("%s: banned %v", tt.expires, got)
			}
			if plan := r.playersPlan(api.PlayerChange{Name: "Ana", Action: api.Pardon}); (plan.Same != nil) != tt.noBan {
				t.Errorf("%s: pardon %+v", tt.expires, plan)
			}
			ps, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Ban, Reason: "new"})
			want := "players.same Ana"
			if tt.new {
				want = "players.did_ban Ana"
			}
			if err != nil || !slices.Equal(did(ps), []string{want}) {
				t.Errorf("%s: said %q, %v", tt.expires, did(ps), err)
			}
			bans, err := roster.Bans(m.p.ServerDir)
			if err != nil || len(bans) != 1 || (bans[0].Reason == "new") != tt.new || !bans[0].Ends().IsZero() {
				t.Errorf("%s: %+v, %v", tt.expires, bans, err)
			}
		}
	})
}

func TestABanWithAnEndMayBeLost(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.rosterWait, m.o.maxReply = 50*time.Millisecond, 50*time.Millisecond
	m.install()
	m.writeList(roster.BansFile, fmt.Sprintf(`[{"uuid":"1","name":"Ana","reason":"old","expires":%q}]`, future))
	r := m.boot()
	r.until("running")
	release := r.holdMinecraft(m)
	_, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Ban})
	release()
	if why := wantFailed(t, err, "Ana"); why[0].Key != "players.may_be_pardoned" {
		t.Errorf("why %+v", why)
	}
	if sent := r.commanded(); !slices.Equal(sent, []string{"pardon Ana", "ban Ana"}) {
		t.Errorf("sent %q", sent)
	}
}

func TestDeopOfLevelZero(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m, r := withLists(t, stopped, map[string]string{roster.OpsFile: `[{"uuid":"1","name":"Ana","level":0}]`})
		ps, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Deop})
		if err != nil || !slices.Equal(did(ps), []string{"players.did_deop Ana"}) {
			t.Errorf("said %q, %v", did(ps), err)
		}
		m.wantLevels()
	})
}

func TestWhitelistThatCannotBeKnownIsNotOff(t *testing.T) {
	t.Parallel()
	m, r := withLists(t, true, nil)
	path := filepath.Join(m.p.ServerDir, "server.properties")
	must(t, os.Remove(path))
	must(t, os.Mkdir(path, 0o755))
	plan := r.playersPlan(api.PlayerChange{Name: "Ana", Action: api.WhitelistAdd})
	if keys := problemKeys(plan.Warnings); !slices.Equal(keys, []string{"instance.unreadable"}) {
		t.Errorf("warnings %q", keys)
	}
}
