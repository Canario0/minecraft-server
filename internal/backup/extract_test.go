// SPDX-License-Identifier: GPL-3.0-only

package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// extract is ExtractWith straight to the disk.
func extract(ctx context.Context, archive, dir string, limit int64, progress Progress) error {
	return ExtractWith(ctx, archive, dir, limit, progress, Disk{})
}

// verify is the SHA-256 that Check gives.
func verify(ctx context.Context, archive string, want Info) (string, error) {
	v, err := Check(ctx, archive, want, nil)
	return v.SHA256, err
}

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
			err := extract(t.Context(), path, dir, -1, nil)
			wantKey(t, err, "backup.unsafe_entry")
			_, err = verify(t.Context(), path, Info{NoWorld: true})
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
	err := extract(t.Context(), path, t.TempDir(), -1, nil)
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
	if err := extract(t.Context(), path, dir, -1, nil); err != nil {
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
	if err := extract(t.Context(), path, dir, -1, nil); err != nil {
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
	v, err := Check(t.Context(), path, Info{NoWorld: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v.Content != 2*block {
		t.Fatalf("Content %d: the manifest does not count, both entries of a do, a block each", v.Content)
	}
	var done, total int64
	if err := extract(t.Context(), path, dir, v.Content, func(d, n int64) { done, total = d, n }); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(dir, "a")); got != "second" {
		t.Fatalf("a reads %q", got)
	}
	if done != total || total != v.Content {
		t.Fatalf("progress ended at %d of %d", done, total)
	}
}

// quota fails writes once more than max bytes went through it, as a disk at its reserve.
type quota struct {
	n   *int64
	max int64
}

func (q quota) Write(p []byte) (int, error) {
	if *q.n += int64(len(p)); *q.n > q.max {
		return 0, syscall.ENOSPC
	}
	return len(p), nil
}

// Every entry counts at least a block, also one without content, against the limit and
// the room of the disk: millions of them cannot fill it.
func TestEmptyEntriesCount(t *testing.T) {
	all := []entry{file(ArchiveManifest, "{}", 0o644)}
	for i := range 50 {
		all = append(all, file(fmt.Sprint("f", i), "", 0o644), folder(fmt.Sprint("d", i), 0o755), special(fmt.Sprint("l", i), tar.TypeSymlink, "f0"))
	}
	path := gzipped(t, handmade(t, all...))
	v, err := Check(t.Context(), path, Info{NoWorld: true}, nil)
	if err != nil || v.Content != 150*block {
		t.Fatalf("Content %d, %v", v.Content, err)
	}
	made := func(dir string) int {
		es, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		return len(es)
	}
	dir := t.TempDir()
	wantKey(t, extract(t.Context(), path, dir, 10*block, nil), "backup.corrupt")
	if n := made(dir); n > 10 {
		t.Errorf("%d entries made past the limit", n)
	}
	var n int64
	dir = t.TempDir()
	err = ExtractWith(t.Context(), path, dir, -1, nil, Disk{Wrap: func(io.Writer) io.Writer { return quota{&n, 10 * block} }})
	if !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("%v", err)
	}
	if n := made(dir); n > 10 {
		t.Errorf("%d entries made past the room", n)
	}
}

func TestExtractNeedsAnEmptyDir(t *testing.T) {
	path := gzipped(t, handmade(t, file("a", "a", 0o644)))
	dir := tree(t, map[string]string{"there": "x"})
	wantKey(t, extract(t.Context(), path, dir, -1, nil), "backup.dir_not_empty")
	if read(t, filepath.Join(dir, "there")) != "x" {
		t.Fatal("the folder changed")
	}
	if _, err := os.Lstat(filepath.Join(dir, "a")); !os.IsNotExist(err) {
		t.Fatal("a was extracted")
	}
	err := extract(t.Context(), path, filepath.Join(t.TempDir(), "missing"), -1, nil)
	wantKey(t, err, "backup.cannot_extract")
}

// An entry that declares more than the archive holds is damaged, and ExtractWith writes only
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
	wantKey(t, extract(t.Context(), path, dir, -1, nil), "backup.corrupt")
	if fi, err := os.Lstat(filepath.Join(dir, "big")); err == nil && fi.Size() > int64(len("only this")) {
		t.Fatalf("big has %d bytes", fi.Size())
	}
	_, err := Check(t.Context(), path, Info{NoWorld: true}, nil)
	wantKey(t, err, "backup.corrupt")
}

