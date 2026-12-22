// SPDX-License-Identifier: GPL-3.0-only

//go:build !linux

package fsutil

import (
	"io/fs"
	"os"
	"path/filepath"
)

// SyncTree makes everything below dir durable, a file at a time.
func SyncTree(dir *os.File) error {
	err := filepath.WalkDir(dir.Name(), func(path string, e fs.DirEntry, err error) error {
		if err != nil || !e.IsDir() && !e.Type().IsRegular() {
			return err
		}
		return SyncDir(path) // a file is synced the same way
	})
	if err != nil {
		return err
	}
	return dir.Sync()
}
