// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// The phases of state.Restore, each noted before it begins.
const (
	phaseExtracting = "extracting"
	phaseSwapping   = "swapping"
	phaseStarting   = "starting"
	phaseRan        = "ran" // Minecraft has run: what was set aside is being removed
)

// errCut ends a restore where options.cut says, as if the service had died there.
var errCut = errors.New("cut short")

func (d *daemon) cut(step string) bool { return d.o.cut != nil && d.o.cut(step) }

// A restore works in the server folder, on its disk, so that placing the backup is renames.
func (d *daemon) restoreWork() string          { return filepath.Join(d.p.ServerDir, ".mcsctl") }
func (d *daemon) extracted(id string) string   { return filepath.Join(d.restoreWork(), "restore-"+id) }
func (d *daemon) setAsideDir(id string) string { return d.extracted(id) + "-old" }

// restoreJob is a restore that has passed what can be checked before anything stops.
type restoreJob struct {
	store   backup.Store
	info    backup.Info
	content int64 // the most that ExtractWith writes
	server  bool  // there is one, to stop
	ran     bool  // Minecraft ran, and runs again if the backup is not placed
	first   bool  // there is a server and it is backed up first, as before says
	before  backupPlan
	guard   *roomGuard // of the server disk, while extracting
}

// planRestore checks everything but the room, which restoreRoom does, before anything
// stops. err means there is no plan; problems block the restore. With read the
// archive is read whole, and read is told how far; else the ficha stands for it.
func (d *daemon) planRestore(ctx context.Context, id string, read backup.Progress) (job restoreJob, plan api.RestorePlan, problems []error, err error) {
	dir, folder := d.backupFolder(false)
	d.noteFolder(dir, folder)
	if err := d.trustedFolder(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return job, plan, nil, err
	}
	job.store = d.store(dir)
	if job.info, err = job.store.Get(id); err != nil {
		if folder != nil {
			return job, plan, nil, folder
		}
		return job, plan, nil, backupError(err)
	}
	plan.Backup = job.info
	setup, m, err := d.setupState()
	switch {
	case err != nil:
		return job, plan, nil, err
	case setup == api.SetupForeign, setup == api.SetupInterrupted: // never over files of others
		return job, plan, nil, i18n.NewError(instance.ErrNotEmpty, "loader.not_empty", d.p.ServerDir)
	}
	job.server = setup != api.SetupNew
	if job.server {
		if m.GameVersion != "" {
			world, _ := instance.Property(d.p.ServerDir, "level-name")
			plan.Current = &api.Found{Loader: m.Loader, GameVersion: m.GameVersion, World: world}
		}
		if m.GameVersion != job.info.GameVersion || m.Loader != job.info.Loader {
			plan.Confirm = job.info.GameVersion
		}
	}
	if read != nil {
		v, err := backup.Check(ctx, job.store.Path(id), job.info, read)
		if ctx.Err() != nil {
			return job, plan, nil, ctx.Err()
		}
		if err != nil {
			problems = append(problems, unrestorable(err))
		}
		job.content = v.Content
	} else {
		if err := job.store.Sized(id); err != nil {
			problems = append(problems, unrestorable(err))
		}
		job.content = job.info.Content
	}
	if _, err := os.Lstat(d.setAsideDir(id)); !errors.Is(err, fs.ErrNotExist) {
		problems = append(problems, api.Fail(http.StatusConflict, "backup.restore_leftover", d.setAsideDir(id)))
	}
	if err := d.unfinishedRestore(); err != nil {
		problems = append(problems, err)
	}
	if job.server {
		if err := d.unmovable(); err != nil {
			problems = append(problems, err)
		}
	} else if err := d.unfinishedDeletion(); err != nil {
		problems = append(problems, err)
	}
	return job, plan, problems, nil
}

// unrestorable is a problem of the archive itself, which is a conflict.
func unrestorable(err error) error {
	if e, ok := errors.AsType[*backup.Error](err); ok && e.Msg.Key != "backup.cannot_read" {
		return &detailed{err: &api.Error{Code: http.StatusConflict, Msgs: []i18n.Message{e.Msg}}, detail: e.Detail()}
	}
	return err
}

