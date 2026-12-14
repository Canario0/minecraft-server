package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/logs"
)

const (
	defaultLines = 50
	retryEvery   = 500 * time.Millisecond
)

func (a *app) logs() *cobra.Command {
	var n int
	var follow bool
	var q logs.Query
	cmd := &cobra.Command{
		Use: "logs", Short: a.text.T("cli.logs"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if n < 1 || n > logs.MaxLimit {
				return fail("cli.bad_lines", strconv.Itoa(logs.MaxLimit))
			}
			if err := q.Check(); err != nil {
				return err
			}
			ctx := cmd.Context()
			c, err := a.connect(ctx)
			if err != nil {
				return err
			}
			v := &viewer{app: a, c: c, match: q.Matcher()}
			var next logs.Cursor
			if q == (logs.Query{}) {
				next, err = v.last(ctx, n)
			} else {
				next, err = v.lastMatches(ctx, q, n)
			}
			if err != nil || !follow {
				return err
			}
			return v.follow(ctx, next)
		},
	}
	f := cmd.Flags()
	f.IntVarP(&n, "lines", "n", defaultLines, a.text.T("cli.flag.lines", strconv.Itoa(logs.MaxLimit)))
	f.BoolVarP(&follow, "follow", "f", false, a.text.T("cli.flag.follow"))
	f.StringVar(&q.Level, "level", "", a.text.T("cli.flag.level"))
	f.StringVar(&q.Text, "grep", "", a.text.T("cli.flag.grep"))
	return cmd
}

// viewer prints the logs. It can be used from several goroutines.
type viewer struct {
	*app
	c     *api.Client
	match func(logs.Line) bool
	mu    sync.Mutex // held while writing
}

func (v *viewer) printTo(w io.Writer, text string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	_, err := fmt.Fprintln(w, logs.Sanitize(text))
	return err
}

func (v *viewer) warn(text string) { v.printTo(v.err, v.text.T("cli.warning", text)) }

func (v *viewer) print(l logs.Line) error {
	switch {
	case l.Level == logs.Damaged:
		v.warn(v.text.T("cli.damaged", l.Text))
		return nil
	case l.By != "":
		return v.printTo(v.out, v.text.T("cli.sent_by", l.By, l.Text))
	}
	return v.printTo(v.out, l.Text)
}

func (v *viewer) printAll(ls []logs.Line) error {
	for _, l := range ls {
		if err := v.print(l); err != nil {
			return err
		}
	}
	return nil
}

// last prints the last n lines and returns where they end.
func (v *viewer) last(ctx context.Context, n int) (logs.Cursor, error) {
	p, err := v.c.Logs(ctx, nil, n)
	if err != nil {
		return logs.Cursor{}, err
	}
	next, all := p.Next, p.Lines
	for len(all) < n && p.Prev != nil { // the lines are long
		if p, err = v.c.Logs(ctx, p.Prev, n-len(all)); err != nil {
			return logs.Cursor{}, err
		}
		all = append(p.Lines, all...)
	}
	return next, v.printAll(all)
}

var errEnough = errors.New("there are enough lines")

// lastMatches prints the last n lines that q chooses, the oldest first, and returns
// a position after them with nothing that q chooses in between.
func (v *viewer) lastMatches(ctx context.Context, q logs.Query, n int) (logs.Cursor, error) {
	before, err := v.c.Logs(ctx, nil, 1)
	if err != nil {
		return logs.Cursor{}, err
	}
	// The files come from the newest to the oldest, but each one from its start.
	var found, file []logs.Line
	err = v.c.SearchLogs(ctx, q, func(l logs.Line) error {
		if l.Level == logs.Damaged {
			return v.print(l)
		}
		if len(file) > 0 && file[0].At.File != l.At.File {
			found, file = append(file, found...), nil
		}
		if len(found) == n {
			return errEnough
		}
		if file = append(file, l); len(found)+len(file) > n {
			file = slices.Delete(file, 0, 1)
		}
		return nil
	})
	if err != nil && err != errEnough {
		return logs.Cursor{}, err
	}
	found = append(file, found...)
	if err := v.printAll(found); err != nil {
		return logs.Cursor{}, err
	}
	if len(found) == 0 {
		return before.Next, nil
	}
	// Following from the last match is always right, but it may be days ago. If the
	// file is still the same, everything before the start of the search is known.
	last := found[len(found)-1].At
	now, err := v.c.Logs(ctx, nil, 1)
	if err != nil {
		return logs.Cursor{}, err
	}
	same := now.Next.File == before.Next.File && now.Next.ID == before.Next.ID
	if same && (last.File != before.Next.File || last.Offset <= before.Next.Offset) {
		return before.Next, nil
	}
	return last, nil
}

// follow prints what comes after at until ctx ends. If the service goes away it
// waits for it and goes on from the same place.
func (v *viewer) follow(ctx context.Context, at logs.Cursor) error {
	lost := false
	for {
		var err error
		if lost {
			if _, err = v.c.Status(ctx); err == nil {
				lost = false
				v.warn(v.text.T("cli.reconnected"))
			}
		}
		if err == nil {
			err = v.c.Follow(ctx, at, func(l logs.Line) error {
				at = l.At
				if !v.match(l) {
					return nil
				}
				return v.print(l)
			})
		}
		switch {
		case ctx.Err() != nil:
			return nil
		case err == logs.ErrStale:
			v.warn(v.text.T("cli.lines_missing"))
			p, err := v.c.Logs(ctx, nil, 1)
			if err == nil {
				at = p.Next
			}
		case err == api.ErrInterrupted, err == api.ErrNoDaemon, lost && err == api.ErrPermission: // not ready yet
			if !lost {
				lost = true
				v.warn(v.text.T("cli.reconnecting"))
			}
		case err != nil:
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(retryEvery):
		}
	}
}
