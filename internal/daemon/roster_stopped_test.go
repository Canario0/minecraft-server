// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

// applied is how some changes of players ended.
type applied struct {
	ps  []api.Progress
	err error
}

// withRestart applies changes in the background, agreeing to a restart.
func (r *running) withRestart(changes ...api.PlayerChange) <-chan applied {
	done := make(chan applied, 1)
	go func() {
		var a applied
		a.err = r.ApplyPlayers(r.t.Context(), api.ApplyPlayersRequest{ID: "p-1", Changes: changes, Restart: true}, func(p api.Progress) { a.ps = append(a.ps, p) })
		done <- a
	}()
	return done
}

func opTo(name string, level int) api.PlayerChange {
	return api.PlayerChange{Name: name, Action: api.Op, Level: level}
}

func (m *machine) whitelistOff() {
	m.t.Helper()
	m.replaceProperty("white-list=true", "white-list=false")
}

// wantLevels checks who is in ops.json, as NAME=LEVEL.
func (m *machine) wantLevels(want ...string) {
	m.t.Helper()
	ops, err := roster.Ops(m.p.ServerDir)
	must(m.t, err)
	var got []string
	for _, op := range ops {
		got = append(got, fmt.Sprintf("%s=%d", op.Name, op.Level))
		if op.UUID == "" {
			m.t.Errorf("%s has no account", op.Name)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		m.t.Errorf("administrators %q, want %q", got, want)
	}
}

func (m *machine) wantListed(want ...string) {
	m.t.Helper()
	list, err := roster.Whitelist(m.p.ServerDir)
	must(m.t, err)
	var got []string
	for _, e := range list {
		got = append(got, e.Name)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		m.t.Errorf("whitelist %q, want %q", got, want)
	}
}

func TestLevelsInOneRestart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeList(roster.OpsFile, `[{"uuid":"2","name":"Luis","level":4,"bypassesPlayerLimit":true}]`)
	r := m.boot()
	r.until("running")
	changes := []api.PlayerChange{opTo("Ana", 1), opTo("luis", 3), opTo("Eva", 0), {Name: "Zoe", Action: api.WhitelistAdd}}
	_, err := r.changePlayers(changes...)
	wantKey(t, err, "players.needs_restart")
	if sent := r.commanded(); sent != nil {
		t.Errorf("without agreeing it sent %q", sent)
	}

	before := r.d.sup.Snapshot().PID
	got := <-r.withRestart(changes...)
	must(t, got.err)
	want := []string{
		"players.did_whitelist_add Ana", "players.did_whitelist_add Luis", "players.did_whitelist_add Eva", "players.did_op Eva 2",
		"players.did_whitelist_add Zoe", "update.stopping", "players.did_op Ana 1", "players.did_op Luis 3", "update.starting", "players.restarted",
	}
	if !slices.Equal(did(got.ps), want) {
		t.Errorf("said %q\nwant %q", did(got.ps), want)
	}
	sent := []string{"whitelist add Ana", "whitelist add Luis", "whitelist add Eva", "op Eva", "whitelist add Zoe"}
	if got := r.commanded(); !slices.Equal(got, sent) {
		t.Errorf("sent %q", got)
	}
	if now := r.status(); now.Phase != "running" || r.d.sup.Snapshot().PID == before || m.stops() != 1 {
		t.Errorf("%+v, after %d stops", now, m.stops())
	}
	m.wantLevels("Ana=1", "Eva=2", "Luis=3")
	if data, err := os.ReadFile(filepath.Join(m.p.ServerDir, roster.OpsFile)); err != nil || !strings.Contains(string(data), `"bypassesPlayerLimit": true`) {
		t.Errorf("the rest of the entry is lost: %s, %v", data, err)
	}
	_, err = r.changePlayers(opTo("Zoe", 0)) // Minecraft writes what it holds
	must(t, err)
	m.wantLevels("Ana=1", "Eva=2", "Luis=3", "Zoe=2")
}