// unmovable is the first entry of the server folder that cannot be set aside, so that
// placing the backup never stops halfway: moving a folder elsewhere writes in it, and
// nothing moves to another disk or off a mount point.
func (d *daemon) unmovable() error {
	if err := unix.Access(d.p.ServerDir, unix.W_OK); err != nil {
		return cannotUse(d.p.ServerDir, err)
	}
	entries, err := os.ReadDir(d.p.ServerDir)
	if err != nil {
		return cannotUse(d.p.ServerDir, err)
	}
	paths := []string{d.restoreWork()}
	for _, e := range entries {
		if slices.Contains(backup.Excluded, e.Name()) {
			continue
		}
		path := filepath.Join(d.p.ServerDir, e.Name())
		if e.IsDir() {
			if err := unix.Access(path, unix.W_OK); err != nil {
				return cannotUse(path, err)
			}
		}
		paths = append(paths, path)
	}
	return onDiskOf(d.p.ServerDir, paths...)
}

// onDiskOf fails with the first of paths that is on another device than dir; one that
// is not there is not.
func onDiskOf(dir string, paths ...string) error {
	disk, err := identify(dir)
	if err != nil {
		return cannotUse(dir, err)
	}
	for _, path := range paths {
		fi, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return cannotUse(path, err)
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || uint64(st.Dev) != disk.Dev {
			return cannotUse(path, syscall.EXDEV)
		}
	}
	return nil
}

// restoreRoom plans the backup before, if first and there is a server, and checks the room
// on the server disk for what is extracted, and for that backup too if both are on one
// disk. Old backups that would make room are offered, never the one restored.
func (d *daemon) restoreRoom(ctx context.Context, job *restoreJob, first bool) (err error) {
	job.first = first && job.server
	if job.first {
		if job.before, err = d.planBackup(ctx, job.info.ID); err != nil {
			return err
		}
	}
	return d.restoreFits(job)
}

// restoreFits is restoreRoom once the backup before is planned.
func (d *daemon) restoreFits(job *restoreJob) (err error) {
	need := job.content
	var offer *backup.Store
	if sameDisk(job.store.Dir, d.p.ServerDir) {
		offer = &job.store
		if job.first {
			need += job.before.archive + backup.Margin
		}
	}
	job.guard, err = d.room("backup.no_space_restore", d.p.ServerDir, need, offer, job.info.ID)
	return err
}

// fitsAfter checks that size bytes still fit on the server disk after the backup that p
// planned, which may be larger than its estimate. p then says what another try needs.
func (d *daemon) fitsAfter(p *backupPlan, made backup.Info, key string, size int64) error {
	if !sameDisk(p.store.Dir, d.p.ServerDir) {
		return nil
	}
	p.content = made.Content
	p.archive, p.from = p.store.ArchiveSize(made.Content)
	_, err := d.room(key, d.p.ServerDir, size, nil)
	return err
}

// stays is err, which also says that the backup made is not deleted.
func stays(made backup.Info, err error) error {
	e := &api.Error{Code: http.StatusConflict, Msgs: append(slices.Clone(api.Messages(err)), i18n.Message{Key: "backup.stays", Args: []string{made.ID}})}
	if low, ok := errors.AsType[*api.Error](err); ok {
		e.Free = low.Free
	}
	return e
}

// sameDisk reports whether a and b are on one disk; a may not be there yet.
func sameDisk(a, b string) bool {
	x, err := identify(a)
	if errors.Is(err, fs.ErrNotExist) {
		x, err = identify(filepath.Dir(a))
	}
	if err != nil {
		return false
	}
	y, err := identify(b)
	return err == nil && x.Dev == y.Dev
}

