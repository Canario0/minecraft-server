// SPDX-License-Identifier: GPL-3.0-only

package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// tree makes a server folder with files, named by their slash path, and returns it.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func server(t *testing.T) string {
	return tree(t, map[string]string{
		"world/level.dat":     "level",
		"mods/a.jar":          "a jar",
		"server.properties":   "level-name=world\n",
		"logs/latest.log":     "a log",
		"crash-reports/c.txt": "a crash",
		".mcsctl/stage/x":     "staged",
	})
}

var someInfo = Info{
	ID:          "20261216-120000-ABCDE",
	Created:     time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC),
	Kind:        Manual,
	Loader:      "fabric",
	GameVersion: "1.21.11",
	World:       "world",
	Version:     "test",
}

// archive writes a backup of src, gzipped as the store will, to a file and returns its path.
func archive(t *testing.T, src Source, copied func(string)) (string, Info, error) {
	t.Helper()
	var buf bytes.Buffer
	info, err := Write(t.Context(), &buf, src, someInfo, nil, copied)
	if err != nil {
		return "", info, err
	}
	return gzipped(t, buf.Bytes()), info, nil
}

// gzipped writes data, gzipped, to a new file and returns its path.
func gzipped(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backup.tar.gz")
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out.Bytes(), 0o640); err != nil {
		t.Fatal(err)
	}
	return path
}

type entry struct {
	hdr  *tar.Header
	data []byte
}

func entries(t *testing.T, path string) []entry {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	var all []entry
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return all
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, entry{hdr, data})
	}
}

// fileNames are the names of the entries of path that are not folders.
func fileNames(t *testing.T, path string) []string {
	var names []string
	for _, e := range entries(t, path) {
		if e.hdr.Typeflag != tar.TypeDir {
			names = append(names, e.hdr.Name)
		}
	}
	return names
}

