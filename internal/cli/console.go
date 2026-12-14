package cli

import (
	"bufio"
	"context"
	"io"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/logs"
)

const maxCommand = 32 << 10 // bytes; the service takes less than 64 KiB with everything

func (a *app) console() *cobra.Command {
	return &cobra.Command{
		Use: "console", Short: a.text.T("cli.console"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			c, err := a.connect(ctx)
			if err != nil {
				return err
			}
			v := &viewer{app: a, c: c, match: logs.Query{}.Matcher()}
			v.printTo(a.err, a.text.T("cli.console_hint"))
			next, err := v.last(ctx, logs.Query{}, defaultLines)
			if err != nil {
				return err
			}
			return v.interact(ctx, next)
		},
	}
}

// typed is a line of the input.
type typed struct {
	text string
	long bool
}

// interact follows the log from next and sends what is typed, until ctx or the
// input ends.
func (v *viewer) interact(ctx context.Context, next logs.Cursor) error {
	ctx, cancel := context.WithCancel(ctx)
	followed := make(chan error, 1)
	go func() { followed <- v.follow(ctx, next) }()
	input := make(chan typed)
	go readLines(ctx, v.in, input) // it may be left waiting for a key
	for {
		select {
		case err := <-followed:
			cancel()
			return err
		case l, ok := <-input:
			if !ok {
				cancel()
				return <-followed
			}
			if err := v.sendTyped(ctx, l); err != nil && ctx.Err() == nil {
				for _, m := range api.Messages(err) {
					v.printTo(v.err, v.text.T("cli.error", v.text.M(m)))
				}
			}
		}
	}
}

// sendTyped waits for what Minecraft answers, but the log shows that already.
func (v *viewer) sendTyped(ctx context.Context, l typed) error {
	if l.long {
		return fail("api.too_large")
	}
	if strings.TrimSpace(l.text) == "" {
		return nil
	}
	_, err := v.c.Command(ctx, l.text)
	return err
}

// readLines closes lines when the input ends.
func readLines(ctx context.Context, in io.Reader, lines chan<- typed) {
	defer close(lines)
	r := bufio.NewReaderSize(in, maxCommand)
	for {
		text, more, err := r.ReadLine()
		l := typed{text: string(text), long: more}
		for more && err == nil {
			_, more, err = r.ReadLine()
		}
		if err != nil {
			return
		}
		select {
		case lines <- l:
		case <-ctx.Done():
			return
		}
	}
}
