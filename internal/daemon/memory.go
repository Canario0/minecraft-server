// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Canario0/minecraft-server/internal/config"
)

// fixedFreeMemory, set at build time with -X by the tests that run mcsctl itself, is
// the free memory in bytes that the service sees instead of the machine's.
var fixedFreeMemory string

// defaultMemory is what Minecraft gets on this machine if nobody says otherwise.
func defaultMemory() string {
	total, _ := totalMemory() // 0 gives the minimum
	return memoryFor(total)
}

// memoryFor leaves 2 GB of total for the rest, but gives at least 1 GB.
func memoryFor(total uint64) string {
	const gib = 1 << 30
	size := uint64(gib)
	if total > 3*gib {
		size = total - 2*gib
	}
	if size%gib == 0 {
		return strconv.FormatUint(size/gib, 10) + "G"
	}
	return strconv.FormatUint(size>>20, 10) + "M"
}

// memoryBytes returns the size that a setting like 512M or 6G means, 0 if it is
// none or not valid.
func memoryBytes(s string) uint64 {
	n, _ := config.MemoryBytes(s)
	return n
}

// limitedMemory returns total, or less if a cgroup of this process limits its memory,
// as in a container or with MemoryMax in the systemd unit. self is what
// /proc/self/cgroup says and root is where the cgroups are, /sys/fs/cgroup. Every
// cgroup on the way up counts, both of version 2 and of version 1: the path may be
// of another namespace, and then only the folders that exist are read.
func limitedMemory(total uint64, root, self string) uint64 {
	for line := range strings.Lines(self) {
		fields := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(fields) != 3 {
			continue
		}
		switch {
		case fields[0] == "0" && fields[1] == "":
			for _, dir := range []string{root, filepath.Join(root, "unified")} {
				total = min(total, smallestLimit(dir, fields[2], "memory.max"))
			}
		case slices.Contains(strings.Split(fields[1], ","), "memory"):
			total = min(total, smallestLimit(filepath.Join(root, "memory"), fields[2], "memory.limit_in_bytes"))
		}
	}
	return total
}

// smallestLimit reads file in the folder of cgroup and in each one above it up to
// dir, and returns the smallest number, MaxUint64 if there is none.
func smallestLimit(dir, cgroup, file string) uint64 {
	limit := uint64(math.MaxUint64)
	for p := path.Clean("/" + cgroup); ; p = path.Dir(p) {
		b, err := os.ReadFile(filepath.Join(dir, p, file))
		if n, err2 := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64); err == nil && err2 == nil && n > 0 {
			limit = min(limit, n)
		}
		if p == "/" {
			return limit
		}
	}
}

// freeMemoryIn returns how much memory can still be used, counting the cache of files
// that the kernel can take back as free: what meminfo (as /proc/meminfo) calls
// MemAvailable, or less if a cgroup of version 2 that this process is in, or one above
// it, has less room before its limit. root and self are as in limitedMemory. known is
// false if nothing says it.
func freeMemoryIn(meminfo, root, self string) (free uint64, known bool) {
	free = math.MaxUint64
	for line := range strings.Lines(meminfo) {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == "MemAvailable:" && fields[2] == "kB" {
			if n, err := strconv.ParseUint(fields[1], 10, 64); err == nil && n <= math.MaxUint64>>10 {
				free, known = n<<10, true
			}
		}
	}
	for line := range strings.Lines(self) {
		fields := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(fields) != 3 || fields[0] != "0" || fields[1] != "" {
			continue
		}
		for _, dir := range []string{root, filepath.Join(root, "unified")} {
			if room, ok := smallestRoom(dir, fields[2]); ok {
				free, known = min(free, room), true
			}
		}
	}
	if !known {
		return 0, false
	}
	return free, true
}

// smallestRoom is the least that is left before memory.max, in the folder of cgroup
// and in each one above it up to dir. memory.current counts the cache of files too.
// When the use reaches the limit, the kernel takes memory back before it ends a
// process, and the cache of files on its inactive list is what it takes most readily,
// as the kernel's documentation says of Inactive in /proc/meminfo. So that part counts
// as room, but not what is still to be written to the disk.
func smallestRoom(dir, cgroup string) (room uint64, known bool) {
	room = math.MaxUint64
	number := func(p, file string) (uint64, bool) {
		b, err := os.ReadFile(filepath.Join(dir, p, file))
		n, err2 := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
		return n, err == nil && err2 == nil
	}
	for p := path.Clean("/" + cgroup); ; p = path.Dir(p) {
		limit, ok := number(p, "memory.max")
		used, ok2 := number(p, "memory.current")
		if ok && ok2 && limit > 0 {
			used -= min(used, reclaimable(filepath.Join(dir, p, "memory.stat")))
			room, known = min(room, limit-min(limit, used)), true
		}
		if p == "/" {
			return room, known
		}
	}
}

// reclaimable returns what a memory.stat says of inactive_file, less what is dirty or
// being written back (file_dirty and file_writeback), or 0.
func reclaimable(stat string) uint64 {
	b, err := os.ReadFile(stat)
	if err != nil {
		return 0
	}
	var inactive, unwritten uint64
	for line := range strings.Lines(string(b)) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			continue
		}
		switch name {
		case "inactive_file":
			inactive = n
		case "file_dirty", "file_writeback":
			unwritten += min(n, math.MaxUint64-unwritten)
		}
	}
	return inactive - min(inactive, unwritten)
}
