// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

var testserver string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "testserver")
	if err != nil {
		panic(err)
	}
	stop, err := testutil.GuardMain(dir)
	if err != nil {
		panic(err)
	}
	testserver = filepath.Join(dir, "java")
	cmd := exec.Command("go", "build", "-buildvcs=false", "-o", testserver, "../testserver")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	code := 1
	if err != nil {
		fmt.Fprintf(os.Stderr, "build testserver: %v\n%s", err, out)
	} else {
		code = m.Run()
	}
	stop()
	os.RemoveAll(dir)
	os.Exit(code)
}

// patience is how long to wait for something that must happen.
const patience = 30 * time.Second

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func jar(t *testing.T, name, body string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create(name)
	must(t, err)
	w.Write([]byte(body))
	must(t, z.Close())
	return b.Bytes()
}

// writeServer fills dir with a server that instance.Check accepts if the two
// versions are the same.
func writeServer(t *testing.T, dir, pinned, installed string) {
	t.Helper()
	launcher := jar(t, "install.properties", "fabric-loader-version=0.20.1\ngame-version="+pinned+"\n")
	game := jar(t, "version.json", fmt.Sprintf(`{"id": %q, "java_version": 25}`, installed))
	s256, s1 := sha256.Sum256(launcher), sha1.Sum(game)
	m := instance.Manifest{
		Loader: "fabric", GameVersion: pinned, LoaderVersion: "0.20.1", JavaMajor: 25,
		LauncherSHA256: hex.EncodeToString(s256[:]), GameJarSHA1: hex.EncodeToString(s1[:]),
	}
	must(t, os.MkdirAll(filepath.Dir(instance.GameJar(dir, m)), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "fabric-server-launch.jar"), launcher, 0o644))
	must(t, os.WriteFile(instance.GameJar(dir, m), game, 0o644))
	must(t, instance.WriteManifest(dir, m))
}

// writePaperServer fills dir with a Paper server of 26.3 that instance.Check
// accepts.
func writePaperServer(t *testing.T, dir string) {
	t.Helper()
	paper := jar(t, "version.json", `{"id": "26.3", "java_version": 25}`)
	game := jar(t, "version.json", `{"id": "26.3", "java_version": 25, "x": 1}`)
	s256, s1 := sha256.Sum256(paper), sha1.Sum(game)
	m := instance.Manifest{
		Loader: "paper", GameVersion: "26.3", LoaderVersion: "277", JavaMajor: 25,
		LauncherSHA256: hex.EncodeToString(s256[:]), GameJarSHA1: hex.EncodeToString(s1[:]),
	}
	must(t, os.MkdirAll(filepath.Dir(instance.GameJar(dir, m)), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "paper.jar"), paper, 0o644))
	must(t, os.WriteFile(instance.GameJar(dir, m), game, 0o644))
	must(t, instance.WriteManifest(dir, m))
}

// paperCommand runs the fake server printing what Paper prints.
func paperCommand(mode string, delay time.Duration) (string, []string, error) {
	name, args, err := fakeCommand(mode, delay)
	return name, append([]string{"FAKE_FORMAT=paper"}, args...), err
}

// newPaperHarness is newHarness for a Paper server, whose console has no threads.
func newPaperHarness(t *testing.T, mode string, delay time.Duration, tweaks ...tweak) *harness {
	t.Helper()
	dir := t.TempDir()
	writePaperServer(t, dir)
	stateDir := filepath.Join(t.TempDir(), "state")
	must(t, os.Mkdir(stateDir, 0o755))
	store, _, err := state.OpenWith(filepath.Join(stateDir, "state.json"), fsutil.WriteAtomic)
	must(t, err)
	var h *harness
	command := func(o *Options) {
		o.Command = func() (string, []string, error) {
			h.launches.Add(1)
			return paperCommand(h.mode.Load().(string), delay)
		}
	}
	h = newHarnessAt(t, mode, dir, stateDir, store, append([]tweak{command}, tweaks...)...)
	return h
}

type event struct {
	phase  Phase
	reason i18n.Message
}

// harness is a supervisor of the fake server whose transitions can be awaited.
type harness struct {
	*Supervisor
	t        *testing.T
	dir      string
	stateDir string
	store    *state.Store
	events   atomic.Pointer[chan event] // nil once the test has ended
	launches atomic.Int32               // calls to Command
	mode     atomic.Value
	clock    atomic.Int64 // seconds added to a fixed time
}

type tweak func(*Options)

func fakeCommand(mode string, delay time.Duration) (string, []string, error) {
	return "/usr/bin/env", []string{
		"FAKE_MODE=" + mode, "FAKE_DELAY=" + delay.String(),
		testserver, "-Xms1G", "-Xmx1G", "-jar", "fabric-server-launch.jar", "nogui",
	}, nil
}

// anyRun lets KillIf force whatever runs.
func anyRun(Snapshot) (bool, error) { return false, nil }

func (h *harness) Kill() error {
	_, err := h.KillIf(anyRun, nil)
	return err
}

func newHarness(t *testing.T, mode string, tweaks ...tweak) *harness {
	t.Helper()
	dir := t.TempDir()
	writeServer(t, dir, "26.3", "26.3")
	stateDir := filepath.Join(t.TempDir(), "state")
	must(t, os.Mkdir(stateDir, 0o755))
	store, _, err := state.OpenWith(filepath.Join(stateDir, "state.json"), fsutil.WriteAtomic)
	must(t, err)
	return newHarnessAt(t, mode, dir, stateDir, store, tweaks...)
}

func newHarnessAt(t *testing.T, mode, dir, stateDir string, store *state.Store, tweaks ...tweak) *harness {
	t.Helper()
	h := &harness{t: t, dir: dir, stateDir: stateDir, store: store}
	events := make(chan event, 10_000)
	h.events.Store(&events)
	h.mode.Store(mode)
	o := Options{
		Dir: dir,
		Command: func() (string, []string, error) {
			h.launches.Add(1)
			return fakeCommand(h.mode.Load().(string), 0)
		},
		StartTimeout: func(bool) time.Duration { return time.Hour },
		StopTimeout:  func() time.Duration { return patience },
		RestartDelay: time.Millisecond,
		State:        store,
		Now: func() time.Time {
			return time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC).Add(time.Duration(h.clock.Load()) * time.Second)
		},
	}
	for _, f := range tweaks {
		f(&o)
	}
	h.Supervisor = New(o)
	h.observe = h.note
	t.Cleanup(func() {
		h.Kill()
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		defer cancel()
		if err := h.Shutdown(ctx); err != nil && ctx.Err() != nil {
			t.Errorf("the server is still alive: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "two-servers.txt")); err == nil {
			t.Error("there were two servers at once")
		}
		h.events.Store(nil) // what Detach left behind keeps the harness, but not this
	})
	return h
}

// note passes a change on to until, and drops it once the test has ended.
func (h *harness) note(p Phase, r i18n.Message) {
	if events := h.events.Load(); events != nil {
		*events <- event{p, r}
	}
}

// until waits for phase and returns it with everything that came before.
func (h *harness) until(phase Phase) []event {
	h.t.Helper()
	var seen []event
	timeout := time.After(patience)
	for {
		select {
		case e := <-*h.events.Load():
			if seen = append(seen, e); e.phase == phase {
				return seen
			}
		case <-timeout:
			h.t.Fatalf("never %s; saw %v, now %+v", phase, seen, h.Snapshot())
		}
	}
}

func (h *harness) start() {
	h.t.Helper()
	must(h.t, h.Start(h.t.Context()))
}

