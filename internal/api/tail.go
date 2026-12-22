// SPDX-License-Identifier: GPL-3.0-only

package api

import (
	"context"
	"errors"
	"time"

	"github.com/Canario0/minecraft-server/internal/logs"
)

const (
	tailRetry    = 500 * time.Millisecond
	tailRetryMax = 30 * time.Second
)

// Tail follows the log for as long as it takes. If the service goes away it waits for
// it and goes on from the same place. If that place does not exist any more, it goes
// on from the end. All its functions are required, and it calls them one at a time.
type Tail struct {
	Client interface {
		Status(context.Context) (Status, error)
		Follow(context.Context, logs.Cursor, func(logs.Line) error) error
	}
	End   func(context.Context) (logs.Page, error) // the last page of the log
	Line  func(logs.Line) error                    // an error ends Run, which returns it
	Reset func(logs.Page) error                    // Line goes on after this page, not after the last line; likewise

	Lost, Back func() // the service went away, and is there again
	// Stale says that the place was lost, once what follows is all going to be shown:
	// only what came before may be missing. It is not called again until there is a line.
	Stale func()
}

// Run goes on from a position, or from the end if it is nil, until ctx ends, which is
// not an error, or something fails that waiting does not solve.
func (t *Tail) Run(ctx context.Context, from *logs.Cursor) error {
	var at logs.Cursor
	if from != nil {
		at = *from
	}
	lost, stale, warn := false, from == nil, false
	failed := 0 // how many times in a row it was stale, with no line in between
	for {
		var err error
		if lost {
			if _, err = t.Client.Status(ctx); err == nil {
				lost = false
				t.Back()
			}
		}
		if err == nil && stale {
			var p logs.Page
			if p, err = t.End(ctx); err == nil {
				at, stale = p.Next, false
				if warn { // not before: what came between would seem to come after
					t.Stale()
					warn = false
				}
				err = t.Reset(p)
			}
		}
		if err == nil {
			err = t.Client.Follow(ctx, at, func(l logs.Line) error {
				at = l.At
				if l.By == "" {
					failed = 0
				}
				return t.Line(l)
			})
		}
		wait := tailRetry
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, logs.ErrStale):
			if failed == 0 {
				warn = true
				wait = 0
			} else {
				wait = min(tailRetry<<min(failed-1, 10), tailRetryMax)
			}
			failed++
			stale = true
		case errors.Is(err, ErrInterrupted), errors.Is(err, ErrNoDaemon), lost && errors.Is(err, ErrPermission): // not ready yet
			if !lost {
				lost = true
				t.Lost()
			}
		case err != nil:
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}
