// SPDX-License-Identifier: GPL-3.0-only

package complete

import "syscall"

// niceness is that of this process. The call of Linux gives 20 minus it, so that it is
// never negative.
func niceness() int {
	p, err := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
	if err != nil {
		return 0
	}
	return 20 - p
}
