// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/roster"
)

func changeOf(name, action string) api.PlayerChange {
	return api.PlayerChange{Name: name, Action: action}
}

// knowsZoe is for maintained.prepare: Minecraft has looked for the account of Zoe.
func knowsZoe(m *machine) {
	m.writeList(roster.KnownFile, cached("00000005-0000-4000-8000-000000000000", "Zoe", future))
}

// inTheGame sends commands as somebody would do it in the game.
func (r *running) inTheGame(lines ...string) {
	r.t.Helper()
	for _, line := range lines {
		_, err := r.Command(r.t.Context(), line)
		must(r.t, err)
	}
}

func (r *running) change(changes ...api.PlayerChange) {
	r.t.Helper()
	must(r.t, (<-r.withRestart(changes...)).err)
}

func TestWhitelistChangesWaitForTheEnd(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m, r := maintained{on: true, stopped: stopped, prepare: knowsZoe}.boot(t)
		r.close()
		now := m.list(roster.WhitelistFile)
		changes := []api.PlayerChange{changeOf("zoe", api.WhitelistAdd), changeOf("Eva", api.WhitelistRemove)}
		if plan := r.playersPlan(changes...); !slices.Equal(problemKeys(plan.Warnings), []string{"players.after_maintenance"}) || len(plan.Changes) != 2 {
			t.Errorf("plan %+v", plan)
		}
		ps, err := r.changePlayers(changes...)
		must(t, err)
		if want := []string{"players.did_whitelist_add Zoe", "players.did_whitelist_remove Eva"}; !slices.Equal(did(ps), want) {
			t.Errorf("said %q", did(ps))
		}
		if got := m.list(roster.WhitelistFile); got != now {
			t.Errorf("the list of the game is now %s", got)
		}
		if !r.player("Zoe").Listed || r.player("Eva").Listed || !r.player("Ana").Listed || r.player("Luis").Listed || !r.roster().Whitelist {
			t.Errorf("shown %+v", r.roster())
		}
		if plan := r.playersPlan(changes[0]); !slices.Equal(plan.Same, []string{"Zoe"}) || len(plan.Changes) != 0 {
			t.Errorf("again: %+v", plan)
		}
		if names := r.d.KnownPlayers(); !slices.Equal(names, []string{"Ana", "Zoe"}) {
			t.Errorf("completed %q", names)
		}
		if m.addedBy(me(t), "Zoe") != 1 {
			t.Errorf("history %+v", m.state().Get().History)
		}
		r.open()
		m.wantListed("Ana", "Zoe")
	})
}

// The value that comes back is the one that says whether the whitelist counts.
func TestWhitelistOffDuringMaintenanceIsSaid(t *testing.T) {
	t.Parallel()
	_, r := maintained{stopped: true}.boot(t)
	r.close()
	if r.roster().Whitelist {
		t.Error("the temporary one is shown")
	}
	plan := r.playersPlan(changeOf("Eva", api.WhitelistRemove))
	if want := []string{"players.after_maintenance", "players.whitelist_off"}; !slices.Equal(problemKeys(plan.Warnings), want) {
		t.Errorf("warnings %+v", plan.Warnings)
	}
}

func TestOfflineWhitelistChangesWaitForTheEnd(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m, r := maintained{on: true, stopped: stopped, prepare: func(m *machine) {
			m.addProperty("online-mode=false")
			m.writeList(roster.WhitelistFile, `[{"uuid":"`+mojangsNotch+`","name":"Notch"},{"uuid":"`+roster.OfflineUUID("Old_1")+`","name":"Old_1"}]`)
			m.writeList(roster.KnownFile, cached(mojangsNotch, "Notch", future))
		}}.boot(t)
		r.close()
		now := m.list(roster.WhitelistFile)
		changes := []api.PlayerChange{offlineTo("Notch", api.WhitelistAdd), offlineTo("Old_1", api.WhitelistRemove)}
		if plan := r.playersPlan(changes...); plan.Restart || !slices.Contains(problemKeys(plan.Warnings), "players.after_maintenance") {
			t.Errorf("plan %+v", plan)
		}
		_, err := r.changePlayers(changes...)
		must(t, err)
		if got := m.list(roster.WhitelistFile); got != now {
			t.Errorf("the list of the game is now %s", got)
		}
		r.open()
		m.wantAccounts(roster.WhitelistFile, roster.OfflineUUID("Notch"))
	})
}

