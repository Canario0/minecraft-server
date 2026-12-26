// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/handoff"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

const (
	oldVersion = "1.0.0"
	newVersion = "2.0.0"
)

// program is where TestMain leaves each version of mcsctl, and late.
func program(name string) string { return filepath.Join(javaHome, "mcsctl-"+name) }

// service is a real mcsctl serve.
type service struct {
	*api.Client
	m      *machine
	bin    string // where it is installed
	cmd    *exec.Cmd
	exited chan struct{} // closed when it ends
	// begun and goOn are LATE_BEGUN and LATE_GO of program late and of the scripts.
	begun, goOn string
}

func (s *service) Kill(ctx context.Context, o api.KillOptions) error {
	_, err := s.Client.Kill(ctx, o)
	return err
}

// installed puts a file in the place of mcsctl, like a package does.
func (s *service) install(file string) {
	s.m.t.Helper()
	data, err := os.ReadFile(file)
	must(s.m.t, err)
	s.write(string(data), 0o755)
}

func (s *service) write(content string, mode os.FileMode) {
	s.m.t.Helper()
	// No process starts while it is open to write: one that got a copy would hold it
	// until its exec, and Linux would not run the program then (text file busy).
	syscall.ForkLock.Lock()
	err := os.WriteFile(s.bin+".new", []byte(content), mode)
	syscall.ForkLock.Unlock()
	must(s.m.t, err)
	must(s.m.t, os.Rename(s.bin+".new", s.bin))
}

// script installs a shell script. $check is whether it is being checked.
func (s *service) script(body string) {
	s.write("#!/bin/sh\n[ \"$2\" = --check ] && check=yes\n"+body+"\n", 0o755)
}

// serve starts the old version.
func (m *machine) serve() *service {
	t := m.t
	t.Helper()
	testutil.NotAsRoot(t)
	root := filepath.Dir(m.p.StateDir)
	s := &service{Client: api.Dial(m.p.Socket), m: m, bin: filepath.Join(root, "mcsctl"), exited: make(chan struct{}),
		begun: filepath.Join(root, "begun"), goOn: filepath.Join(root, "go")}
	env := os.Environ() // the variables of the test, like NOTIFY_SOCKET, and then its own
	for k, v := range map[string]string{
		"MCSCTL_SERVER_DIR": m.p.ServerDir, "MCSCTL_CONFIG": m.p.Config, "MCSCTL_STATE_DIR": m.p.StateDir, "MCSCTL_SOCKET": m.p.Socket,
		"LC_ALL": "C", "SYSTEMD_EXEC_PID": "",
		"LATE_BEGUN": s.begun, "LATE_GO": s.goOn, "LATE_REAL": program(newVersion),
	} {
		env = append(env, k+"="+v)
	}
	s.install(program(oldVersion))
	s.cmd = exec.Command(s.bin, "serve")
	s.cmd.Env = env
	s.cmd.Stderr = m.o.stderr
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	must(t, s.cmd.Start())
	group := -s.cmd.Process.Pid
	testutil.Guard(t, group, root)
	go func() { s.cmd.Wait(); close(s.exited) }()
	t.Cleanup(func() {
		syscall.Kill(group, syscall.SIGKILL) // it has no effect if all went well
		<-s.exited
		eventually(t, "all the processes end", func() bool { return syscall.Kill(group, 0) != nil })
		if _, err := os.Stat(filepath.Join(m.p.ServerDir, "two-servers.txt")); err == nil {
			t.Error("there were two servers at once")
		}
		if t.Failed() {
			t.Logf("log:\n%s", m.logged())
		}
	})
	eventually(t, "it answers", func() bool { _, err := s.Status(t.Context()); return err == nil })
	return s
}

// running installs a server and waits until it runs.
func (m *machine) serveRunning() *service {
	m.t.Helper()
	if _, err := os.Stat(m.p.ServerDir); err != nil {
		m.install()
	}
	runs := func() int { return strings.Count(m.logged(), "minecraft: running, PID ") }
	before := runs()
	s := m.serve()
	s.until("running")
	// The status says it first: the line in the log comes from OnChange, which nothing
	// waits for. java reads the PID from there.
	eventually(m.t, "the log says that it runs", func() bool { return runs() > before })
	return s
}

func (s *service) status() api.Status {
	s.m.t.Helper()
	st, err := s.Status(s.m.t.Context())
	must(s.m.t, err)
	return st
}

func (s *service) until(phase string) api.Status {
	s.m.t.Helper()
	var st api.Status
	eventually(s.m.t, phase, func() bool { st = s.status(); return st.Phase == phase })
	return st
}

func (s *service) signal(sig syscall.Signal) {
	s.m.t.Helper()
	must(s.m.t, s.cmd.Process.Signal(sig))
}

// java returns the PID of Minecraft, from the last line of the log that has one.
func (s *service) java() int {
	s.m.t.Helper()
	log := s.m.logged()
	i := strings.LastIndex(log, ", PID ")
	if i < 0 {
		s.m.t.Fatal("no PID in the log")
	}
	digits, _, _ := strings.Cut(log[i+len(", PID "):], "\n")
	pid, err := strconv.Atoi(strings.TrimRight(digits, ":"))
	must(s.m.t, err)
	return pid
}

// takeovers is how many times a service has gone on from another.
func (s *service) takeovers() int { return strings.Count(s.m.logged(), " goes on from ") }

// reload asks for a handoff and waits until it is done.
func (s *service) reload() {
	s.m.t.Helper()
	n := s.takeovers()
	s.signal(syscall.SIGHUP)
	eventually(s.m.t, "another mcsctl takes over", func() bool { return s.takeovers() > n })
}

// refused asks for a handoff that must fail, and returns the warnings.
func (s *service) refused() []i18n.Message {
	s.m.t.Helper()
	n := strings.Count(s.m.logged(), "mcsctl 1.0.0 goes on: ")
	s.signal(syscall.SIGHUP)
	eventually(s.m.t, "the old one goes on", func() bool { return strings.Count(s.m.logged(), "mcsctl 1.0.0 goes on: ") > n })
	st := s.status()
	if st.Version != oldVersion {
		s.m.t.Errorf("version %s", st.Version)
	}
	return st.Warnings
}

// answers checks that commands reach Minecraft and come back.
func (s *service) answers() {
	s.m.t.Helper()
	lines, err := s.Command(s.m.t.Context(), "list")
	if err != nil || !strings.Contains(strings.Join(lines, "\n"), "players online") {
		s.m.t.Errorf("list: %q %v", lines, err)
	}
}

// stopAndCheck ends the service as systemd does, but only with a signal to the
// service, and checks that the world was saved.
func (s *service) stopAndCheck() {
	s.m.t.Helper()
	s.signal(syscall.SIGTERM)
	s.ended()
	if code := s.cmd.ProcessState.ExitCode(); code != 0 {
		s.m.t.Errorf("exit status %d", code)
	}
	s.saved()
}

func (s *service) ended() {
	s.m.t.Helper()
	select {
	case <-s.exited:
	case <-time.After(patience):
		testutil.Stuck(s.m.t, "the service", s.cmd.Process.Pid)
	}
}

// saved checks that Minecraft got a SIGTERM and that it was not taken for a crash.
func (s *service) saved() {
	s.m.t.Helper()
	eventually(s.m.t, "the world is saved", func() bool { _, err := os.Stat(filepath.Join(s.m.p.ServerDir, "saved.txt")); return err == nil })
	if st := s.m.state().Get(); len(st.Crashes) != 0 || st.StoppedOnPurpose {
		s.m.t.Errorf("state %+v", st)
	}
}

