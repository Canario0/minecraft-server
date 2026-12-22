// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Canario0/minecraft-server/internal/logs"
)

// maxSent is how many commands wait for each follower. If it does not read, the
// rest are not shown to it: they are in the history.
const maxSent = 64

// sentLines passes on the commands that people send to whoever follows the log.
type sentLines struct {
	mu        sync.Mutex
	followers map[chan logs.Line]struct{}
}

func (s *sentLines) subscribe() (lines <-chan logs.Line, leave func()) {
	c := make(chan logs.Line, maxSent)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.followers == nil {
		s.followers = map[chan logs.Line]struct{}{}
	}
	s.followers[c] = struct{}{}
	return c, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.followers, c)
	}
}

// add never waits.
func (s *sentLines) add(user, command string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.followers {
		select {
		case c <- logs.Line{Text: command, By: user}:
		default:
		}
	}
}

func (s *sentLines) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.followers)
}

func (d *daemon) Logs(ctx context.Context, before *logs.Cursor, q logs.Query, limit int) (logs.Page, error) {
	if q != (logs.Query{}) {
		return logs.Matching(ctx, d.p.ServerDir, before, q, limit)
	}
	return logs.Before(ctx, d.p.ServerDir, before, limit)
}

func (d *daemon) SearchLogs(ctx context.Context, q logs.Query, emit func(logs.Line) error) error {
	return logs.Search(ctx, d.p.ServerDir, q, emit)
}

var errCommands = errors.New("cannot show the commands")

// drainFollowers lets the followers get the last lines of Minecraft, which must have
// stopped, and leave. It does not wait long for those that do not read.
func (d *daemon) drainFollowers() {
	close(d.stopped)
	for end := time.Now().Add(cmp.Or(d.o.drain, drain)); d.sent.count() > 0 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
}

// Follow is logs.Follow with the commands that people send meanwhile. It ends
// without an error once Minecraft has stopped in a shutdown.
func (d *daemon) Follow(ctx context.Context, from logs.Cursor, emit func(logs.Line) error) error {
	sent, leave := d.sent.subscribe()
	defer leave()
	ctx, cancel := context.WithCancelCause(ctx)
	var mu sync.Mutex // held during emit
	last := from
	var commands sync.WaitGroup
	defer commands.Wait()
	defer cancel(nil)
	commands.Go(func() {
		defer cancel(errCommands) // only matters after a panic
		defer d.logPanic("the commands of a follower")
		show := func(l logs.Line) error {
			mu.Lock()
			defer mu.Unlock()
			l.At = last
			return emit(l)
		}
		for {
			select {
			case <-ctx.Done():
				return
			case l := <-sent:
				if err := show(l); err != nil {
					cancel(err)
					return
				}
			}
		}
	})
	err := logs.FollowUntil(ctx, d.stopped, d.p.ServerDir, from, func(l logs.Line) error {
		mu.Lock()
		defer mu.Unlock()
		last = l.At
		return emit(l)
	})
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}
