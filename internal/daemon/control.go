// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"errors"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mcout"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
	"github.com/Canario0/minecraft-server/internal/trylock"
)

const (
	maxDetail     = 200       // bytes of a command that the history keeps
	maxReplyBytes = 256 << 10 // a flood of output ends the reply to a command
)

// manifest returns the one of the server, or why there is no usable server.
func (d *daemon) manifest() (instance.Manifest, error) {
	m, err := instance.ReadManifest(d.p.ServerDir)
	if errors.Is(err, os.ErrNotExist) {
		return m, api.Fail(http.StatusConflict, "daemon.not_configured")
	}
	return m, err
}

// record leaves in the log and in the history who asked for what. Not being able
// to save it does not prevent the action.
func (d *daemon) record(user, action, detail string) {
	d.recordAll(user, action, []string{detail})
}

// recordAll is record for several things done at once: an entry for each, all at
// the same time.
func (d *daemon) recordAll(user, action string, details []string) {
	now := d.o.now()
	var events []state.Event
	for _, detail := range details {
		events = append(events, d.event(now, user, action, detail))
	}
	err := d.state.Update(func(s *state.State) {
		for _, e := range events {
			s.Record(e)
		}
	})
	if err != nil {
		d.log.Printf("cannot save the history: %v", err)
	}
}

// event is what record saves, and leaves in the log.
func (d *daemon) event(at time.Time, user, action, detail string) state.Event {
	d.logEvent(user, action, detail)
	return state.Event{At: at, User: user, Action: action, Detail: i18n.Clip(detail, maxDetail)}
}

func (d *daemon) logEvent(user, action, detail string) {
	if detail == "" {
		d.log.Print(who(user, action))
	} else {
		d.log.Printf("%s: %q", who(user, action), detail)
	}
}

// who says in the log what was done and by whom. No user means nobody asked: the
// schedule made the backup, or the change came from outside.
func who(user, action string) string {
	switch {
	case user != "":
		return action + " by " + user
	case action == opBackup:
		return "automatic backup"
	}
	return action
}

// operate runs f as the only operation in progress. It does not depend on the
// client: a restart must not be left halfway because someone pressed Ctrl+C.
func (d *daemon) operate(name string, by asker, f func(op *operation) error) error {
	op, err := d.ops.begin(name, by)
	if err != nil {
		return err
	}
	defer d.ops.end(op)
	return d.outcome(op, f(op))
}

// outcome logs how op ended and, if it was cancelled, says why.
func (d *daemon) outcome(op *operation, err error) error {
	if err == nil || errors.Is(err, api.ErrAlreadyStopped) {
		return err
	}
	err = cause(op, err)
	if errors.Is(err, supervisor.ErrStopTimeout) || errors.Is(err, errRestartLate) {
		if snap := d.sup.Snapshot(); snap.Phase == supervisor.Stopping {
			d.overdue.Store(&snap.Since)
		}
	}
	d.log.Printf("%s failed: %s", op.name, english(err))
	return err
}

// cause is err, or why op was cancelled if that is what ended it.
func cause(op *operation, err error) error {
	// A launch that was cut short has its own error. It may first see the server that
	// stopped because of it, and not that it was cut short.
	why := context.Cause(op.ctx)
	if c, ok := why.(cancellation); ok && c.key == keyReplaced || why != nil && (errors.Is(err, context.Canceled) || errors.Is(err, supervisor.ErrStartCancelled)) {
		return why
	}
	return err
}

func (d *daemon) Start(user string) error {
	return d.operate(opStart, asker{user: user}, func(op *operation) error {
		if _, err := d.manifest(); err != nil {
			return err
		}
		if err := d.unfinishedChange(); err != nil {
			return err
		}
		d.record(user, opStart, "")
		return d.launch(op, false, nil)
	})
}

// isRun fails if the Minecraft that there is was not launched at started, unless that is zero.
func (d *daemon) isRun(started time.Time) error {
	if !started.IsZero() && !d.sup.Snapshot().Started.Equal(started) {
		return api.Fail(http.StatusConflict, "daemon.other_run")
	}
	return nil
}

func (d *daemon) Stop(user string, o api.StopOptions) error {
	if err := d.isRun(o.Started); err != nil { // before it takes the place of a restart
		return err
	}
	return d.operate(opStop, asker{user: user, id: o.ID}, func(op *operation) error {
		if err := d.isRun(o.Started); err != nil {
			return err
		}
		phase := d.sup.Snapshot().Phase
		// A server whose manifest broke while it was running can be stopped.
		if phase == supervisor.Stopped {
			if _, err := d.manifest(); err != nil {
				return err
			}
		}
		// Unless it has ended a start or a restart, there is nothing to stop. It stays
		// stopped all the same, as after any other stop.
		if !op.took && (phase == supervisor.Stopped || phase == supervisor.Failed) {
			if err := d.sup.Stop(op.ctx); err != nil {
				return err
			}
			return api.ErrAlreadyStopped
		}
		if err := d.warnPlayers(op, o.Now); err != nil {
			return err
		}
		// Only once it is accepted, in its order with a restart.
		return d.sup.StopThen(op.ctx, func() { d.record(user, opStop, "") })
	})
}

