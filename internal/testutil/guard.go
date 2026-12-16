// Package testutil holds helpers shared by the tests.
package testutil

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

// Guard kills target (a process, or a group if negative) and removes root, which
// must be inside os.TempDir() or empty, if the test process dies before its cleanup.
func Guard(t testing.TB, target int, root string) {
	t.Helper()
	if g := start(t, target, root); g != nil {
		t.Cleanup(g.stop)
	}
}

type guard struct {
	cmd   *exec.Cmd
	stdin io.Closer
}

// start returns once the guard ignores the signals sent to end a test run.
func start(t testing.TB, target int, root string) *guard {
	t.Helper()
	if root != "" {
		rel, err := filepath.Rel(os.TempDir(), root)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			t.Fatalf("the guard only removes folders inside %s, not %q", os.TempDir(), root)
			return nil
		}
	}
	cmd := exec.Command("/bin/sh", "-c", `trap '' INT TERM HUP; echo; read x; kill -KILL -- "$0"; [ -n "$1" ] && rm -rf -- "$1"`,
		strconv.Itoa(target), root)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
		return nil
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
		return nil
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
		return nil
	}
	g := &guard{cmd, stdin}
	if _, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
		g.stop()
		t.Fatalf("the guard did not start: %v", err)
		return nil
	}
	return g
}

// stop kills the guard before it can read the end of its stdin.
func (g *guard) stop() {
	g.cmd.Process.Kill()
	g.cmd.Wait()
	g.stdin.Close()
}
