// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/loader"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// modrinth is what the service asks Modrinth: the methods of mods.Client.
type modrinth interface {
	Identify(ctx context.Context, hashes []string) (map[string]mods.Version, error)
	Latest(ctx context.Context, hashes []string, loader, game string, unstable bool) (map[string]mods.Version, error)
	Projects(ctx context.Context, ids []string) (map[string]mods.Project, error)
	ProjectLatest(ctx context.Context, project, loader, game string, unstable bool) (mods.Version, bool, error)
	Needs(ctx context.Context, roots []mods.Version, have func(project string) bool, loader, game string, unstable bool) (map[string]mods.Version, error)
	Search(ctx context.Context, q mods.Query) (mods.Results, error)
	Project(ctx context.Context, name string) (mods.Hit, bool, error)
	Versions(ctx context.Context, project, loader, game string) ([]mods.Version, error)
	Download(ctx context.Context, f mods.File, path string) error
}

// Updates is what the last look found, without looking again.
func (d *daemon) Updates() (api.Updates, error) {
	if _, err := d.manifest(); err != nil {
		return api.Updates{}, err
	}
	st, settings := d.state.Get(), d.settings.current()
	saved, c := st.Updates, settings.Updates
	u := api.Updates{Found: saved.Found, Checked: saved.Checked, AutoMods: c.AutoMods, Window: c.Window}
	if saved.CheckFailed != nil {
		u.Problem = saved.CheckFailed.Reason
	}
	if saved.Held != nil && c.AutoMods {
		u.Held = saved.Held.Reason
	}
	if next, on := checkDue(d.o.now(), st, settings); on {
		u.Next = next
	}
	return u, nil
}

// CheckUpdates looks for updates now.
func (d *daemon) CheckUpdates(ctx context.Context, user string) (api.Updates, error) {
	if _, err := d.manifest(); err != nil {
		return api.Updates{}, err
	}
	d.log.Printf("%s looks for updates", user)
	if err := d.checkUpdates(ctx); err != nil {
		return api.Updates{}, err
	}
	return d.Updates()
}

// checkUpdates looks for updates, one look at a time, and saves what it finds or why
// it failed.
func (d *daemon) checkUpdates(ctx context.Context) error {
	if !d.checkMu.TryLock() {
		return api.Fail(http.StatusConflict, "update.checking")
	}
	defer d.checkMu.Unlock()
	forgotten := d.forgotten.Load() // first: a change may end before the next line
	if err := d.notChanging(); err != nil {
		return err
	}
	d.lookAfter.Store(false) // this one reads the files as they are now
	found, known, err := d.findUpdates(ctx)
	if err == nil {
		if err := d.notChanging(); err != nil { // what was found may be from before the change
			return err
		}
	} else if ctx.Err() != nil { // nobody waits for it any more
		return err
	}
	now := d.o.now().UTC() // the wall clock, never the monotonic one
	stale := false
	saved := d.state.Update(func(s *state.State) {
		if stale = d.forgotten.Load() != forgotten; stale {
			return
		}
		if err != nil {
			s.Updates.CheckFailed = &state.Failure{At: now, Reason: api.Messages(err)}
			return
		}
		s.Updates.Checked, s.Updates.Found, s.Updates.CheckFailed, s.Updates.Held = now, &found, nil, nil
		s.Updates.Known = known
	})
	if stale {
		return api.Fail(http.StatusConflict, "update.changed")
	}
	if err != nil {
		d.log.Printf("cannot look for updates: %s", logs.Sanitize(english(err)))
		return err
	}
	d.log.Printf("looked for updates: %d of mods, loader %s, game %s", len(found.Mods),
		logs.Sanitize(cmp.Or(stepTo(found.Loader), "none")), logs.Sanitize(cmp.Or(hotfixVersion(found.Hotfix), "none")))
	return d.syncedLater(saved, "what the look for updates found")
}

// notChanging fails if an operation that replaces or removes the files of the server
// is in progress.
func (d *daemon) notChanging() error {
	if op := d.ops.current(); changesFiles(op) {
		return d.busy(op)
	}
	return nil
}

// changesFiles reports whether the operation called name replaces or removes the files of
// the server.
func changesFiles(name string) bool {
	return slices.Contains([]string{opSetup, opRestore, opDelete, opUpdate, opUpgrade, opMods}, name)
}

// forgetUpdates drops, with update, what was found for files of the server that go. A
// look in progress then saves nothing.
func (d *daemon) forgetUpdates(update func(*state.State)) error {
	return d.state.Update(func(s *state.State) {
		s.Updates.Found, s.Updates.Checked, s.Updates.CheckFailed, s.Updates.Held = nil, time.Time{}, nil, nil
		d.forgotten.Add(1)
		update(s)
	})
}

