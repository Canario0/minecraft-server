// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/state"
)

func (c *clock) add(d time.Duration) { c.offset.Add(int64(d)) }

func (c *clock) set(t time.Time) { c.offset.Store(int64(time.Until(t))) }

// looks counts the looks of the schedule, which looks every millisecond.
type looks struct {
	t *testing.T
	n atomic.Int64
}

func (m *machine) scheduled() (*clock, *looks) {
	l := &looks{t: m.t}
	m.o.tick = time.Millisecond
	m.o.looked = func() { l.n.Add(1) }
	return m.clock(), l
}

// wait returns after three more looks: at least two whole ones.
func (l *looks) wait() {
	l.t.Helper()
	from := l.n.Load()
	eventually(l.t, "three looks", func() bool { return l.n.Load() >= from+3 })
}

func (m *machine) lastAutomatic(at time.Time) {
	m.saveState(func(s *state.State) { s.LastAutomatic, s.LogsCleaned = at, m.o.now() }) // no removal of old logs takes the slot
}

func (r *running) automatic() []string {
	r.t.Helper()
	var ids []string
	for _, b := range r.backups().Page.Items {
		if b.Kind == backup.Automatic {
			ids = append(ids, b.ID)
		}
	}
	return ids
}

// wantAutomatic waits for n automatic backups and the end of the operation that made the last.
func (r *running) wantAutomatic(n int) []string {
	r.t.Helper()
	var ids []string
	r.whileItWorks("the automatic backups", func() bool { ids = r.automatic(); return len(ids) >= n })
	if len(ids) != n {
		r.t.Fatalf("%d automatic backups, want %d", len(ids), n)
	}
	if n > 0 {
		r.free() // so that it is in the state
	}
	return ids
}

func TestAutomaticBackupIsDue(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, l := m.scheduled()
	m.install()
	m.lastAutomatic(m.o.now().Add(-25 * time.Hour))
	r := m.boot()
	r.until("running")
	id := r.wantAutomatic(1)[0]
	info := valid(t, m.backupsDir(), id)
	st := r.d.state.Get()
	if !st.LastAutomatic.Equal(info.Created) || st.AutomaticFailed != nil {
		t.Errorf("last %v, backup %v, failed %+v", st.LastAutomatic, info.Created, st.AutomaticFailed)
	}
	if next := r.status().NextBackup; !next.Equal(info.Created.Add(24 * time.Hour)) {
		t.Errorf("next %v", next)
	}
	if next := r.backups().Next; !next.Equal(info.Created.Add(24 * time.Hour)) {
		t.Errorf("list next %v", next)
	}
	if h := r.status().History; len(h) == 0 || h[0].Action != opBackup || h[0].Detail != id || h[0].User != "" {
		t.Errorf("history %+v", h)
	}
	c.add(23 * time.Hour)
	l.wait()
	r.wantAutomatic(1)
}

func TestMissedWhileOffRunsOnce(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	_, l := m.scheduled()
	m.install()
	m.lastAutomatic(m.o.now().Add(-72 * time.Hour))
	r := m.boot()
	r.until("running")
	r.wantAutomatic(1)
	l.wait()
	r.wantAutomatic(1)
}

func TestFirstAutomaticAtOnce(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	_, l := m.scheduled()
	r := m.boot()
	l.wait()
	if st := r.status(); st.Configured || !st.NextBackup.IsZero() || !r.backups().Next.IsZero() {
		t.Errorf("without a server: %+v", st)
	}
	r.shutdown()
	m.install()
	r = m.boot()
	r.until("running")
	r.wantAutomatic(1)
}

func TestEveryZeroIsOff(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	_, l := m.scheduled()
	m.writeConfig("[backups]\nevery = \"0s\"\n")
	r := m.runningServer()
	l.wait()
	r.wantAutomatic(0)
	if st := r.status(); !st.NextBackup.IsZero() || !r.backups().Next.IsZero() {
		t.Errorf("next %v", st.NextBackup)
	}
}

func TestBusyWaits(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, _ := m.scheduled()
	m.shortWaits()
	newGame(t, m, "Ana")
	m.writeConfig("[server]\nwarn_players = \"" + forEver + "\"\n[backups]\nwarn_players = \"0s\"\n")
	m.lastAutomatic(m.o.now())
	r := m.boot()
	r.until("running")
	r.free()
	done := r.asks(opRestart, api.StopOptions{ID: "r-1"})
	warning(t, r)
	c.add(25 * time.Hour)
	r.waitsFor("automatic backup", opRestart)
	r.wantAutomatic(0)
	if op := r.status().Operation; op == nil || op.Name != opRestart {
		t.Fatalf("%+v", op)
	}
	must(t, r.Cancel(t.Context(), "r-1"))
	wantKey(t, <-done, "daemon.cancelled")
	r.wantAutomatic(1)
}

func TestStopServerMode(t *testing.T) {
	t.Parallel()
	stopsFor := "[Server] The server will stop in 1 second for a backup"
	for _, tt := range []struct {
		name    string
		players []string
		told    []string
	}{
		{"a player", []string{"Ana"}, []string{stopsFor, stopsFor, stopsFor, "stop"}},
		{"nobody", nil, []string{"stop"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			c, _ := m.scheduled()
			m.o.backupWarnings = []time.Duration{3 * time.Millisecond, 2 * time.Millisecond, time.Millisecond}
			m.writeConfig("[backups]\nstop_server = true\n[ui]\nlanguage = \"en\"\n")
			m.lastAutomatic(m.o.now())
			newGame(t, m, tt.players...)
			r := m.boot()
			before := r.until("running")
			r.free()
			c.add(25 * time.Hour)
			r.wantAutomatic(1)
			var st api.Status
			eventually(t, "running again", func() bool {
				st = r.status()
				return st.Phase == "running" && st.Operation == nil
			})
			if st.Started.Equal(before.Started) {
				t.Error("Minecraft did not stop")
			}
			m.wantTold(tt.told...)
		})
	}
}

func TestNoAutomaticWhileStopped(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	_, l := m.scheduled()
	m.install()
	m.saveState(stoppedNow(t))
	m.lastAutomatic(m.o.now().Add(-25 * time.Hour))
	r := m.boot()
	r.until("stopped")
	l.wait()
	r.wantAutomatic(0)
	if next := r.status().NextBackup; next.IsZero() || next.After(m.o.now()) {
		t.Errorf("next %v: it is due", next)
	}
	must(t, r.Start(t.Context()))
	r.wantAutomatic(1)
	l.wait()
	r.wantAutomatic(1)
}

