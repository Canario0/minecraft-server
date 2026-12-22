// SPDX-License-Identifier: GPL-3.0-only

// Package testutil holds helpers shared by the tests.
package testutil

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// Guard kills target and removes root if the test process dies before its cleanup.
// target is a child of the test, or the group it leads if negative, or 0 for none;
// root is a folder inside os.TempDir(), or empty for none.
func Guard(t testing.TB, target int, root string) {
	t.Helper()
	g, err := start(target, root)
	if err != nil {
		t.Fatal(err)
		return
	}
	t.Cleanup(g.stop)
}

// GuardMain removes root, a folder inside os.TempDir(), if the test process dies
// before TestMain calls stop.
func GuardMain(root string) (stop func(), err error) {
	g, err := start(0, root)
	if err != nil {
		return nil, err
	}
	return g.stop, nil
}

type guard struct {
	cmd   *exec.Cmd
	stdin io.Closer
}

// start returns once the guard ignores the signals sent to end a test run.
func start(target int, root string) (*guard, error) {
	if target == 0 && root == "" {
		return nil, errors.New("the guard has nothing to kill and nothing to remove")
	}
	if target != 0 && !ours(target) {
		return nil, fmt.Errorf("the guard only kills a child of the test or its group, not %d", target)
	}
	if root != "" {
		rel, err := filepath.Rel(os.TempDir(), root)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			return nil, fmt.Errorf("the guard only removes folders inside %s, not %q", os.TempDir(), root)
		}
	}
	cmd := exec.Command("/bin/sh", "-c", `trap '' INT TERM HUP; echo; read x
	# macOS can lose a signal during an exec: it tries again, for 10 s at most.
	n=0; while [ "$0" != 0 ] && [ $n -lt 100 ] && kill -KILL "$0" 2>/dev/null; do n=$((n+1)); sleep 0.1; done
	[ -n "$1" ] && rm -rf -- "$1"`,
		strconv.Itoa(target), root)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	g := &guard{cmd, stdin}
	if _, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
		g.stop()
		return nil, fmt.Errorf("the guard did not start: %w", err)
	}
	return g, nil
}

// ours is whether target is a child of this process, or the group that one leads.
func ours(target int) bool {
	pid := max(target, -target)
	if target < 0 {
		if group, err := syscall.Getpgid(pid); err != nil || group != pid {
			return false
		}
	}
	parent, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && strings.TrimSpace(string(parent)) == strconv.Itoa(os.Getpid())
}

// stop kills the guard before it can read the end of its stdin.
func (g *guard) stop() {
	g.cmd.Process.Kill()
	g.cmd.Wait()
	g.stdin.Close()
}
