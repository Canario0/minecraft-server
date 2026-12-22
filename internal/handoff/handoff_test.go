// SPDX-License-Identifier: GPL-3.0-only

package handoff

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Canario0/minecraft-server/internal/testutil"
)

type report struct {
	Version      string
	PID          int
	ChildPID     int
	JoinedLine   string
	FirstLine    string
	Hops         int
	NotifySocket string
	Leaked       []string
	ChildExit    int
	ChildrenDie  bool

	SocketReply string `json:"-"` // what the test's own client got back
}

func require(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func buildRelay(t *testing.T, version string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "relay-"+version)
	cmd := exec.Command("go", "build", "-buildvcs=false", "-ldflags", "-X main.version="+version, "-o", bin, "./testdata/relay")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	require(t, err == nil, "build relay: %v\n%s", err, out)
	return bin
}

type relay struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.Writer
	out    *json.Decoder
	socket string
}

func startRelay(t *testing.T, bin string) (*relay, report) {
	t.Helper()
	// t.TempDir is too long for a socket path on macOS.
	dir, err := os.MkdirTemp("", "relay")
	require(t, err == nil, "temp dir: %v", err)
	t.Cleanup(func() { os.RemoveAll(dir) })

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	r := &relay{t: t, socket: filepath.Join(dir, "s")}
	r.cmd = exec.CommandContext(ctx, bin, r.socket)
	r.cmd.Env = append(os.Environ(), "NOTIFY_SOCKET=/run/notify")
	r.cmd.Stderr = os.Stderr
	r.stdin, err = r.cmd.StdinPipe()
	require(t, err == nil, "stdin: %v", err)
	stdout, err := r.cmd.StdoutPipe()
	require(t, err == nil, "stdout: %v", err)
	r.out = json.NewDecoder(stdout)
	require(t, r.cmd.Start() == nil, "start relay")
	testutil.Guard(t, r.cmd.Process.Pid, dir)
	return r, r.next()
}

func (r *relay) next() report {
	r.t.Helper()
	var rep report
	err := r.out.Decode(&rep)
	require(r.t, err == nil, "read report: %v", err)
	return rep
}

func (r *relay) send(line string) {
	r.t.Helper()
	_, err := io.WriteString(r.stdin, line+"\n")
	require(r.t, err == nil, "send %q: %v", line, err)
}

// handoff replaces the relay while a client is already connected to its socket
// and nobody has accepted it yet.
func (r *relay) handoff(bin string) report {
	r.t.Helper()
	conn, err := net.Dial("unix", r.socket)
	require(r.t, err == nil, "dial: %v", err)
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	_, err = io.WriteString(conn, "hello\n")
	require(r.t, err == nil, "write to socket: %v", err)

	r.send("exec " + bin)
	rep := r.next()
	reply, err := bufio.NewReader(conn).ReadString('\n')
	require(r.t, err == nil, "read from socket: %v", err)
	rep.SocketReply = strings.TrimSpace(reply)
	return rep
}

func (r *relay) stop() report {
	r.t.Helper()
	r.send("stop")
	rep := r.next()
	err := r.cmd.Wait()
	require(r.t, err == nil, "relay exit: %v", err)
	return rep
}

func checkHandoff(t *testing.T, before, after report) {
	t.Helper()
	require(t, before.PID == after.PID && before.ChildPID == after.ChildPID, "pids changed: %+v -> %+v", before, after)
	require(t, after.FirstLine == "got in-flight", "first line = %q", after.FirstLine)
	require(t, after.JoinedLine == "got split-line", "joined line = %q", after.JoinedLine)
	require(t, after.SocketReply == "hello", "socket reply = %q", after.SocketReply)
	require(t, after.Hops == before.Hops+1, "hops = %d after %d", after.Hops, before.Hops)
	require(t, after.NotifySocket == "/run/notify", "NOTIFY_SOCKET = %q", after.NotifySocket)
	require(t, len(after.Leaked) == 0, "would leak into children: %v", after.Leaked)
	require(t, after.ChildrenDie, "its children ignore SIGTERM")
}

func TestExecKeepsChild(t *testing.T) {
	v1, v2 := buildRelay(t, "v1"), buildRelay(t, "v2")
	r, before := startRelay(t, v1)
	after := r.handoff(v2)

	require(t, before.Version == "v1" && after.Version == "v2", "versions: %s -> %s", before.Version, after.Version)
	checkHandoff(t, before, after)
	after = r.stop()
	require(t, after.ChildExit == 7, "child exit = %d", after.ChildExit)
}

func TestExecRepeated(t *testing.T) {
	bins := []string{buildRelay(t, "v1"), buildRelay(t, "v2")}
	r, before := startRelay(t, bins[0])
	for i := 1; i <= 10; i++ {
		after := r.handoff(bins[i%2])
		checkHandoff(t, before, after)
		before = after
	}
	last := r.stop()
	require(t, last.Hops == 10 && last.ChildExit == 7, "last report: %+v", last)
}

