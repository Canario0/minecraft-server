// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/checksum"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// modsJob is what changes to mods do, to show it or to carry it out.
type modsJob struct {
	changeJob
	plan     api.ModsPlan
	base     api.ModsPlan // plan before it says what they do
	in       mods.Input   // without Downloaded
	problems []error      // whatever the room
	keepOff  []string     // the bases of the jars that a change of the game turned off and that changes keep off
}

// ModsPlan asks Modrinth for what changes need; without any it asks nothing. If Modrinth does
// not answer, mods can still be turned off or deleted.
func (d *daemon) ModsPlan(ctx context.Context, changes []state.ModChange) (api.ModsPlan, error) {
	if _, _, err := d.moddable(); err != nil {
		return api.ModsPlan{}, err
	}
	if err := d.notChanging(); err != nil {
		return api.ModsPlan{}, err
	}
	job, err := d.planMods(ctx, changes)
	if err != nil {
		return api.ModsPlan{}, err
	}
	return d.shown(ctx, job), nil
}

// shown is the plan of job as a person agrees to it: with what blocks it with a backup first
// and without, unless it moves nothing.
func (d *daemon) shown(ctx context.Context, job modsJob) api.ModsPlan {
	plan := job.plan
	if !plan.Restart {
		plan.Problems, _ = blocking(job.problems)
		plan.NoBackup.Problems = plan.Problems
		return plan
	}
	check := func(first bool) (b api.BackupPlan) {
		all := slices.Clip(job.problems)
		if _, _, err := d.modsRoom(ctx, job.downloads, first); err != nil {
			all = append(all, err)
		}
		b.Problems, b.Free = blocking(all)
		return b
	}
	with := check(true)
	plan.Problems, plan.Free, plan.NoBackup = with.Problems, with.Free, check(false)
	plan.Players = d.playersNow(runOf(d.sup.Snapshot()))
	return plan
}

// planMods works out what changes do, whoever else changes the server.
func (d *daemon) planMods(ctx context.Context, changes []state.ModChange) (job modsJob, err error) {
	m, l, err := d.moddable()
	if err != nil {
		return job, err
	}
	job.changeJob = changeJob{kind: opMods, from: m.GameVersion, to: m.GameVersion, installed: m, addons: l.AddonsDir()}
	job.base = api.ModsPlan{Loader: m.Loader, Game: m.GameVersion, Unsaved: d.unsaved()}
	job.plan = job.base
	if len(changes) == 0 {
		job.problems = []error{api.Fail(http.StatusConflict, "mods.none")}
		return job, nil
	}
	if job.jars, job.base.Cut, err = d.addons(l); err != nil {
		return job, err
	}
	if len(changes) > state.MaxChanges { // before any jar sent is read
		return job, api.Fail(http.StatusBadRequest, "mods.too_many", strconv.Itoa(state.MaxChanges))
	}
	uploads, err := d.uploadsOf(ctx, m, changes)
	if err != nil {
		return job, err
	}
	pending, err := asked(changes, job.jars, d.state.Get().Updates.Known, uploads)
	if err != nil {
		return job, err
	}
	job.applied, job.base.Changes = pending, pending
	picked, err := d.picked(ctx, m, pending)
	var ins []mods.Input
	if err == nil {
		ins, err = d.modInputs(ctx, m, job.jars, []string{m.GameVersion}, m.Unstable, picked)
	}
	switch {
	case err == nil:
		job.in = ins[0]
	case ctx.Err() != nil: // nobody waits for it any more
		return job, err
	default:
		if err := withoutModrinth(pending, err); err != nil {
			return job, err
		}
		job.in, job.base.Offline = knownInput(m, job.jars, d.state.Get().Updates.Known), true
	}
	job.in.Picked, job.in.Uploads = map[string]mods.Version{}, uploads
	for _, v := range picked {
		job.in.Picked[v.ID] = v
	}
	job.known = knownMods(job.in)
	for i, c := range pending {
		if j, ok := mods.Find(job.jars, c.File, c.SHA512); ok && job.known[j.SHA512].Project != "" {
			pending[i].Name, pending[i].Project = job.known[j.SHA512].Name, job.known[j.SHA512].Project
		} else if c.Action == string(mods.ActionAdd) && c.Project != "" {
			pending[i].Name = cmp.Or(job.in.Names[c.Project], c.Project)
		}
	}
	job.in.Wants = wantsOf(pending)
	job.in.ByChange = mayComeBack(job.in.ByChange, pending, job.jars, job.known)
	d.buildMods(&job, d.saidBefore())
	job.problems = append(d.unfinished(), modProblems(job.plan, job.in, job.mods, len(job.keepOff) > 0)...)
	if err := d.unchangeable(job.changeJob); err != nil {
		job.problems = append(job.problems, err)
	}
	if err := d.placesFree(job.changeJob); err != nil {
		job.problems = append(job.problems, err)
	}
	return job, nil
}

