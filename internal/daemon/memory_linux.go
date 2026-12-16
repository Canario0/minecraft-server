package daemon

import (
	"os"

	"golang.org/x/sys/unix"
)

// totalMemory is the memory of the machine, or less if the container or the
// systemd unit limits it.
func totalMemory() (uint64, error) {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		return 0, err
	}
	self, _ := os.ReadFile("/proc/self/cgroup") // without it, the machine's
	return limitedMemory(uint64(info.Totalram)*uint64(info.Unit), "/sys/fs/cgroup", string(self)), nil
}

// freeMemory is how much memory can still be used by this service and its children.
func freeMemory() (uint64, bool) {
	meminfo, _ := os.ReadFile("/proc/meminfo")
	self, _ := os.ReadFile("/proc/self/cgroup")
	return freeMemoryIn(string(meminfo), "/sys/fs/cgroup", string(self))
}
