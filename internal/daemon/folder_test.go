// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/handoff"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/supervisor"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

// empty fails unless there is nothing in dir, which the service makes.
func empty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Errorf("in the folder of the server: %v, %v", entries, err)
	}
}

func TestFolderWatchTellsTheFolderFromAnotherOne(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "server")
	must(t, os.Mkdir(dir, 0o755))
	w := watchFolder(dir, nil, nil)
	if w.changed() {
		t.Fatal("the same folder is not another one")
	}
	must(t, os.WriteFile(filepath.Join(dir, "x"), nil, 0o644))
	must(t, os.Remove(filepath.Join(dir, "x")))
	if w.changed() {
		t.Fatal("what is in it changes nothing")
	}
	must(t, os.Remove(dir))
	if !w.changed() {
		t.Fatal("a folder that is gone is not seen")
	}
	// One that has the same inode is never made at once, while the other one stays.
	keep := filepath.Join(filepath.Dir(dir), "keep")
	must(t, os.Mkdir(keep, 0o755))
	must(t, os.Mkdir(dir, 0o755))
	if !w.changed() {
		t.Fatal("another folder in its place is not seen")
	}
}

func TestFolderWatchTakesTheFirstFolderThatAppears(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "server")
	w := watchFolder(dir, nil, nil)
	if w.changed() {
		t.Fatal("no folder yet is not a change")
	}
	must(t, os.Mkdir(dir, 0o755)) // as a setup does
	if w.changed() {
		t.Fatal("the first folder is the one of the service")
	}
	must(t, os.Rename(dir, dir+".old"))
	must(t, os.Mkdir(dir, 0o755))
	if !w.changed() {
		t.Fatal("another folder in its place is not seen")
	}
}

func TestFolderWatchGoesOnFromTheOneBefore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "server")
	must(t, os.Mkdir(dir, 0o755))
	before := watchFolder(dir, nil, nil)
	must(t, os.Rename(dir, dir+".old"))
	must(t, os.Mkdir(dir, 0o755))
	// A handoff after the change: the folder is still the one of the service before.
	data, err := json.Marshal(before.id())
	must(t, err)
	var id *folderID
	must(t, json.Unmarshal(data, &id))
	if !watchFolder(dir, id, nil).changed() {
		t.Fatal("the change before the handoff is lost")
	}
}

func TestAFolderOfTheServiceThatIsGoneIsSaidAndNotUsed(t *testing.T) {
	m := newMachine(t)
	m.o.folderEvery = 5 * time.Millisecond
	r := m.boot()
	if st := r.status(); st.Setup != api.SetupNew || st.Reason.Key != "" {
		t.Fatalf("before: %+v", st)
	}
	must(t, os.RemoveAll(m.p.StateDir))
	var st api.Status
	eventually(t, "the status says it", func() bool { st = r.status(); return st.Reason.Key == "daemon.folder_gone" })
	if st.Setup != "" || st.Reason.Args[0] != m.p.StateDir {
		t.Fatalf("setup %q, reason %+v", st.Setup, st.Reason)
	}
	must(t, os.RemoveAll(m.p.ServerDir))
	_, err := r.setup(api.SetupRequest{AcceptEULA: true, Loader: "fabric"})
	wantKey(t, err, "daemon.folder_gone")
	if _, err := os.Stat(m.p.ServerDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the setup has made the folder: %v", err)
	}
	_, err = r.SetupOptions(t.Context(), "", false)
	wantKey(t, err, "daemon.folder_gone")
}

func TestAServerFolderThatIsGoneIsMadeAgain(t *testing.T) {
	m := newMachine(t)
	r := m.boot()
	if _, err := os.Stat(m.p.ServerDir); err != nil {
		t.Fatalf("the service has not made it: %v", err)
	}
	must(t, os.RemoveAll(m.p.ServerDir))
	// The status only says what the last look found, and does not make it.
	r.status()
	if _, err := os.Stat(m.p.ServerDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the status has made it: %v", err)
	}
	if _, err := r.SetupOptions(t.Context(), "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.p.ServerDir); err != nil {
		t.Fatalf("it is not made again: %v", err)
	}
	if st := r.status(); st.Setup != api.SetupNew || st.Reason.Key != "" || len(st.Warnings) != 0 {
		t.Fatalf("%+v", st)
	}
	_, err := r.setup(api.SetupRequest{AcceptEULA: true, Loader: "fabric"})
	must(t, err)
	r.until("running")
}

func TestAServerFolderThatIsGoneWhileMinecraftRunsIsSaid(t *testing.T) {
	m := newMachine(t)
	m.o.folderEvery = 5 * time.Millisecond
	m.install()
	r := m.settled() // the fake generator writes its calls in the server folder
	must(t, os.RemoveAll(m.p.ServerDir))
	gone := func() bool {
		return slices.ContainsFunc(r.status().Warnings, func(w i18n.Message) bool { return w.Key == "daemon.server_folder_gone" })
	}
	eventually(t, "the status says it", gone)
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	eventually(t, "it is not said once Minecraft has stopped", func() bool { return !gone() })
	if st := r.status(); st.Setup != api.SetupNew {
		t.Fatalf("setup %q: %+v", st.Setup, st)
	}
}

