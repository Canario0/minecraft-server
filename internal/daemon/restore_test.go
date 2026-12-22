// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/handoff"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

// world writes what tells one world from another: its level.dat, the whitelist, and a
// file that only it has.
func (m *machine) world(tag string, players ...string) {
	m.t.Helper()
	dir := m.p.ServerDir
	server, err := instance.ReadManifest(dir)
	must(m.t, err)
	must(m.t, os.MkdirAll(filepath.Join(dir, "world"), 0o755))
	must(m.t, os.WriteFile(filepath.Join(dir, "world", "level.dat"), level(server.GameVersion, tag), 0o644))
	var list []map[string]string
	for _, p := range players {
		list = append(list, map[string]string{"name": p})
	}
	data, err := json.Marshal(list)
	must(m.t, err)
	must(m.t, os.WriteFile(filepath.Join(dir, "whitelist.json"), data, 0o644))
	only, err := filepath.Glob(filepath.Join(dir, "only-*"))
	must(m.t, err)
	for _, f := range only {
		must(m.t, os.RemoveAll(f))
	}
	must(m.t, os.WriteFile(filepath.Join(dir, "only-"+tag+".txt"), []byte(tag), 0o644))
}

// level is a level.dat of a world of that game version, with its name.
func level(version, name string) []byte {
	str := func(s string) []byte { return append(binary.BigEndian.AppendUint16(nil, uint16(len(s))), s...) }
	tag := func(kind byte, name string, payload ...[]byte) []byte {
		return slices.Concat(append([]byte{kind}, str(name)...), slices.Concat(payload...))
	}
	compound := func(name string, children ...[]byte) []byte { return append(tag(10, name, children...), 0) }
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Write(compound("", compound("Data", compound("Version", tag(8, "Name", str(version))), tag(8, "LevelName", str(name)))))
	z.Close()
	return b.Bytes()
}

// volatile are what the fake Minecraft writes by itself, which tells no world from another.
var volatile = []string{"inherited.txt", "saved.txt", "told.txt", "testserver.lock", "two-servers.txt", "reports-calls.txt"}

// view is what a restore changes in dir: everything but what it never touches and what
// the fake Minecraft writes by itself.
func view(t *testing.T, dir string) map[string]string {
	t.Helper()
	all := map[string]string{}
	must(t, filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if top, _, _ := strings.Cut(rel, string(filepath.Separator)); rel != "." && (slices.Contains(backup.Excluded, top) || slices.Contains(volatile, top)) {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case e.Type().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			all[rel] = string(data)
		case e.IsDir():
			all[rel] = "/"
		default:
			target, _ := os.Readlink(path)
			all[rel] = "-> " + target
		}
		return nil
	}))
	return all
}

// inArchive is the view of what the backup id holds.
func inArchive(t *testing.T, dir, id string) map[string]string {
	t.Helper()
	out := t.TempDir()
	must(t, backup.ExtractWith(t.Context(), backup.Store{Dir: dir}.Path(id), out, -1, nil, backup.Disk{}))
	return view(t, out)
}

// restorable boots a server that runs, with a backup id of the world "backup", whose
// world is now "now".
func (m *machine) restorable(more ...func()) (r *running, id string, then, now map[string]string) {
	m.t.Helper()
	m.install()
	m.world("backup", "Ana")
	for _, f := range more {
		f()
	}
	r = m.settled()
	id = r.made(api.BackupRequest{})
	m.world("now")
	return r, id, inArchive(m.t, m.backupsDir(), id), view(m.t, m.p.ServerDir)
}

// settled boots a server that runs and whose commands are learnt: learning them writes in
// the folder once, so that what is there is the same for every test.
func (m *machine) settled() *running {
	m.t.Helper()
	r := m.boot()
	r.until("running")
	r.free()
	m.learnt()
	return r
}

// learnt waits until the commands are learnt: the fake generator writes its calls in the
// server folder.
func (m *machine) learnt() {
	m.t.Helper()
	eventually(m.t, "the commands are learnt", func() bool {
		left, err := os.ReadDir(m.completionWork())
		return len(m.reportCalls()) > 0 && (len(left) == 0 || errors.Is(err, fs.ErrNotExist))
	})
}

func (r *running) restore(req api.RestoreRequest) ([]api.Progress, error) {
	var got []api.Progress
	err := r.Restore(r.t.Context(), req, func(p api.Progress) { got = append(got, p) })
	return got, err
}

func (r *running) plan(id string) api.RestorePlan {
	r.t.Helper()
	p, err := r.RestorePlan(r.t.Context(), id)
	must(r.t, err)
	return p
}

// restoring are the folders that a restore works in that are left.
func (m *machine) restoring() []string {
	m.t.Helper()
	left, err := filepath.Glob(filepath.Join(m.p.ServerDir, ".mcsctl", "restore-*"))
	must(m.t, err)
	return left
}

func sameView(t *testing.T, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Errorf("the server folder is\n%v\nwant\n%v", got, want)
	}
}

func ids(l api.BackupList) []string {
	var all []string
	for _, b := range l.Page.Items {
		all = append(all, b.ID)
	}
	return all
}

func TestRestoreSameVersion(t *testing.T) {
	t.Parallel()
	for first, copied := range map[bool]string{false: "", true: "daemon.backup.copying daemon.backup.checking "} {
		t.Run(fmt.Sprintf("backup first %v", first), func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			r, id, then, _ := m.restorable()
			mine := filepath.Join(m.p.ServerDir, "logs", "mine.txt")
			must(t, os.WriteFile(mine, []byte("of the logs"), 0o644))
			logs, err := os.Stat(mine)
			must(t, err)
			before := r.status()
			plan := r.plan(id)
			if plan.Confirm != "" || plan.Backup.ID != id || plan.Current == nil || plan.Current.GameVersion != "26.3" || len(plan.Problems) != 0 || plan.Free != nil || plan.NoBackup == nil || len(plan.NoBackup.Problems) != 0 {
				t.Fatalf("%+v", plan)
			}
			ps, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: !first})
			must(t, err)
			if got, want := steps(ps), "daemon.restore.stopping "+copied+"daemon.restore.extracting daemon.restore.syncing daemon.restore.swapping daemon.restore.starting daemon.restore.done"; got != want {
				t.Errorf("steps %s\nwant %s", got, want)
			}
			if done := ps[len(ps)-1].Step; !slices.Equal(done.Args, []string{id}) {
				t.Errorf("%+v", done)
			}
			sameView(t, view(t, m.p.ServerDir), then)
			if data, err := os.ReadFile(filepath.Join(m.p.ServerDir, "whitelist.json")); err != nil || !strings.Contains(string(data), "Ana") {
				t.Errorf("whitelist %q %v", data, err)
			}
			if now, err := os.Stat(mine); err != nil || !os.SameFile(now, logs) {
				t.Errorf("the logs were touched: %v", err)
			}
			items := r.backups().Page.Items
			if first {
				if items[0].Kind != backup.BeforeRestore || items[0].Permanent {
					t.Errorf("%+v", items[0])
				}
				items = items[1:]
			}
			if len(items) != 1 || items[0].ID != id {
				t.Errorf("%+v", items)
			}
			if left := m.restoring(); len(left) != 0 {
				t.Errorf("left %q", left)
			}
			st := r.status()
			if st.Phase != "running" || st.Started.Equal(before.Started) {
				t.Errorf("%+v", st)
			}
			if h := st.History; len(h) == 0 || h[0].Action != opRestore || h[0].Detail != id || h[0].User != me(t) {
				t.Errorf("history %+v", h)
			}
			if m.state().Get().Restore != nil {
				t.Error("the restore is still in the state")
			}
		})
	}
}

