// SPDX-License-Identifier: GPL-3.0-only

package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestRenameNew(t *testing.T) {
	for name, err := range map[string]error{"rename": nil, "EINVAL": syscall.EINVAL, "ENOSYS": syscall.ENOSYS, "ENOTSUP": syscall.ENOTSUP} {
		t.Run(name, func(t *testing.T) {
			if err != nil {
				rename = func(string, string) error { return os.NewSyscallError("rename", err) }
				t.Cleanup(func() { rename = renameNoReplace })
			}
			dir := t.TempDir()
			from, to := filepath.Join(dir, "from"), filepath.Join(dir, "to")
			for _, path := range []string{from, to} {
				if err := os.WriteFile(path, []byte(path), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := RenameNew(from, to); !errors.Is(err, os.ErrExist) {
				t.Errorf("over a file: %v", err)
			}
			if got, _ := os.ReadFile(to); string(got) != to {
				t.Errorf("replaced with %q", got)
			}
			if err := os.Remove(to); err != nil {
				t.Fatal(err)
			}
			if err := RenameNew(from, to); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(to); string(got) != from {
				t.Errorf("moved %q", got)
			}
			if _, err := os.Lstat(from); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the old name: %v", err)
			}
		})
	}
	// Any other failure is told, and links nothing.
	rename = func(string, string) error { return syscall.EXDEV }
	t.Cleanup(func() { rename = renameNoReplace })
	dir := t.TempDir()
	if err := RenameNew(dir, filepath.Join(dir, "x")); !errors.Is(err, syscall.EXDEV) {
		t.Errorf("%v", err)
	}
}
