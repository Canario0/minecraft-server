// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/fetch"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/loader"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// changeJob is a change that has passed what can be checked before anything stops.
type changeJob struct {
	kind, from, to string
	installed      instance.Manifest
	addons         string          // the folder of mods or plugins, or ""
	release        *loader.Release // nil: the loader and the game jars stay
	mods           mods.Plan
	downloads      int64
	before         backupPlan
	guard          *roomGuard // the server disk: downloads + extraction for a rollback
	combination    string
	build          string                    // of the loader after the change
	jars           []mods.Jar                // those there were
	known          map[string]state.KnownMod // what Modrinth says of them
	staying        []mods.Jar                // the active ones that it leaves as they are

	// The rest is only of opMods, which has no backup to go back to.

	noBackup bool
	applied  []state.ModChange
	kept     map[string]mods.Meta    // by SHA-512: the new jars downloaded already, as sameMods sees them
	same     func(news string) error // api.ErrPlanChanged if the plan would now be another, with the new jars in news
}

// news is the folder of the new jars, given the work folder of the change.
func (job *changeJob) news(work string) string { return filepath.Join(work, "new") }

func (job *changeJob) newJar(work string, f mods.File) string {
	if job.kind == opMods {
		return filepath.Join(job.news(work), f.SHA512+".jar")
	}
	return filepath.Join(job.news(work), f.Name)
}

// planChange checks a change before anything stops, downloading nothing. kind is
// opUpdate, which keeps the game, or opUpgrade, with to the game version. err means there
// is no plan; problems block the change.
func (d *daemon) planChange(ctx context.Context, kind, to string, unstable bool) (job changeJob, plan api.ChangePlan, problems []error, err error) {
	m, l, err := d.installed()
	if err != nil {
		return job, plan, nil, err
	}
	plan = api.ChangePlan{Kind: kind, From: m.GameVersion, To: m.GameVersion, Loader: m.Loader, LoaderFrom: m.LoaderVersion, LoaderTo: m.LoaderVersion}
	job.kind, job.from, job.installed = kind, m.GameVersion, m
	problems = d.unfinished()
	if kind == opUpgrade {
		if !instance.ValidVersion(to) {
			return job, plan, nil, api.Fail(http.StatusBadRequest, "loader.bad_version", to)
		}
		plan.To, plan.Confirm = to, to
		if to == m.GameVersion {
			return job, plan, append(problems, api.Fail(http.StatusConflict, "update.same_version", to)), nil
		}
		offered, err := l.Versions(ctx, channel(unstable || m.Unstable)) // a test version finds itself
		if err != nil {
			return job, plan, nil, err
		}
		down := loader.Older(m.GameVersion, to, offered)
		plan.Down = down || !slices.Contains(offered, m.GameVersion) // from an unlisted one, warned all the same
		r, err := d.o.loaders.ResolveChange(ctx, l, m, to, channel(unstable), down)
		if err != nil {
			return job, plan, nil, err
		}
		job.release = &r
	} else {
		r, newer, err := d.o.loaders.LoaderUpdate(ctx, l, m)
		if err != nil {
			return job, plan, nil, err
		}
		if newer {
			job.release = &r
		}
	}
	job.to = plan.To

	jars, cut, err := d.addons(l)
	if err != nil {
		return job, plan, nil, err
	}
	plan.Cut, job.addons, job.jars = cut, l.AddonsDir(), jars
	if len(jars) > 0 {
		modsUnstable := m.Unstable
		if kind == opUpgrade {
			modsUnstable = unstable
		}
		ins, err := d.modInputs(ctx, m, jars, []string{job.to}, modsUnstable, nil)
		if err != nil {
			return job, plan, nil, err
		}
		job.mods, job.known = mods.Build(ins[0]), knownMods(ins[0])
		plan.Mods, plan.Off = modUpdates(job.mods), offJars(job.mods.Off)
		plan.Unchecked, plan.Conflicts = unchecked(ins[0], job.mods.Unchecked), job.mods.Conflicts
	}

	plan.JavaMajor = m.JavaMajor
	if r := job.release; r != nil {
		plan.LoaderTo, plan.Unstable, plan.JavaMajor = r.Build, r.Unstable, r.JavaMajor
		for _, f := range r.Files {
			job.downloads += max(f.Size, f.Max)
		}
	}
	if _, err := d.findJava(plan.JavaMajor); err == nil {
		plan.JavaFound = true
	} else {
		plan.JavaHint = "sudo apt install openjdk-" + strconv.Itoa(plan.JavaMajor) + "-jre-headless"
		problems = append(problems, api.Fail(http.StatusConflict, "update.java", strconv.Itoa(plan.JavaMajor), plan.JavaHint))
	}
	if kind == opUpdate && job.release == nil && job.mods.Empty() {
		problems = append(problems, api.Fail(http.StatusConflict, "update.nothing"))
	}

	for _, u := range job.mods.Updates {
		job.downloads += u.To.Size
	}
	job.build, job.staying = plan.LoaderTo, staying(jars, job.mods)
	job.combination = combination(job.to, job.build, job.mods.Updates, job.staying)
	plan.FailedBefore = slices.Contains(d.state.Get().Updates.Failed, job.combination)
	if err := d.changeRoom(ctx, &job); err != nil {
		problems = append(problems, err)
	}
	if err := d.unchangeable(job); err != nil {
		problems = append(problems, err)
	}
	if err := d.offNamesFree(job); err != nil {
		problems = append(problems, err)
	}
	return job, plan, problems, nil
}

