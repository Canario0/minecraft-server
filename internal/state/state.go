// SPDX-License-Identifier: GPL-3.0-only

// Package state keeps what mcsctl must remember across restarts.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mcout"
)

const maxHistory = 50

type Event struct {
	At     time.Time `json:"at"`
	User   string    `json:"user"`
	Action string    `json:"action"`
	Detail string    `json:"detail"`
	// Count is how many repeats this entry stands for; 0 means 1.
	Count int `json:"count,omitempty"`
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
	Launched         *Launched   `json:"launched,omitempty"`         // what the last Java was launched with
	// Requested are the changes to server.properties that mcsctl has saved since that
	// launch, by key. While it runs, Minecraft can write the whole file again with the
	// values that it holds, so they are applied again before the next launch.
	Requested map[string]Requested `json:"requested,omitempty"`
	// KeepAdmins is there while the whitelist that a person turned on lacks its administrators.
	KeepAdmins *KeepAdmins `json:"keep_admins,omitempty"`
	// BackupsMarked are own backup folders that had the mark: without it now, the disk may not be mounted.
	BackupsMarked []string `json:"backups_marked,omitempty"`
	Restore       *Restore `json:"restore,omitempty"` // in progress, or whose old files wait for Minecraft to run
	// LastAutomatic is when the last automatic backup that went well, or the last restore, was made.
	LastAutomatic   time.Time `json:"last_automatic,omitzero"`
	AutomaticFailed *Failure  `json:"automatic_failed,omitempty"` // since the last one that went well
	AutomaticWait   time.Time `json:"automatic_wait,omitzero"`    // no automatic backup before, after a cancel
	LogsCleaned     time.Time `json:"logs_cleaned,omitzero"`      // when the old logs were last removed
	Deletion        *Deletion `json:"deletion,omitempty"`         // of the server, in progress
	Updates         Updates   `json:"updates,omitzero"`
	Change          *Change   `json:"change,omitempty"` // of the game, loader or mods, in progress

	ModsFailed *ModsFailure `json:"mods_failed,omitempty"` // since the last changes to mods that went well
	// Took is how long the last operation of each kind that went well took, by its name.
	Took map[string]time.Duration `json:"took,omitempty"`
}

// Deletion is a deletion of the server that has begun to move its files, so that a cut
// can be finished or undone.
type Deletion struct {
	Backup string    `json:"backup"`
	Aside  string    `json:"aside"` // the folder being removed
	Logs   string    `json:"logs"`  // where logs/ and crash-reports/ went
	User   string    `json:"user"`
	At     time.Time `json:"at"`
}

// Failure is why something that mcsctl does by itself failed, and when.
type Failure struct {
	At     time.Time      `json:"at"`
	Reason []i18n.Message `json:"reason"`
	Blamed []Blamed       `json:"blamed,omitempty"` // by the log of a start that failed
}

// Blamed is a mod or plugin of the server that the end of the log blamed when Minecraft did
// not start. Reason is an mcout reason, Other the mod or version that the log names with it, and
// Versions those of Other that the log asks for.
type Blamed struct {
	File     string `json:"file"`
	SHA512   string `json:"sha512,omitempty"`
	Name     string `json:"name"`
	Reason   string `json:"reason"`
	Other    string `json:"other,omitempty"`
	Versions string `json:"versions,omitempty"`
	Offer    bool   `json:"offer,omitempty"` // it can be turned off: it is on
}

// withOther are the reasons whose text names the other mod or version.
var withOther = []string{mcout.Needs, mcout.Version, mcout.Breaks, mcout.Java}

// Message says why b is blamed. Another version said without one is just needed.
func (b Blamed) Message() i18n.Message {
	reason := b.Reason
	if reason == mcout.Version && (b.Other == "" || b.Versions == "") {
		reason = mcout.Needs
	}
	m := i18n.Message{Key: "mods.blamed." + reason, Args: []string{b.Name}}
	switch {
	case !slices.Contains(withOther, reason):
	case b.Other == "":
		m.Key += ".alone"
	case b.Versions == "":
		m.Args = append(m.Args, b.Other)
	default:
		if reason == mcout.Needs {
			m.Key += ".versions"
		}
		m.Args = append(m.Args, b.Other, b.Versions)
	}
	return m
}

