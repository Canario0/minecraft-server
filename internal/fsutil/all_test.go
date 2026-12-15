package fsutil

import (
	"errors"
	"os"
	"path/filepath"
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
	if err := WriteAllWith(writes, rename); err == nil || err.Error() != "the disk is full" {
		t.Fatalf("%v", err)
	}
	same(t, a, "a1", 0o640)
	same(t, b, "b1", 0o600)
	left(t, dir)

	// A temporary file that cannot be written: nothing is touched.
	must(t, os.Chmod(dir, 0o500))
	defer os.Chmod(dir, 0o700)
	if os.Geteuid() != 0 {
		if err := WriteAll(writes); err == nil {
			t.Fatal("written in a folder that cannot be written")
		}
		same(t, a, "a1", 0o640)
		same(t, b, "b1", 0o600)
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