// unfinished are the changes and restores that were cut short, which go before any other.
func (d *daemon) unfinished() (problems []error) {
	if c := d.changeNow(d.state.Get()); c != nil && c.Phase != changeConfirmed && c.Phase != changePreparing { // these are settled first
		problems = append(problems, api.Fail(http.StatusConflict, "update.unfinished"))
	}
	if err := d.unfinishedRestore(); err != nil {
		problems = append(problems, err)
	}
	return problems
}

// staying are the active jars that p neither replaces nor turns off.
func staying(jars []mods.Jar, p mods.Plan) []mods.Jar {
	var out []mods.Jar
	for _, j := range jars {
		replaced := slices.ContainsFunc(p.Updates, func(u mods.Update) bool { return u.Jar == j.File })
		off := slices.ContainsFunc(p.Off, func(o mods.Off) bool { return o.File == j.File })
		if !j.Disabled && !replaced && !off {
			out = append(out, j)
		}
	}
	return out
}

// changeRoom plans the backup before, and checks the room for a rollback: its whole content
// and the downloads on the server disk, and its archive too if both are on one disk. Old
// backups that would make room are offered.
func (d *daemon) changeRoom(ctx context.Context, job *changeJob) error {
	var err error
	if job.before, err = d.planBackup(ctx); err != nil {
		return err
	}
	return d.changeFits(job)
}

// changeFits is changeRoom once the backup before is planned.
func (d *daemon) changeFits(job *changeJob) (err error) {
	dir, need := d.p.ServerDir, job.before.content+job.downloads
	var offer *backup.Store
	if store := job.before.store; sameDisk(store.Dir, d.p.ServerDir) {
		dir, need, offer = store.Dir, need+job.before.archive+backup.Margin, &store
	}
	job.guard, err = d.room("update.no_space", dir, need, offer)
	return err
}

// unchangeable is the first folder that the change moves files in, the work area among
// them, that cannot be written or is not on the disk of the server folder: there a move
// would fail after the stop.
func (d *daemon) unchangeable(job changeJob) error {
	disk, err := identify(d.p.ServerDir)
	if err != nil {
		return cannotUse(d.p.ServerDir, err)
	}
	dirs := []string{".", ".mcsctl", job.addons}
	if r := job.release; r != nil {
		for _, f := range r.Files {
			dirs = append(dirs, filepath.Dir(filepath.FromSlash(f.Path)))
		}
	}
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		path := filepath.Join(d.p.ServerDir, dir)
		id, err := identify(path) // through a link: the files inside are what move
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = unix.Access(path, unix.W_OK)
		}
		if err == nil && id.Dev != disk.Dev {
			err = syscall.EXDEV
		}
		if err != nil {
			return cannotUse(path, err)
		}
	}
	return nil
}

// offNamesFree fails if a jar cannot be turned off because its .disabled will be there:
// the move would fail after the stop.
func (d *daemon) offNamesFree(job changeJob) error {
	for _, o := range job.mods.Off {
		name := o.File + ".disabled"
		written := slices.ContainsFunc(job.mods.Updates, func(u mods.Update) bool { return u.Disabled && u.To.Name+".disabled" == name })
		aside := slices.ContainsFunc(job.mods.Updates, func(u mods.Update) bool { return u.Jar == name && u.To.Name != "" })
		_, err := os.Lstat(filepath.Join(d.p.ServerDir, job.addons, name))
		if written || err == nil && !aside {
			return api.Fail(http.StatusConflict, "update.name_taken", o.File, name)
		}
	}
	return nil
}

