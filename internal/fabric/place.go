package fabric

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/Canario0/minecraft-server/internal/instance"
)

// link and syncDir are what they say; tests replace them to inject files and
// failures at exact points. afterMakeDirs, when set, runs once the directories
// are made and before they are locked.
var (
	mkdir         = os.Mkdir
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
	created []mark // directories made for dir, outermost first
	// missing is every directory that was not there when it began, innermost first: those
	// that are not in created were made by another install meanwhile.
	missing []string
	placed  []mark // what place put in dir, in order
	staged  bool   // .mcsctl is ours to remove
	done    bool   // the manifest is in place: the install succeeded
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
			return nil, fail("fabric.bad_dir", dir)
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
			t.missing = nil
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
	t.missing = missing
	for i := len(missing) - 1; i >= 0; i-- {
		err := mkdir(missing[i], 0o755)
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
			return true, fail("fabric.busy", t.dir)
		}
		return false, ioErr(t.dir, err)
	}
	// The path may have been swapped for another directory before the lock.
	locked, err1 := f.Stat()
	now, err2 := os.Stat(t.dir)
	if err1 != nil || err2 != nil || !os.SameFile(locked, now) {
		f.Close()
		return true, fail("fabric.bad_dir", t.dir)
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
	dirs := []string{filepath.Join(t.dir, ".fabric", "server"), filepath.Join(t.dir, ".fabric"), t.dir}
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

// checkEmpty fails with ErrNotEmpty unless dir holds nothing but a real
// directory called .mcsctl and what a killed instance.ApplyBaseline left.
func (t *target) checkEmpty() error {
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		return ioErr(t.dir, err)
	}
	for _, e := range entries {
		if e.Name() == ".mcsctl" && e.Type().IsDir() || instance.IsLeftover(e) {
			continue
		}
		return &Error{Msg: msg("fabric.not_empty", t.dir), Err: instance.ErrNotEmpty}
	}
	return nil
}

// begin checks that dir is empty and starts a clean .mcsctl. With the lock
// held, what is in there is the leftover of a killed run.
func (t *target) begin() error {
	if err := t.checkEmpty(); err != nil {
		return err
	}
	t.staged = true
	if err := os.RemoveAll(t.stage()); err != nil {
		return ioErr(t.stage(), err)
	}
	if err := os.Mkdir(t.stage(), 0o755); err != nil {
		return ioErr(t.stage(), err)
	}
	return nil
}

// place moves the staged server into dir without replacing anything, the
// manifest last. If something of those names is already there, it fails with
// ErrNotEmpty and leaves it alone.
func (t *target) place(stage, gameJar string) error {
	if err := t.checkEmpty(); err != nil {
		return err
	}
	fabricDir := ".fabric"
	serverDir := filepath.Join(fabricDir, "server")
	for _, dir := range []string{fabricDir, serverDir} {
		if err := t.mkdir(dir); err != nil {
			return err
		}
	}
	for _, rel := range []string{"fabric-server-launch.jar", filepath.Join(serverDir, gameJar), "eula.txt"} {
		if err := t.file(stage, rel); err != nil {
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
		return &Error{Msg: msg("fabric.not_empty", filepath.Dir(path)), Err: instance.ErrNotEmpty}
	}
	return ioErr(path, err)
}

// rollback removes what this install put in place, in reverse, then the
// directories that were not there when it began, if they are empty: whatever else
// appeared stays. It only removes an entry that is still the one it made, and as the
// marks are open, another entry cannot have the number of one of them. A directory
// that another install made meanwhile has no mark: it can only go if it is empty, and
// then nothing is lost.
func (t *target) rollback() error {
	var errs []error
	for i := len(t.placed) - 1; i >= 0; i-- {
		if err := t.placed[i].remove(); err != nil {
			errs = append(errs, err)
		}
	}
	for _, path := range t.missing {
		i := slices.IndexFunc(t.created, func(m mark) bool { return m.path == path })
		var err error
		if i >= 0 {
			err = t.created[i].remove()
		} else if err = syscall.Rmdir(path); errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTEMPTY) ||
			errors.Is(err, syscall.EEXIST) || errors.Is(err, syscall.ENOTDIR) {
			err = nil // gone, or not empty, or not a directory any more: it stays
		} else if err != nil {
			err = ioErr(path, err)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	t.forget()
	t.missing = nil
	return errors.Join(errs...)
}

// remove removes what m marks, if it is still there and, for a directory, empty.
func (m mark) remove() error {
	cur, err := os.Lstat(m.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return ioErr(m.path, err)
	}
	if !os.SameFile(cur, m.info) {
		return nil
	}
	if err := os.Remove(m.path); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) {
		return ioErr(m.path, err)
	}
	return nil
}
