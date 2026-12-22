// SPDX-License-Identifier: GPL-3.0-only

package testutil

import (
	"bufio"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeTB records a Fatal and goes on, and never runs its cleanups.
type fakeTB struct {
	testing.TB
	fatal bool
}

func (f *fakeTB) Helper()               {}
func (f *fakeTB) Cleanup(func())        {}
func (f *fakeTB) Fatal(...any)          { f.fatal = true }
func (f *fakeTB) Fatalf(string, ...any) { f.fatal = true }

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never: %s", what)
		}
	}
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// running is alive and not a zombie.
func running(pid int) bool {
	state, err := exec.Command("ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && !strings.HasPrefix(strings.TrimSpace(string(state)), "Z")
}

func gone(path string) bool { _, err := os.Stat(path); return os.IsNotExist(err) }

// sleeper starts a process in a group of its own, killed at the end of the test.
func sleeper(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go cmd.Wait()
	t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	return cmd.Process.Pid
}

func tempRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("", "guard")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	return root
}

func TestGuardOutlivesItsGroup(t *testing.T) {
	pid, root := sleeper(t), tempRoot(t)
	g, err := start(-pid, root)
	if err != nil {
		t.Fatal(err)
	}
	defer g.stop()
	guard := g.cmd.Process.Pid
	if group, err := syscall.Getpgid(guard); err != nil || group == syscall.Getpgrp() {
		t.Errorf("the guard is in the group of the test: %d %v", group, err)
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if err := syscall.Kill(guard, sig); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "the guard and the child run", func() bool { return running(guard) && running(pid) })
	if !running(guard) || !alive(-pid) {
		t.Fatal("a signal killed the guard")
	}

	g.stdin.Close()
	eventually(t, "the group of the child ends", func() bool { return !alive(-pid) })
	eventually(t, "the folder goes", func() bool { return gone(root) })
}

func TestGuardRefusesARootOutsideTemp(t *testing.T) {
	f := &fakeTB{TB: t}
	Guard(f, -sleeper(t), "/nonexistent-guard-root")
	if !f.fatal {
		t.Error("it took a folder outside the temporary one")
	}
}

// TestGuardActsWhenItsTestDies kills a test binary, as Ctrl+C or a timeout would.
func TestGuardActsWhenItsTestDies(t *testing.T) {
	if root := os.Getenv("GUARD_ROOT"); root != "" {
		pid := sleeper(t)
		Guard(t, -pid, root)
		os.Stdout.WriteString("pid " + strconv.Itoa(pid) + "\n")
		time.Sleep(time.Minute)
		return
	}
	root := tempRoot(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestGuardActsWhenItsTestDies$")
	cmd.Env = append(os.Environ(), "GUARD_ROOT="+root)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); cmd.Wait() })
	pid := 0
	for lines := bufio.NewScanner(out); pid == 0 && lines.Scan(); {
		if n, ok := strings.CutPrefix(lines.Text(), "pid "); ok {
			pid, _ = strconv.Atoi(n)
		}
	}
	if pid == 0 {
		t.Fatal("the test did not start its child")
	}
	t.Cleanup(func() { syscall.Kill(-pid, syscall.SIGKILL) })

	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the group of the child ends", func() bool { return !alive(-pid) })
	eventually(t, "the folder goes", func() bool { return gone(root) })
}

func TestGuardRefusesWhatItDidNotStart(t *testing.T) {
	for name, target := range map[string]int{
		"all": -1, "init": 1, "the parent": os.Getppid(), "the group of the parent": -os.Getppid(),
		"not a group": -syscall.Getpid(), "gone": 1 << 22,
	} {
		t.Run(name, func(t *testing.T) {
			if g, err := start(target, ""); err == nil {
				g.stop()
				t.Errorf("it took %d", target)
			}
		})
	}
}

func TestGuardTakesWhatItStarted(t *testing.T) {
	pid := sleeper(t)
	for _, target := range []int{pid, -pid} {
		Guard(t, target, "")
	}
}

func TestGuardWithoutAProcessRemovesTheFolder(t *testing.T) {
	root := tempRoot(t)
	g, err := start(0, root)
	if err != nil {
		t.Fatal(err)
	}
	defer g.stop()
	g.stdin.Close()
	eventually(t, "the folder goes", func() bool { return gone(root) })
}

func TestGuardMainRefusesAnythingButAFolderInsideTemp(t *testing.T) {
	for _, root := range []string{"", os.TempDir(), "/nonexistent-guard-root", "relative"} {
		if stop, err := GuardMain(root); err == nil {
			stop()
			t.Errorf("it took %q", root)
		}
	}
}

func TestGuardMainLeavesTheFolderWhenStopped(t *testing.T) {
	root := tempRoot(t)
	stop, err := GuardMain(root)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	if gone(root) {
		t.Error("the folder went")
	}
}

func TestGuardRefusesNothingToDo(t *testing.T) {
	f := &fakeTB{TB: t}
	Guard(f, 0, "")
	if !f.fatal {
		t.Error("it took no process and no folder")
	}
}
