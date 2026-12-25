// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// The operations that change the server. They are also what the history calls
// them.
const (
	opSetup   = "setup"
	opStart   = "start"
	opStop    = "stop"
	opRestart = "restart"
	opReload  = "reload" // a handoff; not in the history
	opBackup  = "backup"
	opRestore = "restore"
	opUpdate  = "update"  // of the mods and the loader
	opUpgrade = "upgrade" // to another version of the game
	opMods    = "mods"    // changes to mods
	opPlayers = "players" // changes to players; the history has the commands, and this for each one in the files
	opLogs    = "logs"    // removal of old logs; not in the history

	opMaintenance = "maintenance" // closing the server to all but its administrators, or opening it
)

const (
	keyCancelled = "daemon.cancelled" // a person did not want the operation any more
	keyReplaced  = "daemon.replaced"  // somebody stopped the server
)

// cancellation is why an operation was cancelled, and by whom.
type cancellation struct{ key, user string }

func cancelledBy(user string) cancellation { return cancellation{keyCancelled, user} }
func replacedBy(user string) cancellation  { return cancellation{keyReplaced, user} }

func (c cancellation) Error() string { return english(c) }
func (c cancellation) Message() i18n.Message {
	return i18n.Message{Key: c.key, Args: []string{c.user}}
}

// operation is one change in progress. ctx ends if the service shuts down or a
// stop takes over, and its cause says which.
type operation struct {
	name   string
	user   string // who asked for it, or empty
	ctx    context.Context
	cancel context.CancelCauseFunc
	done   chan struct{}
	took   bool // it has taken the place of another one
	told   bool // set by warnFor
	auto   bool // a change that the service makes by itself, set before it begins
	// The rest is guarded by operations.mu.
	yields bool          // a stop can take over, always from a start or a restart
	again  bool          // it starts Minecraft after a stop, so a force has to do with it
	fixed  bool          // it is changing files, so a force lets it finish
	stays  error         // why it leaves Minecraft stopped; nil if it does not
	run    time.Time     // when the last Minecraft that it launched was
	info   api.Operation // what the clients see
}

// asker is who asks for an operation. The zero value is the service itself.
type asker struct {
	user, id string
	sure     bool // it is a stop that nobody can cancel, of who forced one
}

// operations lets only one operation run at a time.
type operations struct {
	mu     sync.Mutex // never held while waiting
	base   context.Context
	cancel context.CancelCauseFunc
	closed bool
	cur    *operation
	// settled reports whether the server is no longer starting: running, failed or
	// stopped. Then a start that is still in progress has nothing left to do but to end.
	// nil is never.
	settled func() bool
	// busy is the refusal while the operation called name is in progress; nil is
	// daemon.busy_ alone.
	busy func(name string) error
}

// finishing is how long a start that has nothing left to do may take to end. It looks at
// the server every poll, and it is never that long.
const finishing = time.Second

func newOperations() *operations {
	ctx, cancel := context.WithCancelCause(context.Background())
	return &operations{base: ctx, cancel: cancel}
}

// begin takes the slot, or fails naming who has it. The caller must call end. A start
// whose server is no longer starting does not refuse anybody: the status already says
// how it went, so whoever saw that waits for it to end. Nor does a removal of old logs.
func (o *operations) begin(name string, by asker) (*operation, error) {
	op, ending, brief, err := o.take(name, by)
	if ending == nil || !brief && (o.settled == nil || !o.settled()) {
		return op, err
	}
	select {
	case <-ending:
	case <-time.After(finishing):
		return nil, err
	}
	op, _, _, err = o.take(name, by)
	return op, err
}