func (f *Failure) clone() *Failure {
	if f == nil {
		return nil
	}
	c := *f
	c.Reason, c.Blamed = cloneMessages(c.Reason), slices.Clone(c.Blamed)
	return &c
}

func cloneMessages(m []i18n.Message) []i18n.Message {
	m = slices.Clone(m)
	for i := range m {
		m[i].Args = slices.Clone(m[i].Args)
	}
	return m
}

const MaxMarked = 10

// Launched is what the running Java was launched with: the settings that Minecraft
// only takes when it starts.
type Launched struct {
	Memory     string            `json:"memory"`
	Properties map[string]string `json:"properties"` // of server.properties, those that can be changed
	// Game are those of Properties that have been changed from the game since, as
	// /whitelist on does: the running Minecraft holds them, and writes them.
	Game map[string]string `json:"game,omitempty"`
}

// Holds returns the value of a setting of server.properties that the running
// Minecraft holds, if it is known.
func (l *Launched) Holds(key string) (string, bool) {
	if v, ok := l.Game[key]; ok {
		return v, true
	}
	v, ok := l.Properties[key]
	return v, ok
}

// Requested is a value that a person has given a setting through mcsctl.
type Requested struct {
	Value string    `json:"value"`
	User  string    `json:"user"`
	At    time.Time `json:"at"`
	// Failed says why it could not be applied again before the last launch. It is
	// tried again before the next one.
	Failed string `json:"failed,omitempty"`
	// Auto is for a change that mcsctl made with another one, which a change the
	// person asks for themselves always takes the place of.
	Auto bool `json:"auto,omitempty"`
}

// KeepAdmins asks for the administrators to go in the whitelist before the next launch.
type KeepAdmins struct {
	User   string         `json:"user"`             // who turned it on
	Failed []i18n.Message `json:"failed,omitempty"` // why some could not, the last time
}

// Restore is a restore that has begun to change the server folder, so that a cut can be
// finished or undone.
type Restore struct {
	Backup string    `json:"backup"`
	Before string    `json:"before,omitempty"` // the before-restore backup, if one was made
	Phase  string    `json:"phase"`            // "extracting", "swapping", "starting", "ran"
	Names  []string  `json:"names,omitempty"`  // what is swapped, in order
	Aside  []string  `json:"aside,omitempty"`  // what the backup does not have, set aside first
	User   string    `json:"user"`
	At     time.Time `json:"at"`
	Kept   *Restore  `json:"kept,omitempty"` // an earlier one whose set-aside files still wait for Minecraft to run
	// Unsaved is for a server that was replaced without a backup: what is set aside is
	// all there is of it.
	Unsaved bool `json:"unsaved,omitempty"`
	// ByChange is Updates.ByChange of the server in the backup.
	ByChange []string `json:"by_change,omitempty"`
	// KeepAdmins is whether State.KeepAdmins was there for the server in the backup.
	KeepAdmins bool `json:"keep_admins,omitempty"`
}

func (r *Restore) clone() *Restore {
	if r == nil {
		return nil
	}
	c := *r
	c.Names, c.Aside, c.Kept = slices.Clone(r.Names), slices.Clone(r.Aside), r.Kept.clone()
	c.ByChange = slices.Clone(r.ByChange)
	return &c
}

// Setup is what a setup writes after the files of the server: it is kept until it is
// written, so that a cut in between does not leave a server without it.
type Setup struct {
	Install  string `json:"install"` // the one in the manifest of the server it is for
	Open     bool   `json:"open,omitempty"`
	Hardcore bool   `json:"hardcore,omitempty"`
	Memory   string `json:"memory,omitempty"`
	// BackupsEvery and BackupsKeep are as in api.SetupRequest.
	BackupsEvery string `json:"backups_every,omitempty"`
	BackupsKeep  *int   `json:"backups_keep,omitempty"`
}