// buildMods plans job with its jars and with what said, the new jars read, say.
func (d *daemon) buildMods(job *modsJob, said map[string]mods.Meta) {
	in := job.in
	in.Jars, in.Downloaded = job.jars, said
	job.mods, job.plan = mods.Build(in), job.base
	tell(&job.plan, in, job.mods)
	job.keepOff = d.keptOff(*job)
	if len(job.keepOff) > 0 {
		job.plan.Notes = append(job.plan.Notes, i18n.Message{Key: "mods.kept_off", Args: []string{strings.Join(job.keepOff, ", ")}})
	}
	job.plan.ID = modsPlanID(job.plan, job.jars, job.mods.Updates)
	job.downloads = job.sized()
}

// keptOff are the bases of the jars that a change of the game turned off and that the
// disables of job, done already, keep off.
func (d *daemon) keptOff(job modsJob) (bases []string) {
	byChange := offByChange(d.state.Get())
	for _, w := range job.mods.Done {
		if j, ok := mods.Find(job.jars, w.File, w.SHA512); ok && w.Action == mods.ActionDisable && turnedOffByChange(byChange, job.jars, j) {
			bases = append(bases, j.Base())
		}
	}
	return bases
}

// asked is changes, at most state.MaxChanges, as a plan takes them, with the name and the
// project of their jars, or why they cannot be asked for.
func asked(changes []state.ModChange, jars []mods.Jar, known map[string]state.KnownMod, uploads map[string]mods.Jar) ([]state.ModChange, error) {
	all := []mods.Action{mods.ActionEnable, mods.ActionDisable, mods.ActionRemove, mods.ActionUpdate, mods.ActionAdd}
	out := make([]state.ModChange, 0, len(changes))
	for _, c := range changes {
		if !slices.Contains(all, mods.Action(c.Action)) {
			return nil, api.Fail(http.StatusBadRequest, "mods.unknown_action", logs.Sanitize(c.Action))
		}
		if mods.Action(c.Action) == mods.ActionAdd {
			named, err := addable(c, uploads)
			if err != nil {
				return nil, err
			}
			out = append(out, named)
			continue
		}
		j, ok := mods.Find(jars, c.File, c.SHA512)
		if !ok {
			named, err := jarNamed(jars, c.File)
			if err != nil {
				return nil, err
			}
			j = mods.Jar{File: named.File} // another content now: the plan says so
		}
		project := known[j.SHA512].Project
		if c.Version != "" && mods.Action(c.Action) == mods.ActionUpdate {
			project = cmp.Or(project, c.Project) // the version chosen is of the project it was chosen from
		}
		c.Name, c.Project = cmp.Or(known[j.SHA512].Name, j.Label()), project
		out = append(out, c)
	}
	return out, nil
}

// addable is c, an add, with a name, or why it cannot be asked for: one from Modrinth needs
// a project and a version, and a jar sent must still be among uploads.
func addable(c state.ModChange, uploads map[string]mods.Jar) (state.ModChange, error) {
	switch {
	case c.Project != "" && mods.ValidID(c.Project) && mods.ValidID(c.Version):
		c.Name = c.Project
		return c, nil
	case c.Project != "" || !mods.SafeName(c.File) || !checksum.Valid("sha512", c.SHA512):
		return c, api.Fail(http.StatusBadRequest, "mods.bad_add")
	}
	up, ok := uploads[c.SHA512]
	if !ok {
		return c, api.Fail(http.StatusNotFound, "mods.upload_gone", logs.Sanitize(c.File))
	}
	c.Name = cmp.Or(up.Meta.Name, up.Label())
	return c, nil
}