// running starts the server and waits for it.
func (h *harness) running() {
	h.t.Helper()
	h.start()
	h.until(Running)
}

func (h *harness) pid() int {
	h.t.Helper()
	pid := h.Snapshot().PID
	if pid == 0 {
		h.t.Fatal("no process")
	}
	return pid
}

// breakState makes every later save of the state fail, also for root.
func (h *harness) breakState() { must(h.t, os.RemoveAll(h.stateDir)) }

func phases(events []event) []Phase {
	var out []Phase
	for _, e := range events {
		out = append(out, e.phase)
	}
	return out
}

func wantPhases(t *testing.T, events []event, want ...Phase) {
	t.Helper()
	if got := phases(events); !slices.Equal(got, want) {
		t.Fatalf("phases %v, want %v", got, want)
	}
}

func wantReason(t *testing.T, m i18n.Message, en, es string) {
	t.Helper()
	for lang, want := range map[string]string{"en": en, "es": es} {
		if text := i18n.New(lang).M(m); !strings.Contains(text, want) || strings.Contains(text, "%!") {
			t.Errorf("%s: %q does not mention %q", lang, text, want)
		}
	}
}

func wantErr(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

// freeze stops Java in a way that it cannot notice, not even that this process
// died. A helper kills it in that case, as no cleanup would run.
func (h *harness) freeze() {
	h.t.Helper()
	pid := h.pid()
	guard := exec.Command("/bin/sh", "-c", "read x; kill -KILL "+strconv.Itoa(pid))
	stdin, err := guard.StdinPipe()
	must(h.t, err)
	must(h.t, guard.Start())
	h.t.Cleanup(func() {
		guard.Process.Kill() // before its stdin is closed
		guard.Wait()
		stdin.Close()
	})
	must(h.t, syscall.Kill(pid, syscall.SIGSTOP))
	eventually(h.t, "it stops", func() bool { return stopped(pid) })
}

// stopped reports whether every thread of pid has stopped. A SIGSTOP only asks for it:
// the threads stop when they next run, and meanwhile they still read.
func stopped(pid int) bool {
	tasks, err := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	if err != nil { // no /proc: ps says it for the whole process
		out, err := exec.Command("ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
		return err == nil && strings.HasPrefix(strings.TrimSpace(string(out)), "T")
	}
	for _, task := range tasks {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%s/stat", pid, task.Name()))
		// The state follows the name, which is in parentheses and may have spaces.
		i := strings.LastIndexByte(string(stat), ')')
		if err != nil || i < 0 || i+2 >= len(stat) || stat[i+2] != 'T' {
			return false
		}
	}
	return true
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// eventually is only for things that the supervisor does not announce.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(patience); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out: %s", what)
		}
	}
}

func TestStartStop(t *testing.T) {
	h := newHarness(t, "normal")
	if s := h.Snapshot(); s.Phase != Stopped || s.PID != 0 {
		t.Fatalf("new: %+v", s)
	}
	h.start()
	pid := h.pid()
	wantPhases(t, h.until(Running), Starting, Running)
	if s := h.Snapshot(); s.PID != pid || s.Reason.Key != "" || s.Since.IsZero() {
		t.Fatalf("running: %+v", s)
	}
	if runtime.GOOS == "linux" && h.Snapshot().RSSBytes == 0 {
		t.Error("no memory use")
	}
	must(t, h.Stop(t.Context()))
	if !h.store.Get().StoppedOnPurpose {
		t.Error("not recorded when the stop was reported as complete")
	}
	if s := h.Snapshot(); s.Phase != Stopped || s.PID != 0 || s.RSSBytes != 0 || s.Reason.Key != "" {
		t.Errorf("stopped: %+v", s)
	}
	if alive(pid) {
		t.Error("still alive")
	}
	wantPhases(t, h.until(Stopped), Stopping, Stopped)

	h.running() // and back
	if h.store.Get().StoppedOnPurpose {
		t.Error("still marked as stopped")
	}
}

func TestInGameStop(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	must(t, h.Send("stop"))
	wantPhases(t, h.until(Stopped), Stopped)
	if n := h.launches.Load(); n != 1 || !h.store.Get().StoppedOnPurpose || h.AutoStart() {
		t.Errorf("%d launches, %+v", n, h.store.Get())
	}
}

func TestExitWithoutAStopLineIsNotAStop(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	must(t, h.Send("exit0"))
	seen := h.until(Stopped)
	wantReason(t, seen[len(seen)-1].reason, "by itself", "por sí solo")
	if s := h.Snapshot(); s.Reason.Key != "supervisor.ended_itself" || h.launches.Load() != 1 || !h.store.Get().StoppedOnPurpose || h.AutoStart() {
		t.Errorf("%+v, %d launches", s, h.launches.Load())
	}
}

func TestDetachRefusesOnceTheGameAnnouncedItsStop(t *testing.T) {
	h := newHarness(t, "slow-stop", func(o *Options) {
		o.Command = func() (string, []string, error) { return fakeCommand("slow-stop", 2*time.Second) }
	})
	h.running()
	must(t, h.Send("stop"))
	eventually(t, "the stop is announced", func() bool { return h.Snapshot().Closing })
	if _, err := h.Detach(t.Context()); err != ErrUnsteady {
		t.Fatalf("got %v", err)
	}
	wantPhases(t, h.until(Stopped), Stopped)
	if s := h.Snapshot(); s.Reason.Key != "" {
		t.Errorf("%+v", s)
	}
}

func TestAutoStart(t *testing.T) {
	h := newHarness(t, "normal")
	if !h.AutoStart() {
		t.Error("a new server must start")
	}
	h.running()
	must(t, h.Stop(t.Context()))

	path := filepath.Join(h.stateDir, "state.json")
	reopened, _, err := state.OpenWith(path, fsutil.WriteAtomic)
	must(t, err)
	if New(Options{State: reopened}).AutoStart() {
		t.Error("started in the same boot")
	}
	must(t, reopened.Update(func(s *state.State) { s.BootID = "another" }))
	if !New(Options{State: reopened}).AutoStart() {
		t.Error("did not start after a reboot")
	}
}

func TestUnsavedGiveUpIsLogged(t *testing.T) {
	var l logged
	h := newHarness(t, "normal", withLog(&l))
	h.running()
	must(t, h.Send("crash"))
	h.until(Running)
	must(t, os.RemoveAll(h.stateDir))
	must(t, h.Send("crash"))
	h.until(Failed)
	if !strings.Contains(l.String(), "gave up") {
		t.Errorf("the log does not say that giving up was not saved:\n%s", l.String())
	}
}

func TestCrashRestarts(t *testing.T) {
	h := newHarness(t, "crash-later")
	h.start()
	seen := h.until(Failed)
	wantPhases(t, seen, Starting, Running, Starting, Running, Starting, Running, Failed)
	for _, i := range []int{2, 6} {
		wantReason(t, seen[i].reason, "unexpectedly", "inesperada")
	}
	if n := h.launches.Load(); n != 3 || len(h.store.Get().Crashes) != 3 {
		t.Fatalf("%d launches, %d crashes", n, len(h.store.Get().Crashes))
	}
	if h.store.Get().StoppedOnPurpose {
		t.Error("a failure is not a stop on purpose")
	}

	// Started by hand, it gets all its attempts again.
	h.start()
	h.until(Failed)
	if n := h.launches.Load(); n != 6 {
		t.Errorf("%d launches", n)
	}
}

