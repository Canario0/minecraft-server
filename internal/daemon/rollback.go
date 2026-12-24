// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// The phases of a change that failed.
const (
	changeRestoring = "restoring"
	changeStuck     = "stuck"
)

const (
	tailLines = 10  // of the log, to explain a failed start
	tailWidth = 300 // bytes of each
)

// rollback puts back the backup of c, a change that failed with why once its files were
// replaced, without a backup before nor a typed version. A change to mods keeps its jars once
// their start began, or else puts back those of before. If it cannot, c is stuck and the status
// says what to do by hand.
func (d *daemon) rollback(op *operation, c state.Change, why error, emit func(api.Progress)) (api.Progress, error) {
	failed := i18n.Message{Key: "update.failed", Args: []string{i18n.Embed(api.Messages(why)...)}}
	forced := errors.Is(why, errStaysForced) // which is no failure
	err := d.endRun(op, d.sup.Snapshot().Started)
	var tail []string
	var blamed []state.Blamed
	if forced {
		failed = i18n.Message{Key: "update.forced"}
	} else {
		tail = d.logTail(op.ctx, c, tailLines)
	}
	if c.Phase == changeStarting && !forced { // of the Java that started with the new files
		blamed = d.blamed(d.sup.FailedStart())
	}
	if len(tail) > 0 && len(blamed) == 0 { // once Java has said all; a culprit says enough
		emit(api.Progress{Warning: i18n.Message{Key: "update.log_tail", Args: []string{strings.Join(tail, "\n")}}})
	}
	if c.Kind == opMods && c.Phase == changeStarting {
		return d.failMods(op, c, failed, blamed, tail, err)
	}
	if err != nil && op.ctx.Err() == nil {
		err = notStopped(c.Kind, err)
	}
	if c.Kind == opMods {
		return d.undoMods(op, c, failed, err)
	}
	if err == nil {
		c.Phase = changeRestoring
		err = d.forgetUpdates(func(s *state.State) { // found for the files that failed
			s.Change = &c
			if !forced && !errors.Is(why, errChangeCut) { // nor is a cut
				s.Updates.NoteFailed(c.Combination)
			}
		})
		if err != nil {
			err = cannotUse(statePath(d.p), err)
		}
	}
	var job restoreJob
	if err == nil {
		job, err = d.backupToPutBack(op, c.Backup)
	}
	if err == nil {
		_, err = d.putBack(op, job, state.Restore{Backup: c.Backup, User: c.User, At: d.o.now()}, emit)
	}
	if errors.Is(err, errCut) || op.ctx.Err() != nil { // the service ends: it goes on at its next start
		return api.Progress{}, err
	}
	msgs := []i18n.Message{failed}
	if err != nil && d.state.Get().Change != nil { // not placed
		c.Phase, c.Reason = changeStuck, api.Messages(err)
		if e := d.saveChange(&c); e != nil {
			d.log.Printf("cannot note that the %s is stuck: %s", c.Kind, english(e))
		}
		d.log.Printf("cannot put back the backup %s after the %s failed: %s", c.Backup, c.Kind, english(err))
		msgs = append(msgs, d.stuck(c))
	} else { // placed, and maybe it did not start
		msgs = append(msgs, i18n.Message{Key: "update.put_back", Args: []string{c.Backup}})
		msgs = append(msgs, api.Messages(err)...)
		if len(blamed) > 0 {
			msgs = append(msgs, i18n.Message{Key: "mods.blamed", Args: []string{blamedText(d.failedChange(blamed, "update.blamed_undone", d.o.now()))}})
		}
	}
	return api.Progress{}, &api.Error{Code: http.StatusConflict, Msgs: msgs}
}

// notStopped is err, said as why the change of kind could not be undone.
func notStopped(kind string, err error) error {
	key := "update.not_stopped"
	if kind == opMods {
		key = "mods.not_stopped"
	}
	return api.Fail(http.StatusConflict, key, i18n.Embed(api.Messages(err)...))
}

// endRun stops Java of the run launched at started, or kills it if it does not stop in
// time: its files are about to be replaced, so nothing of it is worth saving. It withdraws
// any stop that was remembered, unless somebody forced it during op.
func (d *daemon) endRun(op *operation, started time.Time) error {
	end := d.sup.Halt
	if d.ops.staysForced(op) != nil {
		end = d.sup.Stop
	}
	err := end(op.ctx)
	if errors.Is(err, supervisor.ErrStopTimeout) {
		err = d.killRunOf(started)
		if err == nil {
			err = end(op.ctx) // waits for its end, once
		}
	}
	if err == nil && d.ops.staysForced(op) != nil { // maybe since it halted
		err = d.sup.Stop(op.ctx)
	}
	return err
}

// killRunOf kills the Java launched at started, if it has not ended, as part of a halt.
func (d *daemon) killRunOf(started time.Time) error {
	_, err := d.sup.KillIf(func(snap supervisor.Snapshot) (bool, error) {
		if !snap.Started.Equal(started) {
			return false, api.Fail(http.StatusConflict, "daemon.other_run")
		}
		return true, nil
	}, nil)
	if errors.Is(err, supervisor.ErrNotRunning) { // it ended meanwhile
		return nil
	}
	return err
}

