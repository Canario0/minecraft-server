// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

func (r *running) deleteServer(req api.DeleteRequest) ([]api.Progress, error) {
	var got []api.Progress
	err := r.DeleteServer(r.t.Context(), req, func(p api.Progress) { got = append(got, p) })
	return got, err
}

// beside are the folders next to the server's whose names begin with its own and suffix.
func (m *machine) beside(suffix string) []string {
	m.t.Helper()
	found, err := filepath.Glob(m.p.ServerDir + suffix + "*")
	must(m.t, err)
	return found
}

// mine is a file in logs/ that only the test writes.
func (m *machine) mine() string {
	m.t.Helper()
	path := filepath.Join(m.p.ServerDir, "logs", "mine.txt")
	must(m.t, os.WriteFile(path, []byte("of the logs"), 0o644))
	return path
}

func TestDeleteServer(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ word, lang string }{{"confirmar", "en"}, {"confirm", "es"}} {
		t.Run(tt.word, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			newGame(t, m, "Ana")
			config := "# mine\n[ui]\nlanguage = \"" + tt.lang + "\"\n"
			m.writeConfig(config)
			last := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			m.saveState(func(s *state.State) {
				s.LastAutomatic, s.BackupsMarked = last, []string{"/elsewhere"}
				s.AutomaticFailed = &state.Failure{At: last, Reason: []i18n.Message{{Key: "backup.not_steady"}}}
				s.Requested = map[string]state.Requested{"motd": {Value: "hi"}}
			})
			r := m.settled()
			// What the players are told goes in the server folder, which goes too.
			told := filepath.Join(t.TempDir(), "told.txt")
			f, err := os.OpenFile(filepath.Join(m.p.ServerDir, "told.txt"), os.O_CREATE|os.O_APPEND, 0o644)
			must(t, err)
			f.Close()
			must(t, os.Link(f.Name(), told))
			latest, err := os.Stat(filepath.Join(m.p.ServerDir, "logs", "latest.log"))
			must(t, err)
			before := r.status()
			p, err := r.DeletePlan(t.Context())
			must(t, err)
			if p.Dir != m.p.ServerDir || p.Backups != m.backupsDir() || p.Players == nil || len(p.Problems) != 0 || p.Free != nil {
				t.Fatalf("%+v", p)
			}
			files := view(t, m.p.ServerDir)
			for _, word := range []string{"Confirmar", "world", "yes", ""} {
				_, err := r.deleteServer(api.DeleteRequest{Confirm: word, Now: true})
				wantCode(t, err, http.StatusConflict, "delete.confirm")
			}
			sameView(t, view(t, m.p.ServerDir), files)
			if st := r.status(); !st.Started.Equal(before.Started) || len(r.backups().Page.Items) != 0 {
				t.Fatalf("something changed: %+v", st)
			}

			ps, err := r.deleteServer(api.DeleteRequest{Confirm: tt.word, Now: true})
			must(t, err)
			if got, want := steps(ps), "delete.stopping daemon.backup.copying daemon.backup.checking delete.removing delete.done"; got != want {
				t.Errorf("steps %s\nwant %s", got, want)
			}
			now := i18n.New(tt.lang).M(i18n.Message{Key: "game.delete_now"}) + "\n"
			if data, err := os.ReadFile(told); err != nil || !strings.Contains(string(data), now) {
				t.Errorf("told %q, %v", data, err)
			}
			l := r.backups().Page.Items
			if len(l) != 1 || l[0].Kind != backup.BeforeDelete || !l[0].Permanent {
				t.Fatalf("%+v", l)
			}
			valid(t, m.backupsDir(), l[0].ID)
			logs := m.beside(".logs-")
			if done := ps[len(ps)-1].Step; len(logs) != 1 || !slices.Equal(done.Args, []string{l[0].ID, logs[0]}) {
				t.Errorf("%+v, logs %q", done, logs)
			}
			if moved, err := os.Stat(filepath.Join(logs[0], "logs", "latest.log")); err != nil || !os.SameFile(moved, latest) {
				t.Errorf("the logs: %v", err)
			}
			empty(t, m.p.ServerDir)
			if left := m.beside(".deleting-"); len(left) != 0 {
				t.Errorf("left %q", left)
			}
			if st := r.status(); st.Setup != api.SetupNew || st.Phase != "stopped" {
				t.Errorf("%+v", st)
			}
			if data, err := os.ReadFile(m.p.Config); err != nil || string(data) != config {
				t.Errorf("config %q, %v", data, err)
			}
			s := m.state().Get()
			if s.Launched != nil || s.Requested != nil || s.AutomaticFailed != nil || s.Deletion != nil || s.Restore != nil ||
				s.PendingSetup != nil || s.PendingAdmin != "" || len(s.Crashes) != 0 || s.GaveUp || s.StoppedOnPurpose {
				t.Errorf("not forgotten: %+v", s)
			}
			if !s.LastAutomatic.Equal(last) || !slices.Equal(s.BackupsMarked, []string{"/elsewhere"}) {
				t.Errorf("forgotten: %+v", s)
			}
			if h := s.History; len(h) == 0 || h[0].Action != opDelete || h[0].Detail != l[0].ID || h[0].User != me(t) {
				t.Errorf("history %+v", h)
			}
		})
	}
}