func TestNewNameDuringMaintenance(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m, r := maintained{on: true, stopped: stopped, prepare: func(m *machine) { m.fakeAlso("FAKE_UNKNOWN=Nobody") }}.boot(t)
		r.close()
		_, err := r.changePlayers(changeOf("Zoe", api.WhitelistAdd))
		if stopped {
			if why := wantFailed(t, err, "Zoe"); why[0].Key != "players.start_first" {
				t.Errorf("why %+v", why)
			}
			m.wantListed("Ana", "Luis")
			return
		}
		must(t, err)
		m.wantListed("Ana", "Luis") // at once
		_, err = r.changePlayers(changeOf("Nobody", api.WhitelistAdd))
		wantFailed(t, err, "Nobody")
		m.wantListed("Ana", "Luis")
		r.open()
		m.wantListed("Ana", "Eva", "Zoe")
	})
}

// Minecraft may do it once it has been said that it failed.
func TestNewNameThatIsLateLeavesTheList(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true}.boot(t)
	r.close()
	r.d.o.rosterWait, r.d.o.maxReply = time.Second, 50*time.Millisecond // only now, as closing needs its answers
	release := r.holdMinecraft(m)
	_, err := r.changePlayers(changeOf("Zoe", api.WhitelistAdd))
	release()
	if why := wantFailed(t, err, "Zoe"); why[0].Key != "players.no_answer" {
		t.Errorf("why %+v", why)
	}
	eventually(t, "the late add", func() bool { return strings.Contains(m.logsOfMinecraft(), "Added Zoe to the whitelist") })
	eventually(t, "the removal", func() bool { return strings.Contains(m.logsOfMinecraft(), "Removed Zoe from the whitelist") })
	m.wantListed("Ana", "Luis")
}

// A saved list can have who Minecraft has not looked for in a long time.
func TestRemoveOfWhoIsOnlyInTheSavedList(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true}.boot(t)
	r.close()
	r.change(changeOf("Eva", api.WhitelistRemove))
	if sent := r.commanded(); sent != nil {
		t.Errorf("sent %q", sent)
	}
	r.open()
	m.wantListed("Ana")
}

func TestNewAdministratorGetsIn(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m, r := maintained{on: true, enforced: true, stopped: stopped, prepare: knowsZoe}.boot(t)
		r.close()
		if plan := r.playersPlan(opTo("Zoe", 0)); plan.Warnings != nil || len(plan.Changes) != 1 {
			t.Errorf("plan %+v", plan)
		}
		ps, err := r.changePlayers(opTo("Zoe", 0))
		must(t, err)
		if !slices.Equal(did(ps), []string{"players.did_op Zoe 2"}) {
			t.Errorf("said %q", did(ps))
		}
		m.wantListed("Ana", "Luis", "Zoe")
		if r.player("Zoe").Listed {
			t.Error("shown in the whitelist that comes back")
		}
		if !stopped {
			m.game.have("Zoe")
			r.inTheGame("whitelist on", "whitelist reload") // it is Minecraft that has her
			m.wantInside("Zoe")
			m.game.have()
		}
		_, err = r.maintenance(api.MaintenanceRequest{Agreed: true})
		must(t, err)
		m.wantListed("Ana", "Eva")
	})
}

// A level that only a restart gives, to who Minecraft has to look for.
func TestNewAdministratorWithALevelGetsIn(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true, enforced: true}.boot(t)
	r.close()
	r.change(opTo("Max", 3))
	m.wantLevels("Ana=4", "Luis=1", "Max=3")
	m.wantListed("Ana", "Luis", "Max")
	r.change(changeOf("Max", api.Deop), opTo("Max", 1))
	m.wantLevels("Ana=4", "Luis=1", "Max=1")
	m.wantListed("Ana", "Luis", "Max")
	r.open()
	m.wantListed("Ana", "Eva")
}