// Giving up ends the series of crashes, whatever happens before the next start.
func TestStartAfterFailedForgetsCrashes(t *testing.T) {
	reopen := func(h *harness) *harness {
		must(h.t, h.Shutdown(h.t.Context()))
		store, _, err := state.OpenWith(filepath.Join(h.stateDir, "state.json"), fsutil.WriteAtomic)
		must(h.t, err)
		return newHarnessAt(h.t, "normal", h.dir, h.stateDir, store)
	}
	stop := func(h *harness) *harness {
		must(h.t, h.Stop(h.t.Context()))
		return h
	}
	fail := map[string]func(*harness){
		"crashes": func(h *harness) {
			for range 2 {
				must(h.t, h.Send("crash"))
				h.until(Running)
			}
			must(h.t, h.Send("crash"))
		},
		"a permanent cause": func(h *harness) {
			must(h.t, h.Send("crash"))
			h.until(Running)
			h.mode.Store("eula")
			must(h.t, h.Send("crash"))
		},
	}
	between := map[string]func(*harness) *harness{
		"nothing":      func(h *harness) *harness { return h },
		"stop":         stop,
		"new service":  reopen,
		"stop and new": func(h *harness) *harness { return reopen(stop(h)) },
		"new and stop": func(h *harness) *harness { return stop(reopen(h)) },
	}
	for cause, fail := range fail {
		for name, between := range between {
			t.Run(cause+"/"+name, func(t *testing.T) {
				h := newHarness(t, "normal")
				h.running()
				fail(h)
				h.until(Failed)
				if len(h.store.Get().Crashes) == 0 {
					t.Error("the crashes must stay visible while failed")
				}
				h = between(h)
				h.mode.Store("normal")
				h.running()
				if n := len(h.store.Get().Crashes); n != 0 {
					t.Errorf("%d crashes kept", n)
				}
				for range 2 {
					must(t, h.Send("crash"))
					wantPhases(t, h.until(Running), Starting, Running)
				}
				must(t, h.Send("crash"))
				wantPhases(t, h.until(Failed), Failed)
			})
		}
	}
}

func TestGivingUpIsRememberedWithoutTheState(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	must(t, h.Send("crash"))
	h.until(Running)
	h.breakState()
	must(t, h.Send("crash"))
	h.until(Failed)
	must(t, os.Mkdir(h.stateDir, 0o755))
	must(t, h.Stop(t.Context()))
	h.running()
	if n := len(h.store.Get().Crashes); n != 0 {
		t.Errorf("%d crashes kept", n)
	}
}

// A stop that is not after a failure does not hide the crashes.
func TestStopKeepsCrashes(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	for range 2 {
		must(t, h.Send("crash"))
		h.until(Running)
	}
	must(t, h.Stop(t.Context()))
	h.until(Stopped)
	h.running()
	must(t, h.Send("crash"))
	wantPhases(t, h.until(Failed), Failed)
}

const reportName = "crash-2026-12-13_22.33.22-server.txt"

// Minecraft exits with code 0 when the game itself crashes.
func TestGameCrash(t *testing.T) {
	for command, mentions := range map[string][2]string{
		"crash-report": {reportName, reportName}, "crash-unsaved": {"without saving", "sin guardar"},
	} {
		t.Run(command, func(t *testing.T) {
			h := newHarness(t, "normal")
			h.running()
			for range 2 {
				must(t, h.Send(command))
				seen := h.until(Running)
				wantPhases(t, seen, Starting, Running)
				wantReason(t, seen[0].reason, mentions[0], mentions[1])
			}
			must(t, h.Send(command))
			seen := h.until(Failed)
			wantPhases(t, seen, Failed)
			wantReason(t, seen[0].reason, mentions[0], mentions[1])
			if st := h.store.Get(); h.launches.Load() != 3 || len(st.Crashes) != 3 || st.StoppedOnPurpose {
				t.Errorf("%d launches, %+v", h.launches.Load(), st)
			}
		})
	}
}

// A stop that was asked for is honoured, but what happened is not hidden.
func TestGameCrashWhileStopping(t *testing.T) {
	for name, end := range map[string]func(*harness) error{
		"stop":     func(h *harness) error { return h.Stop(h.t.Context()) },
		"shutdown": func(h *harness) error { return h.Shutdown(h.t.Context()) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, "crash-on-stop")
			h.running()
			must(t, end(h))
			wantPhases(t, h.until(Stopped), Stopping, Stopped)
			wantReason(t, h.Snapshot().Reason, reportName, reportName)
			st := h.store.Get()
			if h.launches.Load() != 1 || len(st.Crashes) != 0 || st.StoppedOnPurpose != (name == "stop") {
				t.Errorf("%d launches, %+v", h.launches.Load(), st)
			}
		})
	}
}

// Nor does a crash of one Java count against the next one.
func TestStopAfterTalkingAboutCrashes(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	must(t, h.Send("crash-report"))
	h.until(Running)
	must(t, h.Send("say [21:49:28] [Server thread/ERROR]: This crash report has been saved to: /x/crash-1.txt"))
	must(t, h.Send("stop"))
	wantPhases(t, h.until(Stopped), Stopped)
	if s := h.Snapshot(); s.Reason.Key != "" || !h.store.Get().StoppedOnPurpose || h.launches.Load() != 2 {
		t.Errorf("%+v %+v", s, h.store.Get())
	}
}

// Shutdown forgets a SIGTERM taken for a crash, but not a crash of the game that
// was followed by one.
func TestShutdownRemembersGameCrash(t *testing.T) {
	h := newHarness(t, "crash-on-stop", func(o *Options) { o.RestartDelay = time.Hour })
	h.running()
	must(t, syscall.Kill(h.pid(), syscall.SIGTERM))
	wantReason(t, h.until(Starting)[0].reason, reportName, reportName)
	must(t, h.Shutdown(t.Context()))
	if n := len(h.store.Get().Crashes); n != 1 {
		t.Errorf("%d crashes", n)
	}
}

func TestCrashesFarApart(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	for range 5 {
		h.clock.Add(11 * 60)
		must(t, h.Send("crash"))
		wantPhases(t, h.until(Running), Starting, Running)
		if n := len(h.store.Get().Crashes); n != 1 {
			t.Fatalf("%d crashes kept", n)
		}
	}
}

// The third crash gives up in the same write, so that a power cut does not lose it. One
// of the future, from before the clock was set back, does not count.
func TestCrashesAreCounted(t *testing.T) {
	h := newHarness(t, "normal")
	for _, tt := range []struct {
		minutes int64
		want    int
	}{{0, 1}, {5, 2}, {5, 3}, {1, 3}, {-60, 1}, {1, 2}} {
		h.clock.Add(tt.minutes * 60)
		n, err := h.saveCrash(false)
		if st := h.store.Get(); err != nil || n != tt.want || len(st.Crashes) != n || st.GaveUp != (n >= 3) {
			t.Errorf("%d minutes later: %d crashes, want %d, %+v, %v", tt.minutes, n, tt.want, st, err)
		}
	}
}

func TestCrashCountSurvivesRestart(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	for range 2 {
		must(t, h.Send("crash"))
		h.until(Running)
	}
	must(t, h.Shutdown(t.Context()))

	store, _, err := state.OpenWith(filepath.Join(h.stateDir, "state.json"), fsutil.WriteAtomic)
	must(t, err)
	again := newHarnessAt(t, "normal", h.dir, h.stateDir, store)
	again.running()
	must(t, again.Send("crash"))
	again.until(Failed)
}

