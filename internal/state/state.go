// Package state keeps what mcsctl must remember across restarts.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/Canario0/minecraft-server/internal/fsutil"
)

const maxHistory = 50

type Event struct {
	At     time.Time `json:"at"`
	User   string    `json:"user"`
	Action string    `json:"action"`
	Detail string    `json:"detail"`
}

type State struct {
	StoppedOnPurpose bool        `json:"stopped_on_purpose"` // only honoured while BootID matches
	BootID           string      `json:"boot_id"`
	Crashes          []time.Time `json:"crashes"`                    // not bounded here: whoever adds one drops the old ones
	GaveUp           bool        `json:"gave_up"`                    // the server failed after those crashes: the next start forgets them
	PendingAdmin     string      `json:"pending_admin,omitempty"`    // player to make an administrator once Minecraft runs
	PendingAdminBy   string      `json:"pending_admin_by,omitempty"` // account that asked for it
	PendingSetup     *Setup      `json:"pending_setup,omitempty"`    // choices of a setup that has not written them all yet
	History          []Event     `json:"history"`                    // newest first, at most 50
}

// Setup is what a setup writes after the files of the server: it is kept until it is
// written, so that a cut in between does not leave a server without it.
type Setup struct {
	Install  string `json:"install"` // the one in the manifest of the server it is for
	Open     bool   `json:"open,omitempty"`
	Hardcore bool   `json:"hardcore,omitempty"`
	Memory   string `json:"memory,omitempty"`
}

// Record adds e as the newest event.
func (s *State) Record(e Event) {
	s.History = slices.Insert(s.History, 0, e)
}

func (s State) clone() State {
	s.Crashes = slices.Clone(s.Crashes)
	s.History = slices.Clone(s.History)
	if s.PendingSetup != nil {
		c := *s.PendingSetup
		s.PendingSetup = &c
	}
	return s
}

// Store holds the state and its copy on disk. It is safe for concurrent use.
type Store struct {
	path string
	mu   sync.Mutex
	cur  State
}

// Open loads the state saved at path, or an empty one if there is none. If the
// content is corrupt it starts empty, keeps the old file with a .bad suffix and
// reports recovered. A file that cannot be read is an error and stays in place.
func Open(path string) (s *Store, recovered bool, err error) {
	s = &Store{path: path}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var st *State // stays nil if the content is null
	if err := json.Unmarshal(data, &st); err != nil || st == nil {
		if err := os.Rename(path, path+".bad"); err != nil {
			return nil, false, fmt.Errorf("set aside corrupt state: %w", err)
		}
		return s, true, nil
	}
	s.cur = *st
	return s, false, nil
}

// Get returns a copy of the state.
func (s *Store) Get() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur.clone()
}

// Hold waits for the update in progress and prevents any other until release. Get
// waits too.
func (s *Store) Hold() (release func()) {
	s.mu.Lock()
	return s.mu.Unlock
}

// Update applies fn and saves the result durably before returning. If saving
// fails the state in memory does not change, unless the new one is on disk by then.
// fn must not call the store.
func (s *Store) Update(fn func(*State)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cur.clone()
	fn(&next)
	if len(next.History) > maxHistory {
		next.History = next.History[:maxHistory]
	}
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	err = fsutil.WriteAtomic(s.path, append(data, '\n'), 0o644)
	if err != nil && !errors.Is(err, fsutil.ErrNotDurable) {
		return err
	}
	s.cur = next.clone() // fn may have kept the slices of next
	return err
}