func wantKey(t *testing.T, err error, key string, args ...string) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v (%T), want a *backup.Error with %s", err, err, key)
	}
	if e.Msg.Key != key {
		t.Fatalf("key %s (%v), want %s", e.Msg.Key, e.Msg.Args, key)
	}
	for _, a := range args {
		if !slices.Contains(e.Msg.Args, a) {
			t.Fatalf("%s has arguments %q, want %q among them", key, e.Msg.Args, a)
		}
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestWriteLeavesOutLogs(t *testing.T) {
	dir := server(t)
	path, info, err := archive(t, Source{Dir: dir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"mods/a.jar", "server.properties", "world/level.dat", ArchiveManifest}
	if got := fileNames(t, path); !slices.Equal(got, want) {
		t.Fatalf("entries %q, want %q", got, want)
	}
	for _, e := range entries(t, path) {
		for _, x := range Excluded {
			if e.hdr.Name == x || strings.HasPrefix(e.hdr.Name, x+"/") {
				t.Errorf("entry %s is left out", e.hdr.Name)
			}
		}
	}
	all := entries(t, path)
	var inArchive Info
	if err := json.Unmarshal(all[len(all)-1].data, &inArchive); err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(inArchive)
	b, _ := json.Marshal(info)
	if !bytes.Equal(a, b) {
		t.Fatalf("manifest %s, returned %s", a, b)
	}
	if want := int64(len("a jar") + len("level-name=world\n") + len("level")); info.Content != want {
		t.Fatalf("Content %d, want %d", info.Content, want)
	}
	if info.ID != someInfo.ID || info.Loader != "fabric" {
		t.Fatalf("info %+v lost what it was given", info)
	}
	total, err := Measure(t.Context(), Source{Dir: dir})
	if err != nil || total != info.Content {
		t.Fatalf("Measure = %d, %v; want %d", total, err, info.Content)
	}
}

func TestWriteProgress(t *testing.T) {
	dir := server(t)
	var last, total int64
	_, err := Write(t.Context(), io.Discard, Source{Dir: dir}, someInfo,
		func(d, n int64) { last, total = d, n }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if last != total || total == 0 {
		t.Fatalf("progress ended at %d of %d", last, total)
	}
}

func sum(t *testing.T, path string) string {
	h := sha256.Sum256([]byte(read(t, path)))
	return hex.EncodeToString(h[:])
}

func TestVerify(t *testing.T) {
	dir := server(t)
	path, info, err := archive(t, Source{Dir: dir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := verify(t.Context(), path, Info{World: "world"})
	if err != nil {
		t.Fatal(err)
	}
	if got != sum(t, path) {
		t.Fatalf("sum %s, want %s", got, sum(t, path))
	}
	info.SHA256 = got
	if _, err := verify(t.Context(), path, info); err != nil {
		t.Fatalf("with its own sum: %v", err)
	}
	info.SHA256 = strings.Repeat("0", 64)
	_, err = verify(t.Context(), path, info)
	wantKey(t, err, "backup.corrupt")

	data := []byte(read(t, path))
	data[len(data)/2] ^= 0xff
	broken := filepath.Join(t.TempDir(), "broken.tar.gz")
	if err := os.WriteFile(broken, data, 0o640); err != nil {
		t.Fatal(err)
	}
	_, err = verify(t.Context(), broken, Info{World: "world"})
	wantKey(t, err, "backup.corrupt")

	if err := os.Remove(filepath.Join(dir, "world", "level.dat")); err != nil {
		t.Fatal(err)
	}
	path, _, err = archive(t, Source{Dir: dir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = verify(t.Context(), path, Info{World: "world"})
	wantKey(t, err, "backup.no_level_dat")
	if _, err := verify(t.Context(), path, Info{World: "world", NoWorld: true}); err != nil {
		t.Fatalf("with NoWorld: %v", err)
	}
}

func TestVerifyNeedsTheManifest(t *testing.T) {
	path := gzipped(t, handmade(t, file("world/level.dat", "level", 0o644)))
	_, err := verify(t.Context(), path, Info{World: "world"})
	wantKey(t, err, "backup.no_manifest")
}

func TestLinkOutsideFails(t *testing.T) {
	dir := tree(t, map[string]string{"server.properties": "x"})
	elsewhere := tree(t, map[string]string{"level.dat": "level"})
	if err := os.Symlink(elsewhere, filepath.Join(dir, "world")); err != nil {
		t.Fatal(err)
	}
	_, _, err := archive(t, Source{Dir: dir}, nil)
	wantKey(t, err, "backup.link_outside", "world")
	_, err = Measure(t.Context(), Source{Dir: dir})
	wantKey(t, err, "backup.link_outside", "world")

	dir = tree(t, map[string]string{"sub/b": "b", "world/level.dat": "level"})
	if err := os.Symlink("sub/b", filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "sub"), filepath.Join(dir, "world", "abs")); err != nil {
		t.Fatal(err)
	}
	path, _, err := archive(t, Source{Dir: dir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verify(t.Context(), path, Info{World: "world"}); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := extract(t.Context(), path, out, -1, nil); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(filepath.Join(out, "a")); err != nil || target != "sub/b" {
		t.Fatalf("a links to %q, %v; want sub/b", target, err)
	}
	if got := read(t, filepath.Join(out, "a")); got != "b" {
		t.Fatalf("a reads %q", got)
	}
	// An absolute link inside the folder is kept relative, so that it works where it is extracted.
	if target, err := os.Readlink(filepath.Join(out, "world", "abs")); err != nil || target != "../sub" {
		t.Fatalf("world/abs links to %q, %v; want ../sub", target, err)
	}
}

func count(names []string, name string) int {
	n := 0
	for _, x := range names {
		if x == name {
			n++
		}
	}
	return n
}

func TestFileChangesDuringCopy(t *testing.T) {
	const p = "world/playerdata/p.dat"
	files := map[string]string{"world/level.dat": "level", p: "player"}

	t.Run("once", func(t *testing.T) {
		dir := tree(t, files)
		changed := false
		path, info, err := archive(t, Source{Dir: dir}, func(rel string) {
			if rel == p && !changed {
				changed = true
				appendTo(t, filepath.Join(dir, p), " and more")
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if n := count(fileNames(t, path), p); n != 2 {
			t.Fatalf("%d entries of %s, want 2", n, p)
		}
		if len(info.Unsteady) != 0 {
			t.Fatalf("Unsteady %q", info.Unsteady)
		}
		if want := int64(len("level") + len("player and more")); info.Content != want {
			t.Fatalf("Content %d, want %d", info.Content, want)
		}
		out := t.TempDir()
		if err := extract(t.Context(), path, out, -1, nil); err != nil {
			t.Fatal(err)
		}
		if got := read(t, filepath.Join(out, p)); got != "player and more" {
			t.Fatalf("extracted %q", got)
		}
	})

	t.Run("always", func(t *testing.T) {
		dir := tree(t, files)
		path, info, err := archive(t, Source{Dir: dir}, func(rel string) {
			if rel == p {
				appendTo(t, filepath.Join(dir, p), "+")
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(info.Unsteady, []string{p}) {
			t.Fatalf("Unsteady %q, want %q", info.Unsteady, p)
		}
		if n := count(fileNames(t, path), p); n != 3 {
			t.Fatalf("%d entries of %s, want 3", n, p)
		}
		if _, err := verify(t.Context(), path, Info{World: "world"}); err != nil {
			t.Fatal(err)
		}
	})
}

func appendTo(t *testing.T, path, text string) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Error(err)
		return
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Error(err)
	}
}

func TestFileShrinksDuringCopy(t *testing.T) {
	const p = "world/region/r.0.0.mca"
	dir := tree(t, map[string]string{"world/level.dat": "level", p: "0123456789"})
	done := false
	path, info, err := archive(t, Source{Dir: dir}, func(rel string) {
		if rel == p && !done {
			done = true
			if err := os.Truncate(filepath.Join(dir, p), 5); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := count(fileNames(t, path), p); n != 2 {
		t.Fatalf("%d entries of %s, want 2", n, p)
	}
	if len(info.Unsteady) != 0 {
		t.Fatalf("Unsteady %q", info.Unsteady)
	}
	if _, err := verify(t.Context(), path, Info{World: "world"}); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := extract(t.Context(), path, out, -1, nil); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(out, p)); got != "01234" {
		t.Fatalf("extracted %q", got)
	}
}

// A file that shrinks while it is copied is padded with zeros to the size in its header.
func TestCopyPadsAFileThatShrank(t *testing.T) {
	var out bytes.Buffer
	n, err := copyExactly(t.Context(), &out, strings.NewReader("abc"), 6, nil)
	if err != nil || n != 3 {
		t.Fatalf("copied %d, %v; want 3 bytes", n, err)
	}
	if out.String() != "abc\x00\x00\x00" {
		t.Fatalf("wrote %q", out.String())
	}
	out.Reset()
	if _, err := copyExactly(t.Context(), &out, strings.NewReader("abcdef"), 4, nil); err != nil || out.String() != "abcd" {
		t.Fatalf("wrote %q, %v", out.String(), err)
	}
}

func TestFileVanishesDuringCopy(t *testing.T) {
	dir := tree(t, map[string]string{"world/level.dat": "level", "a.txt": "a", "b.txt": "b"})
	path, info, err := archive(t, Source{Dir: dir}, func(rel string) {
		if rel == "a.txt" {
			if err := os.Remove(filepath.Join(dir, "b.txt")); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(fileNames(t, path), "b.txt") {
		t.Fatal("b.txt is in the archive")
	}
	if !slices.Equal(info.Unsteady, []string{"b.txt"}) {
		t.Fatalf("Unsteady %q, want b.txt", info.Unsteady)
	}
}

func TestSpecialFilesAreLeftOut(t *testing.T) {
	dir := tree(t, map[string]string{"world/level.dat": "level"})
	if err := syscall.Mkfifo(filepath.Join(dir, "world", "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	path, _, err := archive(t, Source{Dir: dir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(fileNames(t, path), "world/pipe") {
		t.Fatal("the FIFO is in the archive")
	}
}

func TestCancelled(t *testing.T) {
	dir := server(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := Write(ctx, io.Discard, Source{Dir: dir}, someInfo, nil, func(string) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Write: %v, want context.Canceled", err)
	}

	path, _, err := archive(t, Source{Dir: dir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verify(ctx, path, Info{World: "world"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Verify: %v, want context.Canceled", err)
	}
	if err := extract(ctx, path, t.TempDir(), -1, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Extract: %v, want context.Canceled", err)
	}
	if _, err := Measure(ctx, Source{Dir: dir}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Measure: %v, want context.Canceled", err)
	}
}

func TestKindTemporary(t *testing.T) {
	for k, want := range map[Kind]bool{Automatic: true, BeforeRestore: true, Manual: false, BeforeDelete: false} {
		if k.Temporary() != want {
			t.Errorf("%s.Temporary() = %v", k, !want)
		}
	}
}

// archiveHooked is archive with a hook just before each file or folder is opened.
func archiveHooked(t *testing.T, src Source, beforeOpen func(string)) (string, Info, error) {
	t.Helper()
	var buf bytes.Buffer
	info, err := write(t.Context(), &buf, src, someInfo, nil, nil, beforeOpen)
	if err != nil {
		return "", info, err
	}
	return gzipped(t, buf.Bytes()), info, nil
}

func TestFileVanishesBeforeItIsOpened(t *testing.T) {
	dir := tree(t, map[string]string{"world/level.dat": "level", "b.txt": "b"})
	path, info, err := archiveHooked(t, Source{Dir: dir}, func(rel string) {
		if rel == "b.txt" {
			if err := os.Remove(filepath.Join(dir, "b.txt")); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(fileNames(t, path), "b.txt") {
		t.Fatal("b.txt is in the archive")
	}
	if !slices.Equal(info.Unsteady, []string{"b.txt"}) {
		t.Fatalf("Unsteady %q, want b.txt", info.Unsteady)
	}
}

// os.Root follows a link in the last part of a name even with O_NOFOLLOW, so a file
// swapped for a link after Lstat must be noticed by what is opened.
func TestFileSwappedForALink(t *testing.T) {
	secret := tree(t, map[string]string{"s": "secret"})
	for name, target := range map[string]string{
		"inside":  "../level.dat",
		"outside": filepath.Join(secret, "s"),
	} {
		t.Run(name, func(t *testing.T) {
			const p = "world/playerdata/p.dat"
			dir := tree(t, map[string]string{"world/level.dat": "level", p: "player"})
			path, info, err := archiveHooked(t, Source{Dir: dir}, func(rel string) {
				if rel == p {
					full := filepath.Join(dir, p)
					if fi, err := os.Lstat(full); err == nil && fi.Mode().IsRegular() {
						if err := os.Remove(full); err != nil {
							t.Error(err)
						}
						if err := os.Symlink(target, full); err != nil {
							t.Error(err)
						}
					}
				}
			})
			if err != nil {
				t.Fatalf("%v (%v)", err, errors.Unwrap(err))
			}
			for _, e := range entries(t, path) {
				if e.hdr.Name == p || bytes.Contains(e.data, []byte("secret")) {
					t.Fatalf("entry %s (%q) is in the archive", e.hdr.Name, e.data)
				}
			}
			if !slices.Equal(info.Unsteady, []string{p}) {
				t.Fatalf("Unsteady %q, want %s", info.Unsteady, p)
			}
		})
	}
}

func TestFolderSwappedForALink(t *testing.T) {
	dir := tree(t, map[string]string{"world/level.dat": "level", "world/sub/x": "x", "mods/a.jar": "a"})
	path, info, err := archiveHooked(t, Source{Dir: dir}, func(rel string) {
		if rel == "world/sub" {
			full := filepath.Join(dir, "world", "sub")
			if err := os.RemoveAll(full); err != nil {
				t.Error(err)
			}
			if err := os.Symlink("../mods", full); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range fileNames(t, path) {
		if strings.HasPrefix(name, "world/sub/") {
			t.Fatalf("%s is in the archive: the walk went into the link", name)
		}
	}
	if !slices.Equal(info.Unsteady, []string{"world/sub"}) {
		t.Fatalf("Unsteady %q, want world/sub", info.Unsteady)
	}
}

// The same with a link to a folder next to it, which os.Root follows.
func TestFolderSwappedForALinkToItsNeighbour(t *testing.T) {
	dir := tree(t, map[string]string{"world/level.dat": "level", "world/sub/x": "x", "world/other/secret": "a"})
	path, info, err := archiveHooked(t, Source{Dir: dir}, func(rel string) {
		if full := filepath.Join(dir, "world", "sub"); rel == "world/sub" {
			if err := errors.Join(os.RemoveAll(full), os.Symlink("other", full)); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := fileNames(t, path); slices.Contains(got, "world/sub/secret") {
		t.Errorf("the walk went into the link: %q", got)
	}
	if !slices.Equal(info.Unsteady, []string{"world/sub"}) {
		t.Errorf("Unsteady %q, want world/sub", info.Unsteady)
	}
}

// A file that is written again with the same size is copied again.
func TestFileRewrittenWithTheSameSize(t *testing.T) {
	dir := tree(t, map[string]string{"world/level.dat": "old"})
	full, times := filepath.Join(dir, "world", "level.dat"), 0
	path, _, err := archive(t, Source{Dir: dir}, func(rel string) {
		if times++; rel == "world/level.dat" && times == 1 {
			later := time.Now().Add(time.Hour)
			if err := errors.Join(os.WriteFile(full, []byte("new"), 0o644), os.Chtimes(full, later, later)); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	last := ""
	for _, e := range entries(t, path) {
		if e.hdr.Name == "world/level.dat" {
			last = string(e.data)
		}
	}
	if last != "new" {
		t.Errorf("the backup has %q", last)
	}
}

// A link is inside if where it goes, worked out from its folder, is inside the folder of
// the server; it is kept cleaned. Absolute targets count by the real path too.
func TestLinksAreKeptCleaned(t *testing.T) {
	real := tree(t, map[string]string{"world/level.dat": "level", "y": "y", "sub/z": "z"})
	if err := os.Symlink("sub/../y", filepath.Join(real, "x")); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(resolved, "sub", "z"), filepath.Join(real, "world", "z")); err != nil {
		t.Fatal(err)
	}
	// The server folder through a link of its own, so its absolute path is not the real one.
	via := filepath.Join(t.TempDir(), "server")
	if err := os.Symlink(real, via); err != nil {
		t.Fatal(err)
	}
	path, _, err := archive(t, Source{Dir: via}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := extract(t.Context(), path, out, -1, nil); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"x": "y", "world/z": "../sub/z"} {
		if got, err := os.Readlink(filepath.Join(out, name)); err != nil || got != want {
			t.Errorf("%s links to %q, %v; want %q", name, got, err, want)
		}
	}
	if read(t, filepath.Join(out, "world", "z")) != "z" {
		t.Fatal("world/z does not lead to sub/z")
	}
}

// Each folder is read from the folder that was opened, so swapping a folder above for a
// link midway does not change what is read below it.
func TestParentSwappedForALink(t *testing.T) {
	dir := tree(t, map[string]string{"world/level.dat": "level", "world/a/f1": "1", "world/a/f2": "mine", "other/f2": "other"})
	swapped := false
	path, _, err := archiveHooked(t, Source{Dir: dir}, func(rel string) {
		if rel == "world/a/f1" && !swapped {
			swapped = true
			a := filepath.Join(dir, "world", "a")
			if err := os.Rename(a, a+"-old"); err != nil {
				t.Error(err)
			}
			if err := os.Symlink("../other", a); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries(t, path) {
		if e.hdr.Name == "world/a/f2" && string(e.data) != "mine" {
			t.Fatalf("world/a/f2 has %q, read through the link", e.data)
		}
	}
	if !slices.Contains(fileNames(t, path), "world/a/f2") {
		t.Fatal("world/a/f2 is not in the archive")
	}
}

func TestReplacedFilesInTheArchive(t *testing.T) {
	dir := tree(t, map[string]string{
		"whitelist.json":        "of now",
		"server.properties":     "white-list=true\n",
		"config/whitelist.json": "not at the top",
		"real.txt":              "behind the link",
	})
	for name, mode := range map[string]os.FileMode{"whitelist.json": 0o640, "server.properties": 0o600} {
		if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("real.txt", filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	src := Source{Dir: dir, Replace: map[string][]byte{
		"whitelist.json":    []byte("the true one, which is longer"),
		"server.properties": nil,
		"link.txt":          []byte("not over a link"),
		"missing.txt":       []byte("nowhere"),
	}}
	path, info, err := archive(t, src, func(rel string) {
		if rel == "whitelist.json" { // it does not count, as it is not what was copied
			if err := os.WriteFile(filepath.Join(dir, rel), []byte("changed meanwhile"), 0o640); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Unsteady) != 0 {
		t.Errorf("unsteady %q", info.Unsteady)
	}
	want := map[string]string{
		"config/whitelist.json": "not at the top",
		"link.txt":              "",
		"real.txt":              "behind the link",
		"server.properties":     "",
		"whitelist.json":        "the true one, which is longer",
	}
	var size int64
	for _, e := range entries(t, path) {
		if e.hdr.Typeflag == tar.TypeDir || e.hdr.Name == ArchiveManifest {
			continue
		}
		content, there := want[e.hdr.Name]
		if delete(want, e.hdr.Name); !there || string(e.data) != content {
			t.Errorf("%s has %q, want %q", e.hdr.Name, e.data, content)
		}
		size += int64(len(content))
		if e.hdr.Name == "whitelist.json" && e.hdr.Mode != 0o640 || e.hdr.Name == "server.properties" && e.hdr.Mode != 0o600 {
			t.Errorf("%s has mode %o", e.hdr.Name, e.hdr.Mode)
		}
		if link := e.hdr.Typeflag == tar.TypeSymlink; link != (e.hdr.Name == "link.txt") {
			t.Errorf("%s is a link: %v", e.hdr.Name, link)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing %v", want)
	}
	total, err := Measure(t.Context(), src)
	if err != nil || info.Content != size || total != size {
		t.Errorf("Content %d, Measure %d, %v; want %d", info.Content, total, err, size)
	}
}