// picked are the versions that the adds and updates of changes choose, of those that Modrinth
// has of their projects for the game; a version it does not have is left out.
func (d *daemon) picked(ctx context.Context, m instance.Manifest, changes []state.ModChange) ([]mods.Version, error) {
	var out []mods.Version
	for _, c := range changes {
		if a := mods.Action(c.Action); c.Version == "" || c.Project == "" || a != mods.ActionAdd && a != mods.ActionUpdate {
			continue
		}
		vs, err := d.o.modrinth.Versions(ctx, c.Project, m.Loader, m.GameVersion)
		if err != nil {
			return nil, err
		}
		if i := slices.IndexFunc(vs, func(v mods.Version) bool { return v.ID == c.Version }); i >= 0 {
			out = append(out, vs[i])
		}
	}
	return out, nil
}

// placesFree fails if a file, or a jar that an earlier move puts there, will be where a jar
// goes: the move would fail after the stop.
func (d *daemon) placesFree(job changeJob) error {
	left, taken := map[string]bool{}, map[string]bool{}
	for _, m := range d.moves(job, d.changeWork("plan")) {
		_, err := os.Lstat(filepath.Join(d.p.ServerDir, m.To))
		if err == nil && !left[m.To] || taken[m.To] {
			return api.Fail(http.StatusConflict, "mods.name_taken", filepath.Base(m.To))
		}
		left[m.From], taken[m.From], taken[m.To] = true, false, true
	}
	return nil
}

// withoutModrinth is why changes cannot be planned after the failure err of Modrinth, or nil
// if none of it needs Modrinth: a jar sent is added without it.
func withoutModrinth(changes []state.ModChange, err error) error {
	var need []string
	for _, p := range changes {
		if a := mods.Action(p.Action); a != mods.ActionDisable && a != mods.ActionRemove && (a != mods.ActionAdd || p.Project != "") {
			need = append(need, p.Name)
		}
	}
	if len(need) == 0 {
		return nil
	}
	return &api.Error{Code: http.StatusBadGateway, Msgs: append(slices.Clone(api.Messages(err)),
		i18n.Message{Key: "mods.need_modrinth", Args: []string{strings.Join(need, ", ")}})}
}

func wantsOf(changes []state.ModChange) []mods.Want {
	var wants []mods.Want
	for _, p := range changes {
		wants = append(wants, mods.Want{Action: mods.Action(p.Action), Project: p.Project, File: p.File, SHA512: p.SHA512, Version: p.Version})
	}
	return wants
}

// tell puts in plan what built, the plan of in, does and warns of.
func tell(plan *api.ModsPlan, in mods.Input, built mods.Plan) {
	plan.Updates, plan.Off, plan.Removed, plan.Waiting = modUpdates(built), offJars(built.Off), offJars(built.Removed), offJars(built.Waiting)
	plan.Unchecked, plan.Lost, plan.Copies, plan.MayHave = unchecked(in, built.Unchecked), built.Lost, built.Copies, built.MayHave
	plan.Broken, plan.Missing = conflicts(built.Broken), conflicts(built.Missing)
	plan.Restart = !built.Empty()
	plan.Downgrade = slices.ContainsFunc(plan.Updates, func(u state.ModUpdate) bool { return u.Older })
	for _, on := range built.Enabled {
		plan.Enabled = append(plan.Enabled, api.ModOn{File: on.File, Name: on.Name, NeededBy: on.NeededBy})
	}
	change := func(w mods.Want) state.ModChange {
		i := slices.IndexFunc(plan.Changes, func(p state.ModChange) bool {
			return p.Action == string(w.Action) && p.File == w.File && p.SHA512 == w.SHA512 && p.Project == w.Project && p.Version == w.Version
		})
		return plan.Changes[i] // every one of the plan is one of these
	}
	for _, w := range built.Stale {
		plan.Stale = append(plan.Stale, api.StaleChange{ModChange: change(w), Why: string(w.Reason), Needs: w.Needs})
	}
	for _, w := range built.Done {
		plan.Done = append(plan.Done, change(w))
	}
}

func conflicts(cs []mods.Conflict) []api.ModConflict {
	var out []api.ModConflict
	for _, c := range cs {
		out = append(out, api.ModConflict{Name: c.Name, With: c.With, Certain: c.Certain})
	}
	return out
}

