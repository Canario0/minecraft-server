// SPDX-License-Identifier: GPL-3.0-only

package fsutil

import (
	"os"

	"golang.org/x/sys/unix"
)

// renameNoReplace renames from to to, failing if to exists.
func renameNoReplace(from, to string) error {
	return os.NewSyscallError("rename", unix.RenamexNp(from, to, unix.RENAME_EXCL))
}
