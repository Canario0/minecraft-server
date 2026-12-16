package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/present"
)

func (a *app) backup() *cobra.Command {
	cmd := &cobra.Command{
		Use: "backup", Short: a.text.T("cli.backup"), Long: a.text.T("cli.backup_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(a.backupCreate(), a.backupList(), a.backupKeep(), a.backupDelete(), a.backupFree())
	return cmd
}

func (a *app) backupCreate() *cobra.Command {
	var temp, now bool
	cmd := &cobra.Command{
		Use: "create", Short: a.text.T("cli.backup_create"), Long: a.text.T("cli.backup_create_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return offerFree(a.createBackup(cmd.Context(), api.BackupRequest{ID: api.NewID(), Temp: temp, Now: now}))
		},
	}
	cmd.Flags().BoolVar(&temp, "temp", false, a.text.T("cli.flag.temp"))
	cmd.Flags().BoolVar(&now, "now", false, a.text.T("cli.flag.now"))
	return cmd
}

// createBackup makes a backup and says how it goes. Ctrl+C cancels it while the players
// are warned.
func (a *app) createBackup(ctx context.Context, r api.BackupRequest) error {
	pressed, ignore := a.interrupts()
	defer ignore()
	ctx, leave := context.WithCancel(ctx)
	defer leave()
	c, err := a.connectUnlessInterrupted(ctx, pressed)
	if err != nil {
		return err
	}
	steps, done := make(chan api.Progress), make(chan error, 1)
	go func() {
		done <- c.CreateBackup(ctx, r, func(p api.Progress) {
			select {
			case steps <- p:
			case <-ctx.Done():
			}
		})
	}()
	p := &progress{a: a, id: r.ID}
	var made i18n.Message
	end := func(err error) error {
		p.newLine()
		if err == nil {
			a.saidBackup(made)
		}
		return err
	}
	news := a.watch(ctx, c)
	for {
		select {
		case err := <-done:
			return end(err)
		case <-pressed:
			return a.interrupted(ctx, c, p, done, pressed, end)
		case st := <-news:
			p.show(st)
		case s := <-steps:
			p.newLine()
			switch {
			case s.Warning.Key != "":
				a.line("! " + a.text.M(s.Warning))
			case s.Step.Key == "daemon.backup.done":
				made = s.Step
			default:
				a.line(a.text.M(s.Step))
			}
		}
	}
}

// saidBackup says when a backup was made and how big it is, from its last step.
func (a *app) saidBackup(done i18n.Message) {
	if len(done.Args) != 3 {
		return
	}
	at, err := time.Parse(time.RFC3339, done.Args[1])
	size, ok := i18n.SizeOf(done.Args[2])
	if err != nil || !ok {
		a.line(a.text.M(done))
		return
	}
	a.line(a.text.T("tui.backups.made", a.when(at), present.Bytes(a.text, size)))
}

func (a *app) when(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }

func noSpace(e *api.Error) bool { return len(e.Msgs) > 0 && e.Msgs[0].Key == "backup.no_space" }

// offerFree adds to a lack of room how to make some, if it can be made.
func offerFree(err error) error {
	if e, ok := errors.AsType[*api.Error](err); ok && noSpace(e) && e.Free != nil && len(e.Free.IDs) > 0 {
		hint := i18n.Message{Key: "cli.backup_free_hint", Args: []string{i18n.Size(int64(e.Free.Bytes))}}
		return &api.Error{Code: e.Code, Msgs: append(e.Msgs[:len(e.Msgs):len(e.Msgs)], hint)}
	}
	return err
}

func (a *app) backupList() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use: "list", Short: a.text.T("cli.backup_list"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			c, err := a.connect(ctx)
			if err != nil {
				return err
			}
			var l api.BackupList
			for q, first := (backup.Query{Limit: backup.MaxPage}), true; ; first = false {
				if l, err = c.Backups(ctx, q); err != nil {
					return err
				}
				items := l.Page.Items
				if err := a.printBackups(l, first, asJSON); err != nil {
					return err
				}
				if !l.Page.More || len(items) == 0 || (!asJSON && a.terminal() && !a.confirm("cli.backup_more")) {
					break
				}
				q.Before = items[len(items)-1].ID
			}
			if !asJSON {
				a.line(present.Schedule(a.text, l, time.Now()))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, a.text.T("cli.flag.json"))
	return cmd
}

// printBackups writes a page of the list. first is whether it is the first page, which
// is where the problems of the folder go.
func (a *app) printBackups(l api.BackupList, first, asJSON bool) error {
	if asJSON {
		for _, i := range l.Page.Items {
			data, err := json.Marshal(i)
			if err != nil {
				return err
			}
			fmt.Fprintln(a.out, escaped(data))
		}
		return nil
	}
	if first {
		for _, m := range l.Problem {
			a.line("! " + a.text.M(m))
		}
		if len(l.Page.Items) == 0 {
			a.line(a.text.T("tui.backups.none"))
		}
	}
	t := l.Page.Totals
	for _, g := range []struct {
		name, note string
		totals     backup.Group
		kept       bool
	}{
		{"tui.backups.temporary", "tui.backups.temporary_note", t.Temporary, false},
		{"tui.backups.permanent", "tui.backups.permanent_note", t.Permanent, true},
	} {
		var rows []backup.Info
		for _, i := range l.Page.Items {
			if present.Permanent(i) == g.kept {
				rows = append(rows, i)
			}
		}
		if len(rows) > 0 {
			a.line(a.text.T(g.name) + " · " + a.text.T(g.note) + " · " + present.Bytes(a.text, g.totals.Bytes))
			a.rows(rows)
		}
	}
	return nil
}

// rows writes a line for each backup, in columns: ID, date, kind, size, game version,
// and whether it was copied as it was.
func (a *app) rows(items []backup.Info) {
	cells := make([][5]string, len(items))
	var width [5]int
	for n, i := range items {
		cells[n] = [5]string{i.ID, a.when(i.Created), present.KindName(a.text, i.Kind), present.Bytes(a.text, i.Size), i.GameVersion}
		for c, text := range cells[n] {
			cells[n][c] = clean(text)
			width[c] = max(width[c], utf8.RuneCountInString(cells[n][c]))
		}
	}
	for n, i := range items {
		line := "  "
		for c, text := range cells[n] {
			line += fmt.Sprintf("%-*s  ", width[c], text)
		}
		line += "✓"
		if len(i.Unsteady) > 0 {
			line += " !"
		}
		a.line(line)
	}
}

func oneBackup(_ *cobra.Command, args []string) error {
	if len(args) != 1 {
		return fail("cli.one_backup")
	}
	return nil
}

func (a *app) backupKeep() *cobra.Command {
	return &cobra.Command{
		Use: "keep ID", Short: a.text.T("cli.backup_keep"), Args: oneBackup,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.connect(cmd.Context())
			if err != nil {
				return err
			}
			info, err := c.KeepBackup(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			a.line(a.text.T("tui.backups.kept", a.when(info.Created)))
			return nil
		},
	}
}

// agreed reports whether the person agrees, or says why not.
func (a *app) agreed(yes bool, ask string, args ...any) error {
	switch {
	case yes:
	case !a.terminal():
		return fail("cli.needs_yes_backup")
	case !a.confirm(ask, args...):
		return fail("cli.nothing_deleted")
	}
	return nil
}

func (a *app) backupDelete() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use: "delete ID", Short: a.text.T("cli.backup_delete"), Args: oneBackup,
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if !backup.ValidID(id) {
				return fail("backup.bad_id", id)
			}
			c, err := a.connect(cmd.Context())
			if err != nil {
				return err
			}
			if err := a.agreed(yes, "cli.backup_delete_ask", id); err != nil {
				return err
			}
			if err := c.DeleteBackup(cmd.Context(), id); err != nil {
				return err
			}
			a.line(a.text.T("cli.backup_deleted", id))
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, a.text.T("cli.flag.yes"))
	return cmd
}