// backupToPutBack is the backup id, read whole, ready to be put back on the server disk.
// Its folder is trusted as for a restore.
func (d *daemon) backupToPutBack(op *operation, id string) (restoreJob, error) {
	dir, folder := d.backupFolder(false)
	if err := d.trustedFolder(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return restoreJob{}, err
	}
	job := restoreJob{store: d.store(dir), server: true}
	var err error
	if job.info, err = job.store.Get(id); err != nil {
		if folder != nil {
			return job, folder
		}
		return job, backupError(err)
	}
	v, err := backup.Check(op.ctx, job.store.Path(id), job.info, d.checking(op))
	if err != nil {
		return job, unrestorable(err)
	}
	job.content = v.Content
	// The reserve may be used: without the backup there is no server.
	floor := func(uint64) uint64 { return backup.Margin }
	job.guard, err = d.roomDownTo(floor, "backup.no_space_restore", d.p.ServerDir, job.content, nil)
	return job, err
}

// logTail is the last n lines of the latest.log that the start of c wrote, made safe to
// show; none if Java did not write one, or it cannot be read.
func (d *daemon) logTail(ctx context.Context, c state.Change, n int) []string {
	if c.Phase != changeStarting || logMark(d.p.ServerDir) == c.Log { // zero: there was none, and is none
		return nil
	}
	p, err := logs.Before(ctx, d.p.ServerDir, nil, n)
	if err != nil {
		return nil
	}
	var lines []string
	for _, l := range p.Lines {
		if l.At.File != "latest.log" { // of an older run
			continue
		}
		lines = append(lines, i18n.Clip(logs.Sanitize(l.Text), tailWidth))
	}
	return lines
}

// stuck says how to put back by hand the backup of c, a change that could not be undone:
// with a restore, or else extracted into a new folder, never over the server.
func (d *daemon) stuck(c state.Change) i18n.Message {
	dir, _ := d.backupFolder(false)
	if err := d.trustedFolder(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return i18n.Message{Key: "update.stuck_folder", Args: []string{i18n.Embed(c.Reason...), c.Backup, i18n.Embed(api.Messages(err)...)}}
	}
	server := filepath.Clean(d.p.ServerDir)
	return i18n.Message{Key: "update.stuck", Args: []string{
		shellQuote(c.Backup), i18n.Embed(c.Reason...), shellQuote(d.store(dir).Path(c.Backup)), shellQuote(server + "-" + c.Backup),
		shellQuote(server), shellQuote(server + "-failed-" + c.Backup), serviceUser, backup.ArchiveManifest,
	}}
}

// changeWarnings say what to do with a change that is stuck, or unnoted, or that left Minecraft
// stopped: with blamed, the culprits of the last start, or else with the reason of the loader.
func (d *daemon) changeWarnings(saved state.State, phase supervisor.Phase, idle bool, blamed []state.Blamed) []i18n.Message {
	if c := d.changeNow(saved); c != nil && c.Phase == changeStuck {
		if c.Kind == opMods {
			return []i18n.Message{d.stuckMods(*c)}
		}
		return []i18n.Message{d.stuck(*c)}
	}
	if f := saved.ModsFailed; f != nil && f.Down && (phase == supervisor.Stopped || phase == supervisor.Failed) {
		why := slices.DeleteFunc(slices.Clone(d.failureReason(*f)), func(m i18n.Message) bool { return m.Key == "update.log_tail" }) // too long here
		// A setup whose first start failed: no change did.
		if len(blamed) == 0 && len(why) > 0 && why[0].Key == "setup.mods_first_start" {
			return append(why, i18n.Message{Key: "mods.stays_stopped"})
		}
		if len(blamed) == 0 {
			return []i18n.Message{{Key: "mods.down", Args: []string{i18n.Embed(why...)}}}
		}
		if len(f.Blamed) > 0 && len(why) > 0 { // its first reason names its own culprits
			why = why[1:]
		}
		named := make([]i18n.Message, len(blamed))
		for i, b := range blamed {
			named[i] = b.Message()
		}
		return []i18n.Message{{Key: "mods.blamed_failed", Args: []string{i18n.Embed(append(named, why...)...)}}}
	}
	if unnoted(saved, phase, idle) != nil {
		return []i18n.Message{{Key: "update.not_noted", Args: []string{statePath(d.p)}}}
	}
	return nil
}

// unfinishedChange refuses to launch Java on a server that a failed change left, or that one
// cut short left with some of its files moved.
func (d *daemon) unfinishedChange() error {
	if c := d.changeNow(d.state.Get()); c != nil && (c.Phase == changeStuck || c.Phase == changeRestoring || c.Phase == changeReplacing) {
		return api.Fail(http.StatusConflict, "update.unfinished")
	}
	return nil
}

// forgetUndoneByHand forgets, touching no file, a stuck change that the manual steps
// undid: its work is gone from the server folder, and the server is the game of its
// backup. Anything else stays stuck.
func (d *daemon) forgetUndoneByHand() {
	c := d.state.Get().Change
	if c == nil || c.Phase != changeStuck {
		return
	}
	if _, err := os.Lstat(d.changeWork(c.ID)); !errors.Is(err, fs.ErrNotExist) || c.Kind == opMods { // finishChange tries it again
		return
	}
	m, err := instance.ReadManifest(d.p.ServerDir)
	if err != nil {
		return
	}
	dir, _ := d.backupFolder(false)
	info, err := d.store(dir).Get(c.Backup)
	if err != nil || m.Loader != info.Loader || m.GameVersion != info.GameVersion || m.LoaderVersion != info.LoaderVersion {
		return
	}
	if err := d.state.Update(func(s *state.State) { s.Change = nil }); err != nil {
		d.log.Printf("cannot forget the stuck change %s: %v", c.ID, err)
		return
	}
	d.log.Printf("the stuck change %s was undone by hand; starting", c.ID)
}
