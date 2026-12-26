// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/loader"
	"github.com/Canario0/minecraft-server/internal/paths"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

// patience is how long to wait for something that must happen.
const patience = 30 * time.Second

var javaHome string // a fake one

// freeMemoryFlag gives the programs of mcsctl that the tests run plenty of free memory,
// whatever the machine has, as m.o.freeMemory does in the tests' own services.
const freeMemoryFlag = "github.com/Canario0/minecraft-server/internal/daemon.fixedFreeMemory=8589934592"

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "jdk")
	if err != nil {
		panic(err)
	}
	stop, err := testutil.GuardMain(dir)
	if err != nil {
		panic(err)
	}
	javaHome = dir
	build := func(args ...string) (out []byte, err error) {
		cmd := exec.Command("go", append([]string{"build", "-buildvcs=false"}, args...)...)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		return cmd.CombinedOutput()
	}
	out, err := build("-o", filepath.Join(dir, "bin", "java"), "../testserver")
	for _, v := range []string{oldVersion, newVersion} {
		if err == nil {
			out, err = build("-o", program(v), "-ldflags", "-X main.version="+v+" -X "+freeMemoryFlag, "../../cmd/mcsctl")
		}
	}
	if err == nil {
		out, err = build("-o", program("late"), "./testdata/late")
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "release"), []byte("JAVA_VERSION=\"25.0.1\"\n"), 0o644)
	}
	// Once for all, so that the tests can run at the same time. Each server has its own
	// mode, in its fake.env.
	if err == nil {
		err = os.Setenv("JAVA_HOME", javaHome)
	}
	if err == nil { // what its report generator writes
		var fixtures string
		if fixtures, err = filepath.Abs(filepath.Join("..", "complete", "testdata")); err == nil {
			err = os.Setenv("FAKE_FIXTURES", fixtures)
		}
	}
	for _, v := range []string{"FAKE_MODE", "FAKE_DELAY", "FAKE_ORPHAN_LIFE", "FAKE_REPORTS", "NOTIFY_SOCKET"} {
		if err == nil {
			err = os.Unsetenv(v)
		}
	}
	code := 1
	if err != nil {
		fmt.Fprintf(os.Stderr, "prepare the programs: %v\n%s", err, out)
	} else {
		code = m.Run()
	}
	stop()
	os.RemoveAll(dir)
	os.Exit(code)
}

// anyRun lets KillIf force whatever runs.
func anyRun(supervisor.Snapshot) (bool, error) { return false, nil }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(patience); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			testutil.Stuck(t, "the wait for "+what)
		}
	}
}

// whileItGoesOn waits for ended, however long it takes, as long as count changes: a loaded
// machine may need longer than patience for much work.
func whileItGoesOn[T any](t *testing.T, what string, count *atomic.Int64, ended <-chan T) T {
	t.Helper()
	for {
		n := count.Load()
		select {
		case v := <-ended:
			return v
		case <-time.After(patience):
			if count.Load() == n {
				testutil.Stuck(t, what)
			}
		}
	}
}

// whileItWorks is eventually for what an operation does: it goes on for as long as the one in
// progress does.
func (r *running) whileItWorks(what string, ok func() bool) {
	r.t.Helper()
	var last api.Operation
	for end := time.Now().Add(patience); !ok(); time.Sleep(2 * time.Millisecond) {
		if op := r.d.ops.show(); op != nil && *op != last {
			last, end = *op, time.Now().Add(patience)
		}
		if time.Now().After(end) {
			testutil.Stuck(r.t, "the wait for "+what)
		}
	}
}

// machine is a computer where mcsctl is installed.
type machine struct {
	t    *testing.T
	p    paths.Paths
	o    options
	down *downloads
	log  string
	game *game // once there is a server; nobody plays in it
	// prepare, if set, changes the daemon before it serves.
	prepare func(*daemon)
	fakeEnv string // see fake
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	// Short, because of the limit on the length of socket paths.
	root, err := os.MkdirTemp("", "mc")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(root) })
	testutil.Guard(t, 0, root)
	m := &machine{t: t, down: newDownloads(t), log: filepath.Join(root, "log"), p: paths.Paths{
		ServerDir: filepath.Join(root, "server"), Config: filepath.Join(root, "etc", "config.toml"),
		StateDir: filepath.Join(root, "state"), Socket: filepath.Join(root, "run", "s"),
	}}
	f, err := os.OpenFile(m.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	must(t, err)
	t.Cleanup(func() { f.Close() })
	m.o = options{
		uid: 1000, loaders: m.down, stderr: f, now: time.Now, poll: time.Millisecond,
		quiet: 300 * time.Millisecond, maxReply: 3 * time.Second, restartDelay: time.Hour,
		account: account{uid: os.Getuid()}, scanEvery: time.Hour, recheck: time.Hour, notice: time.Hour, recount: 10 * time.Millisecond,
		killSeen: 10 * time.Second,
	}
	// Whatever this machine has free now, the commands are learnt.
	m.o.freeMemory = func() (uint64, bool) { return 8 << 30, true }
	return m
}

// fake says how the fake server behaves from its next start: its mode and FAKE_DELAY. They
// go to fake.env in the folder of the server, or there once it is installed.
func (m *machine) fake(mode, delay string) {
	m.t.Helper()
	m.fakeEnv = "FAKE_MODE=" + mode + "\nFAKE_DELAY=" + delay + "\n"
	if _, err := os.Stat(m.p.ServerDir); err == nil {
		m.writeFake()
	}
}

func (m *machine) writeFake() {
	m.t.Helper()
	if m.fakeEnv != "" {
		must(m.t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte(m.fakeEnv), 0o644))
	}
}

func (m *machine) logged() string {
	m.t.Helper()
	data, err := os.ReadFile(m.log)
	must(m.t, err)
	return string(data)
}

// install puts a finished server in place, as an earlier setup would.
func (m *machine) install() {
	m.t.Helper()
	m.installAt("26.3")
}

// installWith is install with another loader.
func (m *machine) installWith(loader string) {
	m.t.Helper()
	m.installOf(loader, "26.3")
}

func (m *machine) installAt(version string) {
	m.t.Helper()
	m.installOf("fabric", version)
}

func (m *machine) installOf(name, version string) {
	m.t.Helper()
	l, err := m.down.Get(name)
	must(m.t, err)
	r, err := l.Resolve(m.t.Context(), version, loader.Stable)
	must(m.t, err)
	_, err = m.down.Install(m.t.Context(), m.p.ServerDir, l, r, nil)
	must(m.t, err)
	must(m.t, instance.ApplyBaseline(m.p.ServerDir, false, false))
	m.writeFake()
	m.game = m.play()
	m.gameAt(m.game.addr)
}

// gameAt says in server.properties where Minecraft listens.
func (m *machine) gameAt(addr string) {
	m.t.Helper()
	host, port, err := net.SplitHostPort(addr)
	must(m.t, err)
	f, err := os.OpenFile(filepath.Join(m.p.ServerDir, "server.properties"), os.O_APPEND|os.O_WRONLY, 0)
	must(m.t, err)
	defer f.Close()
	fmt.Fprintf(f, "server-ip=%s\nserver-port=%s\n", strings.ReplaceAll(host, ":", "\\:"), port)
}