// The restored server.properties is the backup's: nothing asked of mcsctl before is put
// over it, and nothing in it is taken for a change outside mcsctl.
func TestRestoreForgetsTheSettingsOfBefore(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r, id, then, _ := m.restorable()
	must(t, r.set("motd", "after the backup"))
	_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	sameView(t, view(t, m.p.ServerDir), then)
	for _, e := range r.status().History {
		if e.Action == actionGame {
			t.Errorf("history %+v", e)
		}
	}
	if s := m.state().Get(); s.Requested != nil {
		t.Errorf("requested %+v", s.Requested)
	}
}

// What a restore set aside goes also if the service that ran it was replaced before it
// could remove it: the Minecraft it restored runs on.
func TestRestoreLeftoversGoAfterAHandoff(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	id := "20261216-120000-ABCDE"
	old := filepath.Join(m.p.ServerDir, ".mcsctl", "restore-"+id+"-old")
	must(t, os.MkdirAll(filepath.Join(old, "world"), 0o755))
	m.saveState(func(s *state.State) { s.Restore = &state.Restore{Backup: id, Phase: phaseStarting} })
	m.takeOver()
	eventually(t, "the leftovers go", func() bool {
		_, err := os.Stat(old)
		return errors.Is(err, fs.ErrNotExist) && m.state().Get().Restore == nil
	})
}

// §8.8: the game version never changes unless a person types it.
func TestRestoreOtherVersionNeedsTheVersion(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, version, loader, wrong string
		install                      func(m *machine)
	}{
		{"version", "26.2", "fabric", "26.3", func(m *machine) { m.installAt("26.2") }},
		{"loader", "26.3", "paper", "26.2", func(m *machine) { m.installPaper() }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			tt.install(m)
			m.world("backup", "Ana")
			m.saveState(stoppedNow(t))
			r := m.boot()
			id := r.made(api.BackupRequest{})
			if info := valid(t, m.backupsDir(), id); info.GameVersion != tt.version || info.Loader != tt.loader {
				t.Fatalf("%+v", info)
			}
			r.shutdown()
			must(t, os.RemoveAll(m.p.ServerDir))
			m.install()
			m.world("now")
			m.saveState(func(s *state.State) { s.StoppedOnPurpose = false })
			r = m.boot()
			r.until("running")
			r.free()
			plan := r.plan(id)
			if plan.Confirm != tt.version || plan.Current == nil || plan.Current.Loader != "fabric" || plan.Current.GameVersion != "26.3" {
				t.Fatalf("%+v", plan)
			}
			before, list, files := r.status(), r.backups(), view(t, m.p.ServerDir)
			for _, typed := range []string{"", tt.wrong, "yes"} {
				_, err := r.restore(api.RestoreRequest{Backup: id, Confirm: typed, NoBackup: true})
				wantCode(t, err, http.StatusConflict, "backup.confirm_version")
			}
			if st := r.status(); st.Phase != "running" || !st.Started.Equal(before.Started) {
				t.Errorf("%+v", st)
			}
			if got := r.backups(); !slices.Equal(ids(got), ids(list)) {
				t.Errorf("backups %q, were %q", ids(got), ids(list))
			}
			sameView(t, view(t, m.p.ServerDir), files)
			_, err := r.restore(api.RestoreRequest{Backup: id, Confirm: tt.version, NoBackup: true})
			must(t, err)
			got, err := instance.ReadManifest(m.p.ServerDir)
			if err != nil || got.GameVersion != tt.version || got.Loader != tt.loader {
				t.Errorf("%+v %v", got, err)
			}
		})
	}
}

// A plan only looks at the size of the archive, so that it answers at once; the restore
// reads it whole before anything stops.
func TestRestoreBrokenArchive(t *testing.T) {
	t.Parallel()
	for name, harm := range map[string]func(t *testing.T, store backup.Store, id string){
		"the size": func(t *testing.T, store backup.Store, id string) {
			f, err := os.OpenFile(store.Path(id), os.O_WRONLY|os.O_APPEND, 0)
			must(t, err)
			defer f.Close()
			_, err = f.Write([]byte{0})
			must(t, err)
		},
		"a byte": func(t *testing.T, store backup.Store, id string) {
			f, err := os.OpenFile(store.Path(id), os.O_RDWR, 0)
			must(t, err)
			defer f.Close()
			fi, err := f.Stat()
			must(t, err)
			b := make([]byte, 1)
			_, err = f.ReadAt(b, fi.Size()/2)
			must(t, err)
			b[0] ^= 0xff
			_, err = f.WriteAt(b, fi.Size()/2)
			must(t, err)
		},
		"the ficha": func(t *testing.T, store backup.Store, id string) {
			path := filepath.Join(store.Dir, id+".json")
			data, err := os.ReadFile(path)
			must(t, err)
			var info map[string]any
			must(t, json.Unmarshal(data, &info))
			info["sha256"] = strings.Repeat("0", 64)
			data, err = json.Marshal(info)
			must(t, err)
			must(t, os.WriteFile(path, data, 0o640))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			r, id, _, now := m.restorable()
			harm(t, backup.Store{Dir: m.backupsDir()}, id)
			before, told := r.status(), len(m.told())
			var problems []string
			for _, m := range r.plan(id).Problems {
				problems = append(problems, m.Key)
			}
			if want := map[string]string{"the size": "backup.corrupt"}[name]; strings.Join(problems, " ") != want {
				t.Errorf("plan: %q", problems)
			}
			_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
			wantKey(t, err, "backup.corrupt")
			if st := r.status(); st.Phase != "running" || !st.Started.Equal(before.Started) || len(m.told()) != told {
				t.Errorf("%+v, told %v", st, m.told())
			}
			sameView(t, view(t, m.p.ServerDir), now)
			if n := len(r.backups().Page.Items); n != 1 {
				t.Errorf("%d backups", n)
			}
		})
	}
}

func TestRestoreNoSpace(t *testing.T) {
	t.Parallel()
	const total = 100 << 30
	for name, tt := range map[string]struct {
		first bool
		free  func(content, copied int64) int64 // over the reserve; the server and the backups share the disk
		key   string                            // empty if there is room
	}{
		"for the backup before": {true, func(_, _ int64) int64 { return 0 }, "backup.no_space"},
		"for both": {true, func(content, copied int64) int64 {
			return content + backup.Margin + copied + backup.Margin - 1
		}, "backup.no_space_restore"},
		"without the backup":         {false, func(content, _ int64) int64 { return content + backup.Margin - 1 }, "backup.no_space_restore"},
		"enough, without the backup": {false, func(content, _ int64) int64 { return content + backup.Margin + 1<<20 }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			var free atomic.Uint64
			free.Store(1 << 50)
			m.o.freeSpace = func(string) (uint64, uint64, error) { return free.Load(), total, nil }
			r, id, then, now := m.restorable()
			copied, err := backup.Measure(t.Context(), backup.Source{Dir: m.p.ServerDir})
			must(t, err)
			free.Store(uint64(tt.free(valid(t, m.backupsDir(), id).Content, copied)) + backup.Reserve(total))
			before := r.status()
			plan := r.plan(id)
			problems := plan.Of(tt.first).Problems
			if tt.key == "" {
				if len(problems) != 0 || len(plan.Problems) != 1 {
					t.Fatalf("%+v", plan)
				}
				_, err = r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
				must(t, err)
				sameView(t, view(t, m.p.ServerDir), then)
				return
			}
			if len(problems) != 1 || problems[0].Key != tt.key {
				t.Fatalf("%+v", plan)
			}
			_, err = r.restore(api.RestoreRequest{Backup: id, NoBackup: !tt.first})
			wantCode(t, err, http.StatusConflict, tt.key)
			if dir := api.Messages(err)[0].Args[0]; tt.key == "backup.no_space_restore" && dir != m.p.ServerDir {
				t.Errorf("no room in %s", dir)
			}
			if st := r.status(); st.Phase != "running" || !st.Started.Equal(before.Started) {
				t.Errorf("%+v", st)
			}
			sameView(t, view(t, m.p.ServerDir), now)
			if n := len(r.backups().Page.Items); n != 1 {
				t.Errorf("%d backups", n)
			}
		})
	}
}