func TestLevelOfAnAccountToLookFor(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.rosterWait = 200 * time.Millisecond
	m.install()
	m.whitelistOff()
	m.fakeAlso("FAKE_UNKNOWN=Nobody")
	r := m.boot()
	r.until("running")
	before := r.d.sup.Snapshot().PID
	got := <-r.withRestart(opTo("Nobody", 1), api.PlayerChange{Name: "Luis", Action: api.Ban})
	if why := wantFailed(t, got.err, "Nobody"); why[0].Key != "players.not_seen" {
		t.Errorf("why %+v", why)
	}
	if r.d.sup.Snapshot().PID != before {
		t.Error("a restart for no level")
	}
	m.wantLevels()
	m.wantListed()

	got = <-r.withRestart(opTo("Nobody", 1), opTo("Ana", 1), api.PlayerChange{Name: "Ana", Action: api.Kick})
	wantFailed(t, got.err, "Nobody", "Ana") // she does not play, and gets her level
	if r.d.sup.Snapshot().PID == before || r.status().Phase != "running" {
		t.Error("no restart")
	}
	m.wantLevels("Ana=1")
	m.wantListed()
}

func TestLateLookForAnAccount(t *testing.T) {
	t.Parallel()
	m, r := lateOp(t, 50*time.Millisecond, "normal")
	release := r.holdMinecraft(m)
	got := <-r.withRestart(opTo("Ana", 1))
	release()
	if why := wantFailed(t, got.err, "Ana"); why[0].Key != "players.no_answer" {
		t.Errorf("why %+v", why)
	}
	if sent := r.commanded(); !slices.Equal(sent, []string{"whitelist add Ana", "whitelist remove Ana"}) {
		t.Errorf("sent %q", sent)
	}
	_, err := r.Command(t.Context(), "log done") // after those
	must(t, err)
	m.wantListed()
	m.wantLevels()
}

func TestCancelledRestartGivesNoLevel(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m, "Eva")
	m.whitelistOff()
	m.writeList(roster.OpsFile, `[{"uuid":"2","name":"Luis","level":4}]`)
	m.writeConfig("[server]\nwarn_players = \"" + forEver + "\"\n[ui]\nlanguage = \"en\"\n")
	r := m.boot()
	r.until("running")
	r.free()
	before := r.d.sup.Snapshot().PID
	done := r.withRestart(opTo("Ana", 1), opTo("Luis", 1), api.PlayerChange{Name: "Pepe", Action: api.Ban})
	if op := warning(t, r); op.Name != opPlayers || !op.Cancellable {
		t.Errorf("%+v", op)
	}
	m.wantLevels("Luis=4")
	m.wantListed()
	must(t, r.Cancel(t.Context(), "p-1"))
	got := <-done
	wantKey(t, got.err, keyCancelled)
	if !slices.Equal(did(got.ps), []string{"players.did_ban Pepe"}) || !r.player("Pepe").Banned {
		t.Errorf("said %q", did(got.ps))
	}
	m.wantLevels("Luis=4")
	m.wantTold("[Server] The server will restart in 1000 seconds", "[Server] Cancelled: the server will not restart")
	if r.d.sup.Snapshot().PID != before || r.status().Phase != "running" {
		t.Error("it did not go on")
	}
}

// duringCountdown changes levels, does what the game does meanwhile, and lets it end.
func duringCountdown(t *testing.T, ops string, meanwhile func(*machine, *running), changes ...api.PlayerChange) (*machine, *running, applied) {
	t.Helper()
	m := newMachine(t)
	g := newGame(t, m, "Eva")
	m.writeList(roster.OpsFile, ops)
	m.writeConfig("[server]\nwarn_players = \"" + forEver + "\"\n")
	r := m.boot()
	r.until("running")
	r.free()
	before := r.d.sup.Snapshot().PID
	done := r.withRestart(changes...)
	warning(t, r)
	meanwhile(m, r)
	g.have()
	got := <-done
	if r.d.sup.Snapshot().PID == before || r.status().Phase != "running" {
		t.Errorf("it did not start again: %+v", r.status())
	}
	return m, r, got
}

func TestLevelsKeepWhatTheGameChanged(t *testing.T) {
	t.Parallel()
	m, _, got := duringCountdown(t, `[{"uuid":"2","name":"Luis","level":4},{"uuid":"3","name":"Pepe","level":4},{"uuid":"4","name":"Max","level":4}]`,
		func(_ *machine, r *running) {
			for _, line := range []string{"deop Luis", "deop Max", "op Zoe", "op Ana"} {
				_, err := r.Command(t.Context(), line)
				must(t, err)
			}
		}, opTo("Luis", 1), opTo("Pepe", 3), opTo("Ana", 1))
	if why := wantFailed(t, got.err, "Luis"); why[0].Key != "players.no_longer_op" {
		t.Errorf("why %+v", why)
	}
	m.wantLevels("Ana=1", "Pepe=3", "Zoe=2")
}

