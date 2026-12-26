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

// What the file says already, Minecraft may not have read: it is told every time, and it is
// said that there was nothing to change.
func TestOfflineWhitelistIsReadAgain(t *testing.T) {
	t.Parallel()
	_, r := offlineServer(t, false)
	for _, action := range []string{api.WhitelistAdd, api.WhitelistRemove} {
		for _, want := range []string{"players.did_" + action, "players.same"} {
			ps, err := r.changePlayers(offlineTo("Notch", action))
			must(t, err)
			if got := did(ps); len(got) != 1 || !strings.HasPrefix(got[0], want) {
				t.Errorf("%s: said %q, want %s", action, got, want)
			}
		}
	}
	if got := r.commanded(); len(got) != 4 {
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

// Who joins with the name of an administrator in other capitals does not save them, and
// nobody is guessed from a name that is not written as theirs.
func TestRemovalWhenOtherCapitalsJoined(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m, r := offlineServer(t, stopped)
		m.writeList(roster.WhitelistFile, `[{"uuid":"`+roster.OfflineUUID("NOTCH")+`","name":"NOTCH"}]`)
		m.writeList(roster.OpsFile, `[{"uuid":"`+roster.OfflineUUID("Notch")+`","name":"Notch","level":4}]`)
		m.writeList(roster.KnownFile, cached(roster.OfflineUUID("NOTCH"), "NOTCH", future))

		_, err := r.changePlayers(api.PlayerChange{Name: "notch", Action: api.Deop})
		wantKey(t, err, "players.other_capitals")
		m.wantAccounts(roster.OpsFile, roster.OfflineUUID("Notch"))

		_, err = r.changePlayers(api.PlayerChange{Name: "Notch", Action: api.Deop})
		if stopped {
			must(t, err)
			m.wantAccounts(roster.OpsFile)
		} else if why := wantFailed(t, err, "Notch"); why[0].Key != "players.offline_has" {
			t.Errorf("why %+v", why)
		}
	})
}

// With Minecraft stopped, a removal is of the offline account in the capitals that are typed, or of
// nobody, whatever the order of the list and whoever of them Minecraft knows.
func TestStoppedRemovalIsOfTheTypedCapitals(t *testing.T) {
	t.Parallel()
	entry := func(name string) string {
		return `{"uuid":"` + roster.OfflineUUID(name) + `","name":"` + name + `","level":4}`
	}
	for name, tt := range map[string]struct {
		list         []string
		known, typed string
		left         []string
		refused      bool
	}{
		"the second":            {[]string{"Notch", "NOTCH"}, "", "NOTCH", []string{"Notch"}, false},
		"the first":             {[]string{"NOTCH", "Notch"}, "", "NOTCH", []string{"Notch"}, false},
		"the other":             {[]string{"NOTCH", "Notch"}, "", "Notch", []string{"NOTCH"}, false},
		"neither":               {[]string{"Notch", "NOTCH"}, "", "notch", []string{"Notch", "NOTCH"}, true},
		"only another":          {[]string{"Notch"}, "", "NOTCH", []string{"Notch"}, true},
		"the one that is known": {[]string{"Notch", "NOTCH"}, "NOTCH", "NOTCH", []string{"Notch"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var entries []string
			for _, n := range tt.list {
				entries = append(entries, entry(n))
			}
			known := "[]"
			if tt.known != "" {
				known = cached(roster.OfflineUUID(tt.known), tt.known, future)
			}
			var left []string
			for _, n := range tt.left {
				left = append(left, roster.OfflineUUID(n))
			}
			list := "[" + strings.Join(entries, ",") + "]"
			for action, file := range map[string]string{api.Deop: roster.OpsFile, api.WhitelistRemove: roster.WhitelistFile, api.Pardon: roster.BansFile} {
				m, r := withLists(t, true, map[string]string{file: list, roster.KnownFile: known, "server.properties": "online-mode=false\nwhite-list=false\n"})
				_, err := r.changePlayers(api.PlayerChange{Name: tt.typed, Action: action})
				if tt.refused {
					wantKey(t, err, "players.other_capitals")
				} else {
					must(t, err)
				}
				m.wantAccounts(file, left...)
			}
		})
	}
}

// An offline account that stayed in a list is of nobody in a server that checks the accounts.
func TestStoppedBanIsOfTheMojangAccount(t *testing.T) {
	t.Parallel()
	const mojang = "069a79f4-44e9-4726-a5be-fca90e38aaf5"
	m, r := withLists(t, true, map[string]string{
		roster.WhitelistFile: `[{"uuid":"` + mojang + `","name":"Notch"},{"uuid":"` + roster.OfflineUUID("Notch") + `","name":"Notch"}]`,
	})
	_, err := r.changePlayers(api.PlayerChange{Name: "Notch", Action: api.Ban})
	must(t, err)
	m.wantAccounts(roster.BansFile, mojang)
}

