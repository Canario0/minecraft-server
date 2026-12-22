// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/state"
)

const (
	maxCrashes  = 3
	crashWindow = 10 * time.Minute

	// After Java exits, how long to read what it left in the pipe. Only a process
	// of its own that keeps stdout open makes us wait that long.
	drainTimeout = time.Second
)

// intent is what the last accepted request wants for when this service starts
// again.
type intent int

const (
	unsaid     intent = iota
	stayDown          // after a Stop: until the machine boots
	startAgain        // after a Halt
)

// session goes from a Start to the moment when the server is stopped or failed.
type session struct {
	// Guarded by Supervisor.mu.
	ending bool
	intent intent

	endc          chan struct{} // closed when ending
	intentc       chan struct{} // has something when intent has changed
	launched      chan struct{} // closed after the first launch, or when there will be none
	done          chan struct{} // closed at the end, with everything saved
	launchErr     error         // valid once launched is closed
	stopErr       error         // valid once done is closed
	forgetCrashes bool
	crashed       bool // the last Java crashed, and no other has been launched; guarded by Supervisor.mu
}

func newSession() *session {
	return &session{endc: make(chan struct{}), intentc: make(chan struct{}, 1), launched: make(chan struct{}), done: make(chan struct{})}
}

// end makes the session end. in changes what was wanted unless it is unsaid.
func (ss *session) end(in intent) {
	if in != unsaid && in != ss.intent {
		ss.intent = in
		select {
		case ss.intentc <- struct{}{}:
		default: // nobody has looked at the previous change yet
		}
	}
	if !ss.ending {
		ss.ending = true
		close(ss.endc)
	}
}

// process is a running Java.
type process struct {
	os      *os.Process
	started time.Time
	stdin   input
	stdout  *os.File
	read    chan struct{} // closed when nobody reads stdout any more; another one after Resume
	exited  bool          // it has ended, maybe without being collected, and is not handed over; guarded by Supervisor.mu
	// collected is closed when how it ended is known, in last.
	collected chan struct{}
	last      exit
	// settled is closed when what its end means is known, in crash.
	settled chan struct{}
	crash   bool

	newWorld bool      // it has to create the world
	forced   bool      // a Kill came for it, maybe after it had ended; guarded by Supervisor.mu
	killed   bool      // it got the signal of a Kill; guarded by Supervisor.mu
	stopStep StopStep  // guarded by Supervisor.mu
	login    time.Time // when a player last logged in; zero if none has; guarded by Supervisor.mu

	// These belong to the goroutine that reads stdout until read is closed.
	console *console
	ready   bool // it was running at some point; written with Supervisor.mu
	diag    diagnosis
	tail    tail // what it wrote before it was ready
	// What the game said about its own crash, before or after being ready.
	crashed bool
	report  string // file name, if it was saved
}

// crashReason explains a crash of the game, or is a zero Message.
func (p *process) crashReason() i18n.Message {
	switch {
	case !p.crashed:
		return i18n.Message{}
	case p.report == "":
		return msg("supervisor.crash_no_report")
	}
	return msg("supervisor.game_crashed", p.report)
}

// exit is how Java ended. code is -1 if it was a signal or is not known.
type exit struct {
	code   int
	signal syscall.Signal
}

func (e exit) String() string {
	if e.signal != 0 {
		return unix.SignalName(e.signal)
	}
	return strconv.Itoa(e.code)
}

// termed reports whether it ended because of a SIGTERM. Java handles it and exits
// with 143.
func (e exit) termed() bool { return e.signal == syscall.SIGTERM || e.code == 128+int(syscall.SIGTERM) }

