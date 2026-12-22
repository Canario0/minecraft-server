// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/tui"
)

// hasScreen reports whether there is a terminal where the interface can be drawn.
func (a *app) hasScreen() bool {
	kind := os.Getenv("TERM")
	return a.terminal() && kind != "" && kind != "dumb"
}

func (a *app) console() *cobra.Command {
	return &cobra.Command{
		Use: "console", Short: a.text.T("cli.console"), Args: noArgs,
		Long: a.text.T("cli.console_long") + "\n\n" + a.text.T("cli.copying"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !a.hasScreen() {
				return fail("cli.needs_screen")
			}
			return a.tui(cmd.Context(), tui.Options{Console: true})
		},
	}
}

// tui shows the interface as o says; the mouse is as the settings say.
func (a *app) tui(ctx context.Context, o tui.Options) error {
	// The other signals that end a program are already taken care of.
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP, syscall.SIGQUIT)
	defer stop()
	ctx, leave := context.WithCancelCause(ctx)
	defer leave(nil)
	o.Mouse = config.Default().UI.Mouse
	if c, _, err := config.Load(a.p.Config); err == nil {
		o.Mouse = c.UI.Mouse
	}
	err := tui.Run(ctx, a.backend(leave), a.text, o, a.err)
	if errors.Is(context.Cause(ctx), api.ErrPermission) {
		return api.ErrPermission // run knows what to do
	}
	return err
}

// backend is the service for the interface. What the interface cannot know or do by
// itself is added to its status.
type backend struct {
	*api.Client
	app   *app
	leave context.CancelCauseFunc
}

func (a *app) backend(leave context.CancelCauseFunc) backend {
	return backend{api.Dial(a.p.Socket), a, leave}
}

func (b backend) Status(ctx context.Context) (api.Status, error) {
	return b.complete(b.Client.Status(ctx))
}

func (b backend) StatusWithPlayers(ctx context.Context) (api.Status, error) {
	return b.complete(b.Client.StatusWithPlayers(ctx))
}

func (b backend) complete(st api.Status, err error) (api.Status, error) {
	if errors.Is(err, api.ErrPermission) {
		if _, ok := b.app.canRelaunch(); ok {
			b.leave(err)
		}
	}
	if err == nil && present.OlderVersion(st.Version, b.app.version) {
		old := i18n.Message{Key: "cli.old_service", Args: []string{st.Version, b.app.version}}
		st.Warnings = append(slices.Clip(st.Warnings), old)
	}
	return st, err
}
