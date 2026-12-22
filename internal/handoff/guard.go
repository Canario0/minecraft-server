// SPDX-License-Identifier: GPL-3.0-only

package handoff

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// guardFile is the name in Payload.Files of what keeps the guard waiting.
const guardFile = "guard"

// The guard sends SIGTERM to the child if this process ends before saying that all is
// well. It is a shell because the file of this program may be the new one already.
const guardScript = `read answer; [ "$answer" = ok ] || kill -TERM "$1"`

// Guard takes care of the child while this process is being replaced, when an error
// or a signal that ends it would leave the child alone.
type Guard struct {
	pid  int
	file *os.File // the guard reads the other end, which closes with this process
}

func startGuard(child int) (*Guard, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	cmd := exec.Command("/bin/sh", "-c", guardScript, "sh", strconv.Itoa(child))
	cmd.Stdin = r
	if err := cmd.Start(); err != nil {
		w.Close()
		return nil, err
	}
	return &Guard{cmd.Process.Pid, w}, nil
}

// PID is that of the guard, or 0 if g is nil.
func (g *Guard) PID() int {
	if g == nil {
		return 0
	}
	return g.pid
}

// Dismiss ends the guard, once somebody else takes care of the child, and collects it.
// The error says why it could not be collected; it is nil if g is nil or was dismissed
// already.
func (g *Guard) Dismiss() error {
	if g == nil || g.file == nil {
		return nil
	}
	g.file.WriteString("ok\n") // a guard that cannot read it has ended, and is collected all the same
	g.file.Close()
	g.file = nil
	for {
		// It may not be there any more: it is a child like any other.
		if _, err := syscall.Wait4(g.pid, nil, 0, nil); err != syscall.EINTR {
			return err
		}
	}
}