// run is the goroutine of a session. p is nil unless Java is already running.
func (s *Supervisor) run(ss *session, p *process) {
	for first := p == nil; ; first = false {
		var transient bool
		var err error
		if p == nil {
			p, transient, err = s.launch(ss, first)
		}
		if first {
			ss.launchErr = err
		}
		var final bool
		var phase Phase
		var reason i18n.Message
		switch {
		case err == nil:
			if first {
				close(ss.launched)
			}
			final, phase, reason = s.settle(ss, p, s.watch(ss, p))
			close(p.settled)
			p = nil
		case errors.Is(err, ErrStartCancelled):
			final, phase = true, Stopped
		case first || !transient:
			final, phase, reason = true, Failed, reasonOf(err)
		default:
			final, phase, reason = s.crash(ss, reasonOf(err), false)
		}
		if final {
			s.finish(ss, first && err != nil, phase, reason)
			return
		}
		select {
		case <-ss.endc:
			s.finish(ss, false, Stopped, i18n.Message{})
			return
		case <-time.After(s.o.RestartDelay):
		}
	}
}

// reasoned is an error that people can read in their language.
type reasoned interface{ Message() i18n.Message }

func reasonOf(err error) i18n.Message {
	var m reasoned
	if errors.As(err, &m) {
		return m.Message()
	}
	return msg("supervisor.launch_failed", i18n.ReasonAt(err))
}

// launch starts Java if the versions of the server agree. No other code does. An
// error is transient if trying again may help, as when the package of Java is
// being replaced.
func (s *Supervisor) launch(ss *session, first bool) (p *process, transient bool, err error) {
	select {
	case <-ss.endc:
		return nil, false, ErrStartCancelled
	default:
	}
	if err := instance.CheckChange(s.o.Dir, s.o.WorldFrom()); err != nil {
		return nil, false, err
	}
	name, args, err := s.command()
	if err != nil {
		var missing *MissingJavaError
		return nil, errors.As(err, &missing), typed(err)
	}
	bin, err := exec.LookPath(name)
	if err != nil {
		return nil, true, typed(err)
	}
	if err := s.checkJava(bin); err != nil {
		return nil, false, err
	}
	if first {
		if err := s.saveStarted(ss.forgetCrashes); err != nil {
			return nil, false, err
		}
	}
	world, worldErr := instance.WorldVersion(s.o.Dir) // before Java creates it
	p, err = s.exec(ss, name, args)
	if err != nil {
		return nil, true, typed(err)
	}
	p.newWorld = worldErr == nil && world == ""
	return p, false, nil
}

// command calls Options.Command. If that panics, it is only a failed launch.
func (s *Supervisor) command() (name string, args []string, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = &Error{Msg: msg("supervisor.launch_failed", fmt.Sprintf("panic: %v", v))}
		}
	}()
	return s.o.Command()
}

// typed makes err translatable if it is not.
func typed(err error) error {
	var m reasoned
	if errors.As(err, &m) {
		return err
	}
	return &Error{Msg: reasonOf(err), Err: err}
}

// checkJava refuses a Java that is too old for the game. Java itself says so
// only in its stderr, which we do not see.
func (s *Supervisor) checkJava(bin string) error {
	m, err := instance.ReadManifest(s.o.Dir)
	if err != nil {
		return err
	}
	if v := releaseMajor(homeOf(bin)); v != 0 && v < m.JavaMajor {
		return &Error{Msg: msg("supervisor.java_too_old", strconv.Itoa(m.JavaMajor), bin, strconv.Itoa(v))}
	}
	return nil
}

// exec starts Java.
func (s *Supervisor) exec(ss *session, name string, args []string) (*process, error) {
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer stdinR.Close()
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		stdinW.Close()
		return nil, err
	}
	defer stdoutW.Close()

	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Stdin, cmd.Stdout = s.o.Dir, stdinR, stdoutW
	if s.o.JVMErrors != nil { // a nil *os.File in an interface is not nil
		cmd.Stderr = s.o.JVMErrors
	}
	// With the lock, so that whoever ends the session either prevents this or
	// finds the process.
	s.mu.Lock()
	defer s.mu.Unlock()
	err = ErrStartCancelled
	if !ss.ending {
		err = cmd.Start()
	}
	if err != nil {
		stdinW.Close()
		stdoutR.Close()
		return nil, err
	}
	p := &process{
		os: cmd.Process, started: s.o.Now(), stdin: input{f: stdinW}, stdout: stdoutR,
		collected: make(chan struct{}), settled: make(chan struct{}),
	}
	s.proc, s.termedAt, s.gaveUp, ss.crashed = p, time.Time{}, false, false
	s.startReading(p, newConsole(stdoutR))
	return p, nil
}

