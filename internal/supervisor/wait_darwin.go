// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import (
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// waitExit waits until a child ends and leaves it there, with its exit status, for
// whoever collects it: after a handoff that is another program.
func waitExit(pid int) {
	const (
		idTypePID  = 1 // P_PID
		cldStopped = 5 // CLD_STOPPED
	)
	for {
		var info [128]byte // siginfo_t
		_, _, err := syscall.Syscall6(syscall.SYS_WAITID, idTypePID, uintptr(pid), uintptr(unsafe.Pointer(&info)), unix.WEXITED|unix.WNOWAIT, 0, 0)
		switch code := *(*int32)(unsafe.Pointer(&info[8])); { // si_code
		case err == syscall.EINTR:
		case err == 0 && code >= cldStopped:
			// macOS also returns when the child is only stopped.
			time.Sleep(20 * time.Millisecond)
		default:
			return
		}
	}
}
