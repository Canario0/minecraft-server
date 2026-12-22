// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import (
	"context"
	"slices"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// announce queues a change for OnChange. mu must be held. The queue has no limit,
// because losing a change would be worse: they are few, and a hook that never
// returns is a bug.
func (s *Supervisor) announce(snap Snapshot) {
	s.changes = append(s.changes, snap)
	if s.delivered == nil {
		s.delivered = make(chan struct{})
		go s.deliver(s.delivered)
	}
}

// deliver calls OnChange with everything in the queue, in order, and ends.
func (s *Supervisor) deliver(done chan struct{}) {
	for {
		s.mu.Lock()
		if len(s.changes) == 0 {
			s.changes, s.delivered = nil, nil
			s.mu.Unlock()
			close(done)
			return
		}
		snap := s.changes[0]
		s.changes = s.changes[1:]
		s.mu.Unlock()
		s.callHook(snap)
	}
}

func (s *Supervisor) callHook(snap Snapshot) {
	defer func() {
		if v := recover(); v != nil {
			s.o.Log.Printf("the hook of a change panicked: %v", v)
		}
	}()
	s.o.OnChange(snap)
}

// WaitForHook waits until OnChange has returned for every change so far.
func (s *Supervisor) WaitForHook(ctx context.Context) error {
	s.mu.Lock()
	delivered := s.delivered
	s.mu.Unlock()
	if delivered == nil {
		return nil
	}
	select {
	case <-delivered:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func sameMessage(a, b i18n.Message) bool { return a.Key == b.Key && slices.Equal(a.Args, b.Args) }
