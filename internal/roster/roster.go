// SPDX-License-Identifier: GPL-3.0-only

// Package roster reads and edits Minecraft's own lists of players, in the server
// folder.
package roster

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// The files of the lists.
const (
	WhitelistFile = "whitelist.json"
	OpsFile       = "ops.json"
	BansFile      = "banned-players.json"
	KnownFile     = "usercache.json"
)

// maxSize is far more than the lists of a big server take.
const maxSize = 4 << 20

// Entry is a player in a list.
type Entry struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

func (e Entry) entry() Entry { return e }

// Op is an operator and its permission level.
type Op struct {
	Entry
	Level int `json:"level"`
}

// Ban is a banned player.
type Ban struct {
	Entry
	Reason string `json:"reason"`
}

// Whitelist returns the players of the whitelist.
func Whitelist(dir string) ([]Entry, error) { return read[Entry](dir, WhitelistFile) }

// Ops returns the operators.
func Ops(dir string) ([]Op, error) { return read[Op](dir, OpsFile) }

// Bans returns the banned players.
func Bans(dir string) ([]Ban, error) { return read[Ban](dir, BansFile) }

// Known returns the players that the server has seen, the most recent first.
func Known(dir string) ([]Entry, error) { return read[Entry](dir, KnownFile) }

// Same reports whether two names are of the same player.
func Same(a, b string) bool { return strings.EqualFold(a, b) }

// SetLevel makes e an operator with level, or changes the level of one.
func SetLevel(dir string, e Entry, level int) error {
	added, err := toRecord(struct {
		Entry
		Level               int  `json:"level"`
		BypassesPlayerLimit bool `json:"bypassesPlayerLimit"`
	}{Entry: e, Level: level})
	if err != nil {
		return err
	}
	return edit(dir, OpsFile, e.Name, func(records []record) ([]record, bool) {
		found := false
		for _, r := range records {
			if r.is(e.Name) {
				r["level"], found = added["level"], true
			}
		}
		if !found {
			records = append(records, added)
		}
		return records, true
	})
}

// Remove takes name out of the list in file, and reports whether it was there.
func Remove(dir, file, name string) (bool, error) {
	found := false
	err := edit(dir, file, name, func(records []record) ([]record, bool) {
		n := len(records)
		records = slices.DeleteFunc(records, func(r record) bool { return r.is(name) })
		found = len(records) < n
		return records, found
	})
	return found, err
}

// Add puts e in the whitelist.
func Add(dir string, e Entry) error { return add(dir, WhitelistFile, e.Name, e) }

// AddBan bans e for ever. Someone already banned stays as they are.
func AddBan(dir string, e Entry, reason string) error {
	return add(dir, BansFile, e.Name, struct {
		Entry
		Created string `json:"created"`
		Source  string `json:"source"`
		Expires string `json:"expires"`
		Reason  string `json:"reason"`
	}{e, time.Now().Format("2006-01-02 15:04:05 -0700"), "mcsctl", "forever", reason})
}

// add appends v to the list in file unless name is in it.
func add(dir, file, name string, v any) error {
	added, err := toRecord(v)
	if err != nil {
		return err
	}
	return edit(dir, file, name, func(records []record) ([]record, bool) {
		if slices.ContainsFunc(records, func(r record) bool { return r.is(name) }) {
			return records, false
		}
		return append(records, added), true
	})
}

// record is an entry with all its fields, those unknown here too.
type record map[string]json.RawMessage

func toRecord(v any) (record, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var r record
	return r, json.Unmarshal(data, &r)
}

func (r record) is(name string) bool {
	var s string
	return json.Unmarshal(r["name"], &s) == nil && Same(s, name)
}

// read returns the entries of file that have a valid name.
func read[T interface{ entry() Entry }](dir, file string) ([]T, error) {
	var list []T
	if err := load(filepath.Join(dir, file), &list); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(list, func(v T) bool { return !instance.ValidPlayerName(v.entry().Name) }), nil
}

// load decodes the list in path into list. A missing file is an empty list. A named
// pipe or a link, which Minecraft's mods can leave there, is not read.
func load(path string, list any) error {
	data, err := fsutil.ReadRegular(path, maxSize)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, list); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}

// edit rewrites file with what change makes of its entries, keeping its mode. name
// is the player that the change is about.
func edit(dir, file, name string, change func([]record) ([]record, bool)) error {
	if !instance.ValidPlayerName(name) {
		return fmt.Errorf("invalid player name %q", name)
	}
	path := filepath.Join(dir, file)
	var records []record
	if err := load(path, &records); err != nil {
		return err
	}
	records, changed := change(records)
	if !changed {
		return nil
	}
	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	switch info, err := os.Lstat(path); {
	case err == nil:
		mode = info.Mode().Perm()
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	return fsutil.WriteAtomic(path, data, mode)
}