// combination tells one set of game, loader build and active mods from another: the
// SHA-256 of them, the mods as sorted pairs of project and version, or the SHA-512 of a
// jar that stays as it is.
func combination(game, build string, updates []mods.Update, jars []mods.Jar) string {
	var active []string
	for _, u := range updates {
		if !u.Disabled {
			active = append(active, u.Project+" "+u.Version)
		}
	}
	for _, j := range jars {
		active = append(active, "jar "+j.SHA512+" "+j.File)
	}
	slices.Sort(active)
	sum := sha256.Sum256([]byte(strings.Join(append([]string{game, build}, active...), "\n")))
	return hex.EncodeToString(sum[:])
}

// UpdatePlan is what applying the updates would do.
func (d *daemon) UpdatePlan(ctx context.Context) (api.ChangePlan, error) {
	return d.changePlan(ctx, opUpdate, "", false)
}

// UpgradePlan is what changing the game to version would do.
func (d *daemon) UpgradePlan(ctx context.Context, version string, unstable bool) (api.ChangePlan, error) {
	return d.changePlan(ctx, opUpgrade, version, unstable)
}

func (d *daemon) changePlan(ctx context.Context, kind, to string, unstable bool) (api.ChangePlan, error) {
	if err := d.notChanging(); err != nil {
		return api.ChangePlan{}, err
	}
	job, plan, problems, err := d.planChange(ctx, kind, to, unstable)
	if err != nil {
		return api.ChangePlan{}, err
	}
	plan.Players = d.playersNow(runOf(d.sup.Snapshot()))
	plan.Problems, plan.Free = blocking(problems)
	plan.Unsaved = d.unsaved()
	plan.ID = planID(plan, job.combination)
	return plan, nil
}

// planID tells what plan says from anything else that a person could have agreed to: the
// SHA-256 of all of it but who plays and what blocks it, which change by themselves.
func planID(plan api.ChangePlan, combination string) string {
	plan.ID, plan.Players, plan.Problems, plan.Free = "", nil, nil, nil
	data, _ := json.Marshal(plan) // it has nothing that can fail
	sum := sha256.Sum256(append(data, combination...))
	return hex.EncodeToString(sum[:])
}

// agreedPlan is planChange for op, which it ends if the change cannot begin or, unless shown
// is empty, is not the one of the plan with that ID.
func (d *daemon) agreedPlan(op *operation, kind, to string, unstable bool, shown string) (changeJob, api.ChangePlan, error) {
	same := func(job changeJob, plan api.ChangePlan) error {
		if shown == "" {
			return nil
		}
		plan.Unsaved = d.unsaved() // as the plan shown has it
		if planID(plan, job.combination) != shown {
			return api.ErrPlanChanged
		}
		return nil
	}
	job, plan, problems, err := d.planChange(op.ctx, kind, to, unstable)
	if err == nil && len(problems) == 0 {
		err = same(job, plan)
	}
	return job, plan, d.checked(op, problems, err)
}

// The phases of state.Change, each noted before it begins.
const (
	changePreparing = "preparing"
	changeReplacing = "replacing"
	changeStarting  = "starting"
	changeConfirmed = "confirmed"
)

// changeWork is where a change downloads, installs and sets aside, on the server disk.
func (d *daemon) changeWork(id string) string { return filepath.Join(d.restoreWork(), "change-"+id) }

// ApplyUpdates goes on if the client leaves. It changes nothing unless every check passes,
// and never the game: that is for Upgrade.
func (d *daemon) ApplyUpdates(ctx context.Context, user string, r api.ApplyRequest, on func(api.Progress)) error {
	if r.Game != "" || r.DisableMissing {
		return api.Fail(http.StatusBadRequest, "update.not_the_game", cmp.Or(r.Game, "VERSION"))
	}
	op, err := d.ops.begin(opUpdate, asker{user: user, id: r.ID})
	if err != nil {
		return err
	}
	d.settleChange() // one whose save failed
	d.ops.progress(op, api.StepChecking, 0, 0)
	job, _, err := d.agreedPlan(op, opUpdate, "", false, r.Plan)
	if err != nil {
		return err
	}
	return d.stream(ctx, op, func(emit func(api.Progress)) (api.Progress, error) {
		return d.change(op, job, user, r.Now, emit)
	}, on)
}

