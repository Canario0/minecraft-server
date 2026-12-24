// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

// restarter is an operation that stops Minecraft and starts it again.
type restarter struct {
	name    string
	prepare func(*forcing) // what goes before it, if set
	begin   func(*forcing, func(api.Progress)) error
	files   string         // the step in which it is changing files, if it has one
	start   string         // the step before the start that is part of it, if it has one
	changed func(*forcing) // checks how it ends if it was forced in one of those, or at a launch
	fresh   bool           // there is no server before it
}

// forcing is a server that runs, about to be forced during an operation.
type forcing struct {
	t      *testing.T
	m      *machine
	r      *running
	clock  *clock
	looks  *looks
	backup string            // to restore
	then   map[string]string // the files in it
	before map[string]string // the files when the operation began
	ps     []api.Progress
	err    error
}

func (f *forcing) warned(key string) bool {
	return slices.ContainsFunc(f.ps, func(p api.Progress) bool { return p.Warning.Key == key })
}

func (f *forcing) files() map[string]string { return view(f.t, f.m.p.ServerDir) }

// putBack checks that nothing of an update is left, and that it is no failure of its files.
func (f *forcing) putBack() {
	f.t.Helper()
	wantKey(f.t, f.err, "update.forced", "update.put_back", "daemon.stays_forced")
	sameView(f.t, f.files(), f.before)
	if st := f.m.state().Get(); len(st.Updates.Failed) != 0 || st.Change != nil || f.warned("update.log_tail") {
		f.t.Errorf("failed %q, change %+v, said %s", st.Updates.Failed, st.Change, steps(f.ps))
	}
}

// newMods checks that the new mods stay, and that nothing is said against them.
func (f *forcing) newMods() {
	f.t.Helper()
	must(f.t, f.err)
	if got := f.m.mods(); !slices.Equal(got, []string{"lithium.jar.disabled"}) {
		f.t.Errorf("mods %q", got)
	}
	st := f.m.state().Get()
	if st.ModsFailed != nil || !f.warned("mods.unchecked") || !f.warned("daemon.stays_forced") {
		f.t.Errorf("failure %+v, said %s", st.ModsFailed, steps(f.ps))
	}
	f.m.keptMods()
}

// keptMods checks that a change to mods is noted as done, and not as failed.
func (m *machine) keptMods() {
	m.t.Helper()
	st := m.state().Get()
	if len(st.History) == 0 || !slices.ContainsFunc(st.History, func(e state.Event) bool { return e.Action == opMods }) ||
		slices.ContainsFunc(st.History, func(e state.Event) bool { return e.Action == "mods_failed" }) ||
		st.Change != nil && st.Change.Phase != changeConfirmed {
		m.t.Errorf("history %+v, change %+v", st.History, st.Change)
	}
}

func upgradeForced(f *forcing, on func(api.Progress)) error {
	return f.r.Upgrade(f.t.Context(), api.UpgradeRequest{Version: "26.2", Confirm: "26.2"}, on)
}

func updateForced(f *forcing, on func(api.Progress)) error {
	return f.r.ApplyUpdates(f.t.Context(), api.ApplyRequest{}, on)
}

func modsForced(f *forcing, on func(api.Progress)) error {
	f.r.mark(mods.ActionRemove, "own.jar")
	f.r.mark(mods.ActionDisable, "lithium.jar")
	p, err := f.r.ModsPlan(f.t.Context(), f.r.asked)
	if err != nil {
		return err
	}
	return f.r.ApplyMods(f.t.Context(), api.ApplyModsRequest{Plan: p.ID, Changes: f.r.asked}, on)
}

