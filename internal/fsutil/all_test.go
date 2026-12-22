// SPDX-License-Identifier: GPL-3.0-only

package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWriteAll(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "sub", "b")
	must(t, os.MkdirAll(filepath.Dir(b), 0o755))
	must(t, os.WriteFile(a, []byte("a1"), 0o640))
	must(t, os.WriteFile(b, []byte("b1"), 0o600))
	writes := []Write{{Path: a, Data: []byte("a2"), Old: []byte("a1"), Mode: 0o640}, {Path: b, Data: []byte("b2"), Old: []byte("b1"), Mode: 0o600}}
	if err := WriteAll(writes, os.Rename); err != nil && !errors.Is(err, ErrNotDurable) {
		t.Fatal(err)
	}
	same(t, a, "a2", 0o640)
	same(t, b, "b2", 0o600)
	left(t, dir)
}

// When the second file cannot be put in place, the first goes back to what it was.
func TestWriteAllPutsTheFirstBack(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	must(t, os.WriteFile(a, []byte("a1"), 0o640))
	must(t, os.WriteFile(b, []byte("b1"), 0o600))
	calls := 0
	rename := func(from, to string) error {
		calls++
		if calls == 2 {
			return errors.New("the disk is full")
		}
		return os.Rename(from, to)
	}
	writes := []Write{{Path: a, Data: []byte("a2"), Old: []byte("a1"), Mode: 0o640}, {Path: b, Data: []byte("b2"), Old: []byte("b1"), Mode: 0o600}}
	var failed *WriteError
	if err := WriteAll(writes, rename); !errors.As(err, &failed) || failed.Path != b || failed.Err.Error() != "the disk is full" {
		t.Fatalf("%v", err)
	}
	same(t, a, "a1", 0o640)
	same(t, b, "b1", 0o600)
	left(t, dir)

	// A temporary file that cannot be written: nothing is touched.
	must(t, os.Chmod(dir, 0o500))
	defer os.Chmod(dir, 0o700)
	if os.Geteuid() != 0 {
		if err := WriteAll(writes, os.Rename); !errors.As(err, &failed) || failed.Path != a {
			t.Fatalf("written in a folder that cannot be written: %v", err)
		}
		same(t, a, "a1", 0o640)
		same(t, b, "b1", 0o600)
	}
}

// When the first file cannot get its old content back either, the old content stays in
// a file next to it, which is said, and nothing else is left.
func TestWriteAllCannotPutBack(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	must(t, os.WriteFile(a, []byte("a1"), 0o640))
	must(t, os.WriteFile(b, []byte("b1"), 0o600))
	calls := 0
	rename := func(from, to string) error {
		calls++
		if calls >= 2 {
			return errors.New("the disk is full")
		}
		return os.Rename(from, to)
	}
	writes := []Write{{Path: a, Data: []byte("a2"), Old: []byte("a1"), Mode: 0o640}, {Path: b, Data: []byte("b2"), Old: []byte("b1"), Mode: 0o600}}
	var kept *PutBackError
	if err := WriteAll(writes, rename); !errors.As(err, &kept) || kept.Err.Path != b || len(kept.Kept) != 1 {
		t.Fatalf("%#v", err)
	}
	same(t, a, "a2", 0o640)
	same(t, b, "b1", 0o600)
	same(t, kept.Kept[a], "a1", 0o640)
	if filepath.Dir(kept.Kept[a]) != dir {
		t.Errorf("kept in %s", kept.Kept[a])
	}
	if names := files(dir); names != filepath.Base(kept.Kept[a])+" a b" || !strings.Contains(kept.Kept[a], keptMark) {
		t.Errorf("left %v", names)
	}
}