// errRestartLate is ErrStopTimeout for who waits for a restart, which goes on.
var errRestartLate error = api.Fail(http.StatusConflict, "daemon.restart_late")

// Restart can return before the operation ends: if Minecraft takes too long to stop, it
// is started all the same when it does.
func (d *daemon) Restart(user string, o api.StopOptions) error {
	op, err := d.ops.begin(opRestart, asker{user: user, id: o.ID})
	if err != nil {
		return err
	}
	goesOn := false
	defer func() {
		if !goesOn {
			d.ops.end(op)
		}
	}()
	if err := d.isRun(o.Started); err != nil {
		return d.outcome(op, err)
	}
	if _, err := d.manifest(); err != nil {
		return d.outcome(op, err) // before stopping a server that could not start again
	}
	if err := d.warnPlayers(op, o.Now); err != nil {
		return d.outcome(op, err)
	}
	// Only once it is accepted: it is refused if this service is shutting down.
	err = d.sup.HaltThen(op.ctx, func() { d.record(user, opRestart, "") })
	if errors.Is(err, supervisor.ErrStopTimeout) {
		goesOn = true
		d.background("restart", func() {
			defer d.ops.end(op)
			d.outcome(op, d.startAgain(op, d.halt(op.ctx)))
		})
		return d.outcome(op, errRestartLate)
	}
	return d.outcome(op, d.startAgain(op, err))
}

// halt stops Minecraft for whoever starts it again, however long it takes to save.
func (d *daemon) halt(ctx context.Context) error {
	err := d.sup.Halt(ctx)
	for errors.Is(err, supervisor.ErrStopTimeout) {
		err = d.sup.Halt(ctx)
	}
	return err
}

// startAgain is the second half of a restart. err is how the first one ended.
func (d *daemon) startAgain(op *operation, err error) error {
	if err != nil {
		return err
	}
	return d.launch(op, false, nil)
}

// Kill is for a person, who saw in the status a Minecraft launched at o.Started. It is not
// an operation: it must work when one is stuck. Minecraft stays stopped, so it replaces a
// restart like a stop does, unless o names that restart: then it is how it gets done.
// The answer says whether Java ended because of it, or by itself just before, or had crashed
// by itself, or whether that is not known because it has not been seen to end yet.
func (d *daemon) Kill(user string, o api.KillOptions) (api.Killed, error) {
	during := d.ops.restarter()
	killed, err := d.killRun(user, o, during)
	if !errors.Is(err, supervisor.ErrNotRunning) || o.Restart != "" {
		return killed, err
	}
	// Java had ended before the force, which stops it like always.
	switch found, goesOn := d.ops.force(user); {
	case !found:
		return d.killRun(user, o, during) // an operation may have launched it and ended meanwhile
	case goesOn: // saved now: the next service may have to finish the operation
		err = d.sup.StopThen(d.ops.base, func() { d.record(user, opStop, "") })
	default:
		err = d.endRestart(user)
	}
	if err != nil {
		return api.Killed{}, err
	}
	return api.Killed{Outcome: api.Ended}, nil
}

// killRun is Kill for a Minecraft that there is. Who saw none means the one that during
// launched, which is the operation that there was when the force came, or nil.
func (d *daemon) killRun(user string, o api.KillOptions, during *operation) (api.Killed, error) {
	var killed api.Killed
	_, err := d.sup.KillIf(func(snap supervisor.Snapshot) (again bool, err error) {
		if !snap.Started.Equal(o.Started) && !(o.Started.IsZero() && o.Restart == "" && d.ops.isRunOf(during, snap.Started)) {
			return false, api.Fail(http.StatusConflict, "daemon.other_run")
		}
		if o.Restart == "" {
			d.ops.force(user) // before Minecraft ends, or it would start it again
			return false, nil
		}
		if !d.ops.restartWaits(o.Restart) {
			return false, api.Fail(http.StatusConflict, "daemon.force_restart")
		}
		return true, nil
	}, func(k supervisor.Killing) { killed = d.noteKill(user, k) })
	if err != nil {
		return api.Killed{}, err
	}
	return killed, nil
}