// stops is how many times Minecraft has said that it stops, in all its logs.
func (m *machine) stops() int {
	n := 0
	must(m.t, logs.Search(m.t.Context(), m.p.ServerDir, logs.Query{Text: "Stopping server"}, func(logs.Line) error { n++; return nil }))
	return n
}

// refusesAnother checks that a second service does not start.
func (s *service) refusesAnother() {
	s.m.t.Helper()
	ctx, cancel := context.WithTimeout(s.m.t.Context(), 30*time.Second) // which it should not take
	defer cancel()
	cmd := exec.CommandContext(ctx, program(oldVersion), "serve")
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) } // if it did start
	cmd.Env = s.cmd.Env                                                      // the same places
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "already running") {
		s.m.t.Errorf("another service: %v %s", err, out)
	}
}

// inLate gets to the moment when nobody is in charge. go on ends it.
func (s *service) inLate() (goOn func()) {
	s.m.t.Helper()
	os.Remove(s.begun)
	os.Remove(s.goOn)
	s.install(program("late"))
	// A handoff that was already under way takes this request as its own, and goes to
	// the program it had chosen: then it is asked again. Late ignores it.
	begun := func() bool { _, err := os.Stat(s.begun); return err == nil }
	for !begun() {
		n := s.takeovers()
		s.signal(syscall.SIGHUP)
		eventually(s.m.t, "the new program starts", func() bool { return begun() || s.takeovers() > n })
	}
	return func() { s.m.t.Helper(); must(s.m.t, os.WriteFile(s.goOn, nil, 0o644)) }
}

// In series: NOTIFY_SOCKET is in the environment of the process.
func TestReloadKeepsMinecraft(t *testing.T) {
	m := newMachine(t)
	g := newGame(t, m, "Ana")
	m.writeConfig("[server]\nmemory = \"1G\"\n")
	notified := filepath.Join(filepath.Dir(m.p.StateDir), "n")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: notified, Net: "unixgram"})
	must(t, err)
	defer l.Close()
	t.Setenv("NOTIFY_SOCKET", notified)
	s := m.serveRunning()
	before, java := s.status(), s.java()

	// What is for the next start of Minecraft must not change what is said of this one.
	m.writeConfig("[server]\nmemory = \"3G\"\n")
	m.gameAt("127.0.0.1:1")
	s.install(program(newVersion))
	s.reload()

	after := s.status()
	if after.Version != newVersion || before.Version != oldVersion {
		t.Errorf("version %s, it was %s", after.Version, before.Version)
	}
	if after.Phase != "running" || !after.Since.Equal(before.Since) || !after.Started.Equal(before.Started) || after.MaxHeapBytes != 1<<30 || len(after.Warnings) != 0 {
		t.Errorf("%+v\nit was\n%+v", after, before)
	}
	if s.java() != java || !strings.Contains(m.logged(), fmt.Sprintf("goes on from 1.0.0; minecraft: running, PID %d\n", java)) {
		t.Error("Minecraft has another PID")
	}
	// The guard is gone once the new one takes care of Minecraft, and the log says so.
	if guard := regexp.MustCompile(`the guard of the change has ended \(PID (\d+)\)\n`).FindStringSubmatch(m.logged()); guard == nil {
		t.Errorf("the log does not say that the guard ended:\n%s", m.logged())
	} else if pid, _ := strconv.Atoi(guard[1]); syscall.Kill(pid, 0) != syscall.ESRCH {
		t.Errorf("the guard %d is still there", pid)
	}
	s.answers()
	if st, err := s.StatusWithPlayers(t.Context()); err != nil || st.Players == nil || !slices.Equal(st.Players.Names, []string{"Ana"}) {
		t.Errorf("players %+v %v", st.Players, err)
	}
	g.wantLists(2)
	if n := m.stops(); n != 0 {
		t.Errorf("Minecraft was told to stop %d times", n)
	}
	s.stopAndCheck()
	var got []string
	for range 3 {
		b := make([]byte, 100)
		l.SetReadDeadline(time.Now().Add(patience))
		n, err := l.Read(b)
		must(t, err)
		got = append(got, strings.SplitN(string(b[:n]), "\n", 2)[0])
	}
	if !slices.Equal(got, []string{"READY=1", "READY=1", "STOPPING=1"}) {
		t.Errorf("systemd was told %q", got)
	}
}

// followAll follows the log from the start, as the commands do, until a line has text.
func (s *service) followAll(text string) (got []string, interruptions int) {
	return s.followEach(text, func() {}, func() {})
}

// followEach is followAll that calls first after the first line, and interrupted after
// each interruption. It gives up when no line has come for a while, however many come.
func (s *service) followEach(text string, first, interrupted func()) (got []string, interruptions int) {
	s.m.t.Helper()
	var at logs.Cursor
	for still := time.Now().Add(2 * patience); time.Now().Before(still); time.Sleep(time.Millisecond) {
		err := s.Follow(s.m.t.Context(), at, func(l logs.Line) error {
			if got == nil {
				first()
			}
			at = l.At
			got = append(got, l.Text)
			still = time.Now().Add(2 * patience)
			if strings.Contains(l.Text, text) {
				return io.EOF
			}
			return nil
		})
		switch err {
		case io.EOF:
			return got, interruptions
		case api.ErrInterrupted, api.ErrNoDaemon:
			interruptions++
			interrupted()
		default:
			s.m.t.Fatalf("after %d lines: %v", len(got), err)
		}
	}
	s.m.t.Fatalf("no %q in %d lines", text, len(got))
	return
}

// The flood goes on until the follower has seen a handoff, however fast this machine is,
// and every line arrives once and in order.
func TestReloadUnderLoad(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.fake("flood-until-told", "")
	s := m.serveRunning()
	following := make(chan struct{})
	followed := make(chan struct{})
	var got []string
	var interruptions int
	// Told at once: the more it floods, the longer the follower takes to get to the end.
	tell := func() {
		if err := os.WriteFile(filepath.Join(m.p.ServerDir, "flood.stop"), nil, 0o644); err != nil {
			t.Error(err)
		}
	}
	go func() {
		defer close(followed)
		got, interruptions = s.followEach("the flood ends", func() { close(following) }, tell)
	}()
	s.install(program(newVersion))
	<-following
	for done := false; !done; {
		s.reload()
		select {
		case <-followed:
			done = true
		default:
		}
	}
	i := slices.IndexFunc(got, func(l string) bool { return strings.HasSuffix(l, ": flood 1") })
	var n int
	if i < 0 || len(got) == 0 {
		t.Fatalf("%d lines, the flood begins at %d", len(got), i)
	}
	if _, err := fmt.Sscanf(got[len(got)-1], "[00:00:00] [Server thread/INFO]: the flood ends after %d lines", &n); err != nil || len(got)-i-1 != n || n < 100_000 {
		t.Fatalf("%d lines from %d, %v: %q", len(got), i, err, got[len(got)-1])
	}
	for n, l := range got[i : len(got)-1] {
		if l != fmt.Sprintf("[00:00:00] [Server thread/INFO]: flood %d", n+1) {
			t.Fatalf("line %d is %q", n+1, l)
		}
	}
	t.Logf("%d lines, %d handoffs, %d interruptions", n, s.takeovers(), interruptions)
	if interruptions == 0 {
		t.Error("no handoff came while following")
	}
	s.answers()
}

