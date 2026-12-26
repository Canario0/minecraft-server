// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	catalog "github.com/Canario0/minecraft-server/internal/settings"
	"github.com/Canario0/minecraft-server/internal/state"
)

// While Minecraft runs it holds the values of server.properties that it was
// launched with, and the commands of the game that change one of them (/whitelist on,
// for example) make it write the whole file again with what it holds. That undoes
// what mcsctl has saved since, and it is also a change that a person has made.
// So mcsctl keeps the changes that it saves (State.Requested) and what was changed
// from the game (Launched.Game), takes both into account, and applies its own again
// before the next launch. When both have changed the same setting, the later wins.

// History actions for a setting changed outside mcsctl, and for one that could not be reapplied.
const (
	actionGame   = "setting_game"
	actionFailed = "setting_failed"
)

// tracked are the settings of server.properties whose changes are followed: those
// of the Catalog, and those that changing one of them changes too.
var tracked = func() []string {
	var keys []string
	for _, it := range catalog.Catalog {
		if it.File == catalog.Properties {
			keys = append(keys, it.Key)
		}
	}
	return append(keys, slices.Sorted(maps.Keys(instance.CompanionDefaults))...)
}()

// valueOf is the value that Minecraft takes for a tracked setting.
func valueOf(props map[string]string, key string) string {
	if v, ok := props[key]; ok {
		return v
	}
	if it, ok := catalog.Find(key); ok {
		return it.Default
	}
	return instance.CompanionDefaults[key]
}

// nextOf is the value of a tracked setting at the next start.
func nextOf(st state.State, props map[string]string, key string) string {
	if r, ok := st.Requested[key]; ok {
		return r.Value
	}
	return valueOf(props, key)
}

// observe reads server.properties, and takes into account what has been changed in
// it from the game since Minecraft was launched. d.settings.edit must be held.
func (d *daemon) observe() (map[string]string, instance.Revision, error) {
	props, rev, err := instance.Properties(d.p.ServerDir)
	if err != nil {
		return nil, "", err
	}
	st := d.state.Get()
	if st.Launched == nil || st.Launched.Properties == nil {
		return props, rev, nil
	}
	keys := tracked
	if d.whitelistAside() {
		keys = slices.DeleteFunc(slices.Clone(tracked), func(k string) bool { return k == whiteList })
	}
	modified := d.o.now()
	if info, err := os.Stat(filepath.Join(d.p.ServerDir, "server.properties")); err == nil {
		modified = info.ModTime()
	}
	// A change of mcsctl back at the value that Minecraft holds means that Minecraft
	// has written the file. Then every value in it is one that it holds, also one
	// that is what mcsctl asked for: /whitelist on after mcsctl turned it on.
	rewritten := false
	for _, k := range keys {
		held, known := st.Launched.Holds(k)
		asked, requested := st.Requested[k]
		if known && requested && asked.Failed == "" && asked.Value != held && valueOf(props, k) == held {
			rewritten = true
		}
	}
	game := map[string]string{}
	var dropped []string
	var events []state.Event
	for _, k := range keys {
		held, known := st.Launched.Holds(k)
		if !known {
			continue
		}
		value := valueOf(props, k)
		asked, requested := st.Requested[k]
		// What Minecraft holds is in the file also when it has just written over a
		// change of mcsctl: that one stays requested.
		if value == held {
			continue
		}
		if requested && value == asked.Value {
			if rewritten {
				game[k] = value // nothing to say: it is what was asked for
			}
			continue
		}
		game[k] = value
		e := state.Event{At: modified, Action: actionGame, Detail: k + "=" + value}
		switch {
		case requested && asked.At.After(modified):
			e.Detail += "; kept: " + asked.Value + " by " + asked.User
		case requested:
			e.Detail += "; dropped: " + asked.Value + " by " + asked.User
			dropped = append(dropped, k)
		}
		events = append(events, e)
	}
	if len(game) == 0 {
		return props, rev, nil
	}
	for _, e := range events {
		d.log.Printf("changed outside mcsctl: %s", e.Detail)
	}
	err = d.state.Update(func(s *state.State) {
		if s.Launched == nil {
			return
		}
		if s.Launched.Game == nil {
			s.Launched.Game = map[string]string{}
		}
		maps.Copy(s.Launched.Game, game)
		for _, k := range dropped {
			delete(s.Requested, k)
		}
		for _, e := range events {
			s.Record(e)
		}
	})
	if err != nil {
		d.log.Printf("cannot save what was changed outside mcsctl: %v", err)
	}
	return props, rev, nil
}

// whitelistAside is whether maintenance has turned the whitelist on, or that cannot be known:
// then server.properties does not have what was asked for.
func (d *daemon) whitelistAside() bool {
	m, err := d.maintenance()
	return m != nil || err != nil
}

// companions returns what mcsctl changes too when key takes value, against the
// values for the next start: what changes, and, as a note for the history, what is
// not changed because the person asked for it themselves.
func companions(st state.State, props map[string]string, key, value string) (map[string]string, string) {
	changes := map[string]string{}
	note := ""
	for _, k := range slices.Sorted(maps.Keys(instance.Companions(key, value))) {
		v, next := instance.Companions(key, value)[k], nextOf(st, props, k)
		switch r, ok := st.Requested[k]; {
		case v == next:
		case ok && !r.Auto:
			note += "; " + k + "=" + next + " kept, as asked by " + r.User
		default:
			changes[k] = v
			note += "; " + k + "=" + v
		}
	}
	return changes, note
}