// startReading passes on what Java writes. mu must be held.
func (s *Supervisor) startReading(p *process, c *console) {
	read := make(chan struct{})
	p.console, p.read = c, read
	go func() {
		defer close(read)
		c.read(func(line string) { s.line(p, line) })
	}()
}

// line handles a line that Java wrote.
func (s *Supervisor) line(p *process, line string) {
	s.broadcast(line) // first, so that who subscribes once it runs does not get it
	if !p.ready {
		if IsDone(line) {
			s.locked(func() {
				p.ready, s.failedTail = true, nil
				if s.phase == Starting {
					s.set(Running, i18n.Message{})
				}
			})
		} else {
			p.diag.feed(line)
			p.tail.add(line)
		}
	}
	if !p.crashed {
		p.crashed, p.report = crashLine(line)
	}
	if step := stopStep(line); step != "" {
		s.mu.Lock()
		p.stopStep = step
		s.mu.Unlock()
	}
	if IsLogin(line) {
		s.mu.Lock()
		p.login = s.o.Now()
		s.mu.Unlock()
	}
}

// watch waits for Java to exit, passing on the request to stop if it comes.
func (s *Supervisor) watch(ss *session, p *process) exit {
	exited := make(chan exit, 1)
	go func() { exited <- s.collect(p) }()
	slow := time.NewTimer(s.o.StartTimeout(p.newWorld))
	defer slow.Stop()

	endc := ss.endc
	for {
		select {
		case e := <-exited:
			p.stdout.SetReadDeadline(time.Now().Add(drainTimeout))
			<-p.read
			p.stdout.Close()
			p.stdin.f.Close()
			return e
		case <-endc:
			endc = nil
			s.askToStop(ss, p)
		case <-ss.intentc:
			s.saveIntent(ss)
		case <-slow.C:
			s.locked(func() {
				if s.phase == Starting {
					s.set(Starting, msg("supervisor.slow_start"))
				}
			})
		}
	}
}

// collect waits for Java to exit and returns how it did. If this is detached then, it
// leaves that for whoever takes over, unless that is Resume.
func (s *Supervisor) collect(p *process) exit {
	waitExit(p.os.Pid)
	s.exitedHook(false)
	s.mu.Lock()
	p.exited = true
	s.mu.Unlock()
	s.exitedHook(true)
	for {
		s.mu.Lock()
		resumed := s.detached
		s.mu.Unlock()
		if resumed == nil {
			break
		}
		<-resumed
	}
	e := exit{code: -1}
	if st, err := p.os.Wait(); err == nil {
		e.code = st.ExitCode()
		if ws, ok := st.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			e.signal = ws.Signal()
		}
	}
	p.last = e
	close(p.collected)
	return e
}

func (s *Supervisor) exitedHook(known bool) {
	if s.o.Exited != nil {
		s.o.Exited(known)
	}
}

func (s *Supervisor) askToStop(ss *session, p *process) {
	s.mu.Lock()
	signalled := s.closed || p.killed
	s.mu.Unlock()
	s.saveIntent(ss)
	if signalled {
		return
	}
	if errors.Is(p.stdin.send("stop"), ErrNotReading) {
		p.os.Signal(syscall.SIGTERM) // Minecraft saves with this too
	}
}

