// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// backupsDir is where the backups go when the settings do not say.
func (m *machine) backupsDir() string { return filepath.Join(m.p.StateDir, "backups") }

// saves are the commands about saving that got to the console of Minecraft, in order.
func (m *machine) saves() []string {
	m.t.Helper()
	var got []string
	for _, e := range m.told() {
		if strings.HasPrefix(e.text, "save-") {
			got = append(got, e.text)
		}
	}
	return got
}

// wantSaves waits until Minecraft has read what was sent to it.
func (m *machine) wantSaves(want ...string) {
	m.t.Helper()
	var got []string
	for end := time.Now().Add(patience); ; time.Sleep(2 * time.Millisecond) {
		if got = m.saves(); len(got) >= len(want) || time.Now().After(end) {
			break
		}
	}
	if !slices.Equal(got, want) {
		m.t.Errorf("saves %q, want %q", got, want)
	}
}

// clock makes the time of the service go forward only when the test says, a second each time.
type clock struct{ offset atomic.Int64 }

func (m *machine) clock() *clock {
	c := &clock{}
	m.o.now = func() time.Time { return time.Now().Add(time.Duration(c.offset.Load())) }
	return c
}

func (c *clock) tick() { c.offset.Add(int64(time.Second)) }

func (r *running) backup(req api.BackupRequest) ([]api.Progress, error) {
	var got []api.Progress
	err := r.CreateBackup(r.t.Context(), req, func(p api.Progress) { got = append(got, p) })
	return got, err
}

// made makes a backup that must go well, and returns its ID.
func (r *running) made(req api.BackupRequest) string {
	r.t.Helper()
	ps, err := r.backup(req)
	must(r.t, err)
	last := ps[len(ps)-1].Step
	if last.Key != "daemon.backup.done" {
		r.t.Fatalf("it ends with %+v", ps[len(ps)-1])
	}
	return last.Args[0]
}

func (r *running) backups() api.BackupList {
	r.t.Helper()
	l, err := r.Backups(r.t.Context(), backup.Query{})
	must(r.t, err)
	return l
}

// valid checks that the backup id is in dir and can be restored.
func valid(t *testing.T, dir, id string) backup.Info {
	t.Helper()
	s := backup.Store{Dir: dir}
	info, err := s.Get(id)
	must(t, err)
	if _, err := backup.Check(t.Context(), s.Path(id), info, nil); err != nil {
		t.Fatalf("backup %s: %v", id, err)
	}
	return info
}

// empty checks that nothing was left in dir, if it is there.
func leftNothing(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("left in %s: %q", dir, names)
	}
}

func hasWarning(st api.Status, key string) bool {
	return slices.ContainsFunc(st.Warnings, func(m i18n.Message) bool { return m.Key == key })
}

// runningServer boots a server that runs, with nobody playing.
func (m *machine) runningServer() *running {
	m.t.Helper()
	m.install()
	r := m.boot()
	r.until("running")
	r.free()
	return r
}

// stoppedServer boots a server that stays stopped.
func (m *machine) stoppedServer() *running {
	m.t.Helper()
	m.install()
	m.saveState(stoppedNow(m.t))
	r := m.boot()
	r.until("stopped")
	return r
}

func TestBackupWhileRunning(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	var counted atomic.Bool
	m.prepare = func(d *daemon) {
		d.o.backupCopied = func(string) {
			if op := d.ops.show(); op != nil && op.Step == api.StepCopying && op.Done > 0 && op.Total > 0 {
				counted.Store(true)
			}
		}
	}
	r := m.runningServer()
	before := r.status()
	ps, err := r.backup(api.BackupRequest{})
	must(t, err)
	var keys []string
	for _, p := range ps {
		keys = append(keys, p.Step.Key+p.Warning.Key)
	}
	if want := []string{"daemon.backup.saving", "daemon.backup.copying", "daemon.backup.checking", "daemon.backup.done"}; !slices.Equal(keys, want) {
		t.Fatalf("steps %q, want %q", keys, want)
	}
	done := ps[len(ps)-1].Step.Args
	id := done[0]
	info := valid(t, m.backupsDir(), id)
	created, err := time.Parse(time.RFC3339, done[1])
	size, ok := i18n.SizeOf(done[2])
	if err != nil || !created.Equal(info.Created.Truncate(time.Second)) && !created.Equal(info.Created) || !ok || size != info.Size {
		t.Errorf("done %q, backup %+v", done, info)
	}
	m.wantSaves("save-off", "save-all flush", "save-on")
	l := r.backups()
	if len(l.Page.Items) != 1 || l.Dir != m.backupsDir() {
		t.Fatalf("%+v", l)
	}
	if got := l.Page.Items[0]; got.ID != id || got.Kind != backup.Manual || !got.Permanent || got.User != me(t) || got.Loader != "fabric" || got.GameVersion != "26.3" || got.Version != "1.2.3" {
		t.Errorf("%+v", got)
	}
	st := r.status()
	if st.LastBackup == nil || st.LastBackup.ID != id || st.LastBackup.Kind != backup.Manual || st.LastBackup.Size != info.Size || !st.LastBackup.At.Equal(info.Created) {
		t.Errorf("last %+v", st.LastBackup)
	}
	if len(st.History) == 0 || st.History[0].Action != "backup" || st.History[0].User != me(t) || st.History[0].Detail != id {
		t.Errorf("history %+v", st.History)
	}
	if st.Phase != "running" || !st.Started.Equal(before.Started) {
		t.Errorf("%+v", st)
	}
	if !counted.Load() {
		t.Error("the operation never said how much was copied")
	}
	if fi, err := os.Stat(m.backupsDir()); err != nil || fi.Mode().Perm() != 0o750 {
		t.Errorf("the folder: %v %v", fi.Mode(), err)
	}
}

