// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/Canario0/minecraft-server/internal/complete"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// fakeReports says how the report generator of the fake game behaves: fail, hang,
// or "" for well.
func (m *machine) fakeReports(mode string) {
	m.t.Helper()
	m.fakeEnv += "FAKE_REPORTS=" + mode + "\n"
	if _, err := os.Stat(m.p.ServerDir); err == nil {
		m.writeFake()
	}
}

// reportCall is a run of the report generator.
type reportCall struct {
	pid  int
	dir  string
	args []string
}

func (m *machine) reportCalls() []reportCall {
	m.t.Helper()
	data, err := os.ReadFile(filepath.Join(m.p.ServerDir, "reports-calls.txt"))
	if os.IsNotExist(err) {
		return nil
	}
	must(m.t, err)
	var calls []reportCall
	for line := range strings.Lines(string(data)) {
		f := strings.Fields(line)
		pid, err := strconv.Atoi(f[0])
		must(m.t, err)
		calls = append(calls, reportCall{pid, f[1], f[2:]})
	}
	return calls
}

func (m *machine) completionWork() string {
	return filepath.Join(m.p.StateDir, "completion", ".reports")
}

// knowCommands saves commands for the installed Minecraft, as if they had been learnt.
func (m *machine) knowCommands() {
	m.t.Helper()
	man, err := instance.ReadManifest(m.p.ServerDir)
	must(m.t, err)
	data, err := json.Marshal(complete.Data{Format: complete.Format, Game: man.GameVersion, Root: &complete.Node{}})
	must(m.t, err)
	dir := filepath.Dir(m.completionWork())
	must(m.t, os.MkdirAll(dir, 0o750))
	must(m.t, os.WriteFile(filepath.Join(dir, man.GameVersion+".json"), data, 0o640))
}

// nothingLeft checks that no generator runs and that none left anything.
func (m *machine) nothingLeft() {
	m.t.Helper()
	for _, c := range m.reportCalls() {
		eventually(m.t, "the generator ends", func() bool { return syscall.Kill(c.pid, 0) != nil })
	}
	if left, err := os.ReadDir(m.completionWork()); err == nil && len(left) != 0 || err != nil && !os.IsNotExist(err) {
		m.t.Errorf("left: %v %v", left, err)
	}
}

func TestCompletionAfterFirstDone(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	cache := filepath.Join(m.p.StateDir, "completion", "26.3.json")
	eventually(t, "the cache", func() bool { _, err := os.Stat(cache); return err == nil })
	data, err := r.Completion(t.Context())
	if err != nil || data == nil || data.Game != "26.3" {
		t.Fatalf("got %+v, %v", data, err)
	}
	if r := data.Complete("whitelist a", nil); r.Start != 10 || !slices.Equal(r.Candidates.Window(0, r.Candidates.Len()), []string{"add"}) {
		t.Errorf("whitelist: %+v", r)
	}
	calls := m.reportCalls()
	if len(calls) != 1 {
		t.Fatalf("calls %+v", calls)
	}
	m.nothingLeft()
	mf, err := instance.ReadManifest(m.p.ServerDir)
	must(t, err)
	c := calls[0]
	want := []string{"-Xmx512M", "-XX:+UseSerialGC", "-XX:TieredStopAtLevel=1", "-DbundlerMainClass=net.minecraft.data.Main", "-jar", instance.GameJar(m.p.ServerDir, mf), "--reports", "--output", filepath.Join(c.dir, "out")}
	if !slices.Equal(c.args, want) || filepath.Dir(c.dir) != m.completionWork() {
		t.Errorf("ran in %s with %q", c.dir, c.args)
	}
	if info, err := os.Stat(cache); err != nil || info.Mode().Perm()&0o007 != 0 {
		t.Errorf("cache %v %v", info, err)
	}
	r.shutdown()

	// Once for each version.
	r = m.boot()
	r.until("running")
	waitForHook(t, r.d)
	if data, err := r.Completion(t.Context()); err != nil || data == nil || data.Game != "26.3" {
		t.Errorf("after a restart: %+v, %v", data, err)
	}
	if n := len(m.reportCalls()); n != 1 {
		t.Errorf("generated again: %d", n)
	}
}

func waitForHook(t *testing.T, d *daemon) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	must(t, d.sup.WaitForHook(ctx))
}

func TestCompletionWithoutServer(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.boot()
	if data, err := r.Completion(t.Context()); data != nil || err != nil {
		t.Errorf("got %+v, %v", data, err)
	}
	if d := r.d.Completion(); d != nil {
		t.Errorf("the service has %+v", d)
	}
}

func TestCompletionFailureIsQuiet(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.fakeReports("fail")
	m.install()
	r := m.boot()
	r.until("running")
	failed := func() int { return strings.Count(m.logged(), "cannot learn the commands of Minecraft 26.3") }
	eventually(t, "it says it in its log", func() bool { return failed() > 0 })
	m.nothingLeft()
	st := r.status()
	if st.Phase != "running" || len(st.Warnings) != 0 {
		t.Errorf("status %+v", st)
	}
	if data, err := r.Completion(t.Context()); data != nil || err != nil {
		t.Errorf("got %+v, %v", data, err)
	}
	if n := failed(); n != 1 || !strings.Contains(m.logged(), "Unable to access jarfile") {
		t.Errorf("%d lines in\n%s", n, m.logged())
	}
	if _, err := os.Stat(filepath.Join(m.p.StateDir, "completion", "26.3.json")); !os.IsNotExist(err) {
		t.Errorf("cache: %v", err)
	}
}

