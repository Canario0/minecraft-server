package daemon

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"slices"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// CheckMod asks Modrinth for a newer version of one jar with the rules of the look for
// updates, as the update of that jar alone would be planned, and saves what it finds of that
// jar only.
func (d *daemon) CheckMod(ctx context.Context, user, file string) (api.ModCheck, error) {
	m, l, err := d.moddable()
	if err != nil {
		return api.ModCheck{}, err
	}
	if !d.checkMu.TryLock() {
		return api.ModCheck{}, api.Fail(http.StatusConflict, "update.checking")
	}
	defer d.checkMu.Unlock()
	forgotten := d.forgotten.Load() // first: a change may end before the next line
	if err := d.notChanging(); err != nil {
		return api.ModCheck{}, err
	}
	jars, _, err := d.addons(l)
	if err != nil {
		return api.ModCheck{}, err
	}
	j, err := jarNamed(jars, file)
	if err != nil {
		return api.ModCheck{}, err
	}
	d.log.Printf("%s looks for an update of %s", user, logs.Sanitize(j.File))
	ins, err := d.modInputs(ctx, m, jars, []string{m.GameVersion}, m.Unstable)
	if err != nil {
		d.log.Printf("cannot look for an update of %s: %s", logs.Sanitize(j.File), logs.Sanitize(english(err)))
		return api.ModCheck{}, err
	}
	if err := d.notChanging(); err != nil { // what was found may be from before the change
		return api.ModCheck{}, err
	}
	in := ins[0]
	in.Wants = []mods.Want{{Action: mods.ActionUpdate, Project: in.Installed[j.SHA512].Project, File: j.File, SHA512: j.SHA512}}
	in.Downloaded = d.keptMods()
	known := knownMods(in)[j.SHA512]
	check := checkOf(j, known, mods.Build(in))
	stale := false
	saved := d.state.Update(func(s *state.State) {
		if stale = d.forgotten.Load() != forgotten; stale {
			return
		}
		if j.SHA512 != "" {
			s.Updates.Known = maps.Clone(s.Updates.Known)
			if s.Updates.Known == nil {
				s.Updates.Known = map[string]state.KnownMod{}
			}
			s.Updates.Known[j.SHA512] = known
		}
		s.Updates.Found = foundWith(s.Updates.Found, m.GameVersion, check)
	})
	if stale {
		return api.ModCheck{}, api.Fail(http.StatusConflict, "update.changed")
	}
	return check, d.syncedLater(saved, "what the look for an update of a mod found")
}

// checkOf is what built, the plan of the update of j alone, says of it.
func checkOf(j mods.Jar, known state.KnownMod, built mods.Plan) api.ModCheck {
	c := api.ModCheck{File: j.File, Name: cmp.Or(known.Name, j.Label())}
	for _, w := range built.Stale {
		c.Why, c.Needs = string(w.Reason), w.Needs
	}
	for _, u := range modUpdates(built) {
		if u.File == j.File {
			c.Update = &u
		} else {
			c.With = append(c.With, u)
		}
	}
	return c
}

// foundWith is found with what c says of its jar in place of what the last look said.
func foundWith(found *state.Found, game string, c api.ModCheck) *state.Found {
	out := state.Found{Game: game}
	if found != nil {
		out = *found
	}
	other := func(file string) bool { return file != c.File }
	out.Mods = slices.DeleteFunc(slices.Clone(out.Mods), func(u state.ModUpdate) bool { return !other(u.File) })
	out.Unchecked = slices.DeleteFunc(slices.Clone(out.Unchecked), func(j state.Jar) bool { return !other(j.File) })
	switch {
	case c.Update != nil:
		out.Mods = append(out.Mods, *c.Update)
	case c.Why != "" && c.Why != string(mods.NoVersion): // as the look says of a jar that stays as it is
		out.Unchecked = append(out.Unchecked, state.Jar{File: c.File, Name: c.Name, Why: c.Why, Needs: c.Needs})
	}
	return &out
}

// ModVersions says for which games one jar has a version with the loader of the server, as
// Modrinth's versions of its project say, or else as the jar says.
func (d *daemon) ModVersions(ctx context.Context, file string) (api.ModVersions, error) {
	m, l, err := d.moddable()
	if err != nil {
		return api.ModVersions{}, err
	}
	jars, _, err := d.modJars(l)
	if err != nil {
		return api.ModVersions{}, err
	}
	j, err := jarNamed(jars, file)
	if err != nil {
		return api.ModVersions{}, err
	}
	known := d.state.Get().Updates.Known
	out := api.ModVersions{File: j.File, Name: modName(known, j)}
	project, err := d.projectOf(ctx, j, known)
	if err != nil {
		return api.ModVersions{}, err
	}
	if project == "" {
		out.Own = true
		if logs.Sanitize(j.Meta.Games) == j.Meta.Games { // else it is not known
			out.Declared, out.OrLater = j.Meta.Games, j.Meta.Games != "" && m.Loader == "paper"
		}
		return out, nil
	}
	versions, err := d.o.modrinth.ProjectVersions(ctx, project, m.Loader)
	if err != nil {
		return api.ModVersions{}, err
	}
	games, err := l.Versions(ctx, channel(m.Unstable))
	if err != nil {
		return api.ModVersions{}, err
	}
	for _, s := range mods.Supports(versions, games) {
		out.Games = append(out.Games, api.GameSupport{Game: s.Game, Version: s.Number, Beta: s.Beta, Installed: s.Game == m.GameVersion})
	}
	return out, nil
}

// projectOf is the project of j on Modrinth, or "" if it has none: as the last look found,
// or else as Modrinth says now.
func (d *daemon) projectOf(ctx context.Context, j mods.Jar, known map[string]state.KnownMod) (string, error) {
	if k, looked := known[j.SHA512]; looked || j.SHA512 == "" {
		return k.Project, nil
	}
	found, err := d.o.modrinth.Identify(ctx, []string{j.SHA512})
	return found[j.SHA512].Project, err
}