func TestDaylightSaving(t *testing.T) {
	t.Parallel()
	madrid, err := time.LoadLocation("Europe/Madrid")
	must(t, err)
	last := time.Date(2026, 10, 24, 3, 30, 0, 0, madrid)
	due := time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC) // 24 h later; 02:30 in Madrid, after the clocks went back
	m := newMachine(t)
	c, l := m.scheduled()
	c.set(last.Add(time.Hour))
	m.lastAutomatic(last)
	r := m.runningServer()
	next := r.status().NextBackup
	if !next.UTC().Equal(due) || next.In(madrid).Format("2 15:04") != "25 02:30" {
		t.Errorf("next %v", next.In(madrid))
	}
	c.set(due.Add(-time.Minute))
	l.wait()
	r.wantAutomatic(0)
	c.set(due)
	r.wantAutomatic(1)
}

func TestFailedAutomaticRetries(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, l := m.scheduled()
	var full atomic.Bool
	full.Store(true)
	m.o.freeSpace = func(dir string) (uint64, uint64, error) {
		if full.Load() {
			return 10, 100 << 30, nil
		}
		return backup.FreeSpace(dir)
	}
	m.install()
	m.lastAutomatic(m.o.now().Add(-25 * time.Hour))
	r := m.boot()
	r.until("running")
	var failed *state.Failure
	eventually(t, "the failure", func() bool { failed = r.d.state.Get().AutomaticFailed; return failed != nil })
	if len(failed.Reason) == 0 || failed.Reason[0].Key != "backup.no_space" {
		t.Errorf("%+v", failed)
	}
	if strings.Contains(failed.At.String(), "m=") || failed.At.Location() != time.UTC {
		t.Errorf("not on the wall clock in UTC: %v", failed.At)
	}
	st := r.status()
	if !hasWarning(st, "backup.automatic_no_space") || !st.NextBackup.Equal(failed.At.Add(time.Hour)) {
		t.Errorf("%v %v", st.Warnings, st.NextBackup)
	}
	failures := func() []state.Event {
		return slices.DeleteFunc(r.status().History, func(e state.Event) bool { return e.Action != "backup_failed" })
	}
	if h := failures(); len(h) != 1 {
		t.Errorf("history %+v", h)
	}
	l.wait()
	if h := failures(); len(h) != 1 || h[0].Count > 1 {
		t.Errorf("tried again before the hour: %+v", h)
	}
	c.add(time.Hour)
	eventually(t, "a second failure", func() bool { return r.d.state.Get().AutomaticFailed.At.After(failed.At) })
	if h := failures(); len(h) != 1 || h[0].Count != 2 {
		t.Errorf("history %+v", h)
	}
	full.Store(false)
	c.add(time.Hour)
	r.wantAutomatic(1)
	eventually(t, "the warning goes", func() bool { return !hasWarning(r.status(), "backup.automatic_no_space") })
	if r.d.state.Get().AutomaticFailed != nil {
		t.Error("the failure stays")
	}
}

// The copy that failed is what counts, whatever happens to the start that comes after it.
func TestStopAfterAFailedCopy(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, _ := m.scheduled()
	var service atomic.Pointer[daemon]
	m.o.freeSpace = func(dir string) (uint64, uint64, error) {
		if d := service.Load(); d != nil && d.sup.Snapshot().PID == 0 { // only during the copy
			return 10, 100 << 30, nil
		}
		return backup.FreeSpace(dir)
	}
	m.writeConfig("[backups]\nstop_server = true\n")
	m.lastAutomatic(m.o.now())
	m.install()
	r := m.boot()
	r.until("running")
	r.free()
	service.Store(r.d)
	m.fake("slow", "4s")
	c.add(25 * time.Hour)
	r.until("starting")
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	r.free()
	st := r.d.state.Get()
	if st.AutomaticFailed == nil || st.AutomaticFailed.Reason[0].Key != "backup.no_space" {
		t.Fatalf("the failure: %+v", st.AutomaticFailed)
	}
	if next := r.status().NextBackup; !next.Equal(st.AutomaticFailed.At.Add(time.Hour)) {
		t.Errorf("next %v, after %v", next, st.AutomaticFailed.At)
	}
	if !slices.ContainsFunc(r.status().History, func(e state.Event) bool { return e.Action == "backup_failed" }) {
		t.Error("it is not in the history")
	}
}

func TestRetentionKeepsAutomatic(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, _ := m.scheduled()
	m.writeConfig("[backups]\nkeep = 3\n")
	m.install()
	m.lastAutomatic(m.o.now().Add(-25 * time.Hour))
	r := m.boot()
	r.until("running")
	var made []string
	for range 5 {
		eventually(t, "a backup", func() bool { return r.status().NextBackup.After(m.o.now()) })
		made = append(made, r.status().History[0].Detail)
		c.add(24 * time.Hour)
	}
	got := r.automatic()
	if want := []string{made[4], made[3], made[2]}; !slices.Equal(got, want) {
		t.Errorf("automatic %q, want %q", got, want)
	}
}

func TestListOffersToFreeAfterAutomaticNoSpace(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, _ := m.scheduled()
	var free atomic.Uint64 // 0 is the real free space
	m.o.freeSpace = func(dir string) (uint64, uint64, error) {
		if n := free.Load(); n > 0 {
			return n, 100 << 30, nil
		}
		return backup.FreeSpace(dir)
	}
	m.install()
	m.lastAutomatic(m.o.now())
	r := m.boot()
	r.until("running")
	r.free()
	old := r.made(api.BackupRequest{Temp: true})
	c.tick()
	r.made(api.BackupRequest{Temp: true})
	free.Store(10)
	c.add(25 * time.Hour)
	var failed *state.Failure
	eventually(t, "the failure", func() bool { failed = r.d.state.Get().AutomaticFailed; return failed != nil })
	need, ok := i18n.SizeOf(failed.Reason[0].Args[1])
	if !ok {
		t.Fatalf("%+v", failed)
	}
	free.Store(uint64(need) - 1) // one old backup would make room
	l := r.backups()
	if l.Free == nil || !slices.Equal(l.Free.IDs, []string{old}) || !slices.ContainsFunc(l.Problem, func(m i18n.Message) bool { return m.Key == "backup.no_space" }) {
		t.Fatalf("%+v", l)
	}
	if later, err := r.Backups(t.Context(), backup.Query{Before: l.Page.Items[0].ID}); err != nil || later.Free != nil {
		t.Errorf("a later page offers %+v, %v", later.Free, err)
	}
	free.Store(0)
	must(t, r.FreeBackups(t.Context(), l.Free.IDs))
	r.wantAutomatic(2)
	if l := r.backups(); l.Free != nil || slices.ContainsFunc(l.Problem, func(m i18n.Message) bool { return m.Key == "backup.no_space" }) {
		t.Errorf("%+v", l)
	}
}