func (m *machine) writeConfig(text string) {
	m.t.Helper()
	must(m.t, os.MkdirAll(filepath.Dir(m.p.Config), 0o755))
	must(m.t, os.WriteFile(m.p.Config, []byte(text), 0o644))
}

func (m *machine) saveState(f func(*state.State)) {
	m.t.Helper()
	must(m.t, os.MkdirAll(m.p.StateDir, 0o755))
	must(m.t, m.state().Update(f))
}

func (m *machine) state() *state.Store {
	m.t.Helper()
	s, recovered, err := state.OpenWith(filepath.Join(m.p.StateDir, "state.json"), fsutil.WriteAtomic)
	if err != nil || recovered {
		m.t.Fatal("state:", recovered, err)
	}
	return s
}

// running is a daemon that is serving.
type running struct {
	*api.Client
	t     *testing.T
	d     *daemon
	stop  context.CancelFunc
	ended chan error
	asked []state.ModChange // the changes to mods the test sends
}

// Kill is for when it does not matter what it has done.
func (r *running) Kill(ctx context.Context, o api.KillOptions) error {
	_, err := r.Client.Kill(ctx, o)
	return err
}

func (m *machine) boot() *running {
	m.t.Helper()
	var d *daemon
	var err error
	// A process that another test is starting holds a copy of the lock of a service that
	// has just ended, between its fork and its exec.
	eventually(m.t, "the lock", func() bool {
		d, err = open(m.p, "1.2.3", m.o, nil)
		msgs := api.Messages(err)
		return len(msgs) == 0 || msgs[0].Key != "daemon.locked"
	})
	must(m.t, err)
	if m.prepare != nil {
		m.prepare(d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{Client: api.Dial(m.p.Socket), t: m.t, d: d, stop: cancel, ended: make(chan error, 1)}
	go func() { r.ended <- d.serve(ctx) }()
	m.t.Cleanup(func() {
		d.sup.KillIf(anyRun, nil)
		r.shutdown()
		if _, err := os.Stat(filepath.Join(m.p.ServerDir, "two-servers.txt")); err == nil {
			m.t.Error("there were two servers at once")
		}
	})
	return r
}

// shutdown does what SIGTERM does and waits.
func (r *running) shutdown() {
	r.t.Helper()
	r.stop()
	select {
	case err := <-r.ended:
		r.ended <- err
		if err != nil {
			r.t.Errorf("serve: %v", err)
		}
	case <-time.After(patience):
		testutil.Stuck(r.t, "serve")
	}
}

func (r *running) status() api.Status {
	r.t.Helper()
	st, err := r.Status(r.t.Context())
	must(r.t, err)
	return st
}

// usual is a stop or a restart without options.
func usual(do func(context.Context, api.StopOptions) error) func(context.Context) error {
	return func(ctx context.Context) error { return do(ctx, api.StopOptions{}) }
}

func (r *running) until(phase string) api.Status {
	r.t.Helper()
	var st api.Status
	eventually(r.t, phase, func() bool { st = r.status(); return st.Phase == phase })
	return st
}

func (r *running) setup(req api.SetupRequest) ([]api.Progress, error) {
	var got []api.Progress
	err := r.Setup(r.t.Context(), req, func(p api.Progress) { got = append(got, p) })
	return got, err
}

func wantKey(t *testing.T, err error, keys ...string) {
	t.Helper()
	var got []string
	for _, m := range api.Messages(err) {
		got = append(got, m.Key)
	}
	if !slices.Equal(got, keys) {
		t.Errorf("got %v (%v), want %v", got, err, keys)
	}
}

func steps(ps []api.Progress) string {
	var keys []string
	for _, p := range ps {
		keys = append(keys, strings.TrimPrefix(p.Step.Key+p.Warning.Key, "setup.step."))
	}
	return strings.Join(keys, " ")
}

// tree describes everything under dir, to tell whether something changed.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	all := map[string]string{}
	must(t, filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		data := ""
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			data = string(b)
		}
		all[path] = fmt.Sprint(info.Mode(), info.ModTime(), data)
		return nil
	}))
	return all
}

func me(t *testing.T) string {
	t.Helper()
	if u, err := user.LookupId(strconv.Itoa(os.Getuid())); err == nil {
		return u.Username
	}
	return strconv.Itoa(os.Getuid())
}

// In series: the umask belongs to the whole process.
func TestSocketPermissions(t *testing.T) {
	for _, umask := range []int{0, 0o077} {
		m := newMachine(t)
		old := syscall.Umask(umask)
		defer syscall.Umask(old)
		m.boot()
		syscall.Umask(old)
		for path, want := range map[string]os.FileMode{m.p.Socket: 0o660, filepath.Dir(m.p.Socket): 0o750 &^ os.FileMode(umask)} {
			if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != want {
				t.Errorf("umask %o: %s: %v %v, want %v", umask, path, fi.Mode(), err, want)
			}
		}
	}
}

// Whoever manages to connect must find the final permissions.
// In series: the umask belongs to the whole process.
func TestSocketIsNeverOpenToOthers(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	dir := filepath.Dir(newMachine(t).p.StateDir)
	for i := range 200 {
		path := filepath.Join(dir, strconv.Itoa(i))
		mode := make(chan os.FileMode)
		go func() {
			for {
				if c, err := net.Dial("unix", path); err == nil {
					fi, _ := os.Stat(path)
					c.Close()
					mode <- fi.Mode().Perm()
					return
				}
			}
		}()
		l, err := listen(path)
		must(t, err)
		if got := <-mode; got != 0o660 {
			t.Fatalf("connected with mode %v", got)
		}
		l.Close()
	}
}

func TestExistingSocketFolderIsKept(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	dir := filepath.Dir(m.p.Socket)
	must(t, os.Mkdir(dir, 0o755))
	m.boot()
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("%v %v", fi.Mode(), err)
	}
}

func TestStaleSocketIsReplaced(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	must(t, os.MkdirAll(filepath.Dir(m.p.Socket), 0o755))
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: m.p.Socket})
	must(t, err)
	l.SetUnlinkOnClose(false)
	l.Close()
	m.boot().status()
}

func TestNotASocketIsLeftAlone(t *testing.T) {
	t.Parallel()
	for name, create := range map[string]func(path string) error{
		"file":   func(p string) error { return os.WriteFile(p, []byte("mine"), 0o644) },
		"folder": func(p string) error { return os.Mkdir(p, 0o755) },
		"link":   func(p string) error { return os.Symlink("elsewhere", p) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			must(t, os.MkdirAll(filepath.Dir(m.p.Socket), 0o755))
			must(t, create(m.p.Socket))
			before := tree(t, filepath.Dir(m.p.Socket))
			wantKey(t, run(t.Context(), m.p, "1", m.o), "daemon.not_socket")
			if after := tree(t, filepath.Dir(m.p.Socket)); !maps.Equal(before, after) {
				t.Errorf("changed: %v", after)
			}
		})
	}
}

func TestSecondDaemonRefuses(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	first := m.boot()
	second := *m
	second.p.Socket += "2" // only the lock can stop it
	for _, p := range []paths.Paths{m.p, second.p} {
		wantKey(t, run(t.Context(), p, "1", m.o), "daemon.locked")
		first.status()
	}
	first.shutdown()
	if _, err := os.Stat(filepath.Join(m.p.StateDir, "lock")); err != nil {
		t.Errorf("the lock file is gone: %v", err)
	}
	m.boot().status()
}

