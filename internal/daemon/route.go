// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxFollowed is how many links the kernel follows in a path.
const maxFollowed = 40

// route gives visit each step of the way to path, an absolute one: its folders, the links
// among them and where they lead, and what is there. It ends at the first error.
func route(path string, visit func(step string, fi fs.FileInfo) error) error {
	at, left, followed := "/", strings.Split(path, "/"), 0
	for len(left) > 0 {
		name := left[0]
		left = left[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			at = filepath.Dir(at)
			continue
		}
		step := filepath.Join(at, name)
		fi, err := os.Lstat(step)
		if err != nil {
			return err
		}
		if err := visit(step, fi); err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			at = step
			continue
		}
		if followed++; followed > maxFollowed {
			return &fs.PathError{Op: "open", Path: path, Err: syscall.ELOOP}
		}
		target, err := os.Readlink(step)
		if err != nil {
			return err
		}
		if filepath.IsAbs(target) {
			at = "/"
		}
		left = append(strings.Split(target, "/"), left...)
	}
	return nil
}
