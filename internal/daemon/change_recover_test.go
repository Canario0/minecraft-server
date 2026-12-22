// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"encoding/json"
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
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/state"
)

// cutUpgrade is a stopped Fabric 26.3 server with a world, whose Minecraft saves it as
// game, and that cut is called at each step of what it does.
func cutUpgrade(t *testing.T, game string, cut func(string) bool) (*machine, *running) {
	m := newMachine(t)
	m.writeConfig("[server]\nstop_timeout = \"2s\"\n")
	m.modrinth()
	m.o.findJava = onlyJava25
	m.o.cut, m.o.saveWait = cut, 2*time.Second
	r := m.stoppedServer()
	m.world("a")
	if game != "" {
		m.fakeGame(game)
	}
	return m, r
}

// Wherever the service dies in a change, the next start finishes it
// or puts the server back as it was, never a mixture.
func TestChangeCutAtEachPhase(t *testing.T) {
	t.Parallel()
	var all []string
	{
		var mu sync.Mutex
		_, r := cutUpgrade(t, "26.2", func(step string) bool {
			if strings.HasPrefix(step, "change:") {
				mu.Lock()
				all = append(all, step)
				mu.Unlock()
			}
			return false
		})
		_, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
		must(t, err)
	}
	replacing := slices.Index(all, "change:replacing:1")
	if replacing != 2 || !slices.Equal(all[len(all)-4:], []string{"change:replaced", "change:starting", "change:started", "change:confirmed"}) {
		t.Fatalf("steps %q", all)
	}
	for i, step := range all {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			var cut atomic.Bool
			var m *machine
			m, r := cutUpgrade(t, "26.2", func(s string) bool {
				if s == "change:replaced" && step == "change:starting" { // Java is launched and never says "Done ("
					must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte("FAKE_MODE=slow\nFAKE_DELAY=1h\nFAKE_GAME=26.2\n"), 0o644))
				}
				return s == step && !cut.Swap(true)
			})
			world, man := view(t, filepath.Join(m.p.ServerDir, "world")), m.manifest()
			_, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
			if err == nil || !cut.Load() {
				t.Fatalf("not cut: %v", err)
			}
			r.shutdown()
			r = m.boot()
			t.Cleanup(func() {
				if t.Failed() {
					t.Log(m.logged())
				}
			})
			kept := step == "change:started" || step == "change:confirmed"
			switch {
			case i < replacing:
				r.until("stopped")
				sameView(t, view(t, filepath.Join(m.p.ServerDir, "world")), world)
				if got := m.manifest(); got != man {
					t.Errorf("manifest %+v, was %+v", got, man)
				}
			case !kept:
				r.until("running")
				sameView(t, view(t, filepath.Join(m.p.ServerDir, "world")), world)
				if got := m.manifest(); got != man {
					t.Errorf("manifest %+v, was %+v", got, man)
				}
			default:
				r.until("running")
				eventually(t, "the change is settled", func() bool {
					return slices.ContainsFunc(m.state().Get().History, func(e state.Event) bool { return e.Action == opUpgrade })
				})
				if got := m.manifest(); got.GameVersion != "26.2" {
					t.Errorf("manifest %+v", got)
				}
			}
			if got := m.state().Get().Updates.Failed; len(got) != 0 { // a cut is no failure
				t.Errorf("failed %q", got)
			}
			eventually(t, "nothing of the change is left", func() bool {
				left, err := filepath.Glob(filepath.Join(m.p.ServerDir, ".mcsctl", "change-*"))
				must(t, err)
				return len(left) == 0 && len(m.restoring()) == 0 && m.state().Get().Change == nil
			})
			must(t, instance.Check(m.p.ServerDir))
		})
	}
}

