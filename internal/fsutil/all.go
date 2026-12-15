package fsutil

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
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
// token in all the files of one WriteAll. placed holds the SHA-256 of the new content,
// to know later whether the file still has what was put there: an edit in place, as
// nano, vim or echo >> make, keeps the file and changes only what it has. A kept file
// is the old content of a file that could not get it back: nothing ever removes it.
const (
	newMark    = ".saving-new-"
	oldMark    = ".saving-old-"
	placedMark = ".saving-placed-"
	keptMark   = ".kept-"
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
	var news, others []string // to remove at the end: the new contents first
	defer func() {
		for _, name := range append(news, others...) {
			os.Remove(name)
		}
	}()
	for _, w := range writes {
		name := beside(w.Path, newMark, token)
		if err := writeNew(name, w.Data, w.Mode); err != nil {
			return &WriteError{Path: w.Path, Err: err}
		}
		news = append(news, name)
		old := beside(w.Path, oldMark, token)
		if err := writeNew(old, w.Old, w.Mode); err != nil {
			return &WriteError{Path: w.Path, Err: err}
		}
		others = append(others, old)
		placed := beside(w.Path, placedMark, token)
		if err := writeNew(placed, record(w.Data), 0o600); err != nil {
			return &WriteError{Path: w.Path, Err: err}
		}
		others = append(others, placed)
	}
	for i, w := range writes {
		if err := rename(beside(w.Path, newMark, token), w.Path); err != nil {
			failed := &WriteError{Path: w.Path, Err: err}
			kept := map[string]string{}
			for _, back := range writes[:i] {
				if rename(beside(back.Path, oldMark, token), back.Path) != nil {
					kept[back.Path] = keep(back, token)
					others = without(others, kept[back.Path])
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

// record is what WriteAll keeps of a content that it puts in place: its SHA-256.
func record(data []byte) []byte {
	sum := sha256.Sum256(data)
	return []byte(hex.EncodeToString(sum[:]))
}

// unchanged reports whether a file still has the content that WriteAll put there, as
// placed records it. An older mcsctl left in placed the content itself.
func unchanged(path, placed string) bool {
	ours, err := os.ReadFile(placed)
	if err != nil {
		return false
	}
	if _, err := hex.DecodeString(string(ours)); err != nil || len(ours) != 2*sha256.Size {
		ours = record(ours)
	}
	now, err := os.ReadFile(path)
	return err == nil && bytes.Equal(record(now), ours)
}

// keep puts the old content of a file that could not get it back where nothing
// removes it, and returns where.
func keep(w Write, token string) string {
	kept := beside(w.Path, keptMark, token)
	if os.Rename(beside(w.Path, oldMark, token), kept) == nil || writeNew(kept, w.Old, w.Mode) == nil {
		return kept
	}
	return beside(w.Path, oldMark, token) // which is then not removed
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
	// Kept is where its old content is, if it did not get it back: because the file has
	// changed since, or because it could not. Empty if it did.
	Kept    string
	Changed bool  // it has changed since: it is left as it is
	Err     error // why it could not
}

// Recover looks for what a WriteAll of some of paths left when the process ended in
// the middle. If some files had their new content and others not, the first get
// their old content back, so that it is none, and are returned; but a file that has
// changed since is left as it is, and its old content is kept. Whatever else it left
// is removed; nothing that it did not write is, and no kept file.
func Recover(paths []string) []Recovered {
	var tokens []string
	seen := map[string]bool{}
	for _, path := range paths {
		for _, mark := range []string{newMark, oldMark, placedMark} {
			found, _ := filepath.Glob(beside(path, mark, "*"))
			for _, name := range found {
				token := strings.TrimPrefix(filepath.Base(name), "."+filepath.Base(path)+mark)
				if _, err := hex.DecodeString(token); err == nil && len(token) == 16 && !seen[token] {
					seen[token] = true
					tokens = append(tokens, token)
				}
			}
		}
	}
	exists := func(name string) bool { _, err := os.Lstat(name); return err == nil }
	var done []Recovered
	for _, token := range tokens {
		var placed, waiting []string
		for _, path := range paths {
			switch {
			case exists(beside(path, newMark, token)):
				waiting = append(waiting, path)
			case exists(beside(path, oldMark, token)):
				placed = append(placed, path)
			}
		}
		keep := map[string]bool{}
		if len(placed) > 0 && len(waiting) > 0 {
			for _, path := range placed {
				old := beside(path, oldMark, token)
				r := Recovered{Path: path}
				if !unchanged(path, beside(path, placedMark, token)) {
					r.Changed = true
					r.Kept = beside(path, keptMark, token)
					if r.Err = os.Rename(old, r.Kept); r.Err != nil {
						r.Kept, keep[old] = old, true
					}
				} else if r.Err = os.Rename(old, path); r.Err != nil {
					r.Kept = beside(path, keptMark, token)
					if os.Rename(old, r.Kept) != nil {
						r.Kept, keep[old] = old, true
					}
				}
				done = append(done, r)
				syncDir(filepath.Dir(path))
			}
		}
		for _, mark := range []string{newMark, placedMark, oldMark} { // the new contents first
			for _, path := range paths {
				if name := beside(path, mark, token); !keep[name] {
					os.Remove(name)
				}
			}
		}
	}
	return done
}

// RemoveTemps removes what WriteAtomic left in dir when the process ended in the
// middle of a write of one of names, and nothing else.
func RemoveTemps(dir string, names []string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		for _, name := range names {
			rest, ok := strings.CutPrefix(e.Name(), "."+name+".tmp-")
			if ok && rest != "" && e.Type().IsRegular() && strings.Trim(rest, "0123456789") == "" {
				os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
}
