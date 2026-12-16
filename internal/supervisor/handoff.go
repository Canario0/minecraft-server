package supervisor

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/Canario0/minecraft-server/internal/instance"
)

// Parts is everything that another Supervisor needs to go on with the same server.
type Parts struct {
	Stdin, Stdout *os.File // of Java; nil without it, as the next fields
	PID           int
	Pending       []byte // the start of a line that Java has not finished
	Cut           bool   // what comes next is the rest of a line that was too long
	// What the game has said about a crash of its own.
	Crashed bool
	Report  string

	Snapshot Snapshot // running with Java, and stopped or failed without it
	GaveUp   bool     // see Supervisor
	TermedAt time.Time
	Login    time.Time // see LastLogin; zero if no player has logged in to this Java
}

// ErrUnsteady means that the server is starting, stopping, or has just ended.
var ErrUnsteady = errors.New("the server is changing")

// Detach prepares another program to take over: it stops reading from Java and
// collecting it if it ends, but Java goes on. It only works when the server is running,
// stopped or failed, and otherwise returns ErrUnsteady. So nobody has asked Java to
// stop, and there is nothing to pass on about that or about a start.
//
// If a command was left halfway it waits a little for Java to read the rest, and fails
// with ErrNotReading if it does not. Until Resume, which undoes it, the methods that
// change the server return ErrHandingOver, except Shutdown, which begins with Resume.
// The files still belong to this Supervisor.
func (s *Supervisor) Detach(ctx context.Context) (Parts, error) {
	s.mu.Lock()
	p, ss := s.proc, s.session
	switch {
	case s.closed:
		s.mu.Unlock()
		return Parts{}, ErrShuttingDown
	case s.detached != nil:
		s.mu.Unlock()
		return Parts{}, ErrHandingOver
	case ss != nil && (p == nil || p.ended || ss.ending || s.phase != Running):
		s.mu.Unlock()
		return Parts{}, ErrUnsteady
	}
	s.detached = make(chan struct{})
	parts := Parts{Snapshot: s.now(), GaveUp: s.gaveUp, TermedAt: s.termedAt}
	s.mu.Unlock()
	if p == nil {
		return parts, nil
	}

	if err := p.stdin.hold(ctx); err != nil {
		s.Resume()
		return Parts{}, err
	}
	p.stdout.SetReadDeadline(time.Unix(1, 0))
	<-p.read
	parts.PID, parts.Stdin, parts.Stdout = p.os.Pid, p.stdin.f, p.stdout
	parts.Pending, parts.Cut = p.console.pending, p.console.cut
	parts.Crashed, parts.Report = p.crashed, p.report
	s.mu.Lock()
	parts.Login = p.login
	s.mu.Unlock()
	return parts, nil
}

// Resume undoes Detach, or starts what Adopt returned. Without either it does nothing.
func (s *Supervisor) Resume() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.detached == nil {
		return
	}
	if p := s.proc; p != nil {
		select {
		case <-p.read:
			p.stdout.SetReadDeadline(time.Time{})
			s.startReading(p, resumeConsole(p.stdout, p.console.pending, p.console.cut))
		default: // Detach did not get that far
		}
		p.stdin.release()
	}
	close(s.detached)
	s.detached = nil
}

// Adopt returns a Supervisor that goes on from what Detach returned in another one,
// whose options should be alike. Java has to be a child of this process. It begins as
// if it had been detached, so that the caller can subscribe before any line comes:
// call Resume. It does not call OnChange, because nothing has changed.
func Adopt(o Options, parts Parts) (*Supervisor, error) {
	s := New(o)
	snap := parts.Snapshot
	s.phase, s.since, s.reason = snap.Phase, snap.Since, snap.Reason
	s.gaveUp, s.termedAt = parts.GaveUp, parts.TermedAt
	s.detached = make(chan struct{})
	if parts.PID == 0 {
		if s.phase != Stopped && s.phase != Failed {
			return nil, errors.New("the server is " + string(s.phase) + " without a process")
		}
		return s, nil
	}
	if s.phase != Running || parts.Stdin == nil || parts.Stdout == nil {
		return nil, errors.New("there is a process but the server is " + string(s.phase) + " or its console is missing")
	}
	proc, err := os.FindProcess(parts.PID)
	if err != nil {
		return nil, err
	}
	read := make(chan struct{})
	close(read)
	started := snap.Started
	if started.IsZero() { // the other one is of a version that did not say it
		started = snap.Since
	}
	// The version cannot have changed while it ran, nor the loader. Without a
	// manifest, its console is read as Minecraft's own.
	m, err := instance.ReadManifest(o.Dir)
	p := &process{
		paper:     err == nil && m.Loader == "paper",
		collected: make(chan struct{}), settled: make(chan struct{}),
		os: proc, started: started, stdin: input{f: parts.Stdin, held: true}, stdout: parts.Stdout, read: read,
		console: &console{pending: parts.Pending, cut: parts.Cut},
		ready:   true, crashed: parts.Crashed, report: parts.Report, login: parts.Login,
	}
	ss := newSession()
	close(ss.launched)
	s.session, s.proc = ss, p
	go s.run(ss, p)
	return s, nil
}

// blocked returns why the server cannot be changed now, or nil. mu must be held.
func (s *Supervisor) blocked() error {
	switch {
	case s.closed:
		return ErrShuttingDown
	case s.detached != nil:
		return ErrHandingOver
	}
	return nil
}
