// SPDX-License-Identifier: GPL-3.0-only

package fsutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSyncTree(t *testing.T) {
	dir := t.TempDir()
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := os.MkdirAll(filepath.Join(dir, "a/b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a/b/f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", filepath.Join(dir, "a/l")); err != nil {
		t.Fatal(err)
	}
	if err := SyncTree(d); err != nil {
		t.Fatal(err)
	}
	d.Close()
	if err := SyncTree(d); err == nil {
		t.Fatal("no error from a closed folder")
	}
}
