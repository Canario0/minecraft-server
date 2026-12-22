// SPDX-License-Identifier: GPL-3.0-only

package fsutil

import (
	"errors"
	"os"
	"syscall"
)

var rename = renameNoReplace // tests replace it

// RenameNew renames from to to, failing if to exists. It needs only their folders: from can
// be of another user, to whose files Linux refuses links. Where the file system has no such
// rename it links and removes, so a cut in between leaves both names.
func RenameNew(from, to string) error {
	err := rename(from, to)
	if !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOSYS) && !errors.Is(err, syscall.ENOTSUP) {
		return err
	}
	if err := os.Link(from, to); err != nil {
		return err
	}
	return os.Remove(from)
}