// noteKill waits to see how Java ended after a force, notes it in the history in its
// order, and returns what to answer.
func (d *daemon) noteKill(user string, k supervisor.Killing) api.Killed {
	if d.o.killing != nil {
		d.o.killing()
	}
	// Java ends at once with the signal, unless it is stuck in the kernel.
	seen, cancel := context.WithTimeout(context.Background(), d.o.killSeen)
	defer cancel()
	switch outcome := k.Outcome(seen); {
	case outcome == supervisor.Forced:
		d.record(user, "kill", "")
		return api.Killed{Outcome: api.Forced}
	case outcome == supervisor.Unseen:
		d.record(user, "kill", api.Unseen)
		return api.Killed{Outcome: api.Unseen}
	case outcome == supervisor.Crashed:
		// It had crashed by itself, and the force keeps it stopped, unless a restart goes on
		// or this service shuts down.
		if k.Stays {
			d.record(user, opStop, api.Crashed)
		}
		return api.Killed{Outcome: api.Crashed}
	case k.Cancelled && k.Stays, k.Kept:
		// It was going to start again, and it will not.
		d.record(user, opStop, "")
	}
	// Otherwise Java had ended by itself, and that is what is said of it.
	return api.Killed{Outcome: api.Ended}
}

// endRestart is Kill for a restart that has ended one Minecraft and has not launched the
// next. Nobody agreed to end that one without saving, so if it gets to be launched it is
// stopped like any other.
func (d *daemon) endRestart(user string) error {
	return d.operate(opStop, asker{user: user, sure: true}, func(op *operation) error { // it waits for the restart
		return d.sup.StopThen(op.ctx, func() { d.record(user, opStop, "") })
	})
}

// launch starts Minecraft and waits until it is ready or failed. Meanwhile a stop
// can take over. If it is not patient it also ends when the start is taking too
// long, although the start goes on. onReason, which may be nil, gets what goes
// wrong before that, and ends the wait if it returns true.
func (d *daemon) launch(op *operation, patient bool, onReason func(i18n.Message) (end bool)) error {
	d.ops.yield(op)
	if err := d.ignite(op); err != nil {
		return err
	}
	return d.ready(op, patient, onReason)
}

// Why an operation that was changing files did not start Minecraft.
var (
	errStaysForced  error = api.Fail(http.StatusConflict, "daemon.stays_forced")
	errStaysStopped error = api.Fail(http.StatusConflict, "daemon.stays_stopped") // it was already
)

// leftStopped reports whether err is one of those, which are no failure.
func leftStopped(err error) bool {
	return errors.Is(err, errStaysForced) || errors.Is(err, errStaysStopped)
}

// ignite launches Java for op. A change calls it alone: no stop takes over from a change.
func (d *daemon) ignite(op *operation) error {
	d.ops.starting(op)
	if err := d.ops.staysStopped(op); err != nil {
		return err
	}
	if err := d.sup.Start(op.ctx); err != nil {
		if stays := d.ops.staysStopped(op); stays != nil { // the force cancelled the start
			d.endForced(op)
			return stays
		}
		return err
	}
	d.ops.launched(op, d.sup.Snapshot().Started)
	return nil
}

// endForced ends the Minecraft that op launched while somebody forced a stop, and waits.
func (d *daemon) endForced(op *operation) {
	d.sup.KillIf(func(supervisor.Snapshot) (bool, error) { return false, nil }, nil)
	if err := d.sup.Stop(op.ctx); err != nil {
		d.log.Printf("cannot leave Minecraft stopped: %s", english(err))
	}
}

// ready is the wait of launch, once Java is launched.
func (d *daemon) ready(op *operation, patient bool, onReason func(i18n.Message) (end bool)) error {
	last := ""
	for {
		snap := d.sup.Snapshot()
		stays := d.ops.staysStopped(op) // after the look, which may be of what the force did
		switch {
		case snap.Phase == supervisor.Running:
			return nil
		case stays != nil:
			d.endForced(op)
			return stays
		case snap.Phase == supervisor.Failed,
			snap.Phase == supervisor.Stopped && snap.Reason.Key != "",
			!patient && snap.Reason.Key == "supervisor.slow_start":
			return &supervisor.Error{Msg: snap.Reason}
		case snap.Phase == supervisor.Stopped:
			return supervisor.ErrStartCancelled
		}
		if snap.Reason.Key != last && snap.Reason.Key != "" && onReason != nil && onReason(snap.Reason) {
			return &supervisor.Error{Msg: snap.Reason}
		}
		last = snap.Reason.Key
		select {
		case <-op.ctx.Done():
			return op.ctx.Err()
		case <-time.After(d.o.poll):
		}
	}
}

func (d *daemon) Command(ctx context.Context, user, line string) ([]string, error) {
	if strings.ContainsFunc(line, api.Invisible) {
		return nil, api.Fail(http.StatusBadRequest, "daemon.control_chars")
	}
	if d.sup.Snapshot().Phase != supervisor.Running {
		if _, err := d.manifest(); err != nil {
			return nil, err // there is no server
		}
		return nil, supervisor.ErrNotRunning
	}
	// First of all, because with it a handoff waits for the answer.
	if err := d.useConsole(ctx, true); err != nil {
		return nil, err
	}
	defer d.console.RUnlock()
	d.record(user, "command", line)
	return d.askLocked(user, line)
}