func TestRefusesRoot(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.uid = 0
	err := run(t.Context(), m.p, "1", m.o)
	wantKey(t, err, "daemon.root")
	if err == nil || !strings.Contains(err.Error(), "minecraft") {
		t.Errorf("got %v", err)
	}
	if _, err := os.Stat(m.p.StateDir); err == nil {
		t.Error("it created something")
	}
}

func TestPeerUserRecorded(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	must(t, func() error { r.until("running"); return nil }())
	_, err := r.Command(t.Context(), "say hi")
	must(t, err)
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	must(t, r.Start(t.Context()))
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	must(t, r.Kill(t.Context(), api.KillOptions{Started: r.status().Started}))
	var got []string
	for _, e := range m.state().Get().History {
		if e.User != me(t) || e.At.IsZero() {
			t.Errorf("event %+v", e)
		}
		got = append(got, strings.TrimSpace(e.Action+" "+e.Detail))
	}
	if want := []string{"kill", "restart", "start", "stop", "command say hi"}; !slices.Equal(got, want) {
		t.Errorf("history %q, want %q", got, want)
	}
	if h := r.status().History; len(h) != len(got) {
		t.Errorf("status has %v", h)
	}
	for _, want := range []string{"command by " + me(t), `"say hi"`, "stop by " + me(t)} {
		if !strings.Contains(m.logged(), want) {
			t.Errorf("the log does not mention %s:\n%s", want, m.logged())
		}
	}
}

func TestCommandCollectsReply(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.maxReply = time.Hour // only the silence can end it
	m.install()
	r := m.boot()
	r.until("running")
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	lines, err := r.Command(ctx, "list")
	must(t, err)
	if len(lines) != 1 || !strings.Contains(lines[0], "There are 0 of a max of 20 players online") {
		t.Errorf("got %q", lines)
	}
}

func TestCommandEndsWithoutSilence(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.quiet, m.o.maxReply = time.Hour, 50*time.Millisecond
	m.install()
	r := m.boot()
	r.until("running")
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	// A busy machine may not begin its answer in so little time: then it is asked again.
	var lines []string
	eventually(t, "an answer that begins in time", func() bool {
		var err error
		lines, err = r.Command(ctx, "list")
		must(t, err)
		return len(lines) > 0
	})
	for _, l := range lines { // with one that came late for the time before, maybe
		if !strings.Contains(l, "players online") {
			t.Errorf("got %q", lines)
		}
	}
}

// A busy machine may take longer to answer than the silence that ends a reply: the reply
// is waited for until it begins.
func TestCommandWaitsForASlowAnswer(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.quiet, m.o.maxReply = 20*time.Millisecond, patience
	m.install()
	r := m.boot()
	r.until("running")
	lines, err := r.Command(t.Context(), "slow 300ms Made Ana a server operator")
	if err != nil || len(lines) != 1 || !strings.HasSuffix(lines[0], "]: Made Ana a server operator") {
		t.Errorf("got %q, %v", lines, err)
	}
}

func TestCommandRejected(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	r := m.boot()
	_, err := r.Command(t.Context(), "list")
	wantKey(t, err, "supervisor.not_running")
	must(t, r.Start(t.Context()))
	for _, line := range []string{"say a\nstop", "say a\rstop", "say \x00", "say \x1b[2J", "say \x7f", "say \u0085", "say \u2028", "say \u202e", "say \u200b", "say \ufeff", "say \U000E0041"} {
		if _, err := r.Command(t.Context(), line); err == nil {
			t.Errorf("%q accepted", line)
		} else {
			wantKey(t, err, "daemon.control_chars")
		}
	}
	if r.status().Phase != "running" || len(m.state().Get().History) != 1 {
		t.Errorf("%+v", r.status())
	}
	if _, err := r.Command(t.Context(), "say ñ 👩\u200d🚀 ❤\ufe0f"); err != nil {
		t.Errorf("emoji: %v", err)
	}
}

func stoppedNow(t *testing.T) func(*state.State) {
	boot, err := state.BootID()
	must(t, err)
	return func(s *state.State) { s.StoppedOnPurpose, s.BootID = true, boot }
}

// A stop of a Minecraft that is not running says so, and nobody has stopped it.
func TestStopWhenStopped(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	r := m.boot()
	wantKey(t, r.Stop(t.Context(), api.StopOptions{}), "daemon.already_stopped")
	if err := r.Stop(t.Context(), api.StopOptions{}); err != api.ErrAlreadyStopped {
		t.Errorf("got %v", err)
	}
	if h := m.state().Get().History; len(h) != 0 {
		t.Errorf("history %+v", h)
	}
	if log := m.logged(); strings.Contains(log, "stop by") || strings.Contains(log, "stop failed") {
		t.Errorf("log:\n%s", log)
	}
	if st := r.status(); st.Phase != "stopped" || !m.state().Get().StoppedOnPurpose {
		t.Errorf("%+v", st)
	}
}

func TestAutoStart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	st := r.until("running")
	if !st.Configured || st.Loader != "fabric" || st.GameVersion != "26.3" || st.Version != "1.2.3" || st.Players != nil || st.Reason.Key != "" {
		t.Errorf("%+v", st)
	}
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	r.shutdown()
	if st := m.boot().status(); st.Phase != "stopped" || !st.Configured {
		t.Errorf("stopped on purpose, and now %+v", st)
	}
}

func TestUnconfigured(t *testing.T) {
	t.Parallel()
	r := newMachine(t).boot()
	st := r.status()
	if st.Configured || st.Phase != "stopped" || st.Reason.Key != "" || len(st.Warnings) != 0 {
		t.Errorf("%+v", st)
	}
	for name, do := range map[string]func(context.Context) error{"start": r.Start, "stop": usual(r.Stop), "restart": usual(r.Restart)} {
		t.Run(name, func(t *testing.T) { wantKey(t, do(t.Context()), "daemon.not_configured") })
	}
	wantKey(t, r.Kill(t.Context(), api.KillOptions{Started: st.Started}), "supervisor.not_running")
	if len(r.status().History) != 0 {
		t.Errorf("recorded: %v", r.status().History)
	}
}

func TestFailedStartKeepsTheService(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.fake("port-in-use", "")
	r := m.boot()
	if st := r.until("failed"); st.Reason.Key != "supervisor.port_in_use" {
		t.Errorf("%+v", st)
	}
	wantKey(t, r.Start(t.Context()), "supervisor.port_in_use")
	m.fake("", "")
	must(t, r.Start(t.Context()))
}

func TestBrokenManifestIsShown(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mcsctl.json"), []byte(`{"loader": "fabric"}`), 0o644))
	r := m.boot()
	if st := r.status(); st.Configured || st.Reason.Key != "instance.bad_manifest" || st.Phase != "stopped" {
		t.Errorf("%+v", st)
	}
	wantKey(t, r.Start(t.Context()), "instance.bad_manifest")
}