// Upgrade changes the game to r.Version, only when r.Confirm repeats it, and goes on if
// the client leaves. Going down, the world stays as it is, and the progress warns of it.
func (d *daemon) Upgrade(ctx context.Context, user string, r api.UpgradeRequest, on func(api.Progress)) error {
	if r.Confirm != r.Version { // the game version never changes by itself
		return api.Fail(http.StatusBadRequest, "update.confirm_version", r.Version)
	}
	op, err := d.ops.begin(opUpgrade, asker{user: user, id: r.ID})
	if err != nil {
		return err
	}
	d.settleChange()
	d.ops.progress(op, api.StepChecking, 0, 0)
	job, plan, err := d.agreedPlan(op, opUpgrade, r.Version, r.Unstable, r.Plan)
	if err != nil {
		return err
	}
	return d.stream(ctx, op, func(emit func(api.Progress)) (api.Progress, error) {
		if plan.Down {
			emit(api.Progress{Warning: i18n.Message{Key: "update.down", Args: []string{job.from, job.to}}})
		}
		return d.change(op, job, user, r.Now, emit)
	}, on)
}

// startTimeout is how long a start may take: the owner's updates.start_timeout while a
// change starts, the supervisor's default otherwise.
func (d *daemon) startTimeout(first bool) time.Duration {
	if d.o.startTimeout > 0 {
		return d.o.startTimeout
	}
	if c := d.state.Get().Change; c != nil && c.Phase == changeStarting {
		return d.settings.current().Updates.StartTimeout
	}
	return supervisor.DefaultStartTimeout(first)
}

// worldFrom is the game version whose world a change that has started converts, or "".
func (d *daemon) worldFrom() string {
	if c := d.state.Get().Change; c != nil && (c.Phase == changeStarting || c.Phase == changeConfirmed) {
		return c.From
	}
	return ""
}

// change notes each phase before it begins, so that a cut is finished or undone.
// Until the files are replaced nothing has changed, and what ran runs
// again; a failure from then on leaves the Change to be rolled back.
func (d *daemon) change(op *operation, job changeJob, user string, now bool, emit func(api.Progress)) (api.Progress, error) {
	step := func(key string) { emit(api.Progress{Step: i18n.Message{Key: key}}) }
	c := state.Change{ID: api.NewID(), Kind: job.kind, User: user, At: d.o.now().UTC(), From: job.from, To: job.to, Combination: job.combination, Auto: op.auto}
	work := d.changeWork(c.ID)
	forget := func() {
		if e := d.dropChange(work); e != nil {
			d.log.Printf("cannot remove what the %s left: %s", job.kind, english(e))
		}
	}
	drop := func(err error) (api.Progress, error) { forget(); return api.Progress{}, err }
	installed, err := d.fetchChange(op, job, work, step)
	if err == nil && job.kind == opMods {
		err = job.same(job.news(work)) // now that the new jars can be read
	}
	if err != nil {
		d.noteCancel(op)
		return drop(err)
	}
	c.Phase = changePreparing
	d.changing.Store(&c.ID)
	defer d.changing.Store(nil)
	if err := d.saveChange(&c); err != nil {
		return drop(err)
	}
	if d.cut("change:prepared") {
		return api.Progress{}, errCut
	}
	running, err := d.stopFor(op, now, "update.stopping", emit)
	if err != nil {
		return drop(err)
	}
	again := func(err error) (api.Progress, error) { forget(); return d.relaunch(op, running, err) }
	var before backup.Info
	if !job.noBackup {
		if before, err = d.copyBackup(op, job.before, backup.BeforeChange, user, emit); err != nil {
			return again(err)
		}
	}
	if job.kind == opMods {
		if err := job.same(job.news(work)); err != nil {
			return again(err)
		}
	} else if err := d.fitsAfter(&job.before, before, "update.no_space", before.Content); err != nil {
		forget() // first: another try has the room of the downloads
		return d.relaunch(op, running, stays(before, cmp.Or(d.changeFits(&job), err)))
	}
	if d.cut("change:backed-up") {
		return api.Progress{}, errCut
	}
	c.Phase, c.Backup = changeReplacing, before.ID
	st := d.state.Get()
	var moves []state.Move
	if job.kind == opMods {
		moves = d.marked(d.moves(job, work))
		c.Moves, c.Applied, c.Ran = moves, job.applied, running
		c.Own = d.ownAdded(job.mods.Updates)
		c.ByChange = ownersOff(st.Updates.ByChange, job)
	} else {
		job.mods = d.present(job.addons, job.mods)
		c.Combination = combination(job.to, job.build, job.mods.Updates, job.staying) // what is really tried
		c.ByChange = byChange(st.Updates.ByChange, job.mods)
		moves = d.moves(job, work)
	}
	if err := d.ops.fix(op); err != nil {
		return again(err)
	}
	if err := d.saveChange(&c); err != nil {
		return again(err)
	}
	// From here on, a failure puts back the backup, or the jars that are set aside.
	undo := func(err error) (api.Progress, error) {
		if errors.Is(err, errCut) {
			return api.Progress{}, err
		}
		if errors.Is(err, errStaysForced) && c.Kind == opMods {
			return d.keepUnchecked(job, c, emit)
		}
		return d.rollback(op, c, err, emit)
	}
	if job.kind != opMods && !running { // or the next service would take that stop for one of now
		if err := d.endRun(op, time.Time{}); err != nil {
			return undo(err)
		}
	}
	d.ops.progress(op, api.StepReplacing, 0, 0)
	step("update.replacing")
	if err := d.replace(job, installed, moves); err != nil {
		return undo(err)
	}
	if job.kind == opMods {
		d.dropUploads(job.mods.Updates) // they are in place
	}
	if d.cut("change:replaced") {
		return api.Progress{}, errCut
	}
	c.Phase, c.Log = changeStarting, logMark(d.p.ServerDir)
	if err := d.saveChange(&c); err != nil {
		c.Phase = changeReplacing // its start has not begun
		return undo(err)
	}
	step("update.starting")
	if err := d.ignite(op); err != nil {
		return undo(err)
	}
	if d.cut("change:starting") {
		return api.Progress{}, errCut
	}
	if err := d.ready(op, false, failed); err != nil {
		return undo(err)
	}
	if d.cut("change:started") {
		return api.Progress{}, errCut
	}
	if err := d.confirmChange(&c, op); err != nil {
		return api.Progress{}, err
	}
	if d.cut("change:confirmed") {
		return api.Progress{}, errCut
	}
	d.startedBlamed(emit) // once what it applied is off the list
	d.ops.progress(op, api.StepConfirming, 0, 0)
	d.settleChange()
	d.recheck(op)
	return api.Progress{Step: changeDone(job, before.ID)}, nil
}