// saveIntent saves what is wanted now, in case this process dies before Java does.
// finish tries again if it fails.
func (s *Supervisor) saveIntent(ss *session) {
	s.mu.Lock()
	in := ss.intent
	s.mu.Unlock()
	s.save(in)
}

// save writes in to the state. The error says what it means for the person.
func (s *Supervisor) save(in intent) error {
	key, err := "", error(nil)
	switch in {
	case stayDown:
		key, err = "supervisor.stop_unsaved", s.saveStopped()
	case startAgain:
		key, err = "supervisor.start_unsaved", s.withdrawStop()
	}
	if err != nil {
		return &Error{Msg: msg(key, i18n.ReasonAt(err)), Err: err}
	}
	return nil
}

// settle decides what comes after an exit: the end of the session, with its
// phase and reason, or another start.
func (s *Supervisor) settle(ss *session, p *process, e exit) (final bool, phase Phase, reason i18n.Message) {
	s.mu.Lock()
	ending := ss.ending
	if !ending && !p.ready {
		s.failedTail = p.tail.get()
	}
	reason = p.crashReason()
	if reason.Key == "" && e.signal == syscall.SIGKILL && !p.killed {
		reason = msg("supervisor.oom")
	}
	if !ending && p.ready && e.code == 0 && !p.crashed { // stopped from the game
		ss.end(stayDown)
		ending = true
		if p.stopStep == "" && reason.Key == "" {
			reason = msg("supervisor.ended_itself")
		}
	}
	// It crashed just before a force, which may have found it ended without knowing it.
	byForce := p.killed && e.signal == syscall.SIGKILL
	crashedFirst := p.forced && !byForce && !e.termed() && (p.crashed || e.code > 0 || e.signal != 0)
	s.mu.Unlock()
	if ending && crashedFirst {
		p.crash = true
		if reason.Key == "" {
			reason = msg("supervisor.crashed", e.String())
		}
		if _, err := s.saveCrash(false); err != nil {
			reason = msg("supervisor.crash_unsaved", i18n.ReasonAt(err))
		}
	}
	if ending {
		return true, Stopped, reason
	}
	if !p.ready {
		if known := p.diag.reason(); known.Key != "" {
			return true, Failed, known
		}
	}

	if reason.Key == "" {
		key := "supervisor.crashed"
		if !p.ready {
			key = "supervisor.crashed_starting"
		}
		reason = msg(key, e.String())
	}
	p.crash = true // also if a force comes meanwhile
	return s.crash(ss, reason, e.termed() && !p.crashed)
}