func TestBrokenOpsStillStarts(t *testing.T) {
	t.Parallel()
	_, _, got := duringCountdown(t, `[{"uuid":"2","name":"Luis","level":4}]`,
		func(m *machine, _ *running) { m.writeList(roster.OpsFile, `[{"name":`) }, opTo("Luis", 1), opTo("Ana", 1))
	for _, why := range wantFailed(t, got.err, "Luis", "Ana") {
		if why.Key != "players.unreadable" {
			t.Errorf("why %+v", why)
		}
	}
}

func TestLevelTakenBackByALaterChange(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeList(roster.OpsFile, `[{"uuid":"2","name":"Luis","level":4}]`)
	r := m.boot()
	r.until("running")
	_, err := r.changePlayers(opTo("Luis", 1), api.PlayerChange{Name: "Luis", Action: api.Deop}, opTo("Ana", 1), api.PlayerChange{Name: "Ana", Action: api.Deop})
	must(t, err)
	if slices.Contains(r.commanded(), "op Ana") {
		t.Error("she was an administrator for a moment")
	}
	m.wantLevels()
}

// duringBan applies changes, one of which is to ban Pepe, and does meanwhile while Minecraft
// has not done it yet. Nobody is warned.
func duringBan(t *testing.T, meanwhile func(*machine, *running), changes ...api.PlayerChange) (*machine, *running, applied) {
	t.Helper()
	m := newMachine(t)
	m.o.rosterWait, m.o.maxReply = 2*time.Second, 50*time.Millisecond
	m.install()
	m.whitelistOff()
	m.writeList(roster.OpsFile, `[{"uuid":"2","name":"Luis","level":4}]`)
	m.writeList(roster.KnownFile, `[{"uuid":"a","name":"A_1","expiresOn":"2099-01-01 00:00:00 +0000"},{"uuid":"b","name":"B_2","expiresOn":"2099-01-01 00:00:00 +0000"},{"uuid":"c","name":"C_3","expiresOn":"2099-01-01 00:00:00 +0000"},{"uuid":"d","name":"D_4","expiresOn":"2099-01-01 00:00:00 +0000"},{"uuid":"e","name":"E_5","expiresOn":"2099-01-01 00:00:00 +0000"}]`)
	r := m.boot()
	r.until("running")
	release := r.holdMinecraft(m)
	done := r.withRestart(changes...)
	eventually(t, "the ban", func() bool { return slices.Contains(r.commanded(), "ban Pepe") })
	meanwhile(m, r)
	release()
	return m, r, <-done
}

var banPepe = api.PlayerChange{Name: "Pepe", Action: api.Ban}

func TestNoLevelForWhoLostItBeforeTheCountdown(t *testing.T) {
	t.Parallel()
	// Written, and not asked of Minecraft: it would do it after the ban, maybe too late.
	deop := func(m *machine, _ *running) { m.writeList(roster.OpsFile, `[]`) }
	for _, changes := range [][]api.PlayerChange{{opTo("Luis", 1), banPepe}, {banPepe, opTo("Luis", 1)}} {
		m, _, got := duringBan(t, deop, changes...)
		if got.err == nil {
			t.Errorf("%+v: said %q", changes, did(got.ps))
		} else if why := wantFailed(t, got.err, "Luis"); why[0].Key != "players.no_longer_op" {
			t.Errorf("why %+v", why)
		}
		m.wantLevels()
		if m.stops() != 0 {
			t.Error("a restart for no level")
		}
	}
	m, _, got := duringBan(t, func(*machine, *running) {}, banPepe, api.PlayerChange{Name: "Luis", Action: api.Deop}, opTo("Luis", 1))
	must(t, got.err) // the request itself took it away
	m.wantLevels("Luis=1")
}

func TestFailedLevelsInTheirOrder(t *testing.T) {
	t.Parallel()
	_, _, got := duringBan(t, func(m *machine, _ *running) { m.writeList(roster.OpsFile, `[{"name":`) },
		opTo("C_3", 1), opTo("A_1", 1), opTo("E_5", 1), opTo("B_2", 1), opTo("D_4", 1), banPepe)
	wantFailed(t, got.err, "C_3", "A_1", "E_5", "B_2", "D_4")
}