// Minecraft finds its files from the path of its folder, so when it saves it makes the
// folder again with part of the world. That is set aside, never removed.
// Whether anything looked while Minecraft ran does not matter.
func TestWhatMinecraftWritesAfterItsFolderIsRemovedIsSetAside(t *testing.T) {
	m := newMachine(t)
	m.install()
	r := m.settled() // the fake generator writes its calls in the server folder
	must(t, os.RemoveAll(m.p.ServerDir))
	must(t, os.MkdirAll(filepath.Join(m.p.ServerDir, "world"), 0o755)) // as its save does
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	var aside []string
	eventually(t, "set aside, and a new folder", func() bool {
		aside, _ = filepath.Glob(m.p.ServerDir + ".written-after-removal-*")
		_, err := os.Stat(m.p.ServerDir)
		return len(aside) > 0 && err == nil
	})
	if len(aside) != 1 {
		t.Fatalf("set aside: %v", aside)
	}
	empty(t, m.p.ServerDir)
	if st := r.status(); st.Setup != api.SetupNew {
		t.Fatalf("setup %q: %+v", st.Setup, st)
	}
	if _, err := os.Stat(filepath.Join(aside[0], "world")); err != nil {
		t.Error(err)
	}
	if !strings.Contains(m.logged(), aside[0]) {
		t.Errorf("the log does not say where:\n%s", m.logged())
	}
}

// A folder that somebody puts in place while nothing runs is theirs, and is used.
func TestAServerFolderPutInPlaceWhileNothingRunsIsUsed(t *testing.T) {
	m := newMachine(t)
	m.install()
	r := m.settled() // the fake generator writes its calls in the server folder
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	r.SetupOptions(t.Context(), "", false) // a look, with Minecraft stopped
	must(t, os.Rename(m.p.ServerDir, m.p.ServerDir+".mine"))
	must(t, os.MkdirAll(filepath.Join(m.p.ServerDir, "world"), 0o755))
	r.SetupOptions(t.Context(), "", false)
	if aside, _ := filepath.Glob(m.p.ServerDir + ".written-after-removal-*"); len(aside) != 0 {
		t.Fatalf("set aside: %v", aside)
	}
	if _, err := os.Stat(filepath.Join(m.p.ServerDir, "world")); err != nil {
		t.Fatal(err)
	}
}

// A folder of the service that becomes read-only is one that was replaced: systemd
// leaves the new one read-only for the service.
func TestAFolderOfTheServiceThatCannotBeWrittenAnyMoreIsGone(t *testing.T) {
	m := newMachine(t)
	readOnly := atomic.Bool{}
	m.o.readOnly = func(dir string) bool { return dir == m.p.StateDir && readOnly.Load() }
	r := m.boot()
	readOnly.Store(true)
	_, err := r.SetupOptions(t.Context(), "", false)
	wantKey(t, err, "daemon.folder_gone")
}

// One that already was when the service began is not: it would only begin again.
func TestAFolderOfTheServiceThatWasReadOnlyFromTheStartIsUsed(t *testing.T) {
	m := newMachine(t)
	m.o.readOnly = func(dir string) bool { return dir == m.p.StateDir }
	r := m.boot()
	if _, err := r.SetupOptions(t.Context(), "", false); err != nil {
		t.Fatal(err)
	}
}

func TestTheServiceEndsToStartAgainWhenItsFolderIsGoneAndNothingRuns(t *testing.T) {
	m := newMachine(t)
	m.o.restartable, m.o.folderEvery = true, 5*time.Millisecond
	m.install()
	r := m.boot()
	r.until("running")
	must(t, os.Rename(m.p.StateDir, m.p.StateDir+".old"))
	must(t, os.Mkdir(m.p.StateDir, 0o750))
	// Minecraft runs, so the service says what to do and waits.
	var st api.Status
	eventually(t, "the status says it", func() bool { st = r.status(); return st.Reason.Key == "daemon.folder_gone" })
	if st.Phase != "running" {
		t.Fatalf("phase %s", st.Phase)
	}
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	var err error
	eventually(t, "the end", func() bool {
		select {
		case err = <-r.ended:
			r.ended <- nil // it has ended, as it should
			return true
		default:
			return false
		}
	})
	wantKey(t, err, "daemon.folder_restart")
	for _, want := range []string{"was removed or replaced", "ends so that systemd starts it again", "has stopped to start again"} {
		if !strings.Contains(m.logged(), want) {
			t.Errorf("the log does not say %q:\n%s", want, m.logged())
		}
	}
}

func TestOnlyAServiceThatIsStartedAgainEndsByItself(t *testing.T) {
	m := newMachine(t)
	m.o.folderEvery = 5 * time.Millisecond
	r := m.boot()
	must(t, os.RemoveAll(m.p.StateDir))
	eventually(t, "the status says it", func() bool { return r.status().Reason.Key == "daemon.folder_gone" })
	// It has looked again since, and has done nothing.
	seen := r.d.folder.looks.Load()
	eventually(t, "two more looks", func() bool { return r.d.folder.looks.Load() >= seen+2 })
	select {
	case err := <-r.ended:
		t.Fatalf("it has ended: %v", err)
	default:
	}
}

