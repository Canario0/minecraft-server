package backup

import (
	"archive/tar"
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
	err = w.walk(".", func(rel string, fi fs.FileInfo) error {
		switch {
		case fi.Mode().IsRegular():
			total += fi.Size()
		case fi.Mode()&fs.ModeSymlink != 0:
			if _, err := w.link(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	}, func(string) {})
	return total, err
}

// Write writes the tar of src to w, then info as ArchiveManifest, with its Content and
// Unsteady filled. copied, nil in production, runs after each file is copied.
//
// It reads src.Dir through an os.Root, so nothing outside it is read even if a folder is
// swapped for a link meanwhile. A file is opened only if it is regular, with O_NOFOLLOW
// and O_NONBLOCK, so a FIFO never blocks it. A file whose size, time or identity changed
// while it was copied is added again at the end, where it wins when the archive is
// extracted, up to retries more times; then it is named in Unsteady. To stop it midway,
// cancel ctx or fail a write to w: it returns at once, and w holds a part of a tar.
func Write(ctx context.Context, w io.Writer, src Source, info Info, progress Progress, copied func(rel string)) (Info, error) {
	total, err := Measure(ctx, src)
	if err != nil {
		return info, err
	}
	wk, err := newWalker(ctx, src.Dir)
	if err != nil {
		return info, err
	}
	defer wk.root.Close()
	out := &sink{w: w}
	a := &writer{
		walker:   wk,
		out:      out,
		tw:       tar.NewWriter(out),
		total:    total,
		progress: progress,
		copied:   copied,
		sizes:    map[string]int64{},
		attempts: map[string]int{},
	}
	err = wk.walk(".", a.add, a.vanished)
	for len(a.again) > 0 && err == nil {
		rel := a.again[0]
		a.again = a.again[1:]
		err = a.file(rel)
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

func (a *writer) add(rel string, fi fs.FileInfo) error {
	switch mode := fi.Mode(); {
	case mode.IsDir():
		return a.header(&tar.Header{Name: rel + "/", Typeflag: tar.TypeDir, Mode: int64(mode.Perm()), ModTime: fi.ModTime()})
	case mode&fs.ModeSymlink != 0:
		target, err := a.link(rel)
		if errors.Is(err, fs.ErrNotExist) {
			a.vanished(rel)
			return nil
		}
		if err != nil {
			return err
		}
		return a.header(&tar.Header{Name: rel, Typeflag: tar.TypeSymlink, Linkname: target, Mode: 0o777, ModTime: fi.ModTime()})
	case mode.IsRegular():
		return a.file(rel)
	}
	return nil // FIFOs, sockets and devices are left out
}

// file adds the regular file rel, and queues it to be added again if it changed meanwhile.
// A hard link is a file like any other.
func (a *writer) file(rel string) error {
	if err := a.ctx.Err(); err != nil {
		return err
	}
	f, err := a.root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ELOOP) { // gone, or a link now
		a.vanished(rel)
		return nil
	}
	if err != nil {
		return cannotRead(rel, err)
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return cannotRead(rel, err)
	}
	if !before.Mode().IsRegular() { // swapped for something else since the walk
		return nil
	}
	size := before.Size()
	hdr := &tar.Header{Name: rel, Typeflag: tar.TypeReg, Mode: int64(before.Mode().Perm()), Size: size, ModTime: before.ModTime()}
	if err := a.header(hdr); err != nil {
		return err
	}
	_, err = copyExactly(a.ctx, a.tw, f, size, a.tick)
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
	after, err := a.root.Lstat(rel)
	if err != nil { // gone after it was copied whole: the entry stands
		return nil
	}
	if os.SameFile(before, after) && after.Size() == size && after.ModTime().Equal(before.ModTime()) {
		return nil
	}
	if a.attempts[rel] < retries {
		a.attempts[rel]++
		a.again = append(a.again, rel)
	} else {
		a.vanished(rel)
	}
	return nil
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
	ctx  context.Context
	dir  string // absolute
	root *os.Root
}

func newWalker(ctx context.Context, dir string) (*walker, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, cannotRead(dir, err)
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, cannotRead(dir, err)
	}
	return &walker{ctx: ctx, dir: abs, root: root}, nil
}

// walk calls visit for each folder, regular file and link below rel, a folder before what
// it holds, in the order of their names. What disappears before it is looked at goes to
// vanished. At the top it leaves out Excluded and ArchiveManifest.
func (w *walker) walk(rel string, visit func(rel string, fi fs.FileInfo) error, vanished func(rel string)) error {
	d, err := w.root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if rel != "." && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR)) {
		vanished(rel) // gone, or swapped for something else
		return nil
	}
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
		child := path.Join(rel, name)
		fi, err := w.root.Lstat(child)
		if errors.Is(err, fs.ErrNotExist) {
			vanished(child)
			continue
		}
		if err != nil {
			return cannotRead(child, err)
		}
		if err := visit(child, fi); err != nil {
			return err
		}
		if fi.IsDir() {
			if err := w.walk(child, visit, vanished); err != nil {
				return err
			}
		}
	}
	return nil
}

// link is the target of the link rel as the archive keeps it: relative to the folder of
// the link and inside the server folder, or else backup.link_outside.
func (w *walker) link(rel string) (string, error) {
	target, err := w.root.Readlink(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err != nil {
		return "", cannotRead(rel, err)
	}
	outside := fail(nil, "backup.link_outside", shown(rel), shown(target))
	if filepath.IsAbs(target) {
		inside, err := filepath.Rel(w.dir, filepath.Clean(target))
		if err != nil || inside != "." && !filepath.IsLocal(inside) {
			return "", outside
		}
		if target, err = filepath.Rel(filepath.Join(w.dir, filepath.Dir(rel)), filepath.Clean(target)); err != nil {
			return "", outside
		}
		target = filepath.ToSlash(target)
	}
	if !linkInside(rel, target) {
		return "", outside
	}
	return target, nil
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