// take is begin without waiting. If a start that may be ending or a removal of old logs,
// which is brief, has the slot, ending is when it has ended.
func (o *operations) take(name string, by asker) (op *operation, ending <-chan struct{}, brief bool, err error) {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil, nil, false, supervisor.ErrShuttingDown
	}
	prev := o.cur
	if prev != nil {
		if name != opStop || !prev.yields && !(by.sure && prev.again && !prev.fixed) {
			brief = prev.name == opLogs
			if brief || prev.info.Step == api.StepStarting {
				ending = prev.done
			}
			o.mu.Unlock()
			return nil, ending, brief, o.refuse(prev.name)
		}
		prev.cancel(replacedBy(by.user))
	}
	op = &operation{name: name, user: by.user, done: make(chan struct{}), took: prev != nil, yields: name == opStart || name == opRestart,
		again: slices.Contains([]string{opSetup, opRestart, opUpdate, opUpgrade, opMods, opRestore, opDelete}, name)}
	op.info = api.Operation{
		ID: cmp.Or(by.id, api.NewID()), Name: name, User: by.user, Since: time.Now(),
		Cancellable: slices.Contains([]string{opStop, opRestart, opBackup, opRestore, opDelete, opUpdate, opUpgrade, opMods, opPlayers, opMaintenance}, name) && !by.sure,
	}
	if op.info.Cancellable {
		op.info.Step = api.StepAsking
	} else if by.sure {
		op.info.Step = api.StepStopping
	}
	op.ctx, op.cancel = context.WithCancelCause(o.base)
	o.cur = op
	o.mu.Unlock()
	if prev != nil {
		// From here on it has either started the server or never will, so the stop
		// cannot come too early.
		<-prev.done
	}
	return op, nil, false, nil
}

func (o *operations) refuse(name string) error {
	if o.busy != nil {
		return o.busy(name)
	}
	return api.Fail(http.StatusConflict, "daemon.busy_"+name)
}

func (o *operations) end(op *operation) {
	o.mu.Lock()
	if o.cur == op {
		o.cur = nil
	}
	o.mu.Unlock()
	op.cancel(nil)
	close(op.done)
}

// yield lets a stop take over from op.
func (o *operations) yield(op *operation) {
	o.mu.Lock()
	defer o.mu.Unlock()
	op.yields = true
}

// restarting says whether op is going to start Minecraft after a stop.
func (o *operations) restarting(op *operation, is bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	op.again = is
}

// fix says that op begins to change files, or fails if it has been cancelled.
func (o *operations) fix(op *operation) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := op.ctx.Err(); err != nil {
		return err
	}
	op.fixed = true
	return nil
}

// stayStopped makes op, which is changing files, leave Minecraft stopped because of why.
func (o *operations) stayStopped(op *operation, why error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	op.stays = why
}

// staysStopped is why op must leave Minecraft stopped, or nil.
func (o *operations) staysStopped(op *operation) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return op.stays
}

// launched notes that op launched a Minecraft then.
func (o *operations) launched(op *operation, at time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	op.run = at
}

// restarter is the operation in progress, if it is going to start Minecraft, or nil.
func (o *operations) restarter() *operation {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.cur == nil || !o.cur.again {
		return nil
	}
	return o.cur
}

// isRunOf reports whether op, which may have ended or be nil, launched the Minecraft of then.
func (o *operations) isRunOf(op *operation, at time.Time) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return op != nil && (at.Equal(op.run) || o.cur == op && op.info.Step == api.StepStarting)
}

// warn says that op waits until then. If it has been cancelled, it returns an error.
func (o *operations) warn(op *operation, until time.Time) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := op.ctx.Err(); err != nil {
		return err
	}
	op.info.Step, op.info.Until = api.StepWarning, until
	return nil
}

// commit makes op no longer cancellable, or fails if it has been cancelled.
func (o *operations) commit(op *operation) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := op.ctx.Err(); err != nil {
		return err
	}
	step := ""
	if op.name == opStop || op.name == opRestart {
		step = api.StepStopping
	}
	op.info.Step, op.info.Until, op.info.Cancellable = step, time.Time{}, false
	return nil
}

func (o *operations) progress(op *operation, step string, done, total int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	op.info.Step, op.info.Done, op.info.Total = step, done, total
}

// checking shows how much of an archive op has checked.
func (d *daemon) checking(op *operation) backup.Progress {
	return func(done, total int64) { d.ops.progress(op, api.StepChecking, done, total) }
}

