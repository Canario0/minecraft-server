package cli

import (
	"context"
	"fmt"
	"io"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/logs"
)

const defaultLines = 50

func (a *app) logs() *cobra.Command {
	var n int
	var follow bool
	var q logs.Query
	cmd := &cobra.Command{
		Use: "logs", Args: noArgs,
		Short: a.text.T("cli.logs", strconv.Itoa(defaultLines)),
		Long:  a.text.T("cli.logs_long", strconv.Itoa(defaultLines)),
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
			next, err := v.last(ctx, q, n)
			if err != nil || !follow {
				return err
			}
			return v.follow(ctx, next)
		},
	}
	f := cmd.Flags()
	f.IntVarP(&n, "lines", "n", defaultLines, a.text.T("cli.flag.lines", strconv.Itoa(logs.MaxLimit), strconv.Itoa(defaultLines)))
	f.BoolVarP(&follow, "follow", "f", false, a.text.T("cli.flag.follow"))
	f.StringVar(&q.Level, "level", "", a.text.T("cli.flag.level"))
	f.StringVar(&q.Text, "grep", "", a.text.T("cli.flag.grep"))
	return cmd
}

// viewer prints the logs.
type viewer struct {
	*app
	c     *api.Client
	match func(logs.Line) bool
}

func (v *viewer) printTo(w io.Writer, text string) error {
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

// last prints the last n lines that q chooses and returns where the log ends.
func (v *viewer) last(ctx context.Context, q logs.Query, n int) (logs.Cursor, error) {
	p, err := v.c.LogsMatching(ctx, nil, q, n)
	if err != nil {
		return logs.Cursor{}, err
	}
	next, all := p.Next, p.Lines
	for len(all) < n && p.Prev != nil { // the lines are long
		if p, err = v.c.LogsMatching(ctx, p.Prev, q, n-len(all)); err != nil {
			return logs.Cursor{}, err
		}
		all = append(p.Lines, all...)
	}
	return next, v.printAll(all)
}

// follow prints what comes after at until ctx ends: see api.Tail.
func (v *viewer) follow(ctx context.Context, at logs.Cursor) error {
	t := api.Tail{
		Client: v.c,
		End:    func(ctx context.Context) (logs.Page, error) { return v.c.Logs(ctx, nil, 1) },
		Reset:  func(logs.Page) error { return nil },
		Line: func(l logs.Line) error {
			if !v.match(l) {
				return nil
			}
			return v.print(l)
		},
		Lost:  func() { v.warn(v.text.T("cli.reconnecting")) },
		Back:  func() { v.warn(v.text.T("cli.reconnected")) },
		Stale: func() { v.warn(v.text.T("cli.lines_missing")) },
	}
	return t.Run(ctx, &at)
}