// fullDisk is a disk that has no room left.
type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) {
	return 0, &fs.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}
}

func TestSaveOnAlwaysComesBack(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.backupWrap = func(io.Writer) io.Writer { return fullDisk{} }
	r := m.runningServer()
	before := r.status()
	_, err := r.backup(api.BackupRequest{})
	wantKey(t, err, "backup.disk_full")
	m.wantSaves("save-off", "save-all flush", "save-on")
	leftNothing(t, m.backupsDir())
	if st := r.status(); st.Phase != "running" || !st.Started.Equal(before.Started) || st.LastBackup != nil {
		t.Errorf("%+v", st)
	}
}

func TestSaveNotConfirmed(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.fake("no-save", "")
	m.o.saveWait = 50 * time.Millisecond
	r := m.runningServer()
	_, err := r.backup(api.BackupRequest{})
	wantKey(t, err, "backup.save_timeout")
	if args := api.Messages(err)[0].Args; !slices.Equal(args, []string{"1"}) {
		t.Errorf("seconds %q", args)
	}
	m.wantSaves("save-off", "save-all flush", "save-on")
	leftNothing(t, m.backupsDir())
	if st := r.status(); st.Phase != "running" {
		t.Errorf("%+v", st)
	}
}

// A person's command while a backup has the console is refused at once and never sent:
// its answer could pass for the save, or it could turn saving on.
func TestCommandRefusedDuringBackup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.fake("no-save", "")
	m.o.saveWait = 3 * time.Second
	r := m.runningServer()
	backedUp := make(chan error, 1)
	go func() {
		_, err := r.backup(api.BackupRequest{})
		backedUp <- err
	}()
	m.wantSaves("save-off", "save-all flush")
	_, err := r.Command(t.Context(), "save-all")
	wantKey(t, err, "daemon.busy_backup")
	select {
	case err := <-backedUp:
		t.Fatalf("the backup ended first: %v", err)
	default:
	}
	wantKey(t, <-backedUp, "backup.save_timeout")
	_, err = r.Command(t.Context(), "save-on")
	must(t, err)
	m.wantSaves("save-off", "save-all flush", "save-on", "save-on")
}

func TestCancelledCommandNeverSent(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.runningServer()
	r.d.console.Lock() // as our own list holds it
	ctx, cancel := context.WithCancel(t.Context())
	sent := make(chan error, 1)
	go func() {
		_, err := r.d.Command(ctx, "", "save-all")
		sent <- err
	}()
	cancel()
	select {
	case err := <-sent:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the command: %v", err)
		}
	case <-time.After(patience):
		t.Error("the command still waits after its request was cancelled")
	}
	r.d.console.Unlock()
	_, err := r.Command(t.Context(), "save-on")
	must(t, err)
	m.wantSaves("save-on")
}

// Neither a backup nor a command takes a free console during a handoff, or once its context ended.
func TestConsoleRefusedDuringAHandoffOrAfterTheContext(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	refused := func(name string, ctx context.Context, want error) {
		t.Helper()
		err := r.d.holdConsole(ctx, patience)
		if err == nil {
			r.d.letConsole()
		}
		if !errors.Is(err, want) {
			t.Errorf("%s: holdConsole = %v, want %v", name, err, want)
		}
		if r.d.backingUp.Load() {
			t.Errorf("%s: a backup is still marked as holding the console", name)
		}
		err = r.d.useConsole(ctx, false)
		if err == nil {
			r.d.console.RUnlock()
		}
		if !errors.Is(err, want) {
			t.Errorf("%s: useConsole = %v, want %v", name, err, want)
		}
	}
	refused("ended context", ended, context.Canceled)
	r.d.handing.Store(true)
	refused("handoff", t.Context(), supervisor.ErrHandingOver)
	r.d.handing.Store(false)
}

func TestBackupConsoleWaitIsBounded(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.saveWait = 50 * time.Millisecond
	r := m.runningServer()
	r.d.console.RLock() // as a command that does not end
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	err := r.CreateBackup(ctx, api.BackupRequest{}, func(api.Progress) {})
	cancel()
	r.d.console.RUnlock()
	wantKey(t, err, "backup.console_busy")
	leftNothing(t, m.backupsDir())
	_, err = r.Command(t.Context(), "save-on")
	must(t, err)
	m.wantSaves("save-on") // nothing was sent for the backup
}

func TestBackupWhileStopped(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.stoppedServer()
	id := r.made(api.BackupRequest{Temp: true})
	info := valid(t, m.backupsDir(), id)
	if info.Kind != backup.Automatic || info.Permanent {
		t.Errorf("%+v", info)
	}
	if got := m.saves(); len(got) != 0 {
		t.Errorf("saves %q", got)
	}
	if st := r.status(); st.Phase != "stopped" {
		t.Errorf("%+v", st)
	}
}