func TestInvalidConfigStillStarts(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig("[server]\nmemory = \"lots\"\n")
	must(t, os.MkdirAll(m.p.StateDir, 0o755))
	must(t, os.WriteFile(filepath.Join(m.p.StateDir, "config.last.toml"), []byte("[server]\nmemory = \"3G\"\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(m.p.StateDir, "state.json"), []byte("{"), 0o644))
	st := m.boot().until("running")
	if st.MaxHeapBytes != 3<<30 {
		t.Errorf("heap %d", st.MaxHeapBytes)
	}
	var keys []string
	for _, w := range st.Warnings {
		keys = append(keys, w.Key)
	}
	if !slices.Equal(keys, []string{"config.bad_memory", "daemon.fix_config", "daemon.state_recovered"}) {
		t.Errorf("warnings %v", st.Warnings)
	}
}

func TestConfigChangesApplyAtNextStart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig("[server]\nmemory = \"3G\"\n")
	r := m.boot()
	r.until("running")
	m.writeConfig("[server]\nmemory = \"512M\"\n")
	eventually(t, "the new settings", func() bool { return r.d.settings.current().Server.Memory == "512M" })
	if got := r.status().MaxHeapBytes; got != 3<<30 {
		t.Errorf("while running with 3G: %d", got)
	}
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	if got := r.status().MaxHeapBytes; got != 512<<20 {
		t.Errorf("after restarting with 512M: %d", got)
	}
}

func launched(m *machine) bool {
	_, err := os.Stat(filepath.Join(m.p.ServerDir, "testserver.lock"))
	return err == nil
}

func TestPropertiesBeforeEveryLaunch(t *testing.T) {
	t.Parallel()
	t.Run("missing", func(t *testing.T) {
		m := newMachine(t)
		m.install()
		path := filepath.Join(m.p.ServerDir, "server.properties")
		must(t, os.Remove(path))
		m.boot().until("running")
		if v, err := instance.Property(m.p.ServerDir, "white-list"); err != nil || v != "true" {
			t.Errorf("white-list %q, %v", v, err)
		}
	})
	t.Run("existing", func(t *testing.T) {
		m := newMachine(t)
		m.install()
		path := filepath.Join(m.p.ServerDir, "server.properties")
		must(t, os.WriteFile(path, []byte("white-list=false\n"), 0o600))
		before := tree(t, path)
		m.boot().until("running")
		if after := tree(t, path); !maps.Equal(before, after) {
			t.Errorf("changed: %v", after)
		}
	})
	t.Run("cannot create", func(t *testing.T) {
		m := newMachine(t)
		m.install()
		path := filepath.Join(m.p.ServerDir, "server.properties")
		must(t, os.Remove(path))
		must(t, os.Symlink("nowhere/at/all", path))
		if st := m.boot().until("failed"); st.Reason.Key != "instance.cannot_write" {
			t.Errorf("%+v", st)
		}
		if launched(m) {
			t.Error("Java was launched")
		}
	})
}

// waiting leaves a start that waits for a server that crashed and will not be
// launched again in a long time.
func waiting(t *testing.T) (*machine, *running, chan error) {
	t.Helper()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	m.fake("crash-early", "")
	r := m.boot()
	started := make(chan error, 1)
	go func() { started <- r.Start(t.Context()) }()
	eventually(t, "the crash", func() bool { return r.status().Reason.Key == "supervisor.crashed_starting" })
	return m, r, started
}

func TestOneChangeAtATime(t *testing.T) {
	t.Parallel()
	m, r, started := waiting(t)
	wantKey(t, r.Start(t.Context()), "daemon.busy_start")
	wantKey(t, r.Restart(t.Context(), api.StopOptions{}), "daemon.busy_start")
	_, err := r.setup(api.SetupRequest{Loader: "fabric", AcceptEULA: true})
	wantKey(t, err, "daemon.busy_start")
	_, err = r.Command(t.Context(), "list")
	wantKey(t, err, "supervisor.not_running")

	must(t, r.Stop(t.Context(), api.StopOptions{}))
	wantKey(t, <-started, "daemon.replaced")
	if st := r.status(); st.Phase != "stopped" {
		t.Errorf("%+v", st)
	}
	if !m.state().Get().StoppedOnPurpose {
		t.Error("the stop was not remembered")
	}
	m.fake("", "")
	must(t, r.Start(t.Context()))
}

func TestKillDuringStart(t *testing.T) {
	t.Parallel()
	_, r, started := waiting(t)
	k, err := r.Client.Kill(t.Context(), api.KillOptions{Started: r.status().Started}) // it waits to start again, without Java
	if err != nil || k.Outcome != api.Crashed {
		t.Errorf("%+v %v: there was nothing to end, after a crash", k, err)
	}
	wantKey(t, <-started, "supervisor.start_cancelled")
	r.until("stopped")
	if e := r.status().History[0]; e.Action != "stop" || e.Detail != api.Crashed {
		t.Errorf("it is remembered as %+v", e)
	}
}

// holdExit makes the next Java that ends wait, before it is collected, until release is
// closed. exited is closed when it is there. If known, this service knows by then that
// Java has ended; if not, Java has ended and nothing here knows it yet.
func (m *machine) holdExit(known bool) (exited, release chan struct{}) {
	exited, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	m.o.exited = func(k bool) {
		if k == known {
			once.Do(func() { close(exited); <-release })
		}
	}
	return exited, release
}

// releaseAtKill closes release once a Kill has found Java as it was held, and waits to see
// it end. It goes before the boot.
func (m *machine) releaseAtKill(release chan struct{}) {
	m.o.killing = func() { close(release) }
}

// A force right after a crash, noticed or not, leaves Minecraft stopped: the crash counts
// and the history says who kept it stopped.
func TestForceAfterACrash(t *testing.T) {
	t.Parallel()
	for _, known := range []bool{false, true} {
		t.Run(fmt.Sprint(known), func(t *testing.T) { t.Parallel(); forceAfterACrash(t, known) })
	}
}

func forceAfterACrash(t *testing.T, known bool) {
	{
		m := newMachine(t)
		m.install()
		exited, release := m.holdExit(known)
		m.releaseAtKill(release)
		r := m.boot()
		r.until("running")
		_, err := r.Command(t.Context(), "crash")
		must(t, err)
		<-exited
		k, err := r.Client.Kill(t.Context(), api.KillOptions{Started: r.status().Started})
		if err != nil || k.Outcome != api.Crashed {
			t.Errorf("known %v: %+v %v", known, k, err)
		}
		r.until("stopped")
		st, saved := r.status(), m.state().Get()
		if len(st.History) == 0 || st.History[0].Action != "stop" || st.History[0].Detail != api.Crashed {
			t.Errorf("known %v: it is remembered as %+v", known, st.History)
		}
		if len(saved.Crashes) != 1 || !saved.StoppedOnPurpose || st.Reason.Key != "supervisor.crashed" {
			t.Errorf("known %v: %+v %+v", known, saved, st.Reason)
		}
	}
}

// When Java is not seen to end in time, nobody is told that it was or was not forced:
// it is not known, and the history says so.
func TestKillThatIsNotSeen(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	_, release := m.holdExit(true)
	m.o.killSeen = 100 * time.Millisecond
	r := m.boot()
	r.until("running")
	k, err := r.Client.Kill(t.Context(), api.KillOptions{Started: r.status().Started})
	close(release)
	if err != nil || k.Outcome != api.Unseen {
		t.Errorf("%+v %v", k, err)
	}
	r.until("stopped")
	if h := r.status().History; len(h) == 0 || h[0].Action != "kill" || h[0].Detail != api.Unseen {
		t.Errorf("it is remembered as %+v", h)
	}
}

// A force that replaces a restart keeps Minecraft stopped also if Java had just ended by
// itself, noticed or not, and the history says who did it.
func TestForceAfterTheRestartsJavaEnded(t *testing.T) {
	t.Parallel()
	for _, known := range []bool{false, true} {
		t.Run(fmt.Sprint(known), func(t *testing.T) { t.Parallel(); forceAfterTheRestartsJavaEnded(t, known) })
	}
}

func forceAfterTheRestartsJavaEnded(t *testing.T, known bool) {
	m := newMachine(t)
	m.install()
	exited, release := m.holdExit(known)
	m.releaseAtKill(release)
	r := m.boot()
	r.until("running")
	restarted := make(chan error, 1)
	go func() { restarted <- r.Restart(t.Context(), api.StopOptions{Now: true}) }()
	select {
	case <-exited:
	case err := <-restarted:
		t.Fatalf("the restart ended before Java did: %v", err)
	}
	k, err := r.Client.Kill(t.Context(), api.KillOptions{Started: r.status().Started})
	if err != nil || k.Outcome != api.Ended {
		t.Errorf("%+v %v", k, err)
	}
	wantKey(t, <-restarted, "daemon.replaced")
	r.until("stopped")
	if st := r.status(); len(st.History) != 2 || st.History[0].Action != "stop" || st.History[1].Action != "restart" || !m.state().Get().StoppedOnPurpose {
		t.Errorf("%+v %+v", st.History, m.state().Get())
	}
}

// A force between the halves of a restart finds no Java to end: it says that Minecraft had
// ended, keeps it stopped, and the restart launches nothing.
func TestKillBetweenRestartHalves(t *testing.T) {
	t.Parallel()
	m, r := warned(t, forEver)
	m.fake("slow", "2s") // a launch would be seen starting
	seen := r.status().Started
	op, err := r.d.ops.begin(opRestart, asker{user: "luis"})
	must(t, err)
	must(t, r.d.sup.HaltThen(op.ctx, func() { r.d.record("luis", opRestart, "") }))
	launched := filepath.Join(m.p.ServerDir, "inherited.txt") // every Java writes it
	must(t, os.Remove(launched))
	ended := make(chan error, 1)
	go func() {
		defer r.d.ops.end(op)
		<-op.ctx.Done()
		ended <- r.d.outcome(op, r.d.startAgain(op, nil))
	}()
	t.Cleanup(func() { op.cancel(nil) })
	if st := r.status(); st.Phase != "stopped" || st.Operation == nil || st.Operation.Name != opRestart {
		t.Fatalf("not between the halves: %+v", st)
	}

	in, err := json.Marshal(api.KillOptions{Started: seen})
	must(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://mcsctl/v1/kill", bytes.NewReader(in))
	must(t, err)
	req.Header.Set("Mcsctl-Protocol", strconv.Itoa(api.Protocol))
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", m.p.Socket)
	}}
	resp, err := tr.RoundTrip(req)
	must(t, err)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	must(t, err)
	if got := strings.TrimSpace(string(body)); resp.StatusCode != http.StatusOK || got != `{"outcome":"ended"}` {
		t.Errorf("%d %s", resp.StatusCode, got)
	}

	wantKey(t, <-ended, "daemon.replaced")
	r.free()
	st := r.status()
	if st.Phase != "stopped" || !st.Started.Equal(seen) && !st.Started.IsZero() || !m.state().Get().StoppedOnPurpose {
		t.Errorf("%+v", st)
	}
	if h := st.History; len(h) != 2 || h[0].Action != opStop || h[0].User != me(t) || h[1].Action != opRestart {
		t.Errorf("%+v", h)
	}
	if _, err := os.Stat(launched); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Java was launched again: %v", err)
	}
}

// While the service shuts down, a force that finds a crash keeps nothing stopped: Minecraft
// starts at the next boot, and the history does not say otherwise.
func TestForceAfterACrashWhileTheServiceShutsDown(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	exited, release := m.holdExit(true)
	m.releaseAtKill(release)
	r := m.boot()
	r.until("running")
	_, err := r.Command(t.Context(), "crash")
	must(t, err)
	<-exited
	go r.d.sup.Shutdown(context.Background())
	eventually(t, "it shuts down", func() bool { return errors.Is(r.d.sup.Start(t.Context()), supervisor.ErrShuttingDown) })
	k, err := r.Client.Kill(t.Context(), api.KillOptions{Started: r.status().Started})
	if err != nil || k.Outcome != api.Crashed {
		t.Errorf("%+v %v", k, err)
	}
	r.until("stopped")
	if h := r.status().History; len(h) > 0 && h[0].Action == "stop" {
		t.Errorf("it is remembered as %+v", h)
	}
	if m.state().Get().StoppedOnPurpose {
		t.Error("it was kept stopped")
	}
}

// A restart that is refused because the service is shutting down is not in the history.
func TestRestartWhileTheServiceShutsDown(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.fake("slow-stop", "2s")
	r := m.boot()
	r.until("running")
	go r.d.sup.Shutdown(context.Background())
	r.until("stopping")
	wantKey(t, r.Restart(t.Context(), api.StopOptions{Now: true}), "supervisor.shutting_down")
	if h := r.status().History; len(h) > 0 && h[0].Action == "restart" {
		t.Errorf("it is remembered as %+v", h)
	}
}

func TestStopThatTakesTooLong(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig("[server]\nstop_timeout = \"1s\"\n")
	m.fake("ignore-stop", "")
	r := m.boot()
	r.until("running")
	restarted := make(chan error, 1)
	go func() { restarted <- r.Restart(t.Context(), api.StopOptions{}) }()
	r.until("stopping")
	wantKey(t, r.Start(t.Context()), "daemon.busy_restart")
	wantKey(t, <-restarted, "daemon.restart_late")
	if st := r.status(); st.Phase != "stopping" || !st.StopOverdue {
		t.Errorf("%+v", st)
	}
	if m.state().Get().StoppedOnPurpose {
		t.Error("a restart was remembered as a stop")
	}
	wantKey(t, r.Stop(t.Context(), api.StopOptions{}), "supervisor.stop_timeout")
	must(t, r.Kill(t.Context(), api.KillOptions{Started: r.status().Started}))
	r.until("stopped")
	if r.status().StopOverdue {
		t.Error("it has stopped and it is still late")
	}

	// The next stop has not taken too long yet.
	must(t, r.Start(t.Context()))
	m.writeConfig("[server]\nstop_timeout = \"1000s\"\n")
	go r.Stop(context.Background(), api.StopOptions{})
	r.until("stopping")
	if r.status().StopOverdue {
		t.Error("it is late from the start")
	}
	must(t, r.Kill(t.Context(), api.KillOptions{Started: r.status().Started}))
	r.until("stopped")
}

// What a person agrees to is to end one Minecraft, not the one that comes after it.
func TestForceIsForOneRun(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.fake("ignore-stop", "")
	r := m.boot()
	seen := r.until("running")
	_, err := r.d.sup.KillIf(anyRun, nil)
	must(t, err)
	r.until("stopped")
	wantKey(t, r.Kill(t.Context(), api.KillOptions{Started: seen.Started}), "supervisor.not_running")
	must(t, r.Start(t.Context()))
	before := r.d.sup.Snapshot()
	for _, other := range []time.Time{seen.Started, {}, r.status().Since} {
		wantKey(t, r.Kill(t.Context(), api.KillOptions{Started: other}), "daemon.other_run")
	}
	if s := r.d.sup.Snapshot(); s.PID != before.PID || s.Phase != supervisor.Running {
		t.Errorf("the new one is %+v", s)
	}
	for _, e := range r.status().History {
		if e.Action == "kill" {
			t.Errorf("recorded what was not done: %+v", e)
		}
	}
	if k, err := r.Client.Kill(t.Context(), api.KillOptions{Started: r.status().Started}); err != nil || k.Outcome != api.Forced {
		t.Errorf("%+v %v", k, err)
	}
	r.until("stopped")
	if e := r.status().History[0]; e.Action != "kill" {
		t.Errorf("it is remembered as %+v", e)
	}
}

// In any phase, and it is the same run in all of them. Nobody wants it back.
func TestForceInEveryPhase(t *testing.T) {
	t.Parallel()
	for phase, mode := range map[string]string{"starting": "slow", "running": "", "stopping": "ignore-stop"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.install()
			m.saveState(stoppedNow(t))
			m.o.restartDelay = 50 * time.Millisecond
			m.fake(mode, "2s") // of mode slow, or that phase would be too short to be seen
			r := m.boot()
			started := make(chan error, 1)
			go func() { started <- r.Start(t.Context()) }()
			eventually(t, "there is a Java", func() bool { return !r.status().Started.IsZero() })
			run := r.status().Started
			if phase != "starting" {
				must(t, <-started)
			}
			if phase == "stopping" {
				go r.Stop(context.Background(), api.StopOptions{})
			}
			if st := r.until(phase); !st.Started.Equal(run) || st.StopOverdue {
				t.Errorf("another run: %v, %+v", run, st)
			}
			must(t, r.Kill(t.Context(), api.KillOptions{Started: run}))
			r.until("stopped")
			time.Sleep(3 * m.o.restartDelay)
			if st := r.status(); st.Phase != "stopped" || st.Reason.Key != "" || !st.Started.IsZero() {
				t.Errorf("afterwards: %+v", st)
			}
			if st := m.state().Get(); !st.StoppedOnPurpose || len(st.Crashes) != 0 {
				t.Errorf("saved %+v", st)
			}
			if e := r.status().History[0]; e.Action != "kill" || e.User != me(t) {
				t.Errorf("recorded %+v", e)
			}
		})
	}
}