// With no other account of that name, the capitals do not matter, as in Minecraft.
func TestRemovalInAnyCapitals(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m, r := withLists(t, stopped, map[string]string{
			roster.WhitelistFile: `[{"uuid":"` + roster.OfflineUUID("Notch") + `","name":"Notch"}]`,
			roster.KnownFile:     cached(roster.OfflineUUID("Notch"), "Notch", future),
		})
		_, err := r.changePlayers(api.PlayerChange{Name: "nOTCH", Action: api.WhitelistRemove})
		must(t, err)
		m.wantAccounts(roster.WhitelistFile)
	})
}

// The account that the commands reach is looked at again just before each one.
func TestOfflineLosesTheNameMeanwhile(t *testing.T) {
	t.Parallel()
	m, r := offlineServerWith(t, false, roster.OfflineUUID("Notch"))
	job, err := r.d.planPlayers([]api.PlayerChange{offlineTo("Notch", api.Op)})
	must(t, err)
	m.writeList(roster.KnownFile, cached(roster.OfflineUUID("NOTCH"), "NOTCH", future))
	report := &playersReport{emit: func(api.Progress) {}}
	op := &operation{ctx: t.Context()}
	_ = r.d.changeEach(op, "ana", job, report)
	if len(report.failed) != 1 || slices.ContainsFunc(r.commanded(), func(c string) bool { return strings.HasPrefix(c, "op ") }) {
		t.Errorf("failed %v, commands %q", report.failed, r.commanded())
	}
}

// Taking out the account of Mojang once the offline one has its place, as the tab may ask for,
// is nothing more to do: neither a failure nor the removal of the offline one.
func TestOfflineAndThenRemovalOfMojangs(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		for _, first := range []string{api.WhitelistAdd, api.Op} {
			m, r := offlineServerWith(t, stopped, mojangsNotch)
			ch := r.withRestart(offlineTo("Notch", first), api.PlayerChange{Name: "Notch", Action: api.WhitelistRemove})
			must(t, (<-ch).err)
			m.wantAccounts(roster.WhitelistFile, roster.OfflineUUID("Notch"), roster.OfflineUUID("notch"))
		}
	})
}

// If the offline account does not take that place, because it had one, that of Mojang is still
// there, and its removal counts.
func TestRemovalOfMojangsWithBothInTheList(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		both := `[{"uuid":"` + mojangsNotch + `","name":"Notch"},{"uuid":"` + roster.OfflineUUID("Notch") + `","name":"Notch"}]`
		_, r := withLists(t, stopped, map[string]string{
			roster.WhitelistFile: both,
			roster.KnownFile:     cached(mojangsNotch, "Notch", future),
			"server.properties":  "online-mode=false\nwhite-list=true\n",
		})
		remove := api.PlayerChange{Name: "Notch", Action: api.WhitelistRemove}
		for _, first := range []string{api.WhitelistAdd, api.Op} {
			if plan := r.playersPlan(offlineTo("Notch", first), remove); !slices.Contains(plan.Changes, remove) {
				t.Errorf("%s: the removal is lost: %+v", first, plan)
			}
		}
	})
}

// Who has joined is made an administrator with /op, which leaves the other one where it is.
func TestDeopAfterOpOfWhoHasJoined(t *testing.T) {
	t.Parallel()
	m, r := offlineServerWith(t, false, roster.OfflineUUID("Notch"))
	m.writeList(roster.OpsFile, `[{"uuid":"`+mojangsNotch+`","name":"Notch","level":4}]`)
	deop := api.PlayerChange{Name: "Notch", Action: api.Deop}
	if plan := r.playersPlan(offlineTo("Notch", api.Op), deop); !slices.Contains(plan.Changes, deop) {
		t.Errorf("the removal is lost: %+v", plan)
	}
}

// The account that gives its place may be in the lists under a name that it had before.
func TestOfflineTakesThePlaceOfAnOlderName(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m, r := offlineServer(t, stopped)
		older := `{"uuid":"` + mojangsNotch + `","name":"Older","level":4}`
		m.writeList(roster.WhitelistFile, "["+older+"]")
		m.writeList(roster.OpsFile, "["+older+"]")
		must(t, (<-r.withRestart(offlineTo("Notch", api.Op), api.PlayerChange{Name: "Notch", Action: api.Deop},
			api.PlayerChange{Name: "Notch", Action: api.WhitelistRemove})).err)
		m.wantAccounts(roster.OpsFile, roster.OfflineUUID("Notch"))
		m.wantAccounts(roster.WhitelistFile, roster.OfflineUUID("Notch"))
	})
}
