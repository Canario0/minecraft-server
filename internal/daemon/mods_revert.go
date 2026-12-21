package daemon

import (
	"cmp"
	"context"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// opRevert names, in the history and in state.NoUndo, the undo of the last changes to mods
// applied: an operation opMods whose Change has Reverts.
const opRevert = "mods_revert"

// RevertPlan says what undoing the last changes to mods applied would do. It asks nobody.
func (d *daemon) RevertPlan(ctx context.Context) (api.ModsPlan, error) {
	if _, _, err := d.moddable(); err != nil {
		return api.ModsPlan{}, err
	}
	if err := d.notChanging(); err != nil {
		return api.ModsPlan{}, err
	}
	job, err := d.planRevert()
	if err != nil {
		return api.ModsPlan{}, err
	}
	return d.shown(ctx, job, job.undoes == nil), nil
}

// RevertMods goes on if the client leaves. It moves nothing unless the plan is still the one
// that r names.
func (d *daemon) RevertMods(ctx context.Context, user string, r api.ApplyModsRequest, on func(api.Progress)) error {
	op, err := d.ops.begin(opMods, asker{user: user, id: r.ID})
	if err != nil {
		return err
	}
	d.settleChange() // one whose save failed
	d.ops.progress(op, api.StepChecking, 0, 0)
	job, err := d.agreedRevert(op, r)
	if err != nil {
		return err
	}
	return d.stream(ctx, op, func(emit func(api.Progress)) (api.Progress, error) {
		return d.change(op, job, user, r.Now, emit)
	}, on)
}

// agreedRevert is planRevert for op, which it ends if the undo cannot begin or is not that of r.
func (d *daemon) agreedRevert(op *operation, r api.ApplyModsRequest) (changeJob, error) {
	var job modsJob
	var err error
	d.roomFirst(func() error {
		if job, err = d.planRevert(); err != nil {
			return err
		}
		if len(job.problems) > 0 {
			return job.problems[0]
		}
		if job.plan.ID != r.Plan {
			err = api.ErrPlanChanged
			return err
		}
		job.noBackup = !job.plan.Backup
		if r.Backup != nil {
			job.noBackup = !*r.Backup
		}
		job.before, _, err = d.modsRoom(op.ctx, 0, !job.noBackup)
		return err
	})
	if err = d.checked(op, job.problems, err); err != nil {
		return changeJob{}, err
	}
	agreed := job.plan.ID
	job.same = func() error {
		again, err := d.planRevert()
		switch {
		case err != nil:
			return err
		case len(again.problems) > 0:
			return again.problems[0]
		case again.plan.ID != agreed:
			return api.ErrPlanChanged
		}
		return nil
	}
	return job.changeJob, nil
}

// planRevert works out what undoing state.ModsBefore does with the jars that there are now.
func (d *daemon) planRevert() (job modsJob, err error) {
	m, l, err := d.moddable()
	if err != nil {
		return job, err
	}
	st := d.state.Get()
	b := st.ModsBefore
	job.changeJob = changeJob{kind: opMods, from: m.GameVersion, to: m.GameVersion, installed: m, addons: l.AddonsDir(), undoes: b}
	job.base = api.ModsPlan{Loader: m.Loader, Game: m.GameVersion, Pending: st.Pending, Unsaved: d.unsaved(), Notes: []i18n.Message{{Key: "mods.revert_keeps"}}}
	job.plan = job.base
	if b == nil {
		job.problems = []error{noUndo(st.NoUndo)}
		return job, nil
	}
	if job.jars, job.base.Cut, err = d.modJars(l); err != nil {
		return job, err
	}
	job.base.Undoes = &api.ModsApplied{User: b.User, At: b.At, Names: b.Names}
	job.plan = job.base
	kept, moves := d.keptJars(b, job.addons), d.moves(job.changeJob, d.changeWork("plan"))
	tellRevert(&job.plan, m, job.addons, job.jars, kept, moves, st)
	job.plan.ID = revertPlanID(job.plan, moves)
	job.problems = d.unfinished()
	if err := d.revertable(job.addons, job.jars, kept, moves); err != nil {
		job.problems = append(job.problems, err)
	}
	if err := d.unchangeable(job.changeJob); err != nil {
		job.problems = append(job.problems, err)
	}
	return job, nil
}

// revertPlanID is as modsPlanID for a plan to undo that does moves: what they move and what
// it says of the pending changes, not the names that the next look for updates may change.
func revertPlanID(plan api.ModsPlan, moves []state.Move) string {
	var jars []mods.Jar
	for _, m := range moves {
		jars = append(jars, mods.Jar{File: m.From + " " + m.To, SHA512: m.SHA512})
	}
	return modsPlanID(api.ModsPlan{
		Loader: plan.Loader, Game: plan.Game, Pending: plan.Pending, Stale: plan.Stale, Done: plan.Done,
		Backup: plan.Backup, Undoes: plan.Undoes, Notes: plan.Notes,
	}, jars, nil)
}

// whyNoRevert is why the last changes to mods applied cannot be undone now, given the jars
// of the folder addons; nil if they can.
func (d *daemon) whyNoRevert(st state.State, addons string, jars []mods.Jar) error {
	b := st.ModsBefore
	if b == nil {
		return noUndo(st.NoUndo)
	}
	if op := d.ops.current(); changesFiles(op) {
		return api.Fail(http.StatusConflict, "daemon.busy_"+op)
	}
	if p := d.unfinished(); len(p) > 0 {
		return p[0]
	}
	moves := d.moves(changeJob{addons: addons, undoes: b}, d.changeWork("plan"))
	return d.revertable(addons, jars, d.keptJars(b, addons), moves)
}

// noUndo says that there is nothing to undo, since the operation by if it is known.
func noUndo(by string) error {
	key := "mods.no_undo"
	if by != "" {
		key += "_" + by
	}
	return api.Fail(http.StatusConflict, key)
}

// revertMoves undo applied, the moves of changes to the folder addons, the last first: the
// jars that they brought go to old/ of work, and those that they set aside or renamed go back.
func revertMoves(applied []state.Move, addons, work string) (moves []state.Move) {
	for _, m := range slices.Backward(applied) {
		back := m.From
		if filepath.Dir(m.From) != addons { // a new jar
			back = filepath.Join(work, "old", m.To)
		}
		moves = append(moves, state.Move{From: m.To, To: back, SHA512: m.SHA512, Mark: m.Mark})
	}
	return moves
}

// keptJars are the jars of the folder addons that b set aside.
func (d *daemon) keptJars(b *state.ModsBefore, addons string) []mods.Jar {
	dir := filepath.Join(d.changeWork(b.ID), "old", addons)
	jars, _, err := d.keptRead.Scan(dir)
	if err != nil {
		d.log.Printf("cannot look at the mods kept to undo the last changes: %s", english(cannotUse(dir, err)))
	}
	return jars
}

// revertable fails, naming the file, if one that moves take is not as the changes left it,
// or another file is where one goes. jars are those of addons, and kept those set aside.
func (d *daemon) revertable(addons string, jars, kept []mods.Jar, moves []state.Move) error {
	left, taken := map[string]bool{}, map[string]bool{}
	for _, m := range moves {
		list, key := kept, "mods.revert_changed"
		if filepath.Dir(m.From) == addons {
			list = jars
		} else if missing(filepath.Join(d.p.ServerDir, m.From)) {
			key = "mods.revert_lost"
		}
		if !d.isThere(m, list) {
			return api.Fail(http.StatusConflict, key, filepath.Base(m.From))
		}
		_, err := os.Lstat(filepath.Join(d.p.ServerDir, m.To))
		if err == nil && !left[m.To] || taken[m.To] {
			return api.Fail(http.StatusConflict, "mods.name_taken", filepath.Base(m.To))
		}
		left[m.From], taken[m.From], taken[m.To] = true, false, true
	}
	return nil
}

// isThere reports whether the jar that m moves is at m.From, among jars.
func (d *daemon) isThere(m state.Move, jars []mods.Jar) bool {
	if m.SHA512 == "" {
		return m.Mark != (state.LogMark{}) && markOf(filepath.Join(d.p.ServerDir, m.From)) == m.Mark
	}
	return slices.ContainsFunc(jars, func(j mods.Jar) bool { return j.File == filepath.Base(m.From) && j.SHA512 == m.SHA512 })
}

// tellRevert puts in plan what moves do to jars, the folder addons now, with kept, the jars
// set aside; and which pending changes would make no sense after. A jar that goes and one
// that comes back with the id of the same mod are a change of its version.
func tellRevert(plan *api.ModsPlan, m instance.Manifest, addons string, jars, kept []mods.Jar, moves []state.Move, st state.State) {
	known := st.Updates.Known
	jar := func(list []mods.Jar, file string) mods.Jar {
		if i := slices.IndexFunc(list, func(j mods.Jar) bool { return j.File == file }); i >= 0 {
			return list[i]
		}
		return mods.Jar{File: file}
	}
	version := func(j mods.Jar) string { return cmp.Or(j.Meta.Version, known[j.SHA512].Number) }
	adds := func(j mods.Jar) bool { return j.Meta.AddsContent != nil && *j.Meta.AddsContent }
	after := slices.Clone(jars)
	var away, back []mods.Jar
	var off []state.Jar
	var on []api.ModOn
	for _, mv := range moves {
		from, to := filepath.Base(mv.From), filepath.Base(mv.To)
		inFolder, intoFolder := filepath.Dir(mv.From) == addons, filepath.Dir(mv.To) == addons
		j := jar(kept, from)
		if inFolder {
			j = jar(jars, from)
			after = slices.DeleteFunc(after, func(o mods.Jar) bool { return o.File == from })
		}
		switch {
		case !intoFolder:
			away = append(away, j)
		case !inFolder:
			back = append(back, j)
		case strings.HasSuffix(to, ".disabled"):
			off = append(off, state.Jar{File: from, Name: modName(known, j)})
		default:
			on = append(on, api.ModOn{File: from, Name: modName(known, j)})
		}
		if intoFolder {
			j.File, j.Disabled = to, strings.HasSuffix(to, ".disabled")
			after = append(after, j)
		}
	}

	in := knownInput(m, after, known)
	in.Wants = wantsOf(st.Pending)
	built := mods.Build(in)
	built = mods.Plan{Done: built.Done, Stale: slices.DeleteFunc(built.Stale, func(w mods.Want) bool {
		return w.Reason != mods.Gone && w.Reason != mods.Changed // the rest is for the plan of the list
	})}
	tell(plan, in, built)

	for _, a := range away {
		i := slices.IndexFunc(back, func(b mods.Jar) bool { return a.Meta.ID != "" && b.Meta.ID == a.Meta.ID })
		if i < 0 {
			plan.Removed = append(plan.Removed, state.Jar{File: a.File, Name: modName(known, a)})
			if adds(a) {
				plan.Lost = append(plan.Lost, modName(known, a))
			}
			continue
		}
		plan.Updates = append(plan.Updates, state.ModUpdate{File: a.File, Name: modName(known, a), From: version(a), To: version(back[i]), Disabled: back[i].Disabled})
		back = slices.Delete(back, i, i+1)
	}
	for _, b := range back {
		plan.Updates = append(plan.Updates, state.ModUpdate{File: b.File, Name: modName(known, b), To: version(b), Disabled: b.Disabled})
	}
	for _, o := range off {
		if adds(jar(jars, o.File)) {
			plan.Lost = append(plan.Lost, o.Name)
		}
	}
	plan.Off, plan.Enabled = off, on
	slices.SortFunc(plan.Updates, func(a, b state.ModUpdate) int { return strings.Compare(a.File, b.File) })
	slices.SortFunc(plan.Removed, func(a, b state.Jar) int { return strings.Compare(a.File, b.File) })
	slices.SortFunc(plan.Off, func(a, b state.Jar) int { return strings.Compare(a.File, b.File) })
	slices.SortFunc(plan.Enabled, func(a, b api.ModOn) int { return strings.Compare(a.File, b.File) })
	slices.Sort(plan.Lost)
	plan.Backup = len(plan.Lost) > 0
}

// basesIn are the names without .disabled of the jars that moves take from addons or put there.
func basesIn(addons string, moves []state.Move) (bases []string) {
	for _, m := range moves {
		for _, path := range []string{m.From, m.To} {
			if filepath.Dir(path) == addons {
				bases = append(bases, strings.TrimSuffix(filepath.Base(path), ".disabled"))
			}
		}
	}
	return bases
}

// undoSize is how many bytes the jars kept to undo the last changes to mods take.
func (d *daemon) undoSize() (n int64) {
	b := d.state.Get().ModsBefore
	if b == nil {
		return 0
	}
	_ = filepath.WalkDir(d.changeWork(b.ID), func(_ string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			if info, err := e.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil // what cannot be read is not counted
	})
	return n
}
