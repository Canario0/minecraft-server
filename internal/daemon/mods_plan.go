package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// modsJob is what the pending changes do, to show it or to carry it out.
type modsJob struct {
	changeJob
	plan     api.ModsPlan
	base     api.ModsPlan // plan before it says what they do
	in       mods.Input   // without Downloaded
	problems []error      // whatever the room
}

// ModsPlan asks Modrinth for what the pending changes need; without any it asks nothing. If
// Modrinth does not answer, mods can still be turned off or deleted.
func (d *daemon) ModsPlan(ctx context.Context) (api.ModsPlan, error) {
	if _, _, err := d.moddable(); err != nil {
		return api.ModsPlan{}, err
	}
	if err := d.notChanging(); err != nil {
		return api.ModsPlan{}, err
	}
	job, err := d.planMods(ctx)
	if err != nil {
		return api.ModsPlan{}, err
	}
	return d.shown(ctx, job, len(job.plan.Pending) == 0), nil
}

// shown is the plan of job as a person agrees to it: with what blocks it with a backup first
// and without, unless it has nothing to do.
func (d *daemon) shown(ctx context.Context, job modsJob, nothing bool) api.ModsPlan {
	plan := job.plan
	if nothing {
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

// planMods works out what the pending changes do, whoever else changes the server.
func (d *daemon) planMods(ctx context.Context) (job modsJob, err error) {
	m, l, err := d.moddable()
	if err != nil {
		return job, err
	}
	pending := d.state.Get().Pending
	job.changeJob = changeJob{kind: opMods, from: m.GameVersion, to: m.GameVersion, installed: m, addons: l.AddonsDir(), applied: pending}
	job.base = api.ModsPlan{Loader: m.Loader, Game: m.GameVersion, Pending: pending, Unsaved: d.unsaved()}
	job.plan = job.base
	if len(pending) == 0 {
		job.problems = []error{api.Fail(http.StatusConflict, "mods.none")}
		return job, nil
	}
	if job.jars, job.base.Cut, err = d.addons(l); err != nil {
		return job, err
	}
	ins, err := d.modInputs(ctx, m, job.jars, []string{m.GameVersion}, m.Unstable)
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
	job.in.Wants, job.known = wantsOf(pending), knownMods(job.in)
	d.buildMods(&job)
	job.problems = append(d.unfinished(), modProblems(job.plan, job.in, job.mods)...)
	if err := d.unchangeable(job.changeJob); err != nil {
		job.problems = append(job.problems, err)
	}
	if err := d.placesFree(job.changeJob); err != nil {
		job.problems = append(job.problems, err)
	}
	return job, nil
}

// buildMods plans job with its jars and with what the downloads that are here say.
func (d *daemon) buildMods(job *modsJob) {
	in := job.in
	in.Jars, in.Downloaded = job.jars, d.keptMods()
	job.kept, job.mods, job.plan = in.Downloaded, mods.Build(in), job.base
	tell(&job.plan, in, job.mods)
	job.plan.ID = modsPlanID(job.plan, job.jars, job.mods.Updates)
	job.downloads = job.sized()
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

// withoutModrinth is why pending cannot be planned after the failure err of Modrinth, or nil
// if none of it needs new files.
func withoutModrinth(pending []state.PendingChange, err error) error {
	var need []string
	for _, p := range pending {
		if a := mods.Action(p.Action); a != mods.ActionDisable && a != mods.ActionRemove {
			need = append(need, p.Name)
		}
	}
	if len(need) == 0 {
		return nil
	}
	return &api.Error{Code: http.StatusBadGateway, Msgs: append(slices.Clone(api.Messages(err)),
		i18n.Message{Key: "mods.need_modrinth", Args: []string{strings.Join(need, ", ")}})}
}

func wantsOf(pending []state.PendingChange) []mods.Want {
	var wants []mods.Want
	for _, p := range pending {
		wants = append(wants, mods.Want{Action: mods.Action(p.Action), Project: p.Project, File: p.File, SHA512: p.SHA512})
	}
	return wants
}

// tell puts in plan what built, the plan of in, does and warns of.
func tell(plan *api.ModsPlan, in mods.Input, built mods.Plan) {
	plan.Updates, plan.Off, plan.Removed, plan.Waiting = modUpdates(built), offJars(built.Off), offJars(built.Removed), offJars(built.Waiting)
	plan.Unchecked, plan.Lost, plan.Copies, plan.MayHave = unchecked(in, built.Unchecked), built.Lost, built.Copies, built.MayHave
	plan.Broken, plan.Missing = conflicts(built.Broken), conflicts(built.Missing)
	plan.Backup = len(built.Lost) > 0
	for _, on := range built.Enabled {
		plan.Enabled = append(plan.Enabled, api.ModOn{File: on.File, Name: on.Name, NeededBy: on.NeededBy})
	}
	change := func(w mods.Want) state.PendingChange {
		i := slices.IndexFunc(plan.Pending, func(p state.PendingChange) bool {
			return p.Action == string(w.Action) && p.File == w.File && p.SHA512 == w.SHA512
		})
		return plan.Pending[i] // every one of the plan is one of these
	}
	for _, w := range built.Stale {
		plan.Stale = append(plan.Stale, api.StaleChange{PendingChange: change(w), Why: string(w.Reason), Needs: w.Needs})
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

// modProblems are why a plan cannot be applied, whatever the room.
func modProblems(plan api.ModsPlan, in mods.Input, built mods.Plan) (problems []error) {
	add := func(key string, args ...string) {
		problems = append(problems, api.Fail(http.StatusConflict, key, args...))
	}
	// Changes marked before Modrinth said that their jars are of one mod: only the last is planned.
	files, names := map[string][]string{}, map[string]string{}
	var projects []string
	for _, p := range plan.Pending {
		project := in.Installed[p.SHA512].Project
		if project == "" {
			project = p.Project
		}
		if project == "" {
			continue
		}
		if files[project] == nil {
			projects = append(projects, project)
		}
		files[project], names[project] = append(files[project], p.File), p.Name
		if name := in.Names[project]; name != "" {
			names[project] = name
		}
	}
	for _, project := range projects {
		if len(files[project]) > 1 {
			add("mods.two_changes", names[project], strings.Join(files[project], ", "))
		}
	}
	var stale []string
	for _, s := range plan.Stale {
		stale = append(stale, s.Name)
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
	if built.Empty() && len(problems) == 0 {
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

// modsPlanID is as planID: what plan says, without who marked the changes and when, and
// every jar of the folder and new version that it was made with.
func modsPlanID(plan api.ModsPlan, jars []mods.Jar, updates []mods.Update) string {
	plan.ID, plan.Players, plan.Problems, plan.Free, plan.NoBackup = "", nil, nil, nil, api.BackupPlan{}
	plan.Pending, plan.Done, plan.Stale = slices.Clone(plan.Pending), slices.Clone(plan.Done), slices.Clone(plan.Stale)
	unsign := func(c *state.PendingChange) { c.User, c.At = "", time.Time{} }
	for i := range plan.Pending {
		unsign(&plan.Pending[i])
	}
	for i := range plan.Done {
		unsign(&plan.Done[i])
	}
	for i := range plan.Stale {
		unsign(&plan.Stale[i].PendingChange)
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
