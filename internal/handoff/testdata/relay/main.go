// SPDX-License-Identifier: GPL-3.0-only

// Command relay is a tiny supervisor that hands its child over to another copy
// of itself. The test drives it with one command per line on stdin and reads
// one JSON report per step on stdout.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Canario0/minecraft-server/internal/handoff"
)

// child tells in a file that it got a SIGTERM. Like Minecraft, it does not end just
// because its input does, but this one does not go on for long.
const child = `trap 'echo saved > "$1"; exit 0' TERM; while read l; do echo "got $l"; [ "$l" = stop ] && exit 7; done
for i in 1 2 3 4 5 6 7 8 9; do sleep 0.5; done`

var version = "dev"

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
	ChildrenDie  bool // with SIGTERM
}

func main() {
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "relay:", err)
		os.Exit(1)
	}
}

func run(socket string) error {
	p, files, err := handoff.Inherited()
	if err != nil {
		return err
	}
	if d, err := time.ParseDuration(os.Getenv("RELAY_DELAY")); err == nil && p != nil {
		time.Sleep(d)
	}
	signals := handoff.Watch()
	if p != nil {
		p.Guard.Dismiss()
	}
	r := report{Version: version, PID: os.Getpid(), NotifySocket: os.Getenv("NOTIFY_SOCKET")}
	if p == nil {
		if files, r.ChildPID, err = start(socket); err != nil {
			return err
		}
	} else {
		r.ChildPID = p.ChildPID
		if err := resume(p, files, &r); err != nil {
			return err
		}
	}
	if r.ChildrenDie, err = childrenDie(); err != nil {
		return err
	}
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
		return err
	}

	// The test sends one command and waits for its report, so nothing is left
	// behind in this buffer when the process is replaced.
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return err
	}
	if next, ok := strings.CutPrefix(strings.TrimSpace(line), "exec "); ok {
		return relay(next, socket, files, r, signals)
	}
	return stop(files, r)
}

func start(socket string) (map[string]*os.File, int, error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, 0, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, 0, err
	}
	cmd := exec.Command("sh", "-c", child, "sh", socket+".saved")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, 0, err
	}
	inR.Close()
	outW.Close()

	l, err := net.Listen("unix", socket)
	if err != nil {
		return nil, 0, err
	}
	lf, err := l.(*net.UnixListener).File()
	if err != nil {
		return nil, 0, err
	}
	return map[string]*os.File{"stdin": inW, "stdout": outR, "listener": lf}, cmd.Process.Pid, nil
}

// relay leaves the child's output half read and replaces the process.
func relay(next, socket string, files map[string]*os.File, r report, signals *handoff.Signals) error {
	if _, err := io.WriteString(files["stdin"], "split-line\n"); err != nil {
		return err
	}
	pending := make([]byte, len("got spl"))
	if _, err := io.ReadFull(files["stdout"], pending); err != nil {
		return err
	}
	data, err := json.Marshal(r.Hops + 1)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(files["stdin"], "in-flight\n"); err != nil {
		return err
	}
	return handoff.Exec(next, []string{socket}, files, handoff.Payload{
		ChildPID: r.ChildPID,
		Pending:  pending,
		Data:     data,
	}, signals)
}

// childrenDie starts a child that sends itself a SIGTERM.
func childrenDie() (bool, error) {
	var out strings.Builder
	cmd := exec.Command("sh", "-c", "kill -TERM $$; echo alive")
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		return false, err
	}
	cmd.Wait()
	return out.Len() == 0, nil
}

func resume(p *handoff.Payload, files map[string]*os.File, r *report) error {
	if err := json.Unmarshal(p.Data, &r.Hops); err != nil {
		return err
	}
	for name, f := range files {
		flags, err := fdFlags(f)
		if err != nil {
			return err
		}
		if flags&unix.FD_CLOEXEC == 0 {
			r.Leaked = append(r.Leaked, name)
		}
	}
	if _, ok := os.LookupEnv("MCSCTL_HANDOFF"); ok {
		r.Leaked = append(r.Leaked, "MCSCTL_HANDOFF")
	}

	// A descriptor that came back in blocking mode has no deadlines, and the
	// next handoff could not interrupt a pending read.
	if err := files["stdout"].SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	out := bufio.NewReader(files["stdout"])
	rest, err := out.ReadString('\n')
	if err != nil {
		return err
	}
	r.JoinedLine = strings.TrimSuffix(string(p.Pending)+rest, "\n")
	first, err := out.ReadString('\n')
	if err != nil {
		return err
	}
	r.FirstLine = strings.TrimSuffix(first, "\n")

	l, err := net.FileListener(files["listener"])
	if err != nil {
		return err
	}
	defer l.Close()
	if err := l.(*net.UnixListener).SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	conn, err := l.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	msg, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return err
	}
	_, err = io.WriteString(conn, msg)
	return err
}

func stop(files map[string]*os.File, r report) error {
	if _, err := io.WriteString(files["stdin"], "stop\n"); err != nil {
		return err
	}
	proc, err := os.FindProcess(r.ChildPID)
	if err != nil {
		return err
	}
	state, err := proc.Wait()
	if err != nil {
		return err
	}
	r.ChildExit = state.ExitCode()
	return json.NewEncoder(os.Stdout).Encode(r)
}

func fdFlags(f *os.File) (flags int, err error) {
	rc, err := f.SyscallConn()
	if err != nil {
		return 0, err
	}
	cerr := rc.Control(func(fd uintptr) { flags, err = unix.FcntlInt(fd, unix.F_GETFD, 0) })
	if cerr != nil {
		return 0, cerr
	}
	return flags, err
}