// Record adds e as the newest event.
func (s *State) Record(e Event) {
	s.History = slices.Insert(s.History, 0, e)
}

// Repeat records e, merging it into an earlier identical event if only events accepted by
// over lie between.
func (s *State) Repeat(e Event, over func(Event) bool) {
	for i, h := range s.History {
		if h.Action == e.Action && h.Detail == e.Detail {
			e.Count = max(h.Count, 1) + 1
			s.History = slices.Delete(s.History, i, i+1)
			break
		}
		if !over(h) {
			break
		}
	}
	s.Record(e)
}

func (s State) clone() State {
	s.Crashes = slices.Clone(s.Crashes)
	s.History = slices.Clone(s.History)
	if s.Launched != nil {
		l := *s.Launched
		l.Properties = maps.Clone(l.Properties)
		l.Game = maps.Clone(l.Game)
		s.Launched = &l
	}
	s.Requested = maps.Clone(s.Requested)
	if s.KeepAdmins != nil {
		k := *s.KeepAdmins
		k.Failed = slices.Clone(k.Failed)
		s.KeepAdmins = &k
	}
	s.Took = maps.Clone(s.Took)
	s.BackupsMarked = slices.Clone(s.BackupsMarked)
	if s.PendingSetup != nil {
		c := *s.PendingSetup
		if c.BackupsKeep != nil {
			keep := *c.BackupsKeep
			c.BackupsKeep = &keep
		}
		s.PendingSetup = &c
	}
	s.Restore = s.Restore.clone()
	s.AutomaticFailed = s.AutomaticFailed.clone()
	if s.Deletion != nil {
		d := *s.Deletion
		s.Deletion = &d
	}
	s.Updates = s.Updates.clone()
	s.Change = s.Change.clone()
	if s.ModsFailed != nil {
		f := *s.ModsFailed
		f.Failure = *f.Failure.clone()
		s.ModsFailed = &f
	}
	return s
}

// Store holds the state and its copy on disk. It is safe for concurrent use.
type Store struct {
	path  string
	write func(path string, data []byte, mode os.FileMode) error
	mu    sync.Mutex
	cur   State
}

// OpenWith loads the state saved at path, or an empty one if there is none, and saves
// it with write. If the content is corrupt it starts empty, keeps the old file with a
// .bad suffix and reports recovered. A file that cannot be read is an error and stays
// in place.
func OpenWith(path string, write func(path string, data []byte, mode os.FileMode) error) (s *Store, recovered bool, err error) {
	s = &Store{path: path, write: write}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	st, err := decode(data)
	if err != nil {
		if err := os.Rename(path, path+".bad"); err != nil {
			return nil, false, fmt.Errorf("set aside corrupt state: %w", err)
		}
		return s, true, nil
	}
	s.cur = *st
	return s, false, nil
}

// Validate says whether data is a saved state.
func Validate(data []byte) error {
	_, err := decode(data)
	return err
}

func decode(data []byte) (*State, error) {
	var st *State // stays nil if the content is null
	err := json.Unmarshal(data, &st)
	if err == nil && st == nil {
		err = errors.New("null")
	}
	return st, err
}

// Get returns a copy of the state.
func (s *Store) Get() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur.clone()
}

// Hold waits for the update in progress and prevents any other until release. Get
// waits too. Calling release again does nothing.
func (s *Store) Hold() (release func()) {
	s.mu.Lock()
	return sync.OnceFunc(s.mu.Unlock)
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
	err = s.write(s.path, append(data, '\n'), 0o644)
	if err != nil && !errors.Is(err, fsutil.ErrNotDurable) {
		return err
	}
	s.cur = next.clone() // fn may have kept the slices of next
	return err
}
