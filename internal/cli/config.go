// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/editor"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/settings"
)

// conflicts is how many times a change is tried again when the file changes between
// reading it and changing it.
const conflicts = 3

func (a *app) config() *cobra.Command {
	cmd := &cobra.Command{
		Use: "config", Short: a.text.T("cli.config"), Long: a.text.T("cli.config_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	var properties bool
	edit := &cobra.Command{
		Use: "edit", Short: a.text.T("cli.config_edit"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			name := api.SettingsConfig
			if properties {
				name = api.SettingsProperties
			}
			return a.editSettings(cmd.Context(), name)
		},
	}
	edit.Flags().BoolVar(&properties, "properties", false, a.text.T("cli.flag.properties"))
	cmd.AddCommand(&cobra.Command{
		Use: "get [KEY]", Short: a.text.T("cli.config_get"),
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 1 {
				return fail("cli.no_args", "config get "+args[0], args[1])
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				return a.getSetting(cmd.Context(), args[0])
			}
			return a.listSettings(cmd.Context())
		},
	}, &cobra.Command{
		Use: "set KEY VALUE", Short: a.text.T("cli.config_set"),
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 2 {
				return fail("cli.key_value")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error { return a.setSetting(cmd.Context(), args[0], args[1]) },
	}, edit)
	return cmd
}

func (a *app) settings(ctx context.Context) (*api.Client, api.Settings, error) {
	c, err := a.connect(ctx)
	if err != nil {
		return nil, api.Settings{}, err
	}
	s, err := c.Settings(ctx)
	return c, s, err
}

// setting returns the one called key, or why there is none.
func setting(s api.Settings, key string) (api.Setting, error) {
	for _, it := range s.Items {
		if it.Key == key {
			return it, nil
		}
	}
	if _, ok := settings.Find(key); ok { // of server.properties, without a server
		return api.Setting{}, fail("daemon.not_configured")
	}
	return api.Setting{}, settings.Unknown(key)
}

// label is the name of a setting for people.
func (a *app) label(key string) string {
	if s, ok := settings.Find(key); ok {
		return a.text.T(s.Label)
	}
	if key == "backups.dir" { // not in the catalog: the Settings tab does not edit it
		return a.text.T("config.label.backups_dir")
	}
	return key
}

// value is that of a setting, and whether Minecraft waits for a restart to take it.
func (a *app) value(it api.Setting) string {
	v := it.Value
	if it.Pending {
		v += " " + a.text.T("cli.needs_restart")
	}
	for _, m := range []i18n.Message{it.Note, it.Error} {
		if m.Key != "" {
			v += " (" + a.text.M(m) + ")"
		}
	}
	return v
}

// listSettings prints a table: the name, the key and the value of each one.
func (a *app) listSettings(ctx context.Context) error {
	_, s, err := a.settings(ctx)
	if err != nil {
		return err
	}
	names, keys, server := 0, 0, false
	for _, it := range s.Items {
		names = max(names, utf8.RuneCountInString(a.label(it.Key)))
		keys = max(keys, len(it.Key))
		if s, ok := settings.Find(it.Key); ok && s.File == settings.Properties {
			server = true
		}
	}
	for _, it := range s.Items {
		name := a.label(it.Key)
		name += strings.Repeat(" ", names-utf8.RuneCountInString(name))
		fmt.Fprintln(a.out, logs.Sanitize(fmt.Sprintf("%s  %-*s  %s", name, keys, it.Key, a.value(it))))
	}
	if !server {
		a.say("cli.config_no_server")
	}
	return nil
}

// getSetting prints the value alone, for scripts.
func (a *app) getSetting(ctx context.Context, key string) error {
	_, s, err := a.settings(ctx)
	if err != nil {
		return err
	}
	it, err := setting(s, key)
	if err != nil {
		return err
	}
	fmt.Fprintln(a.out, logs.Sanitize(it.Value))
	return nil
}

// setSetting changes a setting whatever its value was: the person has not seen it.
func (a *app) setSetting(ctx context.Context, key, value string) error {
	for try := 1; ; try++ {
		c, s, err := a.settings(ctx)
		if err != nil {
			return err
		}
		rev := s.Config
		if it, ok := settings.Find(key); ok && it.File == settings.Properties {
			rev = s.Properties
		}
		was, _ := setting(s, key)
		err = c.SetSetting(ctx, api.SettingChange{Key: key, Value: value, Revision: rev})
		if errors.Is(err, api.ErrSettingsChanged) && try < conflicts {
			continue
		}
		if err != nil {
			return err
		}
		if s, err = c.Settings(ctx); err != nil {
			return err
		}
		it, err := setting(s, key)
		if err != nil {
			return err
		}
		fmt.Fprintln(a.out, logs.Sanitize(a.label(it.Key)+": "+a.value(it)))
		if text := settings.Opens(it.Key, it.Value); text != "" {
			a.warn(text)
		}
		if key == "white-list" && was.Value == "false" && it.Value == "true" {
			a.warnLeftOut(ctx, c)
		}
		return nil
	}
}

// warnLeftOut says who plays and could not join again with the whitelist on, if it is known.
func (a *app) warnLeftOut(ctx context.Context, c *api.Client) {
	list, err := c.Players(ctx)
	if names, _ := present.LeftOut(list); err == nil && len(names) > 0 {
		a.warn("cli.config_left_out", strings.Join(names, ", "))
	}
}

// editSettings opens a copy of the file in the editor of the person, and sends it to
// the service when it is closed. If it is not valid, the person can go on with it.
func (a *app) editSettings(ctx context.Context, name string) error {
	c, err := a.connect(ctx)
	if err != nil {
		return err
	}
	f, err := c.SettingsFile(ctx, name)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "mcsctl-edit-")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, api.SettingsFileName(name))
	saved := false
	// What the person wrote is never thrown away: unless it was saved, it stays in
	// a folder of their own, and they are told where.
	defer func() {
		if edited, err := os.ReadFile(path); err == nil && !saved && !bytes.Equal(edited, []byte(f.Content)) {
			fmt.Fprintln(a.out, logs.Sanitize(a.text.T("cli.config_kept", path)))
			return
		}
		os.RemoveAll(dir)
	}()
	if err := os.WriteFile(path, []byte(f.Content), 0o600); err != nil {
		return err
	}
	for {
		if err := a.runEditor(path); err != nil {
			return err
		}
		edited, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Equal(edited, []byte(f.Content)) {
			a.say("cli.config_unchanged")
			return nil
		}
		err = c.SaveSettingsFile(ctx, api.SettingsFile{Name: name, Content: string(edited), Revision: f.Revision, Encoding: f.Encoding})
		var invalid *api.Error
		switch {
		case err == nil:
			saved = true
			a.say("cli.config_saved")
			if name == api.SettingsProperties {
				was, _ := instance.ParseProperties([]byte(f.Content))
				is, _ := instance.ParseProperties(edited)
				for _, text := range settings.Opened(was, is) {
					a.warn(text)
				}
			}
			return nil
		case errors.As(err, &invalid) && invalid.Code == 400:
			for _, m := range api.Messages(err) {
				fmt.Fprintln(a.err, logs.Sanitize(a.text.T("cli.error", a.text.M(m))))
			}
			if !a.confirm("cli.config_again") {
				return &exitError{code: 1}
			}
		default:
			return err
		}
	}
}

// warn says what is to be known of something that was done.
func (a *app) warn(key string, args ...any) {
	fmt.Fprintln(a.err, logs.Sanitize(a.text.T("cli.warning", a.text.T(key, args...))))
}

// runEditor opens path in the editor of the person.
func (a *app) runEditor(path string) error {
	cmd := editor.Command(path)
	if f, ok := a.in.(*os.File); ok {
		cmd.Stdin = f
	}
	cmd.Stdout, cmd.Stderr = a.out, a.err
	if err := cmd.Run(); err != nil {
		return &api.Error{Msgs: []i18n.Message{editor.Failed(err)}}
	}
	return nil
}