// keepUnchecked ends c, a change to mods whose start did not end because somebody forced a
// stop: its jars stay, and nothing is said against them.
func (d *daemon) keepUnchecked(job changeJob, c state.Change, emit func(api.Progress)) (api.Progress, error) {
	if err := d.confirmChange(&c, nil); err != nil { // nil: it says nothing of how long one takes
		return api.Progress{}, err
	}
	warn(emit, i18n.Message{Key: "mods.unchecked"})
	warn(emit, api.First(errStaysForced))
	return api.Progress{Step: changeDone(job, c.Backup)}, nil
}

func changeDone(job changeJob, backup string) i18n.Message {
	switch {
	case job.kind != opMods:
		return i18n.Message{Key: "update.done", Args: []string{backup}}
	case backup == "":
		return i18n.Message{Key: "mods.done"}
	}
	return i18n.Message{Key: "mods.backed_up.done", Args: []string{backup}}
}

// confirmChange notes that c started, in the history too: it is never undone from then
// on. op is the change, or nil when the service finishes one that it found.
func (d *daemon) confirmChange(c *state.Change, op *operation) error {
	c.Phase = changeConfirmed
	e := state.Event{At: d.o.now(), User: c.User, Action: c.Kind, Detail: c.Backup}
	if c.Kind == opMods {
		e.Detail = i18n.Clip(namesOf(c.Applied), maxDetail)
	}
	var took time.Duration
	if op != nil {
		took = d.ops.took(op)
	}
	err := d.forgetUpdates(func(s *state.State) { // found for the files of before
		if s.Change == nil || s.Change.ID != c.ID { // ended meanwhile
			return
		}
		s.Change.Phase = c.Phase // the rest as it is now: c may be from before something else was noted
		s.Updates.ByChange = slices.Clone(s.Change.ByChange)
		s.Updates.Known = withOwn(s.Updates.Known, s.Change.Own)
		s.ModsFailed = nil
		s.Record(e)
		if op != nil {
			timed(s, op, took)
		}
	})
	if err != nil {
		return cannotUse(statePath(d.p), err)
	}
	d.logEvent(c.User, e.Action, e.Detail) // once it is saved, as it may be tried again

	// A change to mods is never undone from here on, so the jars of before go.
	if c.Kind == opMods {
		d.remove(d.changeWork(c.ID))
	}
	return nil
}

// unnoted is the change in saved that started but could not be noted, or nil: Minecraft
// runs with its files, and no operation goes on (idle).
func unnoted(saved state.State, phase supervisor.Phase, idle bool) *state.Change {
	if c := saved.Change; c != nil && c.Phase == changeStarting && idle && phase == supervisor.Running {
		return c
	}
	return nil
}