func (a *app) backupFree() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use: "free", Short: a.text.T("cli.backup_free"), Long: a.text.T("cli.backup_free_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			// The service gives the offer only with a backup that lacks room.
			err := a.createBackup(ctx, api.BackupRequest{ID: api.NewID(), Temp: true})
			e, failed := errors.AsType[*api.Error](err)
			switch {
			case err == nil:
				a.say("cli.backup_free_room")
				return nil
			case !failed || !noSpace(e):
				return err
			case e.Free == nil || len(e.Free.IDs) == 0:
				a.say("cli.backup_free_none")
				return nil
			}
			c := api.Dial(a.p.Socket)
			if err := a.listOffer(ctx, c, e.Free); err != nil {
				return err
			}
			if err := a.agreed(yes, "cli.backup_free_ask"); err != nil {
				return err
			}
			if err := c.FreeBackups(ctx, e.Free.IDs); err != nil {
				return err
			}
			a.line(a.text.T("tui.backups.freed", present.Bytes(a.text, int64(e.Free.Bytes))))
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, a.text.T("cli.flag.yes"))
	return cmd
}

// listOffer shows the backups that an offer would delete, looking at the list one page
// at a time.
func (a *app) listOffer(ctx context.Context, c *api.Client, offer *api.FreeOffer) error {
	a.line(a.text.T("tui.backups.free_info", present.Bytes(a.text, int64(offer.Bytes))))
	left := make(map[string]bool, len(offer.IDs))
	for _, id := range offer.IDs {
		left[id] = true
	}
	for q := (backup.Query{Limit: backup.MaxPage}); len(left) > 0; {
		l, err := c.Backups(ctx, q)
		if err != nil {
			return err
		}
		var rows []backup.Info
		for _, i := range l.Page.Items {
			if left[i.ID] {
				rows = append(rows, i)
				delete(left, i.ID)
			}
		}
		a.rows(rows)
		if !l.Page.More || len(l.Page.Items) == 0 {
			break
		}
		q.Before = l.Page.Items[len(l.Page.Items)-1].ID
	}
	return nil
}
