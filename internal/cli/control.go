package cli

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
)

// connect returns a client that has already talked to the service, so whatever
// prevents it comes up before a command prints or changes anything.
func (a *app) connect(ctx context.Context) (*api.Client, error) {
	c := api.Dial(a.p.Socket)
	_, err := c.Status(ctx)
	return c, err
}

func (a *app) start() *cobra.Command {
	return a.action("start", "cli.starting", "cli.running", (*api.Client).Start)
}

func (a *app) stop() *cobra.Command {
	return a.action("stop", "cli.stopping", "cli.stopped", (*api.Client).Stop)
}

func (a *app) restart() *cobra.Command {
	return a.action("restart", "cli.restarting", "cli.running", (*api.Client).Restart)
}

// action is a command that does one thing and has no options. before and after
// are what it says.
func (a *app) action(name, before, after string, do func(*api.Client, context.Context) error) *cobra.Command {
	return &cobra.Command{
		Use: name, Short: a.text.T("cli." + name), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.connect(cmd.Context())
			if err != nil {
				return err
			}
			a.say(before)
			if err := do(c, cmd.Context()); err != nil {
				return err
			}
			a.say(after)
			return nil
		},
	}
}

func (a *app) cmd() *cobra.Command {
	return &cobra.Command{
		Use: `cmd "COMMAND"`, Short: a.text.T("cli.cmd"),
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return fail("cli.one_command")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.connect(cmd.Context())
			if err != nil {
				return err
			}
			lines, err := c.Command(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			for _, l := range lines {
				fmt.Fprintln(a.out, clean(l))
			}
			return nil
		},
	}
}