// When the new version cannot go on from the handover, the person is told why in their
// words, with the version, and only the log gets the details.
func TestReloadThatCannotReadTheHandover(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	s := m.serveRunning()
	s.script(`[ "$check" ] && { MCSCTL_HANDOFF_CHECK=$(echo "$MCSCTL_HANDOFF_CHECK" | sed 's/"format":1/"format":99/'); export MCSCTL_HANDOFF_CHECK; }; exec "$LATE_REAL" "$@"`)
	warnings := s.refused()
	var said []string
	for _, w := range warnings {
		said = append(said, i18n.New("en").M(w))
	}
	text := strings.Join(said, "\n")
	if !strings.Contains(text, "mcsctl "+oldVersion+", which passes on") || strings.Contains(text, "format 99") || strings.Contains(text, "details") {
		t.Errorf("the person is told %q", text)
	}
	if !strings.Contains(m.logged(), "format 99") {
		t.Errorf("the log does not say why: %s", m.logged())
	}
}

// A check can say only so much. However long the details are, the person still gets the
// reason whole, which comes after them.
func TestReloadWithLongDetailsSaysWhy(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	s := m.serveRunning()
	long := strings.Repeat("x", 3000)
	s.script(`[ "$check" ] && { MCSCTL_HANDOFF_CHECK=$(echo "$MCSCTL_HANDOFF_CHECK" | sed 's/"phase":"running"/"phase":"` + long + `"/'); export MCSCTL_HANDOFF_CHECK; }; exec "$LATE_REAL" "$@"`)
	var said []string
	for _, w := range s.refused() {
		said = append(said, i18n.New("en").M(w))
	}
	text := strings.Join(said, "\n")
	if !strings.Contains(text, "this version cannot go on from mcsctl "+oldVersion+": what it passes on is not complete") || strings.Contains(text, "xxx") {
		t.Errorf("the person is told %q", text)
	}
	if !strings.Contains(m.logged(), "xxxxxxxx") {
		t.Errorf("the log does not say why: %s", m.logged())
	}
}

func TestReloadBrokenBinary(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	s := m.serveRunning()
	java := s.java()
	for name, tt := range map[string]struct {
		install func()
		keys    []string
		want    string // in the arguments
	}{
		"fails":        {func() { s.script("echo 'it is broken' >&2; exit 3") }, []string{"daemon.reload_exit", "daemon.reload_said"}, "3 it is broken"},
		"says nothing": {func() { s.script("exit 0") }, []string{"daemon.reload_refused"}, ""},
		// yes, because a loop of the shell can take longer than the check may on a slow machine.
		"says nonsense":  {func() { s.script("yes nonsense | head -c 10000000; exit 0") }, []string{"daemon.reload_refused", "daemon.reload_said"}, "nonsense"},
		"hangs":          {func() { s.script(`while [ -e "$0" ]; do sleep 0.1; done`) }, []string{"daemon.reload_no_answer"}, "10s"},
		"not executable": {func() { s.write("#!/bin/sh\nexit 0\n", 0o644) }, []string{"daemon.reload_not_allowed"}, s.bin},
		"another kind of machine": {func() {
			s.write("\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\x16\x00"+strings.Repeat("\x00", 100), 0o755)
		}, []string{"daemon.reload_other_machine"}, s.bin},
		"missing": {func() { must(t, os.Remove(s.bin)) }, []string{"daemon.reload_missing"}, s.bin},
		"cannot read the settings": {func() {
			// Not those of the service, which would warn of them too once it follows its file.
			broken := filepath.Join(filepath.Dir(s.bin), "broken.toml")
			must(t, os.WriteFile(broken, []byte("[server]\nmemory = 7\n"), 0o644))
			s.script("export MCSCTL_CONFIG='" + broken + "'; exec \"$LATE_REAL\" \"$@\"")
		}, []string{"daemon.reload_exit", "daemon.reload_said"}, "server.memory"},
	} {
		tt.install()
		begin := time.Now()
		warnings := s.refused()
		var keys, args []string
		for _, w := range warnings {
			keys = append(keys, w.Key)
			args = append(args, w.Args...)
		}
		if want := append([]string{"daemon.not_replaced"}, tt.keys...); !slices.Equal(keys, want) || !strings.Contains(strings.Join(args, " "), tt.want) {
			t.Errorf("%s: warnings %+v", name, warnings)
		}
		// What mcsctl says itself is translated; only what the other program said is not.
		es := i18n.New("es")
		for _, w := range warnings {
			if w.Key == "daemon.reload_said" {
				continue
			}
			if text := es.M(w); text == i18n.New("en").M(w) || strings.Contains(strings.Join(w.Args, "|"), " ") {
				t.Errorf("%s: %q", name, text)
			}
		}
		if took := time.Since(begin); took > 15*time.Second {
			t.Errorf("%s: it took %v", name, took)
		}
		if st := s.status(); st.Phase != "running" || s.java() != java {
			t.Errorf("%s: %+v", name, st)
		}
		s.answers()
	}
	s.install(program(newVersion))
	s.reload()
	if st := s.status(); st.Version != newVersion || len(st.Warnings) != 0 {
		t.Errorf("after a good one: %+v", st)
	}
	s.answers()
	s.stopAndCheck()
}

func TestReloadExecFails(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.serveRunning()
	java := s.java()
	following := make(chan []string, 1)
	go func() { got, _ := s.followAll("the end"); following <- got }()
	for range 3 {
		s.script(`rm "$0"; echo "mcsctl: handoff accepted"`)
		if w := s.refused(); len(w) != 2 || w[1].Key != "daemon.reload_missing" || w[1].Args[0] != s.bin {
			t.Errorf("warnings %+v", w)
		}
		s.answers()
	}
	if st := s.status(); st.Phase != "running" || s.java() != java {
		t.Errorf("%+v", st)
	}
	_, err := s.Command(t.Context(), "log the end")
	must(t, err)
	if got := <-following; strings.Count(strings.Join(got, "\n"), "players online") != 3 {
		t.Errorf("a follower got %q", got)
	}
	// A crash is still noticed, and commands are not mixed.
	s.Command(t.Context(), "crash")
	eventually(t, "a restart", func() bool { return s.java() != java && s.status().Phase == "running" })
	must(t, s.Stop(t.Context(), api.StopOptions{}))
	if st := m.state().Get(); len(st.Crashes) != 1 || !st.StoppedOnPurpose {
		t.Errorf("%+v", st)
	}
	must(t, s.Start(t.Context()))
	s.stopAndCheck2(1)
}

// stopAndCheck2 is stopAndCheck after some crashes.
func (s *service) stopAndCheck2(crashes int) {
	s.m.t.Helper()
	s.signal(syscall.SIGTERM)
	s.ended()
	if _, err := os.Stat(filepath.Join(s.m.p.ServerDir, "saved.txt")); err != nil || len(s.m.state().Get().Crashes) != crashes {
		s.m.t.Errorf("%v, state %+v", err, s.m.state().Get())
	}
}

func TestReloadWhileStarting(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.fake("slow", "0s")
	hold := filepath.Join(m.p.ServerDir, "hold.start")
	must(t, os.WriteFile(hold, nil, 0o644))
	s := m.serve()
	s.until("starting") // the service answers a moment before
	s.install(program(newVersion))
	s.signal(syscall.SIGHUP)
	eventually(t, "it waits", func() bool { return strings.Contains(m.logged(), "waiting for what is in progress") })
	for range 5 {
		if st := s.status(); st.Phase != "starting" || st.Version != oldVersion {
			t.Errorf("%s in %s", st.Version, st.Phase)
		}
		time.Sleep(20 * time.Millisecond)
	}
	must(t, os.Remove(hold))
	eventually(t, "the new version", func() bool { return s.status().Version == newVersion })
	if st := s.status(); st.Phase != "running" || m.stops() != 0 {
		t.Errorf("%+v", st)
	}
	s.answers()

	// And one that fails.
	t.Run("failed", func(t *testing.T) {
		m := newMachine(t)
		m.install()
		m.fake("eula", "")
		s := m.serve()
		s.install(program(newVersion))
		s.reload()
		if st := s.status(); st.Phase != "failed" || st.Reason.Key != "supervisor.eula" || st.Version != newVersion {
			t.Errorf("%+v", st)
		}
	})
}

