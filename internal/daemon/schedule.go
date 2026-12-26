// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// retryFailed is how soon a failed automatic backup or look for updates is tried again,
// unless every is sooner.
const retryFailed = time.Hour

// idleWait is how long a task waits for another operation before the log says so and it
// waits again.
const idleWait = 15 * time.Minute

// task is something that the service does at its time. Tasks run one after another.
type task struct {
	name string
	due  func(now time.Time, st state.State, c config.Config) (at time.Time, on bool)
	can  func() bool // whether it could do anything now, before and after it waits
	run  func(ctx context.Context) error
}

// schedule looks every o.tick for tasks that are due, until ctx ends. A task that finds
// another operation waits for it to end. Each look first notes a change that could not be.
func (d *daemon) schedule(ctx context.Context, tasks []task) {
	t := time.NewTicker(d.o.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		d.noteStarted()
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

// runTask runs k once no other operation is in progress and k is still due and can do
// something. If another one begins first, k waits again. When k can do nothing, it waits
// only for an operation in progress, which may be why.
func (d *daemon) runTask(ctx context.Context, k task) {
	defer d.logPanic(k.name)
	since := time.Now()
	for k.can() || d.ops.current() != "" {
		if d.waitForOthers(ctx, k.name, since) != nil {
			return
		}
		now := d.o.now()
		if at, on := k.due(now, d.state.Get(), d.settings.current()); !on || now.Before(at) || !k.can() {
			return
		}
		err := k.run(ctx)
		if isBusy(err) {
			continue
		}
		if err != nil {
			d.log.Printf("%s failed: %s", k.name, english(err))
		}
		return
	}
}

// waitForOthers waits until no operation is in progress, in stretches of idleWait that
// the log says when they pass. It fails only when ctx ends.
func (d *daemon) waitForOthers(ctx context.Context, task string, since time.Time) error {
	for {
		err := d.waitIdle(ctx, cmp.Or(d.o.idleWait, idleWait))
		if err == nil || ctx.Err() != nil {
			return err
		}
		if op := d.ops.current(); op != "" {
			d.log.Printf("%s waits for %s since %s", task, logs.Sanitize(op), since.Format(time.DateTime+" MST"))
		}
	}
}

// waitIdle waits until no operation is in progress, at most max, without polling.
func (d *daemon) waitIdle(ctx context.Context, max time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, max)
	defer cancel()
	for {
		ending := d.ops.ending()
		if ending == nil {
			return nil
		}
		select {
		case <-ending:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// busyOnly is err if another operation took the slot first, for the task to wait for it.
func busyOnly(err error) error {
	if isBusy(err) {
		return err
	}
	return nil
}

// isBusy reports whether err is the refusal of another operation in progress.
func isBusy(err error) bool {
	return strings.HasPrefix(api.First(err).Key, "daemon.busy_")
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
	return task{name: "look for updates", due: checkDue, can: d.hasServer, run: d.scheduledCheck}
}

// logsDue is a day after the last removal of old logs, so that days missed make one.
func logsDue(now time.Time, st state.State, c config.Config) (time.Time, bool) {
	switch {
	case c.Logs.KeepDays <= 0:
		return time.Time{}, false
	case st.LogsCleaned.IsZero(), st.LogsCleaned.After(now):
		return now, true
	}
	return st.LogsCleaned.Add(24 * time.Hour), true
}

// dueLogs is logsDue, from the last removal in memory if the state could not keep it.
func (d *daemon) dueLogs(now time.Time, st state.State, c config.Config) (time.Time, bool) {
	if last := d.logsCleaned.Load(); last != nil && last.After(st.LogsCleaned) && !last.After(now) {
		st.LogsCleaned = *last
	}
	return logsDue(now, st, c)
}

func (d *daemon) logsTask() task {
	can := func() bool { return !d.settings.get().Defaulted() && d.hasServer() }
	return task{name: "removal of old logs", due: d.dueLogs, can: can, run: d.removeOldLogs}
}

// removeOldLogs is nobody's action, so it goes only to the log. Holding the slot keeps
// restores and deletions of the server away meanwhile.
func (d *daemon) removeOldLogs(context.Context) error {
	op, err := d.ops.begin(opLogs, asker{})
	if err != nil {
		return busyOnly(err)
	}
	defer d.ops.end(op)
	store := d.settings.get()
	days := store.Current().Logs.KeepDays
	if days <= 0 || store.Defaulted() { // changed since it was due
		return nil
	}
	now := d.o.now().UTC()
	keep := time.Duration(days) * 24 * time.Hour
	files, bytes, err := logs.RemoveRotated(d.p.ServerDir, now.Add(-keep))
	if files > 0 {
		d.log.Printf("old logs removed: %d files, %d bytes", files, bytes)
	}
	if err != nil {
		d.log.Printf("cannot remove old logs: %v", err)
	}
	d.logsCleaned.Store(&now)
	if err := d.state.Update(func(s *state.State) { s.LogsCleaned = now }); err != nil {
		d.log.Printf("cannot save when the old logs were removed: %v", err)
	}
	return nil
}

func (d *daemon) hasServer() bool {
	_, err := d.manifest()
	return err == nil
}

// scheduledCheck looks for updates. checkUpdates saves and logs how it went; only an
// operation that begins meanwhile makes it wait and try again.
func (d *daemon) scheduledCheck(ctx context.Context) error {
	if err := d.checkUpdates(ctx); isBusy(err) {
		return err
	}
	return nil // a failure is saved; another refusal leaves it due
}

// What holds an automatic apply only until the next round of the schedule.
const (
	heldByPlayers = "update.held.players"
	heldNoCount   = "update.held.no_count"

	heldMaintenance = "update.held.maintenance"
)

// applyDue is now inside the window, when the owner wants the updates found applied and
// nothing but the players or maintenance holds them.
func applyDue(now time.Time, st state.State, c config.Config) (time.Time, bool) {
	u, f, h := c.Updates, st.Updates.Found, st.Updates.Held
	if f == nil || h != nil && !forPlayers(h.Reason) || !config.InWindow(u.Window, now) {
		return time.Time{}, false
	}
	return now, u.AutoMods && f.Any()
}

// forPlayers is whether why is one of those.
func forPlayers(why []i18n.Message) bool {
	return len(why) > 0 && slices.Contains([]string{heldByPlayers, heldNoCount, heldMaintenance}, why[0].Key)
}

func (d *daemon) applyTask() task {
	return task{name: "automatic update", due: applyDue, can: d.servesNow, run: d.autoApply}
}

// servesNow is whether there is a server and Minecraft runs steady.
func (d *daemon) servesNow() bool { return d.hasServer() && d.runs() }

// autoApply applies what was found, only while Minecraft runs with nobody playing.
// Anything else that stops it, a failure or a cancel too, holds it with the reason in
// Held until the next look; the players and maintenance only until the next round.
func (d *daemon) autoApply(ctx context.Context) error {
	forgotten := d.forgotten.Load() // what is held is for what was found until now
	if err := d.nobodyPlays(ctx); err != nil {
		d.hold(forgotten, api.Messages(err)...)
		return nil
	}
	op, err := d.ops.begin(opUpdate, asker{})
	if err != nil {
		return busyOnly(err)
	}
	op.auto = true
	d.settleChange()
	d.ops.progress(op, api.StepChecking, 0, 0)
	if f := d.state.Get().Updates.Found; f == nil || !f.Any() || !d.settings.current().Updates.AutoMods {
		d.ops.end(op)
		return nil
	}
	job, plan, problems, err := d.planChange(op.ctx, opUpdate, "", false)
	if err != nil && ctx.Err() != nil {
		d.ops.end(op)
		return err // the service ends: it is still due when it starts again
	}
	if reasons := heldBy(plan, append(problems, cause(op, err))); len(reasons) > 0 {
		d.ops.end(op)
		d.hold(forgotten, reasons...)
		return nil
	}
	d.log.Print("applying the updates by itself")
	err = d.stream(ctx, op, func(emit func(api.Progress)) (api.Progress, error) {
		if names := jarNames(plan.Unchecked); names != "" {
			warn(emit, i18n.Message{Key: "update.unchecked", Args: []string{names}})
		}
		return d.change(op, job, "", false, emit)
	}, func(p api.Progress) {
		if p.Warning.Key != "" {
			d.log.Printf("automatic update: %s", english(&api.Error{Msgs: []i18n.Message{p.Warning}}))
		}
	})
	if err != nil && ctx.Err() == nil { // never again every minute
		d.hold(forgotten, heldBy(api.ChangePlan{}, []error{err})...)
	}
	return nil
}

// heldBy is why a plan of the updates waits for a person, from the plan and its
// problems; nil errors are none.
func heldBy(plan api.ChangePlan, problems []error) []i18n.Message {
	var deps, off, older []string
	var out []i18n.Message
	for _, m := range plan.Mods {
		if m.Dependency {
			deps = append(deps, m.Name)
		}
		if m.Older && !m.Disabled {
			older = append(older, m.Name)
		}
	}
	for _, j := range plan.Unchecked {
		if j.Why == string(mods.UnknownDependency) {
			deps = append(deps, j.Name)
		}
	}
	for _, j := range plan.Off {
		off = append(off, j.Name)
	}
	add := func(key string, names []string) {
		if len(names) > 0 {
			out = append(out, i18n.Message{Key: key, Args: []string{strings.Join(names, ", ")}})
		}
	}
	add("update.held.dependency", deps)
	add("update.held.conflict", plan.Conflicts)
	add("update.held.missing", off)
	add("update.held.older", older)
	if plan.FailedBefore {
		out = append(out, i18n.Message{Key: "update.held.failed_before"})
	}
	for _, p := range problems {
		if p == nil {
			continue
		}
		msgs := api.Messages(p)
		if len(msgs) == 0 {
			msgs = []i18n.Message{{Key: "api.internal"}}
		}
		switch msgs[0].Key {
		case "update.no_space":
			out = append(out, i18n.Message{Key: "update.held.room"})
		default:
			out = append(out, msgs...)
		}
	}
	return out
}

func jarNames(jars []state.Jar) string {
	var names []string
	for _, j := range jars {
		names = append(names, j.Name)
	}
	return strings.Join(names, ", ")
}

// hold saves why the automatic apply waits, and says it in the log when it is new,
// unless what was found has been forgotten since forgotten.
func (d *daemon) hold(forgotten uint64, why ...i18n.Message) {
	same := func(h *state.Failure) bool { return h != nil && slices.EqualFunc(h.Reason, why, sameMessage) }
	if len(why) == 0 || same(d.state.Get().Updates.Held) {
		return
	}
	now, held := d.o.now().UTC(), false
	saved := d.state.Update(func(s *state.State) {
		if held = d.forgotten.Load() == forgotten && !same(s.Updates.Held); held {
			s.Updates.Held = &state.Failure{At: now, Reason: why}
		}
	})
	if err := d.syncedLater(saved, "why the updates wait"); err != nil {
		d.log.Printf("cannot save why the updates wait: %v", err)
	} else if held {
		d.log.Printf("the updates wait: %s", english(&api.Error{Msgs: why}))
	}
}

func sameMessage(a, b i18n.Message) bool { return a.Key == b.Key && slices.Equal(a.Args, b.Args) }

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
	can := func() bool { return !d.creating.Load() && d.servesNow() }
	return task{name: "automatic backup", due: d.dueBackup, can: can, run: d.automaticBackup}
}

// automaticBackup is made only while Minecraft runs: otherwise it stays due.
func (d *daemon) automaticBackup(ctx context.Context) error {
	op, err := d.ops.begin(opBackup, asker{})
	if err != nil {
		return busyOnly(err)
	}
	defer d.ops.end(op)
	d.ops.restarting(op, d.settings.current().Backups.StopServer) // before looking at Minecraft, so that no force is missed
	if !d.runs() {
		return nil
	}
	info, err := d.automatic(op)
	if err != nil && ctx.Err() != nil {
		return err // the service ends: it is still due when it starts again
	}
	now := d.o.now().UTC() // the wall clock, never the monotonic one
	retry := now.Add(min(retryFailed, d.settings.current().Backups.Every))
	if msgs := api.Messages(err); len(msgs) > 0 && msgs[0].Key == "backup.not_steady" {
		return nil // nothing was made: it stays due
	}
	if c, ok := errors.AsType[cancellation](err); ok && c.key == keyReplaced {
		return nil // as when Minecraft is stopped: it stays due
	} else if ok && c.key == keyCancelled { // somebody did not want it now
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
// the backup and always starts it again. Its error is of the copy, or why op was cancelled
// before it, whatever happens to that start.
func (d *daemon) automatic(op *operation) (backup.Info, error) {
	quiet := func(api.Progress) {}
	if !d.settings.current().Backups.StopServer {
		info, err := d.backUp(op, backup.Automatic, "", "", false, quiet)
		if err != nil {
			err = cause(op, err)
		}
		return info, err
	}
	if _, err := d.planBackup(op.ctx); err != nil { // before anybody is warned
		return backup.Info{}, cause(op, err)
	}
	var wait time.Duration
	reminders := []time.Duration{0}
	if w := d.o.backupWarnings; len(w) > 0 {
		wait, reminders = w[0], append(slices.Clone(w[1:]), 0)
	}
	if err := d.warnFor(op, wait, reminders, false, "game.backup_stop"); err != nil {
		return backup.Info{}, cause(op, err)
	}
	d.ops.progress(op, api.StepStopping, 0, 0)
	if err := d.halt(op.ctx); err != nil {
		return backup.Info{}, cause(op, err)
	}
	if err := d.ops.fix(op); err != nil {
		return backup.Info{}, cause(op, err)
	}
	info, err := d.makeBackup(op, backup.Automatic, quiet)
	if err == nil {
		d.madeBackup(op, "", info.ID)
	} else {
		err = cause(op, err)
	}
	if err := d.launch(op, true, failed); err != nil && !leftStopped(err) {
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
