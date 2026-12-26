// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/complete"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/state"
)

// Backend is the service.
type Backend interface {
	Server
	Console
	Players
	Maintenance
	Settings
	Setup
	Backups
	Updates
	Mods
}

var _ Backend = (*api.Client)(nil)

// Server is what runs Minecraft.
type Server interface {
	Status(context.Context) (api.Status, error)
	StatusWithPlayers(context.Context) (api.Status, error)
	Start(context.Context) error
	Stop(context.Context, api.StopOptions) error
	Restart(context.Context, api.StopOptions) error
	Cancel(context.Context, string) error
	Kill(context.Context, api.KillOptions) (api.Killed, error)
}

// Console is the log and the commands of the game.
type Console interface {
	Command(context.Context, string) ([]string, error)
	Logs(context.Context, *logs.Cursor, int) (logs.Page, error)
	LogsMatching(context.Context, *logs.Cursor, logs.Query, int) (logs.Page, error)
	Follow(context.Context, logs.Cursor, func(logs.Line) error) error
	Completion(context.Context) (*complete.Data, error) // nil if the service has none yet
	KnownPlayers(context.Context) ([]string, error)
}

// Players are who can join, who administers and who is banned.
type Players interface {
	Players(context.Context) (api.PlayerList, error)
	PlayersPlan(context.Context, []api.PlayerChange) (api.PlayersPlan, error)
	ApplyPlayers(context.Context, api.ApplyPlayersRequest, func(api.Progress)) error // it goes on in the service if ctx ends
}

// Maintenance closes the server to all but its administrators, and opens it again.
type Maintenance interface {
	MaintenancePlan(context.Context, bool) (api.MaintenancePlan, error)
	SetMaintenance(context.Context, api.MaintenanceRequest, func(api.Progress)) error // it goes on in the service if ctx ends
}

// Settings are the server's settings and its files.
type Settings interface {
	Settings(context.Context) (api.Settings, error)
	SetSettings(context.Context, api.SettingsChanges) error
	SettingsFile(ctx context.Context, name string) (api.SettingsFile, error)
	SaveSettingsFile(context.Context, api.SettingsFile) error
}

// Setup makes a server.
type Setup interface {
	SetupOptions(ctx context.Context, loader string, unstable bool) (api.SetupOptions, error)
	SetupPlan(ctx context.Context, loader, version string, unstable bool) (api.SetupPlan, error)
	SetupVersions(ctx context.Context, loader string, unstable bool) (api.SetupVersions, error)
	SetupMods(ctx context.Context, loader, game string, unstable bool) (api.SetupMods, error)
	Setup(context.Context, api.SetupRequest, func(api.Progress)) error // it goes on in the service if ctx ends
}

// Backups are the copies of the server, and what restores or deletes it.
type Backups interface {
	Backups(context.Context, backup.Query) (api.BackupList, error)
	CreateBackup(context.Context, api.BackupRequest, func(api.Progress)) error // it goes on in the service if ctx ends
	KeepBackup(ctx context.Context, id string) (backup.Info, error)
	RenameBackup(ctx context.Context, id, name string) (backup.Info, error)
	DeleteBackup(ctx context.Context, id string) error
	FreeBackups(ctx context.Context, ids []string, protect ...string) error
	RestorePlan(ctx context.Context, id string) (api.RestorePlan, error)
	Restore(context.Context, api.RestoreRequest, func(api.Progress)) error // it goes on in the service if ctx ends
	DeletePlan(context.Context) (api.DeletePlan, error)
	DeleteServer(context.Context, api.DeleteRequest, func(api.Progress)) error // likewise
}

// Updates change the mods, the loader and the game, or the game to another version.
type Updates interface {
	Updates(context.Context) (api.Updates, error)
	CheckUpdates(context.Context) (api.Updates, error)
	UpdatePlan(ctx context.Context) (api.ChangePlan, error)
	ApplyUpdates(context.Context, api.ApplyRequest, func(api.Progress)) error // it goes on in the service if ctx ends
	UpgradePlan(ctx context.Context, version string, unstable bool) (api.ChangePlan, error)
	Upgrade(context.Context, api.UpgradeRequest, func(api.Progress)) error // likewise
}

// Mods are the mods of the server.
type Mods interface {
	Catalog
	Mods(context.Context) (api.Mods, error)
	ModsPlan(context.Context, []state.ModChange) (api.ModsPlan, error)
	ApplyMods(context.Context, api.ApplyModsRequest, func(api.Progress)) error // it goes on in the service if ctx ends
	CheckMod(ctx context.Context, file string) (api.ModCheck, error)
}

// Catalog is Modrinth: its search and the card of a project.
type Catalog interface {
	SearchMods(context.Context, api.ModQuery) (api.ModResults, error)
	ModCard(context.Context, api.ModQuery) (api.ModCard, error)
}
