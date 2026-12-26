// SPDX-License-Identifier: GPL-3.0-only

// Package cli is the command line of mcsctl. Its commands ask the service for
// what they need, except serve, which is the service.
package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/paths"
	"github.com/Canario0/minecraft-server/internal/tui"
)

// Execute runs the command in the arguments of the process and returns its exit
// code.
func Execute(version string) int { return newApp(version, os.Stdout, os.Stderr).run(os.Args[1:]) }

type app struct {
	version  string
	p        paths.Paths
	text     *i18n.Printer
	in       io.Reader
	reader   *bufio.Reader
	out, err io.Writer
	// group says whether the account is in the minecraft group, and whether this
	// process has it, which needs logging in again.
	group func() (listed, active bool)
	// terminal says whether there is a person at both ends.
	terminal func() bool
	// interrupts returns a channel that gets something each time that the person presses
	// Ctrl+C, which then does not end the program, and what undoes that.
	interrupts func() (<-chan os.Signal, func())
}

func newApp(version string, out, err io.Writer) *app {
	a := &app{version: version, p: paths.FromEnv(), in: os.Stdin, out: out, err: err, group: minecraftGroup, interrupts: interrupts}
	a.terminal = func() bool { return isTerminal(a.in) && isTerminal(a.out) }
	language := "auto"
	if c, _, err := config.Load(a.p.Config); err == nil {
		language = c.UI.Language
	}
	a.text = i18n.New(i18n.Detect(language, os.Getenv))
	return a
}

func (a *app) run(args []string) int {
	root := a.root()
	root.SetArgs(args)
	err := root.Execute()
	if errors.Is(err, api.ErrPermission) {
		a.relaunch(args) // returns only if it does not apply
	}
	code := 0
	if err != nil {
		code = 1
	}
	if exit, ok := err.(*exitError); ok {
		code, err = exit.code, exit.err
	}
	for _, m := range api.Messages(err) {
		fmt.Fprintln(a.err, logs.Sanitize(a.text.T("cli.error", a.text.M(m))))
	}
	return code
}

// isTerminal reports whether f, a reader or a writer, is one that can be controlled.
func isTerminal(f any) bool {
	file, ok := f.(*os.File)
	return ok && term.IsTerminal(file.Fd())
}

// exitError is a result with its own exit code. err may be nil if there is nothing
// to say about it.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return fmt.Sprintf("exit status %d: %v", e.code, e.err) }
func (e *exitError) Unwrap() error { return e.err }

// say prints a line for people.
func (a *app) say(key string) { fmt.Fprintln(a.out, a.text.T(key)) }

func (a *app) root() *cobra.Command {
	root := &cobra.Command{
		Use: "mcsctl", Short: a.text.T("cli.root"), Version: a.version,
		SilenceErrors: true, SilenceUsage: true,
		Long:              a.text.T("cli.interface") + "\n\n" + a.text.T("cli.copying"),
		CompletionOptions: cobra.CompletionOptions{HiddenDefaultCmd: true}, // for the package
		Args:              cobra.ArbitraryArgs,                             // so that unknown commands get here
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fail("cli.unknown", args[0])
			}
			if a.hasScreen() {
				return a.tui(cmd.Context(), tui.Options{})
			}
			return cmd.Help()
		},
	}
	root.SetOut(a.out)
	root.SetErr(a.err)
	root.SetVersionTemplate("mcsctl {{.Version}}\n")
	root.SetHelpFunc(func(cmd *cobra.Command, _ []string) { a.help(cmd) })
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return flagError(err) })
	// Cobra adds these two in English if they are missing.
	root.PersistentFlags().BoolP("help", "h", false, a.text.T("cli.flag.help"))
	root.Flags().Bool("version", false, a.text.T("cli.flag.version"))
	root.SetHelpCommand(&cobra.Command{
		Use: "help [COMMAND]", Short: a.text.T("cli.help"),
		RunE: func(_ *cobra.Command, args []string) error {
			cmd, rest, err := root.Find(args)
			if err != nil || len(rest) > 0 {
				return fail("cli.unknown", strings.Join(args, " "))
			}
			return cmd.Help()
		},
	})
	root.AddCommand(a.serve(), a.setup(), a.start(), a.stop(), a.restart(), a.cmd(), a.console(), a.logs(), a.status(), a.updates(), a.upgrade(), a.mods(), a.playersCmd(), a.maintenance(), a.backup(), a.deleteServer(), a.config(), a.packageNote())
	return root
}

func fail(key string, args ...string) error { return api.Fail(0, key, args...) }

func noArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return fail("cli.no_args", cmd.Name(), strings.Join(args, " "))
	}
	return nil
}

func flagError(err error) error {
	var unknown *pflag.NotExistError
	var empty *pflag.ValueRequiredError
	var invalid *pflag.InvalidValueError
	switch {
	case errors.As(err, &unknown):
		return fail("cli.unknown_flag", dashes(unknown.GetSpecifiedName(), unknown.GetSpecifiedShortnames()))
	case errors.As(err, &empty):
		return fail("cli.needs_value", dashes(empty.GetSpecifiedName(), empty.GetSpecifiedShortnames()))
	case errors.As(err, &invalid):
		return fail("cli.bad_value", invalid.GetValue(), invalid.GetFlag().Name)
	}
	return fail("cli.bad_flag", err.Error())
}

// dashes writes an option as it was given. short is empty for the long ones.
func dashes(name, short string) string {
	if short != "" {
		return "-" + name
	}
	return "--" + name
}

// help replaces the one of Cobra, which is only in English.
func (a *app) help(cmd *cobra.Command) {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n%s\n  %s\n", cmd.Short, a.text.T("cli.usage"), cmd.UseLine())
	if cmd.HasAvailableSubCommands() {
		fmt.Fprintf(&b, "\n%s\n", a.text.T("cli.commands"))
		width := 10
		for _, c := range cmd.Commands() {
			if !c.Hidden {
				width = max(width, len(c.Name()))
			}
		}
		for _, c := range cmd.Commands() {
			if !c.Hidden {
				fmt.Fprintf(&b, "  %-*s %s\n", width, c.Name(), c.Short)
			}
		}
	}
	fmt.Fprintf(&b, "\n%s\n", a.text.T("cli.options"))
	flags := func(f *pflag.Flag) {
		name := "--" + f.Name
		if f.Shorthand != "" {
			name = "-" + f.Shorthand + ", " + name
		}
		value, usage := pflag.UnquoteUsage(f)
		fmt.Fprintf(&b, "  %-18s %s\n", strings.TrimSpace(name+" "+value), usage)
	}
	cmd.LocalFlags().VisitAll(flags)
	cmd.InheritedFlags().VisitAll(flags)
	if cmd.Long != "" {
		fmt.Fprintf(&b, "\n%s\n", cmd.Long)
	}
	if cmd.HasAvailableSubCommands() {
		fmt.Fprintf(&b, "\n%s\n", a.text.T("cli.more"))
	}
	fmt.Fprint(a.out, b.String())
}
