// SPDX-License-Identifier: GPL-3.0-only

// Package supervisor runs the Minecraft server: it launches Java, watches it,
// stops it and starts it again when it crashes.
package supervisor

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

type Phase string

const (
	Stopped  Phase = "stopped"
	Starting Phase = "starting" // also while waiting to start again after a crash, without a PID
	Running  Phase = "running"
	Stopping Phase = "stopping"
	Failed   Phase = "failed" // and it will not start again by itself
)

// Snapshot is the state of the server at one moment.
type Snapshot struct {
	Phase    Phase
	Since    time.Time
	PID      int          // 0 if Java is not running
	Started  time.Time    // when this Java was launched, which tells it from any other; zero without it
	Reason   i18n.Message // what went wrong; its Key is empty if nothing did
	RSSBytes uint64       // 0 if it is not known
	StopStep StopStep     // only while stopping, and empty until Minecraft says something
	Closing  bool         // Minecraft has said that it stops, whoever told it to, also if Phase is still running
}

// StopStep is what Minecraft has said that it is doing while it stops. After the last one
// it only ends.
type StopStep string

const (
	SavingPlayers StopStep = "players" // and it disconnects them
	SavingWorld   StopStep = "world"   // there is nobody connected any more
)

// Options configure a Supervisor. Dir, Command and State are required.
type Options struct {
	Dir string
	// Command returns the program to run in Dir. It is asked before every launch.
	Command func() (name string, args []string, err error)
	// StartTimeout is how long a start may take before Reason says that it is
	// slow, DefaultStartTimeout by default.
	StartTimeout func(firstStart bool) time.Duration
	// WorldFrom, which may be nil, returns the game version of a change whose world
	// the new version converts, or "". It is asked before every launch.
	WorldFrom func() string
	// StopTimeout is how long Stop waits, 60 s by default.
	StopTimeout  func() time.Duration
	RestartDelay time.Duration // after a crash, 5 s by default
	State        *state.Store
	Now          func() time.Time
	// JVMErrors gets Java's stderr. It is a file so that Java writes to it
	// directly and keeps doing so if this process is replaced.
	JVMErrors *os.File
	// OnChange, which may be nil, is called after every change of phase or reason,
	// one call at a time and in order, with the state at that moment but without
	// RSSBytes. Nothing waits for it, and if it panics the call is abandoned and logged.
	OnChange func(Snapshot)
	// Log, which may be nil, gets what goes wrong without anyone to tell.
	Log *log.Logger
	// Exited, which may be nil, is only for tests. It is called when Java has ended:
	// first before this knows it, with known false, and then before it is collected.
	Exited func(known bool)
}

// Error is a problem with a translatable description.
type Error struct {
	Msg i18n.Message
	Err error
}

func (e *Error) Error() string         { return i18n.New("en").M(e.Msg) }
func (e *Error) Unwrap() error         { return e.Err }
func (e *Error) Message() i18n.Message { return e.Msg }

func msg(key string, args ...string) i18n.Message { return i18n.Message{Key: key, Args: args} }

func sentinel(key string) error { return &Error{Msg: msg(key)} }

var (
	ErrNotRunning     = sentinel("supervisor.not_running")
	ErrMultiline      = sentinel("supervisor.multiline")
	ErrNotReading     = sentinel("supervisor.not_reading")                                 // the line may still be read later
	ErrNotSent        = error(&Error{Msg: msg("supervisor.not_sent"), Err: ErrNotReading}) // it will not
	ErrStopTimeout    = sentinel("supervisor.stop_timeout")
	ErrStopping       = sentinel("supervisor.stopping")
	ErrStartCancelled = sentinel("supervisor.start_cancelled")
	ErrShuttingDown   = sentinel("supervisor.shutting_down")
	ErrHandingOver    = sentinel("supervisor.handing_over")
)

