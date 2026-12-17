package loader

import (
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"syscall"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// link and syncDir are what they say; tests replace them to inject files and
// failures at exact points. afterMakeDirs, when set, runs once the directories
// are made and before they are locked.
var (
	link          = os.Link
	syncDir       = fsyncDir
	afterMakeDirs func()
)

// mark is something this install put on disk, and how to recognise it later. It is kept
// open until the end, so that the system cannot give its number to another file, which
// would then look like it.
type mark struct {
	path string
	f    *os.File
	info os.FileInfo
}

// newMark opens what has just been made at path, without following a link that may
// have taken its place.
func newMark(path string) (mark, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return mark{}, ioErr(path, err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return mark{}, ioErr(path, err)
	}
	return mark{path, f, info}, nil
}

// target is the server directory of an install. It holds the lock on it and
// remembers everything it created, so that failure can remove exactly that.
type target struct {
	dir     string
	lock    *os.File
	created []mark   // directories made for dir, outermost first
	placed  []mark   // what place put in dir, in order
	made    []string // the directories that place made in dir, outermost first
	staged  bool     // .mcsctl is ours to remove
	done    bool     // the manifest is in place: the install succeeded
}

func (t *target) stage() string { return filepath.Join(t.dir, ".mcsctl") }

// open finds or creates dir and locks it. A symlink to a directory is fine; a
// broken one is an error and is left alone.
func open(dir string) (*target, error) {
	dir = filepath.Clean(dir) // a trailing slash would see through a symlink
	t := &target{dir: dir}
	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := t.makeDirs(); err != nil {
			return nil, t.fail(err)
		}
	case err != nil:
		return nil, ioErr(dir, err)
	default:
		if fi.Mode()&os.ModeSymlink != 0 {
			fi, err = os.Stat(dir)
		}
		if err != nil || !fi.IsDir() {
			return nil, fail("loader.bad_dir", dir)
		}
	}
	if afterMakeDirs != nil {
		afterMakeDirs()
	}
	if lost, err := t.acquire(); err != nil {
		if lost {
			// Whoever holds the lock owns the directory, and the parents that
			// lead to it, now: removing them would break that install.
			t.forget()
		}
		return nil, t.fail(err)
	}
	return t, nil
}

// makeDirs creates dir and the parents that are missing, one at a time, and
// remembers each one that this call made.
func (t *target) makeDirs() error {
	var missing []string
	for p := t.dir; ; p = filepath.Dir(p) {
		if _, err := os.Lstat(p); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return ioErr(p, err)
		}
		missing = append(missing, p)
		if filepath.Dir(p) == p {
			break
		}
	}
	for i := len(missing) - 1; i >= 0; i-- {
		err := os.Mkdir(missing[i], 0o755)
		if errors.Is(err, os.ErrExist) {
			continue // somebody else made it: not ours
		}
		if err != nil {
			return ioErr(missing[i], err)
		}
		m, err := newMark(missing[i])
		if err != nil {
			return err
		}
		t.created = append(t.created, m)
	}
	return nil
}

// acquire takes an exclusive lock on the directory itself, so that there is no
// lock file to leave behind. The lock goes with the process.
// lost is true when another install has the directory, or it was swapped for
// another one.
func (t *target) acquire() (lost bool, err error) {
	f, err := os.Open(t.dir)
	if err != nil {
		return false, ioErr(t.dir, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return true, fail("loader.busy", t.dir)
		}
		return false, ioErr(t.dir, err)
	}
	// The path may have been swapped for another directory before the lock.
	locked, err1 := f.Stat()
	now, err2 := os.Stat(t.dir)
	if err1 != nil || err2 != nil || !os.SameFile(locked, now) {
		f.Close()
		return true, fail("loader.bad_dir", t.dir)
	}
	t.lock = f
	return false, nil
}

// fail undoes what this install made and joins any trouble doing so to err.
func (t *target) fail(err error) error {
	if rbErr := t.rollback(); rbErr != nil {
		return errors.Join(err, rbErr)
	}
	return err
}

func fsyncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func syncFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// syncDirs makes the entries of the directories that gained some durable.
func (t *target) syncDirs() error {
	var dirs []string
	for i := len(t.made) - 1; i >= 0; i-- {
		dirs = append(dirs, t.made[i])
	}
	dirs = append(dirs, t.dir)
	for i := len(t.created) - 1; i >= 0; i-- {
		dirs = append(dirs, filepath.Dir(t.created[i].path))
	}
	for _, d := range dirs {
		if err := syncDir(d); err != nil {
			return ioErr(d, err)
		}
	}
	return nil
}

func (t *target) release() {
	if t.lock != nil {
		t.lock.Close()
	}
	t.forget()
}

// forget closes the marks, which are of no use any more.
func (t *target) forget() {
	for _, m := range append(t.placed, t.created...) {
		m.f.Close()
	}
	t.placed, t.created = nil, nil
}

