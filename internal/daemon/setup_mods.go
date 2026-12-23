// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/loader"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// suggested are the Modrinth projects that a setup offers, by loader; Paper has none.
var suggested = map[string][]string{"fabric": {"lithium", "ferrite-core"}}

// SetupMods are the suggested mods of the loader called name that have a version for game,
// ticked if it is stable, and the titles of those that have none.
func (d *daemon) SetupMods(ctx context.Context, name, game string, unstable bool) (api.SetupMods, error) {
	l, err := d.loader(name)
	if err != nil {
		return api.SetupMods{}, err
	}
	if !mods.ValidName(game) {
		return api.SetupMods{}, api.Fail(http.StatusBadRequest, "api.bad_request", "game")
	}
	var out api.SetupMods
	for _, slug := range suggested[l.Name()] {
		hit, ok, err := d.o.modrinth.Project(ctx, slug)
		if err != nil {
			return api.SetupMods{}, d.modrinthDown(ctx, err)
		}
		if !ok {
			out.Missing = append(out.Missing, slug)
			continue
		}
		vs, err := d.o.modrinth.Versions(ctx, hit.ID, l.Name(), game)
		if err != nil {
			return api.SetupMods{}, d.modrinthDown(ctx, err)
		}
		v, ok := mods.Choose(vs, "", unstable)
		if !ok || v.BadFile {
			out.Missing = append(out.Missing, hit.Title)
			continue
		}
		out.Offered = append(out.Offered, api.SetupMod{
			ModHit:  modHit(hit),
			Version: api.ModVersion{ID: v.ID, Number: mods.Clean(v.Number, mods.MaxNumber), Beta: v.Type != "release", Published: v.Published},
			Ticked:  v.Type == "release",
		})
	}
	return out, nil
}

// setupJar is a jar that a setup installs, with the name and version that its step says.
type setupJar struct {
	name, number string
	file         mods.File
}

// installMods places in the folder of l the jars of picks for game, with their required
// dependencies, and says how many it placed. What it cannot have is named in a warning, and
// the setup goes on without it; err if ctx ends, or a half jar cannot be removed.
func (d *daemon) installMods(ctx context.Context, l loader.Loader, game string, picks []api.ModPick, unstable bool, emit func(api.Progress)) (placed int, err error) {
	if len(picks) == 0 {
		return 0, nil
	}
	jars, missing, err := d.pickedJars(ctx, l.Name(), game, picks, unstable)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		d.log.Printf("cannot ask Modrinth for the mods of the setup: %s", logs.Sanitize(english(err)))
		jars, missing = nil, pickNames(picks)
	}
	dir := filepath.Join(d.p.ServerDir, l.AddonsDir())
	var guard *roomGuard
	if len(jars) > 0 {
		var size int64
		for _, j := range jars {
			size += j.file.Size
		}
		guard, err = d.room("mods.no_space", d.p.ServerDir, size, nil)
		if err == nil {
			if err = os.MkdirAll(dir, 0o755); err != nil {
				err = cannotUse(dir, err)
			}
		}
		if err != nil {
			warn(emit, api.Messages(err)...)
			jars, missing = nil, pickNames(picks)
		}
	}
	for i, j := range jars {
		if err := guard.check(); err != nil { // the disk's reserve, before each download
			warn(emit, api.Messages(err)...)
			for _, rest := range jars[i:] {
				missing = append(missing, rest.name)
			}
			break
		}
		emit(api.Progress{Step: i18n.Message{Key: "setup.step.mod", Args: []string{j.name, j.number}}})
		path := filepath.Join(dir, j.file.Name)
		if err := d.placeMod(ctx, j.file, path); err != nil {
			if ctx.Err() != nil {
				return placed, ctx.Err()
			}
			d.log.Printf("cannot install %s: %s", j.name, logs.Sanitize(english(err)))
			missing = append(missing, j.name)
			continue
		}
		if read := mods.ReadJar(path); !read.Readable() || read.Meta.Partial { // what it hides may stop the server, as in a change
			if err := os.Remove(path); err != nil {
				d.log.Printf("cannot remove %s: %s", j.name, english(cannotUse(path, err)))
				return placed, api.Fail(http.StatusConflict, "setup.mod_half", j.name)
			}
			warn(emit, i18n.Message{Key: "setup.mod_unreadable", Args: []string{j.name}})
			continue
		}
		placed++
	}
	if len(missing) > 0 {
		warn(emit, i18n.Message{Key: "setup.mods_missing", Args: []string{strings.Join(missing, ", ")}})
	}
	return placed, nil
}