func TestAdministratorOfTheGameGetsInAtTheRestart(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true, enforced: true}.boot(t)
	r.close()
	r.inTheGame("op Pep")
	eventually(t, "Pep", func() bool { return r.player("Pep").Level > 0 })
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	m.wantListed("Ana", "Luis", "Pep")
	if r.player("Pep").Listed {
		t.Error("shown in the whitelist that comes back")
	}
	r.open()
	m.wantListed("Ana", "Eva")
}

func TestOldAdministratorLeaves(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m, r := maintained{on: true, enforced: true, stopped: stopped, playing: []string{"Ana", "Luis"}}.boot(t)
		r.close()
		ps, err := r.changePlayers(changeOf("Luis", api.Deop))
		must(t, err)
		if !slices.Equal(did(ps), []string{"players.did_deop Luis"}) {
			t.Errorf("said %+v", ps)
		}
		m.wantListed("Ana")
		if !stopped {
			m.wantInside("Ana")
			if !strings.Contains(m.logsOfMinecraft(), "Luis lost connection: new disk\n") {
				t.Errorf("he did not read why:\n%s", m.logsOfMinecraft())
			}
		}
		r.open()
		m.wantOpen(true)
	})
}

// An offline account that never joined loses it with a restart.
func TestOldOfflineAdministratorLeaves(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m, r := maintained{on: true, stopped: stopped, prepare: func(m *machine) { m.addProperty("online-mode=false") }}.boot(t)
		r.close()
		r.change(offlineTo("Max", api.Op))
		m.wantListed("Ana", "Luis", "Max")
		r.change(offlineTo("Max", api.Deop))
		m.wantListed("Ana", "Luis")
		r.open()
		m.wantOpen(true)
	})
}

func TestOldAdministratorWhoWasAddedInTheGameStays(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true, playing: []string{"Ana"}}.boot(t)
	r.close()
	r.inTheGame("whitelist add Zoe")
	eventually(t, "Zoe", func() bool { return r.player("Zoe").Listed })
	m.game.have("Ana", "Zoe")
	r.change(opTo("Zoe", 0), changeOf("Zoe", api.Deop))
	m.wantInside("Ana", "Zoe")
	m.wantListed("Ana", "Luis", "Zoe")
	r.open()
	m.wantOpen(true, "Zoe")
}

func TestRemoveOfWhoWasAddedInTheGame(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true, playing: []string{"Ana"}}.boot(t)
	r.close()
	add := func() {
		t.Helper()
		r.inTheGame("whitelist add Zoe")
		eventually(t, "Zoe", func() bool { return r.player("Zoe").Listed })
	}
	add()
	m.game.have("Ana", "Zoe")
	r.change(changeOf("Zoe", api.WhitelistRemove))
	m.wantInside("Ana")
	m.wantListed("Ana", "Luis")
	if !strings.Contains(m.logsOfMinecraft(), "Zoe lost connection: new disk\n") {
		t.Error("she did not read why")
	}

	add() // again: she counts
	r.change(opTo("Zoe", 0))
	m.game.have("Ana", "Zoe")
	r.change(changeOf("Zoe", api.WhitelistRemove))
	m.wantInside("Ana", "Zoe") // as an administrator
	m.wantListed("Ana", "Luis", "Zoe")
	r.open()
	m.wantOpen(true)
}

func TestAddedInTheGameAndWithMcsctl(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true}.boot(t)
	r.close()
	r.change(changeOf("Zoe", api.WhitelistAdd))
	r.inTheGame("whitelist add Zoe")
	eventually(t, "Zoe", func() bool { return strings.Contains(m.list(roster.WhitelistFile), "Zoe") })
	r.open()
	m.wantOpen(true, "Zoe") // once
}

