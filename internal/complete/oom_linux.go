// SPDX-License-Identifier: GPL-3.0-only

package complete

import (
	"os"
	"strconv"
)

// firstToKill makes the process pid the first that the kernel ends when memory runs
// out. Anybody can do that to their own processes.
func firstToKill(pid int) {
	os.WriteFile("/proc/"+strconv.Itoa(pid)+"/oom_score_adj", []byte("1000"), 0)
}
