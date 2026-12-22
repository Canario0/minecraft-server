// SPDX-License-Identifier: GPL-3.0-only

package backup

import (
	"archive/tar"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Whatever the entries are, nothing is written outside the folder, no link leaves it, and
// what Check refuses for its names is refused too when it is extracted.
// Each line of the plan is an entry: its kind, its name and, for a link, its target.
func FuzzExtractStaysInside(f *testing.F) {
	f.Add("d a\nf a/x\nl a/b ../a\nf a/b/c")
	f.Add("l a ..\nf a/x")
	f.Add("l a/b/c/b ..\nl a/b/c/x b/../../../..")
	f.Add("d a\nl a b\nd b\nf a/x\nf ../out2")
	f.Fuzz(func(t *testing.T, plan string) {
		var all []entry
		for line := range strings.Lines(plan) {
			kind, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
			name, target, _ := strings.Cut(rest, " ")
			switch {
			case len(all) == 20 || len(rest) > 200 || strings.ContainsRune(rest, 0), kind != "d" && strings.HasSuffix(name, "/"): // the writer of tar refuses them
				return
			case kind == "d":
				all = append(all, folder(name, 0o755))
			case kind == "l":
				all = append(all, special(name, tar.TypeSymlink, target))
			default:
				all = append(all, file(name, "x", 0o644))
			}
		}
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(base, "out")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		path := gzipped(t, handmade(t, all...))
		extracted := extract(t.Context(), path, dir, -1, nil)
		if _, err := verify(t.Context(), path, Info{NoWorld: true}); key(err) == "backup.unsafe_entry" && extracted == nil {
			t.Error("extracted, but Check refuses it")
		}
		if out, err := os.ReadDir(base); err != nil || len(out) != 1 {
			t.Fatalf("outside: %v %v", out, err)
		}
		err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.Type() != fs.ModeSymlink {
				return err
			}
			if to, err := filepath.EvalSymlinks(p); err == nil && to != dir && !strings.HasPrefix(to, dir+"/") {
				t.Errorf("%s goes to %s", p, to)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}
