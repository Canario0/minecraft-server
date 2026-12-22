// SPDX-License-Identifier: GPL-3.0-only

package handoff

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// keepToItself marks every descriptor after stderr close-on-exec, so that what this
// process was started with does not go to its children. Its parent may have left
// anything open, and the one before a handoff passed its files that way. Exec passes
// on what it is told to again.
//
// It does what it can: a descriptor that is left only goes where it went before.
func keepToItself() {
	if closeOnExecFrom3() == nil {
		return
	}
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		return
	}
	for _, e := range entries {
		// Also the one that listed them, closed by now: that fails and nothing happens.
		if fd, err := strconv.Atoi(e.Name()); err == nil && fd > 2 {
			unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC)
		}
	}
}