// A deletion can be cancelled while the players are warned, like a stop.
func TestDeleteWarnsPlayers(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m, "Ana")
	m.writeConfig(fmt.Sprintf("[server]\nwarn_players = %q\n[ui]\nlanguage = \"en\"\n", forEver))
	r := m.boot()
	r.until("running")
	r.free()
	done := make(chan error, 1)
	go func() { _, err := r.deleteServer(api.DeleteRequest{ID: "d-1", Confirm: "confirm"}); done <- err }()
	op := warning(t, r)
	if op.Name != opDelete || !op.Cancellable || op.ID != "d-1" {
		t.Errorf("%+v", op)
	}
	must(t, r.Cancel(t.Context(), "d-1"))
	wantKey(t, <-done, "daemon.cancelled")
	m.wantTold("[Server] The server will stop in 1000 seconds to be deleted", "[Server] Cancelled: the server will not be deleted now")
	if st := r.status(); st.Phase != "running" || len(r.backups().Page.Items) != 0 || len(m.beside(".logs-")) != 0 {
		t.Errorf("%+v", st)
	}
}

func TestDeleteBackupFailsChangesNothing(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	var full atomic.Bool
	m.o.backupWrap = func(w io.Writer) io.Writer {
		if full.Load() {
			return fullDisk{}
		}
		return w
	}
	m.install()
	r := m.settled()
	mine := m.mine()
	files := view(t, m.p.ServerDir)
	before := r.status()
	full.Store(true)
	_, err := r.deleteServer(api.DeleteRequest{Confirm: "confirm"})
	wantKey(t, err, "backup.disk_full")
	if st := r.until("running"); st.Started.Equal(before.Started) {
		t.Errorf("it was not stopped: %+v", st)
	}
	sameView(t, view(t, m.p.ServerDir), files)
	if _, err := os.Stat(mine); err != nil || len(m.beside(".logs-")) != 0 {
		t.Errorf("the logs moved: %v", err)
	}
	if n := len(r.backups().Page.Items); n != 0 || m.state().Get().Deletion != nil {
		t.Errorf("%d backups, %+v", n, m.state().Get().Deletion)
	}
}

// Review Focus 2: a cut at any step leaves the whole server or none, before Java starts.
func TestDeleteCutAtEachStep(t *testing.T) {
	t.Parallel()
	for i, step := range []string{"stopped", "backed-up", "logs-moved", "renamed", "removing", "removed"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			var cut atomic.Bool
			m.o.cut = func(s string) bool { return s == step && !cut.Swap(true) }
			m.install()
			r := m.settled()
			mine := m.mine()
			files := view(t, m.p.ServerDir)
			_, err := r.deleteServer(api.DeleteRequest{Confirm: "confirm"})
			if err == nil || !cut.Load() {
				t.Fatalf("not cut: %v", err)
			}
			r.shutdown()
			r = m.boot()
			logs := m.beside(".logs-")
			h := m.state().Get().History
			if i < 3 {
				r.until("running")
				sameView(t, view(t, m.p.ServerDir), files)
				_, err := os.Stat(mine)
				moved := i == 2
				if moved != (err != nil) || moved != (len(logs) == 1) {
					t.Errorf("moved %v: %v, %q", moved, err, logs)
				}
				if said := len(h) > 0 && h[0].Action == "delete_undone"; said != moved || moved && h[0].Detail != logs[0] {
					t.Errorf("history %+v", h)
				}
			} else {
				empty(t, m.p.ServerDir)
				if st := r.status(); st.Setup != api.SetupNew || len(logs) != 1 || len(h) == 0 || h[0].Action != opDelete {
					t.Errorf("%+v, %q, %+v", st, logs, h)
				}
			}
			if left := m.beside(".deleting-"); len(left) != 0 || m.state().Get().Deletion != nil {
				t.Errorf("left %q", left)
			}
			l := r.backups().Page.Items
			if i >= 1 && (len(l) != 1 || l[0].Kind != backup.BeforeDelete) || i == 0 && len(l) != 0 {
				t.Fatalf("%+v", l)
			}
			if i >= 1 {
				valid(t, m.backupsDir(), l[0].ID)
			}
		})
	}
}

