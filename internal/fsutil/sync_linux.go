// SPDX-License-Identifier: GPL-3.0-only

package fsutil

import (
	"os"

	"golang.org/x/sys/unix"
)

// SyncTree makes everything below dir durable, by syncing its whole file system at once.
// It reports the writes that failed since dir was opened, so open it before the first one.
// Linux reports them since 5.8.
func SyncTree(dir *os.File) error {
	return os.NewSyscallError("syncfs", unix.Syncfs(int(dir.Fd())))
}
