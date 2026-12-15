package daemon

import (
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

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
// none.
func memoryBytes(s string) uint64 {
	if s == "" {
		return 0
	}
	shift := 20
	if s[len(s)-1] == 'G' {
		shift = 30
	}
	n, err := strconv.ParseUint(s[:len(s)-1], 10, 64)
	if err != nil || n > math.MaxUint64>>shift {
		return 0
	}
	return n << shift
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