var restarters = []restarter{
	{
		name:  opRestart,
		begin: func(f *forcing, _ func(api.Progress)) error { return f.r.Restart(f.t.Context(), api.StopOptions{}) },
		changed: func(f *forcing) {
			wantKey(f.t, f.err, keyReplaced)
			sameView(f.t, f.files(), f.before)
		},
	},
	{
		name: opPlayers,
		prepare: func(f *forcing) {
			f.m.writeList(roster.KnownFile, `[{"uuid":"1","name":"Ana","expiresOn":"2099-01-01 00:00:00 +0000"}]`)
			f.m.whitelistOff()
		},
		begin: func(f *forcing, on func(api.Progress)) error {
			return f.r.ApplyPlayers(f.t.Context(), api.ApplyPlayersRequest{Restart: true, Changes: []api.PlayerChange{opTo("Ana", 1)}}, on)
		},
		changed: func(f *forcing) {
			wantKey(f.t, f.err, keyReplaced)
			f.m.wantLevels("Ana=1") // given while Minecraft was stopped
		},
	},
	{name: opUpdate, begin: updateForced, files: "change:replacing:1", start: "change:replaced", changed: (*forcing).putBack},
	{name: opUpgrade, begin: upgradeForced, files: "change:replacing:1", start: "change:replaced", changed: (*forcing).putBack},
	{name: opMods, begin: modsForced, files: "change:replacing:1", start: "change:replaced", changed: (*forcing).newMods},
	{
		name: opRestore,
		begin: func(f *forcing, on func(api.Progress)) error {
			return f.r.Restore(f.t.Context(), api.RestoreRequest{Backup: f.backup}, on)
		},
		files: "swapping:1", start: "starting",
		changed: func(f *forcing) {
			must(f.t, f.err)
			got := f.files()
			for _, file := range []string{"fake.env", "mods-at-start.txt"} { // of the test, which the force may cut
				delete(got, file)
				delete(f.then, file)
			}
			sameView(f.t, got, f.then)
			if !f.warned("daemon.stays_forced") {
				f.t.Errorf("said %s", steps(f.ps))
			}
		},
	},
	{
		name: opDelete, // one that fails
		prepare: func(f *forcing) {
			f.m.o.rename = func(from, to string) error {
				if strings.Contains(to, ".deleting-") {
					return errors.New("no")
				}
				return os.Rename(from, to)
			}
		},
		begin: func(f *forcing, on func(api.Progress)) error {
			return f.r.DeleteServer(f.t.Context(), api.DeleteRequest{Confirm: "confirmar"}, on)
		},
		files: "logs-moved",
		changed: func(f *forcing) {
			if msgs := api.Messages(f.err); len(msgs) != 2 || msgs[1].Key != "daemon.stays_forced" {
				f.t.Errorf("error %+v", msgs)
			}
			sameView(f.t, f.files(), f.before)
		},
	},
	{
		name: opBackup, // an automatic one with stop_server
		begin: func(f *forcing, _ func(api.Progress)) error {
			f.clock.add(25 * time.Hour)
			var ending <-chan struct{}
			eventually(f.t, "the backup", func() bool { ending = f.r.d.ops.ending(); return ending != nil })
			<-ending
			return nil
		},
		files: "copying",
		changed: func(f *forcing) {
			f.r.wantAutomatic(1)
			sameView(f.t, f.files(), f.before)
		},
	},
	{
		name: opSetup, fresh: true,
		begin: func(f *forcing, on func(api.Progress)) error {
			req := request()
			req.Admin, req.Mods = "Ana", []api.ModPick{{Project: "foo"}}
			return f.r.Setup(f.t.Context(), req, on)
		},
		files: "downloading", start: "launching",
		changed: func(f *forcing) {
			must(f.t, f.err)
			must(f.t, instance.Check(f.m.p.ServerDir))
			st := f.m.state().Get()
			if len(f.m.mods()) != 1 || st.ModsFailed != nil || st.PendingAdmin != "Ana" || !f.warned("mods.unchecked") || !f.warned("daemon.stays_forced") {
				f.t.Errorf("mods %q, failure %+v, admin %q, said %s", f.m.mods(), st.ModsFailed, st.PendingAdmin, steps(f.ps))
			}
		},
	},
}