// Supervisor owns the Java process. Its methods are safe for concurrent use.
//
// Between a Start and the moment when the server is stopped or failed there is
// one session, with one goroutine that launches Java, waits for it and saves the
// state. The methods only tell it to end, so nothing happens out of order.
type Supervisor struct {
	o Options

	mu sync.Mutex // never held while waiting or using the disk
	// noting is held from a Stop, a Halt or a force being accepted until who asked has
	// noted it, so that what they note is in the order of what happened. Taken before mu.
	noting   sync.Mutex
	phase    Phase
	since    time.Time
	reason   i18n.Message
	session  *session      // nil when stopped or failed
	proc     *process      // nil when there is no Java
	closed   bool          // by Shutdown
	termedAt time.Time     // when the last crash was a SIGTERM: what was recorded
	detached chan struct{} // closed by Resume; nil if this is in charge
	gaveUp   bool          // it failed and has not been launched since; also in the state, if it could be saved
	// failedTail is what the last Java of the session wrote, if it ended by itself before it was
	// ready and none was ready after it. Guarded by mu.
	failedTail []string

	subMu sync.Mutex
	subs  map[chan string]struct{}

	changes   []Snapshot    // still to be passed to OnChange
	delivered chan struct{} // closed when they have been; nil if there are none

	// observe is called on every change, with mu held. Only tests set it.
	observe func(Phase, i18n.Message)
}

// DefaultStartTimeout is how long a start may take: 300 s, and 600 s when there is
// no world yet.
func DefaultStartTimeout(firstStart bool) time.Duration {
	if firstStart {
		return 600 * time.Second
	}
	return 300 * time.Second
}

func New(o Options) *Supervisor {
	if o.StartTimeout == nil {
		o.StartTimeout = DefaultStartTimeout
	}
	if o.WorldFrom == nil {
		o.WorldFrom = func() string { return "" }
	}
	if o.StopTimeout == nil {
		o.StopTimeout = func() time.Duration { return time.Minute }
	}
	if o.RestartDelay == 0 {
		o.RestartDelay = 5 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = log.New(io.Discard, "", 0)
	}
	return &Supervisor{o: o, phase: Stopped, since: o.Now(), subs: make(map[chan string]struct{})}
}

// locked runs f with mu held, and lets it go also if f panics.
func (s *Supervisor) locked(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

// set changes the phase and its reason. mu must be held.
func (s *Supervisor) set(phase Phase, reason i18n.Message) {
	changed := phase != s.phase || !sameMessage(reason, s.reason)
	if phase != s.phase {
		s.phase, s.since = phase, s.o.Now()
	}
	s.reason = reason
	if s.observe != nil {
		s.observe(phase, reason)
	}
	if changed && s.o.OnChange != nil {
		s.announce(s.now())
	}
}

// now is the current state, without RSSBytes. mu must be held.
func (s *Supervisor) now() Snapshot {
	snap := Snapshot{Phase: s.phase, Since: s.since, Reason: s.reason}
	if s.proc != nil {
		snap.PID, snap.Started = s.proc.os.Pid, s.proc.started
		snap.Closing = s.proc.stopStep != ""
		if s.phase == Stopping {
			snap.StopStep = s.proc.stopStep
		}
	}
	return snap
}

// Snapshot returns the current state.
func (s *Supervisor) Snapshot() Snapshot {
	s.mu.Lock()
	snap := s.now()
	s.mu.Unlock()
	if snap.PID != 0 {
		snap.RSSBytes = rss(snap.PID)
	}
	return snap
}

// LastLogin returns when Minecraft last said that a player logged in to the Java that
// runs now, or zero. A handover passes it on. Its answer to a ping can be older than that.
func (s *Supervisor) LastLogin() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proc == nil {
		return time.Time{}
	}
	return s.proc.login
}

// Start launches Java and returns, without waiting for Minecraft to be ready. If
// it cannot be launched the phase is failed. ctx only limits the wait: once
// begun, the start goes on.
//
//   - While starting, running or waiting to start again: does nothing.
//   - While stopping: ErrStopping.
//   - After Shutdown: ErrShuttingDown.
//   - If something stops the server before Java is launched: ErrStartCancelled.
func (s *Supervisor) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ss, err := s.begin()
	if ss == nil {
		return err
	}
	select {
	case <-ss.launched:
		return ss.launchErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// begin is the first half of Start: it makes a session, unless there is one or Start is
// refused. Then it returns nil and the error, if any.
func (s *Supervisor) begin() (*session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.blocked() != nil:
		return nil, s.blocked()
	case s.session != nil && s.session.ending:
		return nil, ErrStopping
	case s.session != nil:
		return nil, nil
	}
	ss := newSession()
	ss.forgetCrashes = s.gaveUp
	s.session, s.failedTail = ss, nil
	go s.run(ss, nil) // what it changes, it changes with mu: after Starting
	s.set(Starting, i18n.Message{})
	return ss, nil
}