// request keeps changes that a person has saved, so that they are not lost if
// Minecraft writes over them; those in auto are made by mcsctl with them. It
// returns, by key, what the history adds to each: the value from the game that it
// takes the place of, if there was one. d.settings.edit must be held.
func (d *daemon) request(user string, values, auto map[string]string) map[string]string {
	notes := map[string]string{}
	st := d.state.Get()
	if st.Launched == nil {
		return notes // the next launch reads the file as it is
	}
	for k, v := range values {
		if g, ok := st.Launched.Game[k]; ok && g != v {
			notes[k] = "; dropped: " + g + " changed outside mcsctl"
		}
	}
	now := d.o.now()
	err := d.state.Update(func(s *state.State) {
		if s.Requested == nil {
			s.Requested = map[string]state.Requested{}
		}
		for k, v := range auto {
			s.Requested[k] = state.Requested{Value: v, User: user, At: now, Auto: true}
		}
		for k, v := range values {
			s.Requested[k] = state.Requested{Value: v, User: user, At: now}
		}
	})
	if err != nil {
		d.log.Printf("cannot save the change, which Minecraft could write over: %v", err)
	}
	return notes
}

// requestChanges is request for the tracked settings that a new content of
// server.properties changes, against the values for the next start before it. The
// file is taken as it is written: nothing is turned on with them.
func (d *daemon) requestChanges(user string, before map[string]string, content []byte) {
	after, err := instance.ParseProperties(content)
	if err != nil {
		return
	}
	st := d.state.Get()
	changed := map[string]string{}
	for _, k := range tracked {
		if v := valueOf(after, k); v != nextOf(st, before, k) {
			changed[k] = v
		}
	}
	if len(changed) > 0 {
		d.request(user, changed, nil)
	}
}

// launchWith applies again, before a launch, the changes that Minecraft wrote over,
// and keeps what Java is about to be launched with. One that cannot be applied
// stays requested, with why, and is said in the history, in the status and in the
// settings; it is tried again before the next launch.
func (d *daemon) launchWith(memory string) {
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	d.finishMaintenance()
	if _, _, err := d.observe(); err != nil {
		d.log.Printf("cannot read server.properties before the launch: %v", err)
	}
	d.whitelistAtLaunch()
	requested := d.state.Get().Requested
	failed := map[string]state.Requested{}
	for _, k := range slices.Sorted(maps.Keys(requested)) {
		r := requested[k]
		props, rev, err := instance.Properties(d.p.ServerDir)
		if err == nil && valueOf(props, k) == r.Value {
			continue
		}
		if err == nil {
			err = d.setProperty(rev, map[string]string{k: r.Value}) // what it turned on is requested too
		}
		if err != nil {
			r.Failed = i18n.Embed(api.Messages(err)...) // said later, in the words of whoever asks
			failed[k] = r
			d.log.Printf("cannot apply %s=%s again: %s", k, r.Value, english(err))
			continue
		}
		d.log.Printf("applied again what Minecraft had written over: %s=%s", k, r.Value)
	}
	l := &state.Launched{Memory: memory}
	if props, _, err := instance.Properties(d.p.ServerDir); err == nil {
		l.Properties = map[string]string{}
		for _, k := range tracked {
			l.Properties[k] = valueOf(props, k)
		}
	}
	active := d.active()
	err := d.state.Update(func(s *state.State) {
		s.Launched, s.Requested = l, nil
		noteActive(s, active)
		if len(failed) > 0 {
			s.Requested = failed
		}
		for _, k := range slices.Sorted(maps.Keys(failed)) {
			// The same failure at each start of a crash loop is said once, with how
			// many times, also with the starts and stops and the other keys that
			// fail in between, but not past a change of anything else.
			s.Repeat(state.Event{At: d.o.now(), User: failed[k].User, Action: actionFailed, Detail: k + "=" + failed[k].Value + ": " + failed[k].Failed}, overFailure(k))
		}
	})
	if err != nil {
		d.log.Printf("cannot save what Minecraft is launched with: %v", err)
	}
}

// setProperty changes server.properties, if it is still the one of base.
func (d *daemon) setProperty(base instance.Revision, changes map[string]string) error {
	if d.o.setProperty != nil {
		return d.o.setProperty(d.p.ServerDir, base, changes)
	}
	return instance.SetProperties(d.p.ServerDir, base, changes)
}

// overFailure says which events a failure to apply key passes over to meet the same
// failure from before: the starts and stops of the server, and the failures of other
// keys.
func overFailure(key string) func(state.Event) bool {
	return func(e state.Event) bool {
		switch e.Action {
		case opStart, opStop, opRestart, "kill":
			return true
		case actionFailed:
			return !strings.HasPrefix(e.Detail, key+"=")
		}
		return false
	}
}

// notApplied says that a change could not be applied before the last launch.
func notApplied(key string, r state.Requested) i18n.Message {
	return i18n.Message{Key: "settings.not_applied", Args: []string{key, r.Value, r.Failed}}
}