// forceable is a server that runs, ready for op, or none if op makes it.
func forceable(t *testing.T, op restarter, prepare func(*forcing)) *forcing {
	m := newMachine(t)
	f := &forcing{t: t, m: m}
	m.modrinth(lithium1, lithium2)
	m.o.findJava, m.o.saveWait = onlyJava25, 2*time.Second
	m.writeConfig("[server]\nwarn_players = \"1000s\"\nstop_timeout = \"30s\"\n[backups]\nstop_server = true\n")
	m.o.backupWarnings = []time.Duration{0}
	f.clock, f.looks = m.scheduled()
	m.lastAutomatic(m.o.now())
	if op.fresh {
		m.modrinth(setupMod("FoOo0001", "fOoPrj01", "foo", "Foo"))
		prepare(f)
		f.r = m.boot()
		return f
	}
	newGame(t, m)
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "own.jar": modrinthtest.FabricJar("own", "1")})
	m.world("backup")
	if op.prepare != nil {
		op.prepare(f)
	}
	prepare(f)
	f.r = m.settled()
	if op.name == opRestore {
		f.backup = f.r.made(api.BackupRequest{})
		f.then = inArchive(t, m.backupsDir(), f.backup)
		m.world("now")
	}
	return f
}

func (f *forcing) start(op restarter) (done chan struct{}) {
	if !op.fresh {
		f.before = f.files()
	}
	done = make(chan struct{})
	go func() {
		defer close(done)
		f.err = op.begin(f, func(p api.Progress) { f.ps = append(f.ps, p) })
	}()
	return done
}

// reach waits until the operation gets there.
func reach(t *testing.T, what string, there <-chan struct{}) {
	t.Helper()
	select {
	case <-there:
	case <-time.After(patience):
		testutil.Stuck(t, what)
	}
}

// holdsLaunch stops at the next launch of Java once armed, before its process exists, until
// it is released.
func (m *machine) holdsLaunch() (arm func(), reached <-chan struct{}, release func()) {
	var armed atomic.Bool
	in, out := make(chan struct{}), make(chan struct{})
	var once sync.Once
	m.o.launching = func() {
		if armed.CompareAndSwap(true, false) {
			close(in)
			<-out
		}
	}
	return func() { armed.Store(true) }, in, func() { once.Do(func() { close(out) }) }
}

// forcesNow checks that a force is answered at once, whatever the operation is doing.
func (f *forcing) forcesNow() {
	f.t.Helper()
	answer := make(chan error, 1)
	go func() { answer <- f.r.Kill(f.t.Context(), api.KillOptions{Started: f.r.status().Started}) }()
	select {
	case err := <-answer:
		if err != nil {
			f.t.Errorf("force: %v", err)
		}
	case <-time.After(5 * time.Second):
		f.t.Error("the force waits for the operation")
	}
}

func (f *forcing) staysStopped(when string) {
	f.t.Helper()
	if st := f.r.status(); st.Phase != "stopped" || !f.m.state().Get().StoppedOnPurpose {
		f.t.Fatalf("%s it does not stay stopped: %+v", when, st)
	}
}

func forceDuring(t *testing.T, op restarter, stage string) {
	step := map[string]string{"files": op.files, "start": op.start, "launching": "launching"}[stage]
	arm, reached, release := func() {}, (<-chan struct{})(nil), func() {}
	f := forceable(t, op, func(f *forcing) {
		switch step {
		case "":
		case "copying":
			reached, release = f.m.holdsBackups()
		case "downloading":
			begun, resume := f.m.down.block(t)
			reached, release = begun, sync.OnceFunc(resume)
		case "launching":
			arm, reached, release = f.m.holdsLaunch()
		default:
			reached, release = f.m.stopsAt(step)
		}
		switch stage {
		case "countdown":
			f.m.o.backupWarnings[0] = time.Hour
			f.m.game.have("Ana")
		case "stop":
			f.m.fake("ignore-stop", "")
		}
	})
	t.Cleanup(release)
	m, r := f.m, f.r
	arm()
	done := f.start(op)
	switch stage {
	case "countdown":
		warning(t, r)
	case "stop":
		r.until("stopping")
	case "files", "launching":
		reach(t, step, reached)
	case "start":
		reach(t, step, reached)
		m.fake("slow", "20s")
		release()
		eventually(t, "Java", func() bool { st := r.status(); return st.Phase == "starting" && !st.Started.IsZero() })
	}
	f.forcesNow()
	release()
	reach(t, op.name, done)
	r.free()
	r.until("stopped") // the session of a cancelled launch may end after the operation
	f.staysStopped("then")
	if step != "" {
		op.changed(f)
	} else {
		if op.name != opBackup {
			wantKey(t, f.err, keyReplaced)
		}
		sameView(t, f.files(), f.before)
		if st := m.state().Get(); st.Change != nil || st.Restore != nil || st.Deletion != nil || st.AutomaticFailed != nil {
			t.Errorf("left %+v", st)
		}
	}
	r.shutdown()
	f.r = m.boot()
	f.r.until("stopped")
	f.r.free()
	f.staysStopped("with the next service")
}

