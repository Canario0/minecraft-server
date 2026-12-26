// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"math"
	"strconv"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/roster"
)

const (
	maxKnown     = 50 // players that are in no list
	maxBanReason = api.MaxReason
	maxOddName   = 64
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
	d.addOdd(found)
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

// addOdd adds the rows of those whose name mcsctl cannot change, only to be shown.
func (d *daemon) addOdd(found *people) {
	for _, file := range []string{roster.WhitelistFile, roster.OpsFile, roster.BansFile} {
		list, err := roster.Raw(d.p.ServerDir, file)
		if err == nil && file == roster.WhitelistFile && found.closed != nil {
			list, err = found.closed.merged(list)
		}
		var odd []roster.Odd
		if err == nil {
			odd, err = roster.OddOnes(list)
		}
		if err != nil && found.failed[file] == nil {
			found.failed[file] = err
		}
		for _, o := range odd {
			if o.Expired() {
				continue
			}
			p := found.of(roster.Entry{UUID: o.UUID, Name: oddName(o.Entry)})
			switch file {
			case roster.WhitelistFile:
				p.Listed = true
			case roster.OpsFile:
				p.Level = max(p.Level, o.Level)
			default:
				p.Banned, p.BanReason = true, banReason(o.Reason)
			}
		}
	}
}

// oddName is the name of e ready to be shown, and never as one that somebody else can have.
func oddName(e roster.Entry) string {
	name := cmp.Or(mods.Clean(e.Name, maxOddName), mods.Clean(e.UUID, maxOddName))
	if instance.ValidPlayerName(name) {
		return strconv.Quote(name)
	}
	return name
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