func TestDeleteRefusesWhatIsNotOurs(t *testing.T) {
	t.Parallel()
	for name, folder := range map[string]func(*machine){
		"foreign": func(m *machine) {
			must(t, os.MkdirAll(m.p.ServerDir, 0o755))
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "notes.txt"), []byte("mine"), 0o644))
		},
		"empty": func(*machine) {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			folder(m)
			r := m.boot()
			files := tree(t, m.p.ServerDir)
			_, err := r.DeletePlan(t.Context())
			wantCode(t, err, http.StatusConflict, "delete.not_ours")
			_, err = r.deleteServer(api.DeleteRequest{Confirm: "confirm"})
			wantCode(t, err, http.StatusConflict, "delete.not_ours")
			if now := tree(t, m.p.ServerDir); !maps.Equal(now, files) || len(m.beside(".")) != 0 {
				t.Errorf("changed:\n%v\n%v", now, files)
			}
		})
	}
}

func TestNothingIsSetAsideAfterADelete(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.settled()
	_, err := r.deleteServer(api.DeleteRequest{Confirm: "confirm"})
	must(t, err)
	r.d.checkFolders()
	if aside := m.beside(".written-after-removal-"); len(aside) != 0 || hasWarning(r.status(), "daemon.server_folder_gone") {
		t.Errorf("set aside: %q", aside)
	}
	empty(t, m.p.ServerDir)
}

// D13: without room for its backup it does not begin, and freeing old ones lets it.
func TestDeleteBlockedWithoutSpace(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	var free atomic.Uint64
	free.Store(1 << 50)
	const total = 1 << 51
	m.o.freeSpace = func(string) (uint64, uint64, error) { return free.Load(), total, nil }
	m.install()
	r := m.settled()
	var temps []string
	for range 3 {
		c.tick()
		temps = append(temps, r.made(api.BackupRequest{Temp: true, Now: true}))
	}
	copied, err := backup.Measure(t.Context(), backup.Source{Dir: m.p.ServerDir})
	must(t, err)
	free.Store(uint64(copied) + backup.Margin + backup.Reserve(total) - 1)
	p, err := r.DeletePlan(t.Context())
	must(t, err)
	if len(p.Problems) != 1 || p.Problems[0].Key != "backup.no_space" || p.Free == nil || !slices.Equal(p.Free.IDs, temps[:1]) {
		t.Fatalf("%+v", p)
	}
	before, told := r.status(), len(m.told())
	files := view(t, m.p.ServerDir)
	_, err = r.deleteServer(api.DeleteRequest{Confirm: "confirm"})
	wantCode(t, err, http.StatusConflict, "backup.no_space")
	if e, ok := err.(*api.Error); !ok || e.Free == nil || !slices.Equal(e.Free.IDs, p.Free.IDs) {
		t.Errorf("%#v", err)
	}
	sameView(t, view(t, m.p.ServerDir), files)
	if st := r.status(); st.Phase != "running" || !st.Started.Equal(before.Started) || len(m.told()) != told {
		t.Errorf("%+v, told %v", st, m.told())
	}
	must(t, r.FreeBackups(t.Context(), p.Free.IDs))
	free.Store(1 << 50)
	_, err = r.deleteServer(api.DeleteRequest{Confirm: "confirm"})
	must(t, err)
	empty(t, m.p.ServerDir)
	if got := ids(r.backups()); len(got) != 3 || !slices.Equal(got[1:], []string{temps[2], temps[1]}) {
		t.Errorf("backups %q", got)
	}
}

// A folder that cannot be set aside leaves the server, which starts again.
func TestDeleteRenameFails(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.rename = func(from, to string) error {
		if from == m.p.ServerDir {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EXDEV}
		}
		return os.Rename(from, to)
	}
	m.install()
	r := m.settled()
	mine := m.mine()
	files := view(t, m.p.ServerDir)
	before := r.status()
	_, err := r.deleteServer(api.DeleteRequest{Confirm: "confirm"})
	wantKey(t, err, "daemon.cannot_use")
	if st := r.until("running"); st.Started.Equal(before.Started) {
		t.Errorf("it was not stopped: %+v", st)
	}
	sameView(t, view(t, m.p.ServerDir), files)
	logs := m.beside(".logs-")
	if len(logs) != 1 {
		t.Fatalf("logs %q", logs)
	}
	if _, err := os.Stat(filepath.Join(logs[0], "logs", filepath.Base(mine))); err != nil {
		t.Error(err)
	}
	s := m.state().Get()
	if s.Deletion != nil || len(s.History) == 0 || s.History[0].Action != "delete_undone" || s.History[0].Detail != logs[0] {
		t.Errorf("%+v", s)
	}
	if l := r.backups().Page.Items; len(l) != 1 || l[0].Kind != backup.BeforeDelete {
		t.Errorf("%+v", l)
	}
}