// A confirmed change whose world was not saved yet starts with the world of before, and
// once saved the check is strict again.
func TestConfirmedButUnsavedStartsAgain(t *testing.T) {
	t.Parallel()
	var m *machine
	m, r := cutUpgrade(t, "", func(s string) bool {
		if s == "change:replaced" { // so that nothing saves it before the cut
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte("FAKE_MODE=no-save\n"), 0o644))
		}
		return s == "change:confirmed"
	})
	_, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
	if err == nil {
		t.Fatal("not cut")
	}
	r.shutdown()
	if c := m.state().Get().Change; c == nil || c.Phase != changeConfirmed {
		t.Fatalf("change %+v", c)
	}
	m.fakeEnv = ""
	m.fakeGame("26.2")
	r = m.boot()
	r.until("running")
	eventually(t, "the change is settled", func() bool { return m.state().Get().Change == nil })
	m.changed()
	must(t, instance.Check(m.p.ServerDir))
	if from := r.d.worldFrom(); from != "" {
		t.Errorf("world from %q", from)
	}
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "world", "level.dat"), level("26.3", "a"), 0o644))
	if err := r.Restart(t.Context(), api.StopOptions{}); err == nil {
		t.Error("a world of 26.3 started with 26.2")
	}
}

// The work of a change that the service did not end goes, but that of one in progress.
func TestLeftoverWorkIsRemoved(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	m.saveState(func(s *state.State) {
		s.Change = &state.Change{ID: "kept", Kind: opUpdate, From: "26.3", To: "26.3", Backup: "b", Phase: changeStuck}
	})
	work := filepath.Join(m.p.ServerDir, ".mcsctl")
	for _, dir := range []string{"change-gone/new", "change-kept/old"} {
		must(t, os.MkdirAll(filepath.Join(work, dir), 0o755))
		must(t, os.WriteFile(filepath.Join(work, dir, "a.jar"), []byte("a"), 0o644))
	}
	r := m.boot()
	r.until("stopped")
	left, err := filepath.Glob(filepath.Join(work, "change-*"))
	must(t, err)
	if !slices.Equal(left, []string{filepath.Join(work, "change-kept")}) {
		t.Errorf("left %q", left)
	}
}

// The jars that an older service kept to undo the last changes to mods go.
func TestOldWayBackIsSwept(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	path := filepath.Join(m.p.StateDir, "state.json")
	data, err := os.ReadFile(path)
	must(t, err)
	var saved map[string]any
	must(t, json.Unmarshal(data, &saved))
	saved["mods_before"] = map[string]any{"id": "X", "user": "me", "moves": []any{}}
	saved["no_undo"] = "update"
	data, err = json.Marshal(saved)
	must(t, err)
	must(t, os.WriteFile(path, data, 0o600))
	old := filepath.Join(m.p.ServerDir, ".mcsctl", "change-X", "old", "mods")
	must(t, os.MkdirAll(old, 0o755))
	must(t, os.WriteFile(filepath.Join(old, "a.jar"), []byte("a"), 0o644))
	r := m.boot()
	r.until("stopped")
	if w := m.works(); len(w) != 0 {
		t.Errorf("left %q", w)
	}
}

// Only another latest.log that says "Done (" tells that a change started.
func TestDoneSinceNeedsANewLog(t *testing.T) {
	t.Parallel()
	server := t.TempDir()
	dir := filepath.Join(server, "logs")
	must(t, os.MkdirAll(dir, 0o755))
	latest := filepath.Join(dir, "latest.log")
	done := "[12:00:00] [Server thread/INFO]: Done (1.234s)! For help, type \"help\"\n"
	write := func(text string) {
		must(t, os.WriteFile(latest, []byte(text), 0o644))
	}
	if doneSince(server, state.LogMark{}) {
		t.Error("no log at all")
	}
	write("[12:00:00] [Server thread/INFO]: Starting minecraft server version 26.3\n" + done)
	mark := logMark(server)
	if doneSince(server, mark) {
		t.Error("the same log")
	}
	if !doneSince(server, state.LogMark{}) {
		t.Error("no log before")
	}
	later := time.Unix(0, mark.MTime).Add(time.Second)
	must(t, os.Chtimes(latest, later, later))
	if !doneSince(server, mark) {
		t.Error("its inode again, with another mtime")
	}
	must(t, os.Rename(latest, filepath.Join(dir, "2026-12-17-1.log")))
	write(strings.Repeat("x", 100_000) + "\n" + done)
	if !doneSince(server, mark) {
		t.Error("another inode")
	}
	write("[12:00:00] [Server thread/INFO]: <Bob> Done (1.234s)! For help, type \"help\"\n")
	if doneSince(server, mark) {
		t.Error("without Done (")
	}
}