func TestUnreadableMaintenanceRefusesChanges(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m, r := maintained{on: true, stopped: stopped, prepare: knowsZoe}.boot(t)
		r.close()
		must(t, os.WriteFile(m.maintenancePath(), []byte("[{"), 0o600))
		now := m.list(roster.WhitelistFile)
		_, err := r.changePlayers(changeOf("Zoe", api.WhitelistAdd))
		if why := wantFailed(t, err, "Zoe"); why[0].Key != "players.unreadable" || why[0].Args[0] != m.maintenancePath() {
			t.Errorf("why %+v", why)
		}
		if l := r.roster(); len(l.Problems) != 1 || l.Problems[0].Args[0] != m.maintenancePath() || !present.Unread(l, roster.WhitelistFile) {
			t.Errorf("problems %+v", l.Problems)
		}
		if err := r.set("white-list", "false"); err == nil || !strings.Contains(err.Error(), m.maintenancePath()) {
			t.Errorf("the setting: %v", err)
		}
		must(t, r.set("motd", "New"))
		r.saveProperties(t, "motd=New", "motd=Newer")
		if got, _ := os.ReadFile(m.maintenancePath()); string(got) != "[{" || m.list(roster.WhitelistFile) != now {
			t.Errorf("rewritten: %s, %s", got, m.list(roster.WhitelistFile))
		}
	})
}

func TestAutomaticUpdatesWaitForTheEnd(t *testing.T) {
	t.Parallel()
	m, _, l, _ := autoMachine(t, "auto_mods = true\n"+wholeDay, nil, lithium1, lithium2)
	m.game.have("Ana")
	r := m.running()
	r.wantHeld("update.held.players")
	_, err := r.maintenance(api.MaintenanceRequest{On: true, Agreed: true, Now: true})
	must(t, err)
	m.game.have()
	r.wantHeld("update.held.maintenance")
	l.wait()
	if got := m.mods(); !slices.Equal(got, []string{"lithium.jar"}) || r.beforeChanges() != 0 {
		t.Fatalf("mods %q", got)
	}
	r.open()
	r.wantMods(m, "LiTh0002.jar")
}

func TestAutomaticUpdatesWaitIfMaintenanceIsNotKnown(t *testing.T) {
	t.Parallel()
	m, _, l, _ := autoMachine(t, "auto_mods = true\n"+wholeDay, nil, lithium1, lithium2)
	m.game.have("Ana")
	r := m.running()
	r.wantHeld("update.held.players")
	must(t, os.MkdirAll(filepath.Dir(m.maintenancePath()), 0o750))
	must(t, os.WriteFile(m.maintenancePath(), []byte("[{"), 0o600))
	m.game.have()
	r.wantHeld("update.held.maintenance")
	l.wait()
	if got := m.mods(); !slices.Equal(got, []string{"lithium.jar"}) || r.beforeChanges() != 0 {
		t.Fatalf("mods %q", got)
	}
	must(t, os.Remove(m.maintenancePath()))
	r.wantMods(m, "LiTh0002.jar")
}

// What a person asks for goes on, and the server stays closed.
func TestUpdateAskedForDuringMaintenance(t *testing.T) {
	t.Parallel()
	m, _, _, _ := autoMachine(t, "auto_mods = false\n"+wholeDay, nil, lithium1, lithium2)
	m.writeList(roster.OpsFile, twoOps)
	r := m.running()
	eventually(t, "the updates", func() bool { return r.d.state.Get().Updates.Found != nil && r.status().Operation == nil })
	r.close()
	_, err := r.apply(api.ApplyRequest{})
	must(t, err)
	r.wantMods(m, "LiTh0002.jar")
	m.wantWhitelist(true)
	m.wantListed("Ana", "Luis")
}

func TestStatusSaysMaintenance(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		_, r := maintained{stopped: stopped}.boot(t)
		if r.status().Maintenance != nil {
			t.Error("it is said before")
		}
		r.close()
		st := r.status()
		if s := st.Maintenance; s == nil || s.User != "ana" || s.Reason != "new disk" || s.Since.IsZero() || s.Open {
			t.Errorf("status %+v", s)
		}
		if st.Pending != nil || slices.ContainsFunc(warningKeys(st), func(k string) bool { return strings.HasPrefix(k, "maintenance.") }) {
			t.Errorf("pending %q, warnings %+v", st.Pending, st.Warnings)
		}
		r.open()
		if r.status().Maintenance != nil {
			t.Error("it is said later")
		}
	})
}
