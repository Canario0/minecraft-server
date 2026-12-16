package daemon

import "golang.org/x/sys/unix"

func totalMemory() (uint64, error) { return unix.SysctlUint64("hw.memsize") }

// freeMemory is not known here: macOS gives memory back as it is needed.
func freeMemory() (uint64, bool) { return 0, false }
