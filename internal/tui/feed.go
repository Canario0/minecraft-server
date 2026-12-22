// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/logs"
)

// feed follows the log in its own goroutine. What it reads waits here until the
// interface has time for it, and then the service waits too: nothing piles up.
type feed struct {
	ctx    context.Context
	cancel context.CancelFunc
	news   chan news
}

// news is one thing that happens in a feed.
type news struct {
	line  *logs.Line
	page  *logs.Page // the log goes on from here
	lost  bool       // the service went away
	back  bool       // and came back
	stale bool       // some lines may be missing
	err   error      // the feed has ended
}

// feedMsg is all that has happened in a moment.
type feedMsg struct {
	feed        *feed
	page        *logs.Page
	lines       []logs.Line // after page, if there is one
	lost, back  bool        // only the last one that happened
	stale, over bool
	err         error // why it is over
}

// followed is what a feed needs: the log, and the status to know when the service is back.
type followed interface {
	Console
	Status(context.Context) (api.Status, error)
}

// follow starts a feed that goes on from a place, or from the last lines if it is nil.
func follow(ctx context.Context, b followed, from *logs.Cursor, q logs.Query) *feed {
	f := &feed{news: make(chan news, 64)}
	f.ctx, f.cancel = context.WithCancel(ctx)
	tell := func(n news) error {
		select {
		case f.news <- n:
			return nil
		case <-f.ctx.Done():
			return f.ctx.Err()
		}
	}
	match := q.Matcher()
	tail := api.Tail{
		Client: b,
		End:    func(ctx context.Context) (logs.Page, error) { return lastPage(ctx, b, nil, q) },
		Reset:  func(p logs.Page) error { return tell(news{page: &p}) },
		Line: func(l logs.Line) error {
			if !match(l) {
				return nil
			}
			return tell(news{line: &l})
		},
		Lost:  func() { tell(news{lost: true}) },
		Back:  func() { tell(news{back: true}) },
		Stale: func() { tell(news{stale: true}) },
	}
	go func() {
		if err := tail.Run(f.ctx, from); err != nil {
			tell(news{err: err})
		}
	}()
	return f
}

// lastPage returns the lines before a place, or the last ones.
func lastPage(ctx context.Context, b Console, before *logs.Cursor, q logs.Query) (logs.Page, error) {
	if q == (logs.Query{}) {
		return b.Logs(ctx, before, pageLines)
	}
	return b.LogsMatching(ctx, before, q, pageLines)
}

const pageLines = 500

// read waits for something to happen, and then a bit more to show it together.
func (f *feed) read(batch time.Duration) tea.Cmd {
	return func() tea.Msg {
		m := feedMsg{feed: f}
		select {
		case n := <-f.news:
			m.add(n)
		case <-f.ctx.Done():
			return nil
		}
		for end := time.After(batch); !m.over && len(m.lines) < maxLines; {
			select {
			case n := <-f.news:
				m.add(n)
			case <-end:
				return m
			case <-f.ctx.Done():
				return nil
			}
		}
		return m
	}
}

func (m *feedMsg) add(n news) {
	switch {
	case n.line != nil:
		m.lines = append(m.lines, *n.line)
	case n.page != nil:
		m.page, m.lines = n.page, nil
	case n.lost:
		m.lost, m.back = true, false
	case n.back:
		m.lost, m.back = false, true
	case n.stale:
		m.stale = true
	case n.err != nil:
		m.over, m.err = true, n.err
	}
}