func (d *daemon) RestorePlan(ctx context.Context, id string) (api.RestorePlan, error) {
	job, plan, problems, err := d.planRestore(ctx, id, nil)
	if err != nil {
		return api.RestorePlan{}, err
	}
	plan.Players = d.playersNow(runOf(d.sup.Snapshot()))
	plan.Unsaved = d.unsaved()
	check := func(first bool) (msgs []i18n.Message, free *api.FreeOffer) {
		if err := d.restoreRoom(ctx, &job, first); err != nil {
			return blocking(append(slices.Clip(problems), err))
		}
		return blocking(problems)
	}
	plan.Problems, plan.Free = check(true)
	if job.server {
		plan.NoBackup = &api.BackupPlan{}
		plan.NoBackup.Problems, plan.NoBackup.Free = check(false)
	}
	return plan, nil
}

// blocking is what a plan says of its problems, and the first offer of room among them.
func blocking(problems []error) (msgs []i18n.Message, free *api.FreeOffer) {
	for _, p := range problems {
		msgs = append(msgs, api.Messages(p)...)
		if e, ok := errors.AsType[*api.Error](p); ok && free == nil {
			free = e.Free
		}
	}
	return msgs, free
}

// Restore goes on if the client leaves. It changes nothing unless every check passes.
func (d *daemon) Restore(ctx context.Context, user string, r api.RestoreRequest, on func(api.Progress)) error {
	op, err := d.ops.begin(opRestore, asker{user: user, id: r.ID})
	if err != nil {
		return err
	}
	d.ops.progress(op, api.StepChecking, 0, 0)
	job, plan, problems, err := d.planRestore(op.ctx, r.Backup, d.checking(op))
	if err == nil && len(problems) == 0 && plan.Confirm != "" && r.Confirm != plan.Confirm { // the game version never changes by itself
		err = api.Fail(http.StatusConflict, "backup.confirm_version", plan.Confirm)
	}
	if err == nil && len(problems) == 0 {
		err = d.restoreRoom(op.ctx, &job, !r.NoBackup)
	}
	if err = d.checked(op, problems, err); err != nil {
		return err
	}
	return d.stream(ctx, op, func(emit func(api.Progress)) (api.Progress, error) {
		return d.restore(op, job, user, r.Now, emit)
	}, on)
}

// checked is err, or the first problem if there is none, and it ends op when there is one.
func (d *daemon) checked(op *operation, problems []error, err error) error {
	if err == nil && len(problems) > 0 {
		err = problems[0]
	}
	if err != nil {
		err = d.outcome(op, err)
		d.ops.end(op)
	}
	return err
}

// unfinishedRestore refuses while a restore is cut halfway, which the next start finishes.
func (d *daemon) unfinishedRestore() error {
	if r := d.state.Get().Restore; r != nil && r.Phase == phaseSwapping {
		return api.Fail(http.StatusConflict, "backup.restore_unfinished")
	}
	return nil
}

// restore follows D4: a cut anywhere leaves what finishRestore finishes or undoes.
func (d *daemon) restore(op *operation, job restoreJob, user string, now bool, emit func(api.Progress)) (api.Progress, error) {
	id := job.info.ID
	var running bool
	var err error
	if job.server {
		running, err = d.stopFor(op, now, "daemon.restore.stopping", emit)
	} else {
		err = d.ops.commit(op)
	}
	if err != nil {
		return api.Progress{}, err
	}
	if d.cut("stopped") {
		return api.Progress{}, errCut
	}
	var before backup.Info
	if job.first {
		if before, err = d.copyBackup(op, job.before, backup.BeforeRestore, user, emit); err != nil {
			return d.relaunch(op, running, err)
		}
		if err := d.fitsAfter(&job.before, before, "backup.no_space_restore", job.content); err != nil {
			return d.relaunch(op, running, stays(before, cmp.Or(d.restoreFits(&job), err)))
		}
	}
	if d.cut("backed-up") {
		return api.Progress{}, errCut
	}
	job.ran = running
	done, err := d.putBack(op, job, state.Restore{Backup: id, Before: before.ID, Unsaved: job.server && !job.first, User: user, At: d.o.now()}, emit)
	if leftStopped(err) { // it is in place all the same
		warn(emit, api.First(err))
		return restoreDone(id), nil
	}
	return done, err
}

func restoreDone(id string) api.Progress {
	return api.Progress{Step: i18n.Message{Key: "daemon.restore.done", Args: []string{id}}}
}

