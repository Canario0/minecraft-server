// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import "golang.org/x/sys/unix"

// waitExit waits until a child ends and leaves it there, with its exit status, for
// whoever collects it: after a handoff that is another program.
func waitExit(pid int) {
	for unix.Waitid(unix.P_PID, pid, nil, unix.WEXITED|unix.WNOWAIT, nil) == unix.EINTR {
	}
}