// wantForced checks that a force replaced the operation, and that Minecraft stays stopped.
func (r *running) wantForced(m *machine, done <-chan applied) {
	r.t.Helper()
	wantKey(r.t, (<-done).err, keyReplaced)
	r.free()
	if st := r.status(); st.Phase != "stopped" || !m.state().Get().StoppedOnPurpose {
		r.t.Errorf("it does not stay stopped: %+v", st)
	}
}

func (r *running) force() {
	r.t.Helper()
	must(r.t, r.Kill(r.t.Context(), api.KillOptions{Started: r.status().Started}))
}

func TestForceKeepsMinecraftStopped(t *testing.T) {
	t.Parallel()
	setUp := func(t *testing.T, more ...func(*machine)) (*machine, *running) {
		t.Parallel()
		m := newMachine(t)
		m.o.rosterWait = time.Second
		newGame(t, m, "Eva")
		m.writeConfig("[server]\nwarn_players = \"" + forEver + "\"\n")
		m.whitelistOff()
		m.writeList(roster.OpsFile, `[{"uuid":"2","name":"Luis","level":4}]`)
		m.writeList(roster.KnownFile, `[{"uuid":"1","name":"Ana","expiresOn":"2099-01-01 00:00:00 +0000"}]`)
		for _, f := range more {
			f(m)
		}
		r := m.boot()
		r.until("running")
		r.free()
		return m, r
	}
	t.Run("in the console phase", func(t *testing.T) {
		m, r := setUp(t)
		r.holdMinecraft(m)
		done := r.withRestart(opTo("Luis", 1), banPepe)
		eventually(t, "the ban", func() bool { return slices.Contains(r.commanded(), "ban Pepe") })
		r.force()
		r.wantForced(m, done)
		m.wantLevels("Luis=4")
	})
	t.Run("in the countdown", func(t *testing.T) {
		m, r := setUp(t)
		done := r.withRestart(opTo("Luis", 1))
		warning(t, r)
		r.force()
		r.wantForced(m, done)
		m.wantLevels("Luis=4")
	})
	t.Run("during the stop", func(t *testing.T) {
		m, r := setUp(t, func(m *machine) { m.game.have(); m.fake("slow-stop", "0s") })
		must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "hold.world"), nil, 0o644))
		done := r.withRestart(opTo("Luis", 1))
		r.until("stopping")
		r.force()
		r.wantForced(m, done)
		m.wantLevels("Luis=4")
	})
	t.Run("after Java ended", func(t *testing.T) {
		writing, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		m, r := setUp(t, func(m *machine) {
			m.game.have()
			m.o.writeState = func(path string, data []byte, mode os.FileMode) error {
				if strings.Contains(string(data), "op Luis 1") { // that level is in its file
					once.Do(func() { close(writing); <-release })
				}
				return fsutil.WriteAtomic(path, data, mode)
			}
		})
		started := r.status().Started
		done := r.withRestart(opTo("Luis", 1), opTo("Ana", 1))
		select {
		case <-writing:
		case <-time.After(patience):
			testutil.Stuck(t, "the first level")
		}
		forced := make(chan error, 1)
		go func() { forced <- r.Kill(t.Context(), api.KillOptions{Started: started}) }()
		select {
		case err := <-forced: // refused
			close(release)
			t.Errorf("force: %v", err)
			<-done
			return
		case <-time.After(300 * time.Millisecond): // it waits for the operation
		}
		close(release)
		must(t, <-forced)
		r.wantForced(m, done)
		m.wantLevels("Luis=1")
	})
}

func TestServiceStopsBeforeTheLevels(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.fake("slow-stop", "0s")
	m.writeList(roster.OpsFile, `[{"uuid":"2","name":"Luis","level":4}]`)
	r := m.boot()
	r.until("running")
	hold := filepath.Join(m.p.ServerDir, "hold.world")
	must(t, os.WriteFile(hold, nil, 0o644))
	done := r.withRestart(opTo("Luis", 1))
	r.until("stopping")
	r.stop()
	<-done
	must(t, os.Remove(hold))
	r.shutdown()
	m.wantLevels("Luis=4")
	m.fake("", "")
	m.boot().until("running")
	m.wantLevels("Luis=4")
}

