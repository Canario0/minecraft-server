// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/present"
)

const (
	lookEvery = 100 * time.Millisecond // at how a stop goes
	// cancelLimit is how long Ctrl+C waits for the service before it leaves all the same.
	cancelLimit = 5 * time.Second
	// exitInterrupted is what a shell says of a program that ended with Ctrl+C.
	exitInterrupted = 130
)

func interrupts() (<-chan os.Signal, func()) {
	c := make(chan os.Signal, 2)
	signal.Notify(c, os.Interrupt)
	return c, func() { signal.Stop(c) }
}

// stopping is a command that stops Minecraft: before and after are what it says.
func (a *app) stopping(name, before, after string, do func(*api.Client, context.Context, api.StopOptions) error) *cobra.Command {
	def := config.Default().Server
	cmd := &cobra.Command{Use: name, Short: a.text.T("cli." + name), Long: a.text.T("cli."+name+"_long", config.FormatDuration(def.WarnPlayers), config.FormatDuration(def.StopTimeout)), Args: noArgs}
	var now bool
	cmd.Flags().BoolVar(&now, "now", false, a.text.T("cli.flag.now"))
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		pressed, ignore := a.interrupts()
		defer ignore()
		ctx, leave := context.WithCancel(cmd.Context())
		defer leave()
		c, err := a.connectUnlessInterrupted(ctx, pressed)
		if err != nil {
			return err
		}
		o := api.StopOptions{ID: api.NewID(), Now: now}
		done := make(chan error, 1)
		go func() { done <- do(c, ctx, o) }()
		p := &progress{a: a, id: o.ID, before: before}
		end := func(err error) error { return p.end(err, after) }
		news := a.watch(ctx, c)
		for {
			select {
			case err := <-done:
				return end(err)
			case <-pressed:
				return a.interrupted(ctx, c, p, done, pressed, "cli.cancelled", end)
			case st := <-news:
				p.show(st)
			}
		}
	}
	return cmd
}

// connectUnlessInterrupted connects while Ctrl+C still works. If it was pressed by the time
// that the service answers, nothing has been asked for and the command leaves.
func (a *app) connectUnlessInterrupted(ctx context.Context, pressed <-chan os.Signal) (*api.Client, error) {
	var c *api.Client
	connected := make(chan error, 1)
	go func() { // it can take long
		var err error
		c, err = a.connect(ctx)
		connected <- err
	}()
	select {
	case <-pressed:
		return nil, a.leftAlone()
	case err := <-connected:
		if err != nil {
			return nil, err
		}
	}
	select { // at the same time
	case <-pressed:
		return nil, a.leftAlone()
	default:
	}
	return c, nil
}

// leftAlone is for Ctrl+C before anything has been asked for.
func (a *app) leftAlone() error {
	a.say("cli.nothing_done")
	return &exitError{exitInterrupted, nil}
}

// watch looks at the service until ctx ends. It is apart because the service could take
// long to answer, and meanwhile Ctrl+C has to work.
func (a *app) watch(ctx context.Context, c *api.Client) <-chan api.Status {
	news := make(chan api.Status)
	go func() {
		for {
			if st, err := c.Status(ctx); err == nil {
				select {
				case news <- st:
				case <-ctx.Done():
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(lookEvery):
			}
		}
	}()
	return news
}

// interrupted handles Ctrl+C: it cancels the operation, or leaves it running.
func (a *app) interrupted(ctx context.Context, c *api.Client, p *progress, done <-chan error, pressed <-chan os.Signal, cancelled string, end func(error) error) error {
	ctx, cancel := context.WithTimeout(ctx, cancelLimit)
	defer cancel()
	go func() {
		select {
		case <-pressed:
			cancel()
		case <-ctx.Done():
		}
	}()
	err := c.Cancel(ctx, p.id)
	for errors.Is(err, api.ErrOtherOperation) {
		select {
		case err := <-done: // it has ended by itself
			return end(err)
		case <-ctx.Done():
			err = ctx.Err()
		case <-time.After(lookEvery / 5): // it has not begun yet
			err = c.Cancel(ctx, p.id)
		}
	}
	p.newLine()
	switch {
	case err == nil:
		a.say(cancelled)
	case p.begun, errors.Is(err, api.ErrTooLate):
		a.say("cli.goes_on")
	default:
		a.say("cli.cancel_unknown")
	}
	return &exitError{exitInterrupted, nil}
}

// progress says how the operation called id goes.
type progress struct {
	a          *app
	id, before string
	last       string // what the line of the countdown says; empty before it
	open       bool   // the cursor is in that line
	begun      bool   // before has been said
}

func (p *progress) show(st api.Status) {
	op := st.Operation
	if op == nil || op.ID != p.id {
		return
	}
	if op.Step == api.StepStopping || op.Step == api.StepStarting {
		p.begin()
		return
	}
	left, ok := present.Countdown(st, time.Now())
	if !ok {
		return
	}
	text := p.a.text.T("cli.countdown", left)
	switch {
	case text == p.last:
	case p.a.redraws():
		fmt.Fprint(p.a.out, "\r\x1b[K"+text)
		p.last, p.open = text, true
	case p.last == "": // only once: it would be a line each second
		fmt.Fprintln(p.a.out, text)
		p.last = text
	}
}

func (p *progress) begin() {
	if !p.begun {
		p.begun = true
		p.newLine()
		if p.before != "" { // perform says each step instead
			p.a.say(p.before)
		}
	}
}

func (p *progress) newLine() {
	if p.open {
		p.open = false
		fmt.Fprintln(p.a.out)
	}
}

func (p *progress) end(err error, after string) error {
	if errors.Is(err, api.ErrAlreadyStopped) {
		p.newLine()
		p.a.say("daemon.already_stopped")
		return nil
	}
	if err != nil {
		p.newLine()
		return err
	}
	p.begin() // maybe it was too quick to be seen
	p.a.say(after)
	return nil
}

// redraws reports whether a line can be written again in the same place.
func (a *app) redraws() bool { return a.hasScreen() }
