package daemon

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

// retryFailed is how soon a failed automatic backup or look for updates is tried again,
// unless every is sooner.
const retryFailed = time.Hour

// task is something that the service does at its time. Tasks run one after another.
type task struct {
	name string
	due  func(now time.Time, st state.State, c config.Config) (at time.Time, on bool)
	run  func(ctx context.Context) error
}

// schedule looks every o.tick for tasks that are due, until ctx ends. A task that finds
// another operation waits for the next look.
func (d *daemon) schedule(ctx context.Context, tasks []task) {
	t := time.NewTicker(d.o.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now, st, c := d.o.now(), d.state.Get(), d.settings.current()
		for _, k := range tasks {
			if at, on := k.due(now, st, c); on && !now.Before(at) {
				d.runTask(ctx, k)
			}
		}
		if d.o.looked != nil {
			d.o.looked()
		}
	}
}

func (d *daemon) runTask(ctx context.Context, k task) {
	defer d.logPanic(k.name)
	if err := k.run(ctx); err != nil {
		d.log.Printf("%s failed: %s", k.name, english(err))
	}
}

// backupDue follows D8: absolute time from the last automatic backup that went well, so a
// change of the clocks moves nothing, and one missed or more are made once.
func backupDue(now time.Time, st state.State, c config.Config) (time.Time, bool) {
	every := c.Backups.Every
	switch {
	case every <= 0:
		return time.Time{}, false
	case st.AutomaticFailed != nil && !st.AutomaticFailed.At.After(now): // later: the clock went back
		return st.AutomaticFailed.At.Add(min(retryFailed, every)), true
	case st.LastAutomatic.IsZero(), st.LastAutomatic.After(now):
		return now, true
	}
	return st.LastAutomatic.Add(every), true
}

// checkDue is backupDue for the looks for updates.
func checkDue(now time.Time, st state.State, c config.Config) (time.Time, bool) {
	every, u := c.Updates.CheckEvery, st.Updates
	switch {
	case every <= 0:
		return time.Time{}, false
	case u.CheckFailed != nil && !u.CheckFailed.At.After(now): // later: the clock went back
		return u.CheckFailed.At.Add(min(retryFailed, every)), true
	case u.Checked.IsZero(), u.Checked.After(now):
		return now, true
	}
	return u.Checked.Add(every), true
}

func (d *daemon) checkTask() task {
	return task{name: "look for updates", due: checkDue, run: d.scheduledCheck}
}

// scheduledCheck looks for updates if there is a server and no other operation keeps
// it waiting, and then it stays due. checkUpdates saves and logs how it went.
func (d *daemon) scheduledCheck(ctx context.Context) error {
	if _, err := d.manifest(); err != nil || d.busyForCheck() {
		return nil
	}
	_ = d.checkUpdates(ctx) // it logs and saves a failure; a refusal leaves it due
	return nil
}

// busyForCheck is the one place that says whether another operation keeps a scheduled
// look for updates waiting.
func (d *daemon) busyForCheck() bool {
	return d.notChanging() != nil
}

// dueBackup is backupDue, but not before the later wait, saved or in memory. A wait
// beyond one whole period is from a clock that went back.
func (d *daemon) dueBackup(now time.Time, st state.State, c config.Config) (time.Time, bool) {
	at, on := backupDue(now, st, c)
	wait := st.AutomaticWait
	if w := d.backupWait.Load(); w != nil && w.After(wait) {
		wait = *w
	}
	if on && wait.After(at) && !wait.After(now.Add(c.Backups.Every)) {
		at = wait
	}
	return at, on
}

// nextBackup is when the next automatic backup is due, and whether there is one.
func (d *daemon) nextBackup(now time.Time) (time.Time, bool) {
	return d.dueBackup(now, d.state.Get(), d.settings.current())
}

func (d *daemon) backupTask() task {
	return task{name: "automatic backup", due: d.dueBackup, run: d.automaticBackup}
}