func TestOOMReason(t *testing.T) {
	h := newHarness(t, "oom")
	h.start()
	seen := h.until(Failed)
	wantReason(t, seen[len(seen)-1].reason, "memory", "memoria")
}

func TestOOMWhileStopping(t *testing.T) {
	h := newHarness(t, "ignore-stop")
	h.running()
	done := make(chan error, 1)
	go func() { done <- h.Stop(t.Context()) }()
	h.until(Stopping)
	must(t, syscall.Kill(h.pid(), syscall.SIGKILL))
	must(t, <-done)
	s := h.Snapshot()
	if s.Phase != Stopped {
		t.Errorf("%+v", s)
	}
	wantReason(t, s.Reason, "memory", "memoria")
}

func TestKill(t *testing.T) {
	h := newHarness(t, "normal")
	wantErr(t, h.Kill(), ErrNotRunning)
	h.running()
	for h.Kill() == nil { // again and again, also while the first one is noticed
	}
	wantPhases(t, h.until(Stopped), Stopping, Stopped)
	if s := h.Snapshot(); s.Reason.Key != "" || !h.store.Get().StoppedOnPurpose || len(h.store.Get().Crashes) != 0 {
		t.Errorf("%+v %+v", s, h.store.Get())
	}
}

// None of these gets better by trying again.
func TestPermanentFailures(t *testing.T) {
	for mode, mentions := range map[string]string{
		"port-in-use": "25565", "eula": "EULA", "incompatible-mod": "fabric-api, which is missing!",
	} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t, mode)
			h.start()
			seen := h.until(Failed)
			wantPhases(t, seen, Starting, Failed)
			wantReason(t, seen[1].reason, mentions, mentions)
			if st := h.store.Get(); h.launches.Load() != 1 || st.StoppedOnPurpose || len(st.Crashes) != 0 {
				t.Errorf("%d launches, %+v", h.launches.Load(), st)
			}
		})
	}
}

// Minecraft exits with code 0 when a mod breaks its start: that is not a stop.
func TestExitBeforeDoneIsACrash(t *testing.T) {
	for _, mode := range []string{"mod-crash", "crash-early"} {
		h := newHarness(t, mode)
		h.start()
		seen := h.until(Failed)
		wantPhases(t, seen, Starting, Starting, Starting, Failed)
		if key := seen[1].reason.Key; mode == "crash-early" && key != "supervisor.crashed_starting" {
			t.Errorf("reason %s", key)
		}
		if h.launches.Load() != 3 || h.store.Get().StoppedOnPurpose {
			t.Errorf("%s: %d launches, %+v", mode, h.launches.Load(), h.store.Get())
		}
	}
}

func slowFor(h **harness, d time.Duration) tweak {
	return func(o *Options) {
		o.Command = func() (string, []string, error) {
			(*h).launches.Add(1)
			return fakeCommand("slow", d)
		}
	}
}

func TestStopWhileStarting(t *testing.T) {
	var h *harness
	h = newHarness(t, "", slowFor(&h, 200*time.Millisecond))
	h.start()
	must(t, h.Stop(t.Context()))
	wantPhases(t, h.until(Stopped), Starting, Stopping, Stopped)
	if !h.store.Get().StoppedOnPurpose {
		t.Error("not recorded")
	}
}

func TestStartTimeout(t *testing.T) {
	var h *harness
	var first []bool
	h = newHarness(t, "", slowFor(&h, 500*time.Millisecond), func(o *Options) {
		o.StartTimeout = func(f bool) time.Duration { first = append(first, f); return time.Millisecond }
	})
	h.start()
	seen := h.until(Running)
	wantPhases(t, seen, Starting, Starting, Running)
	wantReason(t, seen[1].reason, "longer", "más")
	if seen[2].reason.Key != "" {
		t.Errorf("reason not cleared: %+v", seen[2])
	}
	if !slices.Equal(first, []bool{true}) {
		t.Errorf("first start: %v", first)
	}
}

func TestDefaultTimeouts(t *testing.T) {
	s := New(Options{})
	if a, b := DefaultStartTimeout(false), DefaultStartTimeout(true); a != 300*time.Second || b != 600*time.Second {
		t.Errorf("default start: %v %v", a, b)
	}
	if a, b := s.o.StartTimeout(false), s.o.StartTimeout(true); a != 300*time.Second || b != 600*time.Second {
		t.Errorf("start: %v %v", a, b)
	}
	if s.o.StopTimeout() != time.Minute {
		t.Errorf("stop: %v", s.o.StopTimeout())
	}
	if s.o.RestartDelay != 5*time.Second {
		t.Errorf("restart: %v", s.o.RestartDelay)
	}
}

func TestStopTimeout(t *testing.T) {
	h := newHarness(t, "ignore-stop", func(o *Options) {
		o.StopTimeout = func() time.Duration { return 50 * time.Millisecond }
	})
	h.running()
	pid := h.pid()
	for range 2 { // asking again waits again
		wantErr(t, h.Stop(t.Context()), ErrStopTimeout)
		if s := h.Snapshot(); s.Phase != Stopping || s.PID != pid || !alive(pid) {
			t.Fatalf("%+v", s)
		}
	}
	wantErr(t, h.Start(t.Context()), ErrStopping)
	// The service may die before Java does.
	eventually(t, "the stop to be recorded", func() bool { return h.store.Get().StoppedOnPurpose })
	must(t, h.Kill())
	h.until(Stopped)
	if r := h.Snapshot().Reason; r.Key != "" {
		t.Errorf("our own kill blamed on something: %+v", r)
	}
}

func TestVersionMismatchNeverLaunches(t *testing.T) {
	h := newHarness(t, "normal")
	writeServer(t, h.dir, "26.3", "26.4")
	var mismatch *instance.MismatchError
	if err := h.Start(t.Context()); !errors.As(err, &mismatch) {
		t.Fatalf("got %v", err)
	}
	if s := h.Snapshot(); s.Phase != Failed || s.PID != 0 {
		t.Errorf("%+v", s)
	}
	wantReason(t, h.Snapshot().Reason, "26.4", "26.4")
	if n := h.launches.Load(); n != 0 {
		t.Errorf("Command called %d times", n)
	}
}

func TestVersionMismatchOnAutomaticRestart(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	writeServer(t, h.dir, "26.3", "26.4")
	must(t, h.Send("crash"))
	h.until(Failed)
	wantReason(t, h.Snapshot().Reason, "26.4", "26.4")
	if n := h.launches.Load(); n != 1 {
		t.Errorf("Command called %d times", n)
	}
}

func TestWorldFromLetsTheChangeStart(t *testing.T) {
	for from, want := range map[string]Phase{"26.3": Running, "": Failed} {
		t.Run(from, func(t *testing.T) {
			h := newHarness(t, "normal", func(o *Options) { o.WorldFrom = func() string { return from } })
			writeServer(t, h.dir, "26.4", "26.4")
			must(t, os.MkdirAll(filepath.Join(h.dir, "world"), 0o755))
			must(t, os.WriteFile(filepath.Join(h.dir, "world", "level.dat"), gzipped(t, testutil.LevelNBT("26.3")), 0o644))
			h.Start(t.Context())
			h.until(want)
			if r := h.Snapshot().Reason; want == Failed && r.Key != "instance.mismatch" {
				t.Errorf("reason %+v", r)
			}
		})
	}
}

func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write(data)
	must(t, w.Close())
	return b.Bytes()
}