// noteStarted tries once to note a change that is unnoted: the next start of the service
// may not find in latest.log that it started, and would undo it. The status says that it
// fails, and not the log, at every look.
func (d *daemon) noteStarted() {
	idle := d.ops.current() == ""
	c := unnoted(d.state.Get(), d.sup.Snapshot().Phase, idle)
	if c == nil || d.confirmChange(c, nil) != nil {
		return
	}
	d.log.Printf("the %s that could not be noted when it started is noted now", c.Kind)
	d.background("change", d.settleChange)
}

// saveChange refuses when the journal cannot be synced: after a crash, it is what lets
// the service finish or undo the change.
func (d *daemon) saveChange(c *state.Change) error {
	if err := d.state.Update(func(s *state.State) { s.Change = c }); err != nil {
		return cannotUse(statePath(d.p), err)
	}
	return nil
}

// dropChange removes the work of a change that has not touched the server, which may be
// what fills the disk, and then forgets it.
func (d *daemon) dropChange(work string) error {
	err := os.RemoveAll(work)
	if err != nil {
		err = cannotUse(work, err)
	}
	if e := d.state.Update(func(s *state.State) { s.Change = nil }); e != nil {
		return cannotUse(statePath(d.p), e)
	}
	return err
}

// sized is how many bytes job downloads, without the files whose size is not known before,
// as Fabric's launcher, which is small.
func (job *changeJob) sized() (n int64) {
	for _, u := range job.mods.Updates {
		if _, here := job.kept[u.To.SHA512]; u.To.Name != "" && !here {
			n += u.To.Size
		}
	}
	if job.release != nil {
		for _, f := range job.release.Files {
			n += f.Size
		}
	}
	return n
}

// fetchChange downloads the new mods into new/, or links there the jars sent, and installs the
// new loader, if any, in install/, returning its manifest, and makes it all durable. Nothing of
// the server changes.
func (d *daemon) fetchChange(op *operation, job changeJob, work string, step func(string)) (installed instance.Manifest, err error) {
	news := job.news(work)
	if err := os.MkdirAll(d.restoreWork(), 0o750); err != nil {
		return installed, cannotUse(d.restoreWork(), err)
	}
	for _, dir := range []string{work, news} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return installed, cannotUse(dir, err)
		}
	}
	written, err := os.Open(work) // before the first write: see fsutil.SyncTree
	if err != nil {
		return installed, cannotUse(work, err)
	}
	defer written.Close()
	done, total := int64(0), job.sized()
	d.ops.progress(op, api.StepDownloading, 0, total)
	ctx := fetch.Counting(op.ctx, func(n int64) {
		done += n
		d.ops.progress(op, api.StepDownloading, done, total)
	})
	switch {
	case job.downloads > 0 && job.kind == opMods:
		step("mods.downloading")
	case job.downloads > 0:
		step("update.downloading")
	}
	// The disk's reserve is looked at before each download and after the last.
	for _, u := range job.mods.Updates {
		if u.To.Name == "" { // the former is enabled again as it is
			continue
		}
		if err := job.guard.check(); err != nil {
			return installed, err
		}
		if job.kind == opMods && d.linkUpload(u.To.SHA512, job.newJar(work, u.To)) {
			continue
		}
		if job.kind == opMods && u.Project == "" { // a jar sent, which is not kept any more
			return installed, api.Fail(http.StatusNotFound, "mods.upload_gone", logs.Sanitize(u.To.Name))
		}
		if err := d.o.modrinth.Download(ctx, u.To, job.newJar(work, u.To)); err != nil {
			return installed, err
		}
	}
	if err := d.unreadableNew(job, news); err != nil {
		return installed, err
	}
	if r := job.release; r != nil {
		l, err := d.o.loaders.Get(r.Loader)
		if err == nil {
			err = job.guard.check()
		}
		if err == nil {
			installed, err = d.o.loaders.Install(ctx, filepath.Join(work, "install"), l, *r, nil)
		}
		if err != nil {
			return installed, err
		}
		installed.Install = job.installed.Install // the server that the setup placed
		// The game stays a test version with a stable build of the loader.
		installed.Unstable = installed.Unstable || job.installed.Unstable && job.to == job.from
	}
	if err := job.guard.check(); err != nil {
		return installed, err
	}
	sync := d.o.syncTree
	if sync == nil {
		sync = fsutil.SyncTree
	}
	if err := sync(written); err != nil {
		return installed, cannotUse(work, err)
	}
	return installed, nil
}

// unreadableNew fails if a jar of a mods change that is new to the server cannot be read
// whole: what it hides may stop the server.
func (d *daemon) unreadableNew(job changeJob, news string) error {
	if job.kind != opMods {
		return nil
	}
	said := d.downloaded(news)
	for _, u := range job.mods.Updates {
		if (u.Added || u.Jar == "") && said[u.To.SHA512].Partial {
			return api.Fail(http.StatusConflict, "mods.unreadable_new", u.Name)
		}
	}
	return nil
}

