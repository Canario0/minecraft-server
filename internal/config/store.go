package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Canario0/minecraft-server/internal/fsutil"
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

// Problem says why the file on disk is being ignored, or nil.
func (s *Store) Problem() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.problem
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
		// Failing to keep the copy must not stop the new settings from applying;
		// it only matters if the file is broken at the next start.
		_ = fsutil.WriteAtomic(s.lastValid, data, 0o644)
	}
	return c, changed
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
