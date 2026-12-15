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

// Dismiss ends the guard, once somebody else takes care of the child. g may be nil.
func (g *Guard) Dismiss() {
	if g == nil || g.file == nil {
		return
	}
	g.file.WriteString("ok\n")
	g.file.Close()
	g.file = nil
	for {
		// It may not be there any more: it is a child like any other.
		if _, err := syscall.Wait4(g.pid, nil, 0, nil); err != syscall.EINTR {
			return
		}
	}
}
