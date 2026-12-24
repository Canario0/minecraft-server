// SPDX-License-Identifier: GPL-3.0-only

package mods

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

type fakeInfo struct{ sys any }

func (fakeInfo) Name() string       { return "a.jar" }
func (fakeInfo) Size() int64        { return 0 }
func (fakeInfo) Mode() fs.FileMode  { return 0o644 }
func (fakeInfo) ModTime() time.Time { return time.Time{} }
func (fakeInfo) IsDir() bool        { return false }
func (i fakeInfo) Sys() any         { return i.sys }

func TestOwnedByRoot(t *testing.T) {
	for _, tt := range []struct {
		sys   any
		owner int
		root  bool
	}{
		{&syscall.Stat_t{Uid: 0}, 0, true},
		{&syscall.Stat_t{Uid: 1000}, 1000, false},
		{nil, -1, false},
	} {
		info := fakeInfo{tt.sys}
		if got := Owner(info); got != tt.owner || ownedByRoot(info) != tt.root {
			t.Errorf("%v: owner %d, root %v", tt.sys, got, ownedByRoot(info))
		}
	}
}

func TestScanKeepsRootFresh(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.jar"), []byte("jar"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer func(was func(fs.FileInfo) bool) { isRoot = was }(isRoot)
	var f Folder
	for _, root := range []bool{true, false, true} {
		isRoot = func(fs.FileInfo) bool { return root }
		jars, _, err := f.Scan(dir)
		if err != nil || len(jars) != 1 || jars[0].Root != root {
			t.Fatalf("want root %v: %v %v", root, jars, err)
		}
	}
}