// What only the backup before cannot read or write stops nothing but that backup.
func TestRestoreWithoutTheBackupThatCannotBeMade(t *testing.T) {
	t.Parallel()
	testutil.NotAsRoot(t)
	m := newMachine(t)
	r, id, then, now := m.restorable()
	secret := filepath.Join(m.p.ServerDir, "secret")
	must(t, os.Mkdir(secret, 0o300))
	t.Cleanup(func() { os.Chmod(secret, 0o700) })
	before := r.status()
	plan := r.plan(id)
	if len(plan.NoBackup.Problems) != 0 || len(plan.Problems) != 1 {
		t.Fatalf("%+v", plan)
	}
	_, err := r.restore(api.RestoreRequest{Backup: id})
	wantKey(t, err, plan.Problems[0].Key)
	if st := r.status(); st.Phase != "running" || !st.Started.Equal(before.Started) {
		t.Errorf("it was stopped: %+v", st)
	}
	must(t, os.Chmod(secret, 0o700))
	now["secret"] = "/"
	sameView(t, view(t, m.p.ServerDir), now)
	must(t, os.Chmod(secret, 0o300))
	_, err = r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	sameView(t, view(t, m.p.ServerDir), then)
}

// D13: a restore that cannot make its backup before is blocked, and offers the old
// backups that make room, never the one it restores.
func TestRestoreBlockedWithoutSpaceForItsBackup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	var free atomic.Uint64
	free.Store(1 << 50)
	const total = 1 << 51
	m.o.freeSpace = func(string) (uint64, uint64, error) { return free.Load(), total, nil }
	m.install()
	m.world("backup", "Ana")
	m.saveState(stoppedNow(t))
	r := m.boot()
	var temps []string
	for range 3 {
		c.tick()
		temps = append(temps, r.made(api.BackupRequest{Temp: true}))
	}
	m.world("now")
	copied, err := backup.Measure(t.Context(), backup.Source{Dir: m.p.ServerDir})
	must(t, err)
	free.Store(uint64(copied) + backup.Margin + backup.Reserve(total) - 1)
	restored := temps[0]
	p := r.plan(restored)
	if len(p.Problems) != 1 || p.Problems[0].Key != "backup.no_space" || p.Problems[0].Args[0] != m.backupsDir() {
		t.Fatalf("%+v", p.Problems)
	}
	if p.Free == nil || !slices.Equal(p.Free.IDs, []string{temps[1]}) {
		t.Fatalf("offer %+v", p.Free)
	}
	files := view(t, m.p.ServerDir)
	_, err = r.restore(api.RestoreRequest{Backup: restored})
	wantCode(t, err, http.StatusConflict, "backup.no_space")
	if e, ok := err.(*api.Error); !ok || e.Free == nil || !slices.Equal(e.Free.IDs, p.Free.IDs) {
		t.Errorf("%#v", err)
	}
	sameView(t, view(t, m.p.ServerDir), files)
	if st := r.status(); st.Phase != "stopped" {
		t.Errorf("%+v", st)
	}
	must(t, r.FreeBackups(t.Context(), p.Free.IDs, restored))
	free.Store(1 << 50)
	_, err = r.restore(api.RestoreRequest{Backup: restored})
	must(t, err)
	sameView(t, view(t, m.p.ServerDir), inArchive(t, m.backupsDir(), restored))
}

func TestPreRestoreBackupFails(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	var full atomic.Bool
	m.o.backupWrap = func(w io.Writer) io.Writer {
		if full.Load() {
			return fullDisk{}
		}
		return w
	}
	r, id, _, now := m.restorable()
	before := r.status()
	full.Store(true)
	_, err := r.restore(api.RestoreRequest{Backup: id})
	wantKey(t, err, "backup.disk_full")
	sameView(t, view(t, m.p.ServerDir), now)
	if st := r.until("running"); st.Started.Equal(before.Started) {
		t.Errorf("it was not stopped: %+v", st)
	}
	if n := len(r.backups().Page.Items); n != 1 {
		t.Errorf("%d backups", n)
	}
	if left := m.restoring(); len(left) != 0 || m.state().Get().Restore != nil {
		t.Errorf("left %q", left)
	}
}

// Each long wait of a restore says what it is, and how far it is where that is known.
func TestRestoreSaysWhatItWaitsFor(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	var d *daemon
	m.prepare = func(it *daemon) { d = it }
	var checking, syncing api.Operation
	m.o.syncTree = func(*os.File) error { syncing = *d.ops.show(); return nil }
	r, id, _, _ := m.restorable()
	op, err := d.ops.begin(opRestore, asker{})
	must(t, err)
	_, _, _, err = d.planRestore(op.ctx, id, d.checking(op))
	must(t, err)
	checking = *d.ops.show()
	d.ops.end(op)
	if checking.Step != api.StepChecking || checking.Done == 0 || checking.Done != checking.Total {
		t.Errorf("after the check: %+v", checking)
	}
	_, err = r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	if syncing.Step != api.StepSyncing || syncing.Total != 0 {
		t.Errorf("while the disk writes: %+v", syncing)
	}
}

func TestRestoreDiskFull(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, m *machine, r *running, id string, now map[string]string, key string) {
		t.Helper()
		before := r.status()
		_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
		wantKey(t, err, key)
		sameView(t, view(t, m.p.ServerDir), now)
		if st := r.until("running"); st.Started.Equal(before.Started) {
			t.Errorf("it was not stopped: %+v", st)
		}
		if left := m.restoring(); len(left) != 0 || m.state().Get().Restore != nil {
			t.Errorf("left %q", left)
		}
	}
	t.Run("a write fails", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t)
		var n atomic.Int64
		m.o.extractWrap = func(w io.Writer) io.Writer {
			if n.Add(1) > 3 {
				return fullDisk{}
			}
			return w
		}
		r, id, _, now := m.restorable()
		check(t, m, r, id, now, "backup.cannot_extract")
	})
	t.Run("the sync fails", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t)
		var phase atomic.Value
		m.o.syncTree = func(*os.File) error {
			phase.Store(m.state().Get().Restore.Phase)
			return syscall.EIO
		}
		r, id, _, now := m.restorable()
		check(t, m, r, id, now, "backup.cannot_extract")
		if got := phase.Load(); got != phaseExtracting {
			t.Errorf("synced in the phase %v", got)
		}
	})
	t.Run("the disk fills", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t)
		var extracted atomic.Int64
		m.o.extractWrap = func(w io.Writer) io.Writer { return counting{w, &extracted} }
		m.o.freeSpace = func(string) (uint64, uint64, error) {
			if extracted.Load() >= backup.Margin { // somebody else fills the disk
				return 1 << 30, 100 << 30, nil
			}
			return 50 << 30, 100 << 30, nil
		}
		noise := make([]byte, backup.Margin+8<<20) // more than 64 MiB to extract
		rand.Read(noise)
		r, id, _, now := m.restorable(func() { must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "noise.dat"), noise, 0o644)) })
		check(t, m, r, id, now, "backup.no_space_restore")
		if extracted.Load() < backup.Margin || extracted.Load() >= int64(len(noise)) {
			t.Errorf("%d bytes extracted", extracted.Load())
		}
	})
}

