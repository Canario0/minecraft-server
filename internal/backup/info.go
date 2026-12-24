// SPDX-License-Identifier: GPL-3.0-only

// Package backup writes, verifies and extracts the archives of the server folder.
package backup

import "time"

// Kind is why a backup was made, which decides how long it is kept.
type Kind string

const (
	Automatic     Kind = "automatic"
	BeforeRestore Kind = "before-restore"
	Manual        Kind = "manual"
	BeforeDelete  Kind = "before-delete"
	BeforeChange  Kind = "before-change"
)

// Temporary reports whether a backup of k is one that retention may remove; a kind that
// is not listed here is kept for ever.
func (k Kind) Temporary() bool { return k == Automatic || k == BeforeRestore || k == BeforeChange }

// Info is the record of a backup: its ficha, <ID>.json, and the last entry of its archive.
type Info struct {
	ID            string    `json:"id"`
	Created       time.Time `json:"created"`
	Kind          Kind      `json:"kind"`
	Permanent     bool      `json:"permanent"`
	Name          string    `json:"name,omitempty"` // only in the ficha: see CleanName
	User          string    `json:"user,omitempty"`
	Loader        string    `json:"loader"`
	GameVersion   string    `json:"game_version"`
	LoaderVersion string    `json:"loader_version,omitempty"`
	World         string    `json:"world"`              // level-name
	SHA256        string    `json:"sha256"`             // of the archive
	NoWorld       bool      `json:"no_world,omitempty"` // the server had not made its world yet
	Mods          []string  `json:"mods,omitempty"`     // jars in mods/ and plugins/, at most 500
	Size          int64     `json:"size"`               // of the archive
	Content       int64     `json:"content"`            // of the files in it
	Unsteady      []string  `json:"unsteady,omitempty"` // kept changing while copied; at most 100
	Version       string    `json:"mcsctl"`             // of mcsctl
	// ByChange are the jars that a change had turned off, and not their owner, without .disabled.
	ByChange []string `json:"by_change,omitempty"`
	// KeepAdmins is whether the whitelist was going to be on, still without its administrators.
	KeepAdmins bool `json:"keep_admins,omitempty"`
}

// ArchiveManifest is the name of the last entry of an archive: its Info, for whoever opens
// it without mcsctl. ExtractWith leaves it out.
const ArchiveManifest = "mcsctl-backup.json"

// Excluded are the names at the top of the server folder that a backup leaves out and a
// restore never touches.
var Excluded = []string{"logs", "crash-reports", ".mcsctl"}

// maxUnsteady is how many files Info.Unsteady names at most.
const maxUnsteady = 100

// Source is what a backup copies.
type Source struct {
	Dir string // the server folder
}

// Progress is told the bytes copied so far and the total.
type Progress func(done, total int64)