// useConsole locks the console for a command, unless there is going to be a handoff or
// ctx ends. A person's command is refused at once while a backup has the console.
func (d *daemon) useConsole(ctx context.Context, person bool) error {
	return trylock.Wait(ctx, d.console.TryRLock, func() error {
		switch {
		case d.handing.Load():
			return supervisor.ErrHandingOver
		case person && d.backingUp.Load():
			return d.busy(opBackup)
		}
		return nil
	})
}

// holdConsole locks the console for a backup alone, waiting at most wait. Until
// letConsole, a person's command is refused.
func (d *daemon) holdConsole(ctx context.Context, wait time.Duration) error {
	mine := d.backingUp.CompareAndSwap(false, true) // another holder's refusal stays
	end := time.Now().Add(wait)
	err := trylock.Wait(ctx, d.console.TryLock, func() error {
		switch {
		case d.handing.Load():
			return supervisor.ErrHandingOver
		case time.Now().After(end):
			return api.Fail(http.StatusConflict, "backup.console_busy")
		}
		return nil
	})
	if err != nil && mine {
		d.backingUp.Store(false)
	}
	return err
}

func (d *daemon) letConsole() {
	d.backingUp.Store(false)
	d.console.Unlock()
}

func (d *daemon) ask(ctx context.Context, user, line string) ([]string, error) {
	if err := d.useConsole(ctx, false); err != nil {
		return nil, err
	}
	defer d.console.RUnlock()
	return d.askLocked(user, line)
}

// askLocked sends a command to Minecraft and returns what it writes until it is silent
// for a moment, without what Minecraft says by itself (see unrelated). The console does
// not tell what is an answer and what is not. Whoever
// follows the log sees that user sent it, unless user is empty.
//
// If Minecraft owes an answer to our own list, the first one is left out. But if this
// is a list too and there is no other answer, that one is for it.
func (d *daemon) askLocked(user, line string) ([]string, error) {
	late := d.owesList(runOf(d.sup.Snapshot()))
	output, cancel := d.sup.Subscribe()
	defer cancel()
	if err := d.sup.Send(line); err != nil {
		return nil, err
	}
	if user != "" {
		d.sent.add(user, line)
	}
	var lines []string
	owed, at := "", 0 // the line that was left out, and where it goes
	reply := func() []string {
		if owed != "" && strings.TrimPrefix(strings.TrimSpace(line), "/") == "list" && !slices.ContainsFunc(lines, isListAnswer) {
			return slices.Insert(lines, at, owed)
		}
		return lines
	}
	size := 0
	dropping := false // the last line with a prefix was not of the answer
	end := time.After(d.o.maxReply)
	for size < maxReplyBytes {
		var silence <-chan time.Time // a busy Minecraft may take a while to begin its answer
		if len(lines) > 0 || owed != "" {
			silence = time.After(d.o.quiet)
		}
		select {
		case l := <-output:
			if late && isListAnswer(l) {
				late, owed, at = false, l, len(lines)
				continue
			}
			// A line without a prefix goes with the one before it, as the lines of a
			// stack trace do.
			if prefixed, other := unrelated(l); prefixed {
				dropping = other
			}
			if dropping {
				continue
			}
			lines = append(lines, l)
			size += len(l) + 1
		case <-silence:
			return reply(), nil
		case <-end:
			return reply(), nil
		case <-d.ops.base.Done():
			return reply(), nil
		}
	}
	return reply(), nil
}

var (
	// What Minecraft says by itself, at any moment: saves, lag, players who come and go,
	// and chat. Paper's console does not say the thread, so the others count too.
	byItself = regexp.MustCompile(`^(?:` +
		`Saving chunks for level '|ThreadedAnvilChunkStorage|All dimensions are saved|All chunks are saved|` +
		`Can't keep up! |Preparing spawn area|UUID of player |` +
		`[A-Za-z0-9_]{1,16} (?:joined|left) the game$|[A-Za-z0-9_]{1,16} lost connection: |` +
		`[A-Za-z0-9_]{1,16}\[[^\]]*\] logged in with entity id |` +
		`(?:\[Not Secure\] )?<[^>]+> )`)
)

// unrelated reports whether a line of the console has a prefix, and if it does, whether
// it is not an answer to a command: one from another thread than the server's, which
// answers them, or one of what the server thread says by itself.
func unrelated(line string) (prefixed, other bool) {
	l, ok := mcout.Parse(line)
	if !ok {
		return false, false
	}
	return true, !l.Server() || byItself.MatchString(l.Text)
}
