// SPDX-License-Identifier: GPL-3.0-only

//go:build !linux

package complete

import "syscall"

// niceness is that of this process. The call returns the value itself, so -1 is also
// what it says when it fails; it cannot fail for this process, so that is -1 too. It
// is an int of C: only its lower 32 bits count.
func niceness() int {
	p, _ := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
	return int(int32(p))
}