// putBack extracts the backup of job and puts it in place of the server, which must be
// stopped, and starts it. Until the backup is being placed nothing has changed, and
// Minecraft runs again if job.ran.
func (d *daemon) putBack(op *operation, job restoreJob, r state.Restore, emit func(api.Progress)) (api.Progress, error) {
	step := func(key string) { emit(api.Progress{Step: i18n.Message{Key: key}}) }
	id := job.info.ID
	again := func(err error) (api.Progress, error) { return d.relaunch(op, job.ran, err) }
	r.Phase, r.ByChange = phaseExtracting, job.info.ByChange
	if prev := d.state.Get().Restore; prev != nil && (prev.Phase == phaseStarting || prev.Phase == phaseRan) {
		r.Kept = prev
	}
	undo := func(err error) (api.Progress, error) {
		if e := d.dropRestore(r); e != nil {
			d.log.Printf("cannot remove what the restore extracted: %s", english(e))
		}
		return again(err)
	}
	if err := d.beginExtracting(r); err != nil {
		return undo(err)
	}
	d.ops.progress(op, api.StepExtracting, 0, job.content)
	step("daemon.restore.extracting")
	err := backup.ExtractWith(op.ctx, job.store.Path(id), d.extracted(id), job.content,
		func(done, total int64) { d.ops.progress(op, api.StepExtracting, done, total) },
		backup.Disk{SHA256: job.info.SHA256, Wrap: d.extractWrap(job.guard), Sync: d.o.syncTree, Syncing: func() {
			d.ops.progress(op, api.StepSyncing, 0, 0)
			step("daemon.restore.syncing")
		}})
	if errors.Is(err, errCut) {
		return api.Progress{}, err
	}
	err = plainLow(err)
	if err == nil {
		err = sameGame(d.extracted(id), job.info)
	}
	if err == nil && d.cut("extracted") {
		return api.Progress{}, errCut
	}
	if err == nil {
		err = d.prepareMaintenance(id, emit)
	}
	if errors.Is(err, errCut) {
		return api.Progress{}, err
	}
	if err == nil {
		r.Phase = phaseSwapping
		r.Names, r.Aside, err = d.toSwap(d.extracted(id))
	}
	if err == nil {
		err = d.ops.fix(op)
	}
	if err == nil {
		err = d.saveRestore(&r)
	}
	if err != nil {
		return undo(err)
	}
	d.ops.progress(op, api.StepSwapping, 0, 0)
	step("daemon.restore.swapping")
	if err := d.swap(r, d.cut); err != nil {
		if errors.Is(err, errCut) {
			return api.Progress{}, err
		}
		if e := d.unswap(r); e != nil { // finished or undone when the service starts again
			d.log.Printf("cannot put the server back as it was: %s", english(e))
			return api.Progress{}, err
		}
		return undo(err)
	}
	if err := d.placed(r); err != nil {
		return api.Progress{}, err
	}
	d.lookForKept()
	if d.cut("starting") {
		return api.Progress{}, errCut
	}
	step("daemon.restore.starting")
	if err := d.launch(op, true, failed); err != nil {
		for _, kept := range d.keptOld(&r) { // it does not go back by itself
			emit(api.Progress{Warning: kept})
		}
		return api.Progress{}, err
	}
	if d.cut("started") {
		return api.Progress{}, errCut
	}
	d.restored()
	return restoreDone(id), nil
}

// stopFor warns the players and stops Minecraft for op, if it runs; else op only commits.
// ran is whether it ran, so that it is started again if op fails.
func (d *daemon) stopFor(op *operation, now bool, key string, emit func(api.Progress)) (ran bool, err error) {
	if phase := d.sup.Snapshot().Phase; phase == supervisor.Stopped || phase == supervisor.Failed {
		return false, d.ops.commit(op)
	}
	if err := d.warnPlayers(op, now); err != nil {
		return false, err
	}
	d.ops.progress(op, api.StepStopping, 0, 0)
	emit(api.Progress{Step: i18n.Message{Key: key}})
	return true, d.halt(op.ctx)
}

