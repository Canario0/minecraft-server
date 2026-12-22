// SPDX-License-Identifier: GPL-3.0-only

package backup

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/Canario0/minecraft-server/internal/fsutil"
)

// maxManifest is the most that the manifest of an archive may take.
const maxManifest = 1 << 20

// The most entries, and links, that an archive may have; more is backup.corrupt. A server
// folder has far fewer; the bound keeps what Check and ExtractWith remember small. Variables
// so that a test can lower them.
var (
	maxEntries = 10_000_000
	maxLinks   = 100_000
)

// block is the least that an entry takes on a disk. Each counts at least that much against
// the limit of ExtractWith and, through its wrap, against the room of the disk, so that
// millions of empty entries cannot fill it.
const block = 4096

var zeros = make([]byte, block)

// cost is what an entry that ExtractWith writes counts for: its content, and at least a block.
func cost(hdr *tar.Header) int64 {
	if hdr.Typeflag == tar.TypeReg {
		return max(hdr.Size, block)
	}
	return block
}

// maxName is the most bytes that the name of an entry, or the target of a link, may have:
// PATH_MAX of Linux. It bounds what the checker keeps by bytes too.
const maxName = 4096

// checker tells which entries of an archive are safe to extract. It keeps the links seen,
// to refuse what would be written through one.
type checker struct {
	archive string
	entries int
	links   map[string]bool
}

// check returns the cleaned name of hdr, or backup.unsafe_entry, or backup.corrupt past
// maxEntries entries or maxLinks links.
func (c *checker) check(hdr *tar.Header) (string, error) {
	if c.entries++; c.entries > maxEntries {
		return "", corrupt(c.archive, errors.New("too many entries"))
	}
	name := hdr.Name
	if name == "" || len(name) > maxName || len(hdr.Linkname) > maxName || strings.ContainsRune(name, 0) || path.IsAbs(name) {
		return "", unsafeEntry(name)
	}
	// archive/tar turns a sparse entry into a regular one of its full size, holes as
	// zeros: a few bytes of archive could write any amount. Write never makes them.
	for k := range hdr.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return "", unsafeEntry(name)
		}
	}
	clean := path.Clean(name)
	if !local(clean) {
		return "", unsafeEntry(name)
	}
	switch hdr.Typeflag {
	case tar.TypeDir:
	case tar.TypeReg:
		if clean == "." {
			return "", unsafeEntry(name)
		}
	case tar.TypeSymlink:
		if clean == "." || !linkInside(clean, hdr.Linkname) {
			return "", unsafeEntry(name)
		}
	default: // hard links, devices, FIFOs and anything else
		return "", unsafeEntry(name)
	}
	if c.links == nil {
		c.links = map[string]bool{}
	}
	for p := path.Dir(clean); p != "."; p = path.Dir(p) {
		if c.links[p] {
			return "", unsafeEntry(name)
		}
	}
	if hdr.Typeflag == tar.TypeSymlink {
		if c.links[clean] = true; len(c.links) > maxLinks {
			return "", corrupt(c.archive, errors.New("too many links"))
		}
	} else {
		delete(c.links, clean)
	}
	return clean, nil
}

// skipped reports whether the entry clean is not extracted: the manifest, and what a
// backup leaves out, which a restore never touches.
func skipped(clean string) bool {
	top, _, _ := strings.Cut(clean, "/")
	return clean == ArchiveManifest || slices.Contains(Excluded, top)
}

// fileFailure is an error reading the archive file itself, not what it holds.
type fileFailure struct{ err error }

func (f *fileFailure) Error() string { return f.err.Error() }
func (f *fileFailure) Unwrap() error { return f.err }

// source reads an archive file until ctx ends. progress, if any, is told the bytes read.
type source struct {
	ctx         context.Context
	r           io.Reader
	progress    Progress
	read, total int64
}

func (s *source) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := s.r.Read(p)
	if s.read += int64(n); s.progress != nil && n > 0 {
		s.progress(s.read, s.total)
	}
	if err != nil && err != io.EOF {
		err = &fileFailure{err}
	}
	return n, err
}

// broken is err, from reading the archive at file, in the words of the person.
func broken(ctx context.Context, file string, err error) error {
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return ctx.Err()
	}
	if ff, ok := errors.AsType[*fileFailure](err); ok {
		return cannotRead(file, ff.err)
	}
	if e, ok := errors.AsType[*Error](err); ok {
		return e
	}
	return corrupt(file, err)
}