func TestLaunchErrors(t *testing.T) {
	old := fakeJava(t, t.TempDir(), "21.0.5")
	for name, tt := range map[string]struct {
		command  func() (string, []string, error)
		mentions string
	}{
		"no Java":       {func() (string, []string, error) { return "", nil, &MissingJavaError{Major: 25} }, "25"},
		"plain error":   {func() (string, []string, error) { return "", nil, errors.New("boom") }, "boom"},
		"no executable": {func() (string, []string, error) { return "/no/such/java", nil, nil }, "/no/such/java"},
		"Java too old":  {func() (string, []string, error) { return old, nil, nil }, "21"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, "", func(o *Options) { o.Command = tt.command })
			err := h.Start(t.Context())
			var m interface{ Message() i18n.Message }
			if !errors.As(err, &m) {
				t.Fatalf("not translatable: %v", err)
			}
			wantReason(t, m.Message(), tt.mentions, tt.mentions)
			wantReason(t, h.Snapshot().Reason, tt.mentions, tt.mentions)
			wantPhases(t, h.until(Failed), Starting, Failed)
		})
	}
}

// While a package is being replaced, Java may be missing for a moment.
func TestRelaunchErrors(t *testing.T) {
	broken := filepath.Join(t.TempDir(), "java") // passes for a program until it is run
	must(t, os.WriteFile(broken, []byte("\x7fELF"), 0o755))
	old := fakeJava(t, t.TempDir(), "21.0.5")
	for name, tt := range map[string]struct {
		command func() (string, []string, error)
		retried bool
	}{
		"no executable": {func() (string, []string, error) { return "/no/such/java", nil, nil }, true},
		"cannot run":    {func() (string, []string, error) { return broken, nil, nil }, true},
		"no Java":       {func() (string, []string, error) { return "", nil, &MissingJavaError{Major: 25} }, true},
		"Java too old":  {func() (string, []string, error) { return old, nil, nil }, false},
		"other error":   {func() (string, []string, error) { return "", nil, errors.New("boom") }, false},
	} {
		for _, recovers := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/%v", name, recovers), func(t *testing.T) {
				var calls atomic.Int32
				h := newHarness(t, "", func(o *Options) {
					o.Command = func() (string, []string, error) {
						if n := calls.Add(1); n == 1 || n > 2 && recovers {
							return fakeCommand("normal", 0)
						}
						return tt.command()
					}
				})
				h.running()
				must(t, h.Send("crash"))
				switch {
				case !tt.retried:
					wantPhases(t, h.until(Failed), Starting, Failed)
				case recovers:
					wantPhases(t, h.until(Running), Starting, Starting, Running)
				default:
					seen := h.until(Failed)
					wantPhases(t, seen, Starting, Starting, Failed)
					if seen[2].reason.Key != seen[1].reason.Key || seen[2].reason.Key == seen[0].reason.Key {
						t.Errorf("reasons: %+v", seen)
					}
				}
			})
		}
	}
}

func TestSend(t *testing.T) {
	h := newHarness(t, "normal")
	for _, line := range []string{"a\nb", "a\rb", "stop\n"} {
		wantErr(t, h.Send(line), ErrMultiline)
	}
	wantErr(t, h.Send("list"), ErrNotRunning)
	h.running()
	wantErr(t, h.Send("a\nb"), ErrMultiline)
	lines, cancel := h.Subscribe()
	must(t, h.Send("say hola ñ"))
	select {
	case l := <-lines:
		if !strings.HasSuffix(l, "[Server thread/INFO]: [Server] hola ñ") {
			t.Errorf("got %q", l)
		}
	case <-time.After(patience):
		t.Fatal("no answer")
	}
	cancel()
	cancel() // harmless
	if _, open := <-lines; open {
		t.Error("channel still open")
	}
}

// A server that stops reading its console must not hang its users, and nothing
// that was sent may end up glued to the next command.
func TestSendToFrozenServer(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	lines, cancel := h.Subscribe()
	defer cancel()
	h.freeze()
	long := "say " + strings.Repeat("x", 50_000)
	var err error
	for range 10 {
		if err = h.Send(long); err != nil {
			break
		}
	}
	wantErr(t, err, ErrNotReading)
	for h.Send("fill") == nil {
	}
	if err := h.Send("say nothing"); err != ErrNotSent {
		t.Errorf("with a full pipe: %v", err)
	}
	must(t, syscall.Kill(h.pid(), syscall.SIGCONT))
	eventually(t, "the console to work again", func() bool { return h.Send("say end") == nil })
	for {
		select {
		case l := <-lines:
			if strings.HasSuffix(l, ": [Server] end") {
				return
			}
			if strings.HasSuffix(l, "Unknown or incomplete command, see below for error") {
				continue // fill
			}
			if !strings.HasSuffix(l, "x") || strings.Contains(l, "say") {
				t.Fatalf("broken command: %.80q", l)
			}
		case <-time.After(patience):
			t.Fatal("no answer")
		}
	}
}

func TestFloodDoesNotBlockOrGrow(t *testing.T) {
	h := newHarness(t, "normal")
	h.running() // warm up
	must(t, h.Stop(t.Context()))
	// It floods until it is told to end, so that every sample is taken during the flood.
	h.mode.Store("flood-until-told")
	_, cancel := h.Subscribe() // never read
	defer cancel()
	inUse := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapInuse + m.StackInuse)
	}
	before := inUse()
	// kept fails if what is in use stays above before. A collection does not free what is
	// allocated while it lasts, so Minecraft must be paused or over: then only what is kept stays.
	kept := func(line int) {
		grown := inUse() - before
		for end := time.Now().Add(patience); grown > 5<<20; grown = inUse() - before {
			if time.Now().After(end) {
				t.Fatalf("grew %d bytes by line %d", grown, line)
			}
		}
	}
	lines, stopReading := h.Subscribe()
	defer stopReading()
	h.running()
	// A sample each 10,000 lines of the flood, by their number: this reader misses most
	// of them, and that must not matter.
	for next := 1; next <= 100_000; {
		select {
		case l := <-lines:
			var n int
			if _, err := fmt.Sscanf(l, "[00:00:00] [Server thread/INFO]: flood %d", &n); err == nil && n >= next {
				must(t, syscall.Kill(h.pid(), syscall.SIGSTOP))
				kept(n)
				must(t, syscall.Kill(h.pid(), syscall.SIGCONT))
				next = n + 10_000
			}
		case <-time.After(patience):
			t.Fatal("the flood does not get to this reader")
		}
	}
	must(t, os.WriteFile(filepath.Join(h.dir, "flood.stop"), nil, 0o644))
	must(t, h.Stop(t.Context())) // it reads the console once the flood is over
	kept(100_000)
}

func TestSubscribersMissNothingIfTheyRead(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	a, cancelA := h.Subscribe()
	b, cancelB := h.Subscribe()
	defer cancelB()
	must(t, h.Send("say one"))
	<-a
	<-b
	cancelA()
	must(t, h.Send("say two"))
	if l := <-b; !strings.HasSuffix(l, "two") {
		t.Errorf("got %q", l)
	}
}