func TestBackupWhileStarting(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.fake("slow", forEver)
	m.install()
	r := m.boot()
	r.until("starting")
	_, err := r.backup(api.BackupRequest{})
	wantKey(t, err, "backup.not_steady")
	leftNothing(t, m.backupsDir())
}

func TestBackupNeedsAServer(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.boot()
	_, err := r.backup(api.BackupRequest{})
	wantKey(t, err, "daemon.not_configured")
	if l := r.backups(); len(l.Problem) == 0 || l.Problem[0].Key != "daemon.not_configured" {
		t.Errorf("%+v", l)
	}
}

func TestBackupWarnsPlayers(t *testing.T) {
	t.Parallel()
	warn := func(t *testing.T, wait string) (*machine, *running) {
		m := newMachine(t)
		newGame(t, m, "Ana")
		m.writeConfig(fmt.Sprintf("[backups]\nwarn_players = %q\n[ui]\nlanguage = \"en\"\n", wait))
		r := m.boot()
		r.until("running")
		r.free()
		return m, r
	}
	const (
		soon      = "[Server] A backup of the world begins in 1 second"
		finished  = "[Server] The backup of the world is done"
		cancelled = "[Server] Cancelled: there will be no backup now"
		now       = "[Server] A backup of the world begins now"
	)
	t.Run("warned", func(t *testing.T) {
		t.Parallel()
		m, r := warn(t, "1s")
		r.made(api.BackupRequest{})
		m.wantTold(soon, "save-off", "save-all flush", "save-on", finished)
	})
	t.Run("cancelled", func(t *testing.T) {
		t.Parallel()
		m, r := warn(t, forEver)
		done := make(chan error, 1)
		go func() { _, err := r.backup(api.BackupRequest{ID: "b-1"}); done <- err }()
		op := warning(t, r)
		if op.Name != opBackup || !op.Cancellable || op.ID != "b-1" || op.User != me(t) {
			t.Errorf("%+v", op)
		}
		must(t, r.Cancel(t.Context(), "b-1"))
		wantKey(t, <-done, "daemon.cancelled")
		m.wantTold("[Server] A backup of the world begins in 1000 seconds", cancelled)
		leftNothing(t, m.backupsDir())
		if h := r.status().History; len(h) == 0 || h[0].Action != "cancel" || h[0].Detail != opBackup {
			t.Errorf("history %+v", h)
		}
	})
	t.Run("failed", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t)
		m.o.backupWrap = func(io.Writer) io.Writer { return fullDisk{} }
		newGame(t, m, "Ana")
		m.writeConfig("[backups]\nwarn_players = \"1s\"\n[ui]\nlanguage = \"en\"\n")
		r := m.boot()
		r.until("running")
		r.free()
		_, err := r.backup(api.BackupRequest{})
		wantKey(t, err, "backup.disk_full")
		m.wantTold(soon, "save-off", "save-all flush", "save-on", "[Server] The backup could not be made; play on")
	})
	t.Run("now", func(t *testing.T) {
		t.Parallel()
		m, r := warn(t, forEver)
		r.made(api.BackupRequest{Now: true})
		m.wantTold(now, "save-off", "save-all flush", "save-on", finished)
	})
}

func TestNoSpaceDoesNotStart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.freeSpace = func(string) (uint64, uint64, error) { return 10, 100 << 30, nil }
	r := m.runningServer()
	_, err := r.backup(api.BackupRequest{})
	wantKey(t, err, "backup.no_space")
	msg := api.Messages(err)[0]
	if have, ok := i18n.SizeOf(msg.Args[2]); !ok || have != 10 || msg.Args[0] != m.backupsDir() {
		t.Errorf("%q", msg.Args)
	}
	if need, ok := i18n.SizeOf(msg.Args[1]); !ok || need < backup.Margin+5<<30 {
		t.Errorf("it needs %d", need)
	}
	if got := m.saves(); len(got) != 0 {
		t.Errorf("saves %q", got)
	}
	leftNothing(t, m.backupsDir())
}

// The plan of a backup says what it lacks and what would make room, and makes nothing.
func TestBackupPlan(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	var free atomic.Uint64
	free.Store(1 << 50)
	const total = 1 << 51
	m.o.freeSpace = func(string) (uint64, uint64, error) { return free.Load(), total, nil }
	r := m.stoppedServer()
	if p, err := r.BackupPlan(t.Context()); err != nil || p.Problems != nil || p.Free != nil {
		t.Fatalf("%+v, %v", p, err)
	}
	var temps []string
	for range 2 {
		c.tick()
		temps = append(temps, r.made(api.BackupRequest{Temp: true}))
	}
	copied, err := backup.Measure(t.Context(), backup.Source{Dir: m.p.ServerDir})
	must(t, err)
	free.Store(uint64(copied) + backup.Margin + backup.Reserve(total) - 1)
	p, err := r.BackupPlan(t.Context())
	must(t, err)
	if len(p.Problems) != 1 || p.Problems[0].Key != "backup.no_space" || p.Free == nil || !slices.Equal(p.Free.IDs, temps[:1]) {
		t.Fatalf("%+v", p)
	}
	if got := ids(r.backups()); len(got) != 2 {
		t.Errorf("backups %q", got)
	}
	must(t, r.FreeBackups(t.Context(), p.Free.IDs))
}

