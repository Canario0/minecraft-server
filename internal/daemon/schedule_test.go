package daemon

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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
	m.saveState(func(s *state.State) { s.LastAutomatic = at })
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
	eventually(r.t, "the automatic backups", func() bool { ids = r.automatic(); return len(ids) >= n })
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
	c, l := m.scheduled()
	newGame(t, m, "Ana")
	m.writeConfig("[server]\nwarn_players = \"" + forEver + "\"\n[backups]\nwarn_players = \"0s\"\n")
	m.lastAutomatic(m.o.now())
	r := m.boot()
	r.until("running")
	r.free()
	done := r.asks(opRestart, api.StopOptions{ID: "r-1"})
	warning(t, r)
	c.add(25 * time.Hour)
	l.wait()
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
	if !hasWarning(st, "backup.automatic_failed") || !st.NextBackup.Equal(failed.At.Add(time.Hour)) {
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
	eventually(t, "the warning goes", func() bool { return !hasWarning(r.status(), "backup.automatic_failed") })
	if r.d.state.Get().AutomaticFailed != nil {
		t.Error("the failure stays")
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
	m.install()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	m.saveState(func(st *state.State) {
		stoppedNow(t)(st)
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

// While a change of the server is in progress the look waits: nothing is asked or saved.
func TestBusyCheckStaysDue(t *testing.T) {
	t.Parallel()
	c, l, r, s := withScheduledChecks(t, func(st *state.State, now time.Time) { st.Updates.Checked = now.Add(-11 * time.Hour) })
	op, err := r.d.ops.begin(opUpdate, asker{})
	must(t, err)
	c.add(time.Hour)
	l.wait()
	l.wait()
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