func TestExecFailureLeavesProcessUsable(t *testing.T) {
	pr, pw, err := os.Pipe()
	require(t, err == nil, "pipe: %v", err)
	defer pr.Close()
	defer pw.Close()
	env := os.Environ()

	err = Exec(filepath.Join(t.TempDir(), "missing"), nil, map[string]*os.File{"stdin": pw, "stdout": pr}, Payload{}, nil)
	require(t, errors.Is(err, fs.ErrNotExist), "err = %v", err)
	require(t, slices.Equal(env, os.Environ()), "environment changed")
	for _, f := range []*os.File{pr, pw} {
		require(t, closesOnExec(t, f), "descriptor left inheritable")
	}
	// Deadlines only work while the descriptor is still in non-blocking mode.
	err = pr.SetReadDeadline(time.Now().Add(time.Second))
	require(t, err == nil, "deadline: %v", err)
	_, err = pw.Write([]byte("x"))
	require(t, err == nil, "write: %v", err)
	_, err = pr.Read(make([]byte, 1))
	require(t, err == nil, "read: %v", err)
}

func TestExecRejectsClosedFile(t *testing.T) {
	pr, pw, err := os.Pipe()
	require(t, err == nil, "pipe: %v", err)
	defer pr.Close()
	pw.Close()

	err = Exec("/bin/sh", nil, map[string]*os.File{"stdin": pw, "stdout": pr}, Payload{}, nil)
	require(t, err != nil && strings.Contains(err.Error(), "keep stdin open"), "err = %v", err)
	require(t, closesOnExec(t, pr), "descriptor left inheritable")
}

func TestExecRejectsOversizedPending(t *testing.T) {
	err := Exec(filepath.Join(t.TempDir(), "missing"), nil, nil, Payload{Pending: make([]byte, maxPending+1)}, nil)
	require(t, err != nil && !errors.Is(err, fs.ErrNotExist), "err = %v", err)
	err = Exec(filepath.Join(t.TempDir(), "missing"), nil, nil, Payload{Pending: make([]byte, maxPending)}, nil)
	require(t, errors.Is(err, fs.ErrNotExist), "err = %v", err)
}

func TestInheritedWithoutHandoff(t *testing.T) {
	p, files, err := Inherited()
	require(t, p == nil && files == nil && err == nil, "got %v, %v, %v", p, files, err)
}

// What the process was started with does not go to its children, with or without a
// handoff: it may be anything that its parent left open.
func TestInheritedKeepsTheRestToItself(t *testing.T) {
	if os.Getenv("HANDOFF_TEST_CHILD") != "" {
		Inherited()
		flags, err := unix.FcntlInt(3, unix.F_GETFD, 0)
		fmt.Print(err == nil && flags&unix.FD_CLOEXEC != 0)
		os.Exit(0)
	}
	f, err := os.Open(os.DevNull)
	require(t, err == nil, "open: %v", err)
	defer f.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestInheritedKeepsTheRestToItself$")
	cmd.Env = append(os.Environ(), "HANDOFF_TEST_CHILD=1")
	cmd.ExtraFiles = []*os.File{f}
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	require(t, err == nil && string(out) == "true", "the child would pass on what it got: %q %v", out, err)
}

func TestInheritedRejectsBadPayload(t *testing.T) {
	for _, v := range []string{"", "not json", `{"files":{"stdin":99999}}`, `{"files":3,"child_pid":7}`} {
		t.Setenv(envVar, v)
		p, files, err := Inherited()
		require(t, p != nil && len(files) == 0 && err != nil, "%q: got %v, %v, %v", v, p, files, err)
		_, set := os.LookupEnv(envVar)
		require(t, !set, "%q: variable still set", v)
	}
}

func writeScript(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mcsctl")
	err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), mode)
	require(t, err == nil, "write script: %v", err)
	return path
}

func TestCheckAcceptsWorkingBinary(t *testing.T) {
	p := Payload{ChildPID: 7, Files: map[string]uintptr{"lock": 0}, Data: json.RawMessage(`{"a":1}`)}
	script := `[ "$*" = "serve --check" ] && [ "$MCSCTL_HANDOFF_CHECK" = '{"files":{"lock":0},"child_pid":7,"guard_pid":0,"pending":null,"data":{"a":1}}' ] &&
		[ -z "${MCSCTL_HANDOFF+x}" ] && echo noise >&2 && echo "mcsctl: handoff accepted"`
	err := Check(t.Context(), writeScript(t, script, 0o755), p)
	require(t, err == nil, "err = %v", err)
}