// A force changes nothing of what an operation does with the files when Minecraft does not
// start: it only leaves out the last start.
func TestForceDuringEveryOperation(t *testing.T) {
	t.Parallel()
	for _, op := range restarters {
		for _, stage := range []string{"countdown", "stop", "files", "launching", "start"} {
			if stage == "files" && op.files == "" || stage == "start" && op.start == "" || op.fresh && (stage == "countdown" || stage == "stop") {
				continue
			}
			t.Run(op.name+"/"+stage, func(t *testing.T) { t.Parallel(); forceDuring(t, op, stage) })
		}
	}
}

func restarterOf(name string) restarter {
	return restarters[slices.IndexFunc(restarters, func(op restarter) bool { return op.name == name })]
}

// A force is saved when it is accepted: if the service ends then, the next one finishes or
// undoes the change as always, and does not start Minecraft.
func TestForceOutlivesTheService(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		op, forced, cut string
		kept            bool // what the operation did
	}{
		{opUpdate, "change:replacing:1", "change:replacing:1", false},
		{opUpdate, "change:replacing:1", "change:replaced", false},
		{opUpdate, "change:replacing:1", "extracting", false}, // of its undo
		{opUpdate, "change:replacing:1", "swapping:1", false},
		{opUpdate, "change:starting", "change:starting", false},
		{opMods, "change:replacing:1", "change:replacing:1", false},
		{opMods, "change:replacing:1", "change:replaced", false},
		{opMods, "change:starting", "change:starting", true},
		{opRestore, "swapping:1", "swapping:1", true},
		{opRestore, "swapping:1", "starting", true},
		{opDelete, "logs-moved", "logs-moved", false},
	} {
		t.Run(tt.op+"/"+tt.forced+"/"+tt.cut, func(t *testing.T) {
			t.Parallel()
			op := restarterOf(tt.op)
			reached, forced, over := make(chan struct{}), make(chan struct{}), false
			f := forceable(t, op, func(f *forcing) {
				f.m.o.cut = func(step string) bool {
					if over {
						return false
					}
					if step == "change:replaced" && tt.forced == "change:starting" {
						f.m.fake("slow", "20s")
					}
					if step == tt.forced {
						close(reached)
						<-forced
					}
					over = step == tt.cut
					return over
				}
			})
			done := f.start(op)
			reach(t, tt.forced, reached)
			f.forcesNow()
			close(forced)
			reach(t, tt.op, done)
			if f.err == nil || !over {
				t.Fatalf("not cut: %v", f.err)
			}
			f.r.shutdown()
			f.m.fake("", "")
			f.r = f.m.boot()
			f.r.until("stopped")
			f.r.free()
			f.staysStopped("with the next service")
			want := f.before
			switch {
			case tt.kept && tt.op == opMods:
				f.m.keptMods()
				if got := f.m.mods(); !slices.Equal(got, []string{"lithium.jar.disabled"}) {
					t.Errorf("mods %q", got)
				}
				return
			case tt.kept:
				want = f.then
			}
			got := f.files()
			delete(got, "fake.env") // of the test
			delete(want, "fake.env")
			sameView(t, got, want)
			if st := f.m.state().Get(); st.Change != nil || st.Deletion != nil || len(st.Updates.Failed) != 0 {
				t.Errorf("change %+v, deletion %+v, failed %q", st.Change, st.Deletion, st.Updates.Failed)
			}
		})
	}
}

