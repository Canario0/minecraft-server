// SPDX-License-Identifier: GPL-3.0-only

// Package api is the local protocol between mcsctl and its service: HTTP with
// JSON over a Unix socket. Texts for people travel as i18n.Message, and the
// client translates them.
package api

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/complete"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

// Protocol is the version of everything in this package. Every request and
// every response carries it, and both sides refuse a different one.
const Protocol = 1

const protocolHeader = "Mcsctl-Protocol"

type Status struct {
	Phase       string       `json:"phase"` // as in supervisor.Phase
	Reason      i18n.Message `json:"reason,omitzero"`
	Loader      string       `json:"loader"`
	GameVersion string       `json:"game_version"`
	Since       time.Time    `json:"since"`
	Started     time.Time    `json:"started,omitzero"` // of this Java, which tells it from any other; zero without it
	Configured  bool         `json:"configured"`       // there is a server with a valid manifest
	// Setup is what a setup would find: SetupNew, SetupRecover, SetupInterrupted or
	// SetupForeign. It is empty when there is a server with its settings.
	Setup       string `json:"setup,omitempty"`
	StopOverdue bool   `json:"stop_overdue"` // Minecraft is stopping and somebody has already waited for it in vain
	// StopStep is what Minecraft has said that it is doing while it stops, as in
	// supervisor.StopStep. It is empty if it has said nothing.
	StopStep string `json:"stop_step,omitempty"`
	// Operation is the change in progress, whoever asked for it, or nil. Minecraft can
	// go on stopping after the operation that stops it has ended, if it is overdue.
	Operation    *Operation     `json:"operation,omitempty"`
	PlayersAsked bool           `json:"players_asked"` // without it Players says nothing
	Players      *Players       `json:"players"`       // nil when unknown
	RSSBytes     uint64         `json:"rss_bytes"`     // 0 when unknown
	MaxHeapBytes uint64         `json:"max_heap_bytes"`
	Warnings     []i18n.Message `json:"warnings"`
	History      []state.Event  `json:"history"` // newest first
	Version      string         `json:"version"` // of the running service
	// Pending are the settings that have been changed since Minecraft started, and
	// that it only takes when it starts again. In the order of settings.Catalog.
	Pending    []string      `json:"pending,omitempty"`
	LastBackup *BackupBrief  `json:"last_backup,omitempty"`
	NextBackup time.Time     `json:"next_backup,omitzero"`
	Updates    *UpdatesBrief `json:"updates,omitempty"` // nil before the first look, or without a server
	// Blamed are the mods or plugins that the end of the log blamed in the last start that failed,
	// also in a change that was undone, or in a change that started without them; until another
	// start works. BlamedNote says which, with them.
	Blamed     []state.Blamed `json:"blamed,omitempty"`
	BlamedNote i18n.Message   `json:"blamed_note,omitzero"`
	// Maintenance is nil without it.
	Maintenance *Maintenance `json:"maintenance,omitempty"`
}

// Operation is a change that is being made. There is never more than one.
type Operation struct {
	ID    string    `json:"id"`             // no other one has it, not even in another service
	Name  string    `json:"name"`           // setup, start, stop, restart, or reload, which is an update of mcsctl
	User  string    `json:"user,omitempty"` // the account that asked for it; empty if nobody did
	Since time.Time `json:"since"`
	Step  string    `json:"step,omitempty"` // one of the next ones, or empty if it has none
	// Until is when the warning ends and Minecraft begins to stop. Only in StepWarning.
	Until time.Time `json:"until,omitzero"`
	// Ends is when it should end, if that can be said.
	Ends time.Time `json:"ends,omitzero"`
	// Cancellable is whether Cancel can still end it.
	Cancellable bool  `json:"cancellable"`
	Done        int64 `json:"done,omitempty"` // bytes
	Total       int64 `json:"total,omitempty"`
}

// The steps of a stop and of a restart, in order. They skip those that are not needed.
// A start only has the last one.
const (
	StepAsking   = "asking"   // whether somebody is playing
	StepWarning  = "warning"  // the players know it and have until Until
	StepStopping = "stopping" // see Status.StopStep and Status.StopOverdue
	StepStarting = "starting"
)

// The steps of the operations on backups.
const (
	StepSaving     = "saving" // save-off and save-all flush
	StepCopying    = "copying"
	StepChecking   = "checking"
	StepExtracting = "extracting"
	StepSyncing    = "syncing" // what was written goes to the disk, which can take long
	StepSwapping   = "swapping"
	StepRemoving   = "removing"
)

// The steps of an update and of a change of the game version, besides those of a stop,
// a backup and a start.
const (
	StepDownloading = "downloading"
	StepReplacing   = "replacing"
	StepConfirming  = "confirming" // save-all flush once Minecraft runs
)

// StopOptions are for a stop and for a restart. The zero value is what a person gets
// without asking for anything else.
type StopOptions struct {
	// ID is for the Operation, so that whoever asks for it can cancel it: see NewID.
	// Without it the service chooses one.
	ID string `json:"id,omitempty"`
	// Now is for not giving the players time. They are told all the same.
	Now bool `json:"now,omitempty"`
	// Started is the one of the status that the person saw: no other Minecraft is stopped.
	// Without it, it is the one that there is.
	Started time.Time `json:"started,omitzero"`
}