func TestReloadThenCrash(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.serveRunning()
	s.install(program(newVersion))
	s.reload()
	first := s.java()
	s.Command(t.Context(), "crash")
	eventually(t, "a restart", func() bool { return s.java() != first && s.status().Phase == "running" })
	if st := m.state().Get(); len(st.Crashes) != 1 || st.StoppedOnPurpose {
		t.Errorf("%+v", st)
	}
	s.answers()
	// That Java began after a handoff.
	if data, err := os.ReadFile(filepath.Join(m.p.ServerDir, "inherited.txt")); err != nil || len(data) > 0 {
		t.Errorf("it inherited %q %v", data, err)
	}
	if status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", s.java())); err == nil {
		for line := range strings.Lines(string(status)) {
			name, value, _ := strings.Cut(strings.TrimSpace(line), ":\t")
			set, _ := strconv.ParseUint(value, 16, 64)
			if bad := uint64(1<<(syscall.SIGTERM-1) | 1<<(syscall.SIGINT-1) | 1<<(syscall.SIGHUP-1)); (name == "SigBlk" || name == "SigIgn") && set&bad != 0 {
				t.Errorf("it began with %s", line)
			}
		}
	} else if runtime.GOOS == "linux" {
		t.Error(err)
	}
	s.reload()
	s.answers()
	s.stopAndCheck2(1)
}

func TestReloadKeepsJVMErrors(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.serveRunning()
	s.install(program(newVersion))
	s.reload()
	must(t, func() error { _, err := s.Command(t.Context(), "stderr something from the JVM"); return err }())
	eventually(t, "the error", func() bool { return strings.Contains(m.logged(), "\nsomething from the JVM\n") })
}

// files returns the open files of a process.
func files(t *testing.T, pid int) string {
	t.Helper()
	if runtime.GOOS == "linux" {
		entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
		must(t, err)
		return fmt.Sprint(len(entries))
	}
	out, err := exec.Command("lsof", "-a", "-d", "0-1000", "-F", "f", "-p", strconv.Itoa(pid)).Output()
	must(t, err)
	return fmt.Sprint(bytes.Count(out, []byte("\nf")))
}

func TestReloadTwentyTimes(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	// The program that learns the commands has a pipe to this service while it runs, and
	// whether it runs depends on the memory of this machine: they are known already.
	m.install()
	m.knowCommands()
	s := m.serveRunning()
	java := s.java()
	count := func() string {
		last := ""
		eventually(t, "nothing is being opened", func() bool {
			time.Sleep(50 * time.Millisecond)
			now := files(t, s.cmd.Process.Pid)
			same := now == last
			last = now
			return same
		})
		return last
	}
	first, firstJava := "", files(t, java)
	for i := range 20 {
		v := []string{newVersion, oldVersion}[i%2]
		s.install(program(v))
		s.reload()
		if st := s.status(); st.Version != v || st.Phase != "running" {
			t.Fatalf("%d: %+v", i, st)
		}
		if i == 0 {
			first = count()
		}
	}
	// A file that is left open by every reload never goes, while those of a request
	// that has just been answered do.
	last := ""
	for end := time.Now().Add(patience); last != first && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		last = files(t, s.cmd.Process.Pid)
	}
	if last != first {
		t.Errorf("%s open files, after the first one %s", last, first)
	}
	if strings.Contains(m.logged(), "the commands of Minecraft") {
		t.Error("it tried to learn the commands, which were known")
	}
	if now := files(t, java); now != firstJava || s.java() != java {
		t.Errorf("Minecraft has %s open files, it had %s", now, firstJava)
	}
	s.answers()
	if entries, err := os.ReadDir(m.p.StateDir); err != nil || slices.ContainsFunc(entries, func(e os.DirEntry) bool { return strings.Contains(e.Name(), ".tmp-") }) {
		t.Errorf("%v %v", entries, err)
	}
	// No child is left, like the guards.
	out, _ := exec.Command("ps", "-A", "-o", "ppid=").Output()
	children := 0
	for line := range strings.Lines(string(out)) {
		if strings.TrimSpace(line) == strconv.Itoa(s.cmd.Process.Pid) {
			children++
		}
	}
	if len(out) > 0 && children != 1 {
		t.Errorf("%d children", children)
	}
	s.stopAndCheck()
}

func TestReloadManyRequests(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.serveRunning()
	java := s.java()
	s.install(program(newVersion))
	for range 300 {
		s.signal(syscall.SIGHUP)
		time.Sleep(time.Duration(rand.IntN(5)) * time.Millisecond)
	}
	s.reload()
	if st := s.status(); st.Version != newVersion || st.Phase != "running" || len(st.Warnings) != 0 || s.java() != java {
		t.Errorf("%+v", st)
	}
	s.answers()
	goOn := s.inLate()
	for range 5 {
		s.signal(syscall.SIGHUP)
	}
	goOn()
	s.answers() // it waits until somebody answers
	s.stopAndCheck()
}

// Whenever the order to exit comes, the world is saved and it is not a crash.
func TestExitDuringAReload(t *testing.T) {
	t.Parallel()
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		for _, whole := range []bool{false, true} { // systemd tells Minecraft too
			if whole && sig == syscall.SIGINT {
				continue // the fake server does not save with it
			}
			tell := func(s *service) {
				if whole {
					syscall.Kill(-s.cmd.Process.Pid, sig)
				} else {
					s.signal(sig)
				}
			}
			t.Run(fmt.Sprintf("nobody is in charge/%v/%v", sig, whole), func(t *testing.T) {
				t.Parallel()
				s := newMachine(t).serveRunning()
				s.inLate()
				tell(s)
				s.ended()
				s.saved()
			})
			t.Run(fmt.Sprintf("in the check/%v/%v", sig, whole), func(t *testing.T) {
				t.Parallel()
				s := newMachine(t).serveRunning()
				s.script(`touch "$LATE_BEGUN"; while [ -e "$0" ]; do sleep 0.1; done`)
				s.signal(syscall.SIGHUP)
				eventually(t, "the check", func() bool { _, err := os.Stat(s.begun); return err == nil })
				begin := time.Now()
				tell(s)
				s.ended()
				if took := time.Since(begin); took > 5*time.Second || s.cmd.ProcessState.ExitCode() != 0 {
					t.Errorf("it took %v, %v", took, s.cmd.ProcessState)
				}
				s.saved()
			})
			t.Run(fmt.Sprintf("at any moment/%v/%v", sig, whole), func(t *testing.T) {
				t.Parallel()
				if runtime.GOOS == "darwin" {
					// macOS loses a signal that comes while a process with several threads
					// execs, now and then: neither the old program nor the new one gets it.
					// A program of a few lines shows it, with nothing of mcsctl in it. The
					// service runs on Linux, which keeps pending signals across exec.
					t.Skip("macOS can lose a signal during exec")
				}
				rounds := 15
				if testing.Short() {
					rounds = 3
				}
				for range rounds {
					m := newMachine(t)
					s := m.serveRunning()
					s.install(program(newVersion))
					s.signal(syscall.SIGHUP)
					time.Sleep(time.Duration(rand.Int64N(int64(60 * time.Millisecond))))
					tell(s)
					s.ended()
					s.saved()
				}
			})
		}
	}
}