func TestTheTimerReadsTheBackupsOnlyAfterAChange(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.backupsEvery = time.Millisecond
	var looked atomic.Int64
	m.o.readOnly = func(string) bool { looked.Add(1); return false }
	r := m.stoppedServer()
	id := r.made(api.BackupRequest{})
	must(t, os.Remove(filepath.Join(m.backupsDir(), id+".json"))) // behind the service's back
	from := looked.Load()
	eventually(t, "the timer", func() bool { return looked.Load() >= from+3 })
	if last := r.status().LastBackup; last == nil || last.ID != id {
		t.Errorf("the timer read the backups again: %+v", last)
	}
	r.d.lookAtBackups() // as a change does
	eventually(t, "the backups read again", func() bool { return r.status().LastBackup == nil })
}

func TestCancelledAutomaticWaitsQuietly(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, l := m.scheduled()
	newGame(t, m, "Ana")
	m.writeConfig("[backups]\nwarn_players = \"" + forEver + "\"\n")
	m.lastAutomatic(m.o.now())
	r := m.boot()
	r.until("running")
	r.free()
	c.add(25 * time.Hour)
	op := warning(t, r)
	must(t, r.Cancel(t.Context(), op.ID))
	r.free()
	l.wait()
	st := r.status()
	if r.status().Operation != nil || hasWarning(st, "backup.automatic_failed") || r.d.state.Get().AutomaticFailed != nil {
		t.Errorf("%+v", st)
	}
	if slices.ContainsFunc(st.History, func(e state.Event) bool { return e.Action == "backup_failed" }) {
		t.Errorf("history %+v", st.History)
	}
	if now := m.o.now(); !st.NextBackup.After(now) || st.NextBackup.After(now.Add(time.Hour)) {
		t.Errorf("next %v", st.NextBackup)
	}
	c.add(time.Hour)
	warning(t, r)
}

func TestUnsavedAutomaticBacksOff(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, l := m.scheduled()
	m.install()
	m.lastAutomatic(m.o.now())
	r := m.boot()
	r.until("running")
	r.free()
	r.made(api.BackupRequest{}) // the folder of backups exists before the state folder is locked
	must(t, os.Chmod(m.p.StateDir, 0o550))
	t.Cleanup(func() { os.Chmod(m.p.StateDir, 0o750) })
	c.add(25 * time.Hour)
	r.wantAutomatic(1)
	l.wait()
	r.wantAutomatic(1)
}

func TestUnsavedFailureBacksOff(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, l := m.scheduled()
	var full atomic.Bool
	m.o.freeSpace = func(dir string) (uint64, uint64, error) {
		if full.Load() {
			return 10, 100 << 30, nil
		}
		return backup.FreeSpace(dir)
	}
	m.install()
	m.lastAutomatic(m.o.now())
	r := m.boot()
	r.until("running")
	r.free()
	r.made(api.BackupRequest{}) // the folder of backups exists before the state folder is locked
	must(t, os.Chmod(m.p.StateDir, 0o550))
	t.Cleanup(func() { os.Chmod(m.p.StateDir, 0o750) })
	full.Store(true)
	tries := func() int { return strings.Count(m.logged(), "automatic backup failed") }
	c.add(25 * time.Hour)
	eventually(t, "the first try", func() bool { return tries() == 1 })
	l.wait()
	if n := tries(); n != 1 {
		t.Fatalf("%d tries before the retry", n)
	}
	c.add(time.Hour)
	eventually(t, "the retry", func() bool { return tries() == 2 })
}

func TestCancelledWaitSurvivesAReload(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, _ := m.scheduled()
	newGame(t, m, "Ana")
	m.writeConfig("[backups]\nwarn_players = \"" + forEver + "\"\n")
	m.lastAutomatic(m.o.now())
	r := m.boot()
	r.until("running")
	r.free()
	c.add(25 * time.Hour)
	must(t, r.Cancel(t.Context(), warning(t, r).ID))
	r.free()
	wait := r.status().NextBackup
	if !wait.After(m.o.now()) {
		t.Fatalf("no wait: %v", wait)
	}
	r.shutdown()
	r = m.boot()
	if next, on := r.d.nextBackup(m.o.now()); !on || !next.Equal(wait) {
		t.Errorf("next %v %v, want %v", next, on, wait)
	}
}

func TestWaitFarInTheFutureIsIgnored(t *testing.T) {
	t.Parallel()
	now := time.Now()
	var c config.Config
	c.Backups.Every = 24 * time.Hour
	far := now.Add(c.Backups.Every + time.Minute)
	st := state.State{LastAutomatic: now.Add(-time.Hour)}
	want, _ := backupDue(now, st, c)
	t.Run("saved", func(t *testing.T) {
		st := st
		st.AutomaticWait = far
		if got, on := (&daemon{}).dueBackup(now, st, c); !on || !got.Equal(want) {
			t.Errorf("got %v %v, want %v", got, on, want)
		}
	})
	t.Run("in memory", func(t *testing.T) {
		d := &daemon{}
		d.backupWait.Store(&far)
		if got, on := d.dueBackup(now, st, c); !on || !got.Equal(want) {
			t.Errorf("got %v %v, want %v", got, on, want)
		}
	})
}

func TestNotSteadyIsNotAFailure(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, _ := m.scheduled()
	m.fake("slow-stop", "5s")
	newGame(t, m, "Ana")
	m.writeConfig("[backups]\nwarn_players = \"" + forEver + "\"\n")
	m.lastAutomatic(m.o.now())
	r := m.boot()
	r.until("running")
	r.free()
	c.add(25 * time.Hour)
	warning(t, r)
	must(t, r.d.sup.Send("stop"))
	eventually(t, "Minecraft says it", func() bool { return r.d.sup.Snapshot().Closing })
	m.game.have()
	r.free()
	st := r.status()
	if len(r.automatic()) != 0 || r.d.state.Get().AutomaticFailed != nil || hasWarning(st, "backup.automatic_failed") {
		t.Errorf("%+v", st)
	}
	if slices.ContainsFunc(st.History, func(e state.Event) bool { return e.Action == "backup_failed" }) {
		t.Errorf("history %+v", st.History)
	}
	if now := m.o.now(); st.NextBackup.After(now) {
		t.Errorf("not due: next %v, now %v", st.NextBackup, now)
	}
}