// §13: wherever the service dies, the world is the one before or the one of the backup,
// never a mixture, and no backup is lost.
func TestRestoreCutAtEachStep(t *testing.T) {
	t.Parallel()
	var all []string
	{
		m := newMachine(t)
		var mu sync.Mutex
		m.o.cut = func(step string) bool {
			mu.Lock()
			defer mu.Unlock()
			all = append(all, step)
			return false
		}
		r, id, _, _ := m.restorable()
		_, err := r.restore(api.RestoreRequest{Backup: id})
		must(t, err)
	}
	swaps := slices.IndexFunc(all, func(s string) bool { return strings.HasPrefix(s, "swapping:") })
	if want := []string{"stopped", "backed-up", "extracting", "extracted", "swapping:1"}; swaps != 4 || !slices.Equal(all[:5], want) ||
		!slices.Equal(all[len(all)-2:], []string{"starting", "started"}) {
		t.Fatalf("steps %q", all)
	}
	for n := range 2 * len(all) {
		i, step, first := n/2, all[n/2], n%2 == 1
		t.Run(fmt.Sprintf("%s, backup first %v", step, first), func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			var cut atomic.Bool
			m.o.cut = func(s string) bool { return s == step && !cut.Swap(true) }
			r, id, then, now := m.restorable()
			_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: !first})
			if err == nil || !cut.Load() {
				t.Fatalf("not cut: %v", err)
			}
			r.shutdown()
			r = m.boot()
			r.until("running")
			want := now
			if i >= swaps {
				want = then
			}
			sameView(t, view(t, m.p.ServerDir), want)
			eventually(t, "nothing of the restore is left", func() bool { return len(m.restoring()) == 0 && m.state().Get().Restore == nil })
			valid(t, m.backupsDir(), id)
			if first && i >= 2 { // backed up
				l := r.backups()
				if len(l.Page.Items) != 2 || l.Page.Items[0].Kind != backup.BeforeRestore {
					t.Fatalf("%+v", l.Page.Items)
				}
				valid(t, m.backupsDir(), l.Page.Items[0].ID)
			}
		})
	}
}

// §13: the backup that is restored is never removed by the retention that follows.
func TestRestoreProtectsItsBackup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	m.writeConfig("[backups]\nkeep = 1\n")
	m.install()
	m.world("backup", "Ana")
	m.saveState(stoppedNow(t))
	r := m.boot()
	first := r.made(api.BackupRequest{})
	c.tick()
	_, err := r.restore(api.RestoreRequest{Backup: first})
	must(t, err)
	l := r.backups()
	oldest := l.Page.Items[0]
	if oldest.Kind != backup.BeforeRestore {
		t.Fatalf("%+v", l.Page.Items)
	}
	c.tick()
	_, err = r.restore(api.RestoreRequest{Backup: oldest.ID})
	must(t, err)
	l = r.backups()
	if len(l.Page.Items) != 3 || l.Page.Items[1].ID != oldest.ID || l.Page.Items[0].Kind != backup.BeforeRestore {
		t.Errorf("%+v", l.Page.Items)
	}
	valid(t, m.backupsDir(), oldest.ID)
}

func TestRestoreWithoutServer(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.settled() // the fake generator writes its calls in the server folder
	m.world("backup", "Ana")
	id := r.made(api.BackupRequest{})
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	// As a deletion leaves it: Minecraft ran, and its folder is a new one.
	must(t, os.RemoveAll(m.p.ServerDir))
	r.d.checkFolders()
	eventually(t, "there is no server", func() bool { return r.status().Setup == api.SetupNew })
	p := r.plan(id)
	if p.Current != nil || p.Confirm != "" || len(p.Problems) != 0 || p.NoBackup != nil {
		t.Fatalf("%+v", p)
	}
	ps, err := r.restore(api.RestoreRequest{Backup: id}) // there is nothing to back up
	must(t, err)
	if got, want := steps(ps), "daemon.restore.extracting daemon.restore.syncing daemon.restore.swapping daemon.restore.starting daemon.restore.done"; got != want {
		t.Errorf("steps %s", got)
	}
	r.d.checkFolders()
	st := r.status()
	if !st.Configured || st.Phase != "running" || st.Setup == api.SetupNew || hasWarning(st, "daemon.server_folder_gone") {
		t.Errorf("%+v", st)
	}
	sameView(t, view(t, m.p.ServerDir), inArchive(t, m.backupsDir(), id))
	if aside, _ := filepath.Glob(m.p.ServerDir + ".written-after-removal-*"); len(aside) != 0 {
		t.Errorf("set aside: %q", aside)
	}
	if got := ids(r.backups()); !slices.Equal(got, []string{id}) {
		t.Errorf("backups %q", got)
	}
}

func TestRestoredServerDoesNotStart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.world("backup", "Ana")
	r := m.boot()
	r.until("running")
	r.free()
	m.fake("crash-early", "") // the backup has it
	id := r.made(api.BackupRequest{})
	m.fake("", "")
	m.world("now")
	ps, err := r.restore(api.RestoreRequest{Backup: id})
	st := r.status()
	if st.Reason.Key == "" || len(api.Messages(err)) == 0 || api.Messages(err)[0].Key != st.Reason.Key {
		t.Errorf("%v, %+v", err, st)
	}
	sameView(t, view(t, m.p.ServerDir), inArchive(t, m.backupsDir(), id))
	l := r.backups()
	before := l.Page.Items[0]
	if before.Kind != backup.BeforeRestore {
		t.Fatalf("%+v", l.Page.Items)
	}
	old := filepath.Join(m.p.ServerDir, ".mcsctl", "restore-"+id+"-old")
	if data, err := os.ReadFile(filepath.Join(old, "world", "level.dat")); err != nil || !bytes.Equal(data, level("26.3", "now")) {
		t.Errorf("%q %v", data, err)
	}
	kept := message("backup.restore_kept_old", old, before.ID)
	if !slices.ContainsFunc(st.Warnings, func(w i18n.Message) bool { return w.Key == kept.Key && slices.Equal(w.Args, kept.Args) }) {
		t.Errorf("%+v", st.Warnings)
	}
	if !slices.ContainsFunc(ps, func(p api.Progress) bool { return p.Warning.Key == kept.Key }) {
		t.Errorf("%+v", ps)
	}
	if text := i18n.New("en").M(kept); !strings.Contains(text, "mcsctl backup restore "+before.ID) {
		t.Error(text)
	}
	if st.Phase == "running" {
		t.Errorf("%+v", st)
	}
}

