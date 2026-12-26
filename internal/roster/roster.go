// SPDX-License-Identifier: GPL-3.0-only

// Package roster reads and edits Minecraft's own lists of players, in the server
// folder.
package roster

import (
	"bytes"
	"crypto/md5"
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
	// MaintenanceFile is of mcsctl: it has the whitelist that comes back after maintenance.
	MaintenanceFile = "maintenance.json"
)

// maxSize is far more than the lists of a big server take.
const maxSize = 4 << 20

// dateFormat is how Minecraft writes when something ends.
const dateFormat = "2006-01-02 15:04:05 -0700"

// Entry is a player in a list. Who they are is their UUID: the name may be an old one.
type Entry struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

func (e Entry) entry() Entry { return e }

// SameAccount reports whether e and other are the same account, which has to be known.
func (e Entry) SameAccount(other Entry) bool {
	return e.UUID != "" && strings.EqualFold(e.UUID, other.UUID)
}

// OfflineUUID is the account that Minecraft gives to name, as it is written, when it does not
// check them with Mojang.
func OfflineUUID(name string) string {
	id := md5.Sum([]byte("OfflinePlayer:" + name))
	id[6], id[8] = id[6]&0x0f|0x30, id[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

// Op is an operator and its permission level.
type Op struct {
	Entry
	Level int `json:"level"`
}

// Ban is a banned player.
type Ban struct {
	Entry
	Reason  string `json:"reason"`
	Expires text   `json:"expires"`
}

// text is empty if the file has something else there.
type text string

func (t *text) UnmarshalJSON(data []byte) error {
	var s string
	_ = json.Unmarshal(data, &s)
	*t = text(s)
	return nil
}

// Ends is when the ban ends, or zero if it is for ever, as with anything but a date.
func (b Ban) Ends() time.Time {
	end, _ := time.Parse(dateFormat, string(b.Expires))
	return end
}

// Expired reports whether the ban has ended. Minecraft may leave it in the file.
func (b Ban) Expired() bool { return !b.Ends().IsZero() && time.Now().After(b.Ends()) }

// Whitelist returns the players of the whitelist.
func Whitelist(dir string) ([]Entry, error) { return read[Entry](dir, WhitelistFile) }

// Ops returns the operators.
func Ops(dir string) ([]Op, error) { return read[Op](dir, OpsFile) }

// Bans returns the banned players.
func Bans(dir string) ([]Ban, error) { return read[Ban](dir, BansFile) }

// Known returns the players that the server has seen, the most recent first.
func Known(dir string) ([]Entry, error) { return read[Entry](dir, KnownFile) }

// Accounts returns those of Known whose account has not expired. Minecraft looks for the
// others again, as their name may be of somebody else now.
func Accounts(dir string) ([]Entry, error) {
	type cached struct {
		Entry
		ExpiresOn text `json:"expiresOn"`
	}
	list, err := read[cached](dir, KnownFile)
	var valid []Entry
	for _, c := range list {
		if end, err := time.Parse(dateFormat, string(c.ExpiresOn)); err == nil && time.Now().Before(end) && c.UUID != "" {
			valid = append(valid, c.Entry)
		}
	}
	return valid, err
}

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
	return edit(dir, OpsFile, []string{e.Name}, func(records []record) ([]record, bool) {
		found := false
		for _, r := range records {
			if e.SameAccount(r.entry()) {
				r["level"], found = added["level"], true
			}
		}
		if !found {
			records = append(records, added)
		}
		return records, true
	})
}

// Remove takes out of the list in file the entries that are of name, as theirs says, and
// reports whether there was one.
func Remove(dir, file, name string, theirs func(Entry) bool) (bool, error) {
	if err := checkNames(name); err != nil {
		return false, err
	}
	list, err := Raw(dir, file)
	if err != nil {
		return false, err
	}
	list, found, err := RemoveFrom(list, theirs)
	if err != nil || !found {
		return false, err
	}
	return true, Replace(dir, file, list)
}

// Add puts in the whitelist those of all who are not in it, in one write.
func Add(dir string, all ...Entry) error {
	list, err := Raw(dir, WhitelistFile)
	if err != nil {
		return err
	}
	added, err := AddTo(list, all...)
	if err != nil || bytes.Equal(added, list) {
		return err
	}
	return Replace(dir, WhitelistFile, added)
}

// AddTo returns list with those of all who are not in it, or list itself if all are.
func AddTo(list json.RawMessage, all ...Entry) (json.RawMessage, error) {
	added := make([]record, len(all))
	for i, e := range all {
		if err := checkNames(e.Name); err != nil {
			return nil, err
		}
		r, err := toRecord(e)
		if err != nil {
			return nil, err
		}
		added[i] = r
	}
	return appendNew(list, added)
}

// Merge returns list with the entries of more whose account is not in it, unless skip
// says so. They go whole and with any name, as they were not typed here. An entry
// without account is left out: Minecraft does not read it.
func Merge(list, more json.RawMessage, skip func(Entry) bool) (json.RawMessage, error) {
	var added []record
	if err := json.Unmarshal(more, &added); err != nil {
		return nil, fmt.Errorf("parse a list of players: %w", err)
	}
	added = slices.DeleteFunc(added, func(r record) bool { return r.entry().UUID == "" || skip(r.entry()) })
	return appendNew(list, added)
}

// appendNew returns list with those of added whose account is not in it, or list itself
// if all are.
func appendNew(list json.RawMessage, added []record) (json.RawMessage, error) {
	list, _, err := change(list, func(records []record) ([]record, bool) {
		n := len(records)
		for _, a := range added {
			e := a.entry()
			if !slices.ContainsFunc(records, func(r record) bool { return e.SameAccount(r.entry()) }) {
				records = append(records, a)
			}
		}
		return records, len(records) > n
	})
	return list, err
}

// RemoveFrom returns list without the entries that theirs says, and reports whether
// there was one. Without one, it is list itself.
func RemoveFrom(list json.RawMessage, theirs func(Entry) bool) (json.RawMessage, bool, error) {
	return change(list, func(records []record) ([]record, bool) {
		n := len(records)
		records = slices.DeleteFunc(records, func(r record) bool { return theirs(r.entry()) })
		return records, len(records) < n
	})
}

// Raw returns the list in file as it is written, or an empty one if it is not there.
func Raw(dir, file string) (json.RawMessage, error) {
	path := filepath.Join(dir, file)
	var data json.RawMessage
	if err := load(path, &data); err != nil {
		return nil, err
	}
	var records []record
	if data != nil {
		if err := json.Unmarshal(data, &records); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
	}
	if records == nil { // no file, or null
		return json.RawMessage("[]"), nil
	}
	return data, nil
}

// Entries returns the players of list, with any name, as Merge takes them: without an
// account Minecraft does not read them.
func Entries(list json.RawMessage) ([]Entry, error) {
	var records []record
	if err := json.Unmarshal(list, &records); err != nil {
		return nil, fmt.Errorf("parse a list of players: %w", err)
	}
	all := []Entry{}
	for _, r := range records {
		if e := r.entry(); e.UUID != "" {
			all = append(all, e)
		}
	}
	return all, nil
}

// Odd is an entry of any of the lists whose name is not valid.
type Odd struct {
	Ban
	Level int `json:"level"`
}

// OddOnes returns those of list. Minecraft follows them as the others, which are the only
// ones that Ops, Bans and Players give.
func OddOnes(list json.RawMessage) ([]Odd, error) {
	var all []Odd
	if err := json.Unmarshal(list, &all); err != nil {
		return nil, fmt.Errorf("parse a list of players: %w", err)
	}
	return slices.DeleteFunc(all, func(o Odd) bool { return o.UUID == "" || instance.ValidPlayerName(o.Name) }), nil
}

// Players returns the players of list that have a valid name, as Whitelist does.
func Players(list json.RawMessage) ([]Entry, error) {
	var all []Entry
	if err := json.Unmarshal(list, &all); err != nil {
		return nil, fmt.Errorf("parse a list of players: %w", err)
	}
	return validNames(all), nil
}

// Replace writes list as file, keeping its mode.
func Replace(dir, file string, list json.RawMessage) error {
	path := filepath.Join(dir, file)
	mode := os.FileMode(0o600)
	switch info, err := os.Lstat(path); {
	case err == nil && info.Mode().IsRegular():
		mode = info.Mode().Perm()
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return err
	}
	return fsutil.WriteAtomic(path, list, mode)
}

// AddBan bans e for ever, also if they have a ban with an end. Someone already banned for
// ever stays as they are.
func AddBan(dir string, e Entry, reason string) error {
	added, err := toRecord(struct {
		Entry
		Created string `json:"created"`
		Source  string `json:"source"`
		Expires string `json:"expires"`
		Reason  string `json:"reason"`
	}{e, time.Now().Format(dateFormat), "mcsctl", "forever", reason})
	if err != nil {
		return err
	}
	return edit(dir, BansFile, []string{e.Name}, func(records []record) ([]record, bool) {
		is := func(r record) bool { return e.SameAccount(r.entry()) }
		if slices.ContainsFunc(records, func(r record) bool { return is(r) && !r.ends() }) {
			return records, false
		}
		return append(slices.DeleteFunc(records, is), added), true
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

// entry is who r is of. What cannot be read is empty.
func (r record) entry() (e Entry) {
	_ = json.Unmarshal(r["uuid"], &e.UUID)
	_ = json.Unmarshal(r["name"], &e.Name)
	return e
}

// ends reports whether r, a ban, has an end.
func (r record) ends() bool {
	var b Ban
	_ = json.Unmarshal(r["expires"], &b.Expires)
	return !b.Ends().IsZero()
}

// read returns the entries of file that have a valid name.
func read[T interface{ entry() Entry }](dir, file string) ([]T, error) {
	var list []T
	if err := load(filepath.Join(dir, file), &list); err != nil {
		return nil, err
	}
	return validNames(list), nil
}

// validNames returns those of list that have a valid name.
func validNames[T interface{ entry() Entry }](list []T) []T {
	return slices.DeleteFunc(list, func(v T) bool { return !instance.ValidPlayerName(v.entry().Name) })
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

// checkNames fails with the first name that no player can have.
func checkNames(names ...string) error {
	for _, name := range names {
		if !instance.ValidPlayerName(name) {
			return fmt.Errorf("invalid player name %q", name)
		}
	}
	return nil
}

// edit rewrites file with what apply makes of its entries, keeping its mode. names
// are the players that the change is about.
func edit(dir, file string, names []string, apply func([]record) ([]record, bool)) error {
	if err := checkNames(names...); err != nil {
		return err
	}
	list, err := Raw(dir, file)
	if err != nil {
		return err
	}
	list, changed, err := change(list, apply)
	if err != nil || !changed {
		return err
	}
	return Replace(dir, file, list)
}

// change returns what apply makes of the entries of list, or list itself if apply
// says that it changed nothing.
func change(list json.RawMessage, apply func([]record) ([]record, bool)) (json.RawMessage, bool, error) {
	var records []record
	if err := json.Unmarshal(list, &records); err != nil {
		return nil, false, fmt.Errorf("parse a list of players: %w", err)
	}
	records, changed := apply(records)
	if !changed {
		return list, false, nil
	}
	data, err := json.MarshalIndent(records, "", "  ")
	return data, err == nil, err
}
