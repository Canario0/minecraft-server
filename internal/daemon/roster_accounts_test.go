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
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/roster"
)

const (
	past   = "2020-01-01 00:00:00 +0000"
	future = "2099-01-01 00:00:00 +0000"
)

// fakeProfiles is who has each name now, for the fake server.
const fakeProfiles = "profiles.json"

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
		want := []api.Player{{Name: "After", UUID: "1", Listed: true, Level: 4, Banned: true, BanReason: "x"}}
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
	if ops := m.ops(); len(ops) != 2 || ops[0].UUID != "former" || ops[0].Level != 4 || ops[1].UUID != "now" || ops[1].Level != 1 {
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
	if why := wantFailed(t, err, "Ana"); why[0].Key != "players.other_has" {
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
	m.writeList(roster.KnownFile, cached("1", "Ana", future))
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

func change(name, action string) api.PlayerChange {
	return api.PlayerChange{Name: name, Action: action}
}

// The lists may have somebody else under that name, so Minecraft is asked, and what it does
// not change is done if the files show it.
func TestOnlyMinecraftKnowsWhoItIs(t *testing.T) {
	t.Parallel()
	files := func() map[string]string {
		return map[string]string{
			roster.OpsFile:       `[{"uuid":"1","name":"Ana","level":4}]`,
			roster.WhitelistFile: `[{"uuid":"1","name":"Ana"}]`,
			roster.BansFile:      `[{"uuid":"1","name":"Ana","reason":"old","expires":"forever"}]`,
			roster.KnownFile:     cached("1", "Ana", past),
		}
	}
	for _, tt := range []struct {
		change api.PlayerChange
		said   string
		sent   string
	}{
		{change("Ana", api.WhitelistAdd), "players.did_whitelist_add Ana", "whitelist add Ana"},
		{change("Ana", api.Ban), "players.did_ban Ana", "ban Ana"},
		{opTo("Ana", 0), "players.did_op Ana 4", "op Ana"},
	} {
		m, r := withLists(t, false, files())
		if plan := r.playersPlan(tt.change); plan.Same != nil || len(plan.Changes) != 1 || plan.Restart {
			t.Errorf("%s: plan %+v", tt.sent, plan)
		}
		ps, err := r.changePlayers(tt.change)
		if err != nil || !slices.Equal(did(ps), []string{tt.said}) || !slices.Equal(r.commanded(), []string{tt.sent}) {
			t.Errorf("%s: said %q, %v, sent %q", tt.sent, did(ps), err, r.commanded())
		}
		m.wantLevels("Ana=4")
		if plan := r.playersPlan(tt.change); !slices.Equal(plan.Same, []string{"Ana"}) {
			t.Errorf("%s: once it is known: %+v", tt.sent, plan)
		}
	}
}

// Minecraft finds the account of After, which the lists have as Before.
func TestAnotherNameThatOnlyMinecraftKnows(t *testing.T) {
	t.Parallel()
	setUp := func(expires string) (*machine, *running) {
		return withLists(t, false, map[string]string{
			roster.OpsFile:       `[{"uuid":"1","name":"Before","level":4}]`,
			roster.WhitelistFile: `[{"uuid":"1","name":"Before"}]`,
			roster.BansFile:      fmt.Sprintf(`[{"uuid":"1","name":"Before","reason":"old","expires":%q}]`, expires),
			fakeProfiles:         `[{"uuid":"1","name":"After"}]`,
		})
	}
	m, r := setUp("forever")
	removals := []api.PlayerChange{change("After", api.Deop), change("After", api.WhitelistRemove), change("After", api.Pardon)}
	if plan := r.playersPlan(removals...); plan.Same != nil || len(plan.Changes) != 3 {
		t.Errorf("plan %+v", plan)
	}
	ps, err := r.changePlayers(removals...)
	if err != nil || !slices.Equal(did(ps), []string{"players.did_deop After", "players.did_whitelist_remove After", "players.did_pardon After"}) {
		t.Errorf("said %q, %v", did(ps), err)
	}
	m.wantLevels()
	m.wantListed()
	if r.player("After").Banned {
		t.Error("still banned")
	}

	m, r = setUp(future)
	ps, err = r.changePlayers(change("After", api.Ban), opTo("After", 0))
	if err != nil || !slices.Equal(did(ps), []string{"players.did_ban After", "players.did_op After 4"}) {
		t.Errorf("said %q, %v", did(ps), err)
	}
	m.wantLevels("Before=4") // /op does nothing to who is one, and that is not taken back
	if bans, err := roster.Bans(m.p.ServerDir); err != nil || len(bans) != 1 || !bans[0].Ends().IsZero() {
		t.Errorf("bans %+v, %v", bans, err)
	}

	// The level is there already: no restart.
	m, r = setUp("forever")
	before := r.d.sup.Snapshot().PID
	got := <-r.withRestart(opTo("After", 4))
	if got.err != nil || !slices.Equal(did(got.ps), []string{"players.did_op After 4"}) || r.d.sup.Snapshot().PID != before {
		t.Errorf("said %q, %v", did(got.ps), got.err)
	}
	m.wantListed("Before")

	m, r = setUp("forever")
	_, err = r.changePlayers(opTo("After", 2)) // what /op gives, but they have more
	if why := wantFailed(t, err, "After"); why[0].Key != "players.needs_restart" {
		t.Errorf("why %+v", why)
	}
	m.wantLevels("Before=4")
}

// The lists have the former holder of the name.
func TestLevelOfWhoHasTheNameNow(t *testing.T) {
	t.Parallel()
	m, r := withLists(t, false, map[string]string{
		roster.OpsFile:       `[{"uuid":"former","name":"Ana","level":1}]`,
		roster.WhitelistFile: `[{"uuid":"former","name":"Ana"}]`,
		fakeProfiles:         `[{"uuid":"now","name":"Ana"}]`,
	})
	got := <-r.withRestart(opTo("Ana", 3))
	must(t, got.err)
	if ops := m.ops(); len(ops) != 2 || ops[0].UUID != "former" || ops[0].Level != 1 || ops[1].UUID != "now" || ops[1].Level != 3 {
		t.Errorf("%+v", ops)
	}
	list, err := roster.Whitelist(m.p.ServerDir)
	if err != nil || !slices.Equal(list, []roster.Entry{{UUID: "former", Name: "Ana"}}) {
		t.Errorf("whitelist %+v, %v", list, err)
	}
}

func TestATypoIsAnError(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		m := newMachine(t)
		m.o.rosterWait = 100 * time.Millisecond
		m.install()
		m.whitelistOff()
		m.fakeAlso("FAKE_UNKNOWN=Nobody")
		want := "players.not_seen"
		if stopped {
			m.saveState(stoppedNow(t))
			want = "players.start_first"
		}
		r := m.boot()
		if !stopped {
			r.until("running")
		}
		for _, action := range []string{api.WhitelistAdd, api.WhitelistRemove, api.Op, api.Deop, api.Ban, api.Pardon} {
			c := change("Nobody", action)
			if plan := r.playersPlan(c); plan.Same != nil || !slices.Equal(plan.Changes, []api.PlayerChange{c}) {
				t.Errorf("%s: plan %+v", action, plan)
			}
			ps, err := r.changePlayers(c)
			if len(ps) != 0 || err == nil {
				t.Errorf("%s: said %q, %v", action, did(ps), err)
				continue
			}
			why := wantFailed(t, err, "Nobody")
			if why[0].Key != want || !stopped && why[0].Args[0] != "That player does not exist" {
				t.Errorf("%s: why %+v", action, why)
			}
		}
	})
}

