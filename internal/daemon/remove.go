package daemon

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

const opDelete = "delete"

// planDelete checks everything before anything stops. err means there is no server of
// mcsctl to delete; problems block the deletion (D13).
func (d *daemon) planDelete(ctx context.Context) (job backupPlan, problems []error, err error) {
	setup, _, err := d.setupState()
	if err != nil {
		return job, nil, err
	}
	if setup != "" && setup != api.SetupRecover { // never a folder of others, nor an empty one
		return job, nil, api.Fail(http.StatusConflict, "delete.not_ours", d.p.ServerDir)
	}
	for _, check := range []func() error{d.unfinishedRestore, d.unfinishedDeletion} {
		if err := check(); err != nil {
			problems = append(problems, err)
		}
	}
	if err := d.renamable(); err != nil {
		problems = append(problems, err)
	}
	if job, err = d.planBackup(ctx); err != nil {
		problems = append(problems, err)
	}
	return job, problems, nil
}

// renamable fails unless the server folder, its logs/ and its crash-reports/ can be renamed
// beside it: a link would move only itself, and nothing moves off a mount point.
func (d *daemon) renamable() error {
	fi, err := os.Lstat(d.p.ServerDir)
	switch {
	case err != nil:
		return cannotUse(d.p.ServerDir, err)
	case fi.Mode()&fs.ModeSymlink != 0:
		return cannotUse(d.p.ServerDir, syscall.ELOOP)
	}
	parent := filepath.Dir(d.p.ServerDir)
	if err := unix.Access(parent, unix.W_OK); err != nil {
		return cannotUse(parent, err)
	}
	return onDiskOf(parent, d.p.ServerDir, filepath.Join(d.p.ServerDir, "logs"), filepath.Join(d.p.ServerDir, "crash-reports"))
}

// unfinishedDeletion refuses to place a server while a deletion is noted, which the next
// start finishes.
func (d *daemon) unfinishedDeletion() error {
	if d.state.Get().Deletion != nil {
		return api.Fail(http.StatusConflict, "delete.unfinished")
	}
	return nil
}

func (d *daemon) DeletePlan(ctx context.Context) (api.DeletePlan, error) {
	_, problems, err := d.planDelete(ctx)
	if err != nil {
		return api.DeletePlan{}, err
	}
	dir, _ := d.backupsDir()
	plan := api.DeletePlan{Dir: d.p.ServerDir, Backups: dir, Players: d.playersNow(runOf(d.sup.Snapshot())), Unsaved: d.unsaved()}
	plan.Problems, plan.Free = blocking(problems)
	return plan, nil
}

// DeleteServer goes on if the client leaves. It changes nothing unless every check passes.
func (d *daemon) DeleteServer(ctx context.Context, user string, r api.DeleteRequest, on func(api.Progress)) error {
	if !api.DeleteWord(r.Confirm) { // either language's word, whatever the client's
		return api.Fail(http.StatusConflict, "delete.confirm")
	}
	op, err := d.ops.begin(opDelete, asker{user: user, id: r.ID})
	if err != nil {
		return err
	}
	d.ops.progress(op, api.StepChecking, 0, 0)
	var job backupPlan
	var problems []error
	d.roomFirst(func() error {
		if job, problems, err = d.planDelete(op.ctx); err != nil {
			return err
		}
		return errors.Join(problems...)
	})
	if err == nil && len(problems) == 0 { // before anything stops: the plan never makes the folder
		_, err = d.backupFolder(true)
	}
	if err = d.checked(op, problems, err); err != nil {
		return err
	}
	return d.stream(ctx, op, func(emit func(api.Progress)) (api.Progress, error) {
		return d.deleteServer(op, job, user, r.Now, emit)
	}, on)
}

// deleteServer follows D7: a cut anywhere leaves what finishDelete finishes or undoes.
func (d *daemon) deleteServer(op *operation, job backupPlan, user string, now bool, emit func(api.Progress)) (api.Progress, error) {
	ran, err := d.stopFor(op, now, "delete.stopping", emit)
	if err != nil {
		return api.Progress{}, err
	}
	if d.cut("stopped") {
		return api.Progress{}, errCut
	}
	info, err := d.copyBackup(op, job, backup.BeforeDelete, user, emit)
	if err != nil {
		return d.relaunch(op, ran, err)
	}
	stamp := d.o.now().Format("20060102-150405")
	del := state.Deletion{Backup: info.ID, Aside: d.p.ServerDir + ".deleting-" + stamp, Logs: d.p.ServerDir + ".logs-" + stamp,
		User: user, At: d.o.now()}
	// Not synced means refused: the record is what lets a crash finish the deletion.
	if err := d.state.Update(func(s *state.State) { s.Deletion = &del }); err != nil {
		return d.relaunch(op, ran, cannotUse(statePath(d.p), err))
	}
	if d.cut("backed-up") {
		return api.Progress{}, errCut
	}
	d.ops.progress(op, api.StepRemoving, 0, 0)
	emit(api.Progress{Step: i18n.Message{Key: "delete.removing"}})
	err = d.moveLogs(del)
	if err == nil && d.cut("logs-moved") {
		return api.Progress{}, errCut
	}
	if err == nil {
		err = d.setServerAside(del)
	}
	if errors.Is(err, errCut) {
		return api.Progress{}, err
	}
	if err != nil {
		if e := d.keepServer(del); e != nil {
			d.log.Printf("cannot forget the deletion: %s", english(e))
		}
		return d.relaunch(op, ran, err)
	}
	if d.cut("removing") {
		return api.Progress{}, errCut
	}
	left, err := d.deleted(del)
	if err != nil {
		return api.Progress{}, err
	}
	if left != nil {
		warn(emit, *left)
	}
	d.prune(info.ID)
	return api.Progress{Step: i18n.Message{Key: "delete.done", Args: []string{info.ID, del.Logs}}}, nil
}

