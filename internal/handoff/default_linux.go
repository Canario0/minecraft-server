// SPDX-License-Identifier: GPL-3.0-only

package handoff

import (
	"syscall"
	"unsafe"
)

// defaultActions gives sigs the default action of the system, and undo gives back the
// one that they had. os/signal does not do that: it leaves the handler of Go.
func defaultActions(sigs ...syscall.Signal) (undo func()) {
	type action [8]uint64 // room for the sigaction of any machine; zero is the default one
	set := func(sig syscall.Signal, to, old *action) {
		const setSize = 8 // of sa_mask
		syscall.RawSyscall6(syscall.SYS_RT_SIGACTION, uintptr(sig), uintptr(unsafe.Pointer(to)), uintptr(unsafe.Pointer(old)), setSize, 0, 0)
	}
	before := make([]action, len(sigs))
	for i, sig := range sigs {
		set(sig, &action{}, &before[i])
	}
	return func() {
		for i, sig := range sigs {
			set(sig, &before[i], nil)
		}
	}
}