// crashing makes a backup of a server that does not start, and leaves another that does.
func (m *machine) crashing(r *running, tag string) string {
	m.t.Helper()
	m.fake("crash-early", "")
	m.world(tag)
	id := r.made(api.BackupRequest{})
	m.fake("", "")
	return id
}

// Without a backup of it, what a restore replaced is all there is of the old server: it
// stays, and is said, until a restored one runs, also if another restore fails after it.
func TestRestoredWithoutABackupDoesNotStart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.writeConfig("[backups]\nkeep = 1\n")
	m.install()
	m.world("good", "Ana")
	r := m.boot()
	r.until("running")
	r.free()
	good := r.made(api.BackupRequest{})
	first, second := m.crashing(r, "first"), m.crashing(r, "second")
	temporary := []string{r.made(api.BackupRequest{Temp: true})}
	m.world("now")
	now := view(t, m.p.ServerDir)
	aside := func(id string) string { return filepath.Join(m.p.ServerDir, ".mcsctl", "restore-"+id+"-old") }
	said := func(ids ...string) {
		t.Helper()
		var got, want []string
		for _, w := range r.status().Warnings {
			if w.Key == "backup.restore_kept_unsaved" {
				got = append(got, w.Args...)
			}
		}
		for _, id := range ids {
			want = append(want, aside(id))
		}
		if !slices.Equal(got, want) {
			t.Errorf("said %q, want %q", got, want)
		}
		sameView(t, view(t, aside(first)), now)
		var restore, remove []string
		for _, a := range r.plan(good).Unsaved {
			restore = append(restore, a.Dir)
			if time.Since(a.At).Abs() > time.Hour {
				t.Errorf("set aside at %v", a.At)
			}
		}
		del, err := r.DeletePlan(t.Context())
		must(t, err)
		for _, a := range del.Unsaved {
			remove = append(remove, a.Dir)
		}
		if !slices.Equal(restore, want) || !slices.Equal(remove, want) {
			t.Errorf("the plans say %q and %q, want %q", restore, remove, want)
		}
		update, err := r.UpdatePlan(t.Context())
		must(t, err)
		upgrade, err := r.UpgradePlan(t.Context(), "26.2", false)
		must(t, err)
		if !reflect.DeepEqual(update.Unsaved, del.Unsaved) || !reflect.DeepEqual(upgrade.Unsaved, del.Unsaved) {
			t.Errorf("the plans of a change say %+v and %+v, want %+v", update.Unsaved, upgrade.Unsaved, del.Unsaved)
		}
	}
	ps, err := r.restore(api.RestoreRequest{Backup: first, NoBackup: true})
	if err == nil {
		t.Fatal("it started")
	}
	if !slices.ContainsFunc(ps, func(p api.Progress) bool {
		return p.Warning.Key == "backup.restore_kept_unsaved" && slices.Equal(p.Warning.Args, []string{aside(first)})
	}) {
		t.Errorf("%+v", ps)
	}
	said(first)
	_, err = r.restore(api.RestoreRequest{Backup: first, NoBackup: true})
	wantKey(t, err, "backup.restore_leftover")
	if _, err := r.restore(api.RestoreRequest{Backup: second, NoBackup: true}); err == nil {
		t.Fatal("it started")
	}
	said(second, first)
	r.shutdown()
	m.saveState(stoppedNow(t))
	r = m.boot()
	said(second, first)
	_, err = r.restore(api.RestoreRequest{Backup: good, NoBackup: true})
	must(t, err)
	if st := r.status(); hasWarning(st, "backup.restore_kept_unsaved") || len(m.restoring()) != 0 || m.state().Get().Restore != nil {
		t.Errorf("%+v, left %q", st.Warnings, m.restoring())
	}
	if got := ids(r.backups()); !slices.Equal(got, append(temporary, second, first, good)) {
		t.Errorf("backups %q", got)
	}
}

// A backup restored again after its folder was moved away is said once, for the newest.
func TestKeptOldNamesEachFolderOnce(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.world("good", "Ana")
	r := m.boot()
	r.until("running")
	r.free()
	id := m.crashing(r, "crashing")
	m.world("now")
	old := filepath.Join(m.p.ServerDir, ".mcsctl", "restore-"+id+"-old")
	if _, err := r.restore(api.RestoreRequest{Backup: id}); err == nil {
		t.Fatal("it started")
	}
	must(t, os.Rename(old, filepath.Join(t.TempDir(), "old")))
	if _, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true}); err == nil {
		t.Fatal("it started")
	}
	var said []string
	for _, w := range r.status().Warnings {
		if len(w.Args) > 0 && w.Args[0] == old {
			said = append(said, w.Key)
		}
	}
	if !slices.Equal(said, []string{"backup.restore_kept_unsaved"}) || len(r.plan(id).Unsaved) != 1 {
		t.Errorf("said %q, plan %+v", said, r.plan(id).Unsaved)
	}
}

// Once Minecraft has run, a removal of the old server that is cut or fails is never taken
// for a server that is kept, and the next start ends it.
func TestRestoreRemovalCut(t *testing.T) {
	t.Parallel()
	const id = "20261216-120000-ABCDE"
	for name, left := range map[string][]string{"nothing removed": {"world", "mods"}, "half removed": {"mods"}, "all removed": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.install()
			for _, dir := range left {
				must(t, os.MkdirAll(filepath.Join(m.p.ServerDir, ".mcsctl", "restore-"+id+"-old", dir), 0o755))
			}
			m.saveState(stoppedNow(t))
			m.saveState(func(s *state.State) { s.Restore = &state.Restore{Backup: id, Unsaved: true, Phase: phaseRan} })
			r := m.boot()
			if st := r.status(); hasWarning(st, "backup.restore_kept_unsaved") {
				t.Errorf("%+v", st.Warnings)
			}
			eventually(t, "the removal ends", func() bool { return len(m.restoring()) == 0 && m.state().Get().Restore == nil })
		})
	}
	t.Run("a new service, with Minecraft stopped", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t)
		m.install()
		must(t, os.MkdirAll(filepath.Join(m.p.ServerDir, ".mcsctl", "restore-"+id+"-old", "world"), 0o755))
		m.saveState(func(s *state.State) { s.Restore = &state.Restore{Backup: id, Unsaved: true, Phase: phaseRan} })
		m.inherit(supervisor.Stopped, &handoff.Payload{}, map[string]*os.File{})
		eventually(t, "the removal ends", func() bool { return len(m.restoring()) == 0 && m.state().Get().Restore == nil })
	})
	t.Run("the note is not synced", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t)
		on := unsynced(m)
		m.install()
		m.saveState(stoppedNow(t))
		r := m.boot()
		must(t, os.MkdirAll(filepath.Join(m.p.ServerDir, ".mcsctl", "restore-"+id+"-old", "world"), 0o755))
		must(t, r.d.state.Update(func(s *state.State) { s.Restore = &state.Restore{Backup: id, Unsaved: true, Phase: phaseStarting} }))
		on.Store(true)
		for range 2 { // the run and the restore each ask for it
			r.d.restored()
			if len(m.restoring()) != 1 {
				t.Fatal("removed without the note")
			}
		}
		on.Store(false)
		r.d.restored()
		if left := m.restoring(); len(left) != 0 || r.d.state.Get().Restore != nil {
			t.Errorf("left %q", left)
		}
	})
	t.Run("it fails", func(t *testing.T) {
		t.Parallel()
		testutil.NotAsRoot(t)
		m := newMachine(t)
		m.o.rename = func(from, to string) error {
			err := os.Rename(from, to)
			if strings.HasSuffix(to, "-old/world") {
				must(t, os.Chmod(to, 0o500))
			}
			return err
		}
		r, good, _, _ := m.restorable()
		stuck := filepath.Join(m.p.ServerDir, ".mcsctl", "restore-"+good+"-old", "world")
		t.Cleanup(func() { os.Chmod(stuck, 0o700) })
		_, err := r.restore(api.RestoreRequest{Backup: good, NoBackup: true})
		must(t, err)
		if got := m.state().Get().Restore; got == nil || got.Phase != phaseRan || len(m.restoring()) == 0 {
			t.Fatalf("%+v, left %q", got, m.restoring())
		}
		must(t, r.Stop(t.Context(), api.StopOptions{}))
		del, err := r.DeletePlan(t.Context())
		must(t, err)
		if st := r.status(); hasWarning(st, "backup.restore_kept_unsaved") || len(del.Unsaved) != 0 || len(r.plan(good).Unsaved) != 0 {
			t.Errorf("a server half removed is said to be kept: %+v, %+v", st.Warnings, del)
		}
		r.shutdown()
		must(t, os.Chmod(stuck, 0o700))
		m.boot()
		eventually(t, "the removal ends", func() bool { return len(m.restoring()) == 0 && m.state().Get().Restore == nil })
	})
}

