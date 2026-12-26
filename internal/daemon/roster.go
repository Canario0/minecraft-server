// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/roster"
)

const (
	maxKnown     = 50 // players that are in no list
	maxBanReason = api.MaxReason
)

// Players reads Minecraft's own files each time.
func (d *daemon) Players() (api.PlayerList, error) {
	list, l, err := d.readPlayers()
	if n := d.oddNames(l); err == nil && n > 0 {
		list.Problems = append(list.Problems, i18n.Message{Key: "players.odd_names", Args: []string{strconv.Itoa(n)}})
	}
	return list, err
}

// oddNames is how many accounts the lists have with a name that is not valid: Minecraft follows
// them, and the list of players leaves them out.
func (d *daemon) oddNames(l lists) int {
	var all []json.RawMessage
	if l.closed != nil {
		all = append(all, l.closed.Whitelist)
	}
	for _, file := range []string{roster.WhitelistFile, roster.OpsFile, roster.BansFile} {
		list, _ := roster.Raw(d.p.ServerDir, file) // if it cannot be read, that is said already
		all = append(all, list)
	}
	odd := map[string]bool{}
	for _, list := range all {
		entries, _ := roster.Entries(list)
		for _, e := range entries {
			if !instance.ValidPlayerName(e.Name) {
				odd[strings.ToLower(e.UUID)] = true
			}
		}
	}
	return len(odd)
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

	l := d.lists()
	if l.closed != nil {
		out.Whitelist, out.Maintenance = l.closed.On, true
	}
	found := l.people()
	now := d.sup.Snapshot()
	out.OnlineKnown = now.PID == 0
	if _, who := d.playingNow(runOf(now)); who != nil {
		out.OnlineKnown = true
		for _, e := range who {
			found.of(e).Online = true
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
		known, _ := roster.Known(d.p.ServerDir)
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
			out.Problems = append(out.Problems, d.unreadableList(file, err))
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

// banReason is the reason of a ban, which anybody may have written, ready to be shown.
func banReason(s string) string {
	reason := []rune(mods.Clean(s, math.MaxInt))
	if len(reason) > maxBanReason {
		return string(reason[:maxBanReason-1]) + "…"
	}
	return string(reason)
}