// pipeFor puts a named pipe at path. Whoever still waits to read it after a while fails
// the test, and is let go.
func pipeFor(t *testing.T, path string) {
	t.Helper()
	must(t, os.RemoveAll(path))
	must(t, syscall.Mkfifo(path, 0o644))
	hung := time.AfterFunc(10*time.Second, func() {
		t.Error("it waits for a named pipe")
		if f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	})
	t.Cleanup(func() { hung.Stop() })
}

// A latest.log that is no regular file never holds the service, and tells of no start.
func TestDoneSinceNeedsARegularLog(t *testing.T) {
	t.Parallel()
	server := t.TempDir()
	dir := filepath.Join(server, "logs")
	must(t, os.MkdirAll(dir, 0o755))
	latest, other := filepath.Join(dir, "latest.log"), filepath.Join(dir, "other.log")
	must(t, os.WriteFile(other, []byte("[12:00:00] [Server thread/INFO]: Done (1.234s)! For help, type \"help\"\n"), 0o644))
	must(t, os.Symlink(other, latest))
	if doneSince(server, state.LogMark{}) {
		t.Error("a link")
	}
	pipeFor(t, latest)
	if doneSince(server, state.LogMark{}) {
		t.Error("a pipe")
	}
}

// A mod that leaves a named pipe as the log of the start does not stop the rollback.
func TestPipeAsLogIsRolledBack(t *testing.T) {
	t.Parallel()
	m, r := cutUpgrade(t, "26.2", func(s string) bool { return s == "change:started" })
	_, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
	if err == nil {
		t.Fatal("not cut")
	}
	r.shutdown()
	pipeFor(t, filepath.Join(m.p.ServerDir, "logs", "latest.log"))
	r = m.boot()
	eventually(t, "the change is undone", func() bool { return r.d.state.Get().Change == nil })
	if got := m.manifest(); got.GameVersion != "26.3" {
		t.Errorf("manifest %+v", got)
	}
}

// A rollback that the service did not end is finished, or begun again.
func TestRollbackCutIsFinished(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"extracting", "swapping:2"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			var cut atomic.Bool
			var m *machine
			m, r := cutUpgrade(t, "", func(s string) bool {
				if s == "change:replaced" {
					must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte("FAKE_MODE=incompatible-mod\n"), 0o644))
				}
				return s == step && !cut.Swap(true)
			})
			world, man := view(t, filepath.Join(m.p.ServerDir, "world")), m.manifest()
			_, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
			if err == nil || !cut.Load() {
				t.Fatalf("not cut: %v", err)
			}
			if c := m.state().Get().Change; c == nil || c.Phase != changeRestoring {
				t.Fatalf("change %+v", c)
			}
			r.shutdown()
			r = m.boot()
			r.until("running")
			sameView(t, view(t, filepath.Join(m.p.ServerDir, "world")), world)
			if got := m.manifest(); got != man {
				t.Errorf("manifest %+v, was %+v", got, man)
			}
			eventually(t, "nothing of the change is left", func() bool { return len(m.restoring()) == 0 && m.state().Get().Restore == nil })
			m.changed()
			must(t, instance.Check(m.p.ServerDir))
		})
	}
}