func TestClockSetBack(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		set  func(s *state.State, ahead time.Time)
	}{
		{"last", func(s *state.State, ahead time.Time) { s.LastAutomatic = ahead }},
		{"failed", func(s *state.State, ahead time.Time) {
			s.LastAutomatic = ahead.Add(-72 * time.Hour)
			s.AutomaticFailed = &state.Failure{At: ahead, Reason: []i18n.Message{{Key: "backup.no_space"}}}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.scheduled()
			m.install()
			m.saveState(func(s *state.State) { tt.set(s, m.o.now().Add(48*time.Hour)) })
			r := m.boot()
			r.until("running")
			r.wantAutomatic(1)
			if next := r.status().NextBackup; next.Sub(m.o.now()) > 25*time.Hour {
				t.Error(fmt.Sprint("next ", next))
			}
		})
	}
}

func TestAutomaticBackupLogNamesNoEmptyUser(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.scheduled()
	m.install()
	m.lastAutomatic(m.o.now().Add(-25 * time.Hour))
	r := m.boot()
	r.until("running")
	id := r.wantAutomatic(1)[0]
	logged, err := os.ReadFile(m.log)
	must(t, err)
	if strings.Contains(string(logged), "by :") || !strings.Contains(string(logged), "automatic backup: "+strconv.Quote(id)) {
		t.Errorf("log:\n%s", logged)
	}
}

// withScheduledChecks is withUpdates with the schedule on and set by its clock.
func withScheduledChecks(t *testing.T, set func(s *state.State, now time.Time)) (*clock, *looks, *running, *modrinthtest.Server) {
	m := newMachine(t)
	s := m.modrinth(lithium1, lithium2)
	c, l := m.scheduled()
	m.shortWaits()
	m.install()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	m.saveState(func(st *state.State) {
		stoppedNow(t)(st)
		st.LogsCleaned = m.o.now() // or their removal could wait for the operation of the test, and the look for it
		set(st, m.o.now())
	})
	r := m.boot()
	r.until("stopped")
	return c, l, r, s
}

// checks is how many looks for updates asked Modrinth.
func checks(s *modrinthtest.Server) int {
	return len(slices.DeleteFunc(s.Hits(), func(h string) bool { return !strings.HasPrefix(h, "POST /v2/version_files {") }))
}

func wantChecks(t *testing.T, s *modrinthtest.Server, n int) {
	t.Helper()
	eventually(t, "the looks for updates", func() bool { return checks(s) >= n })
	if got := checks(s); got != n {
		t.Fatalf("%d looks for updates, want %d", got, n)
	}
}

func TestCheckIsScheduled(t *testing.T) {
	t.Parallel()
	c, l, r, s := withScheduledChecks(t, func(st *state.State, now time.Time) { st.Updates.Checked = now.Add(-11 * time.Hour) })
	l.wait()
	wantChecks(t, s, 0)
	c.add(time.Hour)
	wantChecks(t, s, 1)
	l.wait()
	l.wait()
	wantChecks(t, s, 1)
	u, err := r.Updates(t.Context())
	must(t, err)
	if u.Found == nil || len(u.Found.Mods) != 1 || u.Problem != nil {
		t.Errorf("found %s, problem %v", jsonText(u.Found), u.Problem)
	}
	if strings.Contains(u.Checked.String(), "m=") || !u.Next.Equal(u.Checked.Add(12*time.Hour)) {
		t.Errorf("checked %v, next %v", u.Checked, u.Next)
	}
}

func TestCheckOff(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.modrinth(lithium1)
	_, l := m.scheduled()
	m.writeConfig("[updates]\ncheck_every = \"0s\"\n")
	r := m.stoppedServer()
	l.wait()
	wantChecks(t, s, 0)
	if u, err := r.Updates(t.Context()); err != nil || !u.Next.IsZero() {
		t.Errorf("next %v, %v", u.Next, err)
	}
}

// Without a server there is nothing to look for, and that is no failure.
func TestNoScheduledCheckWithoutServer(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.modrinth(lithium1)
	_, l := m.scheduled()
	r := m.boot()
	l.wait()
	if u := r.d.state.Get().Updates; u.CheckFailed != nil || len(s.Hits()) != 0 {
		t.Errorf("failure %+v, Modrinth asked %q", u.CheckFailed, s.Hits())
	}
}

func TestCheckRetriesAfterAnHour(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.modrinth(lithium1, lithium2)
	s.Fail(http.StatusServiceUnavailable)
	c, l := m.scheduled()
	m.install()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	m.saveState(stoppedNow(t))
	r := m.boot()
	r.until("stopped")
	wantChecks(t, s, 1)
	var failed *state.Failure
	eventually(t, "the failure", func() bool { failed = r.d.state.Get().Updates.CheckFailed; return failed != nil })
	if u, err := r.Updates(t.Context()); err != nil || !u.Next.Equal(failed.At.Add(time.Hour)) {
		t.Errorf("next %v, failed at %v, %v", u.Next, failed.At, err)
	}
	l.wait()
	wantChecks(t, s, 1)
	c.add(time.Hour)
	wantChecks(t, s, 2)
	eventually(t, "the second failure", func() bool { return r.d.state.Get().Updates.CheckFailed.At.After(failed.At) })
	s.Fail(0)
	c.add(time.Hour)
	wantChecks(t, s, 3)
	eventually(t, "the failure goes", func() bool { return r.d.state.Get().Updates.CheckFailed == nil })
}

// While a change of the server is in progress the look waits: nothing is asked or saved
// until it ends.
func TestBusyCheckStaysDue(t *testing.T) {
	t.Parallel()
	c, _, r, s := withScheduledChecks(t, func(st *state.State, now time.Time) {
		st.Updates.Checked, st.LastAutomatic = now.Add(-11*time.Hour), now // no backup waits first
	})
	op, err := r.d.ops.begin(opUpdate, asker{})
	must(t, err)
	c.add(time.Hour)
	r.waitsFor("look for updates", opUpdate)
	wantChecks(t, s, 0)
	if u := r.d.state.Get().Updates; u.CheckFailed != nil {
		t.Errorf("failure saved: %+v", u.CheckFailed)
	}
	if next, on := checkDue(r.d.o.now(), r.d.state.Get(), r.d.settings.current()); !on || next.After(r.d.o.now()) {
		t.Errorf("not due: %v %v", next, on)
	}
	r.d.ops.end(op)
	wantChecks(t, s, 1)
}