func TestExtractLimit(t *testing.T) {
	path := gzipped(t, handmade(t, file("a", "0123456789", 0o644), file("b", "0123456789", 0o644)))
	dir := t.TempDir()
	wantKey(t, extract(t.Context(), path, dir, 2*block-1, nil), "backup.corrupt")
	if fi, err := os.Lstat(filepath.Join(dir, "b")); err == nil {
		t.Fatalf("b was written, %d bytes, past the limit", fi.Size())
	}
	if err := extract(t.Context(), path, t.TempDir(), 2*block, nil); err != nil {
		t.Fatalf("with the limit of its content: %v", err)
	}
}

// The manifest is in the archive, which anyone in the group can make: it cannot say that
// there is no world to check.
func TestManifestCannotSkipTheWorld(t *testing.T) {
	manifest, _ := json.Marshal(Info{World: "world", NoWorld: true})
	path := gzipped(t, handmade(t, file("server.properties", "x", 0o644), file(ArchiveManifest, string(manifest), 0o644)))
	_, err := verify(t.Context(), path, Info{})
	wantKey(t, err, "backup.no_level_dat", "world/level.dat")
	if _, err := verify(t.Context(), path, Info{NoWorld: true}); err != nil {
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
			wantKey(t, extract(t.Context(), path, t.TempDir(), -1, nil), "backup.corrupt")
			_, err := Check(t.Context(), path, Info{NoWorld: true}, nil)
			wantKey(t, err, "backup.corrupt")
		})
	}
}

// rawBlock is a tar header block made by hand, of the USTAR format, or of the old GNU one
// if gnu.
func rawBlock(name string, kind byte, size int64, gnu bool) []byte {
	b := make([]byte, 512)
	copy(b[0:], name)
	copy(b[100:], "0000644\x00")
	copy(b[108:], "0000000\x00")
	copy(b[116:], "0000000\x00")
	copy(b[124:], fmt.Sprintf("%011o\x00", size))
	copy(b[136:], "00000000000\x00")
	b[156] = kind
	if gnu {
		copy(b[257:], "ustar  \x00")
	} else {
		copy(b[257:], "ustar\x0000")
	}
	for i := 148; i < 156; i++ {
		b[i] = ' '
	}
	sum := 0
	for _, c := range b {
		sum += int(c)
	}
	copy(b[148:], fmt.Sprintf("%06o\x00 ", sum))
	return b
}

func padded(b []byte) []byte {
	for len(b)%512 != 0 {
		b = append(b, 0)
	}
	return b
}

// paxRecord is one record of a PAX header: its length, counting itself, then key=value.
func paxRecord(k, v string) string {
	body := " " + k + "=" + v + "\n"
	n := len(body)
	for len(body)+len(strconv.Itoa(n)) != n {
		n = len(body) + len(strconv.Itoa(n))
	}
	return strconv.Itoa(n) + body
}