func TestStopDuringRestartWins(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.fake("ignore-stop", "")
	r := m.boot()
	r.until("running")
	restarted, stopped := make(chan error, 1), make(chan error, 1)
	go func() { restarted <- r.Restart(t.Context(), api.StopOptions{}) }()
	r.until("stopping")
	if m.state().Get().StoppedOnPurpose {
		t.Error("a restart was remembered as a stop")
	}
	go func() { stopped <- r.Stop(t.Context(), api.StopOptions{}) }()
	wantKey(t, <-restarted, "daemon.replaced")
	// At once: the service could die before Minecraft ends.
	eventually(t, "the stop is remembered", func() bool { return m.state().Get().StoppedOnPurpose })
	kill(t, r.d.sup.Snapshot().PID, syscall.SIGTERM)
	must(t, <-stopped)
	if st := r.status(); st.Phase != "stopped" {
		t.Errorf("%+v", st)
	}
}

func TestRestartWithAFailedSecondHalf(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	m.fake("port-in-use", "")
	wantKey(t, r.Restart(t.Context(), api.StopOptions{}), "supervisor.port_in_use")
	if m.state().Get().StoppedOnPurpose {
		t.Error("a restart was remembered as a stop")
	}
	r.shutdown()
	m.fake("", "")
	m.boot().until("running")
}

