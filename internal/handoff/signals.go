// SPDX-License-Identifier: GPL-3.0-only

package handoff

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"
)

// ErrToldToExit is the cause of the context of Signals once a signal ended it.
var ErrToldToExit = errors.New("the process was told to exit")

// Signals receives SIGTERM and SIGINT, which tell this process to exit, and SIGHUP,
// which asks it for a handoff.
//
// In a handoff there is a moment without anybody to receive them, from just before
// exec until the new process calls Watch:
//
//   - SIGHUP is ignored, which survives exec, also in the start of a Go program. The
//     handoff that it asks for is already being done.
//   - SIGTERM and SIGINT end the process, and the guard that Exec starts passes it on
//     to the child. Nothing better is possible: Go unblocks them and stops ignoring
//     SIGTERM as soon as it starts. And an ignored one would be lost, so a child that
//     got it too would seem to have crashed and be started again. It is the system that
//     ends the process: a handler could take the signal in a thread that exec ends
//     before it does anything, and nobody would know of it.
type Signals struct {
	exit     chan os.Signal
	requests chan os.Signal
	seen     chan struct{} // gets one for each mark that came through exit
	ctx      context.Context
	cancel   context.CancelCauseFunc
	undo     func() // of defaultActions, after suspend
}

// mark is not a signal: after it there is nothing left to receive in exit.
const mark = syscall.Signal(0)

// Watch begins to receive the signals. The process must call it once, and soon.
func Watch() *Signals {
	s := &Signals{exit: make(chan os.Signal, 2), requests: make(chan os.Signal, 1), seen: make(chan struct{})}
	s.ctx, s.cancel = context.WithCancelCause(context.Background())
	go func() {
		for sig := range s.exit {
			if sig == mark {
				s.seen <- struct{}{}
			} else {
				s.cancel(ErrToldToExit)
			}
		}
	}()
	s.resume()
	return s
}

// Context ends when the process is told to exit.
func (s *Signals) Context() context.Context { return s.ctx }

// Requests gets a value when somebody asks for a handoff. Those that come before the
// last one is received count as one.
func (s *Signals) Requests() <-chan os.Signal { return s.requests }

// suspend prepares for exec, unless a signal has already told this process to exit.
// After it, also if it fails, call resume or exec.
func (s *Signals) suspend() error {
	signal.Ignore(syscall.SIGHUP)
	s.undo = defaultActions(syscall.SIGTERM, syscall.SIGINT)
	signal.Stop(s.exit) // those that came before are in the channel when it returns
	s.exit <- mark
	<-s.seen
	return context.Cause(s.ctx)
}

func (s *Signals) resume() {
	if s.undo != nil {
		s.undo()
		s.undo = nil
	}
	signal.Notify(s.requests, syscall.SIGHUP)
	signal.Notify(s.exit, syscall.SIGTERM, syscall.SIGINT)
}