// Minecraft ends when nobody is in charge: what happened must be known afterwards.
func TestMinecraftEndsDuringAReload(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		mode    string
		sig     syscall.Signal
		reason  string
		crashes int
	}{
		"killed":    {"", syscall.SIGKILL, "the system ended Minecraft", 1},
		"SIGTERM":   {"", syscall.SIGTERM, "Minecraft exited unexpectedly", 1},
		"by itself": {"crash-later", 0, "Minecraft exited unexpectedly", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.fake(tt.mode, "1s")
			s := m.serveRunning()
			java := s.java()
			goOn := s.inLate()
			if tt.sig != 0 {
				kill(t, java, tt.sig)
			} else {
				time.Sleep(1200 * time.Millisecond)
			}
			goOn()
			eventually(t, "it is noticed", func() bool { return len(m.state().Get().Crashes) == tt.crashes })
			eventually(t, "the reason is in the log", func() bool { return strings.Contains(m.logged(), "minecraft: starting: "+tt.reason) })
			eventually(t, "it starts again", func() bool { return s.java() != java && s.status().Phase == "running" })
		})
	}
}

func TestNobodyGetsInDuringAReload(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.serveRunning()
	goOn := s.inLate()
	socket, err := os.Stat(m.p.Socket)
	must(t, err)
	s.refusesAnother()
	// Who comes now is answered by the next one.
	var clients sync.WaitGroup
	for range 10 {
		clients.Go(func() {
			if st, err := s.Status(t.Context()); err != nil || st.Version != newVersion {
				t.Errorf("%+v %v", st, err)
			}
		})
		clients.Go(func() {
			if _, err := s.Command(t.Context(), "say hi"); err != nil {
				t.Error(err)
			}
		})
	}
	time.Sleep(50 * time.Millisecond)
	goOn()
	clients.Wait()
	if now, err := os.Stat(m.p.Socket); err != nil || !os.SameFile(socket, now) {
		t.Errorf("the socket is another one: %v", err)
	}
	s.stopAndCheck()
}

// A handoff does not wait for who only wants to know the players.
// In series: it measures how long an answer takes.
func TestAskingForPlayersDuringAHandoff(t *testing.T) {
	m := newMachine(t)
	g := newGame(t, m, "Ana")
	r := m.boot()
	r.until("running")
	r.d.handing.Store(true)
	resume, err := r.d.quiet(t.Context())
	must(t, err)
	begin := time.Now()
	st, err := r.StatusWithPlayers(t.Context())
	// Waiting for the handoff would be for ever: until resume, below.
	if took := time.Since(begin); err != nil || st.Players == nil || st.Players.Online != 1 || st.Players.Names != nil || took > 5*time.Second {
		t.Errorf("%+v %v after %v", st.Players, err, took)
	}
	if _, err := r.Command(t.Context(), "say hi"); err == nil || api.Messages(err)[0].Key != "supervisor.handing_over" {
		t.Errorf("a command: %v", err)
	}
	g.wantLists(0)
	resume()
	r.d.handing.Store(false)
	if st, err := r.StatusWithPlayers(t.Context()); err != nil || st.Players == nil || !slices.Equal(st.Players.Names, []string{"Ana"}) {
		t.Errorf("%+v %v", st.Players, err)
	}
}

// During the check the old service is as fast as always, but nothing can be changed.
// In series: it measures how long an answer takes.
func TestClientsDuringTheCheck(t *testing.T) {
	m := newMachine(t)
	s := m.serveRunning()
	s.script(`touch "$LATE_BEGUN"; while [ ! -e "$LATE_GO" ] && [ -e "$0" ]; do sleep 0.02; done; exec "$LATE_REAL" "$@"`)
	s.signal(syscall.SIGHUP)
	eventually(t, "the check", func() bool { _, err := os.Stat(s.begun); return err == nil })
	for name, change := range map[string]func(context.Context) error{"start": s.Start, "stop": usual(s.Stop), "restart": usual(s.Restart)} {
		if err := change(t.Context()); err == nil || api.Messages(err)[0].Key != "daemon.busy_reload" {
			t.Errorf("%s: %v", name, err)
		}
	}
	begin := time.Now()
	// Waiting for the check would be for ever: until LATE_GO.
	if st := s.status(); st.Version != oldVersion || time.Since(begin) > 5*time.Second {
		t.Errorf("%+v", st)
	}
	s.answers()
	must(t, os.WriteFile(s.goOn, nil, 0o644))
	eventually(t, "the new version", func() bool { return s.status().Version == newVersion })
	must(t, s.Stop(t.Context(), api.StopOptions{}))
	if !m.state().Get().StoppedOnPurpose {
		t.Error("the stop was not remembered")
	}
}

// What answers to a command is not lost, and a stop waits for its turn.
func TestReloadWaitsForWhatIsInProgress(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.fake("ignore-stop", "")
	m.writeConfig("[server]\nstop_timeout = \"1s\"\n")
	s := m.serveRunning()
	s.install(program(newVersion))
	got := make(chan error, 1)
	go func() {
		lines, err := s.Command(t.Context(), "list")
		if err == nil && len(lines) != 1 {
			err = fmt.Errorf("%q", lines)
		}
		got <- err
	}()
	eventually(t, "the command", func() bool { return strings.Contains(m.logged(), `: "list"`) })
	s.reload()
	must(t, <-got)

	s.install(program(oldVersion))
	stopped := make(chan error, 1)
	go func() { stopped <- s.Stop(t.Context(), api.StopOptions{}) }()
	s.until("stopping")
	s.signal(syscall.SIGHUP)
	if err := <-stopped; err == nil || api.Messages(err)[0].Key != "supervisor.stop_timeout" {
		t.Errorf("stop: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if st := s.status(); st.Version != newVersion || st.Phase != "stopping" {
		t.Errorf("it did not wait: %+v", st)
	}
	must(t, s.Kill(t.Context(), api.KillOptions{Started: s.status().Started}))
	eventually(t, "the handoff", func() bool { return s.status().Version == oldVersion })
	if st := s.status(); st.Phase != "stopped" || !m.state().Get().StoppedOnPurpose {
		t.Errorf("%+v", st)
	}
}

func TestReloadWithoutMinecraft(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		prepare func(m *machine)
		phase   string
	}{
		"no server": {func(*machine) {}, "stopped"},
		"stopped":   {func(m *machine) { m.install(); m.saveState(stoppedNow(t)) }, "stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMachine(t)
			tt.prepare(m)
			s := m.serve()
			before := s.status()
			for _, v := range []string{newVersion, oldVersion} {
				s.install(program(v))
				s.reload()
				after := s.status()
				if after.Version != v || after.Phase != tt.phase || !after.Since.Equal(before.Since) || !after.Started.Equal(before.Started) || after.Configured != before.Configured {
					t.Errorf("%+v, it was %+v", after, before)
				}
			}
			time.Sleep(100 * time.Millisecond)
			if strings.Contains(m.logged(), "starting") {
				t.Error("it started Minecraft")
			}
			if before.Configured {
				must(t, s.Start(t.Context()))
				s.answers()
			}
		})
	}
}

// The administrator is added once Minecraft starts, also by another service.
func TestReloadKeepsThePendingAdmin(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(func(s *state.State) { stoppedNow(t)(s); s.PendingAdmin, s.PendingAdminBy = "Ana", "bob" })
	s := m.serve()
	s.install(program(newVersion))
	s.reload()
	must(t, s.Start(t.Context()))
	eventually(t, "nothing is pending", func() bool { return m.state().Get().PendingAdmin == "" })
	if n := strings.Count(m.logged(), "Made Ana a server operator"); n != 1 {
		t.Errorf("added %d times", n)
	}
}

