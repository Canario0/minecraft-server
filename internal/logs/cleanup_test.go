// SPDX-License-Identifier: GPL-3.0-only

package logs

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestRemoveRotated(t *testing.T) {
	server, outside := t.TempDir(), t.TempDir()
	dir := filepath.Join(server, folderName)
	now := time.Now()
	old, recent := now.Add(-30*24*time.Hour), now.Add(-time.Hour)
	files := map[string]time.Time{
		"2026-01-01-1.log.gz":     old,
		"2026-01-02-1.log.gz":     old,
		"2026-12-21-1.log.gz":     recent,
		"latest.log":              old,
		"2026-01-03-1.log":        old,
		"notes.gz":                old,
		"sub/2026-01-04-1.log.gz": old,
		"y.log.gz/inside":         old,
	}
	for name, at := range files {
		p := filepath.Join(dir, name)
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte("12345"), 0o644))
		must(t, os.Chtimes(p, at, at))
	}
	target := filepath.Join(outside, "2026-01-05-1.log.gz")
	must(t, os.WriteFile(target, nil, 0o644))
	must(t, os.Chtimes(target, old, old))
	must(t, os.Symlink(target, filepath.Join(dir, "x.log.gz")))
	ts := []unix.Timespec{unix.NsecToTimespec(old.UnixNano()), unix.NsecToTimespec(old.UnixNano())}
	must(t, unix.UtimesNanoAt(unix.AT_FDCWD, filepath.Join(dir, "x.log.gz"), ts, unix.AT_SYMLINK_NOFOLLOW))
	must(t, os.Chtimes(filepath.Join(dir, "y.log.gz"), old, old))

	n, size, err := RemoveRotated(server, now.Add(-14*24*time.Hour))
	if err != nil || n != 2 || size != 10 {
		t.Fatalf("%d files, %d bytes, %v", n, size, err)
	}
	var left []string
	must(t, filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		rel, _ := filepath.Rel(dir, p)
		left = append(left, rel)
		return err
	}))
	want := []string{".", "2026-01-03-1.log", "2026-12-21-1.log.gz", "latest.log", "notes.gz", "sub", "sub/2026-01-04-1.log.gz", "x.log.gz", "y.log.gz", "y.log.gz/inside"}
	if !slices.Equal(left, want) {
		t.Errorf("left %q", left)
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("the file outside: %v", err)
	}
}

func TestRemoveRotatedNeverThroughALinkedFolder(t *testing.T) {
	server, outside := t.TempDir(), t.TempDir()
	old := time.Now().Add(-30 * 24 * time.Hour)
	p := filepath.Join(outside, "2026-01-01-1.log.gz")
	must(t, os.WriteFile(p, nil, 0o644))
	must(t, os.Chtimes(p, old, old))
	must(t, os.Symlink(outside, filepath.Join(server, folderName)))
	if n, _, err := RemoveRotated(server, time.Now()); n != 0 || err == nil {
		t.Errorf("%d removed, %v", n, err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Errorf("removed through the link: %v", err)
	}
}

func TestRemoveRotatedWithoutFolder(t *testing.T) {
	if n, size, err := RemoveRotated(t.TempDir(), time.Now()); n != 0 || size != 0 || err != nil {
		t.Errorf("%d %d %v", n, size, err)
	}
}
