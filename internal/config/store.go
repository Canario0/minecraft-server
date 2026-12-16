package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/fsnotify/fsnotify"
)

// debounce groups the several events an editor produces for one save.
const debounce = 200 * time.Millisecond

// Store holds the configuration in use. When the file on disk is invalid it
// keeps the last valid one. It is safe for concurrent use.
type Store struct {
	path, lastValid string

	reloadMu sync.Mutex // one reload at a time; held across disk I/O

	mu         sync.Mutex // guards the fields below; never held across disk I/O
	cur        Config
	ignored    []string // keys of the last valid file that are not settings
	problem    error    // why the file on disk is being ignored
	readFailed bool     // problem is a read error, which a Chmod may fix
	seen       Revision // content of the file the last time it was read
	lastErr    error    // the saved copy used at Open was unusable
	pending    []byte   // valid content whose last-valid copy is not saved yet
	saveErr    error    // why the last attempt to save it failed

	// OnReload, if set before Watch, is called by Watch after each look at the
	// file. Unlike onChange, it also tells when only Problem may have changed.
	OnReload func()

	watching func() // test hook: called once Watch is ready for events
}

// SaveError means the settings apply but the copy of them kept for the next
// start could not be written. Without it, a broken file after a reboot would
// fall back to the defaults.
type SaveError struct {
	Path string
	Err  error
}

func (e *SaveError) Error() string { return english(e.Message()) }
func (e *SaveError) Unwrap() error { return e.Err }

func (e *SaveError) Message() i18n.Message {
	return i18n.Message{Key: "config.last_valid_unsaved", Args: []string{e.Path, i18n.Reason(e.Err)}}
}

// LastValidError means the saved copy of the last valid settings could not be
// used at Open, so, until a valid file is read, the defaults are in effect.
type LastValidError struct {
	Path string
	Err  error
}

func (e *LastValidError) Error() string { return english(e.Message()) }
func (e *LastValidError) Unwrap() error { return e.Err }

func (e *LastValidError) Message() i18n.Message {
	return i18n.Message{Key: "config.last_valid_unusable", Args: []string{e.Path, i18n.Reason(e.Err)}}
}

func english(m i18n.Message) string { return i18n.New("en").M(m) }

// Open loads the configuration. A missing file is not an error: the last valid
// configuration is used, or the defaults if there is none. A saved copy that
// exists but cannot be used is reported through Problem as a *LastValidError.
func Open(path, lastValidPath string) (*Store, error) {
	s := &Store{path: path, lastValid: lastValidPath, cur: Default()}
	if lastValidPath != "" {
		c, _, err := Load(lastValidPath)
		switch {
		case err == nil:
			s.cur = c
		case !errors.Is(err, os.ErrNotExist):
			s.lastErr = &LastValidError{Path: lastValidPath, Err: err}
		}
	}
	s.reload()
	return s, nil
}

func (s *Store) Current() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

// Ignored returns the keys of the last valid file that are not settings of
// mcsctl, and so were ignored.
func (s *Store) Ignored() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ignored)
}

// Problem reports what is wrong, or nil. It can hold, joined, a *ProblemError
// (the file on disk is being ignored), a *SaveError (the settings apply but
// their safety copy could not be saved) and a *LastValidError (the safety copy
// could not be used at start); use errors.As to tell them apart.
func (s *Store) Problem() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs []error
	for _, e := range []error{s.problem, s.lastErr, s.saveErr} {
		if e != nil {
			errs = append(errs, e)
		}
	}
	switch len(errs) {
	case 0:
		return nil
	case 1:
		return errs[0]
	}
	return errors.Join(errs...)
}

// Reload reads the file now, without waiting for Watch to see that it changed,
// and applies it if it is valid.
func (s *Store) Reload() {
	s.look(func(Config) {})
}

// reload reads the file and applies it if it is valid. It reports the new
// configuration when it changed.
func (s *Store) reload() (Config, bool) {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	defer s.savePending()

	data, err := readFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.problem, s.readFailed, s.seen, s.ignored = nil, false, "", nil
		return s.cur, false
	}
	if err != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		// Forget what was seen: the same content may well come back readable.
		s.problem, s.readFailed, s.seen = err, false, ""
		if _, ok := err.(*ProblemError); !ok { // what is there is not a file to read
			s.problem = &ProblemError{Msg: i18n.Message{Key: "config.unreadable", Args: []string{i18n.ReasonAt(err)}}, Err: err}
			s.readFailed = true
		}
		return s.cur, false
	}

	rev := revision(data)
	s.mu.Lock()
	same := rev == s.seen
	cur := s.cur
	s.mu.Unlock()
	if same {
		return cur, false
	}
	c, ignored, err := parse(data)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen, s.readFailed = rev, false
	if err != nil {
		s.problem = err
		return s.cur, false
	}
	s.problem, s.lastErr, s.ignored = nil, nil, ignored
	changed := c != s.cur
	s.cur = c
	if s.lastValid != "" {
		s.pending = data
	}
	return c, changed
}

// savePending writes the last-valid copy. A failure is kept for Problem and
// retried on the next reload; it never stops the settings from applying. It
// runs under reloadMu, but not under mu, so reads stay fast during the write.
func (s *Store) savePending() {
	s.mu.Lock()
	data := s.pending
	s.mu.Unlock()
	if data == nil {
		return
	}
	err := fsutil.WriteAtomic(s.lastValid, data, 0o644)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.saveErr = &SaveError{Path: s.lastValid, Err: err}
		return
	}
	s.pending, s.saveErr = nil, nil
}

func (s *Store) readProblem() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readFailed
}

// Watch applies changes to the file until ctx is done, calling onChange with
// each new valid configuration. It watches the directory, not the file, so
// that editors which save by renaming a new file over it are seen. A watcher
// error other than an event overflow ends Watch and is returned.
func (s *Store) Watch(ctx context.Context, onChange func(Config)) error {
	w, err := fsutil.NewWatcher()
	if err != nil {
		return err
	}
	defer w.Close()
	if err := w.Add(filepath.Dir(s.path)); err != nil {
		return err
	}

	// Anything saved between Open and the watch being in place.
	s.look(onChange)

	if s.watching != nil {
		s.watching()
	}
	return s.watchLoop(ctx, w.Events, w.Errors, onChange)
}

// look reads the file and tells whoever wants to know.
func (s *Store) look(onChange func(Config)) {
	if c, changed := s.reload(); changed {
		onChange(c)
	}
	if s.OnReload != nil {
		s.OnReload()
	}
}

func (s *Store) watchLoop(ctx context.Context, events <-chan fsnotify.Event, errs <-chan error, onChange func(Config)) error {
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			// Any change in the directory, not just to the file's own name: on
			// macOS (kqueue) replacing a file by rename shows up only as events
			// for the temp file. reload ignores unchanged content. A Chmod only
			// matters while the file could not be read, as it may now be.
			if ev.Op != fsnotify.Chmod || s.readProblem() {
				timer.Reset(debounce)
			}
		case err, ok := <-errs:
			if !ok {
				return nil
			}
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				// Events were lost: look at the file now.
				timer.Reset(debounce)
				continue
			}
			return err
		case <-timer.C:
			s.look(onChange)
		}
	}
}