// With Minecraft stopped, who a list has is who it says.
func TestStoppedTheListsSayWhoItIs(t *testing.T) {
	t.Parallel()
	m, r := withLists(t, true, map[string]string{
		roster.WhitelistFile: `[{"uuid":"1","name":"Ana"}]`,
		roster.BansFile:      `[{"uuid":"2","name":"Luis"}]`,
	})
	same := r.playersPlan(change("Ana", api.WhitelistAdd), change("Luis", api.Ban), change("Luis", api.Deop))
	if !slices.Equal(same.Same, []string{"Ana", "Luis"}) || len(same.Changes) != 0 {
		t.Errorf("plan %+v", same)
	}
	_, err := r.changePlayers(opTo("Ana", 1), change("Luis", api.Pardon))
	must(t, err)
	m.wantLevels("Ana=1")
	if r.player("Luis").Banned {
		t.Error("still banned")
	}
}

// Eva is in the lists as Ana, which is the name of somebody else now.
func TestNobodyLosesWhatIsOfTheirOldName(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		eva := `[{"uuid":"1","name":"Ana","level":4}]`
		m, r := withLists(t, stopped, map[string]string{
			roster.OpsFile: eva, roster.WhitelistFile: eva, roster.BansFile: eva,
			roster.KnownFile: fmt.Sprintf(`[{"uuid":"1","name":"Eva","expiresOn":%q},{"uuid":"2","name":"Ana","expiresOn":%[1]q}]`, future),
		})
		ps, err := r.changePlayers(change("Ana", api.Deop), change("Ana", api.WhitelistRemove), change("Ana", api.Pardon))
		if err != nil || !slices.Equal(did(ps), []string{"players.same Ana"}) {
			t.Errorf("said %q, %v", did(ps), err)
		}
		got := <-r.withRestart(opTo("Ana", 1))
		must(t, got.err)
		if ops := m.ops(); len(ops) != 2 || ops[0].Level != 4 || ops[1].UUID != "2" || ops[1].Level != 1 {
			t.Errorf("%+v", ops)
		}
		if p := r.player("Eva"); p.Level != 4 || !p.Listed || !p.Banned {
			t.Errorf("%+v", p)
		}
		must(t, func() error { _, err := r.changePlayers(change("Eva", api.Deop)); return err }())
		if ops := m.ops(); len(ops) != 1 || ops[0].UUID != "2" {
			t.Errorf("without Eva: %+v", ops)
		}
	})
}