func corrupt(file string, err error) error {
	return fail(err, "backup.corrupt", shown(filepath.Base(file)))
}

// Verified is what Check learns of an archive.
type Verified struct {
	SHA256 string
	// Content is the sum of the sizes that the entries ExtractWith writes declare, repeated
	// entries included, each at least a block: more than the Content of the backup, and the
	// most that ExtractWith counts. Pass it to ExtractWith as its limit, and check space with it.
	Content int64
}

// Check reads the whole gzip file archive and returns its SHA-256 and the bytes that
// ExtractWith would write. Every entry must be safe and ArchiveManifest must be there. If
// want.SHA256 is not empty and the sum differs, it fails with backup.corrupt.
// <World>/level.dat must be there unless want.NoWorld; World is that of want, or, where
// want has none, that of the manifest. The manifest never says there is no world: it is
// in the archive, which anyone in the group can make, so callers pass the ficha as want.
// progress, if not nil, is told how much of the file has been read.
func Check(ctx context.Context, archive string, want Info, progress Progress) (Verified, error) {
	if err := ctx.Err(); err != nil {
		return Verified{}, err
	}
	f, err := os.Open(archive)
	if err != nil {
		return Verified{}, cannotRead(archive, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return Verified{}, cannotRead(archive, err)
	}
	h := sha256.New()
	src := &source{ctx: ctx, r: io.TeeReader(f, h), progress: progress, total: fi.Size()}
	zr, err := gzip.NewReader(src)
	if err != nil {
		return Verified{}, broken(ctx, archive, err)
	}
	tr := tar.NewReader(zr)
	c := checker{archive: archive}
	var content int64
	var unsafe error // the first unsafe entry; that the archive is damaged is said first
	var manifest []byte
	levels := map[string]bool{} // the names that end in level.dat: whether each is a file
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return Verified{}, broken(ctx, archive, err)
		}
		if unsafe == nil {
			clean, err := c.check(hdr)
			switch {
			case err != nil:
				if e, ok := errors.AsType[*Error](err); ok && e.Msg.Key == "backup.corrupt" {
					return Verified{}, err
				}
				unsafe = err
			case clean == ArchiveManifest:
				manifest = nil
				if hdr.Typeflag == tar.TypeReg && hdr.Size <= maxManifest {
					if manifest, err = io.ReadAll(tr); err != nil {
						return Verified{}, broken(ctx, archive, err)
					}
				}
			default:
				if clean != "." && !skipped(clean) {
					content = addSaturating(content, cost(hdr))
				}
				if path.Base(clean) == "level.dat" {
					levels[clean] = hdr.Typeflag == tar.TypeReg
				}
			}
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return Verified{}, broken(ctx, archive, err)
		}
	}
	// The rest of the gzip stream, which ends with its checksum, and of the file.
	if _, err := io.Copy(io.Discard, zr); err != nil {
		return Verified{}, broken(ctx, archive, err)
	}
	if _, err := io.Copy(io.Discard, src); err != nil {
		return Verified{}, broken(ctx, archive, err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if want.SHA256 != "" && !strings.EqualFold(sum, want.SHA256) {
		return Verified{}, corrupt(archive, nil)
	}
	if unsafe != nil {
		return Verified{}, unsafe
	}
	if manifest == nil {
		return Verified{}, fail(nil, "backup.no_manifest", shown(filepath.Base(archive)))
	}
	var inside Info
	if err := json.Unmarshal(manifest, &inside); err != nil {
		return Verified{}, corrupt(archive, err)
	}
	if !want.NoWorld {
		world := cmp.Or(want.World, inside.World)
		level := path.Clean(world + "/level.dat")
		if world == "" || !levels[level] {
			return Verified{}, fail(nil, "backup.no_level_dat", shown(filepath.Base(archive)), shown(level))
		}
	}
	return Verified{SHA256: sum, Content: content}, nil
}

// addSaturating is a+b for sizes, which are never negative, or MaxInt64 if that is more.
func addSaturating(a, b int64) int64 {
	if b > math.MaxInt64-a {
		return math.MaxInt64
	}
	return a + b
}

// Disk is how ExtractWith uses the disk. The zero value writes to it directly.
type Disk struct {
	SHA256 string                    // of the archive that Check read, which may be another by now; empty is any
	Wrap   func(io.Writer) io.Writer // each file is written through it
	Sync   func(dir *os.File) error  // replaces fsutil.SyncTree
	// Syncing is called once all is written, before the wait for it to be durable.
	Syncing func()
}

// ExtractWith writes the gzip file archive into dir through disk; dir must exist and be empty. It leaves
// out ArchiveManifest, and Excluded, which a restore never touches. On error the caller
// removes dir.
//
// limit is the most bytes it writes, Verified.Content from Check; past it, it stops with
// backup.corrupt before writing them. A negative limit is none, for tools and tests only:
// an archive may declare files of any size. An entry with fewer bytes than its header
// says is backup.corrupt at once. progress is told the bytes written and limit (0 if
// there is none).
//
// It writes through an os.Root of dir and refuses (backup.unsafe_entry) absolute names,
// names that leave dir, links that would, entries below a link, hard links, devices and
// FIFOs. Files are made with O_CREATE|O_EXCL|O_NOFOLLOW; a repeated entry replaces the one
// before. Modes are at most 0755 for folders and executables and 0644 for other files,
// at least 0700 and 0600, without setuid, setgid or sticky; owners are ignored. Once
// all is written it is made durable, before it returns nil.
func ExtractWith(ctx context.Context, archive, dir string, limit int64, progress Progress, disk Disk) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	there, err := os.ReadDir(dir)
	if err != nil {
		return cannotExtract(dir, err)
	}
	if len(there) > 0 {
		return fail(nil, "backup.dir_not_empty", shown(dir))
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return cannotExtract(dir, err)
	}
	defer root.Close()
	d, err := os.Open(dir) // before the first write: see fsutil.SyncTree
	if err != nil {
		return cannotExtract(dir, err)
	}
	defer d.Close()
	f, err := os.Open(archive)
	if err != nil {
		return cannotRead(archive, err)
	}
	defer f.Close()
	x := &extractor{
		ctx:      ctx,
		archive:  archive,
		root:     root,
		limit:    limit,
		progress: progress,
		wrap:     disk.Wrap,
		dirs:     map[string]bool{},
	}
	h := sha256.New()
	src := &source{ctx: ctx, r: io.TeeReader(f, h)}
	zr, err := gzip.NewReader(src)
	if err != nil {
		return broken(ctx, archive, err)
	}
	tr := tar.NewReader(zr)
	c := checker{archive: archive}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return broken(ctx, archive, err)
		}
		clean, err := c.check(hdr)
		if err != nil {
			return err
		}
		if clean != "." && !skipped(clean) {
			if err := x.entry(clean, hdr, tr); err != nil {
				return err
			}
		}
	}
	if _, err := io.Copy(io.Discard, zr); err != nil { // to its checksum
		return broken(ctx, archive, err)
	}
	if _, err := io.Copy(io.Discard, src); err != nil {
		return broken(ctx, archive, err)
	}
	if disk.SHA256 != "" && !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), disk.SHA256) {
		return corrupt(archive, nil)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if disk.Syncing != nil {
		disk.Syncing()
	}
	sync := disk.Sync
	if sync == nil {
		sync = fsutil.SyncTree
	}
	if err := sync(d); err != nil {
		return cannotExtract(dir, err)
	}
	return ctx.Err()
}