// Stop asks Minecraft to save and exit, waits for it and remembers that it was
// on purpose. It never kills: after StopTimeout it returns ErrStopTimeout and
// the server goes on stopping. If the state cannot be saved the server stops all
// the same, but the error says that it may start again by itself.
//
//   - While stopped or failed: only remembers it.
//   - While starting: Minecraft stops when its start ends.
//   - While waiting to start again, or before Java is launched: cancels it.
//   - While stopping: waits for the same stop.
//   - After Shutdown: ErrShuttingDown.
func (s *Supervisor) Stop(ctx context.Context) error { return s.stop(ctx, stayDown, nil) }

// StopThen is Stop, and calls accepted once the Stop is accepted, before it waits. If it
// is refused, accepted is not called.
func (s *Supervisor) StopThen(ctx context.Context, accepted func()) error {
	return s.stop(ctx, stayDown, accepted)
}

// Halt is Stop for who is going to start the server again. Instead of remembering
// the stop, it withdraws any that was remembered, so if the rest does not happen
// the server starts with the next service. Of a Stop and a Halt that overlap, the
// last one counts. If ctx has ended already it does nothing.
func (s *Supervisor) Halt(ctx context.Context) error { return s.stop(ctx, startAgain, nil) }

// HaltThen is Halt, and calls accepted once the Halt is accepted, before it waits.
// If it is refused, accepted is not called. Until it returns, no other Stop or Halt is
// accepted, so what accepted notes keeps the order of what happens.
func (s *Supervisor) HaltThen(ctx context.Context, accepted func()) error {
	return s.stop(ctx, startAgain, accepted)
}

func (s *Supervisor) stop(ctx context.Context, in intent, accepted func()) error {
	ss, err := s.accept(ctx, in, accepted)
	if err != nil {
		return err
	}
	timeout := time.NewTimer(s.o.StopTimeout())
	defer timeout.Stop()
	select {
	case <-ss.done:
		return ss.stopErr
	case <-ctx.Done():
		return ctx.Err()
	case <-timeout.C:
		return ErrStopTimeout
	}
}

// accept is the first half of stop: it makes the session end, if it is allowed, and calls
// accepted then.
func (s *Supervisor) accept(ctx context.Context, in intent, accepted func()) (*session, error) {
	s.noting.Lock()
	defer s.noting.Unlock()
	ss, err := s.ending(ctx, in)
	if err != nil {
		return nil, err
	}
	if accepted != nil {
		accepted()
	}
	return ss, nil
}

// ending makes the session end, if it is allowed, and returns it.
func (s *Supervisor) ending(ctx context.Context, in intent) (*session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.blocked(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); in == startAgain && err != nil {
		return nil, err
	}
	ss := s.session
	if ss == nil {
		// A session that ends at once: it saves the state in its turn.
		ss = newSession()
		ss.end(in)
		s.session = ss
		go s.run(ss, nil)
	} else {
		s.end(ss, in)
	}
	return ss, nil
}

// end makes the session end. mu must be held.
func (s *Supervisor) end(ss *session, in intent) {
	ss.end(in)
	if s.phase != Stopping {
		s.set(Stopping, i18n.Message{})
	}
}

// Killing is what a Kill has done.
type Killing struct {
	// Cancelled is true if there was no Java: it was going to be launched, and it will not.
	Cancelled bool
	// Kept is true if it came during a Halt, which is then a stop.
	Kept bool
	// Stays is true if it is remembered as a stop: not when it helps a Halt, or when this
	// service is shutting down, and then the server starts with the next one.
	Stays   bool
	p       *process // the Java that got the force, or nil
	crashed bool     // there was no Java because the last one had crashed
}

// Outcome is what a force did, as far as it is known.
type Outcome int