// crash records a crash, or a launch that failed for a reason that may pass, and
// decides like settle.
func (s *Supervisor) crash(ss *session, why i18n.Message, termed bool) (final bool, phase Phase, reason i18n.Message) {
	count, err := s.saveCrash(termed)
	if err != nil {
		return true, Failed, msg("supervisor.crash_unsaved", i18n.ReasonAt(err))
	}
	if count >= maxCrashes {
		return true, Failed, why
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.proc, ss.crashed = nil, true
	if !ss.ending {
		s.set(Starting, why)
	}
	return false, "", i18n.Message{}
}

// finish ends the session. If it was told to end meanwhile, the result is a stop
// whatever phase says, and it is saved before anyone can see it.
func (s *Supervisor) finish(ss *session, first bool, phase Phase, reason i18n.Message) {
	gaveUp := phase == Failed
	if gaveUp {
		// Without this, only a restart of this service would bring the crashes
		// back. It is not worth hiding why the server failed.
		if err := s.saveGaveUp(); err != nil {
			s.o.Log.Printf("cannot save that the server gave up: %v", err)
		}
	}
	for saved := unsaid; ; {
		in, ended := s.close(ss, saved, phase, reason, gaveUp)
		if ended {
			break
		}
		ss.stopErr = s.save(in)
		saved = in
	}
	if first {
		close(ss.launched)
	}
	close(ss.done)
}

// close ends the session if what is wanted of it is what was saved, and otherwise
// returns what to save.
func (s *Supervisor) close(ss *session, saved intent, phase Phase, reason i18n.Message, gaveUp bool) (in intent, ended bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ss.intent != saved {
		return ss.intent, false
	}
	if ss.ending && phase != Stopped {
		phase, reason = Stopped, i18n.Message{}
	}
	if ss.stopErr != nil && reason.Key == "" {
		reason = reasonOf(ss.stopErr)
	}
	s.session, s.proc, s.gaveUp = nil, nil, s.gaveUp || gaveUp
	s.set(phase, reason)
	return saved, true
}

// saveStarted forgets that the server was stopped on purpose and, if asked to,
// the crashes. It must work, or the server would not start at next boot.
func (s *Supervisor) saveStarted(forgetCrashes bool) error {
	cur := s.o.State.Get()
	forgetCrashes = cur.GaveUp || forgetCrashes && len(cur.Crashes) > 0
	if !cur.StoppedOnPurpose && !forgetCrashes {
		return nil
	}
	err := s.o.State.Update(func(st *state.State) {
		st.StoppedOnPurpose = false
		if forgetCrashes {
			st.Crashes, st.GaveUp = nil, false
		}
	})
	if err != nil {
		return &Error{Msg: msg("supervisor.start_unsaved", i18n.ReasonAt(err)), Err: err}
	}
	return nil
}

func (s *Supervisor) saveGaveUp() error {
	if cur := s.o.State.Get(); cur.GaveUp || len(cur.Crashes) == 0 {
		return nil // nothing to forget later
	}
	return s.o.State.Update(func(st *state.State) { st.GaveUp = true })
}

func (s *Supervisor) saveStopped() error {
	boot, err := state.BootID()
	if err != nil {
		return err
	}
	if cur := s.o.State.Get(); cur.StoppedOnPurpose && cur.BootID == boot {
		return nil
	}
	return s.o.State.Update(func(st *state.State) { st.StoppedOnPurpose, st.BootID = true, boot })
}

// withdrawStop forgets that the server was stopped on purpose, and nothing else.
func (s *Supervisor) withdrawStop() error {
	if !s.o.State.Get().StoppedOnPurpose {
		return nil
	}
	return s.o.State.Update(func(st *state.State) { st.StoppedOnPurpose = false })
}

// saveCrash records a crash and returns how many there are in the window.
func (s *Supervisor) saveCrash(termed bool) (int, error) {
	now := s.o.Now()
	count := 0
	err := s.o.State.Update(func(st *state.State) {
		st.Crashes = slices.DeleteFunc(st.Crashes, func(c time.Time) bool {
			return now.Sub(c) > crashWindow || c.After(now) // the clock may go back
		})
		st.Crashes = append(st.Crashes, now)
		count = len(st.Crashes)
		st.GaveUp = count >= maxCrashes
	})
	if err == nil && termed {
		s.mu.Lock()
		s.termedAt = now
		s.mu.Unlock()
	}
	return count, err
}

// forgetTermed removes the last crash if it was a SIGTERM. Only for Shutdown,
// when there is no session left.
func (s *Supervisor) forgetTermed() error {
	s.mu.Lock()
	at := s.termedAt
	s.mu.Unlock()
	if at.IsZero() {
		return nil
	}
	err := s.o.State.Update(func(st *state.State) {
		for i, c := range slices.Backward(st.Crashes) {
			if c.Equal(at) {
				if len(st.Crashes) >= maxCrashes {
					st.GaveUp = false // it was because of this one
				}
				st.Crashes = slices.Delete(st.Crashes, i, i+1)
				return
			}
		}
	})
	if err != nil {
		return &Error{Msg: msg("supervisor.state_unsaved", i18n.ReasonAt(err)), Err: err}
	}
	s.mu.Lock()
	s.termedAt = time.Time{} // only now, so that another Shutdown tries again
	s.mu.Unlock()
	return nil
}