func TestRestoreIsOneOperation(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	extracting, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	m.o.extractWrap = func(w io.Writer) io.Writer {
		once.Do(func() {
			close(extracting)
			<-release
		})
		return w
	}
	r, id, _, _ := m.restorable()
	done := make(chan error, 1)
	go func() { _, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true}); done <- err }()
	<-extracting
	wantKey(t, r.Stop(t.Context(), api.StopOptions{}), "daemon.busy_restore")
	_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	wantKey(t, err, "daemon.busy_restore")
	if op := r.status().Operation; op == nil || op.Name != opRestore || op.Step != api.StepExtracting || op.Cancellable {
		t.Errorf("%+v", op)
	}
	type took struct {
		op      *operation
		restore bool
		err     error
	}
	steady := make(chan took, 1)
	go func() {
		op, err := r.d.steady(t.Context(), time.Now())
		steady <- took{op, r.d.state.Get().Restore != nil, err}
	}()
	close(release)
	must(t, <-done)
	got := <-steady
	must(t, got.err)
	r.d.ops.end(got.op)
	if got.restore {
		t.Error("the handoff began before the restore ended")
	}
}

// The players are told, as for a stop, and can be spared it.
func TestRestoreWarnsPlayers(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m, "Ana")
	m.writeConfig(fmt.Sprintf("[server]\nwarn_players = %q\n[ui]\nlanguage = \"en\"\n", forEver))
	m.world("backup", "Ana")
	r := m.boot()
	r.until("running")
	r.free()
	id := r.made(api.BackupRequest{Now: true})
	done := make(chan error, 1)
	go func() { _, err := r.restore(api.RestoreRequest{ID: "r-1", Backup: id, NoBackup: true}); done <- err }()
	op := warning(t, r)
	if op.Name != opRestore || !op.Cancellable || op.ID != "r-1" {
		t.Errorf("%+v", op)
	}
	must(t, r.Cancel(t.Context(), "r-1"))
	wantKey(t, <-done, "daemon.cancelled")
	m.wantTold("[Server] A backup of the world begins now", "save-off", "save-all flush", "save-on", "[Server] The backup of the world is done",
		"[Server] The server will stop in 1000 seconds to restore a backup", "[Server] Cancelled: no backup will be restored now")
	if n := len(r.backups().Page.Items); n != 1 {
		t.Errorf("%d backups", n)
	}
}

// A start that is only slow is no failed restore: it waits until Minecraft runs.
func TestRestoreSlowStartIsNoFailure(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.startTimeout = time.Millisecond
	m.fake("slow", "1s")
	r, id, then, _ := m.restorable()
	ps, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	if slices.ContainsFunc(ps, func(p api.Progress) bool { return p.Warning.Key != "" }) {
		t.Errorf("%+v", ps)
	}
	st := r.status()
	if st.Phase != "running" || hasWarning(st, "backup.restore_kept_old") {
		t.Errorf("%+v", st)
	}
	sameView(t, view(t, m.p.ServerDir), then)
	if left := m.restoring(); len(left) != 0 {
		t.Errorf("left %q", left)
	}
}

// failRename fails the nth rename into or out of the restore folders, as one to another disk would.
func failRename(n int64) func(from, to string) error {
	var count atomic.Int64
	return func(from, to string) error {
		if strings.Contains(from+to, "restore-") && count.Add(1) == n {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EXDEV}
		}
		return os.Rename(from, to)
	}
}

// A rename that fails halfway puts back what was moved: the server is whole again.
func TestRestoreSwapFails(t *testing.T) {
	t.Parallel()
	t.Run("while restoring", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t)
		m.o.rename = failRename(4)
		r, id, _, now := m.restorable()
		_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
		wantKey(t, err, "daemon.cannot_use")
		sameView(t, view(t, m.p.ServerDir), now)
		r.until("running")
		if left := m.restoring(); len(left) != 0 || m.state().Get().Restore != nil {
			t.Errorf("left %q", left)
		}
	})
	t.Run("while finishing", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t)
		m.o.cut = func(s string) bool { return s == "swapping:3" }
		r, id, _, now := m.restorable()
		_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
		if err == nil {
			t.Fatal("not cut")
		}
		r.shutdown()
		m.o.cut, m.o.rename = nil, failRename(2)
		r = m.boot()
		r.until("running")
		sameView(t, view(t, m.p.ServerDir), now)
		if left := m.restoring(); len(left) != 0 || m.state().Get().Restore != nil {
			t.Errorf("left %q", left)
		}
	})
}

// A restore that cannot be finished says why, not only that a restart finishes it.
func TestUnfinishedRestoreShowsWhy(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.cut = func(s string) bool { return s == "swapping:3" }
	r, id, _, _ := m.restorable()
	if _, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true}); err == nil {
		t.Fatal("not cut")
	}
	r.shutdown()
	m.o.cut = nil
	m.o.rename = func(from, to string) error {
		if strings.Contains(from+to, "restore-") {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EACCES}
		}
		return os.Rename(from, to)
	}
	r = m.boot()
	st := r.status()
	i := slices.IndexFunc(st.Warnings, func(m i18n.Message) bool { return m.Key == "backup.restore_unfinished_why" })
	if i < 0 || len(st.Warnings[i].Args) != 1 || !strings.HasPrefix(st.Warnings[i].Args[0], i18n.EmbedMark) {
		t.Fatalf("%+v", st.Warnings)
	}
	if got := i18n.New("es").M(st.Warnings[i]); strings.Contains(got, "permission denied") || strings.Contains(got, "cannot") {
		t.Errorf("the reason is not in Spanish: %s", got)
	}
}