// starting says that op is launching Minecraft.
func (o *operations) starting(op *operation) {
	o.mu.Lock()
	defer o.mu.Unlock()
	op.info.Step = api.StepStarting
}

// cancelOne ends the operation in progress for that reason, only if it is the one called
// id and it has not been committed. late is whether Minecraft ends all the same. ended is
// closed when it has ended.
func (o *operations) cancelOne(id string, late bool, why error) (ended <-chan struct{}, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	op := o.cur
	if op == nil || op.info.ID != id {
		return nil, api.ErrOtherOperation
	}
	if o.closed {
		return nil, supervisor.ErrShuttingDown
	}
	if late || !op.info.Cancellable {
		return nil, api.ErrTooLate
	}
	op.cancel(why) // it changes nothing if somebody else has just done it
	return op.done, nil
}

// force keeps the operation in progress from starting Minecraft, for a force of user. It does
// not wait for it. found is whether there is one that would. If it is changing files it goes
// on, without that start, or else it is cancelled, as a stop does to a restart.
func (o *operations) force(user string) (found, goesOn bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	op := o.cur
	switch {
	case op == nil || !op.again:
		return false, false
	case op.fixed:
		op.stays = errStaysForced
	default:
		op.cancel(replacedBy(user))
	}
	return true, op.fixed
}

// restartWaits reports whether the operation in progress is the restart called id, and it
// waits for Minecraft to stop.
func (o *operations) restartWaits(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.cur != nil && o.cur.name == opRestart && o.cur.info.ID == id && o.cur.info.Step == api.StepStopping && o.cur.ctx.Err() == nil
}

// show returns the operation in progress for the clients, or nil.
func (o *operations) show() *api.Operation {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.cur == nil {
		return nil
	}
	info := o.cur.info
	return &info
}

// running is the operation in progress and when it began, or "".
func (o *operations) running() (name string, since time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.cur == nil {
		return "", time.Time{}
	}
	return o.cur.name, o.cur.info.Since
}

// ending is closed when the operation in progress ends; nil if there is none.
func (o *operations) ending() <-chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.cur == nil {
		return nil
	}
	return o.cur.done
}

// took is how long op has taken until now.
func (o *operations) took(op *operation) time.Duration {
	o.mu.Lock()
	defer o.mu.Unlock()
	return time.Since(op.info.Since)
}

func (o *operations) current() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.cur == nil {
		return ""
	}
	return o.cur.name
}

// close cancels the operation in progress, if there is one, and everything that
// uses base, and refuses new ones. The result is closed when the former ends.
func (o *operations) close() <-chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closed = true
	o.cancel(supervisor.ErrShuttingDown)
	if o.cur != nil {
		return o.cur.done
	}
	none := make(chan struct{})
	close(none)
	return none
}

// eta is the operation in progress and when it should end: when it began and how long the
// last one of its kind took, or else its own limit. ok is false if it cannot say, or that
// time has passed.
func (d *daemon) eta() (op string, until time.Time, ok bool) {
	op, since := d.ops.running()
	took, ok := d.state.Get().Took[op]
	if !ok && (op == opUpdate || op == opUpgrade || op == opMods) {
		took, ok = d.settings.current().Updates.StartTimeout, true
	}
	until = since.Add(took)
	return op, until, ok && until.After(time.Now())
}

// busy refuses because of the operation called name, and says when it should end if it
// is the one in progress and that can be said.
func (d *daemon) busy(name string) error {
	err := api.Fail(http.StatusConflict, "daemon.busy_"+name)
	if op, until, ok := d.eta(); ok && op == name {
		err.Msgs = append(err.Msgs, api.EndsAround(until, time.Now()))
	}
	return err
}

// timed notes in s how long op took, for when the next one of its kind should end.
func timed(s *state.State, op *operation, took time.Duration) {
	if s.Took == nil {
		s.Took = map[string]time.Duration{}
	}
	s.Took[op.name] = took
}
