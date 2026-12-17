package daemon

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/state"
)

// The phases of a change that failed (D3).
const (
	changeRestoring = "restoring"
	changeStuck     = "stuck"
)

const (
	tailLines = 10  // of the log, to explain a failed start (D6)
	tailWidth = 300 // bytes of each
)

// rollback puts back the backup of c, a change that failed with why once its files were
// replaced, without a backup before nor a typed version (D5). If it cannot, c is stuck
// and the status says what to do by hand.
func (d *daemon) rollback(op *operation, c state.Change, why error, emit func(api.Progress)) (api.Progress, error) {
	failed := i18n.Message{Key: "update.failed", Args: []string{i18n.Embed(api.Messages(why)...)}}
	err := d.halt(op.ctx)
	if tail := d.logTail(op.ctx, tailLines); len(tail) > 0 { // once Java has said all
		emit(api.Progress{Warning: i18n.Message{Key: "update.log_tail", Args: []string{strings.Join(tail, "\n")}}})
	}
	if err == nil {
		c.Phase = changeRestoring
		err = d.forgetUpdates(func(s *state.State) { // found for the files that failed
			s.Change = &c
			s.Updates.NoteFailed(c.Combination)
		})
		if err != nil {
			err = cannotUse(statePath(d.p), err)
		}
	}
	var job restoreJob
	if err == nil {
		job, err = d.backupToPutBack(op.ctx, c.Backup)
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
	}
	return api.Progress{}, &api.Error{Code: http.StatusConflict, Msgs: msgs}
}

// backupToPutBack is the backup id, read whole, ready to be put back on the server disk.
func (d *daemon) backupToPutBack(ctx context.Context, id string) (restoreJob, error) {
	dir, _ := d.backupFolder(false)
	job := restoreJob{store: d.store(dir), server: true}
	var err error
	if job.info, err = job.store.Get(id); err != nil {
		return job, backupError(err)
	}
	v, err := backup.Check(ctx, job.store.Path(id), job.info)
	if err != nil {
		return job, unrestorable(err)
	}
	job.content = v.Content
	job.guard, err = d.room("backup.no_space_restore", d.p.ServerDir, job.content, nil)
	return job, err
}

// logTail is the last n lines of the log of Minecraft, made safe to show; none if it
// cannot be read.
func (d *daemon) logTail(ctx context.Context, n int) []string {
	p, err := logs.Before(ctx, d.p.ServerDir, nil, n)
	if err != nil {
		return nil
	}
	var lines []string
	for _, l := range p.Lines {
		lines = append(lines, i18n.Clip(logs.Sanitize(l.Text), tailWidth))
	}
	return lines
}

// stuck says how to put back by hand the backup of c, a change that could not be undone:
// with a restore, or else extracted into a new folder, never over the server (P23).
func (d *daemon) stuck(c state.Change) i18n.Message {
	dir, _ := d.backupFolder(false)
	fresh := filepath.Clean(d.p.ServerDir) + "-" + c.Backup
	return i18n.Message{Key: "update.stuck", Args: []string{
		c.Backup, i18n.Embed(c.Reason...), shellQuote(d.store(dir).Path(c.Backup)), shellQuote(fresh), shellQuote(d.p.ServerDir),
	}}
}

// changeWarnings say what to do with a change that is stuck.
func (d *daemon) changeWarnings(saved state.State) []i18n.Message {
	if c := saved.Change; c != nil && c.Phase == changeStuck {
		return []i18n.Message{d.stuck(*c)}
	}
	return nil
}

// unfinishedChange refuses to launch Java on a server that a failed change left.
func (d *daemon) unfinishedChange() error {
	if c := d.state.Get().Change; c != nil && (c.Phase == changeStuck || c.Phase == changeRestoring) {
		return api.Fail(http.StatusConflict, "update.unfinished")
	}
	return nil
}