// Stop, Kill and Shutdown during the wait before a restart all cancel it.
func TestEndDuringRestartDelay(t *testing.T) {
	for name, end := range map[string]func(*harness) error{
		"stop":     func(h *harness) error { return h.Stop(h.t.Context()) },
		"kill":     func(h *harness) error { return h.Kill() },
		"shutdown": func(h *harness) error { return h.Shutdown(h.t.Context()) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, "normal", func(o *Options) { o.RestartDelay = time.Hour })
			h.running()
			must(t, h.Send("crash"))
			h.until(Starting)
			if s := h.Snapshot(); s.PID != 0 || s.Reason.Key == "" {
				t.Errorf("waiting: %+v", s)
			}
			must(t, h.Start(t.Context())) // already on its way
			wantErr(t, h.Send("list"), ErrNotRunning)
			must(t, end(h))
			wantPhases(t, h.until(Stopped), Stopping, Stopped)
			st := h.store.Get()
			if h.launches.Load() != 1 || len(st.Crashes) != 1 || st.StoppedOnPurpose != (name != "shutdown") {
				t.Errorf("%d launches, %+v", h.launches.Load(), st)
			}
		})
	}
}

// Whatever ends the start before Java exists, Java is never launched.
func TestEndBeforeLaunch(t *testing.T) {
	for name, end := range map[string]func(*harness) error{
		"stop":     func(h *harness) error { return h.Stop(h.t.Context()) },
		"kill":     func(h *harness) error { return h.Kill() },
		"shutdown": func(h *harness) error { return h.Shutdown(h.t.Context()) },
	} {
		t.Run(name, func(t *testing.T) {
			entered, release := make(chan bool), make(chan bool)
			h := newHarness(t, "", func(o *Options) {
				o.Command = func() (string, []string, error) {
					entered <- true
					<-release
					return "/usr/bin/touch", []string{"launched"}, nil
				}
			})
			started, ended := make(chan error, 1), make(chan error, 1)
			go func() { started <- h.Start(context.Background()) }()
			<-entered
			go func() { ended <- end(h) }()
			h.until(Stopping)
			release <- true
			wantErr(t, <-started, ErrStartCancelled)
			must(t, <-ended)
			h.until(Stopped)
			if _, err := os.Stat(filepath.Join(h.dir, "launched")); err == nil {
				t.Error("launched")
			}
			if h.store.Get().StoppedOnPurpose != (name != "shutdown") {
				t.Errorf("%+v", h.store.Get())
			}
		})
	}
}

func TestStartContext(t *testing.T) {
	entered, release := make(chan bool), make(chan bool)
	h := newHarness(t, "", func(o *Options) {
		o.Command = func() (string, []string, error) {
			entered <- true
			<-release
			return fakeCommand("normal", 0)
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan error, 1)
	go func() { started <- h.Start(ctx) }()
	<-entered
	must(t, h.Start(t.Context())) // already starting
	cancel()
	wantErr(t, <-started, context.Canceled)
	release <- true
	h.until(Running) // it only stopped waiting
	must(t, h.Start(t.Context()))
	if err := h.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}

func TestStopWhenStopped(t *testing.T) {
	h := newHarness(t, "normal")
	must(t, h.store.Update(func(s *state.State) { s.StoppedOnPurpose, s.BootID = true, "an older one" }))
	must(t, h.Stop(t.Context()))
	if h.AutoStart() {
		t.Error("the request must also hold after a restart of the service")
	}
	h.mode.Store("eula")
	h.start()
	h.until(Failed)
	must(t, h.Stop(t.Context()))
	if s := h.Snapshot(); s.Phase != Stopped || s.Reason.Key != "" || !h.store.Get().StoppedOnPurpose {
		t.Errorf("after failed: %+v", s)
	}
}

func TestShutdown(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	must(t, h.Shutdown(t.Context()))
	if _, err := os.Stat(filepath.Join(h.dir, "saved.txt")); err != nil {
		t.Error("did not get SIGTERM")
	}
	wantPhases(t, h.until(Stopped), Stopping, Stopped)
	if st := h.store.Get(); st.StoppedOnPurpose || len(st.Crashes) != 0 || !h.AutoStart() {
		t.Errorf("%+v", st)
	}
	wantErr(t, h.Start(t.Context()), ErrShuttingDown)
	wantErr(t, h.Stop(t.Context()), ErrShuttingDown)
	must(t, h.Shutdown(t.Context()))
	if h.launches.Load() != 1 {
		t.Error("relaunched")
	}
}

// systemd signals Java and the service at once, and Java may be faster.
func TestShutdownAfterJavaGotTheSignal(t *testing.T) {
	for _, earlier := range []int{0, 2} { // the third crash gives up instead of waiting
		h := newHarness(t, "normal", func(o *Options) { o.RestartDelay = time.Hour })
		must(t, h.store.Update(func(s *state.State) {
			for range earlier {
				s.Crashes = append(s.Crashes, h.o.Now())
			}
		}))
		h.running()
		must(t, syscall.Kill(h.pid(), syscall.SIGTERM))
		if earlier == 0 {
			h.until(Starting)
		} else {
			h.until(Failed)
		}
		must(t, h.Shutdown(t.Context()))
		if st := h.store.Get(); st.StoppedOnPurpose || len(st.Crashes) != earlier || st.GaveUp {
			t.Errorf("%+v", st)
		}
	}
}

func TestShutdownRetriesToForget(t *testing.T) {
	h := newHarness(t, "normal", func(o *Options) { o.RestartDelay = time.Hour })
	h.running()
	must(t, syscall.Kill(h.pid(), syscall.SIGTERM))
	h.until(Starting)
	h.breakState()
	for range 2 {
		if err := h.Shutdown(t.Context()); err == nil {
			t.Fatal("no error, and the crash is still there")
		}
	}
	must(t, os.Mkdir(h.stateDir, 0o755))
	must(t, h.Shutdown(t.Context()))
	if n := len(h.store.Get().Crashes); n != 0 {
		t.Errorf("%d crashes", n)
	}
}

func TestShutdownWhileStopping(t *testing.T) {
	h := newHarness(t, "ignore-stop")
	h.running()
	stopped := make(chan error, 1)
	go func() { stopped <- h.Stop(context.Background()) }()
	h.until(Stopping)
	must(t, h.Shutdown(t.Context()))
	must(t, <-stopped)
	if !h.store.Get().StoppedOnPurpose {
		t.Error("the stop was asked for and must be remembered")
	}
}

func TestShutdownGivesUpWaiting(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	h.freeze()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	wantErr(t, h.Shutdown(ctx), context.DeadlineExceeded)
	if s := h.Snapshot(); s.Phase != Stopping || !alive(s.PID) {
		t.Errorf("%+v", s)
	}
	must(t, h.Kill())
	must(t, h.Shutdown(t.Context()))
	if h.store.Get().StoppedOnPurpose {
		t.Error("marked as stopped on purpose")
	}
}

func TestStateCannotBeSaved(t *testing.T) {
	t.Run("stop", func(t *testing.T) {
		h := newHarness(t, "normal")
		h.running()
		h.breakState()
		err := h.Stop(t.Context())
		var e *Error
		if !errors.As(err, &e) {
			t.Fatalf("got %v", err)
		}
		wantReason(t, e.Message(), "could not be saved", "no se pudo guardar")
		if s := h.Snapshot(); s.Phase != Stopped || s.Reason.Key != e.Msg.Key {
			t.Errorf("%+v", s)
		}
	})
	t.Run("stop from the game", func(t *testing.T) {
		h := newHarness(t, "normal")
		h.running()
		h.breakState()
		must(t, h.Send("stop"))
		seen := h.until(Stopped)
		wantReason(t, seen[len(seen)-1].reason, "could not be saved", "no se pudo guardar")
	})
	t.Run("start", func(t *testing.T) {
		h := newHarness(t, "normal")
		must(t, h.Stop(t.Context()))
		h.breakState()
		if err := h.Start(t.Context()); err == nil {
			t.Fatal("no error")
		}
		h.until(Failed)
		if h.Snapshot().PID != 0 {
			t.Error("launched")
		}
	})
	// Without a count there would be no end to the restarts.
	t.Run("crash", func(t *testing.T) {
		h := newHarness(t, "normal")
		h.running()
		h.breakState()
		must(t, h.Send("crash"))
		seen := h.until(Failed)
		wantPhases(t, seen, Failed)
		wantReason(t, seen[0].reason, "cannot be saved", "no se puede guardar")
	})
}

func TestGrandchildHoldsStdout(t *testing.T) {
	h := newHarness(t, "grandchild")
	lines, cancel := h.Subscribe()
	defer cancel()
	h.running()
	for l := range lines {
		if strings.HasSuffix(l, "grandchild ready") {
			break
		}
	}
	data, err := os.ReadFile(filepath.Join(h.dir, "grandchild.pid"))
	must(t, err)
	pid, err := strconv.Atoi(string(data))
	must(t, err)
	defer syscall.Kill(pid, syscall.SIGKILL)
	begin := time.Now()
	must(t, h.Stop(t.Context()))
	if d := time.Since(begin); d > 10*time.Second || !alive(pid) {
		t.Errorf("took %v, grandchild alive: %v", d, alive(pid))
	}
}

func TestJVMErrors(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	must(t, err)
	defer f.Close()
	h := newHarness(t, "normal", func(o *Options) { o.JVMErrors = f })
	h.running()
	if data, _ := os.ReadFile(f.Name()); !strings.Contains(string(data), "testserver: mode normal") {
		t.Errorf("got %q", data)
	}
}

func openFiles(t *testing.T) int {
	t.Helper()
	list, err := os.ReadDir("/dev/fd")
	must(t, err)
	return len(list)
}

func TestNothingLeaks(t *testing.T) {
	h := newHarness(t, "normal")
	cycle := func() {
		h.running()
		must(t, h.Stop(t.Context()))
		h.until(Stopped)
	}
	cycle()
	defer debug.SetGCPercent(debug.SetGCPercent(-1)) // it closes forgotten files
	files, goroutines := openFiles(t), runtime.NumGoroutine()
	for range 10 {
		cycle()
	}
	if n := openFiles(t); n > files {
		t.Errorf("%d open files, there were %d", n, files)
	}
	eventually(t, "goroutines to end", func() bool { return runtime.NumGoroutine() <= goroutines })
}

// Any mix of calls leaves one consistent result and at most one Java.
func TestConcurrentUse(t *testing.T) {
	h := newHarness(t, "normal")
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			for j := range 15 {
				switch (i + j) % 6 {
				case 0, 1:
					h.Start(context.Background())
				case 2:
					h.Stop(context.Background())
				case 3:
					h.Send("crash")
				case 4:
					h.Kill()
				case 5:
					_, cancel := h.Subscribe()
					h.Snapshot()
					h.AutoStart()
					cancel()
				}
			}
		})
	}
	wg.Wait()
	if err := h.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s := h.Snapshot(); s.Phase != Stopped || s.PID != 0 || !h.store.Get().StoppedOnPurpose {
		t.Errorf("%+v", s)
	}
	must(t, h.Start(t.Context()))
	must(t, h.Shutdown(t.Context()))
	if s := h.Snapshot(); s.Phase != Stopped || s.PID != 0 {
		t.Errorf("%+v", s)
	}
}