// A sparse entry is read as a file of its full size with zeros for the holes: a few bytes
// of archive could fill the disk. archive/tar cannot write one, so it is made by hand.
func TestSparseEntriesAreRefused(t *testing.T) {
	manifest := `{"no_world":true}`
	end := append(append(rawBlock(ArchiveManifest, '0', int64(len(manifest)), false), padded([]byte(manifest))...), make([]byte, 1024)...)
	records := paxRecord("GNU.sparse.size", strconv.Itoa(200<<20)) + paxRecord("GNU.sparse.numblocks", "1") +
		paxRecord("GNU.sparse.map", "0,1") + paxRecord("GNU.sparse.name", "big")
	var pax []byte
	pax = append(pax, rawBlock("pax", 'x', int64(len(records)), false)...)
	pax = append(pax, padded([]byte(records))...)
	pax = append(pax, rawBlock("sparsefile", '0', 1, false)...)
	pax = append(pax, padded([]byte("A"))...)
	old := append(rawBlock("big", 'S', 0, true), end...)
	for name, raw := range map[string][]byte{"pax": append(pax, end...), "old gnu": old} {
		t.Run(name, func(t *testing.T) {
			path := gzipped(t, raw)
			_, err := Check(t.Context(), path, Info{NoWorld: true}, nil)
			wantKey(t, err, "backup.unsafe_entry", "big")
			dir := t.TempDir()
			wantKey(t, extract(t.Context(), path, dir, 200<<20, nil), "backup.unsafe_entry")
			if names, _ := os.ReadDir(dir); len(names) != 0 {
				t.Fatalf("%s has %v", dir, names)
			}
		})
	}
}

func TestLongNamesAreRefused(t *testing.T) {
	// One long part, so that without the check it fails at once and does not make
	// thousands of folders.
	long := strings.Repeat("x", maxName+1)
	for name, e := range map[string]entry{
		"name":   file(long, "x", 0o644),
		"target": special("l", tar.TypeSymlink, strings.Repeat("./", maxName/2)+"x"),
	} {
		t.Run(name, func(t *testing.T) {
			path := gzipped(t, handmade(t, e))
			wantKey(t, extract(t.Context(), path, t.TempDir(), -1, nil), "backup.unsafe_entry")
			_, err := Check(t.Context(), path, Info{NoWorld: true}, nil)
			wantKey(t, err, "backup.unsafe_entry")
		})
	}
}

func TestContentNeverWraps(t *testing.T) {
	if got := addSaturating(math.MaxInt64-1, 5); got != math.MaxInt64 {
		t.Fatalf("got %d", got)
	}
	if got := addSaturating(2, 3); got != 5 {
		t.Fatalf("got %d", got)
	}
}

// writes counts what each file write gets, and fails after fail bytes.
type writes struct {
	w    io.Writer
	n    *int64
	fail int64
}

func (c writes) Write(p []byte) (int, error) {
	if *c.n+int64(len(p)) > c.fail {
		return 0, syscall.ENOSPC
	}
	n, err := c.w.Write(p)
	*c.n += int64(n)
	return n, err
}

func TestExtractWritesThroughWrap(t *testing.T) {
	path := gzipped(t, handmade(t, file("a", "12345", 0o644), file("b/c", "678", 0o644), file(ArchiveManifest, "{}", 0o644)))
	var n int64
	wrap := func(w io.Writer) io.Writer { return writes{w, &n, math.MaxInt64} }
	// a, b/c and the folder b: a block each
	if err := ExtractWith(t.Context(), path, t.TempDir(), 2*block, nil, Disk{Wrap: wrap}); err != nil || n != 3*block {
		t.Fatalf("%d bytes through it: %v", n, err)
	}
	n = 0
	wrap = func(w io.Writer) io.Writer { return writes{w, &n, 6} }
	err := ExtractWith(t.Context(), path, t.TempDir(), 2*block, nil, Disk{Wrap: wrap})
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("%v", err)
	}
	wantKey(t, err, "backup.cannot_extract")
}