func TestStoppedChanges(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	m.writeList(roster.KnownFile, `[{"uuid":"1","name":"Ana","expiresOn":"2099-01-01 00:00:00 +0000"},{"name":"Ghost","expiresOn":"2099-01-01 00:00:00 +0000"}]`)
	r := m.boot()
	for _, tt := range []struct {
		change api.PlayerChange
		said   []string
	}{
		{opTo("ana", 0), []string{"players.did_whitelist_add Ana", "players.did_op Ana 2"}},
		{opTo("ana", 1), []string{"players.did_op Ana 1"}},
		{api.PlayerChange{Name: "ANA", Action: api.Deop}, []string{"players.did_deop Ana"}},
		{api.PlayerChange{Name: "ana", Action: api.WhitelistRemove}, []string{"players.did_whitelist_remove Ana"}},
		{api.PlayerChange{Name: "ana", Action: api.WhitelistAdd}, []string{"players.did_whitelist_add Ana"}},
		{api.PlayerChange{Name: "ana", Action: api.WhitelistAdd}, []string{"players.same Ana"}},
		{api.PlayerChange{Name: "ana", Action: api.Ban, Reason: "grief"}, []string{"players.did_ban Ana"}},
	} {
		if plan := r.playersPlan(tt.change); plan.Restart {
			t.Errorf("%+v: a restart", tt.change)
		}
		ps, err := r.changePlayers(tt.change)
		if err != nil || !slices.Equal(did(ps), tt.said) {
			t.Errorf("%+v: %q, %v", tt.change, did(ps), err)
		}
	}
	if p := r.player("Ana"); p != (api.Player{Name: "Ana", Listed: true, Banned: true, BanReason: "grief"}) {
		t.Errorf("%+v", p)
	}
	_, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Pardon})
	if err != nil || r.player("Ana").Banned {
		t.Errorf("pardon: %v", err)
	}
	_, err = r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Ban})
	if p := r.player("Ana"); err != nil || p.BanReason != "Banned by an operator." {
		t.Errorf("without a reason: %+v, %v", p, err)
	}
	for _, action := range []string{api.WhitelistAdd, api.Op, api.Ban} {
		for _, name := range []string{"Nobody", "Ghost"} {
			ps, err := r.changePlayers(api.PlayerChange{Name: name, Action: action}, opTo("Ana", 3), api.PlayerChange{Name: "Ana", Action: api.Deop})
			if why := wantFailed(t, err, name); why[0].Key != "players.start_first" || len(ps) != 2 {
				t.Errorf("%s: %+v, %q", action, why, did(ps))
			}
		}
	}
	for _, action := range []string{api.WhitelistRemove, api.Deop, api.Pardon} {
		if ps, err := r.changePlayers(api.PlayerChange{Name: "Nobody", Action: action}); err != nil || !slices.Equal(did(ps), []string{"players.same Nobody"}) {
			t.Errorf("%s: %q, %v", action, did(ps), err)
		}
	}
	_, err = r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Kick})
	if why := wantFailed(t, err, "Ana"); why[0].Key != "supervisor.not_running" {
		t.Errorf("why %+v", why)
	}
	if h := r.status().History; r.commanded() != nil || h[0].Action != opPlayers || h[0].Detail != "deop Ana" || h[0].User != me(t) {
		t.Errorf("history %+v", h)
	}

	m.writeList(roster.OpsFile, `[{"name":`)
	_, err = r.changePlayers(opTo("Ana", 1))
	if why := wantFailed(t, err, "Ana"); why[0].Key != "players.unreadable" {
		t.Errorf("why %+v", why)
	}
}

func TestStoppedChangeThatCannotBeWritten(t *testing.T) {
	t.Parallel()
	testutil.NotAsRoot(t)
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	m.writeList(roster.WhitelistFile, `[{"uuid":"1","name":"Ana"}]`)
	r := m.boot()
	must(t, os.Chmod(m.p.ServerDir, 0o555))
	t.Cleanup(func() { os.Chmod(m.p.ServerDir, 0o755) })
	_, err := r.changePlayers(opTo("Ana", 1))
	if why := wantFailed(t, err, "Ana"); why[0].Key != "daemon.cannot_use" {
		t.Errorf("why %+v", why)
	}
	m.wantLevels()
}

