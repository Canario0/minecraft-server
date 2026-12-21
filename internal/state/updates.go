package state

import (
	"maps"
	"slices"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// MaxFailed is how many combinations that failed are remembered.
const MaxFailed = 20

// Updates is what the last check for updates found, and why they wait.
type Updates struct {
	Checked     time.Time `json:"checked,omitzero"`
	Found       *Found    `json:"found,omitempty"`
	CheckFailed *Failure  `json:"check_failed,omitempty"`
	Held        *Failure  `json:"waits,omitempty"`     // why the automatic apply waits; "held" of before could be for a hotfix
	Failed      []string  `json:"failed,omitempty"`    // combinations that failed, newest first
	ByChange    []string  `json:"by_change,omitempty"` // jars that a change of the game disabled, without .disabled
	// Known is what the last look learnt of each jar, by its SHA-512. It is of the content of
	// a jar, so it is not forgotten when the files of the server change.
	Known map[string]KnownMod `json:"known,omitempty"`
}

// KnownMod is what Modrinth says of a jar; the zero one is of a jar that it does not know.
type KnownMod struct {
	Project string   `json:"project,omitempty"`
	Name    string   `json:"name,omitempty"`   // of the project
	Number  string   `json:"number,omitempty"` // of the version
	Needs   []string `json:"needs,omitempty"`  // the installed projects that it requires
}

// MaxPending is how many changes to mods may wait to be applied.
const MaxPending = 100

// PendingChange is a change to a mod that somebody has marked: File and SHA512 are the jar
// it was marked on, and Action a mods.Action.
type PendingChange struct {
	Action  string    `json:"action"`
	Project string    `json:"project,omitempty"` // empty if Modrinth is not known to have it
	File    string    `json:"file"`
	SHA512  string    `json:"sha512,omitempty"` // empty if the jar cannot be read
	Name    string    `json:"name"`
	User    string    `json:"user"`
	At      time.Time `json:"at"`
}

// Moved is a jar with a pending change that a change of the server replaces or renames.
type Moved struct {
	File     string `json:"file"`
	SHA512   string `json:"sha512,omitempty"`
	ToFile   string `json:"to_file"`
	ToSHA512 string `json:"to_sha512,omitempty"`
}

// Move is a file that a change moves, by its paths in the server folder.
type Move struct {
	From   string  `json:"from"`
	To     string  `json:"to"`
	SHA512 string  `json:"sha512,omitempty"` // of a jar
	Mark   LogMark `json:"mark,omitzero"`    // of a jar that cannot be read, instead
}

// ModsBefore is the way back from the last changes to mods that were applied. The jars that
// they set aside are in the work folder of the change ID.
type ModsBefore struct {
	ID    string    `json:"id"`
	User  string    `json:"user"`
	At    time.Time `json:"at"`
	Moves []Move    `json:"moves"`
	// Folder tells the jars that the changes left from any others, to know whether somebody
	// has touched them since.
	Folder string `json:"folder"`
}

// ModsFailure is why the last try to apply the pending changes failed.
type ModsFailure struct {
	Failure
	// Down is when Minecraft was left stopped, as it does not start with the jars of before
	// either, or some of those are lost.
	Down bool `json:"down,omitempty"`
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

// LogMark tells a file, such as latest.log, from another that took its place.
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
	Moved       []Moved        `json:"moved,omitempty"`     // where the pending changes go once it is confirmed
	Auto        bool           `json:"auto,omitempty"`
	Reason      []i18n.Message `json:"reason,omitempty"` // when stuck

	// The rest is only of a change to mods, whose way back is its moves and not a backup.

	Moves   []Move          `json:"moves,omitempty"`   // all, noted before the first
	Applied []PendingChange `json:"applied,omitempty"` // those that it carries out
	Folder  string          `json:"folder,omitempty"`  // as ModsBefore.Folder
	Ran     bool            `json:"ran,omitempty"`     // Minecraft ran before
}

// NoteFailed remembers that the combination c failed, as the newest.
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
	u.Known = maps.Clone(u.Known)
	for sha, k := range u.Known {
		k.Needs = slices.Clone(k.Needs)
		u.Known[sha] = k
	}
	return u
}

func (c *Change) clone() *Change {
	if c == nil {
		return nil
	}
	d := *c
	d.Reason, d.ByChange = cloneMessages(d.Reason), slices.Clone(d.ByChange)
	d.Moved, d.Moves, d.Applied = slices.Clone(d.Moved), slices.Clone(d.Moves), slices.Clone(d.Applied)
	return &d
}
