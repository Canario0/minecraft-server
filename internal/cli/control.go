package cli

import (
	"bufio"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/supervisor"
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
	cmd := a.stopping("stop", "cli.stopping", "cli.stopped", (*api.Client).Stop)
	var force, yes bool
	cmd.Flags().BoolVar(&force, "force", false, a.text.T("cli.flag.force"))
	cmd.Flags().BoolVar(&yes, "yes", false, a.text.T("cli.flag.yes"))
	normal := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if force {
			return a.forceStop(cmd.Context(), yes)
		}
		return normal(cmd, args)
	}
	return cmd
}

// forceStop ends Minecraft without saving, if the person agrees.
func (a *app) forceStop(ctx context.Context, yes bool) error {
	c := api.Dial(a.p.Socket)
	st, err := c.Status(ctx)
	if err == nil && !yes && a.terminal() && st.Phase == string(supervisor.Running) {
		st, err = c.StatusWithPlayers(ctx)
	}
	if err != nil {
		return err
	}
	if over(st) {
		return supervisor.ErrNotRunning
	}
	if !yes {
		if !a.terminal() {
			return fail("cli.needs_yes")
		}
		a.say("cli.force_warning")
		if st.Players != nil {
			a.line(present.Connected(a.text, st.Players))
		}
		if !a.confirm("cli.force_confirm") {
			return fail("cli.nothing_done")
		}
	}
	a.say("cli.forcing")
	// What somebody agreed to end is the Minecraft that there was, if there was one.
	anyone := yes || st.Started.IsZero()
	err = c.Kill(ctx, api.KillOptions{Started: st.Started})
	for anyone && err != nil && api.Messages(err)[0].Key == "daemon.other_run" { // a restart has just launched it
		if st, err = c.Status(ctx); err == nil && !over(st) {
			err = c.Kill(ctx, api.KillOptions{Started: st.Started})
		}
	}
	if err != nil {
		return err
	}
	for { // Kill does not wait
		if st, err = c.Status(ctx); err != nil {
			return err
		}
		if st.Phase != string(supervisor.Stopping) && !restarting(st) {
			a.say("cli.stopped")
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// over reports whether there is no Minecraft, and no restart that is going to launch it.
func over(st api.Status) bool {
	phase := supervisor.Phase(st.Phase)
	return (phase == supervisor.Stopped || phase == supervisor.Failed) && !restarting(st)
}

func restarting(st api.Status) bool { return st.Operation != nil && st.Operation.Name == "restart" }

// confirm asks a question. Only an explicit yes counts.
func (a *app) confirm(key string) bool {
	fmt.Fprint(a.out, a.text.T(key)+" ")
	answer, _ := bufio.NewReader(a.in).ReadString('\n')
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer != "" && slices.Contains(strings.Fields(a.text.T("cli.yes_words")), answer)
}

func (a *app) restart() *cobra.Command {
	return a.stopping("restart", "cli.restarting", "cli.running", (*api.Client).Restart)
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