// relaunch starts Minecraft again after op failed with err, if it ran before and op does not
// leave it stopped.
func (d *daemon) relaunch(op *operation, ran bool, err error) (api.Progress, error) {
	if ran && op.ctx.Err() == nil {
		if err := d.launch(op, true, failed); err != nil && !leftStopped(err) {
			d.log.Printf("cannot start Minecraft again after a %s failed: %s", op.name, english(err))
		}
	}
	if stays := d.ops.staysStopped(op); ran && stays != nil {
		e := api.Error{Code: http.StatusConflict}
		if known, ok := errors.AsType[*api.Error](err); ok {
			e = *known
		}
		e.Msgs = append(slices.Clone(api.Messages(err)), api.First(stays))
		err = &e
	}
	return api.Progress{}, err
}

// failed ends the wait for a start at its first problem, but a slow one: the start goes on
// by itself.
func failed(m i18n.Message) bool { return m.Key != "supervisor.slow_start" }

// extractWrap is how each extracted file is written: guarded, and for tests, maybe cut.
func (d *daemon) extractWrap(guard *roomGuard) func(io.Writer) io.Writer {
	cut := sync.OnceValue(func() bool { return d.cut("extracting") })
	return func(w io.Writer) io.Writer {
		if d.o.extractWrap != nil {
			w = d.o.extractWrap(w)
		}
		w = guard.wrap(w)
		if d.o.cut != nil {
			w = cutAfter{w, cut}
		}
		return w
	}
}

type cutAfter struct {
	w   io.Writer
	cut func() bool
}

func (c cutAfter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if err == nil && c.cut() {
		err = errCut
	}
	return n, err
}

// sameGame refuses what was extracted unless it is of the game of the ficha, which is
// what the person confirmed.
func sameGame(dir string, info backup.Info) error {
	m, err := instance.ReadManifest(dir)
	if err != nil || m.Loader != info.Loader || m.GameVersion != info.GameVersion {
		return api.Fail(http.StatusConflict, "backup.corrupt", info.ID+".tar.gz")
	}
	return nil
}

// saveRestore refuses when the record cannot be synced: after a crash, it is what lets the
// service finish or undo the restore.
func (d *daemon) saveRestore(r *state.Restore) error {
	if err := d.state.Update(func(s *state.State) { s.Restore = r }); err != nil {
		return cannotUse(statePath(d.p), err)
	}
	return nil
}