// Finishing a restore can itself be cut, and finished again.
func TestRestoreRecoveryCut(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.cut = func(s string) bool { return s == "swapping:2" }
	r, id, then, _ := m.restorable()
	if _, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true}); err == nil {
		t.Fatal("not cut")
	}
	r.shutdown()
	var cut atomic.Bool
	m.o.cut = func(s string) bool { return s == "aside:6" && !cut.Swap(true) }
	r = m.boot()
	if !cut.Load() {
		t.Fatal("the recovery was not cut")
	}
	if st := r.status(); st.Phase == "running" || !hasWarning(st, "backup.restore_unfinished") {
		t.Errorf("%+v", st)
	}
	r.shutdown()
	m.o.cut = nil
	r = m.boot()
	r.until("running")
	sameView(t, view(t, m.p.ServerDir), then)
	eventually(t, "nothing of the restore is left", func() bool { return len(m.restoring()) == 0 && m.state().Get().Restore == nil })
}

// A restore cut before it changed anything leaves an earlier one's kept files known.
func TestRestoreCutKeepsWhatWasKept(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.world("backup", "Ana")
	r := m.boot()
	r.until("running")
	r.free()
	m.fake("crash-early", "")
	id := r.made(api.BackupRequest{})
	m.fake("", "")
	m.world("now")
	if _, err := r.restore(api.RestoreRequest{Backup: id}); err == nil {
		t.Fatal("the restored server started")
	}
	kept := m.state().Get().Restore
	before := r.backups().Page.Items[0].ID
	r.shutdown()
	m.saveState(stoppedNow(t)) // the crashing server stays stopped
	m.o.cut = func(s string) bool { return s == "extracting" }
	r = m.boot()
	if _, err := r.restore(api.RestoreRequest{Backup: before}); err == nil || m.state().Get().Restore.Phase != phaseExtracting {
		t.Fatalf("not cut: %v", err)
	}
	r.shutdown()
	m.o.cut = nil
	r = m.boot()
	if got := m.state().Get().Restore; got == nil || got.Backup != kept.Backup || got.Before != kept.Before || got.Phase != phaseStarting {
		t.Errorf("%+v, was %+v", got, kept)
	}
	eventually(t, "the kept files are said", func() bool { return hasWarning(r.status(), "backup.restore_kept_old") })
}

func TestOnlyOneDiskIsSwapped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "x"), nil, 0o644))
	must(t, onDiskOf(dir, filepath.Join(dir, "x")))
	wantKey(t, onDiskOf(dir, "/dev/null"), "daemon.cannot_use")
}

// If what was extracted cannot all be removed after an undo, the server is still whole,
// runs, and the next start never places what is left.
func TestRestoreUndoneWithLeftovers(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	fail := failRename(4)
	m.o.rename = func(from, to string) error {
		err := fail(from, to)
		if err != nil { // the world, not placed yet, cannot be removed from the extraction
			worlds, _ := filepath.Glob(filepath.Join(m.p.ServerDir, ".mcsctl", "restore-*[A-Z2-7]", "world")) // not -old
			world := worlds[0]
			must(t, os.Chmod(world, 0o500))
			t.Cleanup(func() { os.Chmod(world, 0o700) })
		}
		return err
	}
	r, id, _, now := m.restorable()
	_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	wantKey(t, err, "daemon.cannot_use")
	r.until("running")
	sameView(t, view(t, m.p.ServerDir), now)
	if got := m.state().Get().Restore; got != nil {
		t.Errorf("%+v", got)
	}
	r.shutdown()
	r = m.boot()
	r.until("running")
	sameView(t, view(t, m.p.ServerDir), now)
}

// What a restore brings back is not backed up at once: the clock of the automatic backups
// starts again.
func TestRestoreResetsTheAutomaticClock(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, l := m.scheduled()
	m.writeConfig("[backups]\nevery = \"1h\"\n[ui]\nlanguage = \"en\"\n")
	m.lastAutomatic(m.o.now()) // or the first look makes one
	r, id, _, _ := m.restorable()
	start := r.d.o.now()
	must(t, r.d.state.Update(func(s *state.State) {
		s.LastAutomatic = start.Add(-2 * time.Hour)
		s.AutomaticFailed = &state.Failure{At: start.Add(-50 * time.Minute), Reason: []i18n.Message{{Key: "backup.no_space"}}}
		s.AutomaticWait = start.Add(30 * time.Minute)
	}))
	wait := start.Add(30 * time.Minute)
	r.d.backupWait.Store(&wait)
	_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	end := r.d.o.now()
	st := r.d.state.Get()
	if st.LastAutomatic.Before(start) || st.LastAutomatic.After(end) || st.AutomaticFailed != nil {
		t.Fatalf("last %v failed %+v, restore between %v and %v", st.LastAutomatic, st.AutomaticFailed, start, end)
	}
	if !st.AutomaticWait.IsZero() || r.d.backupWait.Load() != nil {
		t.Errorf("a wait survived the restore: %v %v", st.AutomaticWait, r.d.backupWait.Load())
	}
	if next, on := r.d.nextBackup(end); !on || !next.Equal(st.LastAutomatic.Add(time.Hour)) {
		t.Errorf("next %v %v", next, on)
	}
	c.add(15 * time.Minute)
	l.wait()
	if got := r.automatic(); len(got) != 0 {
		t.Errorf("automatic backups %v", got)
	}
}

// playedOn boots a server that runs with Ana playing and a warning of 1 s.
func (m *machine) playedOn(config string) *running {
	m.t.Helper()
	newGame(m.t, m, "Ana")
	m.writeConfig("[server]\nwarn_players = \"1s\"\n[ui]\nlanguage = \"en\"\n" + config)
	m.world("backup", "Ana")
	r := m.boot()
	r.until("running")
	r.free()
	return r
}