func TestMachineOffChecksOnce(t *testing.T) {
	t.Parallel()
	_, l, _, s := withScheduledChecks(t, func(st *state.State, now time.Time) { st.Updates.Checked = now.Add(-72 * time.Hour) })
	wantChecks(t, s, 1)
	l.wait()
	wantChecks(t, s, 1)
}

// A look saved in the future is from a clock that went back: one is due now.
func TestCheckDueAfterTheClockWentBack(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	c := config.Default()
	for _, u := range []state.Updates{
		{Checked: now.Add(48 * time.Hour)},
		{Checked: now.Add(-72 * time.Hour), CheckFailed: &state.Failure{At: now.Add(48 * time.Hour)}},
	} {
		if at, on := checkDue(now, state.State{Updates: u}, c); !on || at.After(now) {
			t.Errorf("%+v: due %v %v", u, at, on)
		}
	}
}

// wholeDay is a window that every time is inside.
const wholeDay = "window = \"00:00-00:00\"\n"

// autoMachine is a Fabric 26.3 server with lithium.jar and jars, whose updates the
// service may apply by itself with the [updates] settings, on a machine with Java 25.
func autoMachine(t *testing.T, settings string, jars map[string][]byte, versions ...modrinthtest.Version) (*machine, *clock, *looks, *modrinthtest.Server) {
	m := newMachine(t)
	s := m.modrinth(versions...)
	m.o.findJava = onlyJava25
	c, l := m.scheduled()
	m.writeConfig("[ui]\nlanguage = \"en\"\n[updates]\n" + settings)
	m.install()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	m.addMods(jars)
	m.lastAutomatic(m.o.now()) // no automatic backup takes the place of the change
	return m, c, l, s
}

func (m *machine) running() *running {
	m.t.Helper()
	r := m.boot()
	r.until("running")
	return r
}

// wantMods waits until the mods folder has these files and nothing runs.
func (r *running) wantMods(m *machine, files ...string) {
	r.t.Helper()
	eventually(r.t, "the mods "+strings.Join(files, " "), func() bool {
		if !slices.Equal(m.mods(), files) {
			return false
		}
		st := r.status() // after the folder: one from before the change says that nothing runs too
		return st.Operation == nil && st.Phase == "running"
	})
}

func held(r *running) []i18n.Message {
	if h := r.d.state.Get().Updates.Held; h != nil {
		return h.Reason
	}
	return nil
}

func (r *running) wantHeld(key string, args ...string) {
	r.t.Helper()
	eventually(r.t, "held by "+key, func() bool {
		h := held(r)
		return len(h) > 0 && h[0].Key == key && slices.Equal(h[0].Args, args)
	})
}

func (r *running) beforeChanges() int {
	n := 0
	for _, b := range r.backups().Page.Items {
		if b.Kind == backup.BeforeChange {
			n++
		}
	}
	return n
}

// Neither the updates by themselves nor those asked for change the game, with any loader,
// although a hotfix and a newer version are out: only its build changes. The setting that
// once applied a hotfix does nothing.
func TestUpdatesNeverChangeTheGame(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ loader, from, to string }{
		{"fabric", "0.20.1", "0.20.2"},
		{"paper", "277", "278"},
		{"vanilla", "", ""},
	} {
		t.Run(tt.loader, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.modrinth()
			m.o.findJava = onlyJava25
			_, l := m.scheduled()
			m.writeConfig("[ui]\nlanguage = \"en\"\n[updates]\nauto_mods = true\nauto_hotfix = true\n" + wholeDay)
			m.installWith(tt.loader)
			m.lastAutomatic(m.o.now())
			before := m.manifest()
			if before.LoaderVersion != tt.from {
				t.Fatalf("installed %+v", before)
			}
			m.down.newLoader.Store(true)
			m.down.offer("26.4", "26.3.1")
			r := m.running()
			eventually(t, "the updates", func() bool {
				u := r.d.state.Get().Updates
				return m.manifest().LoaderVersion == tt.to && u.Found != nil && u.Found.Loader == nil && r.status().Operation == nil
			})
			l.wait()
			_, err := r.apply(api.ApplyRequest{})
			wantKey(t, err, "update.nothing")
			if man := m.manifest(); man.GameVersion != "26.3" || man.GameJarSHA1 != before.GameJarSHA1 {
				t.Errorf("manifest %+v, was %+v", man, before)
			}
			if h := r.d.state.Get().Updates.Found.Hotfix; h == nil || h.Version != "26.3.1" {
				t.Errorf("the hotfix found is %+v", h)
			}
			must(t, instance.Check(m.p.ServerDir))
		})
	}
}

// What a version that applied hotfixes held one for says nothing of the mods: they are
// applied, and the hotfix that it had found is still said.
func TestHeldHotfixOfBefore(t *testing.T) {
	t.Parallel()
	m, _, _, _ := autoMachine(t, "auto_mods = true\nauto_hotfix = true\n"+wholeDay, nil, lithium1, lithium2)
	now := m.o.now().UTC().Format(time.RFC3339)
	must(t, os.WriteFile(statePath(m.p), []byte(`{"schema": 1, "last_automatic": "`+now+`", "updates": {"checked": "`+now+`",
		"found": {"game": "26.3", "hotfix": {"version": "26.3.1", "missing": [{"file": "a.jar", "name": "A", "why": "no_version"}]},
			"mods": [{"file": "lithium.jar", "project": "gvQqBUqZ", "name": "Lithium", "from": "0.14.0", "to": "0.15.0"}]},
		"held": {"at": "`+now+`", "reason": [{"key": "update.held.missing", "args": ["A"]}]}, "failed": ["x"]}}`), 0o640))
	r := m.boot()
	if b := r.status().Updates; b == nil || b.Hotfix != "26.3.1" {
		t.Errorf("status says %+v", b)
	}
	r.wantMods(m, "LiTh0002.jar")
	if got := m.manifest().GameVersion; got != "26.3" {
		t.Errorf("game %s", got)
	}
}

func TestAutoWaitsForPlayers(t *testing.T) {
	t.Parallel()
	m, _, l, _ := autoMachine(t, "auto_mods = true\n"+wholeDay, nil, lithium1, lithium2)
	m.game.have("Ana")
	r := m.running()
	r.wantHeld("update.held.players")
	l.wait()
	if got := m.mods(); !slices.Equal(got, []string{"lithium.jar"}) || r.beforeChanges() != 0 {
		t.Fatalf("mods %q", got)
	}
	m.game.have()
	r.wantMods(m, "LiTh0002.jar")
}