func TestExtractRefusesAnotherArchiveThanTheChecked(t *testing.T) {
	path := gzipped(t, handmade(t, file("a", "12345", 0o644), file(ArchiveManifest, "{}", 0o644)))
	v, err := Check(t.Context(), path, Info{NoWorld: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ExtractWith(t.Context(), path, t.TempDir(), -1, nil, Disk{SHA256: v.SHA256}); err != nil {
		t.Errorf("the same: %v", err)
	}
	other := gzipped(t, handmade(t, file("a", "54321", 0o644), file(ArchiveManifest, "{}", 0o644)))
	wantKey(t, ExtractWith(t.Context(), other, t.TempDir(), -1, nil, Disk{SHA256: v.SHA256}), "backup.corrupt")
}

func TestExtractSyncsOnceAfterTheLastWrite(t *testing.T) {
	path := gzipped(t, handmade(t, folder("d", 0o755), file("d/a", "12345", 0o644), file("b/c", "678", 0o755), special("l", tar.TypeSymlink, "b/c")))
	broken := errors.New("write-back failed")
	for _, want := range []error{nil, broken} {
		dir := t.TempDir()
		var syncs int
		var said bool
		var written, atSync int64
		err := ExtractWith(t.Context(), path, dir, -1, nil, Disk{
			Wrap:    func(w io.Writer) io.Writer { return writes{w, &written, math.MaxInt64} },
			Syncing: func() { said = syncs == 0 && read(t, filepath.Join(dir, "l")) == "678" },
			Sync: func(d *os.File) error {
				syncs++
				atSync = written
				if d.Name() != dir {
					t.Errorf("synced %s, not %s", d.Name(), dir)
				}
				if read(t, filepath.Join(dir, "d/a")) != "12345" || read(t, filepath.Join(dir, "l")) != "678" {
					t.Error("not everything is there")
				}
				return want
			},
		})
		if !errors.Is(err, want) {
			t.Errorf("got %v, want %v", err, want)
		}
		if want != nil {
			wantKey(t, err, "backup.cannot_extract")
		}
		if !said {
			t.Error("the wait for the disk was not said just before it")
		}
		if syncs != 1 || atSync != written {
			t.Errorf("%d syncs, at %d of %d bytes", syncs, atSync, written)
		}
	}
}

func TestCheckSaysHowFarItIs(t *testing.T) {
	path := gzipped(t, handmade(t, file("a", strings.Repeat("x", 1<<20), 0o644), file(ArchiveManifest, "{}", 0o644)))
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	var last int64
	if _, err := Check(t.Context(), path, Info{NoWorld: true}, func(done, total int64) {
		if done < last || total != fi.Size() {
			t.Errorf("%d of %d after %d", done, total, last)
		}
		last = done
	}); err != nil {
		t.Fatal(err)
	}
	if last != fi.Size() {
		t.Errorf("it ended at %d of %d", last, fi.Size())
	}
}

// A manifest that is a link, or too big, is none, and one without a world has no level.dat.
func TestVerifyReadsOnlyAGoodManifest(t *testing.T) {
	level := file("level.dat", "level", 0o644)
	for name, tt := range map[string]struct {
		manifest entry
		want     string
	}{
		"a folder": {folder(ArchiveManifest, 0o755), "backup.no_manifest"},
		"too big":  {file(ArchiveManifest, `{"world":"."}`+strings.Repeat(" ", maxManifest), 0o644), "backup.no_manifest"},
		"no JSON":  {file(ArchiveManifest, "{", 0o644), "backup.corrupt"},
		"no world": {file(ArchiveManifest, "{}", 0o644), "backup.no_level_dat"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := verify(t.Context(), gzipped(t, handmade(t, level, tt.manifest)), Info{})
			wantKey(t, err, tt.want)
		})
	}
}

// The folder that a backup leaves out does not count as content, as it is not written.
func TestWhatIsLeftOutIsNoContent(t *testing.T) {
	path := gzipped(t, handmade(t, folder("./", 0o755), file("a", "x", 0o644), file(Excluded[0]+"/b", "x", 0o644), file(ArchiveManifest, "{}", 0o644)))
	v, err := Check(t.Context(), path, Info{NoWorld: true}, nil)
	if err != nil || v.Content != block {
		t.Errorf("content %d %v, want %d", v.Content, err, block)
	}
}
