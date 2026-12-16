package backup

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// handmade is a tar of the entries, as anyone could make it.
func handmade(t *testing.T, all ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range all {
		e.hdr.Size = int64(len(e.data))
		if err := tw.WriteHeader(e.hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func file(name, content string, mode int64) entry {
	return entry{&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode}, []byte(content)}
}

func folder(name string, mode int64) entry {
	return entry{hdr: &tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: mode}}
}

func special(name string, kind byte, link string) entry {
	return entry{hdr: &tar.Header{Name: name, Typeflag: kind, Linkname: link, Mode: 0o644}}
}

func TestExtractRefusesEscapes(t *testing.T) {
	cases := map[string][]entry{
		"parent":           {file("../x", "x", 0o644)},
		"absolute":         {file("/abs", "x", 0o644)},
		"parent inside":    {file("a/../../x", "x", 0o644)},
		"link that leaves": {special("l", tar.TypeSymlink, "../../fuera"), file("l/f", "x", 0o644)},
		"absolute link":    {special("l", tar.TypeSymlink, "/etc")},
		"under a link":     {folder("sub/", 0o755), special("l", tar.TypeSymlink, "sub"), file("l/f", "x", 0o644)},
		"hard link":        {file("x", "x", 0o644), special("h", tar.TypeLink, "x")},
		// Inside by its path alone, but b goes up one level, so the four .. leave dir.
		"through a link": {special("a/b/c/b", tar.TypeSymlink, ".."), special("a/b/c/x", tar.TypeSymlink, "b/../../../..")},
		"device":         {special("dev", tar.TypeChar, "")},
		"block device":   {special("blk", tar.TypeBlock, "")},
		"fifo":           {special("fifo", tar.TypeFifo, "")},
	}
	for name, all := range cases {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			dir := filepath.Join(base, "out")
			sibling := filepath.Join(base, "sibling")
			for _, d := range []string{dir, sibling} {
				if err := os.Mkdir(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			path := gzipped(t, handmade(t, all...))
			err := Extract(t.Context(), path, dir, -1, nil)
			wantKey(t, err, "backup.unsafe_entry")
			_, err = Verify(t.Context(), path, Info{NoWorld: true})
			wantKey(t, err, "backup.unsafe_entry")
			for _, d := range []string{base, sibling} {
				names, err := os.ReadDir(d)
				if err != nil {
					t.Fatal(err)
				}
				if d == sibling && len(names) != 0 || d == base && len(names) != 2 {
					t.Fatalf("%s has %v", d, names)
				}
			}
		})
	}
}

func TestExtractSaysTheNameSafely(t *testing.T) {
	path := gzipped(t, handmade(t, file("../\x1b[31mred", "x", 0o644)))
	err := Extract(t.Context(), path, t.TempDir(), -1, nil)
	wantKey(t, err, "backup.unsafe_entry", "../red")
}

func TestExtractModes(t *testing.T) {
	path := gzipped(t, handmade(t,
		folder("open/", 0o777),
		file("setuid", "x", 0o4755),
		file("none", "x", 0),
		file("rw", "x", 0o666),
		file("open-exec", "x", 0o777),
		file("exec", "x", 0o100),
		folder("closed/", 0),
		file("closed/inside", "x", 0o640),
		folder("open/dir/", 0o1777),
	))
	dir := t.TempDir()
	if err := Extract(t.Context(), path, dir, -1, nil); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]fs.FileMode{
		"setuid": 0o755, "none": 0o600, "rw": 0o644, "open-exec": 0o755, "exec": 0o700,
		"closed": fs.ModeDir | 0o700, "closed/inside": 0o640, "open": fs.ModeDir | 0o755, "open/dir": fs.ModeDir | 0o755,
	} {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != want {
			t.Errorf("%s has mode %v, want %v", name, fi.Mode(), want)
		}
	}
}

func TestExtractLeavesOutTheManifest(t *testing.T) {
	path := gzipped(t, handmade(t, file("a", "a", 0o644), file(ArchiveManifest, "{}", 0o644)))
	dir := t.TempDir()
	if err := Extract(t.Context(), path, dir, -1, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, ArchiveManifest)); !os.IsNotExist(err) {
		t.Fatalf("the manifest was extracted: %v", err)
	}
	if read(t, filepath.Join(dir, "a")) != "a" {
		t.Fatal("a was not extracted")
	}
}