// moveLogs sets logs/ and crash-reports/ aside without opening them: they are Minecraft's.
func (d *daemon) moveLogs(del state.Deletion) error {
	if err := os.Mkdir(del.Logs, 0o750); err != nil {
		return cannotUse(del.Logs, err)
	}
	for _, name := range []string{"logs", "crash-reports"} {
		if _, err := d.moveIfThere(filepath.Join(d.p.ServerDir, name), filepath.Join(del.Logs, name)); err != nil {
			return err
		}
	}
	return nil
}

// setServerAside puts an empty folder in the place of the server's, which the watch of
// the folder takes as its own and not as one removed by hand.
func (d *daemon) setServerAside(del state.Deletion) error {
	d.folderMu.Lock()
	defer d.folderMu.Unlock()
	defer d.server.forget()
	if _, err := d.moveIfThere(d.p.ServerDir, del.Aside); err != nil {
		return err
	}
	if d.cut("renamed") {
		return errCut
	}
	d.makeServerFolder()
	return nil
}

// deleted removes what was the server folder and forgets what was of that server, but not
// what is of the backups folder. A folder that cannot be removed is left, and is what left says.
func (d *daemon) deleted(del state.Deletion) (left *i18n.Message, err error) {
	if err := os.RemoveAll(del.Aside); err != nil {
		left = &i18n.Message{Key: "delete.leftover", Args: []string{del.Aside, i18n.Reason(err)}}
		d.log.Printf("%s", i18n.New("en").M(*left))
	}
	if d.cut("removed") {
		return nil, errCut
	}
	d.forgetAutomaticFailure()
	d.lastBlamed.Store(nil)
	err = d.syncedLater(d.forgetUpdates(func(s *state.State) {
		s.Launched, s.Requested, s.PendingSetup, s.Restore, s.Deletion = nil, nil, nil, nil, nil
		s.PendingAdmin, s.PendingAdminBy, s.Crashes, s.GaveUp, s.StoppedOnPurpose = "", "", nil, false, false
		s.Pending, s.ModsFailed, s.ModsBefore, s.NoUndo, s.Updates.Known = nil, nil, nil, "", nil
		s.Change, s.Updates.ByChange, s.Updates.Failed = nil, nil, nil // its backup stays, as any other
	}), "the end of the deletion")
	if err != nil {
		return nil, cannotUse(statePath(d.p), err)
	}
	d.record(del.User, opDelete, del.Backup)
	return left, nil
}

// keepServer forgets a deletion that had not set the server folder aside. Logs it had
// moved stay where they went, which the history says.
func (d *daemon) keepServer(del state.Deletion) error {
	os.Remove(del.Logs) // only if nothing went there
	if err := d.syncedLater(d.state.Update(func(s *state.State) { s.Deletion = nil }), "the end of the deletion"); err != nil {
		return cannotUse(statePath(d.p), err)
	}
	if _, err := os.Lstat(del.Logs); err == nil {
		d.record(del.User, "delete_undone", del.Logs)
	}
	return nil
}

// finishDelete finishes or undoes a deletion that the service did not end, before anything
// launches Java: never a server that is half deleted.
func (d *daemon) finishDelete() {
	del := d.state.Get().Deletion
	if del == nil {
		return
	}
	var err error
	if _, aside := os.Lstat(del.Aside); aside == nil || !hasManifest(d.p.ServerDir) { // set aside, or removed already
		d.folderMu.Lock()
		d.makeServerFolder()
		d.folderMu.Unlock()
		_, err = d.deleted(*del)
		d.log.Printf("a deletion of the server ended after it set the folder aside; it is finished now")
	} else {
		err = d.keepServer(*del)
		d.log.Printf("a deletion of the server ended before it set the folder aside; the server stays")
	}
	if err != nil {
		d.log.Printf("cannot finish the deletion of the server: %s", english(err))
	}
}
