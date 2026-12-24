// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/logs"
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

// forceStop ends Minecraft without saving, if the person agrees. An answer is only about
// what was on the screen: if there is another Minecraft by then, it asks again.
func (a *app) forceStop(ctx context.Context, yes bool) error {
	c := api.Dial(a.p.Socket)
	var k api.Killed
	said := false // with --yes it is about whichever Minecraft there is, so it is said once
	for again := false; ; again = true {
		st, err := a.agreeToForce(ctx, c, yes, again)
		if err != nil {
			return err
		}
		if !yes {
			// The person may have taken a while to answer. If it is another Minecraft by
			// now, that is said before anything else.
			now, err := c.Status(ctx)
			if err != nil {
				return err
			}
			if !now.Started.Equal(st.Started) {
				continue
			}
		}
		if !yes || !said {
			a.say("cli.forcing") // it can take as long as a stop
			said = true
		}
		k, err = c.Kill(ctx, api.KillOptions{Started: st.Started})
		if err == nil {
			break
		}
		if api.First(err).Key != "daemon.other_run" {
			return err
		}
	}
	if k.Outcome == api.Unseen { // Java may never end, and then nothing would
		fmt.Fprintln(a.out, a.text.T("cli.force_unseen")+". "+a.text.T("cli.see_status"))
		return &exitError{code: 1}
	}
	for { // Kill does not wait
		st, err := c.Status(ctx)
		if err != nil {
			return err
		}
		if st.Phase != string(supervisor.Stopping) && !restarting(st) {
			switch k.Outcome {
			case api.Forced:
				a.say("cli.forced")
			case api.Crashed:
				fmt.Fprintln(a.out, a.text.T("cli.force_crashed")+". "+a.text.T("cli.stays_stopped"))
			default:
				a.say("cli.not_forced")
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// agreeToForce returns the Minecraft that the person agrees to end. again is whether it is
// not the one of the last time.
func (a *app) agreeToForce(ctx context.Context, c *api.Client, yes, again bool) (api.Status, error) {
	st, err := c.Status(ctx)
	if err == nil && !yes && a.terminal() && st.Phase == string(supervisor.Running) {
		st, err = c.StatusWithPlayers(ctx)
	}
	if err != nil {
		return st, err
	}
	if over(st) {
		return st, supervisor.ErrNotRunning
	}
	if yes {
		return st, nil
	}
	if !a.terminal() {
		return st, fail("cli.needs_yes")
	}
	if again && st.Started.IsZero() {
		a.say("cli.force_ended")
	} else if again {
		a.say("cli.force_again")
	}
	a.say("cli.force_warning")
	if st.Players != nil {
		a.line(present.Connected(a.text, st.Players))
	}
	if !a.confirm("cli.force_confirm") {
		return st, fail("cli.nothing_done")
	}
	return st, nil
}

// over reports whether there is no Minecraft, and no operation: the service knows whether
// that one is going to launch it.
func over(st api.Status) bool {
	phase := supervisor.Phase(st.Phase)
	return (phase == supervisor.Stopped || phase == supervisor.Failed) && st.Operation == nil
}

func restarting(st api.Status) bool { return st.Operation != nil && st.Operation.Name == "restart" }

// lines is the one reader of the input: a second one would lose what the first buffered.
func (a *app) lines() *bufio.Reader {
	if a.reader == nil {
		a.reader = bufio.NewReader(a.in)
	}
	return a.reader
}

// ask asks for a line, without what was typed before and without its spaces around.
func (a *app) ask(key string, args ...any) string {
	return strings.TrimSpace(a.askExact(key, args...))
}

// askExact is ask, but what is typed is not changed: only the end of the line goes.
func (a *app) askExact(key string, args ...any) string {
	if f, ok := a.in.(*os.File); ok {
		dropTyped(int(f.Fd())) // it fails only if it is not a terminal
	}
	fmt.Fprint(a.out, logs.Sanitize(a.text.T(key, args...))+" ")
	answer, _ := a.lines().ReadString('\n')
	return strings.TrimSuffix(strings.TrimSuffix(answer, "\n"), "\r")
}

// confirm asks a question. Only an explicit yes counts, and nothing that was typed before.
func (a *app) confirm(key string, args ...any) bool {
	answer := strings.ToLower(a.ask(key, args...))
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
			// The console does not tell an answer from the rest: these are the lines that
			// Minecraft wrote right after the command.
			if len(lines) == 0 {
				a.say("cli.cmd_nothing")
				return nil
			}
			a.say("cli.cmd_said")
			for _, l := range lines {
				fmt.Fprintln(a.out, logs.Sanitize(l))
			}
			return nil
		},
	}
}