func TestRestoreRefusesAnUnwritableFolderBeforeStopping(t *testing.T) {
	t.Parallel()
	testutil.NotAsRoot(t)
	m := newMachine(t)
	dir := filepath.Join(filepath.Dir(m.p.StateDir), "mine")
	must(t, os.Mkdir(dir, 0o750))
	r := m.playedOn(fmt.Sprintf("[backups]\ndir = %q\n", dir))
	id := r.made(api.BackupRequest{Now: true})
	m.wantTold("[Server] A backup of the world begins now", "save-off", "save-all flush", "save-on", "[Server] The backup of the world is done")
	must(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	before := r.status()
	_, err := r.restore(api.RestoreRequest{Backup: id})
	wantKey(t, err, "backup.dir_not_writable")
	if st := r.status(); st.Phase != "running" || !st.Started.Equal(before.Started) {
		t.Errorf("it was stopped: %+v", st)
	}
	m.wantTold("[Server] A backup of the world begins now", "save-off", "save-all flush", "save-on", "[Server] The backup of the world is done")
}

func TestRestorePrunesTemporariesTogether(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	m.writeConfig("[backups]\nkeep = 2\n")
	m.install()
	m.world("backup", "Ana")
	m.saveState(stoppedNow(t))
	r := m.boot()
	older := r.made(api.BackupRequest{Temp: true})
	c.tick()
	newer := r.made(api.BackupRequest{Temp: true})
	c.tick()
	_, err := r.restore(api.RestoreRequest{Backup: newer})
	must(t, err)
	var got []string
	for _, b := range r.backups().Page.Items {
		got = append(got, b.ID)
	}
	if len(got) != 2 || got[1] != newer || slices.Contains(got, older) {
		t.Errorf("backups %q, newer %s, older %s", got, newer, older)
	}
}

// setAside leaves a server set aside whose backup, before, was made first, and good, the
// backup of a server that starts.
func (m *machine) setAside() (r *running, good, before, dir string) {
	m.t.Helper()
	m.install()
	m.world("good", "Ana")
	r = m.boot()
	r.until("running")
	r.free()
	good = r.made(api.BackupRequest{})
	crashing := m.crashing(r, "crashing")
	m.world("now")
	if _, err := r.restore(api.RestoreRequest{Backup: crashing}); err == nil {
		m.t.Fatal("it started")
	}
	must(m.t, r.Stop(m.t.Context(), api.StopOptions{})) // it does not try again
	first := r.backups().Page.Items[0]
	if first.Kind != backup.BeforeRestore {
		m.t.Fatalf("%+v", first)
	}
	return r, good, first.ID, filepath.Join(m.p.ServerDir, ".mcsctl", "restore-"+crashing+"-old")
}

// lost are the servers set aside that each plan says are deleted for good.
func (r *running) lost(good string) map[string][]string {
	r.t.Helper()
	del, err := r.DeletePlan(r.t.Context())
	must(r.t, err)
	update, err := r.UpdatePlan(r.t.Context())
	must(r.t, err)
	upgrade, err := r.UpgradePlan(r.t.Context(), "26.2", false)
	must(r.t, err)
	all := map[string][]string{"delete": nil, "update": nil, "upgrade": nil}
	plans := map[string][]api.SetAside{"delete": del.Unsaved, "update": update.Unsaved, "upgrade": upgrade.Unsaved}
	if good != "" {
		all["restore"], plans["restore"] = nil, r.plan(good).Unsaved
	}
	for name, unsaved := range plans {
		for _, a := range unsaved {
			all[name] = append(all[name], a.Dir)
		}
	}
	return all
}

func said(st api.Status, key string, args ...string) bool {
	return slices.ContainsFunc(st.Warnings, func(w i18n.Message) bool { return w.Key == key && slices.Equal(w.Args, args) })
}

// Once its backup is gone, what is set aside is all there is of the server, however it went.
func TestSetAsideWhoseBackupIsGone(t *testing.T) {
	t.Parallel()
	const total = 1 << 51
	for name, tt := range map[string]struct {
		keep string
		gone func(m *machine, r *running, good, before string, free *atomic.Uint64)
	}{
		"deleted": {"3", func(m *machine, r *running, _, before string, _ *atomic.Uint64) {
			must(m.t, r.DeleteBackup(m.t.Context(), before))
		}},
		"its file removed by hand": {"3", func(m *machine, _ *running, _, before string, _ *atomic.Uint64) {
			must(m.t, os.Remove(backup.Store{Dir: m.backupsDir()}.Path(before)))
		}},
		"pruned": {"1", func(_ *machine, r *running, _, _ string, _ *atomic.Uint64) {
			r.made(api.BackupRequest{Temp: true})
		}},
		"to make room": {"3", func(m *machine, r *running, good, before string, free *atomic.Uint64) {
			r.made(api.BackupRequest{Temp: true}) // the newest is never offered
			free.Store(backup.Reserve(total) + backup.Margin)
			offer := r.plan(good).Of(false).Free
			if offer == nil || !slices.Equal(offer.IDs, []string{before}) {
				m.t.Fatalf("offer %+v", offer)
			}
			must(m.t, r.FreeBackups(m.t.Context(), offer.IDs, good))
			free.Store(1 << 50)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			c := m.clock()
			var free atomic.Uint64
			free.Store(1 << 50)
			m.o.freeSpace = func(string) (uint64, uint64, error) { return free.Load(), total, nil }
			m.o.backupsEvery = time.Millisecond
			m.writeConfig("[backups]\nkeep = " + tt.keep + "\n")
			r, good, before, dir := m.setAside()
			c.tick()
			if st := r.status(); !said(st, "backup.restore_kept_old", dir, before) {
				t.Fatalf("%+v", st.Warnings)
			}
			for plan, lost := range r.lost(good) {
				if lost != nil {
					t.Errorf("with its backup, the plan to %s says %q", plan, lost)
				}
			}
			tt.gone(m, r, good, before, &free)
			check := func() {
				t.Helper()
				eventually(t, "the status says that there is no backup", func() bool { return said(r.status(), "backup.restore_kept_unsaved", dir) })
				if st := r.status(); hasWarning(st, "backup.restore_kept_old") {
					t.Errorf("%+v", st.Warnings)
				}
				for plan, lost := range r.lost(good) {
					if !slices.Equal(lost, []string{dir}) {
						t.Errorf("the plan to %s says %q", plan, lost)
					}
				}
			}
			check()
			if s := m.state().Get().Restore; s.Before != before || s.Unsaved {
				t.Errorf("the note was changed: %+v", s)
			}
			r.shutdown()
			m.saveState(stoppedNow(t))
			r = m.boot()
			check()
		})
	}
}

// A backup that cannot be looked at is not one that is gone, but nobody can count on it.
func TestSetAsideWhoseBackupCannotBeRead(t *testing.T) {
	t.Parallel()
	testutil.NotAsRoot(t)
	for name, hide := range map[string]func(dir string) (back func() error, err error){
		"not readable": func(dir string) (func() error, error) {
			return func() error { return os.Chmod(dir, 0o750) }, os.Chmod(dir, 0)
		},
		"not mounted": func(dir string) (func() error, error) {
			return func() error { return os.Rename(dir+".away", dir) }, os.Rename(dir, dir+".away")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.o.backupsEvery = time.Millisecond
			own := filepath.Join(m.p.StateDir, "disk")
			must(t, os.MkdirAll(own, 0o750))
			m.writeConfig("[backups]\ndir = \"" + own + "\"\n")
			r, _, before, dir := m.setAside()
			back, err := hide(own)
			must(t, err)
			t.Cleanup(func() { back() })
			eventually(t, "the status says it", func() bool { return said(r.status(), "backup.restore_kept_unchecked", dir, before) })
			if st := r.status(); hasWarning(st, "backup.restore_kept_old") || hasWarning(st, "backup.restore_kept_unsaved") {
				t.Errorf("%+v", st.Warnings)
			}
			for plan, lost := range r.lost("") {
				if !slices.Equal(lost, []string{dir}) {
					t.Errorf("the plan to %s says %q", plan, lost)
				}
			}
			must(t, back())
			eventually(t, "it is there again", func() bool { return said(r.status(), "backup.restore_kept_old", dir, before) })
			for plan, lost := range r.lost("") {
				if lost != nil {
					t.Errorf("once read, the plan to %s says %q", plan, lost)
				}
			}
		})
	}
}

// A client of before sends nothing of a backup, and promises one.
func TestRestoreRequestOfBeforeMakesABackup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r, id, then, now := m.restorable()
	var req api.RestoreRequest
	must(t, json.Unmarshal([]byte(`{"id":"op-1","backup":"`+id+`"}`), &req))
	_, err := r.restore(req)
	must(t, err)
	sameView(t, view(t, m.p.ServerDir), then)
	l := r.backups().Page.Items
	if len(l) != 2 || l[0].Kind != backup.BeforeRestore {
		t.Fatalf("%+v", l)
	}
	sameView(t, inArchive(t, m.backupsDir(), l[0].ID), now)
}
