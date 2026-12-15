package fsutil

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Write is a new content for a file, and the one that it has now, which is put back
// if a later file of the same WriteAll cannot be written.
type Write struct {
	Path      string
	Data, Old []byte
	Mode      os.FileMode
}

// WriteError is a file that WriteAll could not write. No file has changed.
type WriteError struct {
	Path string
	Err  error
}

func (e *WriteError) Error() string { return e.Path + ": " + e.Err.Error() }
func (e *WriteError) Unwrap() error { return e.Err }

// PutBackError is a WriteAll that failed after some files had their new content, of
// which some could not get their old one back. Those keep the new content, and the
// old one is still in a file next to each.
type PutBackError struct {
	Err  *WriteError       // why it failed
	Kept map[string]string // by file that keeps the new content, where the old one is
}

func (e *PutBackError) Error() string {
	var kept []string
	for path, old := range e.Kept {
		kept = append(kept, path+" (the old one is in "+old+")")
	}
	return e.Err.Error() + "; with the new content: " + strings.Join(kept, ", ")
}
func (e *PutBackError) Unwrap() error { return e.Err }

// The files that WriteAll leaves next to each file while it works. They have the same
// mark in all the files of one WriteAll.
const (
	newMark = ".mcsctl-new-"
	oldMark = ".mcsctl-old-"
)

func beside(path, mark, token string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+mark+token)
}

// WriteAll replaces several files so that either all of them have their new content
// or none: each is first written in full next to its file, with a copy of what it has
// now, and only then are they put in place. If one cannot be put in place, those
// before it get their old content back. Readers never see a partial file. As with
// WriteAtomic, an error that wraps ErrNotDurable means that all of them are in place.
// If the process ends in between, Recover finds out at the next start.
func WriteAll(writes []Write) error { return WriteAllWith(writes, os.Rename) }

// WriteAllWith is WriteAll with another os.Rename, to see what happens when it fails.
func WriteAllWith(writes []Write, rename func(from, to string) error) error {
	token, err := newToken()
	if err != nil {
		return &WriteError{Path: writes[0].Path, Err: err}
	}
	var leftovers []string // to remove at the end
	defer func() {
		for _, name := range leftovers {
			os.Remove(name)
		}
	}()
	for _, w := range writes {
		for _, f := range []struct {
			mark string
			data []byte
		}{{newMark, w.Data}, {oldMark, w.Old}} {
			name := beside(w.Path, f.mark, token)
			if err := writeNew(name, f.data, w.Mode); err != nil {
				return &WriteError{Path: w.Path, Err: err}
			}
			leftovers = append(leftovers, name)
		}
	}
	for i, w := range writes {
		if err := rename(beside(w.Path, newMark, token), w.Path); err != nil {
			failed := &WriteError{Path: w.Path, Err: err}
			kept := map[string]string{}
			for _, back := range writes[:i] {
				old := beside(back.Path, oldMark, token)
				if rename(old, back.Path) != nil {
					kept[back.Path] = old
					leftovers = without(leftovers, old) // the only copy of what it had
				}
			}
			syncDirs(writes[:i])
			if len(kept) > 0 {
				return &PutBackError{Err: failed, Kept: kept}
			}
			return failed
		}
	}
	if err := syncDirs(writes); err != nil {
		return fmt.Errorf("%w: %w", ErrNotDurable, err)
	}
	return nil
}

func without(names []string, name string) []string {
	var rest []string
	for _, n := range names {
		if n != name {
			rest = append(rest, n)
		}
	}
	return rest
}

func newToken() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// writeNew creates name, which must not exist, with data, synced.
func writeNew(name string, data []byte, mode os.FileMode) (err error) {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(name)
		}
	}()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Chmod(mode); err != nil { // not subject to the umask
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

func syncDirs(writes []Write) error {
	var errs []error
	seen := map[string]bool{}
	for _, w := range writes {
		if dir := filepath.Dir(w.Path); !seen[dir] {
			seen[dir] = true
			if err := syncDir(dir); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Recovered is a file that a WriteAll that did not end had already put in place,
// while another file of it had not been.
type Recovered struct {
	Path string
	Kept string // where its old content is, if it could not be put back; empty if it was
	Err  error  // why not
}

// Recover looks for what a WriteAll of some of paths left when the process ended in
// the middle. If some files had their new content and others not, the first get
// their old content back, so that it is none, and are returned. Whatever else it
// left is removed; nothing that it did not write is.
func Recover(paths []string) []Recovered {
	type state struct{ placed, waiting []string }
	groups := map[string]*state{}
	var tokens []string
	for _, path := range paths {
		for _, mark := range []string{newMark, oldMark} {
			found, _ := filepath.Glob(beside(path, mark, "*"))
			for _, name := range found {
				token := strings.TrimPrefix(filepath.Base(name), "."+filepath.Base(path)+mark)
				if _, err := hex.DecodeString(token); err != nil || len(token) != 16 {
					continue // not ours
				}
				g := groups[token]
				if g == nil {
					g = &state{}
					groups[token] = g
					tokens = append(tokens, token)
				}
				_, err := os.Lstat(beside(path, newMark, token))
				switch {
				case mark == newMark:
					g.waiting = append(g.waiting, path)
				case os.IsNotExist(err):
					g.placed = append(g.placed, path)
				}
			}
		}
	}
	var done []Recovered
	for _, token := range tokens {
		g := groups[token]
		keep := map[string]bool{}
		if len(g.placed) > 0 && len(g.waiting) > 0 {
			for _, path := range g.placed {
				old := beside(path, oldMark, token)
				r := Recovered{Path: path}
				if err := os.Rename(old, path); err != nil {
					r.Kept, r.Err, keep[old] = old, err, true
				}
				done = append(done, r)
			}
			for _, path := range g.placed {
				syncDir(filepath.Dir(path))
			}
		}
		for _, path := range paths {
			for _, mark := range []string{newMark, oldMark} {
				if name := beside(path, mark, token); !keep[name] {
					os.Remove(name)
				}
			}
		}
	}
	return done
}