// A plan is a look: it never makes the folder of backups, which the first backup makes.
func TestPlansMakeNoFolder(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.stoppedServer()
	must(t, os.RemoveAll(m.backupsDir()))
	if p, err := r.BackupPlan(t.Context()); err != nil || p.Problems != nil {
		t.Fatalf("%+v, %v", p, err)
	}
	if p, err := r.DeletePlan(t.Context()); err != nil || p.Problems != nil {
		t.Fatalf("%+v, %v", p, err)
	}
	if _, err := os.Stat(m.backupsDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("made by a plan: %v", err)
	}
	r.made(api.BackupRequest{})
}

func TestKeepsTheReserve(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	var free, total atomic.Uint64
	m.o.freeSpace = func(string) (uint64, uint64, error) { return free.Load(), total.Load(), nil }
	r := m.stoppedServer()
	size, err := backup.Measure(t.Context(), backup.Source{Dir: m.p.ServerDir})
	must(t, err)
	copied := uint64(size) + backup.Margin
	for _, tt := range []struct {
		disk, reserve uint64
	}{
		{100 << 30, 5 << 30}, {10 << 30, 1 << 30},
	} {
		total.Store(tt.disk)
		free.Store(copied + tt.reserve - 1<<30)
		_, err := r.backup(api.BackupRequest{})
		wantKey(t, err, "backup.no_space")
		if msgs := api.Messages(err); len(msgs) == 1 {
			if reserve, ok := i18n.SizeOf(msgs[0].Args[3]); !ok || uint64(reserve) != tt.reserve {
				t.Errorf("disk of %d: reserve %q", tt.disk, msgs[0].Args[3])
			}
			if text := i18n.New("en").M(msgs[0]); !strings.Contains(text, i18n.New("en").Bytes(int64(tt.reserve))) {
				t.Errorf("the reserve is not said: %s", text)
			}
		}
		free.Store(copied + tt.reserve + 1<<20)
		r.made(api.BackupRequest{Temp: true})
	}
}

// counting counts what is written through it.
type counting struct {
	w io.Writer
	n *atomic.Int64
}

func (c counting) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n.Add(int64(n))
	return n, err
}

func TestStopsWhenTheDiskFills(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	var written atomic.Int64
	m.o.backupWrap = func(w io.Writer) io.Writer { return counting{w, &written} }
	m.o.freeSpace = func(string) (uint64, uint64, error) {
		if written.Load() >= backup.Margin { // somebody else fills the disk
			return 1 << 30, 100 << 30, nil
		}
		return 50 << 30, 100 << 30, nil
	}
	m.install()
	// What does not compress, so that more than 64 MiB are written.
	noise := make([]byte, backup.Margin+8<<20)
	rand.Read(noise)
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "noise.dat"), noise, 0o644))
	r := m.boot()
	r.until("running")
	r.free()
	before := r.status()
	_, err := r.backup(api.BackupRequest{})
	wantKey(t, err, "backup.no_space")
	if written.Load() < backup.Margin || written.Load() >= int64(len(noise)) {
		t.Errorf("%d bytes written", written.Load())
	}
	m.wantSaves("save-off", "save-all flush", "save-on")
	leftNothing(t, m.backupsDir())
	if st := r.status(); st.Phase != "running" || !st.Started.Equal(before.Started) {
		t.Errorf("%+v", st)
	}
}

// A folder of backups that others could fill or replace is never used: what is restored
// from it runs as the service.
func TestUntrustedBackupFolderIsRefused(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		folder, parent fs.FileMode
		other          bool // the folder is of another user than the service's
		refused        bool
	}{
		"0750":                        {0o750, 0o755, false, false},
		"a sticky parent":             {0o750, 0o777 | fs.ModeSticky, false, false},
		"writable by the group":       {0o770, 0o755, false, true},
		"of another user":             {0o750, 0o755, true, true},
		"a parent writable by others": {0o750, 0o770, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			parent := filepath.Join(filepath.Dir(m.p.StateDir), "mnt")
			dir := filepath.Join(parent, "backups")
			must(t, os.MkdirAll(dir, 0o750))
			m.writeConfig(fmt.Sprintf("[backups]\ndir = %q\n", dir))
			id := "20261216-120000-ABCDE"
			if tt.other {
				m.o.account.uid = os.Getuid() + 1
			}
			r := m.stoppedServer()
			if !tt.other {
				id = r.made(api.BackupRequest{})
			}
			must(t, os.Chmod(dir, tt.folder))
			must(t, os.Chmod(parent, tt.parent))
			t.Cleanup(func() { os.Chmod(parent, 0o755) })
			_, backupErr := r.backup(api.BackupRequest{})
			_, restoreErr := r.RestorePlan(t.Context(), id)
			del, err := r.DeletePlan(t.Context())
			must(t, err)
			freeErr := r.FreeBackups(t.Context(), []string{id})
			if !tt.refused {
				if backupErr != nil || restoreErr != nil || del.Problems != nil {
					t.Errorf("%v, %v, %+v", backupErr, restoreErr, del)
				}
				return
			}
			wantKey(t, backupErr, "backup.dir_unsafe")
			wantKey(t, restoreErr, "backup.dir_unsafe")
			wantKey(t, freeErr, "backup.dir_unsafe")
			if len(del.Problems) == 0 || del.Problems[0].Key != "backup.dir_unsafe" {
				t.Errorf("%+v", del)
			}
			culprit := dir
			if tt.parent&0o020 != 0 {
				culprit, err = filepath.EvalSymlinks(parent)
				must(t, err)
			}
			if text := api.Text(i18n.New("en"), backupErr); !strings.Contains(text, "This one is not so: "+culprit) || strings.Contains(text, "sudo") {
				t.Errorf("%s", text)
			}
		})
	}
}

