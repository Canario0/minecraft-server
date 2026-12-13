package handoff

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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

	err = Exec(filepath.Join(t.TempDir(), "missing"), nil, map[string]*os.File{"stdin": pw, "stdout": pr}, Payload{})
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

	err = Exec("/bin/sh", nil, map[string]*os.File{"stdin": pw, "stdout": pr}, Payload{})
	require(t, err != nil && strings.Contains(err.Error(), "keep stdin open"), "err = %v", err)
	require(t, closesOnExec(t, pr), "descriptor left inheritable")
}

func TestExecRejectsOversizedPending(t *testing.T) {
	err := Exec(filepath.Join(t.TempDir(), "missing"), nil, nil, Payload{Pending: make([]byte, maxPending+1)})
	require(t, err != nil && !errors.Is(err, fs.ErrNotExist), "err = %v", err)
	err = Exec(filepath.Join(t.TempDir(), "missing"), nil, nil, Payload{Pending: make([]byte, maxPending)})
	require(t, errors.Is(err, fs.ErrNotExist), "err = %v", err)
}

func TestInheritedWithoutHandoff(t *testing.T) {
	p, files, err := Inherited()
	require(t, p == nil && files == nil && err == nil, "got %v, %v, %v", p, files, err)
}

func TestInheritedRejectsBadPayload(t *testing.T) {
	for _, v := range []string{"", "not json", `{"files":{"stdin":99999}}`} {
		t.Setenv(envVar, v)
		p, files, err := Inherited()
		require(t, p == nil && files == nil && err != nil, "%q: got %v, %v, %v", v, p, files, err)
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
	err := Check(t.Context(), writeScript(t, `[ "$*" = "serve --check" ]`, 0o755))
	require(t, err == nil, "err = %v", err)
}

func TestCheckRejectsBrokenBinary(t *testing.T) {
	err := Check(t.Context(), writeScript(t, "exit 0", 0o644))
	require(t, errors.Is(err, fs.ErrPermission), "not executable: err = %v", err)

	err = Check(t.Context(), writeScript(t, "echo bad config >&2; exit 1", 0o755))
	require(t, err != nil && strings.Contains(err.Error(), "bad config"), "exit 1: err = %v", err)
}

func TestCheckStopsHungBinary(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	// The shell's own child keeps the output pipe open after the shell is killed.
	err := Check(ctx, writeScript(t, "sleep 8; exit 0", 0o755))
	require(t, errors.Is(err, context.DeadlineExceeded), "err = %v", err)
	require(t, time.Since(start) < 5*time.Second, "took %v", time.Since(start))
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