// automaticBackup is made only while Minecraft runs (D8): otherwise, or while there is
// another operation, it stays due.
func (d *daemon) automaticBackup(ctx context.Context) error {
	if _, err := d.manifest(); err != nil || d.creating.Load() || !d.runs() {
		return nil
	}
	op, err := d.ops.begin(opBackup, asker{})
	if err != nil {
		return nil
	}
	defer d.ops.end(op)
	if !d.runs() {
		return nil
	}
	info, err := d.automatic(op)
	if err != nil && ctx.Err() != nil {
		return err // the service ends: it is still due when it starts again
	}
	err = cause(op, err)
	now := d.o.now().UTC() // the wall clock, never the monotonic one
	retry := now.Add(min(retryFailed, d.settings.current().Backups.Every))
	if msgs := api.Messages(err); len(msgs) > 0 && msgs[0].Key == "backup.not_steady" {
		return nil // nothing was made: it stays due
	}
	if c, ok := errors.AsType[cancellation](err); ok && c.key == keyCancelled { // somebody did not want it now
		if saved := d.state.Update(func(s *state.State) { s.AutomaticWait = retry }); saved != nil {
			d.log.Printf("cannot save the wait for the automatic backup: %v", saved)
			d.backupWait.Store(&retry)
		}
		return nil
	}
	saved := d.state.Update(func(s *state.State) {
		s.AutomaticWait = time.Time{}
		if err == nil {
			s.LastAutomatic, s.AutomaticFailed = info.Created, nil
			return
		}
		s.AutomaticFailed = &state.Failure{At: now, Reason: api.Messages(err)}
		s.Repeat(state.Event{At: now, Action: "backup_failed"}, func(state.Event) bool { return false })
	})
	switch {
	case saved != nil: // never again at every look
		d.log.Printf("cannot save how the automatic backup went: %v", saved)
		if err == nil {
			retry = now.Add(d.settings.current().Backups.Every)
		}
		d.backupWait.Store(&retry)
	default:
		d.backupWait.Store(nil)
	}
	return err
}

func (d *daemon) runs() bool {
	running, _ := d.steadyForBackup()
	return running
}

// automatic warns and backs up as Backup does, or, with stop_server, stops Minecraft for
// the backup and always starts it again.
func (d *daemon) automatic(op *operation) (backup.Info, error) {
	quiet := func(api.Progress) {}
	if !d.settings.current().Backups.StopServer {
		return d.backUp(op, backup.Automatic, "", false, quiet)
	}
	if _, err := d.planBackup(op.ctx); err != nil { // before anybody is warned
		return backup.Info{}, err
	}
	var wait time.Duration
	reminders := []time.Duration{0}
	if w := d.o.backupWarnings; len(w) > 0 {
		wait, reminders = w[0], append(slices.Clone(w[1:]), 0)
	}
	if err := d.warnFor(op, wait, reminders, false, "game.backup_stop"); err != nil {
		return backup.Info{}, err
	}
	d.ops.progress(op, api.StepStopping, 0, 0)
	if err := d.halt(op.ctx); err != nil {
		return backup.Info{}, err
	}
	info, err := d.makeBackup(op, backup.Automatic, "", quiet)
	if err == nil {
		d.madeBackup("", info.ID)
	}
	if err := d.launch(op, true, failed); err != nil {
		d.log.Printf("cannot start Minecraft again after an automatic backup: %s", english(err))
	}
	return info, err
}

// noSpaceOffer is what room would offer now for the backup that msg, a backup.no_space,
// found no room for.
func (d *daemon) noSpaceOffer(store backup.Store, msg i18n.Message) *api.FreeOffer {
	if len(msg.Args) < 4 || msg.Args[0] != store.Dir {
		return nil
	}
	need, ok := i18n.SizeOf(msg.Args[1])
	reserve, ok2 := i18n.SizeOf(msg.Args[3])
	if !ok || !ok2 {
		return nil
	}
	_, err := d.room("backup.no_space", store.Dir, need-backup.Margin-reserve, &store)
	if e, ok := errors.AsType[*api.Error](err); ok {
		return e.Free
	}
	return nil
}

// forgetAutomaticFailure is for when its reason may be gone: room was freed, or the server
// it was for was deleted.
func (d *daemon) forgetAutomaticFailure() {
	d.backupWait.Store(nil)
	if st := d.state.Get(); st.AutomaticFailed == nil && st.AutomaticWait.IsZero() {
		return
	}
	if err := d.state.Update(func(s *state.State) { s.AutomaticFailed, s.AutomaticWait = nil, time.Time{} }); err != nil {
		d.log.Printf("cannot save the state: %v", err)
	}
}