// Only what Minecraft says, and only while it stops.
func TestStopStep(t *testing.T) {
	h := newHarness(t, "slow-stop", func(o *Options) {
		o.Command = func() (string, []string, error) { return fakeCommand("slow-stop", 2*time.Second) }
	})
	h.running()
	for _, line := range []string{"say Saving worlds", "log <Ana> Saving players", "log [Server] Saving worlds", "log Saving worlds now"} {
		must(t, h.Send(line))
	}
	stopped := make(chan error, 1)
	go func() { stopped <- h.Stop(t.Context()) }()
	var steps []StopStep
	for done := false; !done; time.Sleep(time.Millisecond) {
		select {
		case err := <-stopped:
			must(t, err)
			done = true
		default:
		}
		s := h.Snapshot()
		if s.Phase != Stopping && s.StopStep != "" {
			t.Fatalf("%+v", s)
		}
		if s.StopStep != "" && !slices.Contains(steps, s.StopStep) {
			steps = append(steps, s.StopStep)
		}
	}
	if want := []StopStep{SavingPlayers, SavingWorld}; !slices.Equal(steps, want) {
		t.Errorf("%q, want %q", steps, want)
	}
}

// A force says what it did: Java ended because of it, had ended by itself, or had crashed.
// In every case it stays stopped, and a crash is still a crash.
func TestKillOfAJavaThatHasEnded(t *testing.T) {
	for _, tt := range []struct {
		line    string
		want    Outcome
		crashes int
	}{
		{"crash", Crashed, 1}, // it is not started again
		{"stop", Ended, 0},    // from the game, with its save
		{"", Forced, 0},       // it ends because of the force
	} {
		ended, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		h := newHarness(t, "normal", func(o *Options) {
			o.Exited = func(known bool) {
				if known && tt.line != "" {
					once.Do(func() { close(ended); <-release })
				}
			}
		})
		h.running()
		if tt.line != "" {
			must(t, h.Send(tt.line))
			<-ended // and it has not been collected
		}
		k, err := h.KillIf(anyRun, nil)
		if tt.line != "" {
			close(release)
		}
		if got := k.Outcome(t.Context()); err != nil || got != tt.want || k.Cancelled {
			t.Errorf("%q: %v, want %v, %+v, %v", tt.line, got, tt.want, k, err)
		}
		h.until(Stopped)
		if st := h.store.Get(); len(st.Crashes) != tt.crashes || !st.StoppedOnPurpose {
			t.Errorf("%q: %+v", tt.line, st)
		}
	}
}

// Java may have ended by itself in the moment before the force, without this knowing it
// yet. If it crashed, that is a crash, although it stays stopped as the force asked.
func TestCrashJustBeforeAKill(t *testing.T) {
	ended, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	h := newHarness(t, "normal", func(o *Options) {
		o.Exited = func(known bool) {
			if !known {
				once.Do(func() { close(ended); <-release })
			}
		}
	})
	h.running()
	must(t, h.Send("crash"))
	<-ended
	k, err := h.KillIf(anyRun, nil)
	close(release)
	if got := k.Outcome(t.Context()); err != nil || got != Crashed {
		t.Errorf("%v, %v", got, err)
	}
	h.until(Stopped)
	if st, snap := h.store.Get(), h.Snapshot(); len(st.Crashes) != 1 || !st.StoppedOnPurpose || snap.Reason.Key != "supervisor.crashed" {
		t.Errorf("%+v %+v", st, snap.Reason)
	}
}

// If Java has not been seen to end when the wait ends, it is not known what happened.
func TestKillThatIsNotSeen(t *testing.T) {
	collecting, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	h := newHarness(t, "normal", func(o *Options) {
		o.Exited = func(known bool) {
			if known {
				once.Do(func() { close(collecting); <-release })
			}
		}
	})
	h.running()
	k, err := h.KillIf(anyRun, nil)
	must(t, err)
	<-collecting
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if got := k.Outcome(ctx); got != Unseen {
		t.Errorf("%v", got)
	}
	close(release)
	if got := k.Outcome(t.Context()); got != Forced {
		t.Errorf("later: %v", got)
	}
	h.until(Stopped)
}