// A WriteAll that ended between its renames is undone at the next start; what it left
// when it ended before, or after all of them, is only removed.
func TestRecover(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "sub", "b")
	must(t, os.MkdirAll(filepath.Dir(b), 0o755))
	token := "0123456789abcdef"
	put := func(path, text string) { must(t, os.WriteFile(path, []byte(text), 0o640)) }
	// a was put in place, b was not.
	put(a, "a2")
	must(t, writeNew(beside(a, placedMark, token), record([]byte("a2")), 0o600))
	put(beside(a, oldMark, token), "a1")
	put(b, "b1")
	put(beside(b, newMark, token), "b2")
	must(t, writeNew(beside(b, placedMark, token), record([]byte("b2")), 0o600))
	put(beside(b, oldMark, token), "b1")
	// Another one that had not begun to put them in place, one that had ended, and one
	// whose cleanup ended after the new contents: none of them is undone.
	put(beside(a, newMark, "fedcba9876543210"), "x")
	put(beside(b, oldMark, "00000000000000ff"), "y")
	put(beside(a, oldMark, "00000000000000ee"), "a0")
	// Not ours, and what is kept.
	put(filepath.Join(dir, ".a.saving-new-mine"), "z")
	put(filepath.Join(dir, ".a.saving-new-abcd"), "z")
	put(filepath.Join(dir, ".a.saving-new-notahexadecimal!"), "z")
	put(filepath.Join(dir, ".a.tmp-123"), "z")
	put(beside(a, keptMark, "1111111111111111"), "k")

	got := Recover([]string{a, b})
	if len(got) != 1 || got[0].Path != a || got[0].Kept != "" || got[0].Err != nil || got[0].Changed {
		t.Errorf("%+v", got)
	}
	same(t, a, "a1", 0o640)
	same(t, b, "b1", 0o640)
	if names := files(dir); names != ".a.kept-1111111111111111 .a.saving-new-abcd .a.saving-new-mine .a.saving-new-notahexadecimal! .a.tmp-123 a b" {
		t.Errorf("left %v", names)
	}
	if got := Recover([]string{a, b}); got != nil {
		t.Errorf("again: %+v", got)
	}
}

// A file that has been changed by hand since it was put in place is left as it is, and
// its old content is kept, not put over it.
func TestRecoverAfterAnEdit(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	token := "0123456789abcdef"
	put := func(path, text string) { must(t, os.WriteFile(path, []byte(text), 0o640)) }
	put(beside(a, placedMark, token), "a2") // what was put in place
	put(a, "mine")                          // and then edited: another file
	put(beside(a, oldMark, token), "a1")
	put(beside(b, newMark, token), "b2")
	put(b, "b1")
	got := Recover([]string{a, b})
	want := beside(a, keptMark, token)
	if len(got) != 1 || !got[0].Changed || got[0].Kept != want || got[0].Err != nil {
		t.Fatalf("%+v", got)
	}
	same(t, a, "mine", 0o640)
	same(t, want, "a1", 0o640)
	if names := files(dir); names != ".a.kept-0123456789abcdef a b" {
		t.Errorf("left %v", names)
	}
	// What is kept stays.
	if got := Recover([]string{a, b}); got != nil || files(dir) != ".a.kept-0123456789abcdef a b" {
		t.Errorf("again: %+v %s", got, files(dir))
	}
}

// A file edited in place since it was put there, as nano, vim or echo >> do, is the
// same file with another content: it is left as it is, and its old content is kept.
func TestRecoverAfterAnEditInPlace(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	token := "0123456789abcdef"
	put := func(path, text string) { must(t, os.WriteFile(path, []byte(text), 0o640)) }
	put(a, "a2")
	must(t, writeNew(beside(a, placedMark, token), record([]byte("a2")), 0o600))
	put(beside(a, oldMark, token), "a1")
	put(beside(b, newMark, token), "b2")
	put(b, "b1")
	f, err := os.OpenFile(a, os.O_WRONLY|os.O_APPEND, 0)
	must(t, err)
	_, err = f.WriteString(" and mine")
	must(t, err)
	must(t, f.Close())
	got := Recover([]string{a, b})
	want := beside(a, keptMark, token)
	if len(got) != 1 || !got[0].Changed || got[0].Kept != want || got[0].Err != nil {
		t.Fatalf("%+v", got)
	}
	same(t, a, "a2 and mine", 0o640)
	same(t, want, "a1", 0o640)
	same(t, b, "b1", 0o640)
}