func TestOffered(t *testing.T) {
	p, err := Offered()
	require(t, p == nil && err == nil, "got %v, %v", p, err)
	t.Setenv(offerVar, `{"files":{"lock":0},"child_pid":7,"something_new":1}`)
	p, err = Offered()
	require(t, err == nil && p.ChildPID == 7 && len(p.Files) == 1, "got %+v, %v", p, err)
	t.Setenv(offerVar, "{")
	_, err = Offered()
	require(t, err != nil, "no error")
	var out strings.Builder
	require(t, Accept(&out) == nil && out.String() == accepted+"\n", "got %q", &out)
}

// An older mcsctl could pass the check without knowing about handoffs.
func TestCheckNeedsAnAnswer(t *testing.T) {
	for body, said := range map[string]string{
		"exit 0": "", "echo garbage": "garbage", "echo mcsctl: handoff accepted; echo more": "mcsctl: handoff accepted\nmore", "yes": "",
	} {
		limit := time.Minute // they end by themselves
		if body == "yes" {
			limit = time.Second
		}
		ctx, cancel := context.WithTimeout(t.Context(), limit)
		defer cancel()
		err := Check(ctx, writeScript(t, body, 0o755), Payload{})
		require(t, err != nil && len(err.Error()) < 2*maxOutput, "%s: err = %.200v", body, err)
		var c *CheckError
		require(t, errors.As(err, &c) && len(c.Output) <= maxOutput, "%s: err = %.200v", body, err)
		if body != "yes" { // that one does not end
			require(t, errors.Is(err, ErrRefused) && c.Output == said, "%s: err = %v, said %q", body, err, c.Output)
		}
	}
}

func TestRelativePathsAreRefused(t *testing.T) {
	for _, path := range []string{"", "sh", "./sh"} {
		err := Check(t.Context(), path, Payload{})
		require(t, err != nil && strings.Contains(err.Error(), "absolute"), "check: err = %v", err)
		err = Exec(path, nil, nil, Payload{}, nil)
		require(t, err != nil && strings.Contains(err.Error(), "absolute"), "exec: err = %v", err)
	}
}

// Linux has a limit for each variable. It is the same everywhere, to find out soon.
func TestPayloadTooLarge(t *testing.T) {
	p := Payload{Data: json.RawMessage(`"` + strings.Repeat("x", maxVar) + `"`)}
	for name, err := range map[string]error{
		"exec":  Exec("/bin/sh", []string{"-c", "echo replaced"}, nil, p, nil),
		"check": Check(t.Context(), "/bin/sh", p),
	} {
		require(t, err != nil && strings.Contains(err.Error(), "limit"), "%s: err = %.200v", name, err)
	}
}

func TestRequestsDuringAHandoff(t *testing.T) {
	t.Setenv("RELAY_DELAY", "300ms") // in which nobody receives them
	v1, v2 := buildRelay(t, "v1"), buildRelay(t, "v2")
	r, before := startRelay(t, v1)
	for range 3 {
		done := make(chan struct{})
		go func() {
			defer close(done)
			for range 10 {
				time.Sleep(25 * time.Millisecond)
				unix.Kill(before.PID, unix.SIGHUP)
			}
		}()
		after := r.handoff(v2)
		<-done
		checkHandoff(t, before, after)
		before = after
	}
	require(t, r.stop().ChildExit == 7, "child exit")
}

// Whatever ends the new process before it takes care of the child, the child is told.
func TestChildIsToldIfTheProcessEndsDuringAHandoff(t *testing.T) {
	t.Setenv("RELAY_DELAY", "1m")
	v1, v2 := buildRelay(t, "v1"), buildRelay(t, "v2")
	for _, sig := range []unix.Signal{unix.SIGTERM, unix.SIGINT, unix.SIGKILL} {
		r, before := startRelay(t, v1)
		r.send("exec " + v2)
		for end := time.Now().Add(10 * time.Second); !runs(before.PID, v2); time.Sleep(5 * time.Millisecond) {
			require(t, time.Now().Before(end), "%v: %s does not start", sig, v2)
		}
		time.Sleep(200 * time.Millisecond) // in which the child must not be told
		saved := r.socket + ".saved"
		_, err := os.Stat(saved)
		require(t, errors.Is(err, fs.ErrNotExist), "%v: the child was told too early: %v", sig, err)
		require(t, unix.Kill(before.PID, sig) == nil, "kill")
		r.cmd.Wait()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(saved); err == nil {
				break
			}
			require(t, time.Now().Before(end), "%v: the child was not told", sig)
		}
	}
}

// runs reports whether the process pid is running bin.
func runs(pid int, bin string) bool {
	out, err := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && filepath.Base(strings.TrimSpace(string(out))) == filepath.Base(bin)
}