// findUpdates finds the newer versions of the mods and of the loader for the game
// installed, and the hotfix of the game with the mods it would turn off, only to say it.
// known is what Modrinth says of the jars that there are.
func (d *daemon) findUpdates(ctx context.Context) (found state.Found, known map[string]state.KnownMod, err error) {
	m, l, err := d.installed()
	if err != nil {
		return found, nil, err
	}
	found.Game = m.GameVersion
	jars, cut, err := d.addons(l)
	if found.Cut = cut; err != nil {
		return found, nil, err
	}
	r, newer, err := d.o.loaders.LoaderUpdate(ctx, l, m)
	if err != nil {
		return found, nil, err
	}
	if newer {
		found.Loader = &state.Step{From: m.LoaderVersion, To: r.Build}
	}
	hotfix, err := hotfixOf(ctx, l, m)
	if err != nil {
		return found, nil, err
	}
	if hotfix != "" {
		found.Hotfix = &state.Hotfix{Version: hotfix}
	}
	if len(jars) == 0 {
		return found, known, nil
	}
	ins, err := d.modInputs(ctx, m, jars, []string{m.GameVersion}, m.Unstable, nil)
	if err != nil {
		return found, nil, err
	}
	known = knownMods(ins[0])
	now := mods.Build(ins[0])
	found.Mods, found.Unchecked = modUpdates(now), unchecked(ins[0], now.Unchecked)
	if hotfix != "" {
		// Without test versions, as the upgrade that is offered.
		if ins, err = d.modInputs(ctx, m, jars, []string{hotfix}, false, nil); err != nil {
			return found, nil, err
		}
		then := mods.Build(ins[0])
		found.Hotfix.Missing, found.Hotfix.Unchecked = offJars(then.Off), unchecked(ins[0], then.Unchecked)
	}
	return found, known, nil
}

// knownMods is what in says of each of its jars, also of those that Modrinth does not know.
func knownMods(in mods.Input) map[string]state.KnownMod {
	installed := map[string]bool{}
	for _, v := range in.Installed {
		installed[v.Project] = true
	}
	known := map[string]state.KnownMod{}
	for _, j := range in.Jars {
		if j.SHA512 == "" {
			continue
		}
		v := in.Installed[j.SHA512]
		k := state.KnownMod{Project: v.Project, Name: i18n.Clip(in.Names[v.Project], mods.MaxText), Number: i18n.Clip(v.Number, mods.MaxText), Games: mods.GamesOf(v)}
		for _, dep := range v.Deps {
			if dep.Required && installed[dep.Project] {
				k.Needs = append(k.Needs, dep.Project)
			}
		}
		known[j.SHA512] = k
	}
	return known
}

// knownInput is what a plan of jars is made of without asking Modrinth, with known, what the
// last look learnt. It has no new versions.
func knownInput(m instance.Manifest, jars []mods.Jar, known map[string]state.KnownMod) mods.Input {
	in := mods.Input{Game: m.GameVersion, Same: true, Jars: jars, Installed: map[string]mods.Version{}, Names: map[string]string{}, Plugins: m.Loader == "paper"}
	for sha, k := range known {
		if k.Project == "" {
			continue
		}
		v := mods.Version{Project: k.Project, Number: k.Number}
		for _, project := range k.Needs {
			v.Deps = append(v.Deps, mods.Dep{Project: project, Required: true})
		}
		in.Installed[sha] = v
		if k.Name != "" {
			in.Names[k.Project] = k.Name
		}
	}
	return in
}

// installed is the manifest of the server and its loader.
func (d *daemon) installed() (instance.Manifest, loader.Loader, error) {
	m, err := d.manifest()
	if err != nil {
		return m, nil, err
	}
	l, err := d.o.loaders.Get(m.Loader)
	return m, l, err
}

// addons reads the jars of the folder of mods or plugins of l, and says in the log when
// it has more than are read.
func (d *daemon) addons(l loader.Loader) (jars []mods.Jar, cut bool, err error) {
	dir := l.AddonsDir()
	if dir == "" {
		return nil, false, nil
	}
	path := filepath.Join(d.p.ServerDir, dir)
	if jars, cut, err = mods.Scan(path); err != nil {
		return nil, false, cannotUse(path, err)
	}
	if cut {
		d.log.Printf("only the first %d jars of %s are looked at", mods.MaxJars, logs.Sanitize(path))
	}
	list, active := d.state.Get().Updates.ByChange, d.active()
	if len(turnedOff(list, active)) < len(list) {
		if err := d.state.Update(func(s *state.State) { noteActive(s, active) }); err != nil {
			d.log.Printf("cannot note which mods are on again: %v", err)
		}
	}
	return jars, cut, nil
}

