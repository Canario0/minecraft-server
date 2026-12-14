package daemon

import (
	"math"
	"strconv"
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