// A link far above the folder can be changed after it was looked at.
func TestBackupFolderBelowAFolderOfOthersIsRefused(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	base, err := filepath.EvalSymlinks(filepath.Dir(m.p.StateDir))
	must(t, err)
	must(t, os.MkdirAll(filepath.Join(base, "real", "mcsctl", "backups"), 0o750))
	shared := filepath.Join(base, "shared")
	must(t, os.Mkdir(shared, 0o750))
	must(t, os.Symlink(filepath.Join(base, "real"), filepath.Join(shared, "link")))
	m.writeConfig(fmt.Sprintf("[backups]\ndir = %q\n", filepath.Join(shared, "link", "mcsctl", "backups")))
	r := m.stoppedServer()
	id := r.made(api.BackupRequest{})
	must(t, os.Chmod(shared, 0o770))
	_, err = r.RestorePlan(t.Context(), id)
	wantKey(t, err, "backup.dir_unsafe")
	if text := api.Text(i18n.New("en"), err); !strings.Contains(text, "This one is not so: "+shared+".") {
		t.Errorf("%s", text)
	}
}

func TestMissingBackupFolder(t *testing.T) {
	t.Parallel()
	place := filepath.Join(t.TempDir(), "it's")
	must(t, os.Mkdir(place, 0o755))
	dir := filepath.Join(place, "backups")
	for mode, want := range map[fs.FileMode]string{
		0o755: "(sudo install -d -o minecraft -g minecraft -m 0750 " + shellQuote(dir) + ")",
		0o777: "others can in ",
	} {
		must(t, os.Chmod(place, mode))
		err := missingFolder(dir, os.Getuid())
		// Where the temporary folder is in /tmp, others can always write above.
		if msgs := api.Messages(err); mode == 0o755 && msgs[0].Key == "backup.dir_misplaced" && msgs[0].Args[1] == "/tmp" {
			continue
		}
		if text := api.Text(i18n.New("en"), err); !strings.Contains(text, want) || strings.Contains(text, "sudo") != (mode == 0o755) {
			t.Errorf("%o: %s", mode, text)
		}
	}
}

func TestUnmountedBackupDisk(t *testing.T) {
	t.Parallel()
	still := func(t *testing.T, r *running, key string) {
		t.Helper()
		st := r.status()
		if !hasWarning(st, key) || st.Phase != "running" {
			t.Errorf("%+v", st)
		}
		if l := r.backups(); len(l.Problem) == 0 || l.Problem[0].Key != key {
			t.Errorf("%+v", l)
		}
	}
	t.Run("missing", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t)
		dir := filepath.Join(filepath.Dir(m.p.StateDir), "mnt", "backups")
		m.writeConfig(fmt.Sprintf("[backups]\ndir = %q\n", dir))
		r := m.runningServer()
		_, err := r.backup(api.BackupRequest{})
		wantKey(t, err, "backup.dir_misplaced")
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("it was created: %v", err)
		}
		still(t, r, "backup.dir_misplaced")
		leftNothing(t, m.backupsDir())
	})
	t.Run("unmounted", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t)
		dir := filepath.Join(filepath.Dir(m.p.StateDir), "mnt")
		must(t, os.Mkdir(dir, 0o750))
		m.writeConfig(fmt.Sprintf("[backups]\ndir = %q\n", dir))
		r := m.runningServer()
		valid(t, dir, r.made(api.BackupRequest{}))
		if got := m.state().Get().BackupsMarked; !slices.Equal(got, []string{dir}) {
			t.Fatalf("marked %q", got)
		}
		// The disk goes, and its mount point stays.
		must(t, os.RemoveAll(dir))
		must(t, os.Mkdir(dir, 0o750))
		_, err := r.backup(api.BackupRequest{})
		wantKey(t, err, "backup.dir_unmounted")
		still(t, r, "backup.dir_unmounted")
		leftNothing(t, dir)
		id := r.status().History[0].Detail
		_, err = r.KeepBackup(t.Context(), id)
		wantKey(t, err, "backup.dir_unmounted")
		wantKey(t, r.DeleteBackup(t.Context(), id), "backup.dir_unmounted")
		wantKey(t, r.FreeBackups(t.Context(), []string{id}), "backup.dir_unmounted")
	})
	t.Run("mounted again", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t)
		m.o.backupsEvery = time.Millisecond
		dir := filepath.Join(filepath.Dir(m.p.StateDir), "mnt")
		must(t, os.Mkdir(dir, 0o750))
		m.writeConfig(fmt.Sprintf("[backups]\ndir = %q\n", dir))
		r := m.runningServer()
		id := r.made(api.BackupRequest{})
		mark := filepath.Join(dir, ".mcsctl-backups")
		must(t, os.Rename(mark, mark+".away"))
		eventually(t, "the status says it", func() bool { return hasWarning(r.status(), "backup.dir_unmounted") })
		must(t, os.Rename(mark+".away", mark))
		eventually(t, "the warning goes", func() bool {
			st := r.status()
			return !hasWarning(st, "backup.dir_unmounted") && st.LastBackup != nil && st.LastBackup.ID == id
		})
	})
	t.Run("not writable", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t)
		dir := filepath.Join(filepath.Dir(m.p.StateDir), "mnt")
		must(t, os.Mkdir(dir, 0o550))
		t.Cleanup(func() { os.Chmod(dir, 0o750) })
		m.writeConfig(fmt.Sprintf("[backups]\ndir = %q\n", dir))
		r := m.runningServer()
		_, err := r.backup(api.BackupRequest{})
		wantKey(t, err, "backup.dir_not_writable")
		still(t, r, "backup.dir_not_writable")
		if text := api.Text(i18n.New("en"), err); !strings.Contains(text, "sudo -u minecraft chmod u+rwx "+dir) {
			t.Error(text)
		}
	})
	t.Run("default", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t)
		r := m.runningServer()
		must(t, os.RemoveAll(m.backupsDir()))
		valid(t, m.backupsDir(), r.made(api.BackupRequest{}))
		if fi, err := os.Stat(m.backupsDir()); err != nil || fi.Mode().Perm() != 0o750 {
			t.Errorf("%v %v", fi, err)
		}
		if _, err := os.Stat(filepath.Join(m.backupsDir(), ".mcsctl-backups")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the folder of the service has a mark: %v", err)
		}
		if st := r.status(); slices.ContainsFunc(st.Warnings, func(m i18n.Message) bool { return strings.HasPrefix(m.Key, "backup.") }) {
			t.Errorf("%+v", st.Warnings)
		}
	})
}