// A player who comes once the change has begun ends it before the stop.
func TestAutoPlayerJoinsDuringTheWarning(t *testing.T) {
	t.Parallel()
	m, _, _, _ := autoMachine(t, "auto_mods = true\n"+wholeDay, nil, lithium1, lithium2)
	var joined atomic.Bool
	m.o.cut = func(step string) bool {
		if step == "change:prepared" && !joined.Swap(true) {
			m.game.have("Ana")
		}
		return false
	}
	r := m.running()
	before := r.status().Started
	r.wantHeld("update.held.players")
	files := view(t, m.p.ServerDir)
	eventually(t, "the end of the change", func() bool { return r.status().Operation == nil })
	st := r.status()
	if st.Phase != "running" || !st.Started.Equal(before) {
		t.Errorf("Minecraft stopped: %+v", st)
	}
	sameView(t, view(t, m.p.ServerDir), files)
	if strings.Contains(m.logged(), "warning the players") {
		t.Error("the players were warned: it counted down")
	}
	if got := m.mods(); !slices.Equal(got, []string{"lithium.jar"}) || r.beforeChanges() != 0 {
		t.Errorf("mods %q, %d backups", got, r.beforeChanges())
	}
	m.changed()
	m.game.have()
	r.wantMods(m, "LiTh0002.jar")
}

func TestAutoWindowAcrossMidnight(t *testing.T) {
	t.Parallel()
	m, c, l, s := autoMachine(t, "auto_mods = true\nwindow = \"23:00-01:00\"\n", nil, lithium1, lithium2)
	y, mo, d := time.Now().Date()
	c.set(time.Date(y, mo, d, 22, 59, 0, 0, time.Local))
	r := m.running()
	wantChecks(t, s, 1)
	l.wait()
	l.wait()
	if got := m.mods(); !slices.Equal(got, []string{"lithium.jar"}) {
		t.Fatalf("applied outside the window: %q", got)
	}
	c.set(time.Date(y, mo, d, 23, 0, 0, 0, time.Local))
	r.wantMods(m, "LiTh0002.jar")
}

func TestAutoHeldByANewDependency(t *testing.T) {
	t.Parallel()
	m, _, l, _ := autoMachine(t, "auto_mods = true\n"+wholeDay, map[string][]byte{"easyauth.jar": easyauth1.Jar},
		lithium1, easyauth1, easyauth2, luckperms)
	r := m.running()
	r.wantHeld("update.held.dependency", "LuckPerms")
	l.wait()
	if got := m.mods(); !slices.Equal(got, []string{"easyauth.jar", "lithium.jar"}) || r.beforeChanges() != 0 {
		t.Errorf("mods %q", got)
	}
}

// A version with a lower number than the installed one is only applied by hand.
func TestAutoHeldByAnOlderNumber(t *testing.T) {
	t.Parallel()
	back := modVersion("LiTh0009", "gvQqBUqZ", "Lithium", "0.13.9", 5, "26.3")
	m, _, l, _ := autoMachine(t, "auto_mods = true\n"+wholeDay, nil, lithium1, back)
	r := m.running()
	r.wantHeld("update.held.older", "Lithium")
	l.wait()
	if got := m.mods(); !slices.Equal(got, []string{"lithium.jar"}) || r.beforeChanges() != 0 {
		t.Fatalf("mods %q", got)
	}
	p, err := r.UpdatePlan(t.Context())
	must(t, err)
	if len(p.Mods) != 1 || !p.Mods[0].Older {
		t.Errorf("plan %+v", p.Mods)
	}
	r.free()
	_, err = r.apply(api.ApplyRequest{Plan: p.ID})
	must(t, err)
	if got := m.mods(); !slices.Equal(got, []string{"LiTh0009.jar"}) {
		t.Errorf("mods %q", got)
	}
}

func TestFailedCombinationIsNotRetried(t *testing.T) {
	t.Parallel()
	m, _, l, s := autoMachine(t, "auto_mods = true\n"+wholeDay, nil, lithium1, lithium2)
	m.failAfterReplacing("crash-early")
	r := m.running()
	eventually(t, "the failure", func() bool { return len(r.d.state.Get().Updates.Failed) == 1 })
	r.wantHeld("update.held.failed_before")
	for range 4 { // ten looks and more
		l.wait()
	}
	if n := r.beforeChanges(); n != 1 {
		t.Fatalf("%d changes tried", n)
	}
	r.wantMods(m, "lithium.jar")
	lithium2b := modVersion("LiTh0012", "gvQqBUqZ", "Lithium", "0.15.2", 2, "26.3")
	s.Set(lithium1, lithium2, lithium2b)
	_, err := r.CheckUpdates(t.Context())
	must(t, err)
	eventually(t, "another try", func() bool { return len(r.d.state.Get().Updates.Failed) == 2 })
}

// Nor is one that fails before Minecraft is started with it: each try stops Minecraft and
// makes a backup, which would take the place of the owner's.
func TestFailedBeforeTheStartIsNotRetried(t *testing.T) {
	t.Parallel()
	m, c, l, _ := autoMachine(t, "auto_mods = false\n"+wholeDay, nil, lithium1, lithium2)
	taken := filepath.Join(m.p.ServerDir, "mods", "LiTh0002.jar") // the plan does not see a link
	must(t, os.Symlink("nowhere", taken))
	r := m.running()
	for range 3 {
		c.tick()
		r.made(api.BackupRequest{Temp: true})
	}
	owner := r.automatic()
	c.tick()
	m.writeConfig("[backups]\nkeep = 4\n[updates]\nauto_mods = true\n" + wholeDay)
	eventually(t, "a change", func() bool { return r.beforeChanges() > 0 })
	r.wantHeld("update.held.failed_before")
	for range 4 {
		l.wait()
	}
	if n := r.beforeChanges(); n != 1 {
		t.Errorf("%d changes tried", n)
	}
	if got := r.automatic(); len(owner) != 3 || !slices.Equal(got, owner) {
		t.Errorf("automatic backups %q, were %q", got, owner)
	}
	r.wantMods(m, "LiTh0002.jar", "lithium.jar")
}