// checkEmpty fails with ErrNotEmpty unless dir holds nothing but what
// instance.Unused allows: a real directory called .mcsctl, what a killed
// instance.ApplyBaseline left, and an empty or unreadable lost+found.
func (t *target) checkEmpty() error {
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		return ioErr(t.dir, err)
	}
	for _, e := range entries {
		if instance.Unused(t.dir, e) {
			continue
		}
		return i18n.NewError(instance.ErrNotEmpty, "loader.not_empty", t.dir)
	}
	return nil
}

// begin checks that dir is empty and starts a clean .mcsctl. With the lock
// held, what is in there is the leftover of a killed run. So are the files that an
// interrupted install was placing, which go away first: cleared says so.
func (t *target) begin() (cleared bool, err error) {
	if err := t.checkEmpty(); err != nil {
		if !errors.Is(err, instance.ErrNotEmpty) || !Interrupted(t.dir) {
			return false, err
		}
		if err := clearLeftovers(t.dir); err != nil {
			return false, err
		}
		cleared = true
	}
	t.staged = true
	if err := os.RemoveAll(t.stage()); err != nil {
		return cleared, ioErr(t.stage(), err)
	}
	if err := os.Mkdir(t.stage(), 0o755); err != nil {
		return cleared, ioErr(t.stage(), err)
	}
	return cleared, nil
}

// place moves the staged files, given with slashes, into dir without replacing
// anything, then the manifest. The folders that they need come first. If
// something of those names is already there, it fails with ErrNotEmpty and
// leaves it alone.
func (t *target) place(stage string, files []string) error {
	if err := t.checkEmpty(); err != nil {
		return err
	}
	var dirs []string
	seen := map[string]bool{}
	for _, f := range files {
		var parents []string
		for dir := path.Dir(f); dir != "." && !seen[dir]; dir = path.Dir(dir) {
			seen[dir] = true
			parents = append(parents, dir)
		}
		for i := len(parents) - 1; i >= 0; i-- {
			dirs = append(dirs, parents[i])
		}
	}
	for _, dir := range dirs {
		if err := t.mkdir(filepath.FromSlash(dir)); err != nil {
			return err
		}
	}
	for _, rel := range files {
		if err := t.file(stage, filepath.FromSlash(rel)); err != nil {
			return err
		}
	}
	// A power cut after we report success must not lose the server: all of it
	// is on disk before the manifest is.
	if err := t.syncDirs(); err != nil {
		return err
	}
	if err := t.file(stage, "mcsctl.json"); err != nil {
		return err
	}
	// From here the install has succeeded: a failure is reported, not undone.
	t.done = true
	if err := syncDir(t.dir); err != nil {
		return ioErr(t.dir, err)
	}
	return nil
}

func (t *target) record(path string) error {
	m, err := newMark(path)
	if err != nil {
		return err
	}
	t.placed = append(t.placed, m)
	return nil
}

func (t *target) mkdir(rel string) error {
	path := filepath.Join(t.dir, rel)
	if err := os.Mkdir(path, 0o755); err != nil {
		return exists(path, err)
	}
	t.made = append(t.made, path)
	return t.record(path)
}

// file moves the staged file to dir, failing if the destination exists. It
// links and then removes the staged name; where hard links do not work it
// copies into a file it creates exclusively.
func (t *target) file(stage, rel string) error {
	src, dst := filepath.Join(stage, rel), filepath.Join(t.dir, rel)
	if err := syncFile(src); err != nil {
		return ioErr(src, err)
	}
	err := link(src, dst)
	if err == nil {
		if err := t.record(dst); err != nil {
			return err
		}
		os.Remove(src) // the stage is removed anyway
		return nil
	}
	if errors.Is(err, os.ErrExist) {
		return exists(dst, err)
	}
	return t.copyFile(src, dst)
}

func (t *target) copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return ioErr(src, err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return exists(dst, err)
	}
	if err := t.record(dst); err != nil {
		out.Close()
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return ioErr(dst, err)
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return ioErr(dst, err)
	}
	if err := out.Close(); err != nil {
		return ioErr(dst, err)
	}
	return nil
}

// exists turns "something is already there" into ErrNotEmpty.
func exists(path string, err error) error {
	if errors.Is(err, os.ErrExist) {
		return i18n.NewError(instance.ErrNotEmpty, "loader.not_empty", filepath.Dir(path))
	}
	return ioErr(path, err)
}

// rollback removes what this install put in place, in reverse, then the
// directories it created. It only removes an entry that is still the one it
// made, and a directory only if it is empty: whatever else appeared stays. As the
// marks are open, another entry cannot have the number of one of them.
//
// A directory that somebody else made meanwhile stays, even empty: nothing tells one
// made by another install from one made for something else, or from what a link put
// in its place, and that install may still need it.
func (t *target) rollback() error {
	var errs []error
	for _, list := range [][]mark{t.placed, t.created} {
		for i := len(list) - 1; i >= 0; i-- {
			m := list[i]
			cur, err := os.Lstat(m.path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				errs = append(errs, ioErr(m.path, err))
				continue
			}
			if !os.SameFile(cur, m.info) {
				continue
			}
			if err := os.Remove(m.path); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) {
				errs = append(errs, ioErr(m.path, err))
			}
		}
	}
	t.forget()
	return errors.Join(errs...)
}