const (
	// Unseen is when Java has not been seen to end: it may be stuck in the system, or
	// it may have ended by itself just before.
	Unseen  Outcome = iota
	Forced          // Java ended because of the force, without saving
	Ended           // Java had ended by itself, or there was none
	Crashed         // Java had crashed by itself, or had crashed and was not launched again yet
)

func (o Outcome) String() string {
	return [...]string{Unseen: "unseen", Forced: "forced", Ended: "ended", Crashed: "crashed"}[o]
}

// Outcome says whether Java ended because of the signal, or by itself, or had crashed,
// waiting until it is seen or ctx ends.
func (k Killing) Outcome(ctx context.Context) Outcome {
	if k.p == nil {
		if k.crashed {
			return Crashed
		}
		return Ended
	}
	select {
	case <-k.p.settled:
		switch {
		case k.p.killed && k.p.last.signal == syscall.SIGKILL:
			return Forced
		case k.p.crash:
			return Crashed
		}
		return Ended
	case <-ctx.Done():
		return Unseen
	}
}

// KillIf sends SIGKILL to Java unless allow returns an error. allow sees the snapshot under
// lock; again=true marks it as part of a Halt. noted runs before any other Stop or Halt is
// accepted. allow must not call s.
//
// It ends Java at once, without saving the world, and does not wait for it. It counts
// as a stop on purpose, unless Shutdown came first.
//
//   - While stopped or failed: ErrNotRunning.
//   - While waiting to start again, or before Java is launched: cancels it.
func (s *Supervisor) KillIf(allow func(Snapshot) (again bool, err error), noted func(Killing)) (k Killing, err error) {
	s.noting.Lock()
	defer s.noting.Unlock()
	k, err = s.kill(allow)
	if err == nil && noted != nil {
		noted(k)
	}
	return k, err
}

func (s *Supervisor) kill(allow func(Snapshot) (again bool, err error)) (k Killing, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.detached != nil {
		return k, ErrHandingOver
	}
	if s.session == nil {
		return k, ErrNotRunning
	}
	again, err := allow(s.now())
	if err != nil {
		return k, err
	}
	ss := s.session
	k.Kept = ss.ending && ss.intent == startAgain && !again && !s.closed
	switch p := s.proc; {
	case p == nil:
		k.Cancelled, k.crashed = true, ss.crashed
	default:
		if !p.exited {
			switch err := p.os.Kill(); {
			case err == nil:
				p.killed = true
			case !errors.Is(err, os.ErrProcessDone): // it has just ended by itself
				return Killing{}, &Error{Msg: msg("supervisor.cannot_kill", i18n.Reason(err)), Err: err}
			}
		}
		k.p, p.forced = p, true
	}
	in := stayDown
	if s.closed {
		in = unsaid
	} else if again {
		in = startAgain
	}
	k.Stays = in == stayDown
	s.end(ss, in)
	return k, nil
}

// Shutdown is for when this service is told to exit. It sends SIGTERM to Java,
// which makes Minecraft save, and waits for it. Nothing can be started any more,
// but it does not count as a stop on purpose: the server starts at next boot. If
// Java got the SIGTERM before and that was taken for a crash, it is forgotten.
//
// It can be called at any moment and more than once. If ctx ends first Java is
// still alive. The error is about the state if that could not be saved.
func (s *Supervisor) Shutdown(ctx context.Context) error {
	s.Resume()
	var ss *session
	s.locked(func() {
		s.closed = true
		if ss = s.session; ss != nil {
			if s.proc != nil {
				s.proc.os.Signal(syscall.SIGTERM) // it fails only if Java is gone
			}
			s.end(ss, unsaid)
		}
	})
	if ss != nil {
		select {
		case <-ss.done:
		case <-ctx.Done():
			return ctx.Err()
		}
		if ss.stopErr != nil {
			return ss.stopErr
		}
	}
	return s.forgetTermed()
}

// AutoStart reports whether the server should be started when this service
// starts: always, unless it was stopped on purpose since the machine booted.
func (s *Supervisor) AutoStart() bool {
	st := s.o.State.Get()
	if !st.StoppedOnPurpose {
		return true
	}
	boot, err := state.BootID()
	return err != nil || boot != st.BootID
}