// Before Java is launched again there is nothing to force: the start does not happen, and
// the force says that it had crashed.
func TestKillBetweenLaunches(t *testing.T) {
	var h *harness
	h = newHarness(t, "crash-later", func(o *Options) { o.RestartDelay = time.Hour })
	h.start()
	h.until(Starting)
	h.until(Starting) // waiting to start again
	k, err := h.KillIf(anyRun, nil)
	if err != nil || !k.Cancelled || k.Outcome(t.Context()) != Crashed {
		t.Errorf("%+v %v", k, err)
	}
	h.until(Stopped)
}

// Before the first launch nothing had crashed.
func TestKillBeforeTheFirstLaunch(t *testing.T) {
	asked, gate := make(chan struct{}), make(chan struct{})
	h := newHarness(t, "normal", func(o *Options) {
		command := o.Command
		o.Command = func() (string, []string, error) { close(asked); <-gate; return command() }
	})
	started := make(chan error, 1)
	go func() { started <- h.Start(t.Context()) }()
	<-asked
	k, err := h.KillIf(anyRun, nil)
	close(gate)
	<-started
	if err != nil || !k.Cancelled || k.Outcome(t.Context()) != Ended {
		t.Errorf("%+v %v", k, err)
	}
	h.until(Stopped)
}

// A launch that fails is only tried again after a Java that ran and crashed: the first
// one that fails is final. So a force while it waits to try again finds that crash.
func TestKillAfterALaunchThatFailed(t *testing.T) {
	var missing atomic.Bool
	tweak := func(o *Options) {
		command := o.Command
		o.Command = func() (string, []string, error) {
			if missing.Load() {
				return "no-such-java-here", nil, nil // as when its package is being replaced
			}
			return command()
		}
		o.RestartDelay = time.Second // then it tries again, and that is the third crash
	}
	h := newHarness(t, "normal", tweak)
	missing.Store(true)
	if err := h.Start(t.Context()); err == nil {
		t.Fatal("it started")
	}
	h.until(Failed)
	if _, err := h.KillIf(anyRun, nil); err != ErrNotRunning {
		t.Errorf("the first launch: %v", err)
	}

	missing.Store(false)
	h = newHarness(t, "normal", tweak)
	h.running()
	missing.Store(true)
	must(t, h.Send("crash"))
	eventually(t, "the launch after it fails", func() bool { return len(h.store.Get().Crashes) == 2 })
	k, err := h.KillIf(anyRun, nil)
	if err != nil || !k.Cancelled || k.Outcome(t.Context()) != Crashed {
		t.Errorf("%+v %v", k, err)
	}
	h.until(Stopped)
}

// A panic while the lock is held, which the server of the API would recover from, must
// not leave the lock taken: everything else would wait for it.
func TestAPanicDoesNotKeepTheLock(t *testing.T) {
	for name, call := range map[string]func(h *harness){
		"start":    func(h *harness) { h.Start(t.Context()) },
		"stop":     func(h *harness) { h.Stop(t.Context()) },
		"halt":     func(h *harness) { h.Halt(t.Context()) },
		"shutdown": func(h *harness) { h.Shutdown(t.Context()) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, "normal")
			var armed atomic.Bool
			h.observe = func(p Phase, r i18n.Message) {
				if armed.Swap(false) {
					panic("on purpose")
				}
				h.note(p, r)
			}
			if name != "start" {
				h.running()
			}
			armed.Store(true)
			done := make(chan any, 1)
			go func() {
				defer func() { done <- recover() }()
				call(h)
			}()
			if got := <-done; got != "on purpose" {
				t.Fatalf("recovered %v", got)
			}
			snapshot := make(chan Snapshot, 1)
			go func() { snapshot <- h.Snapshot() }()
			select {
			case <-snapshot:
			case <-time.After(patience):
				t.Fatal("the lock was kept")
			}
		})
	}
}

var paperPrefix = regexp.MustCompile(`^\[\d{2}:\d{2}:\d{2} INFO\]: `)

func TestPaperLifecycle(t *testing.T) {
	h := newPaperHarness(t, "slow-stop", time.Second)
	h.start()
	wantPhases(t, h.until(Running), Starting, Running)

	lines, cancel := h.Subscribe()
	defer cancel()
	must(t, h.Send("log hello"))
	if line := wait(t, lines, "hello"); !paperPrefix.MatchString(line) {
		t.Fatalf("%q is not what Paper prints", line)
	}

	stopped := make(chan error, 1)
	go func() { stopped <- h.Stop(t.Context()) }()
	var steps []StopStep
	for done := false; !done; time.Sleep(time.Millisecond) {
		select {
		case err := <-stopped:
			must(t, err)
			done = true
		default:
		}
		if s := h.Snapshot(); s.StopStep != "" && !slices.Contains(steps, s.StopStep) {
			steps = append(steps, s.StopStep)
		}
	}
	if want := []StopStep{SavingPlayers, SavingWorld}; !slices.Equal(steps, want) {
		t.Errorf("%q, want %q", steps, want)
	}
	wantPhases(t, h.until(Stopped), Stopping, Stopped)
	if s := h.Snapshot(); s.Phase != Stopped || s.Reason.Key != "" {
		t.Errorf("stopped: %+v", s)
	}
}

func TestPaperGameCrash(t *testing.T) {
	h := newPaperHarness(t, "normal", 0)
	h.running()
	must(t, h.Send("crash-report"))
	seen := h.until(Running)
	wantPhases(t, seen, Starting, Running)
	wantReason(t, seen[0].reason, reportName, reportName)
}

// A Paper server that another supervisor started is still read as Paper.
func TestPaperHandOver(t *testing.T) {
	h := newPaperHarness(t, "normal", 0)
	h.running()
	h.handOver()
	must(t, h.Send("crash-report"))
	seen := h.until(Running)
	wantPhases(t, seen, Starting, Running)
	wantReason(t, seen[0].reason, reportName, reportName)
}

// When a player last logged in to the Java that runs: never, until Minecraft says it, and
// never again for the next Java.
func TestLastLogin(t *testing.T) {
	h := newHarness(t, "")
	h.running()
	lines, leave := h.Subscribe()
	defer leave()
	// Lines are handled in order, so once the next one is out, the login has been seen.
	said := func(text string) {
		t.Helper()
		must(t, h.Send("log "+text))
		must(t, h.Send("log the end"))
		for line := range lines {
			if strings.HasSuffix(line, "]: the end") {
				return
			}
		}
	}
	said("<Bob> Ana[/127.0.0.1:41662] logged in with entity id 45 at (0.5, 70.0, -7.5)")
	if got := h.LastLogin(); !got.IsZero() {
		t.Errorf("a login at %v before anybody logged in", got)
	}
	h.clock.Store(5)
	said("Ana[/127.0.0.1:41662] logged in with entity id 45 at (0.5, 70.0, -7.5)")
	want := time.Date(2026, 12, 13, 12, 0, 5, 0, time.UTC)
	if got := h.LastLogin(); !got.Equal(want) {
		t.Errorf("a login at %v, want %v", got, want)
	}
	h.handOver() // to another Supervisor, as a live update does
	if got := h.LastLogin(); !got.Equal(want) {
		t.Errorf("after a handover, a login at %v, want %v", got, want)
	}
	must(t, h.Stop(t.Context()))
	if got := h.LastLogin(); !got.IsZero() {
		t.Errorf("a login at %v without Java", got)
	}
	h.running()
	if got := h.LastLogin(); !got.IsZero() {
		t.Errorf("a login at %v in a Java where nobody has logged in", got)
	}
}