// KillOptions say what to end, and what comes after it.
type KillOptions struct {
	// Started is the one of the status that the person saw: no other Minecraft is ended.
	Started time.Time `json:"started"`
	// Restart is the ID of the restart that waits for Minecraft to stop, if it has to go on
	// and start Minecraft again. Without it Minecraft stays stopped, and a restart that is
	// in progress ends there.
	Restart string `json:"restart,omitempty"`
}

// Killed is what a kill has done.
type Killed struct {
	// Outcome is Forced, Ended, Unseen or Crashed.
	Outcome string `json:"outcome"`
}

// What a kill has done: Minecraft has been ended without saving; or it had already
// ended by itself, or it has been stopped like always (see Client.Kill); or it had not
// been seen to end when the service stopped waiting, so nobody knows whether it saved;
// or it had crashed by itself before, and it stays stopped unless a restart goes on.
const (
	Forced  = "forced"
	Ended   = "ended"
	Unseen  = "unseen"
	Crashed = "crashed"
)

const maxID = 64

// NewID returns an ID for an operation.
func NewID() string { return rand.Text() }

// validID reports whether a client can choose id.
func validID(id string) bool {
	return len(id) <= maxID && !strings.ContainsFunc(id, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r == '-')
	})
}

// Completion is what completes the commands of the installed game.
type Completion struct {
	Data *complete.Data `json:"data"`
}

// KnownPlayers are the names that a command line can complete.
type KnownPlayers struct {
	Names []string `json:"names"`
}

type Players struct {
	Online int      `json:"online"`
	Max    int      `json:"max"`
	Names  []string `json:"names"` // all of them, or nil if only the count is known
}

// Player is somebody in one of Minecraft's lists, or who plays.
type Player struct {
	Name      string `json:"name"`
	UUID      string `json:"uuid,omitempty"`  // of the account, if it is known
	Other     bool   `json:"other,omitempty"` // the commands for Name are for another account
	Online    bool   `json:"online,omitempty"`
	Listed    bool   `json:"listed,omitempty"` // in the whitelist, on or off
	Level     int    `json:"level,omitempty"`  // 0 is not an administrator
	Banned    bool   `json:"banned,omitempty"`
	BanReason string `json:"ban_reason,omitempty"`
}

// PlayerList is who can join, who administers, who is banned and who plays.
type PlayerList struct {
	Whitelist   bool           `json:"whitelist"`
	Maintenance bool           `json:"maintenance,omitempty"` // then the whitelist is the one that comes back at the end
	Enforced    bool           `json:"enforced"`
	OpLevel     int            `json:"op_level"`     // what /op gives
	Offline     bool           `json:"offline"`      // online-mode=false: who joins has no account of Mojang
	OnlineKnown bool           `json:"online_known"` // whether who is online could be known
	Notice      bool           `json:"notice"`       // mods or plugins may change the levels
	Players     []Player       `json:"players"`
	Problems    []i18n.Message `json:"problems,omitempty"` // files that cannot be read
}

// The actions of a PlayerChange.
const (
	WhitelistAdd    = "whitelist_add"
	WhitelistRemove = "whitelist_remove"
	Op              = "op"
	Deop            = "deop"
	Kick            = "kick"
	Ban             = "ban"
	Pardon          = "pardon"
)

// MaxReason is the most characters of the reason of a kick or a ban.
const MaxReason = 100

// MaintenanceRequest closes the server to all but its administrators, or opens it again.
type MaintenanceRequest struct {
	ID     string         `json:"id,omitempty"` // of its Operation, or empty
	On     bool           `json:"on"`
	Reason string         `json:"reason,omitempty"` // what the players read, at most MaxReason
	Warn   *time.Duration `json:"warn,omitempty"`   // how long before they are told; nil is the setting
	Now    bool           `json:"now,omitempty"`    // they are told, and not waited for
	Agreed bool           `json:"agreed,omitempty"` // to what MaintenancePlan.Asks says
}

// MaintenancePlan is what a MaintenanceRequest would find.
type MaintenancePlan struct {
	Asks    []i18n.Message `json:"asks,omitempty"` // what has to be agreed to
	Players *Players       `json:"players"`        // nil when unknown
}

// Maintenance is that only the administrators can join.
type Maintenance struct {
	Since  time.Time `json:"since"`
	User   string    `json:"user"`
	Reason string    `json:"reason,omitempty"`
	Open   bool      `json:"open"` // anybody can join: somebody turned the whitelist off in the game
}

var (
	// ErrMaintenanceAlready is the answer when the server is closed already. It is not a failure.
	ErrMaintenanceAlready error = Fail(http.StatusConflict, "maintenance.already")
	ErrMaintenanceNone    error = Fail(http.StatusConflict, "maintenance.none")
	// ErrMaintenanceAsks refuses a request that does not agree to what MaintenancePlan.Asks says.
	ErrMaintenanceAsks error = Fail(http.StatusConflict, "maintenance.asks")
)

// PlayerChange is something to do with a player.
type PlayerChange struct {
	Name   string `json:"name"`
	Action string `json:"action"`
	Level  int    `json:"level,omitempty"`  // of Op; 0 is what /op gives
	Reason string `json:"reason,omitempty"` // of Kick and Ban
	// Offline is for the account that a server with online-mode=false makes from Name, as it is
	// written. Else Minecraft says which account has the name.
	Offline bool `json:"offline,omitempty"`
}