// hotfixOf is the hotfix of the game of m that l offers now, or "".
func hotfixOf(ctx context.Context, l loader.Loader, m instance.Manifest) (string, error) {
	offered, err := l.Versions(ctx, loader.Stable)
	if err != nil {
		return "", err
	}
	hotfix, _ := loader.Hotfix(m.GameVersion, offered)
	return hotfix, nil
}

func modUpdates(p mods.Plan) []state.ModUpdate {
	var out []state.ModUpdate
	for _, u := range p.Updates {
		out = append(out, state.ModUpdate{File: u.Jar, Project: u.Project, Name: u.Name, From: mods.Clean(u.FromNumber, mods.MaxNumber), To: mods.Clean(u.ToNumber, mods.MaxNumber),
			Dependency: u.Dependency, Reenable: u.Reenable, Disabled: u.Disabled, Older: u.Older, Added: u.Added})
	}
	return out
}

func offJars(off []mods.Off) []state.Jar {
	var out []state.Jar
	for _, o := range off {
		out = append(out, state.Jar{File: o.File, Name: o.Name, Why: string(o.Why), Needs: o.Needs})
	}
	return out
}

// modInputs asks Modrinth what plans of jars for each of games are made of, with test
// versions of mods if unstable, and with what picked, the versions chosen, need.
func (d *daemon) modInputs(ctx context.Context, m instance.Manifest, jars []mods.Jar, games []string, unstable bool, picked []mods.Version) ([]mods.Input, error) {
	c := d.o.modrinth
	var hashes []string
	for _, j := range jars {
		if j.SHA512 != "" {
			hashes = append(hashes, j.SHA512)
		}
	}
	installed, err := c.Identify(ctx, hashes)
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, v := range installed {
		have[v.Project] = true
	}
	known := maps.Clone(have) // the projects whose names are asked for
	for _, v := range picked {
		known[v.Project] = true
	}
	most := len(known) + mods.MaxDeps // past it, a project is named by its id
	byChange := d.state.Get().Updates.ByChange
	var ins []mods.Input
	for _, game := range games {
		in := mods.Input{Game: game, Same: game == m.GameVersion, Jars: jars, Installed: installed, ByChange: byChange, Plugins: m.Loader == "paper"}
		if in.Latest, err = c.Latest(ctx, hashes, m.Loader, game, unstable); err != nil {
			return nil, err
		}
		roots := slices.Concat(slices.Collect(maps.Values(in.Latest)), slices.Collect(maps.Values(installed)), picked)
		if in.Deps, err = c.Needs(ctx, roots, func(p string) bool { return have[p] }, m.Loader, game, unstable); err != nil {
			return nil, err
		}
		// Names are asked for every required project, also for one that no version was found for.
		for _, v := range slices.Concat(roots, slices.Collect(maps.Values(in.Deps))) {
			for _, dep := range v.Deps {
				if dep.Required && dep.Project != "" && (known[dep.Project] || len(known) < most) {
					known[dep.Project] = true
				}
			}
		}
		ins = append(ins, in)
	}
	found, err := c.Projects(ctx, slices.Sorted(maps.Keys(known)))
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for id, p := range found {
		if title := mods.Clean(p.Title, mods.MaxTitle); title != "" {
			names[id] = title
		}
	}
	for i := range ins {
		ins[i].Names = names
	}
	return ins, nil
}

// unchecked are the jars that a plan of in leaves as they are, by the name of their
// project if they have one.
func unchecked(in mods.Input, us []mods.Unchecked) []state.Jar {
	var out []state.Jar
	for _, u := range us {
		name := in.Names[in.Installed[u.SHA512].Project]
		out = append(out, state.Jar{File: u.File, Name: cmp.Or(name, u.Label()), Why: string(u.Why), Needs: u.Needs})
	}
	return out
}

// updatesBrief is what the status says of u, or nil before the first look.
func updatesBrief(u state.Updates) *api.UpdatesBrief {
	if u.Found == nil && u.Checked.IsZero() && u.CheckFailed == nil {
		return nil
	}
	b := &api.UpdatesBrief{Checked: u.Checked, Failed: u.CheckFailed != nil}
	if f := u.Found; f != nil {
		b.Mods, b.Loader, b.Hotfix = len(f.Mods), stepTo(f.Loader), hotfixVersion(f.Hotfix)
	}
	return b
}

func stepTo(s *state.Step) string {
	if s == nil {
		return ""
	}
	return s.To
}

func hotfixVersion(h *state.Hotfix) string {
	if h == nil {
		return ""
	}
	return h.Version
}