// A stop can come at any moment of a start, and it must win.
func TestStopWinsOverStart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	r := m.boot()
	for range 20 {
		started := make(chan error, 1)
		go func() { started <- r.Start(t.Context()) }()
		eventually(t, "the start", func() bool {
			select {
			case err := <-started:
				started <- err
				return true
			default:
				return r.d.ops.current() != ""
			}
		})
		must(t, r.Stop(t.Context(), api.StopOptions{})) // it ends the start: it is not already stopped
		<-started
		if st := r.status(); st.Phase != "stopped" {
			t.Fatalf("%+v", st)
		}
		if h := m.state().Get().History; len(h) < 2 || h[0].Action != "stop" || h[1].Action != "start" {
			t.Fatalf("history %+v", h)
		}
	}
}

func TestShutdownSavesAndStartsNextTime(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	r.shutdown()
	if _, err := os.Stat(filepath.Join(m.p.ServerDir, "saved.txt")); err != nil {
		t.Errorf("Minecraft did not save: %v", err)
	}
	if st := m.state().Get(); st.StoppedOnPurpose || len(st.Crashes) != 0 {
		t.Errorf("%+v", st)
	}
	if _, err := r.Status(t.Context()); !errors.Is(err, api.ErrNoDaemon) {
		t.Errorf("after the end: %v", err)
	}
	m.boot().until("running")
}

// Whoever asked for a restart wants the server to run in the end.
func TestShutdownDuringRestart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.fake("ignore-stop", "")
	r := m.boot()
	r.until("running")
	restarted := make(chan error, 1)
	go func() { restarted <- r.Restart(t.Context(), api.StopOptions{}) }()
	r.until("stopping")
	r.shutdown()
	wantKey(t, <-restarted, "supervisor.shutting_down")
	m.fake("", "")
	m.boot().until("running")
}

func TestShutdownAnswersWhoeverWaits(t *testing.T) {
	t.Parallel()
	_, r, started := waiting(t)
	r.shutdown()
	wantKey(t, <-started, "supervisor.shutting_down")
}

// The start can see that the server stopped before it sees why: it was cut short.
func TestACutStartSaysWhy(t *testing.T) {
	r := newMachine(t).boot()
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(supervisor.ErrShuttingDown)
	op := &operation{name: opStart, ctx: ctx}
	wantKey(t, r.d.outcome(op, supervisor.ErrStartCancelled), "supervisor.shutting_down")
	r.shutdown()
}

func TestShutdownDoesNotWaitForever(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig("[server]\nstop_timeout = \"1s\"\n")
	m.fake("ignore-all", "")
	r := m.boot()
	r.until("running")
	r.shutdown()
	if !strings.Contains(m.logged(), "still") {
		t.Errorf("log:\n%s", m.logged())
	}
}