func TestASetupInAFolderThatCannotBeWrittenSaysWhyInWords(t *testing.T) {
	testutil.NotAsRoot(t)
	m := newMachine(t)
	must(t, os.MkdirAll(m.p.ServerDir, 0o555))
	t.Cleanup(func() { os.Chmod(m.p.ServerDir, 0o755) })
	r := m.boot()
	_, err := r.setup(api.SetupRequest{AcceptEULA: true, Loader: "fabric"})
	if err == nil {
		t.Fatal("it was set up")
	}
	for _, msg := range api.Messages(err) {
		es := i18n.New("es").M(msg)
		if strings.Contains(es, "permission denied") || !strings.Contains(es, "permiso denegado") {
			t.Errorf("%+v: %q", msg, es)
		}
	}
}

// spanishOnly fails if what err says in Spanish has the words of the system in English.
func spanishOnly(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatal("no error")
	}
	text := api.Text(i18n.New("es"), err)
	if strings.Contains(text, "permission denied") || !strings.Contains(text, want) {
		t.Errorf("%q", text)
	}
}

func TestAStateThatCannotBeSavedSaysWhyInWords(t *testing.T) {
	testutil.NotAsRoot(t)
	t.Run("start", func(t *testing.T) {
		m := newMachine(t)
		m.install()
		m.saveState(stoppedNow(t))
		r := m.boot()
		must(t, os.Chmod(m.p.StateDir, 0o555))
		t.Cleanup(func() { os.Chmod(m.p.StateDir, 0o755) })
		spanishOnly(t, r.Start(t.Context()), "permiso denegado")
	})
	t.Run("setup", func(t *testing.T) {
		m := newMachine(t)
		r := m.boot()
		must(t, os.Chmod(m.p.StateDir, 0o555))
		t.Cleanup(func() { os.Chmod(m.p.StateDir, 0o755) })
		_, err := r.setup(api.SetupRequest{AcceptEULA: true, Loader: "fabric", Admin: "Ana"})
		spanishOnly(t, err, "permiso denegado")
	})
}

// The same for a Minecraft that the service took over from the one before: it ran, so
// what is there once it has ended may be what it wrote. The service watches the folders
// before it takes Java over, so that Java cannot end before they are watched.
func TestWhatAMinecraftTakenOverWritesIsSetAside(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	java, _ := m.takeOver()
	must(t, os.RemoveAll(m.p.ServerDir))
	must(t, os.MkdirAll(filepath.Join(m.p.ServerDir, "world"), 0o755)) // as its save does
	must(t, java.Process.Kill())
	eventually(t, "set aside", func() bool {
		aside, _ := filepath.Glob(m.p.ServerDir + ".written-after-removal-*")
		return len(aside) == 1
	})
}

// takeOver opens a service that goes on from one before, which had started the Java
// it returns, once it has learnt the commands of that Minecraft.
func (m *machine) takeOver() (*exec.Cmd, *daemon) {
	t := m.t
	t.Helper()
	inR, inW, err := os.Pipe()
	must(t, err)
	outR, outW, err := os.Pipe()
	must(t, err)
	java := exec.Command("sleep", "600") // stands for Java, which the one before started
	java.Stdin, java.Stdout = inR, outW
	java.Dir = m.p.ServerDir // as Java: while it is there, the number of the removed folder is not given to a new one
	must(t, java.Start())
	inR.Close()
	outW.Close()
	t.Cleanup(func() { java.Process.Kill() })
	d := m.inherit(supervisor.Running, &handoff.Payload{ChildPID: java.Process.Pid}, map[string]*os.File{fileStdin: inW, fileStdout: outR})
	m.learnt()
	return java, d
}

// inherit opens a service that goes on from one before, with Minecraft in phase and files.
func (m *machine) inherit(phase supervisor.Phase, payload *handoff.Payload, files map[string]*os.File) *daemon {
	t := m.t
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(m.p.Socket), 0o755))
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: m.p.Socket, Net: "unix"})
	must(t, err)
	listener, err := l.File()
	must(t, err)
	l.Close()
	must(t, os.MkdirAll(m.p.StateDir, 0o750))
	lock, err := os.Create(filepath.Join(m.p.StateDir, "lock"))
	must(t, err)
	now := time.Now()
	files[fileLock], files[fileListener] = lock, listener
	in := &inherited{
		handover: handover{Format: 1, Version: "1.0.0", Phase: phase, Since: now, Started: now, Login: &time.Time{}},
		payload:  payload,
		files:    files,
	}
	d, err := open(m.p, "1.2.3", m.o, in)
	must(t, err)
	t.Cleanup(func() { d.sup.KillIf(anyRun, nil); d.ops.close(); d.tasks.Wait(); d.listener.Close(); lock.Close() })
	d.sup.Resume()
	return d
}
