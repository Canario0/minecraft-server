// SPDX-License-Identifier: GPL-3.0-only

package testutil

import (
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

// recordingTB records the message of a Fatalf and goes on.
type recordingTB struct {
	fakeTB
	msg string
}

func (r *recordingTB) Fatalf(format string, args ...any) {
	r.fakeTB.Fatalf(format, args...)
	r.msg = strings.ReplaceAll(format, "%s", args[0].(string))
}

// child starts a sleep in a group of its own, killed at the end of the test.
func child(t *testing.T) (*exec.Cmd, <-chan error) {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	return cmd, ended
}

func TestStuckQuitsTheChildren(t *testing.T) {
	cmd, ended := child(t)
	tb := &recordingTB{}
	Stuck(tb, "the thing", cmd.Process.Pid)
	if !tb.fatal || !strings.Contains(tb.msg, "the thing") {
		t.Errorf("fatal %v, message %q", tb.fatal, tb.msg)
	}
	<-ended
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || ws.Signal() != syscall.SIGQUIT {
		t.Errorf("the child ended with %v", cmd.ProcessState)
	}
}

func TestStuckSkipsWhatIsNotOurChild(t *testing.T) {
	cmd, _ := child(t)
	Stuck(&recordingTB{}, "the thing", 0, 1, -1, -cmd.Process.Pid)
	if !running(cmd.Process.Pid) {
		t.Error("the group of the child was signalled")
	}
}