// uncertain is a server where only Minecraft knows that Before is After now.
func uncertain(t *testing.T) *machine {
	t.Helper()
	m := newMachine(t)
	m.o.rosterWait, m.o.maxReply = 100*time.Millisecond, 50*time.Millisecond
	m.install()
	m.whitelistOff()
	m.writeList(roster.OpsFile, `[{"uuid":"1","name":"Before","level":4}]`)
	m.writeList(roster.WhitelistFile, `[{"uuid":"1","name":"Before"}]`)
	m.writeList(fakeProfiles, `[{"uuid":"1","name":"After"}]`)
	return m
}

func TestWhatIsNotSeenIsNotUndoneIfTheyMayHaveHadIt(t *testing.T) {
	t.Parallel()
	for level, want := range map[int]string{0: "players.may_be_op", 3: "players.may_be_listed"} {
		for _, cache := range []string{"[]", cached("1", "Before", future)} { // or the name that they had
			m := uncertain(t)
			m.writeList(roster.KnownFile, cache)
			r := m.boot()
			r.until("running")
			release := r.holdMinecraft(m)
			got := <-r.withRestart(opTo("After", level))
			release()
			if why := wantFailed(t, got.err, "After"); why[0].Key != want {
				t.Errorf("level %d, %s: why %+v", level, cache, why)
			}
			_, err := r.Command(t.Context(), "log done") // after anything sent before
			must(t, err)
			m.wantLevels("Before=4")
			m.wantListed("Before")
		}
	}
}

// Any line of the server may be taken for the answer, so it does not say that it is over.
func TestTheWarningGoesWithTheAnswer(t *testing.T) {
	t.Parallel()
	m := uncertain(t)
	m.o.rosterWait, m.o.maxReply = time.Second, time.Second
	m.fakeAlso("FAKE_UNKNOWN=Nobody")
	r := m.boot()
	r.until("running")
	for level, want := range map[int]string{0: "players.may_be_op", 3: "players.may_be_listed"} {
		got := <-r.withRestart(opTo("Nobody", level))
		why := wantFailed(t, got.err, "Nobody")
		if why[0].Key != want {
			t.Errorf("level %d: why %+v", level, why)
			continue
		}
		if inner, _ := i18n.Embedded(why[0].Args[0]); len(inner) != 1 || inner[0].Key != "players.not_seen" || inner[0].Args[0] != "That player does not exist" {
			t.Errorf("level %d: the answer %+v", level, inner)
		}
	}
}

// Each account has a row, and the one that the commands do not reach says so. What they take
// away of the other is done, whatever that one keeps.
func TestTwoAccountsWithAName(t *testing.T) {
	t.Parallel()
	m, r := withLists(t, false, map[string]string{
		roster.OpsFile:   `[{"uuid":"former","name":"Ana","level":4},{"uuid":"now","name":"Ana","level":2}]`,
		roster.KnownFile: cached("now", "Ana", future),
	})
	want := []api.Player{{Name: "Ana", UUID: "now", Level: 2}, {Name: "Ana", UUID: "former", Other: true, Level: 4}}
	if got := r.roster().Players; !slices.Equal(got, want) {
		t.Errorf("players %+v", got)
	}
	plan := r.playersPlan(api.PlayerChange{Name: "Ana", Action: api.Deop})
	if !slices.ContainsFunc(plan.Warnings, func(w i18n.Message) bool { return w.Key == "players.other_stays" }) {
		t.Errorf("nothing said of the other one: %+v", plan.Warnings)
	}
	ps, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Deop})
	if err != nil || !slices.Equal(did(ps), []string{"players.did_deop Ana"}) {
		t.Errorf("said %q, %v", did(ps), err)
	}
	if ops := m.ops(); len(ops) != 1 || ops[0].UUID != "former" {
		t.Errorf("administrators %+v", ops)
	}
	_, err = r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Deop})
	if why := wantFailed(t, err, "Ana"); why[0].Key != "players.other_has" {
		t.Errorf("why %+v", why)
	}
}
