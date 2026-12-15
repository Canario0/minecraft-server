package daemon

import (
	"maps"
	"os"
	"path/filepath"
	"slices"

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

// What the history says of a setting that was changed from the game. There is no
// account to say who did it.
const actionGame = "setting_game"

// nextValue is the value of a setting of server.properties at the next start.
func nextValue(st state.State, props map[string]string, it catalog.Item) string {
	if r, ok := st.Requested[it.Key]; ok {
		return r.Value
	}
	return propertyValue(props, it)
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
	modified := d.o.now()
	if info, err := os.Stat(filepath.Join(d.p.ServerDir, "server.properties")); err == nil {
		modified = info.ModTime()
	}
	game := map[string]string{}
	var dropped []string
	var events []state.Event
	for _, it := range catalog.Catalog {
		held, known := st.Launched.Holds(it.Key)
		if it.File != catalog.Properties || !known {
			continue
		}
		value := propertyValue(props, it)
		asked, requested := st.Requested[it.Key]
		// What Minecraft holds is in the file also when it has just written over a
		// change of mcsctl: that one stays requested.
		if value == held || requested && value == asked.Value {
			continue
		}
		game[it.Key] = value
		e := state.Event{At: modified, Action: actionGame, Detail: it.Key + "=" + value}
		switch {
		case requested && asked.At.After(modified):
			e.Detail += "; kept: " + asked.Value + " by " + asked.User
		case requested:
			e.Detail += "; dropped: " + asked.Value + " by " + asked.User
			dropped = append(dropped, it.Key)
		}
		events = append(events, e)
	}
	if len(game) == 0 {
		return props, rev, nil
	}
	for _, e := range events {
		d.log.Printf("changed from the game: %s", e.Detail)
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
		d.log.Printf("cannot save what was changed from the game: %v", err)
	}
	return props, rev, nil
}

// request keeps changes that a person has saved, so that they are not lost if
// Minecraft writes over them. It returns, by key, what the history adds to each:
// the value from the game that it takes the place of, if there was one.
// d.settings.edit must be held.
func (d *daemon) request(user string, values map[string]string) map[string]string {
	notes := map[string]string{}
	st := d.state.Get()
	if st.Launched == nil {
		return notes // the next launch reads the file as it is
	}
	for k, v := range values {
		if g, ok := st.Launched.Game[k]; ok && g != v {
			notes[k] = "; dropped: " + g + " from the game"
		}
	}
	now := d.o.now()
	err := d.state.Update(func(s *state.State) {
		if s.Requested == nil {
			s.Requested = map[string]state.Requested{}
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

// requestChanges is request for the settings of the Catalog that a new content of
// server.properties changes, against the values for the next start before it.
func (d *daemon) requestChanges(user string, before map[string]string, content []byte) {
	after, err := instance.ParseProperties(content)
	if err != nil {
		return
	}
	st := d.state.Get()
	changed := map[string]string{}
	for _, it := range catalog.Catalog {
		if it.File != catalog.Properties {
			continue
		}
		if v := propertyValue(after, it); v != nextValue(st, before, it) {
			changed[it.Key] = v
		}
	}
	if len(changed) > 0 {
		d.request(user, changed)
	}
}

// launchWith applies again, before a launch, the changes that Minecraft wrote over,
// and keeps what Java is about to be launched with.
func (d *daemon) launchWith(memory string) {
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	if _, _, err := d.observe(); err != nil {
		d.log.Printf("cannot read server.properties before the launch: %v", err)
	}
	requested := d.state.Get().Requested
	for _, k := range slices.Sorted(maps.Keys(requested)) {
		props, rev, err := instance.Properties(d.p.ServerDir)
		if err != nil {
			d.log.Printf("cannot apply %s=%s again: %v", k, requested[k].Value, err)
			break
		}
		it, ok := catalog.Find(k)
		if !ok || propertyValue(props, it) == requested[k].Value {
			continue
		}
		if err := instance.SetProperty(d.p.ServerDir, rev, k, requested[k].Value); err != nil {
			d.log.Printf("cannot apply %s=%s again: %v", k, requested[k].Value, err)
			continue
		}
		d.log.Printf("applied again what Minecraft had written over: %s=%s", k, requested[k].Value)
	}
	l := &state.Launched{Memory: memory}
	if props, _, err := instance.Properties(d.p.ServerDir); err == nil {
		l.Properties = map[string]string{}
		for _, it := range catalog.Catalog {
			if it.File == catalog.Properties {
				l.Properties[it.Key] = propertyValue(props, it)
			}
		}
	}
	err := d.state.Update(func(s *state.State) { s.Launched, s.Requested = l, nil })
	if err != nil {
		d.log.Printf("cannot save what Minecraft is launched with: %v", err)
	}
}