// A version that applied hotfixes could leave one in progress, as an update that changes
// the game: it is finished or undone as any other change.
func TestHotfixOfBeforeIsFinishedOrUndone(t *testing.T) {
	t.Parallel()
	for step, kept := range map[string]bool{
		"change:prepared": false, "change:replacing:2": false, "change:replaced": false, "change:started": true, "change:confirmed": true,
	} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			var cut atomic.Bool
			m := newMachine(t)
			m.modrinth(lithium1, lithium3, easyauth1)
			m.o.findJava = onlyJava25
			m.o.cut = func(s string) bool { return s == step && !cut.Swap(true) }
			r := m.stoppedServer()
			m.down.offer("26.3.1")
			m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar})
			m.world("a")
			m.fakeGame("26.3.1")
			man := m.manifest()
			if _, err := r.upgrade(api.UpgradeRequest{Version: "26.3.1", Confirm: "26.3.1"}); err == nil {
				t.Fatal("not cut")
			}
			r.shutdown()
			m.saveState(func(s *state.State) {
				if s.Change != nil { // a confirmed one may have been settled before the end
					s.Change.Kind = opUpdate
				} else if step != "change:confirmed" {
					t.Error("no change was left")
				}
			})
			r = m.boot()
			eventually(t, "nothing of the change is left", func() bool {
				left, err := filepath.Glob(filepath.Join(m.p.ServerDir, ".mcsctl", "change-*"))
				must(t, err)
				return len(left) == 0 && m.state().Get().Change == nil && r.status().Operation == nil
			})
			got, mods := m.manifest(), m.mods()
			if !kept && (got != man || !slices.Equal(mods, []string{"easyauth.jar", "lithium.jar"})) {
				t.Errorf("not undone: %+v, mods %q", got, mods)
			}
			off := m.state().Get().Updates.ByChange
			if kept && (got.GameVersion != "26.3.1" || !slices.Equal(mods, []string{"LiTh0003.jar", "easyauth.jar.disabled"}) || !slices.Equal(off, []string{"easyauth.jar"})) {
				t.Errorf("not finished: %+v, mods %q, turned off %q", got, mods, off)
			}
			must(t, instance.Check(m.p.ServerDir))
		})
	}
}

// A change that is kept after a cut remembers the mods it turned off, as one that ends.
func TestRecoveredChangeKeepsWhatItTurnedOff(t *testing.T) {
	t.Parallel()
	var cut atomic.Bool
	m := newMachine(t)
	m.modrinth(easyauth1)
	m.o.findJava = onlyJava25
	m.o.cut = func(s string) bool { return s == "change:started" && !cut.Swap(true) }
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"easyauth.jar": easyauth1.Jar})
	m.world("a")
	if _, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"}); err == nil {
		t.Fatal("not cut")
	}
	r.shutdown()
	r = m.boot()
	r.until("running")
	eventually(t, "the change is settled", func() bool { return m.state().Get().Change == nil })
	if got := m.state().Get().Updates.ByChange; !slices.Equal(got, []string{"easyauth.jar"}) {
		t.Errorf("turned off by the change %q", got)
	}
	if got := m.mods(); !slices.Equal(got, []string{"easyauth.jar.disabled"}) {
		t.Errorf("mods %q", got)
	}
}

// A change cut before it replaced anything leaves running the server that ran.
func TestCutInPreparingStartsAgain(t *testing.T) {
	t.Parallel()
	var cut atomic.Bool
	m, r := cutUpgrade(t, "26.2", func(s string) bool { return s == "change:backed-up" && !cut.Swap(true) })
	must(t, r.Start(t.Context()))
	r.until("running")
	if _, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2", Now: true}); err == nil || !cut.Load() {
		t.Fatalf("not cut: %v", err)
	}
	r.shutdown()
	r = m.boot()
	r.until("running")
	if got := m.manifest(); got.GameVersion != "26.3" {
		t.Errorf("manifest %+v", got)
	}
	m.changed()
}

// A change is in the history once confirmed, even if a later change takes the place
// of it before its world is saved.
func TestConfirmedChangeIsInTheHistory(t *testing.T) {
	t.Parallel()
	var m *machine
	m, r := cutUpgrade(t, "", func(s string) bool {
		if s == "change:replaced" { // the world is never saved, so the change stays confirmed
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte("FAKE_MODE=no-save\n"), 0o644))
		}
		return false
	})
	_, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
	must(t, err)
	if c := m.state().Get().Change; c == nil || c.Phase != changeConfirmed {
		t.Fatalf("change %+v", c)
	}
	upgrade := m.state().Get().Change.ID
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	m.down.newLoader.Store(true)
	r.apply(api.ApplyRequest{}) // it takes the place of the change, whatever its end
	s := m.state().Get()
	if s.Change != nil && s.Change.ID == upgrade {
		t.Fatalf("change %+v", s.Change)
	}
	if !slices.ContainsFunc(s.History, func(e state.Event) bool { return e.Action == opUpgrade }) {
		t.Errorf("history %+v", s.History)
	}
}