// A mod that is turned off does not run: its number holds nothing.
func TestOlderNumberOfAModThatIsOff(t *testing.T) {
	t.Parallel()
	back := modVersion("EaSy0009", easyauth1.Project, "EasyAuth", "0.0.1", 5, "26.3")
	m, _, _, _ := autoMachine(t, "auto_mods = true\n"+wholeDay, map[string][]byte{"easyauth.jar.disabled": easyauth1.Jar},
		lithium1, lithium2, easyauth1, back)
	r := m.running()
	r.wantMods(m, "EaSy0009.jar.disabled", "LiTh0002.jar")
}

func TestAutoOnlyWhileRunning(t *testing.T) {
	t.Parallel()
	m, _, l, s := autoMachine(t, "auto_mods = true\n"+wholeDay, nil, lithium1, lithium2)
	m.saveState(stoppedNow(t))
	r := m.boot()
	r.until("stopped")
	wantChecks(t, s, 1)
	l.wait()
	l.wait()
	if got := m.mods(); !slices.Equal(got, []string{"lithium.jar"}) || r.beforeChanges() != 0 {
		t.Errorf("mods %q", got)
	}
}

// refusing is a Modrinth whose downloads fail, or with wait, last until they are cancelled.
type refusing struct {
	modrinth
	n    *atomic.Int64
	wait bool
}

func (f refusing) Download(ctx context.Context, _ mods.File, _ string) error {
	f.n.Add(1)
	if f.wait {
		<-ctx.Done()
		return ctx.Err()
	}
	return api.Fail(http.StatusBadGateway, "fetch.http_status", "502")
}

// A failed automatic change waits for the next look, never tried again every round.
func TestAutoFailureIsHeld(t *testing.T) {
	t.Parallel()
	m, _, l, _ := autoMachine(t, "auto_mods = true\n"+wholeDay, nil, lithium1, lithium2)
	var n atomic.Int64
	m.o.modrinth = refusing{modrinth: m.o.modrinth, n: &n}
	r := m.running()
	started := r.status().Started
	r.wantHeld("fetch.http_status", "502")
	for range 4 {
		l.wait()
	}
	if got := n.Load(); got != 1 {
		t.Errorf("%d downloads", got)
	}
	if st := r.status(); !st.Started.Equal(started) || st.Phase != "running" {
		t.Errorf("Minecraft stopped: %+v", st)
	}
	if got := m.mods(); !slices.Equal(got, []string{"lithium.jar"}) || r.beforeChanges() != 0 {
		t.Errorf("mods %q", got)
	}
	m.changed()
}

// An owner who cancels an automatic change means "not now": it waits for the next look.
func TestAutoCancelIsHeld(t *testing.T) {
	t.Parallel()
	m, _, l, _ := autoMachine(t, "auto_mods = true\n"+wholeDay, nil, lithium1, lithium2)
	var n atomic.Int64
	m.o.modrinth = refusing{modrinth: m.o.modrinth, n: &n, wait: true}
	r := m.running()
	eventually(t, "the download", func() bool { return n.Load() == 1 })
	op := r.status().Operation
	if op == nil || op.Name != opUpdate {
		t.Fatalf("operation %+v", op)
	}
	must(t, r.Cancel(t.Context(), op.ID))
	eventually(t, "held by the cancel", func() bool { h := held(r); return len(h) > 0 && h[0].Key == keyCancelled })
	for range 4 {
		l.wait()
	}
	if got := n.Load(); got != 1 {
		t.Errorf("%d downloads", got)
	}
	m.changed()
}

// Without an answer to the status, nobody is said to play, and nothing is applied.
func TestAutoUnknownPlayers(t *testing.T) {
	t.Parallel()
	m, _, l, _ := autoMachine(t, "auto_mods = true\n"+wholeDay, nil, lithium1, lithium2)
	m.game.online.Store(-1)
	r := m.running()
	r.wantHeld("update.held.no_count")
	l.wait()
	if got := m.mods(); !slices.Equal(got, []string{"lithium.jar"}) || r.beforeChanges() != 0 {
		t.Fatalf("mods %q", got)
	}
	m.game.online.Store(0)
	r.wantMods(m, "LiTh0002.jar")
}

// A reason found for what has been forgotten since is not kept.
func TestHoldForgottenMeanwhile(t *testing.T) {
	t.Parallel()
	r := newMachine(t).stoppedServer()
	before := r.d.forgotten.Load()
	must(t, r.d.forgetUpdates(func(*state.State) {}))
	r.d.hold(before, i18n.Message{Key: "update.held.room"})
	if h := held(r); h != nil {
		t.Errorf("held %+v", h)
	}
	r.d.hold(r.d.forgotten.Load(), i18n.Message{Key: "update.held.room"})
	if h := held(r); len(h) != 1 || h[0].Key != "update.held.room" {
		t.Errorf("held %+v", h)
	}
}

// Fabric API is a mod like any other for the hotfix: without a version it is missing,
// while a jar that cannot be checked is not.
func TestHotfixMissingCountsFabricAPI(t *testing.T) {
	t.Parallel()
	fabricAPI := modVersion("FaPi0001", "P7dR8mSH", "Fabric API", "0.92.0", 0, "26.3")
	m := newMachine(t)
	m.modrinth(lithium1, lithium3, fabricAPI)
	m.o.findJava = onlyJava25
	r := m.stoppedServer()
	m.down.offer("26.3.1")
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "fabric-api.jar": fabricAPI.Jar, "own.jar": modrinthtest.FabricJar("own", "1")})
	u, err := r.CheckUpdates(t.Context())
	must(t, err)
	want := &state.Hotfix{
		Version:   "26.3.1",
		Missing:   []state.Jar{{File: "fabric-api.jar", Name: "Fabric API", Why: string(mods.NoVersion)}},
		Unchecked: []state.Jar{own},
	}
	if u.Found == nil || !reflect.DeepEqual(u.Found.Hotfix, want) {
		t.Errorf("hotfix %s", jsonText(u.Found))
	}
}

// The announcement of a hotfix counts the mods as the change to it does, which takes no
// test versions unless asked, also on a server that has them.
func TestHotfixMissingIsWhatTheUpgradeTurnsOff(t *testing.T) {
	t.Parallel()
	beta := modVersion("LiTh003B", "gvQqBUqZ", "Lithium", "0.15.1-beta", 3, "26.3.1")
	beta.Type = "beta"
	m := newMachine(t)
	m.modrinth(lithium1, beta)
	m.o.findJava = onlyJava25
	r := m.stoppedServer()
	m.down.offer("26.3.1")
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	m.setGame("26.3", true)
	u, err := r.CheckUpdates(t.Context())
	must(t, err)
	p, err := r.UpgradePlan(t.Context(), "26.3.1", false)
	must(t, err)
	if len(p.Off) != 1 || u.Found == nil || u.Found.Hotfix == nil || !reflect.DeepEqual(u.Found.Hotfix.Missing, p.Off) {
		t.Errorf("announced %s, the upgrade turns off %s", jsonText(u.Found), jsonText(p.Off))
	}
}