// present is p without what it does to jars that are gone since it was made, which
// stay gone: their updates are left out.
func (d *daemon) present(addons string, p mods.Plan) mods.Plan {
	there := func(file string) bool {
		_, err := os.Lstat(filepath.Join(d.p.ServerDir, addons, file))
		if errors.Is(err, fs.ErrNotExist) {
			d.log.Printf("%s is gone, so its update is left out", logs.Sanitize(file))
			return false
		}
		return true
	}
	updates := slices.DeleteFunc(slices.Clone(p.Updates), func(u mods.Update) bool { return u.Jar != "" && !there(u.Jar) })
	if len(updates) < len(p.Updates) {
		updates = withoutOrphans(updates)
	}
	p.Updates = updates
	p.Off = slices.DeleteFunc(slices.Clone(p.Off), func(o mods.Off) bool { return !there(o.File) })
	return p
}

// withoutOrphans is updates without the new dependencies that none of the others needs.
func withoutOrphans(updates []mods.Update) []mods.Update {
	needed := map[string]bool{}
	for _, u := range updates {
		for _, n := range u.Needs {
			needed[n] = true
		}
	}
	return slices.DeleteFunc(updates, func(u mods.Update) bool { return u.Dependency && !needed[u.Project] })
}

// moves are those that put job in place, in order, by their paths in the server folder: the
// jars that change or go are set aside in old/ of work, and the new ones placed, the disabled ones
// as .disabled; with a new release, the same for the launcher and, if the game changes, its jar.
func (d *daemon) moves(job changeJob, work string) (moves []state.Move) {
	work = strings.TrimPrefix(work, filepath.Clean(d.p.ServerDir)+string(filepath.Separator))
	hashes := map[string]string{}
	for _, j := range job.jars {
		hashes[filepath.Join(job.addons, j.File)] = j.SHA512
	}
	add := func(from, to string) { moves = append(moves, state.Move{From: from, To: to, SHA512: hashes[from]}) }
	aside := func(rel string) { add(rel, filepath.Join(work, "old", rel)) }
	addon := func(name string) string { return filepath.Join(job.addons, name) }
	for _, u := range job.mods.Updates {
		if u.Jar != "" && u.To.Name != "" {
			aside(addon(u.Jar))
		}
	}
	for _, o := range job.mods.Removed {
		aside(addon(o.File))
	}
	for _, o := range job.mods.Off {
		add(addon(o.File), addon(o.File+".disabled"))
	}
	enable := func(jar string) { add(addon(jar), addon(strings.TrimSuffix(jar, ".disabled"))) }
	for _, on := range job.mods.Enabled {
		if !slices.ContainsFunc(job.mods.Updates, func(u mods.Update) bool { return u.Jar == on.File }) {
			enable(on.File)
		}
	}
	for _, u := range job.mods.Updates {
		if u.To.Name == "" {
			enable(u.Jar)
			continue
		}
		from, to := job.newJar(work, u.To), u.To.Name
		if u.Disabled {
			to += ".disabled"
		}
		hashes[from] = u.To.SHA512
		add(from, addon(to))
	}
	r := job.release
	if r == nil {
		return moves
	}
	launcher, game := instance.LaunchJar(job.installed), filepath.ToSlash(instance.GameJar("", job.installed))
	jars := []string{launcher}
	if job.to != job.from && game != launcher {
		jars = append(jars, game)
	}
	for _, jar := range jars {
		// Paper downloads its game jar again, and a server may lack it.
		if _, err := os.Lstat(filepath.Join(d.p.ServerDir, jar)); !errors.Is(err, fs.ErrNotExist) {
			aside(jar)
		}
	}
	for _, f := range r.Files {
		if !f.Game || job.to != job.from { // the same game keeps its jar
			add(filepath.Join(work, "install", f.Path), f.Path)
		}
	}
	return moves
}

// replace does moves and, with a new release, writes the manifest last. A cut after the nth
// move is change:replacing:n.
func (d *daemon) replace(job changeJob, installed instance.Manifest, moves []state.Move) error {
	for i, m := range moves {
		if err := moveNew(filepath.Join(d.p.ServerDir, m.From), filepath.Join(d.p.ServerDir, m.To)); err != nil {
			return err
		}
		if d.cut("change:replacing:" + strconv.Itoa(i+1)) {
			return errCut
		}
	}
	if job.release == nil {
		return nil
	}
	return instance.WriteManifest(d.p.ServerDir, installed)
}