func TestStoppedChangesWaitForWhatIsUnfinished(t *testing.T) {
	t.Parallel()
	for key, unfinished := range map[string]func(*state.State){
		"backup.restore_unfinished": func(s *state.State) { s.Restore = &state.Restore{Backup: "y", Phase: phaseSwapping} },
		"update.unfinished":         func(s *state.State) { s.Change = &state.Change{ID: "x", Kind: opMods, Phase: changeStuck} },
	} {
		m := newMachine(t)
		m.install()
		m.saveState(stoppedNow(t))
		m.writeList(roster.KnownFile, `[{"uuid":"1","name":"Ana","expiresOn":"2099-01-01 00:00:00 +0000"}]`)
		r := m.boot()
		must(t, r.d.state.Update(unfinished))
		_, err := r.changePlayers(opTo("Ana", 1))
		wantKey(t, err, key)
		m.wantLevels()
	}
}

func TestAccountIsTheMostRecent(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	m.writeList(roster.WhitelistFile, `[{"uuid":"old","name":"Ana"}]`)
	m.writeList(roster.KnownFile, `[{"uuid":"new","name":"Ana","expiresOn":"2099-01-01 00:00:00 +0000"},{"uuid":"older","name":"Ana","expiresOn":"2099-01-01 00:00:00 +0000"}]`)
	r := m.boot()
	_, err := r.changePlayers(opTo("Ana", 1))
	must(t, err)
	if ops, err := roster.Ops(m.p.ServerDir); err != nil || len(ops) != 1 || ops[0].UUID != "new" {
		t.Errorf("%+v, %v", ops, err)
	}
}

func TestStoppedOpNeedsServerProperties(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		spoil func(path string) error
		want  []string
	}{
		"absent":     {os.Remove, []string{"Ana=4"}},
		"unreadable": {func(path string) error { os.Remove(path); return os.Mkdir(path, 0o755) }, nil},
	} {
		m := newMachine(t)
		m.install()
		m.saveState(stoppedNow(t))
		m.writeList(roster.KnownFile, `[{"uuid":"1","name":"Ana","expiresOn":"2099-01-01 00:00:00 +0000"}]`)
		r := m.boot()
		must(t, tt.spoil(filepath.Join(m.p.ServerDir, "server.properties")))
		if _, err := r.changePlayers(opTo("Ana", 0)); (err == nil) != (tt.want != nil) {
			t.Errorf("%s: %v", name, err)
		}
		m.wantLevels(tt.want...)
	}
}

func TestPlayersBetweenTwoMinecrafts(t *testing.T) {
	t.Parallel()
	m := newMachine(t) // it takes an hour to start again after a crash
	m.install()
	m.writeList(roster.KnownFile, `[{"uuid":"1","name":"Ana","expiresOn":"2099-01-01 00:00:00 +0000"}]`)
	r := m.boot()
	r.until("running")
	kill(t, r.d.sup.Snapshot().PID, syscall.SIGKILL)
	eventually(t, "the crash", func() bool { s := r.d.sup.Snapshot(); return s.PID == 0 && s.Phase == supervisor.Starting })
	_, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.WhitelistAdd})
	wantKey(t, err, "supervisor.not_running")
	m.wantListed()
}

func TestChangeWhileStarting(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.quiet = 5 * time.Millisecond
	m.install()
	m.whitelistOff()
	m.saveState(stoppedNow(t))
	m.writeList(roster.KnownFile, `[{"uuid":"1","name":"Ana","expiresOn":"2099-01-01 00:00:00 +0000"}]`)
	r := m.boot()
	changed := 0
	for i := range 100 {
		m.writeList(roster.OpsFile, `[]`)
		done := make(chan error, 1)
		go func() { _, err := r.changePlayers(opTo("Ana", 0)); done <- err }()
		if i%2 == 0 {
			time.Sleep(time.Duration(i) * 20 * time.Microsecond)
		}
		started := r.Start(t.Context())
		err := <-done
		if started != nil { // the change went first
			wantKey(t, started, "daemon.busy_players")
			must(t, r.Start(t.Context()))
		}
		_, e := r.Command(t.Context(), "op Zoe") // Minecraft writes what it holds
		must(t, e)
		if err == nil {
			changed++
			m.wantLevels("Ana=2", "Zoe=2")
		} else {
			m.wantLevels("Zoe=2")
		}
		must(t, r.Stop(t.Context(), api.StopOptions{}))
	}
	t.Logf("%d of 100 changes were done", changed)
}