// pickedJars are the jars of picks and of their required dependencies, and the names of those
// that have no version for game; err if Modrinth cannot be asked.
func (d *daemon) pickedJars(ctx context.Context, loader, game string, picks []api.ModPick, unstable bool) (jars []setupJar, missing []string, err error) {
	have := map[string]bool{}
	add := func(name string, v mods.Version) bool {
		f, ok := v.Primary()
		if !ok || v.BadFile {
			return false
		}
		have[v.Project] = true
		jars = append(jars, setupJar{name: name, number: mods.Clean(v.Number, mods.MaxNumber), file: f})
		return true
	}
	var roots []mods.Version
	for _, p := range picks {
		hit, ok, err := d.o.modrinth.Project(ctx, p.Project)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			missing = append(missing, p.Project)
			continue
		}
		if have[hit.ID] {
			continue
		}
		vs, err := d.o.modrinth.Versions(ctx, hit.ID, loader, game)
		if err != nil {
			return nil, nil, err
		}
		if v, ok := mods.Choose(vs, p.Version, unstable || p.Version != ""); ok && add(hit.Title, v) {
			roots = append(roots, v)
		} else {
			missing = append(missing, hit.Title)
		}
	}
	deps, err := d.o.modrinth.Needs(ctx, roots, func(p string) bool { return have[p] }, loader, game, unstable)
	if err != nil {
		return nil, nil, err
	}
	var lost []string // required, without a version for game; at most mods.MaxDeps
	more := false
	for _, v := range slices.Concat(roots, slices.Collect(maps.Values(deps))) {
		for _, p := range lacking(v, have) {
			if _, ok := deps[p]; ok || slices.Contains(lost, p) {
				continue
			}
			if len(lost) == mods.MaxDeps {
				more = true
				continue
			}
			lost = append(lost, p)
		}
	}
	slices.Sort(lost)
	ids := slices.Sorted(maps.Keys(deps))
	titles := map[string]mods.Project{}
	if len(ids)+len(lost) > 0 {
		if titles, err = d.o.modrinth.Projects(ctx, append(slices.Clone(ids), lost...)); err != nil {
			return nil, nil, err
		}
	}
	title := func(id string) string { return cmp.Or(mods.Clean(titles[id].Title, mods.MaxTitle), id) }
	for _, id := range ids {
		if !add(title(id), deps[id]) {
			missing = append(missing, title(id))
		}
	}
	for _, id := range lost {
		missing = append(missing, title(id))
	}
	if more {
		missing = append(missing, "…")
	}
	return jars, missing, nil
}

func pickNames(picks []api.ModPick) []string {
	names := make([]string, len(picks))
	for i, p := range picks {
		names[i] = p.Project
	}
	return names
}

// placeMod downloads f to path; a jar there that is f already is kept.
func (d *daemon) placeMod(ctx context.Context, f mods.File, path string) error {
	same, err := isJar(path, state.Move{SHA512: f.SHA512})
	if err != nil {
		return cannotUse(path, err)
	}
	if same {
		return nil
	}
	return d.o.modrinth.Download(ctx, f, path)
}

// failFirstStart leaves Minecraft stopped after the first start of a setup with mods failed for
// err, and notes what the end of the log blames, as a change to mods that does not start does.
func (d *daemon) failFirstStart(op *operation, err error) error {
	if op.ctx.Err() != nil {
		return err
	}
	blamed := d.blamed(d.sup.FailedStart())
	stopped := d.sup.Stop(op.ctx) // not even the next service starts it
	if stopped != nil {
		d.log.Printf("cannot leave Minecraft stopped: %s", english(stopped))
		stopped = api.Fail(http.StatusConflict, "mods.start_not_stopped", i18n.Embed(api.Messages(stopped)...))
	}
	at := d.o.now()
	why := i18n.Embed(api.Messages(err)...)
	if len(blamed) > 0 {
		blamed = d.failedChange(blamed, "mods.blamed_failed", at)
		why = blamedText(blamed)
	}
	reason := append([]i18n.Message{{Key: "setup.mods_first_start", Args: []string{why}}}, api.Messages(stopped)...)
	msgs := slices.Clone(reason)
	if stopped == nil {
		msgs = append(msgs, i18n.Message{Key: "mods.stays_stopped"})
	}
	saved := d.state.Update(func(s *state.State) {
		s.ModsFailed = &state.ModsFailure{Failure: state.Failure{At: at.UTC(), Reason: reason, Blamed: blamed}, Down: true}
	})
	if saved != nil {
		d.log.Printf("cannot note that the mods of the setup did not start: %v", saved)
		msgs = append(msgs, api.First(cannotUse(statePath(d.p), saved)))
	}
	return &api.Error{Code: http.StatusConflict, Msgs: msgs}
}
