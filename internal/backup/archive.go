// SPDX-License-Identifier: GPL-3.0-only

package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// retries is how many more times a file that changed while it was copied is added again.
const retries = 2

// chunk is how much is copied between two looks at the context.
const chunk = 64 << 10

// Measure returns what a backup of src copies, in bytes.
func Measure(ctx context.Context, src Source) (int64, error) {
	w, err := newWalker(ctx, src.Dir)
	if err != nil {
		return 0, err
	}
	defer w.root.Close()
	var total int64
	err = w.walk(w.root, ".", func(p place, fi fs.FileInfo) error {
		switch {
		case fi.Mode().IsRegular():
			size := fi.Size()
			if data, ok := src.Replace[p.rel]; ok {
				size = int64(len(data))
			}
			total += size
		case fi.Mode()&fs.ModeSymlink != 0:
			if _, err := w.link(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	}, func(string) {})
	return total, err
}

// Write writes the tar of src to w, then info as ArchiveManifest, with its Content and
// Unsteady filled. copied, nil in production, runs after each file is copied. A file that
// src replaces is not opened, nor looked at again.
//
// It reads src.Dir through an os.Root, so nothing outside it is read even if something
// is swapped for a link meanwhile. os.Root follows a link in the last part of a name,
// O_NOFOLLOW or not, so what is opened is compared with what Lstat saw: a file or folder
// swapped since counts as changed, and a folder swapped is never gone into. A file is
// opened only if Lstat says it is regular, and with O_NONBLOCK, so a FIFO never blocks it.
// A file whose size, time or identity changed while it was copied is added again at the
// end, where it wins when the archive is extracted, up to retries more times; then it is
// named in Unsteady. To stop it midway, cancel ctx or fail a write to w: it returns at
// once, and w holds a part of a tar.
func Write(ctx context.Context, w io.Writer, src Source, info Info, progress Progress, copied func(rel string)) (Info, error) {
	return write(ctx, w, src, info, progress, copied, nil)
}

// write is Write; beforeOpen, for tests, runs just before each file or folder is opened.
func write(ctx context.Context, w io.Writer, src Source, info Info, progress Progress, copied, beforeOpen func(rel string)) (Info, error) {
	total, err := Measure(ctx, src)
	if err != nil {
		return info, err
	}
	wk, err := newWalker(ctx, src.Dir)
	if err != nil {
		return info, err
	}
	defer wk.root.Close()
	wk.beforeOpen = beforeOpen
	out := &sink{w: w}
	a := &writer{
		walker:   wk,
		replace:  src.Replace,
		out:      out,
		tw:       tar.NewWriter(out),
		total:    total,
		progress: progress,
		copied:   copied,
		sizes:    map[string]int64{},
		attempts: map[string]int{},
	}
	err = wk.walk(wk.root, ".", a.add, a.vanished)
	for len(a.again) > 0 && err == nil {
		rel := a.again[0]
		a.again = a.again[1:]
		err = a.file(place{wk.root, rel, rel}) // from the top: its folder is not open now
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		info.Content = 0
		for _, n := range a.sizes {
			info.Content += n
		}
		info.Unsteady = a.unsteady
		err = a.manifest(info)
	}
	if err == nil {
		err = a.tw.Close()
	}
	return info, a.failure(err)
}

// sink keeps the first error of w, so that a failure to write the archive is told apart
// from one to read the server folder.
type sink struct {
	w   io.Writer
	err error
}

func (s *sink) Write(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.w.Write(p)
	if err != nil {
		s.err = err
	}
	return n, err
}

type writer struct {
	*walker
	replace  map[string][]byte
	out      *sink
	tw       *tar.Writer
	done     int64
	total    int64
	progress Progress
	copied   func(rel string)
	sizes    map[string]int64 // of each file, as its last entry has it
	attempts map[string]int
	again    []string // files to add again
	unsteady []string
}

// failure is err in the words of the person, or the error of the context.
func (a *writer) failure(err error) error {
	switch {
	case err == nil:
		return nil
	case a.ctx.Err() != nil && errors.Is(err, a.ctx.Err()):
		return a.ctx.Err()
	case a.out.err != nil:
		return fail(a.out.err, "backup.cannot_write", i18n.Known(a.out.err))
	}
	if _, ok := errors.AsType[*Error](err); ok {
		return err
	}
	return fail(err, "backup.cannot_write", i18n.Known(err))
}

func (a *writer) vanished(rel string) {
	if len(a.unsteady) < maxUnsteady && !slices.Contains(a.unsteady, rel) {
		a.unsteady = append(a.unsteady, rel)
	}
}

func (a *writer) header(hdr *tar.Header) error {
	hdr.Format = tar.FormatPAX // any name, as it is
	return a.tw.WriteHeader(hdr)
}

func (a *writer) add(p place, fi fs.FileInfo) error {
	rel := p.rel
	switch mode := fi.Mode(); {
	case mode.IsDir():
		return a.header(&tar.Header{Name: rel + "/", Typeflag: tar.TypeDir, Mode: int64(mode.Perm()), ModTime: fi.ModTime()})
	case mode&fs.ModeSymlink != 0:
		target, err := a.link(p)
		if errors.Is(err, fs.ErrNotExist) {
			a.vanished(rel)
			return nil
		}
		if err != nil {
			return err
		}
		return a.header(&tar.Header{Name: rel, Typeflag: tar.TypeSymlink, Linkname: target, Mode: 0o777, ModTime: fi.ModTime()})
	case mode.IsRegular():
		return a.file(p)
	}
	return nil // FIFOs, sockets and devices are left out
}

// file adds the regular file rel, and queues it to be added again if it changed meanwhile.
// A hard link is a file like any other.
func (a *writer) file(p place) error {
	rel := p.rel
	if err := a.ctx.Err(); err != nil {
		return err
	}
	seen, err := p.dir.Lstat(p.name)
	if errors.Is(err, fs.ErrNotExist) {
		a.vanished(rel)
		return nil
	}
	if err != nil {
		return cannotRead(rel, err)
	}
	if !seen.Mode().IsRegular() { // swapped for a link or something else
		a.changed(rel)
		return nil
	}
	if data, ok := a.replace[rel]; ok {
		return a.content(rel, seen, bytes.NewReader(data), int64(len(data)))
	}
	if a.beforeOpen != nil {
		a.beforeOpen(rel)
	}
	// os.Root follows a link here despite O_NOFOLLOW (never out of the folder): the
	// comparison with seen below is what tells.
	f, err := p.dir.OpenFile(p.name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		a.vanished(rel)
		return nil
	}
	if err != nil {
		// A link that leaves the folder, put there since Lstat, cannot be opened.
		if now, lerr := p.dir.Lstat(p.name); lerr != nil || !same(seen, now) {
			a.changed(rel)
			return nil
		}
		return cannotRead(rel, err)
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return cannotRead(rel, err)
	}
	if !same(seen, before) { // swapped since Lstat
		a.changed(rel)
		return nil
	}
	size := before.Size()
	if err := a.content(rel, before, f, size); err != nil {
		return err
	}
	after, err := p.dir.Lstat(p.name)
	if err != nil { // gone after it was copied whole: the entry stands
		return nil
	}
	if !same(before, after) || after.Size() != size || !after.ModTime().Equal(before.ModTime()) {
		a.changed(rel)
	}
	return nil
}

// content adds the file rel, as fi has it, with the size bytes of r.
func (a *writer) content(rel string, fi fs.FileInfo, r io.Reader, size int64) error {
	hdr := &tar.Header{Name: rel, Typeflag: tar.TypeReg, Mode: int64(fi.Mode().Perm()), Size: size, ModTime: fi.ModTime()}
	if err := a.header(hdr); err != nil {
		return err
	}
	_, err := copyExactly(a.ctx, a.tw, r, size, a.tick)
	if rf, ok := errors.AsType[*readFailure](err); ok {
		return cannotRead(rel, rf.err)
	}
	if err != nil {
		return err
	}
	a.sizes[rel] = size
	if a.copied != nil {
		a.copied(rel)
	}
	return nil
}

// changed queues rel to be added again, or names it in Unsteady after retries times.
func (a *writer) changed(rel string) {
	if a.attempts[rel] < retries {
		a.attempts[rel]++
		a.again = append(a.again, rel)
	} else {
		a.vanished(rel)
	}
}

func (a *writer) tick(n int64) {
	a.done += n
	a.total = max(a.total, a.done)
	if a.progress != nil {
		a.progress(a.done, a.total)
	}
}

func (a *writer) manifest(info Info) error {
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	created := info.Created
	if created.IsZero() {
		created = time.Now()
	}
	if err := a.header(&tar.Header{Name: ArchiveManifest, Typeflag: tar.TypeReg, Mode: 0o640, Size: int64(len(data)), ModTime: created}); err != nil {
		return err
	}
	_, err = a.tw.Write(data)
	return err
}

// readFailure is an error reading what copyExactly copies, not writing it.
type readFailure struct{ err error }

func (r *readFailure) Error() string { return r.err.Error() }
func (r *readFailure) Unwrap() error { return r.err }

// copyExactly writes n bytes to w: those of r, and zeros for what r lacks if it ends
// before. It returns how many came from r. tick, if not nil, is told each part written.
func copyExactly(ctx context.Context, w io.Writer, r io.Reader, n int64, tick func(int64)) (int64, error) {
	buf := make([]byte, min(chunk, max(n, 1)))
	var read, written int64
	ended := false
	for written < n {
		if err := ctx.Err(); err != nil {
			return read, err
		}
		part := buf[:min(int64(len(buf)), n-written)]
		if ended {
			clear(part)
		} else {
			m, err := io.ReadFull(r, part)
			read += int64(m)
			switch {
			case err == io.EOF || err == io.ErrUnexpectedEOF:
				ended = true
				clear(part[m:])
			case err != nil:
				return read, &readFailure{err}
			}
		}
		if _, err := w.Write(part); err != nil {
			return read, err
		}
		written += int64(len(part))
		if tick != nil {
			tick(int64(len(part)))
		}
	}
	return read, nil
}

// walker goes through a server folder, leaving out what a backup does not copy.
type walker struct {
	ctx        context.Context
	dir        string // absolute
	real       string // dir with its links resolved
	root       *os.Root
	beforeOpen func(rel string) // tests only
}

func newWalker(ctx context.Context, dir string) (*walker, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, cannotRead(dir, err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, cannotRead(dir, err)
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, cannotRead(dir, err)
	}
	return &walker{ctx: ctx, dir: abs, real: real, root: root}, nil
}

// place is an entry of the server folder: its name in the folder dir, which is open, and
// its path from the top, rel.
type place struct {
	dir  *os.Root
	name string
	rel  string
}

// walk calls visit for each folder, regular file and link in dir, whose path is rel, and
// below it, a folder before what it holds, in the order of their names. Each folder is
// opened as a root of its own, so what is below it is read from it even if a folder above
// is swapped for a link meanwhile. What disappears before it is looked at, or a folder
// swapped since Lstat, goes to vanished. At the top it leaves out Excluded and
// ArchiveManifest.
func (w *walker) walk(dir *os.Root, rel string, visit func(p place, fi fs.FileInfo) error, vanished func(rel string)) error {
	d, err := dir.Open(".")
	if err != nil {
		return cannotRead(rel, err)
	}
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		return cannotRead(rel, err)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		if rel == "." && (name == ArchiveManifest || slices.Contains(Excluded, name)) {
			continue
		}
		p := place{dir, name, path.Join(rel, name)}
		fi, err := dir.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			vanished(p.rel)
			continue
		}
		if err != nil {
			return cannotRead(p.rel, err)
		}
		if err := visit(p, fi); err != nil {
			return err
		}
		if fi.IsDir() {
			if err := w.descend(p, fi, visit, vanished); err != nil {
				return err
			}
		}
	}
	return nil
}

