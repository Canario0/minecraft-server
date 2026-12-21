package state

import (
	"slices"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// MaxFailed is how many combinations that did not start are remembered.
const MaxFailed = 20

// Updates is what the last check for updates found, and why they wait.
type Updates struct {
	Checked     time.Time `json:"checked,omitzero"`
	Found       *Found    `json:"found,omitempty"`
	CheckFailed *Failure  `json:"check_failed,omitempty"`
	Held        *Failure  `json:"waits,omitempty"`     // why the automatic apply waits; "held" of before could be for a hotfix
	Failed      []string  `json:"failed,omitempty"`    // combinations that did not start, newest first
	ByChange    []string  `json:"by_change,omitempty"` // jars that a change of the game disabled, without .disabled
}

// Found are the updates for the game version Game.
type Found struct {
	Game      string      `json:"game"`
	Mods      []ModUpdate `json:"mods,omitempty"`
	Loader    *Step       `json:"loader,omitempty"`
	Hotfix    *Hotfix     `json:"hotfix,omitempty"`
	Unchecked []Jar       `json:"unchecked,omitempty"` // jars that stay as they are
	Cut       bool        `json:"cut,omitempty"`       // a folder had more jars than were looked at
}

// Any reports whether there is something to apply: the hotfix is another game version, which
// only a person changes to.
func (f *Found) Any() bool { return len(f.Mods) > 0 || f.Loader != nil }

// Jar is a jar that the updates leave as it is or turn off. Why is a mods.Reason,
// and Needs the dependency that it lacks, if it is known.
type Jar struct {
	File  string `json:"file"`
	Name  string `json:"name"`
	Why   string `json:"why"`
	Needs string `json:"needs,omitempty"`
}

// Step is a change from one version to another.
type Step struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// ModUpdate is a new version of a mod, or a mod to add or enable again.
type ModUpdate struct {
	File       string `json:"file"`
	Project    string `json:"project"`
	Name       string `json:"name"`
	From       string `json:"from"`
	To         string `json:"to"`
	Dependency bool   `json:"dependency,omitempty"`
	Reenable   bool   `json:"reenable,omitempty"`
	Disabled   bool   `json:"disabled,omitempty"`
	Older      bool   `json:"older,omitempty"` // To is a lower number than From
}

// Hotfix is a newer game version of the same line, and the mods it still lacks.
type Hotfix struct {
	Version   string `json:"version"`
	Missing   []Jar  `json:"missing,omitempty"` // active jars that it would turn off
	Unchecked []Jar  `json:"unchecked,omitempty"`
}

// LogMark tells one latest.log from another that took its place.
type LogMark struct {
	Inode uint64 `json:"inode"`
	MTime int64  `json:"mtime"` // UnixNano
}

// Change is a change of the server's game, loader or mods in progress, so that a cut
// can be finished or undone.
type Change struct {
	ID          string         `json:"id"`
	Kind        string         `json:"kind"`
	User        string         `json:"user"`
	At          time.Time      `json:"at"`
	From        string         `json:"from"` // game versions; equal when it stays
	To          string         `json:"to"`
	Backup      string         `json:"backup"`
	Phase       string         `json:"phase"` // preparing, replacing, starting, confirmed, restoring, stuck
	Combination string         `json:"combination,omitempty"`
	Log         LogMark        `json:"log,omitzero"`        // latest.log when starting began
	ByChange    []string       `json:"by_change,omitempty"` // Updates.ByChange once it is confirmed
	Auto        bool           `json:"auto,omitempty"`
	Reason      []i18n.Message `json:"reason,omitempty"` // when stuck
}

// NoteFailed remembers that the combination c did not start, as the newest.
func (u *Updates) NoteFailed(c string) {
	u.Failed = slices.DeleteFunc(u.Failed, func(f string) bool { return f == c })
	u.Failed = slices.Insert(u.Failed, 0, c)
	if len(u.Failed) > MaxFailed {
		u.Failed = u.Failed[:MaxFailed]
	}
}

func (u Updates) clone() Updates {
	if u.Found != nil {
		f := *u.Found
		f.Mods, f.Unchecked = slices.Clone(f.Mods), slices.Clone(f.Unchecked)
		if f.Loader != nil {
			l := *f.Loader
			f.Loader = &l
		}
		if f.Hotfix != nil {
			h := *f.Hotfix
			h.Missing, h.Unchecked = slices.Clone(h.Missing), slices.Clone(h.Unchecked)
			f.Hotfix = &h
		}
		u.Found = &f
	}
	u.CheckFailed, u.Held = u.CheckFailed.clone(), u.Held.clone()
	u.Failed, u.ByChange = slices.Clone(u.Failed), slices.Clone(u.ByChange)
	return u
}

func (c *Change) clone() *Change {
	if c == nil {
		return nil
	}
	d := *c
	d.Reason, d.ByChange = cloneMessages(d.Reason), slices.Clone(d.ByChange)
	return &d
}