type extractor struct {
	ctx      context.Context
	archive  string
	root     *os.Root
	limit    int64
	written  int64
	progress Progress
	wrap     func(io.Writer) io.Writer
	dirs     map[string]bool // already charged
	meta     io.Writer       // what is not content goes through wrap here
}

// charge counts n bytes that clean takes on the disk besides its content.
func (x *extractor) charge(clean string, n int64) error {
	if x.meta == nil {
		x.meta = io.Discard
		if x.wrap != nil {
			x.meta = x.wrap(io.Discard)
		}
	}
	if _, err := x.meta.Write(zeros[:n]); err != nil {
		return cannotExtract(clean, err)
	}
	return nil
}

func (x *extractor) tick(n int64) {
	x.written += n
	if x.progress != nil {
		x.progress(x.written, max(x.limit, 0))
	}
}

// fileMode and dirMode are the permissions that an entry of mode gets.
func fileMode(mode int64) fs.FileMode {
	perm := fs.FileMode(mode).Perm()
	if perm&0o111 != 0 {
		return perm&0o755 | 0o700
	}
	return perm&0o644 | 0o600
}

func dirMode(mode int64) fs.FileMode { return fs.FileMode(mode).Perm()&0o755 | 0o700 }

// entry writes the entry clean, whose content tr has.
func (x *extractor) entry(clean string, hdr *tar.Header, tr io.Reader) error {
	if err := x.ctx.Err(); err != nil {
		return err
	}
	c := cost(hdr)
	if x.limit >= 0 && c > x.limit-x.written {
		return corrupt(x.archive, errors.New("more content than was verified"))
	}
	if parent := path.Dir(clean); parent != "." {
		if err := x.root.MkdirAll(parent, 0o700); err != nil {
			return cannotExtract(parent, err)
		}
		for p := parent; p != "."; p = path.Dir(p) {
			if !x.dirs[p] {
				if err := x.charge(p, block); err != nil { // the disk only: Check does not see it
					return err
				}
			}
			x.dirs[p] = true
		}
	}
	if hdr.Typeflag == tar.TypeReg {
		c -= hdr.Size // counted as it is written
	}
	if err := x.charge(clean, c); err != nil {
		return err
	}
	x.tick(c)
	old, err := x.root.Lstat(clean)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return cannotExtract(clean, err)
	}
	if exists && !(hdr.Typeflag == tar.TypeDir && old.IsDir()) {
		if err := x.root.Remove(clean); err != nil { // an entry again
			return cannotExtract(clean, err)
		}
	}
	switch hdr.Typeflag {
	case tar.TypeDir:
		if !exists || !old.IsDir() {
			if err := x.root.Mkdir(clean, 0o700); err != nil {
				return cannotExtract(clean, err)
			}
		}
		x.dirs[clean] = true
		d, err := x.root.OpenFile(clean, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
		if err != nil {
			return cannotExtract(clean, err)
		}
		defer d.Close()
		if err := d.Chmod(dirMode(hdr.Mode)); err != nil {
			return cannotExtract(clean, err)
		}
	case tar.TypeSymlink:
		if err := x.root.Symlink(hdr.Linkname, clean); err != nil {
			return cannotExtract(clean, err)
		}
	case tar.TypeReg:
		return x.file(clean, fileMode(hdr.Mode), hdr.Size, tr)
	}
	return nil
}