// Minecraft still owes the answer to a list of the service before.
func TestReloadKeepsTheLateList(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	g := newGame(t, m, "Ana")
	end := g.slow()
	s := m.serveRunning()
	if st, err := s.StatusWithPlayers(t.Context()); err != nil || st.Players == nil || st.Players.Names != nil {
		t.Fatalf("%+v %v", st.Players, err)
	}
	s.install(program(newVersion))
	s.reload()
	if st, err := s.StatusWithPlayers(t.Context()); err != nil || st.Players == nil || st.Players.Online != 1 || st.Players.Names != nil {
		t.Errorf("%+v %v", st.Players, err)
	}
	lines := sendCommand(t, s.Client, "say hi")
	end()
	if got := <-lines; len(got) != 1 || !strings.Contains(got[0], "hi") {
		t.Errorf("the command got %q", got)
	}
	g.wantLists(1)
	g.have("Luis")
	if st, err := s.StatusWithPlayers(t.Context()); err != nil || st.Players == nil || !slices.Equal(st.Players.Names, []string{"Luis"}) {
		t.Errorf("%+v %v", st.Players, err)
	}
}

// The new version passes the check and then something breaks.
func TestTakeOverFails(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]string{
		// The payload is fine and the state is not any more.
		"state":   `chmod 0 "$MCSCTL_STATE_DIR/state.json"`,
		"payload": `MCSCTL_HANDOFF=$(echo "$MCSCTL_HANDOFF" | sed 's/"format":1/"format":99/'); export MCSCTL_HANDOFF`,
		"crash":   `exit 9`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.install()
			m.saveState(func(s *state.State) { s.PendingAdminBy = "x" }) // so that there is a file
			s := m.serveRunning()
			java := s.java()
			s.script(`[ "$check" ] || { ` + spoil + `; }; exec "$LATE_REAL" "$@"`)
			s.signal(syscall.SIGHUP)
			s.ended()
			if code := s.cmd.ProcessState.ExitCode(); code <= 0 {
				t.Errorf("%v: systemd would not start it again", s.cmd.ProcessState)
			}
			os.Chmod(statePath(m.p), 0o644)
			s.saved()
			if name != "crash" && syscall.Kill(java, 0) == nil {
				t.Error("it did not wait for Minecraft")
			}
		})
	}
}

// The package replaces the file again while the first one is being checked.
func TestBinaryChangesDuringTheCheck(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.serveRunning()
	next := "#!/bin/sh\necho \"$*\" >> \"$0.calls\"\nexec \"$LATE_REAL\" \"$@\"\n"
	must(t, os.WriteFile(s.bin+".next", []byte(next), 0o755))
	s.script(`cp "$0.next" "$0.copy"; mv "$0.copy" "$0"; echo "mcsctl: handoff accepted"`)
	s.reload()
	if st := s.status(); st.Version != newVersion || st.Phase != "running" {
		t.Errorf("%+v", st)
	}
	if calls, err := os.ReadFile(s.bin + ".calls"); string(calls) != "serve --check\nserve\n" {
		t.Errorf("the second one was called with %q %v", calls, err)
	}
}

// What has to be passed on does not fit.
func TestPayloadThatDoesNotFit(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ addr, pending int }{
		"in the check":    {200_000, 0},
		"only at the end": {50_000, 65_000},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.install()
			// Without its address nobody knows who plays: they are warned, for less than 10 s.
			m.writeConfig("[server]\nwarn_players = \"1s\"\n")
			m.o.binary = filepath.Join(t.TempDir(), "mcsctl")
			must(t, os.WriteFile(m.o.binary, []byte("#!/bin/sh\n[ \"$2\" = --check ] && echo 'mcsctl: handoff accepted'"), 0o755))
			r := m.boot()
			r.until("running")
			r.d.gameAddr.Store(strings.Repeat("x", tt.addr))
			must(t, r.d.sup.Send(fmt.Sprint("long ", tt.pending)))
			_, ended := r.follow()
			time.Sleep(100 * time.Millisecond)
			r.d.reload(t.Context())
			if tt.pending > 0 { // otherwise nobody has to leave
				if err := <-ended; err != api.ErrInterrupted {
					t.Errorf("the follower: %v", err)
				}
			}
			st := r.status()
			// The person is told why in their words, and the log has the sizes.
			if len(st.Warnings) != 2 || st.Warnings[1].Key != "daemon.reload_too_big" {
				t.Errorf("%+v", st.Warnings)
			}
			if !strings.Contains(m.logged(), "limit is") {
				t.Errorf("the log does not say the sizes:\n%s", m.logged())
			}
			if got, err := r.Command(t.Context(), "say hi"); err != nil || !strings.HasSuffix(strings.Join(got, ""), "hi") {
				t.Errorf("%.100q %v", got, err)
			}
			must(t, r.Stop(t.Context(), api.StopOptions{}))
		})
	}
}

// In series: the offer is in the environment of the process.
func TestOtherVersionsOfTheHandover(t *testing.T) {
	good := `{"format":1,"version":"7.0","phase":"running","since":"2026-12-13T12:00:00Z","heap":1,"game_addr":"x"}`
	both := map[string]uintptr{fileLock: 0, fileListener: 0, fileStdin: 0, fileStdout: 0}
	without := map[string]uintptr{fileLock: 0, fileListener: 0}
	for name, tt := range map[string]struct {
		data   string
		files  map[string]uintptr
		pid    int
		ok     bool
		detail string // for the log, in English
	}{
		"as it is":        {good, both, 7, true, ""},
		"with more":       {strings.Replace(good, "{", `{"something_new":{"a":[1]},`, 1), both, 7, true, ""},
		"with less":       {`{"format":1,"phase":"stopped"}`, without, 0, true, ""},
		"another format":  {strings.Replace(good, `"format":1`, `"format":2`, 1), both, 7, false, "format 2"},
		"no format":       {`{"phase":"stopped"}`, without, 0, false, "format 0"},
		"another phase":   {strings.Replace(good, "running", "sleeping", 1), both, 7, false, `phase "sleeping"`},
		"no console":      {good, without, 7, false, "no stdin"},
		"no process":      {good, both, 0, false, `phase "running" with PID 0`},
		"too many things": {`{"format":1,"phase":"stopped"}`, without, 7, false, `phase "stopped" with PID 7`},
		"another type":    {strings.Replace(good, `"heap":1`, `"heap":"1G"`, 1), both, 7, false, "cannot unmarshal"},
	} {
		offer, err := json.Marshal(handoff.Payload{ChildPID: tt.pid, Files: tt.files, Data: json.RawMessage(tt.data)})
		must(t, err)
		t.Setenv("MCSCTL_HANDOFF_CHECK", string(offer))
		m := newMachine(t)
		var out bytes.Buffer
		err = check(m.p, 1000, &out, io.Discard)
		if (err == nil) != tt.ok || (out.Len() > 0) != tt.ok {
			t.Errorf("%s: %v %q", name, err, &out)
		}
		// Why, in words that are translated, with the version that it comes from if it
		// is known; then the details, which are only data, in English, for the log.
		if msgs := api.Messages(err); !tt.ok {
			if len(msgs) != 1 || !strings.HasPrefix(msgs[0].Key, "daemon.handover_") || i18n.New("es").M(msgs[0]) == i18n.New("en").M(msgs[0]) {
				t.Errorf("%s: %+v", name, msgs)
			} else if version := strings.Contains(tt.data, `"version":"7.0"`) && !strings.Contains(tt.detail, "unmarshal"); version != slices.Equal(msgs[0].Args, []string{"7.0"}) {
				t.Errorf("%s: the version is not said: %+v", name, msgs[0])
			}
			if text := english(err); !strings.Contains(text, tt.detail) {
				t.Errorf("%s: the log would say %q", name, text)
			}
			if text := api.Text(i18n.New("en"), err); strings.Contains(text, tt.detail) {
				t.Errorf("%s: the person would be told %q", name, text)
			}
		}
		m.writeConfig("x")
		out.Reset()
		if err := check(m.p, 1000, &out, io.Discard); err == nil || out.Len() > 0 {
			t.Errorf("%s: with bad settings %v %q", name, err, &out)
		}
	}
	wantKey(t, check(newMachine(t).p, 0, io.Discard, io.Discard), "daemon.root")
}

