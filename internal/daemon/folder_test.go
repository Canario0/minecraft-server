package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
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
	w := watchFolder(dir, nil)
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
	w := watchFolder(dir, nil)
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
	before := watchFolder(dir, nil)
	must(t, os.Rename(dir, dir+".old"))
	must(t, os.Mkdir(dir, 0o755))
	// A handoff after the change: the folder is still the one of the service before.
	data, err := json.Marshal(before.id())
	must(t, err)
	var id *folderID
	must(t, json.Unmarshal(data, &id))
	if !watchFolder(dir, id).changed() {
		t.Fatal("the change before the handoff is lost")
	}
}

func TestAFolderOfTheServiceThatIsGoneIsSaidAndNotUsed(t *testing.T) {
	m := newMachine(t)
	r := m.boot()
	if st := r.status(); st.Setup != api.SetupNew || st.Reason.Key != "" {
		t.Fatalf("before: %+v", st)
	}
	must(t, os.RemoveAll(m.p.StateDir))
	st := r.status()
	if st.Setup != "" || st.Reason.Key != "daemon.folder_gone" || st.Reason.Args[0] != m.p.StateDir {
		t.Fatalf("the status does not say it: setup %q, reason %+v", st.Setup, st.Reason)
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
	if st := r.status(); st.Setup != api.SetupNew || st.Reason.Key != "" || len(st.Warnings) != 0 {
		t.Fatalf("%+v", st)
	}
	if _, err := os.Stat(m.p.ServerDir); err != nil {
		t.Fatalf("it is not made again: %v", err)
	}
	_, err := r.setup(api.SetupRequest{AcceptEULA: true, Loader: "fabric"})
	must(t, err)
	r.until("running")
}

func TestAServerFolderThatIsGoneWhileMinecraftRunsIsSaid(t *testing.T) {
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	must(t, os.RemoveAll(m.p.ServerDir))
	gone := func() bool {
		return slices.ContainsFunc(r.status().Warnings, func(w i18n.Message) bool { return w.Key == "daemon.server_folder_gone" })
	}
	if !gone() {
		t.Fatal("the status does not say it")
	}
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	if gone() {
		t.Fatal("it is said once Minecraft has stopped")
	}
	if st := r.status(); st.Setup != api.SetupNew {
		t.Fatalf("setup %q: %+v", st.Setup, st)
	}
}

// Minecraft finds its files from the path of its folder, so when it saves it makes the
// folder again with part of the world. That is set aside, never removed.
func TestWhatMinecraftWritesAfterItsFolderIsRemovedIsSetAside(t *testing.T) {
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	must(t, os.RemoveAll(m.p.ServerDir))
	if st := r.status(); !slices.ContainsFunc(st.Warnings, func(w i18n.Message) bool { return w.Key == "daemon.server_folder_gone" }) {
		t.Fatalf("%+v", st)
	}
	must(t, os.MkdirAll(filepath.Join(m.p.ServerDir, "world"), 0o755)) // as its save does
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	if st := r.status(); st.Setup != api.SetupNew {
		t.Fatalf("setup %q: %+v", st.Setup, st)
	}
	empty(t, m.p.ServerDir)
	aside, _ := filepath.Glob(m.p.ServerDir + ".written-after-removal-*")
	if len(aside) != 1 {
		t.Fatalf("set aside: %v", aside)
	}
	if _, err := os.Stat(filepath.Join(aside[0], "world")); err != nil {
		t.Error(err)
	}
	if !strings.Contains(m.logged(), aside[0]) {
		t.Errorf("the log does not say where:\n%s", m.logged())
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
	if st := r.status(); st.Phase != "running" || st.Reason.Key != "daemon.folder_gone" {
		t.Fatalf("phase %s, reason %+v", st.Phase, st.Reason)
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
	if !strings.Contains(m.logged(), "was removed or replaced") {
		t.Errorf("the log does not say why:\n%s", m.logged())
	}
}

func TestOnlyAServiceThatIsStartedAgainEndsByItself(t *testing.T) {
	m := newMachine(t)
	m.o.folderEvery = 5 * time.Millisecond
	r := m.boot()
	must(t, os.RemoveAll(m.p.StateDir))
	if st := r.status(); st.Reason.Key != "daemon.folder_gone" {
		t.Fatalf("reason %+v", st.Reason)
	}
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
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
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
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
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
