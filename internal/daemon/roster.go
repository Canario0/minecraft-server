// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"errors"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/roster"
)

const (
	maxKnown     = 50  // players that are in no list
	maxBanReason = 100 // characters
)

// Players reads Minecraft's own files each time.
func (d *daemon) Players() (api.PlayerList, error) {
	list, _, err := d.readPlayers()
	return list, err
}

// readPlayers is Players, with the names of the files that could not be read.
func (d *daemon) readPlayers() (list api.PlayerList, unread []string, err error) {
	_, l, err := d.installed()
	if err != nil {
		return api.PlayerList{}, nil, err
	}
	inUse, err := d.propertiesInUse()
	out := api.PlayerList{
		Whitelist: inUse("white-list") == "true",
		Enforced:  inUse("enforce-whitelist") == "true",
		OpLevel:   opLevel(inUse("op-permission-level")),
		Notice:    l.AddonsDir() != "",
		Problems:  api.Messages(err),
	}

	dir := d.p.ServerDir
	found := people{}
	if now := d.playersNow(runOf(d.sup.Snapshot())); now != nil && now.Names != nil {
		out.OnlineKnown = true
		for _, name := range now.Names {
			found.named(name).Online = true
		}
	}
	unreadable := func(file string, err error) {
		if err != nil {
			unread = append(unread, file)
			out.Problems = append(out.Problems, unreadableList(filepath.Join(dir, file), err))
		}
	}
	listed, err := roster.Whitelist(dir)
	unreadable(roster.WhitelistFile, err)
	for _, e := range listed {
		found.named(e.Name).Listed = true
	}
	ops, err := roster.Ops(dir)
	unreadable(roster.OpsFile, err)
	for _, op := range ops {
		found.named(op.Name).Level = op.Level
	}
	bans, err := roster.Bans(dir)
	unreadable(roster.BansFile, err)
	for _, b := range bans {
		p := found.named(b.Name)
		p.Banned, p.BanReason = true, banReason(b.Reason)
	}
	if !out.Whitelist {
		known, err := roster.Known(dir)
		unreadable(roster.KnownFile, err)
		most := len(found) + maxKnown
		for _, e := range known {
			if len(found) == most {
				break
			}
			found.named(e.Name)
		}
	}
	out.Players = found.sorted()
	return out, unread, nil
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

// people are players by their name in lower case.
type people map[string]*api.Player

// named returns the player called name, adding it if it is new.
func (p people) named(name string) *api.Player {
	key := strings.ToLower(name)
	if p[key] == nil {
		p[key] = &api.Player{Name: name}
	}
	return p[key]
}

func (p people) sorted() []api.Player {
	group := func(p api.Player) int {
		switch {
		case p.Online:
			return 0
		case p.Level > 0 || p.Listed:
			return 1
		case p.Banned:
			return 2
		}
		return 3
	}
	all := make([]api.Player, 0, len(p))
	for _, player := range p {
		all = append(all, *player)
	}
	slices.SortFunc(all, func(a, b api.Player) int {
		return cmp.Or(cmp.Compare(group(a), group(b)), strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)))
	})
	return all
}