// With too little memory free it does not run the generator, says so once, and tries
// again at the next start.
func TestCompletionWaitsForMemory(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.freeMemory = func() (uint64, bool) { return 300 << 20, true }
	m.install()
	r := m.boot()
	r.until("running")
	waitForHook(t, r.d)
	waiting := func() int { return strings.Count(m.logged(), "not learning the commands of Minecraft 26.3 now") }
	if n := waiting(); n != 1 || !strings.Contains(m.logged(), "300 MiB") {
		t.Errorf("%d lines in\n%s", n, m.logged())
	}
	if n := len(m.reportCalls()); n != 0 {
		t.Errorf("generated: %d", n)
	}
	if data, err := r.Completion(t.Context()); data != nil || err != nil {
		t.Errorf("got %+v, %v", data, err)
	}
	r.shutdown()

	m.o.freeMemory = func() (uint64, bool) { return 4 << 30, true }
	r = m.boot()
	r.until("running")
	cache := filepath.Join(m.p.StateDir, "completion", "26.3.json")
	eventually(t, "the cache", func() bool { _, err := os.Stat(cache); return err == nil })
	if len(m.reportCalls()) != 1 || waiting() != 1 {
		t.Errorf("calls %d, lines %d", len(m.reportCalls()), waiting())
	}
	m.nothingLeft()
}

// A cache that cannot be read, or that an older mcsctl kept, is said once, removed,
// and learnt again.
func TestBrokenCacheIsLearntAgain(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	cache := filepath.Join(m.p.StateDir, "completion", "26.3.json")
	eventually(t, "the cache", func() bool { _, err := os.Stat(cache); return err == nil })
	r.shutdown()

	for i, spoil := range []func(){
		func() { must(t, os.WriteFile(cache, []byte(`{"game":"26.3","root":`), 0o640)) },
		func() { must(t, os.Chmod(cache, 0)) },
		func() {
			must(t, os.WriteFile(cache, []byte(`{"game":"26.3","root":{"n":"","c":[{"n":"list","l":true}]},"registries":{}}`), 0o640))
		},
		func() { must(t, os.Remove(cache)); must(t, syscall.Mkfifo(cache, 0o640)) },
	} {
		spoil()
		before := strings.Count(m.logged(), "cannot read the commands of Minecraft 26.3")
		r = m.boot()
		r.until("running")
		waitForHook(t, r.d)
		for range 5 {
			r.Completion(t.Context())
		}
		eventually(t, "the commands again", func() bool {
			data, err := r.Completion(t.Context())
			return err == nil && data != nil && data.Game == "26.3"
		})
		if n := strings.Count(m.logged(), "cannot read the commands of Minecraft 26.3") - before; n != 1 {
			t.Errorf("%d: %d lines in\n%s", i, n, m.logged())
		}
		if calls := len(m.reportCalls()); calls != i+2 {
			t.Errorf("%d: %d calls", i, calls)
		}
		if _, err := readCompletion(cache); err != nil {
			t.Errorf("%d: cache %v", i, err)
		}
		m.nothingLeft()
		r.shutdown()
	}

	// If it cannot be removed either, that is said once too.
	must(t, os.WriteFile(cache, []byte("{"), 0o640))
	must(t, os.Chmod(filepath.Dir(cache), 0o500))
	t.Cleanup(func() { os.Chmod(filepath.Dir(cache), 0o750) })
	before := strings.Count(m.logged(), "cannot read the commands of Minecraft 26.3")
	r = m.boot()
	r.until("running")
	waitForHook(t, r.d)
	for range 5 {
		if data, err := r.Completion(t.Context()); data != nil || err != nil {
			t.Errorf("got %+v, %v", data, err)
		}
	}
	if n, removing := strings.Count(m.logged(), "cannot read the commands of Minecraft 26.3")-before, strings.Count(m.logged(), "cannot remove "+cache); n != 1 || removing != 1 {
		t.Errorf("%d and %d lines in\n%s", n, removing, m.logged())
	}
	r.shutdown()
	must(t, os.Chmod(filepath.Dir(cache), 0o750))
}

// What a service that ended in the middle left is removed, and a service that shuts
// down in the middle leaves nothing.
func TestCompletionLeavesNothing(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.fakeReports("hang")
	m.install()
	old := filepath.Join(m.completionWork(), "reports-1", "libraries")
	must(t, os.MkdirAll(old, 0o755))
	r := m.boot()
	if _, err := os.Stat(filepath.Dir(old)); !os.IsNotExist(err) {
		t.Errorf("left from before: %v", err)
	}
	r.until("running")
	eventually(t, "the generator starts", func() bool { return len(m.reportCalls()) == 1 })
	r.shutdown()
	m.nothingLeft()
	if strings.Contains(m.logged(), "cannot learn") {
		t.Errorf("log:\n%s", m.logged())
	}
}

// A new mcsctl that takes over in the middle ends the generator of the old one and
// runs its own.
func TestCompletionDuringAReload(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.fakeReports("hang")
	s := m.serveRunning()
	eventually(t, "the generator starts", func() bool { return len(m.reportCalls()) == 1 })
	first := m.reportCalls()[0]
	s.install(program(newVersion))
	s.reload()
	eventually(t, "the old generator ends", func() bool { return syscall.Kill(first.pid, 0) != nil })
	eventually(t, "the new one starts", func() bool { return len(m.reportCalls()) == 2 })
	if _, err := os.Stat(first.dir); !os.IsNotExist(err) {
		t.Errorf("the old one left %s: %v", first.dir, err)
	}
	s.stopAndCheck()
	m.nothingLeft()
}