func TestKillJustBeforeAReload(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.serveRunning()
	s.install(program(newVersion))
	for range 5 {
		run := s.status().Started // the handoff does not change it
		s.signal(syscall.SIGHUP)
		time.Sleep(time.Duration(rand.IntN(40)) * time.Millisecond)
		err := s.Kill(t.Context(), api.KillOptions{Started: run})
		var e *api.Error
		if errors.As(err, &e) && e.Code == http.StatusConflict || err == api.ErrInterrupted {
			eventually(t, "it can be ended", func() bool { return s.Kill(t.Context(), api.KillOptions{Started: run}) == nil })
		} else if err != nil {
			t.Fatal(err)
		}
		s.until("stopped")
		eventually(t, "the stop is remembered", func() bool { return m.state().Get().StoppedOnPurpose })
		eventually(t, "the handoff", func() bool { return s.status().Version == newVersion })
		eventually(t, "it starts", func() bool { return s.Start(t.Context()) == nil })
	}
	if n := len(m.state().Get().Crashes); n != 0 {
		t.Errorf("%d crashes", n)
	}
}

// fill gives every field of a struct a value that is not zero.
func fill(t *testing.T, v reflect.Value) {
	t.Helper()
	switch x := v.Addr().Interface().(type) {
	case *time.Time:
		*x = time.Date(2026, 12, 13, 12, 0, 0, 123456789, time.UTC)
		return
	case **os.File:
		*x = os.Stdin
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			fill(t, v.Field(i))
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		for i := range v.Len() {
			fill(t, v.Index(i))
		}
	case reflect.Bool:
		v.SetBool(true)
	case reflect.String:
		v.SetString("a \xc3\xb1 \"b\"")
	case reflect.Int, reflect.Int64:
		v.SetInt(7)
	case reflect.Uint8, reflect.Uint64:
		v.SetUint(7)
	default:
		t.Fatalf("fill does not know about %s", v.Type())
	}
}

// Everything must get to the other side. A new field of either type has to be passed
// on, or this fails.
func TestNothingIsLostInTheHandover(t *testing.T) {
	t.Parallel()
	var sent supervisor.Parts
	fill(t, reflect.ValueOf(&sent).Elem())
	sent.Snapshot.Phase = supervisor.Running
	sent.Snapshot.PID = sent.PID
	sent.Snapshot.RSSBytes = 0    // it is measured each time
	sent.Snapshot.StopStep = ""   // while it stops there is no handoff
	sent.Snapshot.Closing = false // it is over in seconds, and then Java ends
	d := &daemon{version: "7.0", recovered: true, folder: watchFolder(t.TempDir(), nil, nil)}
	d.heap.Store(1 << 30)
	d.gameAddr.Store("127.0.0.1:25565")
	d.setLate(runOf(sent.Snapshot))

	payload, err := d.payload(sent)
	must(t, err)
	payload.Files = map[string]uintptr{fileLock: 3, fileListener: 4, fileStdin: 5, fileStdout: 6}
	data, err := json.Marshal(payload)
	must(t, err)
	var got handoff.Payload
	must(t, json.Unmarshal(data, &got))
	h, err := readHandover(&got, got.Files)
	must(t, err)
	in := &inherited{handover: h, payload: &got, files: map[string]*os.File{fileStdin: sent.Stdin, fileStdout: sent.Stdout}}

	before, after := reflect.ValueOf(sent), reflect.ValueOf(in.parts(time.Time{}))
	for i := range before.NumField() {
		if b, a := before.Field(i).Interface(), after.Field(i).Interface(); !reflect.DeepEqual(a, b) {
			t.Errorf("Parts.%s is %+v, it was %+v", before.Type().Field(i).Name, a, b)
		}
	}
	for i, v := 0, reflect.ValueOf(h); i < v.NumField(); i++ {
		if v.Field(i).IsZero() {
			t.Errorf("handover.%s is lost", v.Type().Field(i).Name)
		}
	}
	if h.Version != "7.0" || h.Heap != 1<<30 || h.GameAddr != "127.0.0.1:25565" {
		t.Errorf("%+v", h)
	}
}

// When a player last logged in comes from the other one, also when nobody has. A version
// that did not say it may have seen one a moment ago, so it counts as now.
func TestLoginInTheHandover(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	d := &daemon{version: "7.0"}
	for name, tt := range map[string]struct {
		login time.Time
		older bool
		want  time.Time
	}{
		"a login":          {login: now.Add(-3 * time.Second), want: now.Add(-3 * time.Second)},
		"none":             {want: time.Time{}},
		"an older version": {login: now.Add(-time.Hour), older: true, want: now},
	} {
		payload, err := d.payload(supervisor.Parts{Snapshot: supervisor.Snapshot{Phase: supervisor.Stopped}, Login: tt.login})
		must(t, err)
		if tt.older {
			var fields map[string]any
			must(t, json.Unmarshal(payload.Data, &fields))
			if _, ok := fields["login"]; !ok {
				t.Fatalf("%s: no login in %s", name, payload.Data)
			}
			delete(fields, "login")
			payload.Data, err = json.Marshal(fields)
			must(t, err)
		}
		h, err := readHandover(&payload, map[string]uintptr{fileLock: 3, fileListener: 4})
		must(t, err)
		in := &inherited{handover: h, payload: &payload}
		if got := in.parts(now).Login; !got.Equal(tt.want) {
			t.Errorf("%s: login at %v, want %v", name, got, tt.want)
		}
	}
}

// With the exit status 0 of a stop, only what it said before tells that it crashed.
func TestReloadBetweenACrashAndItsExit(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.serveRunning()
	first := s.java()
	_, err := s.Command(t.Context(), "crashing")
	must(t, err)
	s.install(program(newVersion))
	s.reload()
	s.Command(t.Context(), "stop")
	eventually(t, "a restart", func() bool { return s.java() != first && s.status().Phase == "running" })
	if st := m.state().Get(); len(st.Crashes) != 1 || st.StoppedOnPurpose {
		t.Errorf("%+v", st)
	}
	if !strings.Contains(m.logged(), "crash-2026-12-13_22.33.22-server.txt") {
		t.Error("the report is not in the log")
	}
}

func TestReloadKeepsTheNoticeOfADamagedState(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	must(t, os.MkdirAll(m.p.StateDir, 0o755))
	must(t, os.WriteFile(statePath(m.p), []byte("{"), 0o644))
	s := m.serve()
	for _, v := range []string{oldVersion, newVersion} {
		st := s.status()
		if st.Version != v || !slices.ContainsFunc(st.Warnings, func(w i18n.Message) bool { return w.Key == "daemon.state_recovered" }) {
			t.Errorf("%s: %+v", v, st)
		}
		if v == oldVersion {
			s.install(program(newVersion))
			s.reload()
		}
	}
}