// errShort is an entry with fewer bytes than its header says.
var errShort = errors.New("an entry ends before its size")

// copyAll copies n bytes of r to w, or fails with errShort if r has fewer: it never writes
// what r does not have.
func copyAll(ctx context.Context, w io.Writer, r io.Reader, n int64, tick func(int64)) error {
	buf := make([]byte, min(chunk, max(n, 1)))
	for n > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		m, err := r.Read(buf[:min(int64(len(buf)), n)])
		if m > 0 {
			if _, werr := w.Write(buf[:m]); werr != nil {
				return werr
			}
			n -= int64(m)
			tick(int64(m))
		}
		switch {
		case n > 0 && (err == io.EOF || err == io.ErrUnexpectedEOF):
			return &readFailure{errShort}
		case err != nil && err != io.EOF:
			return &readFailure{err}
		}
	}
	return nil
}

func (x *extractor) file(clean string, mode fs.FileMode, size int64, tr io.Reader) error {
	out, err := x.root.OpenFile(clean, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return cannotExtract(clean, err)
	}
	defer out.Close()
	var w io.Writer = out
	if x.wrap != nil {
		w = x.wrap(w)
	}
	err = copyAll(x.ctx, w, tr, size, x.tick)
	if rf, ok := errors.AsType[*readFailure](err); ok {
		return broken(x.ctx, x.archive, rf.err)
	}
	if err != nil {
		if x.ctx.Err() != nil && errors.Is(err, x.ctx.Err()) {
			return x.ctx.Err()
		}
		return cannotExtract(clean, err)
	}
	if err := out.Chmod(mode); err != nil {
		return cannotExtract(clean, err)
	}
	if err := out.Close(); err != nil {
		return cannotExtract(clean, err)
	}
	return nil
}
