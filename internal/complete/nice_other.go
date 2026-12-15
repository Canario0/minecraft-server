//go:build !linux

package complete

import "syscall"

// niceness is that of this process.
func niceness() int {
	p, err := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
	if err != nil {
		return 0
	}
	return p
}