// descend walks the folder p, which Lstat saw as seen.
func (w *walker) descend(p place, seen fs.FileInfo, visit func(p place, fi fs.FileInfo) error, vanished func(rel string)) error {
	if w.beforeOpen != nil {
		w.beforeOpen(p.rel)
	}
	// os.Root follows a link here (never out of dir): the comparison with seen is what
	// tells.
	sub, err := p.dir.OpenRoot(p.name)
	if err != nil {
		if now, lerr := p.dir.Lstat(p.name); lerr != nil || !same(seen, now) {
			vanished(p.rel) // gone, or swapped for something else
			return nil
		}
		return cannotRead(p.rel, err)
	}
	defer sub.Close()
	if now, err := sub.Stat("."); err != nil || !same(seen, now) { // swapped for a link, maybe
		vanished(p.rel)
		return nil
	}
	return w.walk(sub, p.rel, visit, vanished)
}

// link is the target of the link rel as the archive keeps it, or else
// backup.link_outside. Where it goes is worked out from the folder of the link, by the
// path alone, and must be inside the server folder, whether by its absolute path or by
// the real one. What is kept is that place, relative to the folder of the link and
// cleaned, so ".." comes only at its start, as ExtractWith wants.
func (w *walker) link(p place) (string, error) {
	rel := p.rel
	target, err := p.dir.Readlink(p.name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err != nil {
		return "", cannotRead(rel, err)
	}
	outside := fail(nil, "backup.link_outside", shown(rel), shown(target))
	var inside string // where it goes, relative to the server folder
	if filepath.IsAbs(target) {
		found := false
		for _, base := range []string{w.real, w.dir} {
			if r, err := filepath.Rel(base, filepath.Clean(target)); err == nil && (r == "." || filepath.IsLocal(r)) {
				inside, found = r, true
				break
			}
		}
		if !found {
			return "", outside
		}
	} else {
		inside = filepath.Join(filepath.Dir(rel), target)
		if inside != "." && !filepath.IsLocal(inside) {
			return "", outside
		}
	}
	kept, err := filepath.Rel(filepath.Dir(rel), inside)
	if err != nil {
		return "", outside
	}
	kept = filepath.ToSlash(kept)
	if !linkInside(rel, kept) {
		return "", outside
	}
	return kept, nil
}

// linkInside reports whether the link name, whose folders are not links, stays inside its
// tree when it is followed. Its target must be relative and have ".." only at its start:
// after a name, which may be a link, ".." goes back from where that link goes, so only
// then is the answer of the path alone the real one.
func linkInside(name, target string) bool {
	if target == "" || path.IsAbs(target) || strings.ContainsRune(target, 0) {
		return false
	}
	named := false
	for part := range strings.SplitSeq(target, "/") {
		switch part {
		case "..":
			if named {
				return false
			}
		case "", ".":
		default:
			named = true
		}
	}
	return local(path.Join(path.Dir(name), target))
}

// local reports whether clean, a cleaned slash path, stays inside the folder it is from.
func local(clean string) bool {
	return clean != ".." && !strings.HasPrefix(clean, "../") && !path.IsAbs(clean)
}

// same reports whether a and b are the same file: the same inode is not enough, as the
// system may give the number of one just removed to a link made in its place.
func same(a, b fs.FileInfo) bool {
	return os.SameFile(a, b) && a.Mode().Type() == b.Mode().Type()
}
