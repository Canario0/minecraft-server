// Package fsutil holds small filesystem helpers.
package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrNotDurable is in the error of WriteAtomic when the new content is in place, but
// may not survive a power cut.
var ErrNotDurable = errors.New("the new content is in place, but it may not survive a power cut")

// WriteAtomic replaces path with data so that readers see either the old or the
// new content, never a partial file. The result has exactly the given mode,
// whatever the umask.
func WriteAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := writeTemp(dir, filepath.Base(path), data, mode)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := SyncDir(dir); err != nil {
		return fmt.Errorf("%w: %w", ErrNotDurable, err)
	}
	return nil
}

// SyncDir forces the entries of dir to disk.
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// writeTemp creates, fills and syncs a temp file next to the target, removing
// it on any failure.
func writeTemp(dir, base string, data []byte, mode os.FileMode) (name string, err error) {
	f, err := os.CreateTemp(dir, "."+base+".tmp-*")
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	if _, err = f.Write(data); err != nil {
		return "", err
	}
	// Chmod is not subject to the umask, unlike the mode given at creation.
	if err = f.Chmod(mode); err != nil {
		return "", err
	}
	if err = f.Sync(); err != nil {
		return "", err
	}
	if err = f.Close(); err != nil {
		return "", err
	}
	return f.Name(), nil
}

// Move renames from to to, and forces both folders to disk.
func Move(from, to string) error { return MoveWith(from, to, os.Rename) }

// MoveWith is Move with another rename.
func MoveWith(from, to string, rename func(from, to string) error) error {
	if err := rename(from, to); err != nil {
		return err
	}
	if err := SyncDir(filepath.Dir(from)); err != nil {
		return err
	}
	if filepath.Dir(to) == filepath.Dir(from) {
		return nil
	}
	return SyncDir(filepath.Dir(to))
}