// The status says in one line how much room the last automatic backup lacked, or else why it failed.
func TestAutomaticFailedSaysWhatIsMissing(t *testing.T) {
	t.Parallel()
	full := i18n.Message{Key: "backup.no_space", Args: []string{"/b", i18n.Size(9 << 30), i18n.Size(1 << 30), i18n.Size(2 << 30)}}
	for lang, again := range map[string]string{"en": "tries again within the hour", "es": "lo vuelve a intentar antes de una hora"} {
		text := i18n.New(lang).M(automaticFailed([]i18n.Message{full}))
		if !strings.Contains(text, "8 GB") || !strings.Contains(text, "/b") || !strings.Contains(text, "mcsctl backup delete") || !strings.Contains(text, again) || strings.Contains(text, "\n") {
			t.Errorf("%s: %q", lang, text)
		}
	}
	other := []i18n.Message{{Key: "backup.no_space", Args: []string{"/b"}}}
	if got := automaticFailed(other); got.Key != "backup.automatic_failed" {
		t.Errorf("%+v", got)
	}
}

const day = 24 * time.Hour

// logFile writes name in the logs of the server, last changed age ago.
func (m *machine) logFile(name string, age time.Duration) string {
	m.t.Helper()
	p := filepath.Join(m.p.ServerDir, "logs", name)
	must(m.t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(m.t, os.WriteFile(p, []byte("12345"), 0o644))
	at := m.o.now().Add(-age)
	must(m.t, os.Chtimes(p, at, at))
	return p
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestOldLogsRemovedOnceADay(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, l := m.scheduled()
	m.install()
	m.saveState(stoppedNow(t)) // the game would rotate latest.log
	old, recent, latest := m.logFile("2026-01-01-1.log.gz", 15*day), m.logFile("2026-12-10-1.log.gz", 13*day), m.logFile("latest.log", 30*day)
	r := m.boot()
	eventually(t, "the old log removed", func() bool { return !exists(old) })
	if !exists(recent) || !exists(latest) {
		t.Error("removed a log that is not old, or latest.log")
	}
	eventually(t, "the line in the log", func() bool { return strings.Contains(m.logged(), "old logs removed: 1 files, 5 bytes") })
	for _, e := range r.status().History {
		if strings.Contains(e.Action, "log") {
			t.Errorf("in the history: %+v", e)
		}
	}
	second := m.logFile("2026-01-02-1.log.gz", 15*day)
	c.add(23 * time.Hour)
	l.wait()
	if !exists(second) {
		t.Fatal("removed again before a day")
	}
	c.add(time.Hour)
	eventually(t, "the next day", func() bool { return !exists(second) })
}

func TestMissedLogCleanupsRunOnce(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	_, l := m.scheduled()
	m.install()
	m.saveState(func(s *state.State) {
		stoppedNow(t)(s)
		s.LogsCleaned = m.o.now().Add(-72 * time.Hour)
	})
	old := m.logFile("2026-01-01-1.log.gz", 15*day)
	r := m.boot()
	eventually(t, "the old log removed", func() bool { return !exists(old) })
	l.wait()
	at := r.d.state.Get().LogsCleaned
	more := m.logFile("2026-01-02-1.log.gz", 15*day)
	l.wait()
	l.wait()
	if !exists(more) || !r.d.state.Get().LogsCleaned.Equal(at) {
		t.Errorf("ran again: %v, then %v", at, r.d.state.Get().LogsCleaned)
	}
}

func TestKeepDaysZeroKeepsTheLogs(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	_, l := m.scheduled()
	m.writeConfig("[logs]\nkeep_days = 0\n")
	m.install()
	m.saveState(stoppedNow(t))
	old := m.logFile("2026-01-01-1.log.gz", 400*day)
	r := m.boot()
	l.wait()
	l.wait()
	if !exists(old) || !r.d.state.Get().LogsCleaned.IsZero() {
		t.Fatal("removed with keep_days 0")
	}
	m.writeConfig("[logs]\nkeep_days = 1\n")
	eventually(t, "the new setting", func() bool { return !exists(old) })
}

func TestNoLogCleanupWithoutServer(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	_, l := m.scheduled()
	old := m.logFile("2026-01-01-1.log.gz", 15*day)
	r := m.boot()
	l.wait()
	l.wait()
	if !exists(old) || !r.d.state.Get().LogsCleaned.IsZero() {
		t.Error("removed without a server")
	}
}

func TestLogCleanupWaitsForOthers(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, _ := m.scheduled()
	m.shortWaits()
	m.install()
	m.saveState(func(s *state.State) {
		stoppedNow(t)(s)
		s.LogsCleaned = m.o.now().Add(-23 * time.Hour)
		s.Updates.Checked, s.LastAutomatic = m.o.now().Add(-time.Hour), m.o.now() // so that only the logs wait
	})
	old := m.logFile("2026-01-01-1.log.gz", 15*day)
	r := m.boot()
	r.until("stopped")
	op, err := r.d.ops.begin(opRestore, asker{})
	must(t, err)
	c.add(2 * time.Hour)
	r.waitsFor("removal of old logs", opRestore)
	if !exists(old) {
		t.Fatal("removed during a restore")
	}
	r.d.ops.end(op)
	eventually(t, "the removal after the restore", func() bool { return !exists(old) })
}

// A run checks the settings again once it has the slot: they may have changed since it was due.
func TestLogRemovalChecksTheSettingsAgain(t *testing.T) {
	t.Parallel()
	for name, config := range map[string]string{"off": "[logs]\nkeep_days = 0\n", "defaults": "[logs]\nkeep_days = -1\n"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.writeConfig(config)
			m.install()
			m.saveState(stoppedNow(t))
			old := m.logFile("2026-01-01-1.log.gz", 400*day)
			r := m.boot()
			r.until("stopped")
			if name == "defaults" && !r.d.settings.get().Defaulted() {
				t.Fatal("not the defaults")
			}
			must(t, r.d.removeOldLogs(t.Context()))
			if !exists(old) || !r.d.state.Get().LogsCleaned.IsZero() {
				t.Error("removed, or noted as done")
			}
		})
	}
}
