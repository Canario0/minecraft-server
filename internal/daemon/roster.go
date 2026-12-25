// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"errors"
	"math"
	"path/filepath"
	"strconv"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/roster"
)

const (
	maxKnown     = 50 // players that are in no list
	maxBanReason = api.MaxReason
)

// Players reads Minecraft's own files each time.
func (d *daemon) Players() (api.PlayerList, error) {
	list, _, err := d.readPlayers()
	return list, err
}

// propertiesFile is where Minecraft has its settings.
const propertiesFile = "server.properties"

// readPlayers is Players, with what it read. The file of the settings may be in its failed.
func (d *daemon) readPlayers() (api.PlayerList, lists, error) {
	_, loader, err := d.installed()
	if err != nil {
		return api.PlayerList{}, lists{}, err
	}
	inUse, err := d.propertiesInUse()
	out := api.PlayerList{
		Whitelist: inUse("white-list") == "true",
		Enforced:  inUse("enforce-whitelist") == "true",
		Offline:   inUse("online-mode") == "false",
		OpLevel:   opLevel(inUse("op-permission-level")),
		Notice:    loader.AddonsDir() != "",
		Problems:  api.Messages(err),
	}

	dir := d.p.ServerDir
	l := d.lists()
	found := l.people()
	now := d.sup.Snapshot()
	out.OnlineKnown = now.PID == 0
	if playing := d.playersNow(runOf(now)); playing != nil && playing.Names != nil {
		out.OnlineKnown = true
		for _, name := range playing.Names {
			who := roster.Entry{Name: name}
			if e := offlineEntry(name); out.Offline && l.names[e.UUID] != "" { // it says which, if others have it in other capitals
				who = e
			}
			found.of(who).Online = true
		}
	}
	for _, e := range l.whitelist {
		found.of(e).Listed = true
	}
	for _, op := range l.ops {
		p := found.of(op.Entry)
		p.Level = max(p.Level, op.Level)
	}
	for _, b := range l.bans {
		p := found.of(b.Entry)
		p.Banned, p.BanReason = true, banReason(b.Reason)
	}
	files := []string{roster.WhitelistFile, roster.OpsFile, roster.BansFile}
	if !out.Whitelist {
		files = append(files, roster.KnownFile)
		known, _ := roster.Known(dir)
		most := len(found.rows) + maxKnown
		for _, e := range known {
			if len(found.rows) == most {
				break
			}
			if !found.has(e) {
				found.of(e)
			}
		}
	}
	for _, file := range files {
		if err := l.failed[file]; err != nil {
			out.Problems = append(out.Problems, unreadableList(filepath.Join(dir, file), err))
		}
	}
	if err != nil {
		l.failed[propertiesFile] = err
	}
	out.Players = found.sorted()
	return out, l, nil
}

// propertiesInUse returns what gives the value of a setting of server.properties: the
// one that the running Minecraft holds, if it is known, or else the one in the file.
// It does so also with an error, which is that the file cannot be read.
func (d *daemon) propertiesInUse() (func(key string) string, error) {
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	props, _, err := d.observe()
	launched := d.state.Get().Launched
	if d.sup.Snapshot().PID == 0 {
		launched = nil
	}
	return func(key string) string {
		if launched != nil {
			if held, known := launched.Holds(key); known {
				return held
			}
		}
		return valueOf(props, key)
	}, err
}

// opLevel is the level that /op gives with that op-permission-level.
func opLevel(value string) int {
	if level, err := strconv.Atoi(value); err == nil && level >= 0 && level <= 4 {
		return level
	}
	return 4
}

// unreadableList says that the list in path could not be read, without repeating the path.
func unreadableList(path string, err error) i18n.Message {
	return i18n.Message{Key: "players.unreadable", Args: []string{path, i18n.Reason(cmp.Or(errors.Unwrap(err), err))}}
}

// banReason is the reason of a ban, which anybody may have written, ready to be shown.
func banReason(s string) string {
	reason := []rune(mods.Clean(s, math.MaxInt))
	if len(reason) > maxBanReason {
		return string(reason[:maxBanReason-1]) + "…"
	}
	return string(reason)
}
