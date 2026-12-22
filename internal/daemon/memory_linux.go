// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

// selfCgroup is /proc/self/cgroup, read once; without it, the machine's memory counts.
var selfCgroup = sync.OnceValue(func() string {
	self, _ := os.ReadFile("/proc/self/cgroup")
	return string(self)
})

// totalMemory is the memory of the machine, or less if the container or the
// systemd unit limits it.
func totalMemory() (uint64, error) {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		return 0, err
	}
	return limitedMemory(uint64(info.Totalram)*uint64(info.Unit), "/sys/fs/cgroup", selfCgroup()), nil
}

// freeMemory is how much memory can still be used by this service and its children.
func freeMemory() (uint64, bool) {
	meminfo, _ := os.ReadFile("/proc/meminfo")
	return freeMemoryIn(string(meminfo), "/sys/fs/cgroup", selfCgroup())
}