func TestGuard(t *testing.T) {
	child := exec.Command("sleep", "60")
	require(t, child.Start() == nil, "start")
	defer child.Wait()
	defer child.Process.Kill()
	g, err := startGuard(child.Process.Pid)
	require(t, err == nil, "guard: %v", err)
	require(t, g.PID() > 0, "the guard has no PID")
	err = g.Dismiss()
	require(t, err == nil, "dismiss: %v", err)               // it was collected
	require(t, g.Dismiss() == nil, "a second dismiss fails") // harmless
	require(t, unix.Kill(g.pid, 0) == unix.ESRCH, "the guard is still there")

	// A guard that is not a child of this process cannot be collected, and it says so.
	r, w, err := os.Pipe()
	require(t, err == nil, "pipe: %v", err)
	defer r.Close()
	err = (&Guard{pid: os.Getppid(), file: w}).Dismiss()
	require(t, errors.Is(err, unix.ECHILD), "dismiss of a stranger: %v", err)
	require(t, child.Process.Signal(unix.Signal(0)) == nil, "the child is gone")

	// A failed exec leaves no guard.
	err = Exec("/missing", nil, nil, Payload{ChildPID: child.Process.Pid}, nil)
	require(t, errors.Is(err, fs.ErrNotExist), "err = %v", err)
	_, err = unix.Wait4(-1, nil, unix.WNOHANG, nil)
	require(t, err == nil, "wait: %v", err) // the child is the only one left, and runs
	require(t, child.Process.Signal(unix.Signal(0)) == nil, "the child is gone")

	require(t, (*Guard)(nil).Dismiss() == nil, "a nil guard fails")
	require(t, (*Guard)(nil).PID() == 0, "a nil guard has a PID")
}

// Helper processes of the next test.
func init() {
	if os.Getenv("HANDOFF_TEST_SIGNALS") == "" {
		return
	}
	s := Watch()
	for range 2 {
		err := Exec("/missing", nil, nil, Payload{}, s)
		if !errors.Is(err, fs.ErrNotExist) {
			panic(err)
		}
	}
	os.Stdout.WriteString("ready\n")
	<-s.Requests()
	os.Stdout.WriteString("request\n")
	<-s.Context().Done()
	err := Exec("/bin/sh", []string{"-c", "echo replaced"}, nil, Payload{}, s)
	os.Stdout.WriteString(err.Error() + "\n")
	os.Exit(0)
}

func TestSignalsWorkAfterAFailedExec(t *testing.T) {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "HANDOFF_TEST_SIGNALS=1")
	out, err := cmd.StdoutPipe()
	require(t, err == nil, "pipe: %v", err)
	require(t, cmd.Start() == nil, "start")
	defer cmd.Wait()
	defer cmd.Process.Kill()
	lines := bufio.NewScanner(out)
	for _, step := range []struct {
		want string
		next os.Signal
	}{{"ready", unix.SIGHUP}, {"request", unix.SIGTERM}, {ErrToldToExit.Error(), nil}} {
		require(t, lines.Scan() && lines.Text() == step.want, "got %q, want %q", lines.Text(), step.want)
		if step.next != nil {
			cmd.Process.Signal(step.next)
		}
	}
}

func TestCheckRejectsBrokenBinary(t *testing.T) {
	err := Check(t.Context(), writeScript(t, "exit 0", 0o644), Payload{})
	require(t, errors.Is(err, fs.ErrPermission), "not executable: err = %v", err)

	err = Check(t.Context(), writeScript(t, "echo bad config >&2; exit 1", 0o755), Payload{})
	var c *CheckError
	require(t, err != nil && strings.Contains(err.Error(), "bad config"), "exit 1: err = %v", err)
	require(t, errors.As(err, &c) && c.Output == "bad config", "exit 1: err = %v", err)
	var exit *exec.ExitError
	require(t, errors.As(err, &exit) && exit.ExitCode() == 1, "exit 1: err = %v", err)
}

func TestCheckStopsHungBinary(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	// The shell's own child keeps the output pipe open after the shell is killed.
	// Waiting for it would take five minutes, far more than a loaded machine needs.
	err := Check(ctx, writeScript(t, "sleep 300; exit 0", 0o755), Payload{})
	require(t, errors.Is(err, context.DeadlineExceeded), "err = %v", err)
	require(t, time.Since(start) < 30*time.Second, "took %v", time.Since(start))
}

func closesOnExec(t *testing.T, f *os.File) bool {
	t.Helper()
	rc, err := f.SyscallConn()
	require(t, err == nil, "syscall conn: %v", err)
	var flags int
	var ferr error
	err = rc.Control(func(fd uintptr) { flags, ferr = unix.FcntlInt(fd, unix.F_GETFD, 0) })
	require(t, err == nil && ferr == nil, "fcntl: %v %v", err, ferr)
	return flags&unix.FD_CLOEXEC != 0
}
