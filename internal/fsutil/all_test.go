package fsutil

import (
	"errors"
	"os"
	"path/filepath"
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
	if err := WriteAll(writes); err != nil && !errors.Is(err, ErrNotDurable) {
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
	if err := WriteAllWith(writes, rename); !errors.As(err, &failed) || failed.Path != b || failed.Err.Error() != "the disk is full" {
		t.Fatalf("%v", err)
	}
	same(t, a, "a1", 0o640)
	same(t, b, "b1", 0o600)
	left(t, dir)

	// A temporary file that cannot be written: nothing is touched.
	must(t, os.Chmod(dir, 0o500))
	defer os.Chmod(dir, 0o700)
	if os.Geteuid() != 0 {
		if err := WriteAll(writes); !errors.As(err, &failed) || failed.Path != a {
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
	if err := WriteAllWith(writes, rename); !errors.As(err, &kept) || kept.Err.Path != b || len(kept.Kept) != 1 {
		t.Fatalf("%#v", err)
	}
	same(t, a, "a2", 0o640)
	same(t, b, "b1", 0o600)
	same(t, kept.Kept[a], "a1", 0o640)
	if filepath.Dir(kept.Kept[a]) != dir {
		t.Errorf("kept in %s", kept.Kept[a])
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 3 {
		t.Errorf("left %v", entries)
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
	put(beside(a, oldMark, token), "a1")
	put(b, "b1")
	put(beside(b, newMark, token), "b2")
	put(beside(b, oldMark, token), "b1")
	// Another one that had not begun to put them in place, and one that had ended.
	put(beside(a, newMark, "fedcba9876543210"), "x")
	put(beside(b, oldMark, "00000000000000ff"), "y")
	// Not ours.
	put(filepath.Join(dir, ".a.mcsctl-new-mine"), "z")
	put(filepath.Join(dir, ".a.tmp-123"), "z")

	got := Recover([]string{a, b})
	if len(got) != 1 || got[0].Path != a || got[0].Kept != "" || got[0].Err != nil {
		t.Errorf("%+v", got)
	}
	same(t, a, "a1", 0o640)
	same(t, b, "b1", 0o640)
	var names []string
	filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if !d.IsDir() {
			names = append(names, filepath.Base(path))
		}
		return nil
	})
	if strings.Join(names, " ") != ".a.mcsctl-new-mine .a.tmp-123 a b" {
		t.Errorf("left %v", names)
	}
	if got := Recover([]string{a, b}); got != nil {
		t.Errorf("again: %+v", got)
	}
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
