// SPDX-License-Identifier: GPL-3.0-only

package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Only a regular file of at most max bytes is read: never a named pipe, which would
// make the reader wait for ever, nor what a link points to.
func TestReadRegular(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadRegular(file, 4); err != nil || string(got) != "data" {
		t.Errorf("file: %q, %v", got, err)
	}
	if _, err := ReadRegular(file, 3); !errors.Is(err, ErrTooBig) {
		t.Errorf("big: %v", err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRegular(fifo, 4); !errors.Is(err, ErrNotRegular) {
		t.Errorf("fifo: %v", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRegular(link, 4); !errors.Is(err, ErrSymlink) {
		t.Errorf("link: %v", err)
	}
	if got, err := ReadLinked(link, 4); err != nil || string(got) != "data" {
		t.Errorf("link that is followed: %q, %v", got, err)
	}
	for _, to := range []string{fifo, os.DevNull} {
		other := filepath.Join(dir, "to-"+filepath.Base(to))
		if err := os.Symlink(to, other); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadLinked(other, 4); !errors.Is(err, ErrNotRegular) {
			t.Errorf("link to %s: %v", to, err)
		}
	}
	if _, err := ReadRegular(dir, 4); !errors.Is(err, syscall.EISDIR) {
		t.Errorf("folder: %v", err)
	}
	if _, err := ReadRegular(filepath.Join(dir, "none"), 4); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("none: %v", err)
	}
	if err := os.WriteFile(file, []byte(strings.Repeat("x", 10)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRegular(file, 9); !errors.Is(err, ErrTooBig) {
		t.Errorf("grown: %v", err)
	}
}
