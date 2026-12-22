// SPDX-License-Identifier: GPL-3.0-only

package backup

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Names that only Linux keeps as they are: a line break, bytes that are not UTF-8.
func TestOddNames(t *testing.T) {
	long := strings.Repeat("d", 50) + "/" + strings.Repeat("e", 50) + "/" + strings.Repeat("f", 50) + "/" + strings.Repeat("g", 47)
	if len(long) != 200 {
		t.Fatalf("the long path has %d characters", len(long))
	}
	files := map[string]string{
		"world/level.dat":    "level",
		"line\nbreak":        "1",
		"not utf8 \xff\xfe":  "2",
		"with  spaces / x y": "3",
		long:                 "4",
	}
	dir := tree(t, files)
	path, _, err := archive(t, Source{Dir: dir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := extract(t.Context(), path, out, -1, nil); err != nil {
		t.Fatal(err)
	}
	var got []string
	err = filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(out, p)
		got = append(got, rel)
		if want := files[rel]; read(t, p) != want {
			t.Errorf("%q reads %q, want %q", rel, read(t, p), want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for name := range files {
		want = append(want, name)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("extracted %q, want %q", got, want)
	}
	if _, err := os.Lstat(filepath.Join(out, ArchiveManifest)); !os.IsNotExist(err) {
		t.Fatal("the manifest was extracted")
	}
}