// A server folder that is a link is refused: renaming it would move only the link.
func TestDeleteRefusesALinkedFolder(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	real := m.p.ServerDir + "-real"
	must(t, os.Mkdir(real, 0o755))
	must(t, os.Symlink(real, m.p.ServerDir))
	m.install()
	r := m.settled()
	p, err := r.DeletePlan(t.Context())
	must(t, err)
	if len(p.Problems) != 1 || p.Problems[0].Key != "daemon.cannot_use" || p.Problems[0].Args[0] != m.p.ServerDir {
		t.Fatalf("%+v", p.Problems)
	}
	_, err = r.deleteServer(api.DeleteRequest{Confirm: "confirm"})
	wantKey(t, err, "daemon.cannot_use")
	if fi, err := os.Lstat(m.p.ServerDir); err != nil || fi.Mode()&os.ModeSymlink == 0 || len(r.backups().Page.Items) != 0 {
		t.Errorf("changed: %v", err)
	}
	r.until("running")
}

// An old folder that cannot be removed is said, but the server is deleted.
func TestDeleteLeavesWhatItCannotRemove(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	stuck := filepath.Join(m.p.ServerDir, "stuck")
	must(t, os.Mkdir(stuck, 0o755))
	must(t, os.WriteFile(filepath.Join(stuck, "f"), nil, 0o644))
	must(t, os.Chmod(stuck, 0o500))
	r := m.settled()
	ps, err := r.deleteServer(api.DeleteRequest{Confirm: "confirm"})
	must(t, err)
	aside := m.beside(".deleting-")
	if len(aside) == 1 {
		t.Cleanup(func() { os.Chmod(filepath.Join(aside[0], "stuck"), 0o700) })
	}
	i := slices.IndexFunc(ps, func(p api.Progress) bool { return p.Warning.Key == "delete.leftover" })
	if len(aside) != 1 || i < 0 || ps[i].Warning.Args[0] != aside[0] || ps[len(ps)-1].Step.Key != "delete.done" {
		t.Fatalf("%q, %+v", aside, ps)
	}
	empty(t, m.p.ServerDir)
	if s := m.state().Get(); s.Deletion != nil || s.History[0].Action != opDelete {
		t.Errorf("%+v", s)
	}
}

// While a deletion is noted, no server is placed: the next start finishes the deletion.
func TestNothingIsPlacedWhileADeletionIsUnfinished(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.settled()
	id := r.made(api.BackupRequest{Now: true})
	_, err := r.deleteServer(api.DeleteRequest{Confirm: "confirm"})
	must(t, err)
	must(t, r.d.state.Update(func(s *state.State) {
		s.Deletion = &state.Deletion{Backup: id, Aside: m.p.ServerDir + ".deleting-x", Logs: m.p.ServerDir + ".logs-x"}
	}))
	_, err = r.setup(request())
	wantCode(t, err, http.StatusConflict, "delete.unfinished")
	_, err = r.setup(api.SetupRequest{Recover: true})
	wantCode(t, err, http.StatusConflict, "delete.unfinished")
	if p := r.plan(id); !slices.ContainsFunc(p.Problems, func(m i18n.Message) bool { return m.Key == "delete.unfinished" }) {
		t.Errorf("%+v", p.Problems)
	}
	empty(t, m.p.ServerDir)
}

func TestDeleteChecksTheBackupsFolderBeforeStopping(t *testing.T) {
	t.Parallel()
	testutil.NotAsRoot(t)
	m := newMachine(t)
	r := m.playedOn("")
	if _, err := os.Stat(m.backupsDir()); err == nil {
		t.Fatal("the backups folder exists")
	}
	must(t, os.Chmod(m.p.StateDir, 0o500))
	t.Cleanup(func() { os.Chmod(m.p.StateDir, 0o700) })
	before := r.status()
	_, err := r.deleteServer(api.DeleteRequest{Confirm: "confirm"})
	if err == nil {
		t.Fatal("it was deleted")
	}
	if st := r.status(); st.Phase != "running" || !st.Started.Equal(before.Started) {
		t.Errorf("it was stopped: %+v", st)
	}
	m.wantTold()
}

func TestDeleteWaitsForAnUnfinishedDeletion(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.settled()
	must(t, r.d.state.Update(func(s *state.State) {
		s.Deletion = &state.Deletion{Aside: m.p.ServerDir + ".deleting-x", Logs: m.p.ServerDir + ".logs-x"}
	}))
	plan, err := r.d.DeletePlan(t.Context())
	must(t, err)
	if !slices.ContainsFunc(plan.Problems, func(m i18n.Message) bool { return m.Key == "delete.unfinished" }) {
		t.Errorf("%+v", plan.Problems)
	}
}