// moveNew moves the file from to to, making its folder, and fails if to is there.
func moveNew(from, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return cannotUse(filepath.Dir(to), err)
	}
	if err := fsutil.RenameNew(from, to); err != nil {
		return cannotUse(to, err)
	}
	for _, dir := range []string{filepath.Dir(to), filepath.Dir(from)} {
		if err := fsutil.SyncDir(dir); err != nil {
			return cannotUse(dir, err)
		}
	}
	return nil
}

// byChange is list without the jars that p enables again, with those it turns off, and with
// the new names of those that it updates and leaves off.
func byChange(list []string, p mods.Plan) []string {
	for _, u := range p.Updates {
		if i := slices.Index(list, strings.TrimSuffix(u.Jar, ".disabled")); i >= 0 && u.Disabled {
			list[i] = u.To.Name
		}
		if u.Reenable {
			list = slices.DeleteFunc(list, func(f string) bool { return f == strings.TrimSuffix(u.Jar, ".disabled") })
		}
	}
	for _, o := range p.Off {
		if !slices.Contains(list, o.File) {
			list = append(list, o.File)
		}
	}
	return list
}

// active are the names in the folder of mods or plugins, those of the jars in use among
// them; none if it cannot be read.
func (d *daemon) active() (names []string) {
	dir := d.addonsDir()
	if dir == "" {
		return nil
	}
	entries, _ := os.ReadDir(filepath.Join(d.p.ServerDir, dir))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// turnedOff is list, jars that a change turned off, without those that are active: if one
// is off later, its owner did it.
func turnedOff(list, active []string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(f string) bool { return slices.Contains(active, f) })
}

// noteActive keeps in Updates.ByChange only what is still off. Not while a change replaces
// the files, which are not its owner's doing and may be undone.
func noteActive(s *state.State, active []string) {
	if c := s.Change; c == nil || c.Phase == changePreparing || c.Phase == changeConfirmed {
		s.Updates.ByChange = turnedOff(s.Updates.ByChange, active)
	}
}

// logMark is markOf latest.log.
func logMark(server string) state.LogMark {
	return markOf(filepath.Join(server, "logs", "latest.log"))
}

// markOf tells the file at path as it is now from one that takes its place; zero if there
// is none.
func markOf(path string) state.LogMark {
	fi, err := os.Lstat(path)
	if err != nil {
		return state.LogMark{}
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return state.LogMark{}
	}
	return state.LogMark{Inode: uint64(st.Ino), MTime: fi.ModTime().UnixNano()}
}

// settleChange saves the world of a confirmed change, then forgets the change and its
// work, once however many ask. It needs Minecraft
// running: if it does not save, the change stays confirmed, to be settled at its next
// start or before the next change. One whose operation ended while it prepared, and could
// not be forgotten then, is forgotten now.
func (d *daemon) settleChange() {
	d.changeMu.Lock()
	defer d.changeMu.Unlock()
	c := d.state.Get().Change
	if c != nil && c.Phase == changePreparing {
		if id := d.changing.Load(); id != nil && *id == c.ID {
			return
		}
		if err := d.dropChange(d.changeWork(c.ID)); err != nil {
			d.log.Printf("cannot forget the %s that ended before it changed the server: %s", c.Kind, english(err))
		}
		return
	}
	if c == nil || c.Phase != changeConfirmed || d.sup.Snapshot().Phase != supervisor.Running {
		return
	}
	ctx := d.ops.base
	err := d.holdConsole(ctx, cmp.Or(d.o.saveWait, saveWait))
	if err == nil {
		err = d.flush(ctx)
		d.letConsole()
	}
	if err != nil {
		d.log.Printf("the change is in place, but Minecraft did not save after it: %s", english(err))
		return
	}
	d.remove(d.changeWork(c.ID))
	if err := d.state.Update(func(s *state.State) { s.Change = nil }); err != nil {
		d.log.Printf("cannot note the end of the change: %v", err)
		return
	}
	if c.Backup != "" {
		d.prune(c.Backup)
	}
}

// remove removes what a change left in path, or says in the log why it cannot.
func (d *daemon) remove(path string) {
	if err := os.RemoveAll(path); err != nil {
		d.log.Printf("cannot remove what a change left: %s", english(cannotUse(path, err)))
	}
}

// recheck looks for updates again once op has ended: the server has other files.
func (d *daemon) recheck(op *operation) {
	d.background("updates", func() {
		<-op.done
		d.lookAfter.Store(true) // a check of a mod that holds the lock looks once it ends
		d.checkUpdates(d.ops.base)
	})
}