func TestReadOnlyBackupDir(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.readOnly = func(dir string) bool { return dir == m.backupsDir() }
	r := m.runningServer()
	_, err := r.backup(api.BackupRequest{})
	wantKey(t, err, "backup.dir_read_only")
	text := api.Text(i18n.New("en"), err)
	for _, want := range []string{"sudo systemctl edit mcsctl", "ReadWritePaths=-" + m.backupsDir()} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is not in %q", want, text)
		}
	}
	if st := r.status(); !hasWarning(st, "backup.dir_read_only") || st.Phase != "running" {
		t.Errorf("%+v", st)
	}
	if got := m.saves(); len(got) != 0 {
		t.Errorf("saves %q", got)
	}
}

// hold makes the copy wait after its first file, until release is closed or the service
// ends. copying is closed when it waits.
func (m *machine) hold() (copying, release chan struct{}) {
	copying, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	m.prepare = func(d *daemon) {
		d.o.backupCopied = func(string) {
			once.Do(func() {
				close(copying)
				select {
				case <-release:
				case <-d.ops.base.Done():
				}
			})
		}
	}
	return copying, release
}

func TestOneBackupAtATime(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	copying, release := m.hold()
	r := m.runningServer()
	done := make(chan error, 1)
	go func() { _, err := r.backup(api.BackupRequest{}); done <- err }()
	<-copying
	_, err := r.backup(api.BackupRequest{})
	wantKey(t, err, "daemon.busy_backup")
	wantKey(t, r.Stop(t.Context(), api.StopOptions{}), "daemon.busy_backup")
	if op := r.status().Operation; op == nil || op.Name != opBackup || op.Step != api.StepCopying || op.Cancellable {
		t.Errorf("%+v", op)
	}
	close(release)
	must(t, <-done)
	if st := r.status(); st.Phase != "running" {
		t.Errorf("%+v", st)
	}
}

func TestReloadWaitsForABackup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	copying, release := m.hold()
	r := m.runningServer()
	done := make(chan error, 1)
	go func() { _, err := r.backup(api.BackupRequest{}); done <- err }()
	<-copying
	type took struct {
		op   *operation
		last *api.BackupBrief
		err  error
	}
	steady := make(chan took, 1)
	go func() {
		op, err := r.d.steady(t.Context(), time.Now())
		steady <- took{op, r.d.Status(false).LastBackup, err}
	}()
	close(release)
	must(t, <-done)
	got := <-steady
	must(t, got.err)
	r.d.ops.end(got.op)
	if got.last == nil {
		t.Fatal("the handoff began before the backup ended")
	}
	valid(t, m.backupsDir(), got.last.ID)
}

func TestShutdownDuringABackup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	copying, _ := m.hold()
	r := m.runningServer()
	go r.backup(api.BackupRequest{})
	<-copying
	r.shutdown()
	leftNothing(t, m.backupsDir())
}