// A force while a failed update is being undone only leaves out its last start.
func TestForceDuringAnUndo(t *testing.T) {
	t.Parallel()
	op := restarterOf(opUpdate)
	var reached <-chan struct{}
	var release func()
	f := forceable(t, op, func(f *forcing) {
		reached, release = f.m.stopsAt("swapping:1")
		hold := f.m.o.cut
		f.m.o.cut = func(step string) bool {
			if step == "change:replaced" {
				f.m.fake("incompatible-mod", "")
			}
			return hold(step)
		}
	})
	t.Cleanup(release)
	done := f.start(op)
	reach(t, "the undo", reached)
	f.forcesNow()
	release()
	reach(t, op.name, done)
	f.r.free()
	f.staysStopped("then")
	wantKey(t, f.err, "update.failed", "update.put_back", "daemon.stays_forced")
	sameView(t, f.files(), f.before)
	if got := f.m.state().Get().Updates.Failed; len(got) != 1 { // it did fail
		t.Errorf("failed %q", got)
	}
}

// If the jars of a change to mods cannot be moved, those of before go back also after a force.
func TestForceWhenTheJarsCannotBeMoved(t *testing.T) {
	t.Parallel()
	op := restarterOf(opMods)
	var reached <-chan struct{}
	var release func()
	f := forceable(t, op, func(f *forcing) { reached, release = f.m.stopsAt("change:replacing:1") })
	t.Cleanup(release)
	done := f.start(op)
	reach(t, "the first jar", reached)
	f.forcesNow()
	moves := f.m.state().Get().Change.Moves
	inTheWay := filepath.Join(f.m.p.ServerDir, moves[1].To)
	must(t, os.MkdirAll(filepath.Dir(inTheWay), 0o755))
	must(t, os.WriteFile(inTheWay, []byte("of somebody"), 0o644))
	release()
	reach(t, op.name, done)
	f.r.free()
	f.staysStopped("then")
	msgs := api.Messages(f.err)
	if len(msgs) != 4 || msgs[2].Key != "mods.put_back" || msgs[3].Key != "daemon.stays_forced" {
		t.Errorf("error %+v", msgs)
	}
	for _, jar := range []string{"lithium.jar", "own.jar"} {
		if !slices.Contains(f.m.mods(), jar) {
			t.Errorf("%s is not back: %q", jar, f.m.mods())
		}
	}
	if st := f.m.state().Get(); st.ModsFailed != nil && st.ModsFailed.Down {
		t.Errorf("it is down because of the mods: %+v", st.ModsFailed)
	}
}

// A force without a Minecraft that comes during an operation means the one that it launches,
// also if it has ended meanwhile. One that comes later means none, and one that somebody
// started is another.
func TestForceWithoutAMinecraft(t *testing.T) {
	t.Parallel()
	var reached <-chan struct{}
	var release func()
	op := restarterOf(opUpdate)
	f := forceable(t, op, func(f *forcing) { reached, release = f.m.stopsAt(op.start) })
	t.Cleanup(release)
	done := f.start(op)
	reach(t, op.start, reached)
	during := f.r.d.ops.restarter()
	release()
	reach(t, op.name, done)
	must(t, f.err)
	wantKey(t, f.r.Kill(t.Context(), api.KillOptions{}), "daemon.other_run")
	if k, err := f.r.d.killRun("ana", api.KillOptions{}, during); err != nil || k.Outcome != api.Forced {
		t.Errorf("%+v %v", k, err)
	}
	f.r.until("stopped")
	f.staysStopped("then")
	must(t, f.r.Start(t.Context()))
	_, err := f.r.d.killRun("ana", api.KillOptions{}, during)
	wantKey(t, err, "daemon.other_run")
}