// beginExtracting notes the phase and makes the empty folder to extract to. Nothing that
// removes what restores leave runs in between.
func (d *daemon) beginExtracting(r state.Restore) error {
	d.restoreMu.Lock()
	defer d.restoreMu.Unlock()
	if err := d.saveRestore(&r); err != nil {
		return err
	}
	dir := d.extracted(r.Backup)
	// The server folder may be made here: it is not one that Minecraft wrote.
	d.folderMu.Lock()
	defer d.folderMu.Unlock()
	defer d.server.forget()
	if err := os.MkdirAll(d.restoreWork(), 0o750); err != nil {
		return cannotUse(d.restoreWork(), err)
	}
	if err := os.RemoveAll(dir); err != nil { // of an earlier attempt
		return cannotUse(dir, err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return cannotUse(dir, err)
	}
	return nil
}

// toSwap is what the backup has at the top, and what the server has that it does not.
func (d *daemon) toSwap(from string) (names, aside []string, err error) {
	backed, err := os.ReadDir(from)
	if err != nil {
		return nil, nil, cannotUse(from, err)
	}
	for _, e := range backed {
		names = append(names, e.Name())
	}
	there, err := os.ReadDir(d.p.ServerDir)
	if err != nil {
		return nil, nil, cannotUse(d.p.ServerDir, err)
	}
	for _, e := range there {
		if !slices.Contains(backup.Excluded, e.Name()) && !instance.Unused(d.p.ServerDir, e) && !slices.Contains(names, e.Name()) {
			aside = append(aside, e.Name())
		}
	}
	return names, aside, nil
}

// swap sets aside what the backup does not have, and then, for each entry of the backup,
// what is in its place, and puts it there. Done again after a cut, it goes on where it
// was: an entry still in the extracted folder has not been placed.
func (d *daemon) swap(r state.Restore, cut func(string) bool) error {
	d.folderMu.Lock()
	defer d.folderMu.Unlock()
	defer d.server.forget() // the folder is the same, with other files
	from, aside := d.extracted(r.Backup), d.setAsideDir(r.Backup)
	if err := os.MkdirAll(aside, 0o700); err != nil {
		return cannotUse(aside, err)
	}
	n := 0
	done := func() bool { n++; return cut != nil && cut("swapping:"+strconv.Itoa(n)) }
	server := func(name string) string { return filepath.Join(d.p.ServerDir, name) }
	for _, name := range r.Aside {
		if _, err := d.moveIfThere(server(name), filepath.Join(aside, name)); err != nil {
			return err
		}
		if done() {
			return errCut
		}
	}
	for _, name := range r.Names {
		if _, err := os.Lstat(filepath.Join(from, name)); err == nil {
			moved, err := d.moveIfThere(server(name), filepath.Join(aside, name))
			if err != nil {
				return err
			}
			if moved && cut != nil && cut("aside:"+strconv.Itoa(n+1)) {
				return errCut
			}
			if _, err := d.moveIfThere(filepath.Join(from, name), server(name)); err != nil {
				return err
			}
		}
		if done() {
			return errCut
		}
	}
	return nil
}

// unswap puts back what swap moved, deduced from what there is: the server as it was.
func (d *daemon) unswap(r state.Restore) error {
	if err := d.returnMaintenance(r.Backup); err != nil {
		return err
	}
	d.folderMu.Lock()
	defer d.folderMu.Unlock()
	defer d.server.forget()
	from, aside := d.extracted(r.Backup), d.setAsideDir(r.Backup)
	server := func(name string) string { return filepath.Join(d.p.ServerDir, name) }
	for _, name := range slices.Backward(r.Names) {
		if _, err := os.Lstat(filepath.Join(from, name)); errors.Is(err, fs.ErrNotExist) { // placed
			if _, err := d.moveIfThere(server(name), filepath.Join(from, name)); err != nil {
				return err
			}
		}
		if _, err := d.moveIfThere(filepath.Join(aside, name), server(name)); err != nil {
			return err
		}
	}
	for _, name := range r.Aside {
		if _, err := d.moveIfThere(filepath.Join(aside, name), server(name)); err != nil {
			return err
		}
	}
	return nil
}

// dropRestore forgets r for the restore it kept, if any, and only then removes what it
// extracted, its maintenance and its empty set-aside folder: a half-removed extraction is never
// placed.
func (d *daemon) dropRestore(r state.Restore) error {
	if err := d.state.Update(func(s *state.State) { s.Restore = r.Kept }); err != nil {
		return cannotUse(statePath(d.p), err)
	}
	if err := d.dropNextMaintenance(); err != nil {
		return err
	}
	if err := os.RemoveAll(d.extracted(r.Backup)); err != nil {
		return cannotUse(d.extracted(r.Backup), err)
	}
	if err := os.Remove(d.setAsideDir(r.Backup)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return cannotUse(d.setAsideDir(r.Backup), err)
	}
	return nil
}

func (d *daemon) moveIfThere(from, to string) (moved bool, err error) {
	_, err = os.Lstat(from)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err == nil {
		rename := d.o.rename
		if rename == nil {
			rename = os.Rename
		}
		err = fsutil.MoveWith(from, to, rename)
	}
	if err != nil {
		return false, cannotUse(from, err)
	}
	return true, nil
}

// placed notes that the backup is in place: what was set aside goes once Minecraft runs.
func (d *daemon) placed(r state.Restore) error {
	r.Phase = phaseStarting
	// What was launched and asked for is of the server that went: the backup's
	// server.properties stands as it is. So is a change that failed, or that
	// could not be noted when it started.
	if c := d.state.Get().Change; c != nil && c.Kind == opMods && c.Phase != changePreparing && c.Phase != changeConfirmed {
		// Its jars of before go with the rest of the old server, once Minecraft runs.
		work := d.changeWork(c.ID)
		if err := moveNew(work, filepath.Join(d.setAsideDir(r.Backup), ".mcsctl", filepath.Base(work))); err != nil && !missing(work) {
			return err
		}
	}
	if err := d.placeMaintenance(r.Backup); err != nil { // before the phase, so that a cut does it again
		return err
	}
	var undone *state.Change
	active := d.active()
	var now, old []mods.Jar
	if len(r.ByChange) > 0 {
		now, old = d.aroundRestore(d.setAsideDir(r.Backup))
	}
	err := d.forgetUpdates(func(s *state.State) {
		s.Restore, s.Launched, s.Requested = &r, nil, nil
		then := s.Updates.ByChange
		if s.Change != nil {
			then = slices.Concat(then, s.Change.ByChange)
		}
		s.Updates.ByChange = restoredByChange(turnedOff(r.ByChange, active), then, now, old, s.Updates.Known)
		s.LastAutomatic, s.AutomaticFailed, s.AutomaticWait, s.ModsFailed = d.o.now().UTC(), nil, time.Time{}, nil
		if c := s.Change; c != nil && (c.Phase == changeStuck || c.Phase == changeRestoring || c.Phase == changeStarting || c.Phase == changeReplacing) {
			undone, s.Change = c, nil
		}
	})
	if err != nil {
		return cannotUse(statePath(d.p), err)
	}
	if undone != nil && undone.Kind != opMods {
		if err := os.RemoveAll(d.changeWork(undone.ID)); err != nil {
			d.log.Printf("cannot remove what the %s set aside: %s", undone.Kind, english(cannotUse(d.changeWork(undone.ID), err)))
		}
	}
	d.backupWait.Store(nil)
	d.record(r.User, opRestore, r.Backup)
	return nil
}

// restored removes what restores set aside, once the restored Minecraft runs, and then
// old backups, never the one restored; none if no backup took their place. That it ran is
// noted first: what is half removed is never taken for a server that is kept.
func (d *daemon) restored() {
	d.restoreMu.Lock()
	defer d.restoreMu.Unlock()
	r := d.state.Get().Restore
	if r == nil || r.Phase != phaseStarting && r.Phase != phaseRan {
		return
	}
	r.Phase = phaseRan
	if err := d.saveRestore(r); err != nil { // also if it says so already: it may not be synced
		d.log.Printf("cannot remove what the restore of %s set aside: %s", r.Backup, english(err))
		return
	}
	left, err := filepath.Glob(filepath.Join(d.restoreWork(), "restore-*"))
	for _, dir := range left {
		if err == nil {
			err = os.RemoveAll(dir)
		}
	}
	if err == nil {
		err = d.syncedLater(d.state.Update(func(s *state.State) { s.Restore = nil }), "the end of the restore")
	}
	if err != nil {
		d.log.Printf("cannot remove what the restore of %s set aside: %v", r.Backup, err)
		return
	}
	if !r.Unsaved {
		d.prune(r.Backup)
	}
}

// finishRestore finishes or undoes a restore that the service did not end, before
// anything launches Java: never half one world and half another.
func (d *daemon) finishRestore() {
	r := d.state.Get().Restore
	if r == nil || r.Phase != phaseSwapping { // it did not get to the swap, or has ended
		if err := d.dropNextMaintenance(); err != nil {
			d.log.Printf("cannot remove what a restore left: %s", english(err))
		}
	}
	if r == nil {
		return
	}
	var err error
	defer func() {
		if err == nil || errors.Is(err, errCut) {
			d.restoreErr.Store(nil)
			return
		}
		d.restoreErr.Store(&err)
	}()
	switch r.Phase {
	case phaseExtracting:
		if err = d.dropRestore(*r); err == nil {
			d.log.Printf("a restore of %s ended before it changed the server, which is as it was", r.Backup)
		}
	case phaseSwapping:
		if err = d.swap(*r, d.cut); err == nil {
			err = d.placed(*r)
		} else if !errors.Is(err, errCut) {
			d.log.Printf("cannot finish placing the backup %s, so the server is put back: %s", r.Backup, english(err))
			if err = d.unswap(*r); err == nil {
				err = d.dropRestore(*r)
			}
		}
		if err == nil {
			d.log.Printf("a restore of %s ended while it placed the backup; it is finished or undone now", r.Backup)
		}
	}
	if err != nil {
		d.log.Printf("cannot finish the restore of %s: %s", r.Backup, english(err))
	}
	d.finishRemoval()
}

// finishRemoval goes on with a removal of what a restore set aside that the service did
// not end.
func (d *daemon) finishRemoval() {
	if r := d.state.Get().Restore; r != nil && r.Phase == phaseRan {
		d.background(opRestore, d.restored)
	}
}

// restoreWarnings say what a restore left, unless one is in progress.
func (d *daemon) restoreWarnings(snap supervisor.Snapshot) []i18n.Message {
	r := d.state.Get().Restore
	if r == nil || d.ops.current() == opRestore {
		return nil
	}
	switch {
	case r.Phase == phaseSwapping:
		if why := d.restoreErr.Load(); why != nil {
			return []i18n.Message{{Key: "backup.restore_unfinished_why", Args: []string{i18n.Embed(api.Messages(*why)...)}}}
		}
		return []i18n.Message{{Key: "backup.restore_unfinished"}}
	case r.Phase == phaseStarting && snap.Phase != supervisor.Running:
		return d.keptOld(r)
	}
	return nil
}

// keptOld says where the server that r replaced is, and those that earlier restores did
// while none has run.
func (d *daemon) keptOld(r *state.Restore) (msgs []i18n.Message) {
	for _, k := range d.keptBy(r) {
		switch {
		case k.backup == "":
			msgs = append(msgs, i18n.Message{Key: "backup.restore_kept_unsaved", Args: []string{k.dir}})
		case !k.there:
			msgs = append(msgs, i18n.Message{Key: "backup.restore_kept_unchecked", Args: []string{k.dir, shellQuote(k.backup)}})
		default:
			msgs = append(msgs, i18n.Message{Key: "backup.restore_kept_old", Args: []string{k.dir, shellQuote(k.backup)}})
		}
	}
	return msgs
}

// unsaved are the servers set aside that no backup that can be read has.
func (d *daemon) unsaved() (all []api.SetAside) {
	d.lookForKept()
	for _, k := range d.keptBy(d.state.Get().Restore) {
		if !k.there {
			all = append(all, api.SetAside{Dir: k.dir, At: k.at})
		}
	}
	return all
}

// keptServer is a server set aside, with what is known now of its backup.
type keptServer struct {
	dir    string
	at     time.Time
	backup string // empty if none was made or it is gone
	there  bool   // the backup was seen at the last look
}

// keptBy are the servers that r and the restores before it replaced and keep, until one
// that ran. Each folder is of the newest that used it: it was moved away before.
func (d *daemon) keptBy(r *state.Restore) (all []keptServer) {
	var backups map[string]bool
	if last := d.keptBackups.Load(); last != nil {
		backups = *last
	}
	seen := map[string]bool{}
	for ; r != nil && r.Phase != phaseRan; r = r.Kept {
		k := keptServer{dir: d.setAsideDir(r.Backup), at: r.At, backup: r.Before}
		there, known := backups[r.Before]
		if k.there = there; known && !there {
			k.backup = ""
		}
		_, err := os.Lstat(k.dir)
		if !seen[r.Backup] && (there || (r.Unsaved || r.Before != "") && err == nil) {
			all = append(all, k)
		}
		seen[r.Backup] = true
	}
	return all
}

// lookForKept looks for the backups of the servers set aside: true if there, false if gone,
// and nothing if that cannot be told. Status only reads it, as backupsSeen.
func (d *daemon) lookForKept() {
	d.keptMu.Lock()
	defer d.keptMu.Unlock()
	found := map[string]bool{}
	dir, folder := d.backupFolder(false)
	for r := d.state.Get().Restore; r != nil; r = r.Kept {
		if r.Before == "" {
			continue
		}
		_, err := d.store(dir).Get(r.Before)
		if err == nil {
			found[r.Before] = true
		} else if e, ok := errors.AsType[*backup.Error](err); ok && e.Msg.Key == "backup.not_found" && folder == nil {
			found[r.Before] = false
		}
	}
	d.keptBackups.Store(&found)
}