// PlayersPlanRequest asks what applying Changes would do.
type PlayersPlanRequest struct {
	Changes []PlayerChange `json:"changes"`
}

// PlayersPlan is what applying some changes of players would do.
type PlayersPlan struct {
	Restart  bool           `json:"restart"`        // a level, or an account that Minecraft does not know, needs it
	Same     []string       `json:"same,omitempty"` // who already is so
	Warnings []i18n.Message `json:"warnings,omitempty"`
	Changes  []PlayerChange `json:"changes"` // those left to do, with the names as Minecraft writes them
}

// ApplyPlayersRequest does Changes, in their order.
type ApplyPlayersRequest struct {
	ID      string         `json:"id,omitempty"` // of the operation, as StopOptions.ID
	Changes []PlayerChange `json:"changes"`
	Now     bool           `json:"now,omitempty"`     // as StopOptions.Now
	Restart bool           `json:"restart,omitempty"` // agreed to, if it needs one
}

// ErrNeedsRestart is when a level can only be given with a restart, and nobody agreed to it.
var ErrNeedsRestart error = Fail(http.StatusConflict, "players.needs_restart")

// ErrStartFirst is when Minecraft is stopped and the account of a player is not known: only
// Minecraft looks for one.
var ErrStartFirst error = Fail(http.StatusConflict, "players.start_first")

// What a setup finds in the folder of the server: nothing, so it can create a
// server there; a server of mcsctl without its settings, which it can keep
// (see SetupRequest.Recover); what a setup that was interrupted left, which a new
// one removes before it begins; or files that mcsctl did not install, over which
// it never creates a server.
const (
	SetupNew         = "new"
	SetupRecover     = "recover"
	SetupInterrupted = "interrupted"
	SetupForeign     = "foreign"
)

// Settings are the values of the settings of settings.Catalog, with the revisions
// of the files that they were read from. Those of server.properties are missing
// while there is no server.
type Settings struct {
	Items      []Setting `json:"items"`
	Config     string    `json:"config_revision"`     // config.Revision of config.toml
	Properties string    `json:"properties_revision"` // instance.Revision of server.properties, as SettingsFile gives it
}

type Setting struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	// Pending is for a value that has been saved, but Minecraft runs with another one.
	Pending bool `json:"pending"`
	// Error says why a saved value could not be applied before the last start; it
	// is tried again at the next one.
	Error i18n.Message `json:"error,omitzero"`
	// Note says something more about the value, such as that turning the whitelist
	// on has also enforced it.
	Note i18n.Message `json:"note,omitzero"`
}

// SettingChange gives a setting a value. Revision is that of the file of the
// setting, as Settings said it: if the file has changed since, nothing is changed.
type SettingChange struct {
	Key      string `json:"key"`
	Value    string `json:"value"`
	Revision string `json:"revision"`
}

// SettingsChanges gives several settings a value at once: all of them or none.
// Config and Properties are the revisions of the files, as Settings said them: if a
// file that would change has changed since, nothing is changed.
type SettingsChanges struct {
	Values     map[string]string `json:"values"`
	Config     string            `json:"config_revision"`
	Properties string            `json:"properties_revision"`
}

// SettingsFile is the whole content of a file of settings, to edit it by hand.
type SettingsFile struct {
	Name     string `json:"name"` // SettingsConfig or SettingsProperties
	Content  string `json:"content"`
	Revision string `json:"revision"` // of the content that was read, when it is saved
	// Encoding is "latin1" for a server.properties in Latin-1, which Minecraft also
	// accepts: Content is its text, and it is saved in Latin-1 again. JSON could not
	// carry its bytes.
	Encoding string `json:"encoding,omitempty"`
}

// The files that SettingsFile can be.
const (
	SettingsConfig     = "config"     // config.toml
	SettingsProperties = "properties" // server.properties
)

// SettingsFileName is the name on disk of the file kind, or "" if it is not one.
func SettingsFileName(kind string) string {
	switch kind {
	case SettingsConfig:
		return "config.toml"
	case SettingsProperties:
		return "server.properties"
	}
	return ""
}

// ErrSettingsChanged is the answer to a change of a file that is no longer the one
// that was read.
var ErrSettingsChanged error = Fail(http.StatusConflict, "settings.changed")

// SetupRequest asks for a new server. Version, Memory and Admin may be empty:
// the newest game version, a value worked out from the machine, and nobody.
type SetupRequest struct {
	Loader     string `json:"loader"`
	Version    string `json:"version"`
	Memory     string `json:"memory"`
	AcceptEULA bool   `json:"accept_eula"`
	Admin      string `json:"admin"`
	// Open is for a server without a whitelist: anybody who has its address can join.
	Open bool `json:"open"`
	// Recover keeps the server that is there and only writes its settings, with
	// Memory. It takes nothing else.
	Recover bool `json:"recover"`
	// Unstable lets Version be a test version of the game.
	Unstable bool `json:"unstable"`
	// Hardcore is for a world in which whoever dies can only watch. Minecraft reads
	// it once, when it creates the world.
	Hardcore bool `json:"hardcore"`
	// BackupsEvery is a time like "12h", and "0s" turns the automatic backups off.
	// BackupsKeep is how many of them are kept. What is not chosen stays as config.toml
	// has it, or as the defaults if there is none.
	BackupsEvery string `json:"backups_every"`
	BackupsKeep  *int   `json:"backups_keep,omitempty"`
	// Mods are installed, with their dependencies, before the first start; at most MaxSetupMods.
	Mods []ModPick `json:"mods,omitempty"`
}

