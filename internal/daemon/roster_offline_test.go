// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/roster"
)

const mojangsNotch = "069a79f4-44e9-4726-a5be-fca90e38aaf5"

// offlineServer does not check accounts, and has the whitelist on. Minecraft took Notch for
// the one of Mojang.
func offlineServer(t *testing.T, stopped bool) (*machine, *running) {
	t.Helper()
	return offlineServerWith(t, stopped, mojangsNotch)
}

// offlineServerWith is that server, where Minecraft knows Notch by that account.
func offlineServerWith(t *testing.T, stopped bool, notch string) (*machine, *running) {
	t.Helper()
	m := newMachine(t)
	m.install()
	m.addProperty("online-mode=false")
	m.writeList(roster.WhitelistFile, `[{"uuid":"`+mojangsNotch+`","name":"Notch"},{"uuid":"`+roster.OfflineUUID("notch")+`","name":"notch"}]`)
	m.writeList(roster.KnownFile, cached(notch, "Notch", future))
	phase := "running"
	if stopped {
		m.saveState(stoppedNow(t))
		phase = "stopped"
	}
	r := m.boot()
	r.until(phase)
	return m, r
}

func offlineTo(name, action string) api.PlayerChange {
	return api.PlayerChange{Name: name, Action: action, Offline: true}
}

func (m *machine) wantAccounts(file string, want ...string) {
	m.t.Helper()
	list := m.list(file)
	for _, id := range want {
		if !strings.Contains(list, id) {
			m.t.Errorf("%s without %s: %s", file, id, list)
		}
	}
	if n := strings.Count(list, `"uuid"`); n != len(want) {
		m.t.Errorf("%s has %d accounts, want %d: %s", file, n, len(want), list)
	}
}

// The account of Mojang gives its place to the offline one, and who has the same name in
// other capitals stays.
func TestOfflineWhitelist(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m, r := offlineServer(t, stopped)
		if plan := r.playersPlan(offlineTo("Notch", api.WhitelistAdd)); plan.Restart {
			t.Error("the whitelist needs no restart")
		}
		_, err := r.changePlayers(offlineTo("Notch", api.WhitelistAdd))
		must(t, err)
		m.wantAccounts(roster.WhitelistFile, roster.OfflineUUID("Notch"), roster.OfflineUUID("notch"))
		if !stopped && !slices.Contains(r.commanded(), "whitelist reload") {
			t.Errorf("Minecraft was not told: %q", r.commanded())
		}
		_, err = r.changePlayers(offlineTo("Notch", api.WhitelistRemove))
		must(t, err)
		m.wantAccounts(roster.WhitelistFile, roster.OfflineUUID("notch"))
	})
}

func TestOfflineAdminAndBan(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m, r := offlineServer(t, stopped)
		changes := []api.PlayerChange{offlineTo("Notch", api.Op), offlineTo("Zoe_9", api.Ban)}
		if plan := r.playersPlan(changes...); plan.Restart == stopped {
			t.Errorf("restart %v", plan.Restart)
		}
		if !stopped {
			_, err := r.changePlayers(changes...)
			wantKey(t, err, "players.needs_restart")
			m.wantAccounts(roster.WhitelistFile, mojangsNotch, roster.OfflineUUID("notch"))
		}
		must(t, (<-r.withRestart(changes...)).err)
		m.wantAccounts(roster.OpsFile, roster.OfflineUUID("Notch"))
		m.wantAccounts(roster.BansFile, roster.OfflineUUID("Zoe_9"))
		m.wantAccounts(roster.WhitelistFile, roster.OfflineUUID("Notch"), roster.OfflineUUID("notch"))
		if !stopped {
			r.until("running")
		}
		must(t, (<-r.withRestart(offlineTo("Notch", api.Deop), offlineTo("Zoe_9", api.Pardon))).err)
		m.wantAccounts(roster.OpsFile)
		m.wantAccounts(roster.BansFile)
	})
}

// Once they have joined, Minecraft knows them, and there is nothing special to do.
func TestOfflineAfterJoining(t *testing.T) {
	t.Parallel()
	m, r := offlineServerWith(t, false, roster.OfflineUUID("Notch"))
	for _, action := range []string{api.Ban, api.Pardon, api.Op} {
		c := offlineTo("Notch", action)
		if plan := r.playersPlan(c); plan.Restart || !slices.Equal(plan.Changes, []api.PlayerChange{c}) {
			t.Errorf("%+v", plan)
		}
		ps, err := r.changePlayers(c)
		if err != nil || len(did(ps)) == 0 {
			t.Errorf("%s: %q, %v", action, did(ps), err)
		}
	}
	m.wantAccounts(roster.OpsFile, roster.OfflineUUID("Notch"))
	c := offlineTo("Notch", api.Op)
	c.Level = 1
	if plan := r.playersPlan(c); !plan.Restart {
		t.Error("a level without a restart")
	}
}

// With Minecraft stopped, a name in other capitals is another person, and is left alone.
func TestStoppedRemovalLeavesOtherCapitals(t *testing.T) {
	t.Parallel()
	m, r := offlineServer(t, true)
	_, err := r.changePlayers(api.PlayerChange{Name: "Notch", Action: api.WhitelistRemove})
	must(t, err)
	m.wantAccounts(roster.WhitelistFile, roster.OfflineUUID("notch"))
}

// A ban of the offline account does not let in that of Mojang, which may be another person.
func TestOfflineBanKeepsTheOther(t *testing.T) {
	t.Parallel()
	m, r := offlineServer(t, true)
	m.writeList(roster.BansFile, `[{"uuid":"`+mojangsNotch+`","name":"Notch"}]`)
	_, err := r.changePlayers(offlineTo("Notch", api.Ban))
	must(t, err)
	m.wantAccounts(roster.BansFile, mojangsNotch, roster.OfflineUUID("Notch"))
}

// What the file says already, Minecraft may not have read: it is told every time.
func TestOfflineWhitelistIsReadAgain(t *testing.T) {
	t.Parallel()
	_, r := offlineServer(t, false)
	for range 2 {
		_, err := r.changePlayers(offlineTo("Notch", api.WhitelistAdd))
		must(t, err)
	}
	if got := r.commanded(); len(got) != 2 {
		t.Errorf("told %q", got)
	}
}

func TestOfflineNeedsAServerWithoutAccounts(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	_, err := r.PlayersPlan(t.Context(), []api.PlayerChange{offlineTo("Ana", api.WhitelistAdd)})
	wantKey(t, err, "players.not_offline")
}