func TestRetentionAfterABackup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	m.writeConfig("[backups]\nkeep = 2\n")
	r := m.stoppedServer()
	manual := r.made(api.BackupRequest{})
	var temps []string
	for range 3 {
		c.tick()
		temps = append(temps, r.made(api.BackupRequest{Temp: true}))
	}
	var got []string
	for _, b := range r.backups().Page.Items {
		got = append(got, b.ID)
	}
	if want := []string{temps[2], temps[1], manual}; !slices.Equal(got, want) {
		t.Errorf("backups %q, want %q", got, want)
	}
	for _, e := range r.status().History {
		if e.Action != "backup" {
			t.Errorf("history %+v", e)
		}
	}
}

func TestUnsteadyIsSaid(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	changing := filepath.Join(m.p.ServerDir, "changing.dat")
	must(t, os.WriteFile(changing, []byte("x"), 0o644))
	m.o.backupCopied = func(rel string) {
		if rel == "changing.dat" {
			f, err := os.OpenFile(changing, os.O_APPEND|os.O_WRONLY, 0)
			if err == nil {
				f.WriteString("+")
				f.Close()
			}
		}
	}
	m.saveState(stoppedNow(t))
	r := m.boot()
	ps, err := r.backup(api.BackupRequest{})
	must(t, err)
	i := slices.IndexFunc(ps, func(p api.Progress) bool { return p.Warning.Key != "" })
	if i < 0 || ps[i].Warning.Key != "backup.unsteady" || !slices.Equal(ps[i].Warning.Args, []string{"1"}) {
		t.Errorf("%+v", ps)
	}
	if ps[len(ps)-1].Step.Key != "daemon.backup.done" {
		t.Errorf("%+v", ps)
	}
}

func TestLeftoversCleanedAtStart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	must(t, os.MkdirAll(m.backupsDir(), 0o750))
	part := filepath.Join(m.backupsDir(), ".20261216-120000-ABCDE.tar.gz.part")
	must(t, os.WriteFile(part, []byte("half"), 0o640)) // the machine is back a moment after a cut
	orphan := filepath.Join(m.backupsDir(), "20261216-110000-ABCDE.tar.gz")
	must(t, os.WriteFile(orphan, []byte("of a person"), 0o640))
	m.boot()
	eventually(t, "the leftover is removed", func() bool { _, err := os.Stat(part); return errors.Is(err, fs.ErrNotExist) })
	if _, err := os.Stat(orphan); err != nil {
		t.Errorf("an archive without a ficha: %v", err)
	}
	if !strings.Contains(m.logged(), orphan) {
		t.Errorf("the log does not name it:\n%s", m.logged())
	}
}

// A backups disk that hangs delays neither the start nor the API; a backup waits for the
// leftovers to be cleaned.
func TestHungBackupsDiskDelaysNothing(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	hung := make(chan struct{})
	m.o.cleaning = func() { <-hung }
	m.install()
	r := m.boot()
	r.until("running") // the API answers
	backedUp := make(chan error, 1)
	go func() { _, err := r.backup(api.BackupRequest{Now: true}); backedUp <- err }()
	close(hung)
	must(t, <-backedUp)
}

// After a handoff the process before has cleaned: the new one does not touch the disk for it.
func TestNoCleanAfterAHandoff(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	must(t, os.MkdirAll(m.backupsDir(), 0o750))
	part := filepath.Join(m.backupsDir(), ".20261216-120000-ABCDE.tar.gz.part")
	must(t, os.WriteFile(part, []byte("of the one before"), 0o640))
	var cleaned atomic.Bool
	m.o.cleaning = func() { cleaned.Store(true) }
	_, d := m.takeOver()
	eventually(t, "the folder is looked at", func() bool { return d.seen.Load() != nil })
	if _, err := os.Stat(part); err != nil || cleaned.Load() {
		t.Errorf("cleaned: %v %v", cleaned.Load(), err)
	}
}

func TestBackupDirChanged(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.writeConfig("[ui]\nlanguage = \"en\"\n")
	r := m.stoppedServer()
	r.made(api.BackupRequest{})
	if r.status().LastBackup == nil {
		t.Fatal("no last backup")
	}
	dir := filepath.Join(filepath.Dir(m.p.StateDir), "elsewhere")
	m.writeConfig(fmt.Sprintf("[backups]\ndir = %q\n[ui]\nlanguage = \"en\"\n", dir))
	eventually(t, "the new folder is looked at", func() bool { return hasWarning(r.status(), "backup.dir_misplaced") })
	if l := r.backups(); l.Dir != dir || len(l.Page.Items) != 0 {
		t.Errorf("%+v", l)
	}
	if st := r.status(); st.LastBackup != nil {
		t.Errorf("the last backup of another folder: %+v", st.LastBackup)
	}
}