// modProblems are why a plan cannot be applied, whatever the room. One that does nothing but
// keep off what a change of the game turned off, keepsOff, can be.
func modProblems(plan api.ModsPlan, in mods.Input, built mods.Plan, keepsOff bool) (problems []error) {
	add := func(key string, args ...string) {
		problems = append(problems, api.Fail(http.StatusConflict, key, args...))
	}
	// Of one jar, or of one project, only an enable or a disable with an update is planned.
	files, names, actions := map[string][]string{}, map[string]string{}, map[string][]mods.Action{}
	var projects []string
	for _, p := range plan.Changes {
		project := cmp.Or(in.Installed[p.SHA512].Project, p.Project, "file "+strings.TrimSuffix(p.File, ".disabled"))
		if files[project] == nil {
			projects = append(projects, project)
		}
		if !slices.Contains(files[project], p.File) {
			files[project] = append(files[project], p.File)
		}
		names[project] = p.Name
		actions[project] = append(actions[project], mods.Action(p.Action))
		if name := in.Names[project]; name != "" {
			names[project] = name
		}
	}
	for _, project := range projects {
		a := actions[project]
		updates := slices.DeleteFunc(slices.Clone(a), func(x mods.Action) bool { return x != mods.ActionUpdate })
		if len(a) > 2 || len(a) == 2 && (len(updates) != 1 || slices.Contains(a, mods.ActionRemove)) {
			add("mods.two_changes", names[project], strings.Join(files[project], ", "))
		}
	}
	var stale []string
	for _, s := range plan.Stale {
		if !slices.Contains(stale, s.Name) {
			stale = append(stale, s.Name)
		}
	}
	if len(stale) > 0 {
		add("mods.stale", strings.Join(stale, ", "))
	}
	for _, c := range plan.Broken {
		if c.Certain {
			add("mods.conflict", c.Name, c.With)
		}
	}
	for _, c := range plan.Missing {
		if c.Certain {
			add("mods.missing", c.Name, c.With)
		}
	}
	if built.Empty() && len(problems) == 0 && !keepsOff {
		add("mods.nothing")
	}
	return problems
}

// modsRoom checks the room for the downloads and, if first, for a backup before them, which
// it plans. Without downloads there is no guard.
func (d *daemon) modsRoom(ctx context.Context, downloads int64, first bool) (before backupPlan, guard *roomGuard, err error) {
	need := downloads
	var offer *backup.Store
	if first {
		if before, err = d.planBackup(ctx); err != nil {
			return before, nil, err
		}
		if sameDisk(before.store.Dir, d.p.ServerDir) {
			need += before.archive + backup.Margin
			offer = &before.store
		}
	} else if store, err := d.backups(); err == nil && sameDisk(store.Dir, d.p.ServerDir) {
		offer = &store
	}
	if downloads == 0 {
		return before, nil, nil
	}
	guard, err = d.room("mods.no_space", d.p.ServerDir, need, offer)
	return before, guard, err
}

// unnamed is changes without the names and projects that a look may find later.
func unnamed(changes []state.ModChange) []state.ModChange {
	changes = slices.Clone(changes)
	for i := range changes {
		changes[i].Name, changes[i].Project = "", ""
	}
	return changes
}

// modsPlanID is as planID: what plan says, and every jar of the folder and new version that
// it was made with.
func modsPlanID(plan api.ModsPlan, jars []mods.Jar, updates []mods.Update) string {
	plan.ID, plan.Players, plan.Problems, plan.Free, plan.NoBackup = "", nil, nil, nil, api.BackupPlan{}
	plan.Changes, plan.Done, plan.Stale = unnamed(plan.Changes), unnamed(plan.Done), slices.Clone(plan.Stale)
	for i := range plan.Stale {
		plan.Stale[i].Name, plan.Stale[i].Project = "", ""
	}
	var files []string
	for _, j := range jars {
		files = append(files, j.File+" "+j.SHA512)
	}
	for _, u := range updates {
		files = append(files, u.Project+" "+u.Version+" "+u.To.Name+" "+u.To.SHA512)
	}
	data, _ := json.Marshal(struct {
		Plan  api.ModsPlan
		Files []string
	}{plan, files}) // it has nothing that can fail
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