func TestExtractRepeatedEntry(t *testing.T) {
	path := gzipped(t, handmade(t, file("a", "first", 0o644), file("a", "second", 0o600), file(ArchiveManifest, "{}", 0o644)))
	dir := t.TempDir()
	v, err := Check(t.Context(), path, Info{NoWorld: true})
	if err != nil {
		t.Fatal(err)
	}
	if v.Content != int64(len("first")+len("second")) {
		t.Fatalf("Content %d: the manifest does not count, both entries of a do", v.Content)
	}
	var done, total int64
	if err := Extract(t.Context(), path, dir, v.Content, func(d, n int64) { done, total = d, n }); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(dir, "a")); got != "second" {
		t.Fatalf("a reads %q", got)
	}
	if done != total || total != v.Content {
		t.Fatalf("progress ended at %d of %d", done, total)
	}
}

func TestExtractNeedsAnEmptyDir(t *testing.T) {
	path := gzipped(t, handmade(t, file("a", "a", 0o644)))
	dir := tree(t, map[string]string{"there": "x"})
	wantKey(t, Extract(t.Context(), path, dir, -1, nil), "backup.dir_not_empty")
	if read(t, filepath.Join(dir, "there")) != "x" {
		t.Fatal("the folder changed")
	}
	if _, err := os.Lstat(filepath.Join(dir, "a")); !os.IsNotExist(err) {
		t.Fatal("a was extracted")
	}
	err := Extract(t.Context(), path, filepath.Join(t.TempDir(), "missing"), -1, nil)
	wantKey(t, err, "backup.cannot_extract")
}

// An entry that declares more than the archive holds is damaged, and Extract writes only
// what is there, never zeros up to the size the header claims.
func TestExtractStopsAtATruncatedEntry(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "big", Typeflag: tar.TypeReg, Mode: 0o644, Size: 200 << 20}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("only this")); err != nil {
		t.Fatal(err)
	}
	path := gzipped(t, buf.Bytes()) // no more, and no end
	dir := t.TempDir()
	wantKey(t, Extract(t.Context(), path, dir, -1, nil), "backup.corrupt")
	if fi, err := os.Lstat(filepath.Join(dir, "big")); err == nil && fi.Size() > int64(len("only this")) {
		t.Fatalf("big has %d bytes", fi.Size())
	}
	_, err := Check(t.Context(), path, Info{NoWorld: true})
	wantKey(t, err, "backup.corrupt")
}

func TestExtractLimit(t *testing.T) {
	path := gzipped(t, handmade(t, file("a", "0123456789", 0o644), file("b", "0123456789", 0o644)))
	dir := t.TempDir()
	wantKey(t, Extract(t.Context(), path, dir, 15, nil), "backup.corrupt")
	if fi, err := os.Lstat(filepath.Join(dir, "b")); err == nil {
		t.Fatalf("b was written, %d bytes, past the limit", fi.Size())
	}
	if err := Extract(t.Context(), path, t.TempDir(), 20, nil); err != nil {
		t.Fatalf("with the limit of its content: %v", err)
	}
}

// The manifest is in the archive, which anyone in the group can make: it cannot say that
// there is no world to check.
func TestManifestCannotSkipTheWorld(t *testing.T) {
	manifest, _ := json.Marshal(Info{World: "world", NoWorld: true})
	path := gzipped(t, handmade(t, file("server.properties", "x", 0o644), file(ArchiveManifest, string(manifest), 0o644)))
	_, err := Verify(t.Context(), path, Info{})
	wantKey(t, err, "backup.no_level_dat", "world/level.dat")
	if _, err := Verify(t.Context(), path, Info{NoWorld: true}); err != nil {
		t.Fatalf("with NoWorld in the ficha: %v", err)
	}
}

func TestTooManyEntries(t *testing.T) {
	links := []entry{special("a", tar.TypeSymlink, "x"), special("b", tar.TypeSymlink, "x"), special("c", tar.TypeSymlink, "x")}
	files := []entry{file("a", "", 0o644), file("b", "", 0o644), file("c", "", 0o644)}
	for name, c := range map[string]struct {
		limit *int
		all   []entry
	}{"links": {&maxLinks, links}, "entries": {&maxEntries, files}} {
		t.Run(name, func(t *testing.T) {
			was := *c.limit
			*c.limit = 2
			t.Cleanup(func() { *c.limit = was })
			path := gzipped(t, handmade(t, c.all...))
			wantKey(t, Extract(t.Context(), path, t.TempDir(), -1, nil), "backup.corrupt")
			_, err := Check(t.Context(), path, Info{NoWorld: true})
			wantKey(t, err, "backup.corrupt")
		})
	}
}