// The record of what was put in place can be missing or cut short. Only a record that says that the file has what was put
// there lets its old content back over it; anything else keeps the file as it is.
func TestRecoverWithAnyRecord(t *testing.T) {
	sum := record([]byte("a2"))
	for _, tt := range []struct {
		name    string
		record  []byte // nil: there is none
		changed bool
	}{
		{"ours", sum, false},
		{"missing", nil, true},
		{"cut short", sum[:20], true},
		{"of other content", record([]byte("a3")), true},
		{"not hexadecimal", append([]byte("zz"), sum[2:]...), true},
		{"empty", []byte{}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
			token := "0123456789abcdef"
			put := func(path, text string) { must(t, os.WriteFile(path, []byte(text), 0o640)) }
			put(a, "a2") // put in place, as WriteAll left it
			put(beside(a, oldMark, token), "a1")
			if tt.record != nil {
				must(t, writeNew(beside(a, placedMark, token), tt.record, 0o600))
			}
			put(beside(b, newMark, token), "b2") // not yet
			put(b, "b1")
			got := Recover([]string{a, b})
			if len(got) != 1 || got[0].Path != a || got[0].Changed != tt.changed || got[0].Err != nil {
				t.Fatalf("%+v", got)
			}
			want, kept := "a1", ""
			if tt.changed {
				want, kept = "a2", ".a.kept-0123456789abcdef "
				same(t, beside(a, keptMark, token), "a1", 0o640)
			}
			same(t, a, want, 0o640)
			same(t, b, "b1", 0o640)
			if names := files(dir); names != kept+"a b" {
				t.Errorf("left %v", names)
			}
		})
	}
}

// What WriteAll records of a file that it puts in place is what it wrote, and not a
// name of the file, which an edit in place would also change.
func TestWriteAllRecordsWhatItWrote(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	must(t, os.WriteFile(a, []byte("a1"), 0o640))
	must(t, os.WriteFile(b, []byte("b1"), 0o640))
	var seen []byte
	calls := 0
	rename := func(from, to string) error {
		if calls++; calls == 2 { // a is in place
			found, _ := filepath.Glob(filepath.Join(dir, ".a"+placedMark+"*"))
			if len(found) == 1 {
				seen, _ = os.ReadFile(found[0])
				if info, err := os.Stat(found[0]); err == nil && info.Mode().Perm() != 0o600 {
					t.Errorf("mode %v", info.Mode())
				}
			}
			if ours, err := os.Stat(a); err == nil && len(found) == 1 {
				if placed, err := os.Stat(found[0]); err == nil && os.SameFile(ours, placed) {
					t.Error("a link to the file")
				}
			}
		}
		return os.Rename(from, to)
	}
	if err := WriteAll([]Write{{Path: a, Data: []byte("a2"), Old: []byte("a1"), Mode: 0o640}, {Path: b, Data: []byte("b2"), Old: []byte("b1"), Mode: 0o640}}, rename); err != nil && !errors.Is(err, ErrNotDurable) {
		t.Fatal(err)
	}
	if string(seen) != string(record([]byte("a2"))) {
		t.Errorf("recorded %q", seen)
	}
	left(t, dir)
}

// What WriteAtomic left is removed, and nothing else.
func TestRemoveTemps(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{".a.tmp-123", ".a.tmp-", ".a.tmp-12x", ".b.tmp-9", ".c.tmp-1", "123", "a"} {
		must(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
	}
	must(t, os.Mkdir(filepath.Join(dir, ".a.tmp-77"), 0o755))
	RemoveTemps(dir, []string{"a", "b"})
	if names := files(dir); names != ".a.tmp- .a.tmp-12x .a.tmp-77 .c.tmp-1 123 a" {
		t.Errorf("left %v", names)
	}
}

// files are the names under dir, in order.
func files(dir string) string {
	var names []string
	filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if path != dir && (!d.IsDir() || strings.HasPrefix(d.Name(), ".")) {
			names = append(names, filepath.Base(path))
		}
		return nil
	})
	slices.Sort(names)
	return strings.Join(names, " ")
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func same(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != content {
		t.Errorf("%s: %q %v, want %q", path, data, err, content)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != mode {
		t.Errorf("%s: mode %v %v, want %v", path, st.Mode().Perm(), err, mode)
	}
}

// left fails if a temporary file is left in dir or under it.
func left(t *testing.T, dir string) {
	t.Helper()
	filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Base(path)[0] == '.' {
			t.Errorf("left: %s", path)
		}
		return nil
	})
}

func TestWriteAllNothing(t *testing.T) {
	if err := WriteAll(nil, os.Rename); err != nil {
		t.Errorf("err = %v, want nil", err)
	}
}

func TestPutBackErrorIsStable(t *testing.T) {
	kept := map[string]string{"/c": "/c.old", "/a": "/a.old", "/b": "/b.old"}
	err := &PutBackError{Err: &WriteError{Path: "/d", Err: errors.New("full")}, Kept: kept}
	want := "/d: full; with the new content: /a (the old one is in /a.old), /b (the old one is in /b.old), /c (the old one is in /c.old)"
	for range 20 {
		if got := err.Error(); got != want {
			t.Fatalf("got  %s\nwant %s", got, want)
		}
	}
}