// MaxSetupMods is how many mods or plugins a setup can install.
const MaxSetupMods = 50

// ModPick is a project of Modrinth that a setup installs; Version "" is the newest of its channel.
type ModPick struct {
	Project string `json:"project"`
	Version string `json:"version,omitempty"`
}

// SetupMods are the mods that a setup suggests for a loader and game, and the suggested ones
// that have no version for them, by title.
type SetupMods struct {
	Offered []SetupMod `json:"offered,omitempty"`
	Missing []string   `json:"missing,omitempty"`
}

// SetupMod is a suggested mod with the version a setup would install; Ticked if it is stable.
type SetupMod struct {
	ModHit
	Version ModVersion `json:"version"`
	Ticked  bool       `json:"ticked,omitempty"`
}

// SetupOptions is what a setup can choose from. It only reads what the services
// of the loaders publish: nothing is downloaded or written.
type SetupOptions struct {
	State   string   `json:"state"` // as Status.Setup
	Dir     string   `json:"dir"`   // of the server
	Loaders []string `json:"loaders"`
	Loader  string   `json:"loader"` // the one that Versions are of
	// Versions are the newest first, at most MaxVersions. They include test versions
	// only if they were asked for. MoreVersions says that there are older ones, which
	// SetupVersions has.
	Versions     []string `json:"versions"`
	MoreVersions bool     `json:"more_versions,omitempty"`
	// VersionsError says why there are no Versions. It can be asked again.
	VersionsError []i18n.Message `json:"versions_error,omitempty"`
	MemoryTotal   uint64         `json:"memory_total"`    // bytes, or what a cgroup limits it to; 0 if not known
	MemoryDefault string         `json:"memory_default"`  // what Minecraft gets without a choice, like 6G
	Found         *Found         `json:"found,omitempty"` // the server that is there, with State SetupRecover
	// Entries are the names of what there is in the folder, sorted and at most
	// MaxEntries, with State SetupForeign. EntryCount is how many there are.
	Entries    []string `json:"entries,omitempty"`
	EntryCount int      `json:"entry_count,omitempty"`
}

// SetupVersions are all the game versions of a loader, newest first, as SetupOptions
// has the first of them.
type SetupVersions struct {
	Loader   string   `json:"loader"`
	Versions []string `json:"versions"`
}

// MaxEntries is how many names SetupOptions.Entries has, at most.
const MaxEntries = 6

// MaxVersions is how many game versions SetupOptions has, at most.
const MaxVersions = 10

// Found is a server of mcsctl that is already there.
type Found struct {
	Loader      string `json:"loader"`
	GameVersion string `json:"game_version"`
	World       string `json:"world"` // its level-name
}

// SetupPlan is what a setup of a version would install, and whether the machine
// has the Java that it needs.
type SetupPlan struct {
	Loader    string `json:"loader"`
	Version   string `json:"version"`
	Build     string `json:"build"` // of the loader: a Fabric loader version or a Paper build; empty for Vanilla
	Unstable  bool   `json:"unstable"`
	JavaMajor int    `json:"java_major"`
	JavaFound bool   `json:"java_found"`
	// JavaHint is the command that installs that Java, when it is missing.
	JavaHint string `json:"java_hint,omitempty"`
}

// Progress is one line of the answer to a setup or a backup, each with one message. The
// last one has Done, and it went well if none had an Error.
type Progress struct {
	Step    i18n.Message `json:"step,omitzero"`
	Warning i18n.Message `json:"warning,omitzero"`
	Error   i18n.Message `json:"error,omitzero"`
	Done    bool         `json:"done,omitempty"`
	Free    *FreeOffer   `json:"free,omitempty"` // on the last error line, as Error.Free
}

type BackupRequest struct {
	ID   string `json:"id,omitempty"`   // for Cancel, as StopOptions.ID
	Temp bool   `json:"temp,omitempty"` // automatic, so retention may remove it
	Now  bool   `json:"now,omitempty"`  // as StopOptions.Now
	Name string `json:"name,omitempty"` // as backup.CleanName takes it
}

// Updates is what the last look for updates found, and how they are applied.
type Updates struct {
	Found    *state.Found   `json:"found,omitempty"`
	Checked  time.Time      `json:"checked,omitzero"`
	Next     time.Time      `json:"next,omitzero"`
	AutoMods bool           `json:"auto_mods"`
	Window   string         `json:"window"`
	Problem  []i18n.Message `json:"problem,omitempty"` // the last look failed
	Held     []i18n.Message `json:"held,omitempty"`    // why the automatic apply waits
}

