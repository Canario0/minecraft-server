// SPDX-License-Identifier: GPL-3.0-only

package mods

import (
	"io/fs"
	"syscall"
)

// Owner is the account that owns the file, or -1 if that is not known.
func Owner(info fs.FileInfo) int {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid)
	}
	return -1
}

func ownedByRoot(info fs.FileInfo) bool { return Owner(info) == 0 }