// An ordinary stop while Minecraft starts again after an automatic backup does not make
// another one: the copy was made.
func TestStopAfterAnAutomaticBackup(t *testing.T) {
	t.Parallel()
	var arm, release func()
	var reached <-chan struct{}
	op := restarterOf(opBackup)
	f := forceable(t, op, func(f *forcing) { arm, reached, release = f.m.holdsLaunch() })
	t.Cleanup(release)
	arm()
	done := f.start(op)
	reach(t, "the launch", reached)
	stopped := f.r.asks(opStop, api.StopOptions{Now: true})
	eventually(t, "the stop", func() bool { return f.r.d.ops.current() == opStop })
	release()
	must(t, <-stopped)
	reach(t, op.name, done)
	id := f.r.wantAutomatic(1)[0]
	if st := f.m.state().Get(); !st.LastAutomatic.Equal(f.r.backups().Page.Items[0].Created) || st.AutomaticFailed != nil {
		t.Errorf("last %v, failed %+v", st.LastAutomatic, st.AutomaticFailed)
	}
	must(t, f.r.Start(t.Context()))
	f.r.until("running")
	f.looks.wait()
	f.r.free()
	f.looks.wait()
	if got := f.r.wantAutomatic(1); got[0] != id {
		t.Errorf("automatic backups %q, want %s", got, id)
	}
}

// A stuck change that the next service undoes does not start Minecraft after an ordinary
// stop, which nobody forced.
func TestStuckChangeUndoneAfterAStop(t *testing.T) {
	t.Parallel()
	m, r := stuckMods(t)
	must(t, r.Start(t.Context()))
	before := m.modsView()
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.backup_made", "mods.stuck")
	wantKey(t, r.Stop(t.Context(), api.StopOptions{}), "daemon.already_stopped")
	r.shutdown()
	must(t, os.Remove(filepath.Join(m.p.ServerDir, "mods", "gone.jar")))
	r = m.boot()
	eventually(t, "the change is undone", func() bool { return m.state().Get().Change == nil })
	r.free()
	sameView(t, m.modsView(), before)
	if st := r.status(); st.Phase != "stopped" || !m.state().Get().StoppedOnPurpose {
		t.Errorf("status %+v", st)
	}
	if log := m.logged(); strings.Contains(log, "forced") || !strings.Contains(log, "stays stopped, as it was") {
		t.Errorf("log:\n%s", log)
	}
}

// What an error offers and its code are still there when a force is added to it.
func TestForcedErrorKeepsWhatItOffers(t *testing.T) {
	t.Parallel()
	d := &daemon{ops: newOperations()}
	op, err := d.ops.begin(opRestore, asker{})
	must(t, err)
	must(t, d.ops.fix(op))
	d.ops.force("ana")
	why := &api.Error{Code: http.StatusInsufficientStorage, Msgs: []i18n.Message{{Key: "backup.no_space"}}, Free: &api.FreeOffer{Bytes: 1}}
	_, err = d.relaunch(op, true, why)
	wantKey(t, err, "backup.no_space", "daemon.stays_forced")
	if e, ok := errors.AsType[*api.Error](err); !ok || e.Code != why.Code || e.Free != why.Free || len(why.Msgs) != 1 {
		t.Errorf("%+v, from %+v", err, why)
	}
}

// An operation on a server that was stopped starts it too, unless somebody forces a stop.
func TestForceDuringAnOperationOnAStoppedServer(t *testing.T) {
	t.Parallel()
	for _, op := range []restarter{restarterOf(opUpdate), restarterOf(opMods), restarterOf(opRestore)} {
		t.Run(op.name, func(t *testing.T) {
			t.Parallel()
			var reached <-chan struct{}
			var release func()
			f := forceable(t, op, func(f *forcing) { reached, release = f.m.stopsAt(op.files) })
			t.Cleanup(release)
			must(t, f.r.Stop(t.Context(), api.StopOptions{}))
			done := f.start(op)
			reach(t, op.files, reached)
			f.forcesNow()
			release()
			reach(t, op.name, done)
			f.r.free()
			f.staysStopped("then")
			op.changed(f)
		})
	}
}

// Nothing is forced while there is no Minecraft, nor anybody who is going to start it.
func TestForceDuringAnotherOperation(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	copying, release := m.holdsBackups()
	t.Cleanup(release)
	r := m.stoppedServer()
	done := make(chan error, 1)
	go func() { _, err := r.backup(api.BackupRequest{}); done <- err }()
	reach(t, "the copy", copying)
	wantKey(t, r.Kill(t.Context(), api.KillOptions{}), "supervisor.not_running")
	release()
	must(t, <-done)
}