// ChangePlan is what an update or a change of the game version would do, checked
// before anything is stopped. Nothing is downloaded to learn it.
type ChangePlan struct {
	ID         string            `json:"id,omitempty"` // of what the plan says, for the request
	Kind       string            `json:"kind"`         // "update" or "upgrade"
	From       string            `json:"from"`         // game versions; equal when it stays
	To         string            `json:"to"`
	Loader     string            `json:"loader"`
	LoaderFrom string            `json:"loader_from,omitempty"`
	LoaderTo   string            `json:"loader_to,omitempty"`
	Mods       []state.ModUpdate `json:"mods,omitempty"`
	Off        []state.Jar       `json:"off,omitempty"`       // active jars that it turns off
	Unchecked  []state.Jar       `json:"unchecked,omitempty"` // jars that stay as they are
	Conflicts  []string          `json:"conflicts,omitempty"` // installed mods that a new version says it breaks
	Cut        bool              `json:"cut,omitempty"`       // a folder had more jars than were looked at
	Down       bool              `json:"down,omitempty"`      // to an older game version, or from one not listed
	Unstable   bool              `json:"unstable,omitempty"`
	// FailedBefore is when the same game, loader and mods failed before.
	FailedBefore bool           `json:"failed_before,omitempty"`
	JavaMajor    int            `json:"java_major"`
	JavaFound    bool           `json:"java_found"`
	JavaHint     string         `json:"java_hint,omitempty"` // the command that installs that Java, when it is missing
	Confirm      string         `json:"confirm,omitempty"`   // upgrade: the version to type
	Players      *Players       `json:"players,omitempty"`
	Problems     []i18n.Message `json:"problems,omitempty"` // why it cannot begin
	Free         *FreeOffer     `json:"free,omitempty"`     // old backups whose removal makes room
	Unsaved      []SetAside     `json:"unsaved,omitempty"`  // deleted too once Minecraft runs
}

// Mods are the mods or plugins of the server. The folder is read each time; the rest is from
// the last look for updates.
type Mods struct {
	Loader    string `json:"loader"`
	Game      string `json:"game"`
	Installed []Mod  `json:"installed"`
	Cut       bool   `json:"cut,omitempty"` // the folder has more jars than are looked at
	// LastFailure is why the last changes that were put in place had to be undone; nil once
	// some stay.
	LastFailure *state.Failure `json:"last_failure,omitempty"`
	Checked     time.Time      `json:"checked,omitzero"`       // the last look for updates of these files
	SomeChecked bool           `json:"some_checked,omitempty"` // with no look, some mods were checked one by one
}

// Mod is a jar of the folder. Two of the same mod have the same name: File tells them apart.
type Mod struct {
	File    string `json:"file"`
	SHA512  string `json:"sha512,omitempty"`
	Name    string `json:"name"`
	ID      string `json:"id,omitempty"` // the one that it gives itself
	Version string `json:"version,omitempty"`
	Project string `json:"project,omitempty"` // on Modrinth
	// Own is a jar that Modrinth does not know. Without Project nor Own, it has not been asked.
	Own        bool             `json:"own,omitempty"`
	Disabled   bool             `json:"disabled,omitempty"`
	ByChange   bool             `json:"by_change,omitempty"`  // it was disabled by a change of the game, not by its owner
	Unreadable bool             `json:"unreadable,omitempty"` // what it says of itself cannot be read
	Copy       bool             `json:"copy,omitempty"`       // there is another jar of the same mod
	Root       bool             `json:"root,omitempty"`       // the file belongs to root: it was copied with sudo
	Partial    bool             `json:"partial,omitempty"`    // it could not be read whole, so it may provide more
	Games      []string         `json:"games,omitempty"`      // that its version is for, newest first, as the last look learnt
	Update     *state.ModUpdate `json:"update,omitempty"`
	Needs      []ModRef         `json:"needs,omitempty"`
	NeededBy   []ModRef         `json:"needed_by,omitempty"`
}

// ModRef names a mod of the folder. Without File no jar that can be read has it, and Name
// is the id that is asked for.
type ModRef struct {
	Name string `json:"name"`
	File string `json:"file,omitempty"`
}

// ModsPlan is what applying Changes, those asked for, would do, checked before
// anything is stopped. Nothing is downloaded to learn it.
type ModsPlan struct {
	ID        string            `json:"id,omitempty"` // of what the plan says, for the request
	Loader    string            `json:"loader"`
	Game      string            `json:"game"`
	Changes   []state.ModChange `json:"changes,omitempty"`
	Updates   []state.ModUpdate `json:"updates,omitempty"` // new versions and new dependencies
	Off       []state.Jar       `json:"off,omitempty"`     // Needs is the mod whose going turns it off; empty if it was asked for
	Enabled   []ModOn           `json:"enabled,omitempty"` // one that is in Updates too comes with its new version
	Removed   []state.Jar       `json:"removed,omitempty"`
	Waiting   []state.Jar       `json:"waiting,omitempty"`   // they stay disabled, and Needs, which they need, is enabled again
	Unchecked []state.Jar       `json:"unchecked,omitempty"` // it is not sure that they run
	Lost      []string          `json:"lost,omitempty"`      // mods whose blocks or items go from the world
	Copies    []string          `json:"copies,omitempty"`    // mods with more than one jar active
	Broken    []ModConflict     `json:"broken,omitempty"`    // mods that do not go together
	Missing   []ModConflict     `json:"missing,omitempty"`   // mods that lack another
	MayHave   []string          `json:"may_have,omitempty"`  // jars that cannot be read whole and may have what is lacked
	Stale     []StaleChange     `json:"stale,omitempty"`     // they cannot be done: they block the plan until they are left out
	Done      []state.ModChange `json:"done,omitempty"`      // they are so already
	Cut       bool              `json:"cut,omitempty"`       // as Mods.Cut
	Offline   bool              `json:"offline,omitempty"`   // Modrinth did not answer: it is made with the jars and what the last look found
	Restart   bool              `json:"restart,omitempty"`   // it moves files, with a restart (and a backup unless declined)
	Players   *Players          `json:"players,omitempty"`
	Problems  []i18n.Message    `json:"problems,omitempty"`  // why it cannot begin with a backup first
	Free      *FreeOffer        `json:"free,omitempty"`      // old backups whose removal makes room
	NoBackup  BackupPlan        `json:"no_backup"`           // the problems and the offer without that backup
	Unsaved   []SetAside        `json:"unsaved,omitempty"`   // deleted too once Minecraft runs
	Notes     []i18n.Message    `json:"notes,omitempty"`     // what to know before agreeing
	Downgrade bool              `json:"downgrade,omitempty"` // an update goes to a lower version
}

