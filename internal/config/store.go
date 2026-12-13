package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

	mu      sync.Mutex
	cur     Config
	problem error
	seen    Revision // content of the file the last time it was read

	pending []byte // valid content whose last-valid copy is not saved yet
	saveErr error  // why the last attempt to save it failed

	watching func() // test hook: called once Watch is ready for events
}

// SaveError means the settings apply but the copy of them kept for the next
// start could not be written. Without it, a broken file after a reboot would
// fall back to the defaults.
type SaveError struct {
	Path string
	Err  error
}

func (e *SaveError) Error() string {
	return "cannot save last valid config to " + e.Path + ": " + e.Err.Error()
}

func (e *SaveError) Unwrap() error { return e.Err }

// Message is the translatable form of the error.
func (e *SaveError) Message() i18n.Message {
	return i18n.Message{Key: "config.last_valid_unsaved", Args: []string{e.Path, e.Err.Error()}}
}

// Open loads the configuration. A missing file is not an error: the last valid
// configuration is used, or the defaults if there is none.
func Open(path, lastValidPath string) (*Store, error) {
	s := &Store{path: path, lastValid: lastValidPath, cur: Default()}
	if lastValidPath != "" {
		if c, _, err := Load(lastValidPath); err == nil {
			s.cur = c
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

// Problem reports what is wrong, or nil. It may hold a *ProblemError (the file
// on disk is being ignored), a *SaveError (the settings apply but their safety
// copy could not be saved), or both joined; use errors.As to tell them apart.
func (s *Store) Problem() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.problem != nil && s.saveErr != nil {
		return errors.Join(s.problem, s.saveErr)
	}
	if s.problem != nil {
		return s.problem
	}
	return s.saveErr
}

// reload reads the file and applies it if it is valid. It reports the new
// configuration when it changed.
func (s *Store) reload() (Config, bool) {
	data, err := os.ReadFile(s.path)
	s.mu.Lock()
	defer s.mu.Unlock()
	if errors.Is(err, os.ErrNotExist) {
		s.problem, s.seen = nil, ""
		return s.cur, false
	}
	if err != nil {
		s.problem = err
		return s.cur, false
	}
	rev := revision(data)
	if rev == s.seen {
		s.savePending()
		return s.cur, false
	}
	s.seen = rev
	c, err := parse(data)
	if err != nil {
		s.problem = err
		return s.cur, false
	}
	s.problem = nil
	changed := c != s.cur
	s.cur = c
	if s.lastValid != "" {
		s.pending = data
	}
	s.savePending()
	return c, changed
}

// savePending writes the last-valid copy; a failure is kept in saveErr, and
// retried on the next reload, without stopping the settings from applying.
// Callers hold s.mu.
func (s *Store) savePending() {
	if s.pending == nil {
		return
	}
	if err := fsutil.WriteAtomic(s.lastValid, s.pending, 0o644); err != nil {
		s.saveErr = &SaveError{Path: s.lastValid, Err: err}
		return
	}
	s.pending, s.saveErr = nil, nil
}

// Watch applies changes to the file until ctx is done, calling onChange with
// each new valid configuration. It watches the directory, not the file, so
// that editors which save by renaming a new file over it are seen.
func (s *Store) Watch(ctx context.Context, onChange func(Config)) error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer w.Close()
	if err := w.Add(filepath.Dir(s.path)); err != nil {
		return err
	}

	// Anything saved between Open and the watch being in place.
	if c, changed := s.reload(); changed {
		onChange(c)
	}

	if s.watching != nil {
		s.watching()
	}
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-w.Events:
			if !ok {
				return nil
			}
			// Any change in the directory, not just to the file's own name: on
			// macOS (kqueue) replacing a file by rename shows up only as events
			// for the temp file. reload ignores unchanged content.
			if ev.Op != fsnotify.Chmod {
				timer.Reset(debounce)
			}
		case err, ok := <-w.Errors:
			if !ok {
				return nil
			}
			return err
		case <-timer.C:
			if c, changed := s.reload(); changed {
				onChange(c)
			}
		}
	}
}