// In series: NOTIFY_SOCKET is in the environment of the process.
func TestNotify(t *testing.T) {
	names := []string{""}
	// The kernel of GitHub's runners often stalls in a write to an abstract socket.
	if runtime.GOOS == "linux" && os.Getenv("CI") == "" {
		names = append(names, "@mcsctl-test-"+strconv.Itoa(os.Getpid()))
	}
	for _, name := range names {
		m := newMachine(t)
		if name == "" {
			name = filepath.Join(filepath.Dir(m.p.StateDir), "n")
		}
		l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: name, Net: "unixgram"})
		must(t, err)
		defer l.Close()
		l.SetReadDeadline(time.Now().Add(patience))
		read := func() string {
			b := make([]byte, 100)
			n, err := l.Read(b)
			if errors.Is(err, os.ErrDeadlineExceeded) {
				testutil.Stuck(t, "the notification")
			}
			must(t, err)
			return string(b[:n])
		}
		t.Setenv("NOTIFY_SOCKET", name)
		m.writeConfig("[server]\nstop_timeout = \"1000s\"\n")
		r := m.boot() // without a server, so READY cannot depend on it
		if got := read(); got != "READY=1" {
			t.Errorf("got %q", got)
		}
		r.status()
		r.stop()
		// 1000 s to stop, 15 s of our own and 10 s of margin.
		if got := read(); got != "STOPPING=1\nEXTEND_TIMEOUT_USEC=1027000000" {
			t.Errorf("got %q", got)
		}
		r.shutdown()

		// A short limit is for the persons who wait, not for the machine.
		m.writeConfig("[server]\nstop_timeout = \"1s\"\n")
		m.o.leastToSave = leastToSave
		r = m.boot()
		if got := read(); got != "READY=1" {
			t.Errorf("got %q", got)
		}
		r.stop()
		if got := read(); got != "STOPPING=1\nEXTEND_TIMEOUT_USEC=327000000" {
			t.Errorf("got %q", got)
		}
		r.shutdown()
	}
}

// The limit is shorter than what the world needs, and at the end of this one there is a
// SIGKILL.
func TestShutdownGivesMoreTimeThanAStop(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig("[server]\nstop_timeout = \"1s\"\n")
	m.o.leastToSave = leastToSave
	m.fake("slow-stop", "2s")
	r := m.boot()
	r.until("running")
	r.shutdown()
	if _, err := os.Stat(filepath.Join(m.p.ServerDir, "saved.txt")); err != nil {
		t.Errorf("Minecraft did not save: %v\n%s", err, m.logged())
	}
	if strings.Contains(m.logged(), "still") {
		t.Errorf("it did not wait:\n%s", m.logged())
	}
}

func TestPanicInHandlerKeepsServer(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	var explode atomic.Bool
	m.o.now = func() time.Time {
		// In the handler: the supervisor uses this clock too, but never in a handler of its own.
		if pc, _, _, ok := runtime.Caller(1); ok && strings.Contains(runtime.FuncForPC(pc).Name(), "/internal/daemon.") && explode.Swap(false) {
			panic("boom")
		}
		return time.Now()
	}
	r := m.boot()
	r.until("running")
	pid := r.d.sup.Snapshot().PID
	explode.Store(true)
	_, err := r.Command(t.Context(), "list")
	var e *api.Error
	if !errors.As(err, &e) || e.Code != 500 {
		t.Errorf("got %#v", err)
	}
	if got := r.d.sup.Snapshot().PID; got != pid || r.status().Phase != "running" {
		t.Errorf("pid %d, want %d: %+v", got, pid, r.status())
	}
	explode.Store(true) // when the stop has been accepted and is noted
	wantKey(t, r.Stop(t.Context(), api.StopOptions{}), "api.internal")
	if !strings.Contains(m.logged(), "boom") {
		t.Error("the panic is not in the log")
	}
	// The operation that failed is over. Minecraft may have stopped by now.
	if err := r.Stop(t.Context(), api.StopOptions{}); err != nil && err != api.ErrAlreadyStopped {
		t.Errorf("got %v", err)
	}
}

// In series: it counts the files and goroutines of the whole process.
func TestNothingIsLeftOpen(t *testing.T) {
	m := newMachine(t)
	m.install()
	open := func() int {
		entries, err := os.ReadDir("/dev/fd")
		must(t, err)
		return len(entries)
	}
	cycle := func() {
		r := m.boot()
		r.until("running")
		r.shutdown()
	}
	cycle()
	files, routines := open(), runtime.NumGoroutine()
	for range 5 {
		cycle()
	}
	eventually(t, "everything closed", func() bool { return open() <= files && runtime.NumGoroutine() <= routines })
}

// changes returns what the log says about the phases of Minecraft.
func (m *machine) changes() []string {
	var all []string
	for _, l := range strings.Split(m.logged(), "\n") {
		if text, ok := strings.CutPrefix(l, "minecraft: "); ok {
			all = append(all, text)
		}
	}
	return all
}

func TestLogHasCrashAndRestart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.restartDelay = time.Millisecond
	m.install()
	r := m.boot()
	r.until("running")
	first := r.d.sup.Snapshot().PID
	must(t, r.d.sup.Send("crash"))
	var second int
	eventually(t, "another process running", func() bool {
		s := r.d.sup.Snapshot()
		second = s.PID
		return second != 0 && second != first && s.Phase == "running"
	})
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	r.shutdown()
	want := []string{
		"starting",
		fmt.Sprintf("running, PID %d", first),
		"starting: Minecraft exited unexpectedly (exit status 1)",
		fmt.Sprintf("running, PID %d", second),
		fmt.Sprintf("stopping, PID %d", second),
		"stopped",
	}
	if got := m.changes(); !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// slowLog takes its time, as a busy disk does.
type slowLog struct{ io.Writer }

func (w slowLog) Write(p []byte) (int, error) {
	time.Sleep(50 * time.Millisecond)
	return w.Writer.Write(p)
}

func TestLogHasTheEndOfAShutdown(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	r.d.log.SetOutput(slowLog{m.o.stderr})
	r.shutdown()
	if got := m.changes(); len(got) == 0 || got[len(got)-1] != "stopped" {
		t.Errorf("got %q", got)
	}
}

func TestChangeIsOneLine(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	d := &daemon{log: newLog(&out), sup: supervisor.New(supervisor.Options{})}
	d.logChange(supervisor.Snapshot{Phase: supervisor.Failed, Reason: message("supervisor.mods", "a\nb\x1b[2J")})
	if got, want := out.String(), "minecraft: failed: some mods cannot be loaded: a b [2J\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestNothingForgesTheLog(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	l := newLog(&out)
	l.Printf("failed: %s", "x\nstop by root\r\x1b[31m\u009b\u2028\u202e")
	l.Print("plain ñ 👍\n")
	if got, want := out.String(), "failed: x stop by root  [31m   \nplain ñ 👍\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// Through an operation, with the name of a mod.
	m := newMachine(t)
	m.o.loaders = installer{m.down, func(loader.Release) error {
		os.Remove(filepath.Join(m.p.ServerDir, "mcsctl.json"))
		return i18n.NewError(nil, "loader.io", "x\nstop by root", "y")
	}}
	if _, err := m.boot().setup(request()); err == nil {
		t.Error("no error")
	}
	if log := m.logged(); strings.Contains(log, "\nstop by root") || !strings.Contains(log, "x stop by root") {
		t.Errorf("log:\n%s", log)
	}
}