// While Minecraft saves because nobody could take over, clients are told at once that
// there is no service, systemd is asked for time, and another service cannot start.
func TestNobodyWaitsForAFailedTakeOver(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.writeConfig("[server]\nstop_timeout = \"400s\"\n")
	m.fake("slow-stop", "20s") // far longer than what a client may wait below, also on a loaded machine
	s := m.serveRunning()
	notified := filepath.Join(filepath.Dir(m.p.StateDir), "n")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: notified, Net: "unixgram"})
	must(t, err)
	defer l.Close()
	s.script(`[ "$check" ] || { MCSCTL_HANDOFF=$(echo "$MCSCTL_HANDOFF" | sed 's/"format":1/"format":99/'); export MCSCTL_HANDOFF NOTIFY_SOCKET="` + notified + `"; touch "$LATE_BEGUN"; sleep 0.5; }; exec "$LATE_REAL" "$@"`)
	s.signal(syscall.SIGHUP)
	eventually(t, "the new program starts", func() bool { _, err := os.Stat(s.begun); return err == nil })
	for range 5 { // the first ones connect before it fails
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second) // waiting for the save would fail
		if _, err := s.Status(ctx); err != api.ErrNoDaemon && err != api.ErrInterrupted {
			t.Errorf("a client got %v", err)
		}
		cancel()
	}
	if !strings.Contains(m.logged(), "cannot take over") {
		t.Error("it has not failed yet")
	} else if !strings.Contains(m.logged(), "format 99") {
		t.Errorf("the log does not say why: %s", m.logged())
	}
	s.refusesAnother()
	if _, err := os.Stat(filepath.Join(m.p.ServerDir, "saved.txt")); err == nil {
		t.Error("this test is too slow: Minecraft has already ended")
	}
	b := make([]byte, 100)
	l.SetReadDeadline(time.Now().Add(10 * time.Second)) // only if it never comes
	if n, err := l.Read(b); err != nil || string(b[:n]) != "STOPPING=1\nEXTEND_TIMEOUT_USEC=410000000" {
		t.Errorf("systemd was told %q %v", b[:n], err)
	}
	s.ended()
	s.saved()
}

func TestTimeToSave(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	for text, want := range map[string]time.Duration{
		"": leastToSave, "[server]\nstop_timeout = \"10s\"\n": leastToSave,
		"[server]\nstop_timeout = \"20m\"\n": 20 * time.Minute, "nonsense": leastToSave,
	} {
		m.writeConfig(text)
		if got := timeToSave(m.p); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
	must(t, os.Remove(m.p.Config))
	if got := timeToSave(m.p); got != leastToSave {
		t.Errorf("without settings: %v", got)
	}
}

// If the settings made the takeover fail with a panic, reading them again cannot end
// the process before Minecraft has saved.
func TestTimeToSaveWithSettingsThatPanic(t *testing.T) {
	t.Parallel()
	if got := savingTime(func() (config.Config, config.Revision, error) { panic("the settings") }); got != leastToSave {
		t.Errorf("%v", got)
	}
}

// Minecraft may never finish stopping, and then the handoff waits for ever.
func TestStatusSaysThatAHandoffWaits(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig("[server]\nstop_timeout = \"1s\"\n")
	m.fake("ignore-stop", "")
	m.o.notice = time.Second
	m.o.binary = filepath.Join(t.TempDir(), "missing")
	r := m.boot()
	r.until("running")
	wantKey(t, r.Stop(t.Context(), api.StopOptions{}), "supervisor.stop_timeout")
	done := make(chan struct{})
	go func() { defer close(done); r.d.reload(t.Context()) }()
	time.Sleep(100 * time.Millisecond)
	if keys := warningKeys(r.status()); len(keys) != 0 {
		t.Errorf("too soon: %v", keys)
	}
	eventually(t, "the warning", func() bool { return slices.Equal(warningKeys(r.status()), []string{"daemon.reload_waiting"}) })
	must(t, r.Kill(t.Context(), api.KillOptions{Started: r.status().Started}))
	<-done
	if keys := warningKeys(r.status()); !slices.Equal(keys, []string{"daemon.not_replaced", "daemon.reload_missing"}) {
		t.Errorf("afterwards: %v", keys)
	}
}

// blocked is a writer that blocks until it is closed.
type blocked chan struct{}

func (s blocked) Write(p []byte) (int, error) { <-s; return len(p), nil }

func TestReloadSaysThatTheLogIsStuck(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	r := m.boot()
	w := make(blocked)
	r.d.log.SetOutput(w)
	defer close(w)
	go r.d.sup.Start(t.Context())
	r.until("running")
	wantKey(t, r.d.waitForLog(t.Context()), "daemon.reload_log")
}

// While Minecraft closes, even when nobody asked for it, its phase is still running: the
// handoff waits until it has ended.
func TestReloadWaitsWhileMinecraftCloses(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.fake("slow-stop", "2s")
	r := m.boot()
	r.until("running")
	must(t, r.d.sup.Send("stop"))
	eventually(t, "Minecraft says it", func() bool { return r.d.sup.Snapshot().Closing })
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	op, err := r.d.steady(ctx, time.Now())
	if err == nil {
		r.d.ops.end(op)
		t.Fatalf("it did not wait: %+v", r.d.sup.Snapshot())
	}
	op, err = r.d.steady(t.Context(), time.Now())
	must(t, err)
	r.d.ops.end(op)
	if snap := r.d.sup.Snapshot(); snap.Phase == supervisor.Running {
		t.Errorf("it did not wait until Minecraft ended: %+v", snap)
	}
}

// What the system says when a change cannot be prepared goes to the log, and the person
// is told in their words.
func TestAChangeThatCannotBePreparedSaysNoSystemText(t *testing.T) {
	errno := &net.OpError{Op: "file", Net: "unix", Err: os.NewSyscallError("dup", syscall.EMFILE)}
	odd := errors.New("json: unsupported value: NaN")
	exec := errors.New("fork/exec /usr/bin/mcsctl: something odd")
	for name, tt := range map[string]struct {
		err    error
		raw    string
		reason string
	}{
		"prepare, errno":    {cannotPrepare(errno), errno.Error(), "os.too_many_files"},
		"prepare, no words": {cannotPrepare(odd), odd.Error(), "os.unexpected"},
		"take over":         {notUsable("/usr/bin/mcsctl", exec), exec.Error(), "os.unexpected"},
	} {
		msgs := api.Messages(tt.err)
		if len(msgs) != 1 || len(msgs[0].Args) != 1 || msgs[0].Args[0] != tt.reason {
			t.Errorf("%s: got %+v, want the reason %s", name, msgs, tt.reason)
		}
		for _, lang := range []string{"es", "en"} {
			if text := api.Text(i18n.New(lang), tt.err); strings.Contains(text, tt.raw) || strings.Contains(text, "dup") {
				t.Errorf("%s: the person would be told %q", name, text)
			}
		}
		if text := english(tt.err); !strings.Contains(text, tt.raw) {
			t.Errorf("%s: the log would say %q, without %q", name, text, tt.raw)
		}
	}
}

// A download that fails says to the person why in their words, and to the log what the
// system said.
func TestTheLogHasWhatTheSystemSaidOfADownload(t *testing.T) {
	err := fmt.Errorf("setup: %w", i18n.NewError(errors.New("http2: odd"), "fetch.no_connection", "https://x"))
	if text := english(err); !strings.Contains(text, "http2: odd") {
		t.Errorf("the log would say %q", text)
	}
}
