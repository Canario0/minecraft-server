// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import (
	"fmt"
	"os"
)

// rss returns the memory that a process uses, 0 if it is not known.
func rss(pid int) uint64 {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid))
	if err != nil {
		return 0
	}
	var size, resident uint64
	if _, err := fmt.Sscan(string(data), &size, &resident); err != nil {
		return 0
	}
	return resident * uint64(os.Getpagesize())
}