func TestCancelledOperationsAreExplainedInTheLog(t *testing.T) {
	t.Parallel()
	m, r, started := waiting(t)
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	<-started
	if log := m.logged(); !strings.Contains(log, "start failed: "+me(t)+" stopped the server") || strings.Contains(log, "context canceled") {
		t.Errorf("log:\n%s", log)
	}
}

func TestProblemsAtStartAreLogged(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mcsctl.json"), []byte("{"), 0o644))
	m.writeConfig("[server]\nmemory = \"lots\"\n")
	must(t, os.MkdirAll(m.p.StateDir, 0o755))
	must(t, os.WriteFile(filepath.Join(m.p.StateDir, "config.last.toml"), []byte("[server]\nmemory = 5\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(m.p.StateDir, "state.json"), []byte("{"), 0o644))
	m.boot()
	for _, want := range []string{"mcsctl.json", "server.memory must be a size", "config.last.toml", "the saved state was damaged"} {
		if n := strings.Count(m.logged(), want); n != 1 {
			t.Errorf("%q is %d times in the log:\n%s", want, n, m.logged())
		}
	}

	// Later changes of the problem, once each.
	m.writeConfig("[logs]\nkeep_days = -1\n")
	eventually(t, "the second problem", func() bool { return strings.Contains(m.logged(), "logs.keep_days must be") })
	m.writeConfig("# touched\n[logs]\nkeep_days = -1\n") // another content, the same problem
	m.writeConfig("[logs]\nkeep_days = 1\n")
	eventually(t, "no problem", func() bool { return strings.Contains(m.logged(), "the settings are valid again") })
	for _, text := range []string{"server.memory must be", "logs.keep_days must be", "valid again"} {
		if n := strings.Count(m.logged(), text); n != 1 {
			t.Errorf("%q is %d times in the log:\n%s", text, n, m.logged())
		}
	}
}

func TestNothingToReportAtStart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	must(t, os.MkdirAll(filepath.Dir(m.p.Config), 0o755))
	m.boot().status()
	if log := m.logged(); log != "" {
		t.Errorf("log:\n%s", log)
	}
}

func TestAPIServesAgainAfterAPanic(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	var explode atomic.Bool
	m.prepare = func(d *daemon) {
		original := d.http.ConnContext // it runs in the goroutine that accepts
		d.http.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
			if explode.Swap(false) {
				c.Close()
				panic("boom")
			}
			return original(ctx, c)
		}
	}
	r := m.boot()
	r.until("running")
	before := r.d.sup.Snapshot().PID
	explode.Store(true)
	if _, err := r.Status(t.Context()); err == nil {
		t.Error("the panic did not happen")
	}
	r.status()
	if after := r.d.sup.Snapshot().PID; after != before {
		t.Errorf("Minecraft had PID %d and now %d", before, after)
	}
	if log := m.logged(); !strings.Contains(log, "boom") || !strings.Contains(log, "the API stopped") {
		t.Errorf("log:\n%s", log)
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, config, state string
		want                []string
	}{
		{"nothing yet", "", "", nil},
		{"valid", "[server]\nmemory = \"1G\"\n", `{"stopped_on_purpose": true}`, nil},
		{"bad config", "[server]\nmemory = 5\n", "", []string{"config.invalid"}},
		{"bad state", "", "{", []string{"daemon.bad_state"}},
		{"null state", "", "null", []string{"daemon.bad_state"}},
		{"both", "[server]\nmemory = 5\n", "{", []string{"config.invalid", "daemon.bad_state"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newMachine(t)
			m.install()
			if tt.config != "" {
				m.writeConfig(tt.config)
			}
			if tt.state != "" {
				must(t, os.MkdirAll(m.p.StateDir, 0o755))
				must(t, os.WriteFile(filepath.Join(m.p.StateDir, "state.json"), []byte(tt.state), 0o644))
			}
			root := filepath.Dir(m.p.ServerDir)
			before := tree(t, root)
			wantKey(t, check(m.p, 1000, io.Discard, io.Discard), tt.want...)
			if after := tree(t, root); !maps.Equal(before, after) {
				t.Error("something changed")
			}
		})
	}
}

func TestMemorySizes(t *testing.T) {
	t.Parallel()
	for total, want := range map[uint64]string{
		0: "1G", 1 << 30: "1G", 3 << 30: "1G", 4 << 30: "2G", 8 << 30: "6G", 16 << 30: "14G",
		3<<30 + 512<<20 + 12345: "1536M",
	} {
		got := memoryFor(total)
		if got != want || !config.ValidMemory(got) {
			t.Errorf("%d: %s, want %s", total, got, want)
		}
	}
	for s, want := range map[string]uint64{"512M": 512 << 20, "6G": 6 << 30, "": 0, "99999999999999999999G": 0} {
		if got := memoryBytes(s); got != want {
			t.Errorf("%q: %d, want %d", s, got, want)
		}
	}
	if total, err := totalMemory(); err != nil || total < 256<<20 {
		t.Errorf("this machine has %d bytes, %v", total, err)
	}
}

func TestLongCommandsAreCutInHistory(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	if _, err := r.Command(t.Context(), "say "+strings.Repeat("ñ", 5000)); err != nil {
		t.Fatal(err)
	}
	if d := m.state().Get().History[0].Detail; len([]rune(d)) > 250 || !strings.HasPrefix(d, "say ññ") {
		t.Errorf("%d runes", len([]rune(d)))
	}
}

func message(key string, args ...string) i18n.Message { return i18n.Message{Key: key, Args: args} }

// The file cannot be followed yet, so only the first look can tell.
func TestConfigProblemWithoutAFolderIsLogged(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	must(t, os.MkdirAll(m.p.StateDir, 0o755))
	must(t, os.WriteFile(filepath.Join(m.p.StateDir, "config.last.toml"), []byte("[server]\nmemory = 5\n"), 0o644))
	m.boot().status()
	if !strings.Contains(m.logged(), "using defaults") {
		t.Errorf("log:\n%s", m.logged())
	}
}

func TestCommandRepliesLeaveOutWhatMinecraftSaysByItself(t *testing.T) {
	t.Parallel()
	for _, paper := range []bool{false, true} {
		m := newMachine(t)
		if paper {
			m.installPaper()
		} else {
			m.install()
		}
		r := m.boot()
		r.until("running")
		ctx, cancel := context.WithTimeout(t.Context(), patience)
		lines, err := r.Command(ctx, "noisy Added Canario0 to the whitelist")
		must(t, err)
		if len(lines) != 1 || !strings.HasSuffix(lines[0], "]: Added Canario0 to the whitelist") {
			t.Errorf("paper %v: got %q", paper, lines)
		}
		// Better nothing than something that is not the answer.
		lines, err = r.Command(ctx, "noise")
		cancel()
		must(t, err)
		if len(lines) != 0 {
			t.Errorf("paper %v: got %q", paper, lines)
		}
	}
}

// A stack trace of another thread is not in the reply, and the lines that follow a line
// of the answer are.
func TestCommandRepliesLeaveOutAStackTraceOfAnotherThread(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	lines, err := r.Command(t.Context(), "trace Made Ana a server operator")
	must(t, err)
	if len(lines) != 2 || !strings.HasSuffix(lines[0], "]: Made Ana a server operator") || lines[1] != "and a second line of it" {
		t.Errorf("got %q", lines)
	}
}