// ModCheck is what Modrinth says now of one jar: a newer version, as the look for updates
// finds them, or Why there is none.
type ModCheck struct {
	File   string            `json:"file"`
	Name   string            `json:"name"`
	Update *state.ModUpdate  `json:"update,omitempty"`
	With   []state.ModUpdate `json:"with,omitempty"`  // what the update needs too: newer versions of other installed mods, and new ones
	Why    string            `json:"why,omitempty"`   // a mods.Reason; empty if it has the newest version
	Needs  string            `json:"needs,omitempty"` // the mod that Why is about
	// What the plan of the update says, as when it is asked for.
	Broken  []ModConflict `json:"broken,omitempty"`
	Missing []ModConflict `json:"missing,omitempty"`
	Off     []state.Jar   `json:"off,omitempty"`
}

// ModQuery is a search of mods (Text) or the card of one (Name); Loader and Game empty are
// those of the server installed.
type ModQuery struct {
	Text, Name, Loader, Game string
	Offset                   int
}

// ModHit is a project of Modrinth that a search found, its texts clean and short.
type ModHit struct {
	Project     string `json:"project"`
	Slug        string `json:"slug,omitempty"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Author      string `json:"author,omitempty"`
	Downloads   int64  `json:"downloads,omitempty"`
}

// ModResults are a page of hits, the total of the search and the offset the page is from.
type ModResults struct {
	Hits   []ModHit `json:"hits,omitempty"`
	Total  int      `json:"total"`
	Offset int      `json:"offset"`
}

// ModVersion is a release or beta version of a mod; Needs are the titles of the projects it
// requires that are not installed.
type ModVersion struct {
	ID        string    `json:"id"`
	Number    string    `json:"number"`
	Beta      bool      `json:"beta,omitempty"`
	Published time.Time `json:"published"`
	Needs     []string  `json:"needs,omitempty"`
	Installed bool      `json:"installed,omitempty"`
}

// ModCard is a mod with its versions, newest first. File is its installed jar. Own is a jar
// that Modrinth does not know, and Declared the games it says it is for. A name that is no
// project has an empty Project and Similar projects.
type ModCard struct {
	ModHit
	Versions []ModVersion `json:"versions,omitempty"`
	File     string       `json:"file,omitempty"`
	Own      bool         `json:"own,omitempty"`
	Declared string       `json:"declared,omitempty"`
	Similar  []ModHit     `json:"similar,omitempty"`
}

// ModUpload is a jar sent to the service, kept a while to be added. Project and Version are
// its version on Modrinth, to add it from there; else it is Own, and Offline if Modrinth could
// not be asked. OtherGame is the range of games it declares when the server's is not in it.
type ModUpload struct {
	File      string `json:"file"`
	SHA512    string `json:"sha512"`
	Name      string `json:"name"`
	Project   string `json:"project,omitempty"`
	Version   string `json:"version,omitempty"`
	Own       bool   `json:"own,omitempty"`
	Offline   bool   `json:"offline,omitempty"`
	OtherGame string `json:"other_game,omitempty"`
}

// ModOn is a jar that a plan enables; NeededBy is empty if it was asked for.
type ModOn struct {
	File     string `json:"file"`
	Name     string `json:"name"`
	NeededBy string `json:"needed_by,omitempty"`
}

// ModConflict is a mod that cannot be with another, or without it; Certain only if it can be told.
type ModConflict struct {
	Name    string `json:"name"`
	With    string `json:"with"`
	Certain bool   `json:"certain,omitempty"`
}

// StaleChange is a change asked for that cannot be done, for Why, a mods.Reason.
type StaleChange struct {
	state.ModChange
	Why   string `json:"why"`
	Needs string `json:"needs,omitempty"`
}

// UpdatesBrief is what the status says of the updates found.
type UpdatesBrief struct {
	Mods    int       `json:"mods,omitempty"`
	Loader  string    `json:"loader,omitempty"`
	Hotfix  string    `json:"hotfix,omitempty"`
	Checked time.Time `json:"checked,omitzero"`
	Failed  bool      `json:"failed,omitempty"` // the last look failed
}

type BackupBrief struct {
	ID   string      `json:"id"`
	At   time.Time   `json:"at"`
	Kind backup.Kind `json:"kind"`
	Size int64       `json:"size"` // of the archive
}

type BackupList struct {
	Dir     string         `json:"dir"`
	Page    backup.Page    `json:"page"`
	Every   time.Duration  `json:"every"` // 0 is off
	Keep    int            `json:"keep"`
	Next    time.Time      `json:"next,omitzero"`
	Problem []i18n.Message `json:"problem,omitempty"` // why a backup cannot be made now
	Free    *FreeOffer     `json:"free,omitempty"`    // first page only: room for the automatic backup that had none
}

// BackupPlan says whether a backup could be made now. Nothing is made to learn it.
type BackupPlan struct {
	Problems []i18n.Message `json:"problems,omitempty"`
	Free     *FreeOffer     `json:"free,omitempty"` // old backups whose removal makes room for it
}

// RestorePlan is what restoring a backup would do, checked before anything is stopped.
type RestorePlan struct {
	Backup  backup.Info `json:"backup"`
	Current *Found      `json:"current,omitempty"` // the server there is now; nil if none
	// Confirm is what has to be typed: the game version of the backup, when it or its
	// loader is not the one there is now. Empty when a yes is enough.
	Confirm  string         `json:"confirm,omitempty"`
	Players  *Players       `json:"players,omitempty"`
	Problems []i18n.Message `json:"problems,omitempty"` // why it cannot begin with a backup first: space, a broken archive
	Free     *FreeOffer     `json:"free,omitempty"`     // old backups whose removal makes room; protect Backup.ID
	// NoBackup has the problems and the offer of the same restore with
	// RestoreRequest.NoBackup; nil if there is no server to back up.
	NoBackup *BackupPlan `json:"no_backup,omitempty"`
	Unsaved  []SetAside  `json:"unsaved,omitempty"` // deleted too once the restored server runs
}

// SetAside is a server that a restore replaced, kept until Minecraft runs. No backup that
// can be read has it, nor does one made now.
type SetAside struct {
	Dir string    `json:"dir"`
	At  time.Time `json:"at,omitzero"` // of that restore
}

// Of returns the problems and the offer of the restore, with or without the backup first.
func (p RestorePlan) Of(backupFirst bool) BackupPlan {
	if !backupFirst && p.NoBackup != nil {
		return *p.NoBackup
	}
	return BackupPlan{Problems: p.Problems, Free: p.Free}
}

type RestoreRequest struct {
	ID      string `json:"id,omitempty"` // of the operation, as StopOptions.ID
	Backup  string `json:"backup"`
	Confirm string `json:"confirm,omitempty"` // RestorePlan.Confirm, when it has one
	Now     bool   `json:"now,omitempty"`     // as StopOptions.Now
	// NoBackup makes no backup of the server there is now. A client that says nothing, as
	// those of before, gets one.
	NoBackup bool `json:"no_backup,omitempty"`
}

// ApplyRequest applies the updates found of the mods and the loader. Game and DisableMissing
// are what older clients send to change the game too, which is refused.
type ApplyRequest struct {
	ID             string `json:"id,omitempty"` // of the operation, as StopOptions.ID
	Game           string `json:"game,omitempty"`
	DisableMissing bool   `json:"disable_missing,omitempty"`
	Now            bool   `json:"now,omitempty"` // as StopOptions.Now
	// Plan is ChangePlan.ID of the one agreed to: if it would be another by now, nothing is
	// done and the answer is ErrPlanChanged. Empty agrees to any, as older clients do.
	Plan string `json:"plan,omitempty"`
}

// ModsPlanRequest asks what applying Changes would do. Each is an action on the jar that
// Mods shows with File and SHA512; the service says Name and Project.
type ModsPlanRequest struct {
	Changes []state.ModChange `json:"changes"`
}

// ApplyModsRequest applies Changes.
type ApplyModsRequest struct {
	ID      string            `json:"id,omitempty"` // of the operation, as StopOptions.ID
	Plan    string            `json:"plan"`         // ModsPlan.ID of the one agreed to, as ApplyRequest.Plan but never empty
	Changes []state.ModChange `json:"changes,omitempty"`
	Now     bool              `json:"now,omitempty"` // as StopOptions.Now
	// Backup is whether a backup is made first; nil is a backup.
	Backup *bool `json:"backup,omitempty"`
}

// UpgradeRequest changes the game to Version, which Confirm must repeat as typed.
type UpgradeRequest struct {
	ID       string `json:"id,omitempty"`       // of the operation, as StopOptions.ID
	Version  string `json:"version"`            // the game version to change to
	Confirm  string `json:"confirm"`            // Version, typed again
	Unstable bool   `json:"unstable,omitempty"` // test versions may be installed
	Now      bool   `json:"now,omitempty"`      // as StopOptions.Now
	Plan     string `json:"plan,omitempty"`     // as ApplyRequest.Plan
}

// DeletePlan is what deleting the server would do. It has no word to type: requests carry
// no language, so each client shows its own (delete.word), and the service takes either.
type DeletePlan struct {
	Dir      string         `json:"dir"`
	Backups  string         `json:"backups"` // where its backup goes
	Players  *Players       `json:"players,omitempty"`
	Problems []i18n.Message `json:"problems,omitempty"` // why it cannot begin: the backup cannot be made
	Free     *FreeOffer     `json:"free,omitempty"`     // old backups whose removal makes room for it
	Unsaved  []SetAside     `json:"unsaved,omitempty"`  // deleted too
}

var deleteWords = []string{"confirm", "confirmar"}

// DeleteWord reports whether s is, exactly, a word that confirms deleting the server.
func DeleteWord(s string) bool { return slices.Contains(deleteWords, s) }

type DeleteRequest struct {
	ID      string `json:"id,omitempty"` // of the operation, as StopOptions.ID
	Confirm string `json:"confirm"`      // a DeleteWord
	Now     bool   `json:"now,omitempty"`
}

// FreeOffer is the old temporary backups whose removal makes room (D13), oldest first.
type FreeOffer struct {
	IDs   []string `json:"ids"`
	Bytes uint64   `json:"bytes"`
	// Names are those of the ones that have a name, by ID.
	Names map[string]string `json:"names,omitempty"`
}

var ErrFreeChanged error = Fail(http.StatusConflict, "backup.free_changed")

// Missing is how much more room m says is needed, if it says a lack of room as the service
// does: where, how much it needs free, how much there is, and the reserve.
func Missing(m i18n.Message) (int64, bool) {
	if !strings.Contains(m.Key, ".no_space") || len(m.Args) != 4 {
		return 0, false
	}
	need, ok := i18n.SizeOf(m.Args[1])
	have, ok2 := i18n.SizeOf(m.Args[2])
	return need - have, ok && ok2 && need > have
}

// ErrPlanChanged is when a change would not do what the plan that was agreed to said.
var ErrPlanChanged error = Fail(http.StatusConflict, "update.plan_changed")

// Error is a failure described by one or more translatable messages.
type Error struct {
	Code int // the HTTP status
	Msgs []i18n.Message
	// Keys, when there are, are the settings that each of Msgs is about, in the same
	// order: the values of SettingsChanges that are not valid.
	Keys []string
	Free *FreeOffer // with backup.no_space
}

// Fail returns an Error with one message.
func Fail(code int, key string, args ...string) *Error {
	return &Error{Code: code, Msgs: []i18n.Message{{Key: key, Args: args}}}
}

func (e *Error) Error() string { return Text(i18n.New("en"), e) }

// What can go wrong without an answer from the service.
var (
	ErrNoDaemon    error = Fail(0, "api.no_daemon")
	ErrPermission  error = Fail(0, "api.permission")
	ErrProtocol    error = Fail(0, "api.protocol")
	ErrInterrupted error = Fail(0, "api.interrupted")
)

// Why an operation cannot be cancelled.
var (
	ErrOtherOperation error = Fail(http.StatusConflict, "daemon.cancel_other") // it has ended, or has not begun
	ErrTooLate        error = Fail(http.StatusConflict, "daemon.cancel_late")  // Minecraft is stopping, or nothing would be undone
)

// ErrAlreadyStopped is the answer to a stop when Minecraft was not running. It is not a
// failure: it stays stopped.
var ErrAlreadyStopped error = Fail(http.StatusConflict, "daemon.already_stopped")

// EndsAround says that an operation should end at until, in this machine's clock, and
// in how many minutes from now.
func EndsAround(until, now time.Time) i18n.Message {
	in := i18n.Message{Key: "game.minute"}
	if n := (until.Sub(now) + time.Minute - 1) / time.Minute; n > 1 {
		in = i18n.Message{Key: "game.minutes", Args: []string{strconv.FormatInt(int64(n), 10)}}
	}
	return i18n.Message{Key: "daemon.busy_until", Args: []string{until.Local().Format("15:04 MST"), i18n.Embed(in)}}
}

// First returns the first message of err, or none if it has no messages.
func First(err error) i18n.Message {
	if msgs := Messages(err); len(msgs) > 0 {
		return msgs[0]
	}
	return i18n.Message{}
}

// Messages returns everything that err says: all the parts if it is a join, and
// the text as it is where there is no translation.
func Messages(err error) []i18n.Message {
	switch e := err.(type) {
	case nil:
		return nil
	case *Error:
		return e.Msgs
	case interface{ Message() i18n.Message }:
		return []i18n.Message{e.Message()}
	case interface{ Unwrap() []error }:
		var all []i18n.Message
		for _, part := range e.Unwrap() {
			all = append(all, Messages(part)...)
		}
		return all
	}
	if translatable(err) {
		return Messages(errors.Unwrap(err))
	}
	return []i18n.Message{systemMessage(err)}
}

// systemMessage is err without a translation, said with the words of the person where
// it is an error of the system: what the system says never reaches them as it is.
func systemMessage(err error) i18n.Message {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return i18n.Message{Key: "error.path", Args: []string{pe.Path, i18n.Reason(err)}}
	}
	if reason := i18n.Reason(err); i18n.IsReason(reason) {
		return i18n.Message{Key: "error.other", Args: []string{reason}}
	}
	return i18n.Message{Key: "error.other", Args: []string{err.Error()}}
}

// translatable reports whether there is a translation somewhere in err.
func translatable(err error) bool {
	var many *Error
	var one interface{ Message() i18n.Message }
	return errors.As(err, &many) || errors.As(err, &one)
}

// Text is everything that err says, in the language of p.
func Text(p *i18n.Printer, err error) string {
	var parts []string
	for _, m := range Messages(err) {
		parts = append(parts, p.M(m))
	}
	return strings.Join(parts, "; ")
}