func TestKeepAndDeleteBackups(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	r := m.stoppedServer()
	first := r.made(api.BackupRequest{Temp: true})
	c.tick()
	second := r.made(api.BackupRequest{Temp: true})
	if info, err := r.BackupInfo(t.Context(), first); err != nil || info.ID != first || info.Permanent || info.Size == 0 {
		t.Errorf("info %+v %v", info, err)
	}
	for id, key := range map[string]string{"../x": "backup.bad_id", "20261216-120000-ABCDE": "backup.not_found"} {
		if _, err := r.BackupInfo(t.Context(), id); err == nil || !strings.Contains(fmt.Sprint(api.Messages(err)), key) {
			t.Errorf("%s: %v", id, err)
		}
	}
	info, err := r.KeepBackup(t.Context(), first)
	if err != nil || !info.Permanent || info.ID != first {
		t.Errorf("%+v %v", info, err)
	}
	must(t, r.DeleteBackup(t.Context(), second))
	eventually(t, "the last backup is the first", func() bool { st := r.status(); return st.LastBackup != nil && st.LastBackup.ID == first })
	err = r.DeleteBackup(t.Context(), second)
	if e, ok := err.(*api.Error); !ok || e.Code != 404 || e.Msgs[0].Key != "backup.not_found" {
		t.Errorf("%v", err)
	}
	h := r.status().History
	if len(h) < 2 || h[0].Action != "backup_deleted" || h[0].Detail != second || h[1].Action != "backup_kept" || h[1].Detail != first || h[0].User != me(t) {
		t.Errorf("history %+v", h)
	}
}

// D13: without room, the oldest temporary backups that would make it are offered, and
// only those can be removed that way.
func TestFreeBackupsKeepsTheRules(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	var free atomic.Uint64
	free.Store(1 << 50)
	m.o.freeSpace = func(string) (uint64, uint64, error) { return free.Load(), 1 << 51, nil }
	r := m.stoppedServer()
	permanent := r.made(api.BackupRequest{})
	c.tick()
	old := r.made(api.BackupRequest{Temp: true})
	c.tick()
	newest := r.made(api.BackupRequest{Temp: true})

	size, err := backup.Measure(t.Context(), backup.Source{Dir: m.p.ServerDir})
	must(t, err)
	free.Store(uint64(size) + backup.Margin + backup.Reserve(1<<51) - 1) // one byte short
	_, err = r.backup(api.BackupRequest{})
	wantKey(t, err, "backup.no_space")
	e, ok := err.(*api.Error)
	if !ok || e.Free == nil || !slices.Equal(e.Free.IDs, []string{old}) || e.Free.Bytes == 0 {
		t.Fatalf("%#v", err)
	}
	for _, ids := range [][]string{{permanent}, {newest}, {old, newest}, {old, permanent}, {old, old}} {
		if err := r.FreeBackups(t.Context(), ids); err != api.ErrFreeChanged {
			t.Errorf("%q: %v", ids, err)
		}
	}
	if err := r.FreeBackups(t.Context(), []string{old}, old); err != api.ErrFreeChanged {
		t.Errorf("a protected one: %v", err)
	}
	if n := len(r.backups().Page.Items); n != 3 {
		t.Fatalf("%d backups", n)
	}
	must(t, r.FreeBackups(t.Context(), e.Free.IDs))
	free.Store(free.Load() + e.Free.Bytes) // as the disk would have
	c.tick()
	made := r.made(api.BackupRequest{})
	var got []string
	for _, b := range r.backups().Page.Items {
		got = append(got, b.ID)
	}
	if want := []string{made, newest, permanent}; !slices.Equal(got, want) {
		t.Errorf("backups %q, want %q", got, want)
	}
	if h := r.status().History; len(h) < 2 || h[1].Action != "backup_deleted" || h[1].Detail != old || h[1].User != me(t) {
		t.Errorf("history %+v", h)
	}
}

func TestSaved(t *testing.T) {
	for line, want := range map[string]bool{
		"[12:58:21] [Server thread/INFO]: Saved the game":               true,
		"[12:58:21] [Server thread/INFO]: System chat: Saved the game":  true, // Minecraft 26
		"[12:58:21 INFO]: Saved the game":                               true,
		"[12:58:21 INFO]: System chat: Saved the game":                  true,
		"[12:58:21] [Server thread/INFO]: <Ana> Saved the game":         false,
		"[12:58:21] [Worker/INFO]: System chat: Saved the game":         false,
		"[12:58:21 INFO]: <Ana> System chat: Saved the game":            false,
		"[12:58:21] [Server thread/INFO]: System chat: Saving the game": false,
	} {
		if got := saved(line); got != want {
			t.Errorf("%q: %v", line, got)
		}
	}
}

func TestDefaultBackupsDirWithASlash(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.writeConfig("[backups]\ndir = \"/var/lib/mcsctl/backups/\"\n")
	r := m.boot()
	if dir, own := r.d.backupsDir(); own || dir != m.backupsDir() {
		t.Errorf("got %q, own %v", dir, own)
	}
}

func TestBackupReadErrorIs500(t *testing.T) {
	t.Parallel()
	for key, code := range map[string]int{
		"backup.cannot_read":    500,
		"backup.cannot_extract": 500,
		"backup.not_found":      404,
		"backup.bad_id":         400,
	} {
		wantCode(t, backupError(backupFailure(key)), code, key)
	}
}

func backupFailure(key string) *backup.Error {
	e := &backup.Error{}
	e.Msg = i18n.Message{Key: key}
	return e
}

func TestUnrestorableLeavesOtherErrorsAlone(t *testing.T) {
	t.Parallel()
	other := i18n.NewError(nil, "loader.not_empty", "/x")
	if got := unrestorable(other); got != error(other) {
		t.Errorf("a non-backup error became %T", got)
	}
	if _, ok := unrestorable(backupFailure("backup.corrupt")).(*detailed); !ok {
		t.Error("a backup error was not made a conflict")
	}
}
