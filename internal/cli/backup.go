package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/present"
)

func (a *app) backup() *cobra.Command {
	cmd := &cobra.Command{
		Use: "backup", Short: a.text.T("cli.backup"), Long: a.text.T("cli.backup_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(a.backupCreate(), a.backupList(), a.backupKeep(), a.backupRename(), a.backupDelete(), a.backupRestore(), a.backupFree())
	return cmd
}

func (a *app) backupCreate() *cobra.Command {
	var temp, now bool
	var name string
	cmd := &cobra.Command{
		Use: "create", Short: a.text.T("cli.backup_create"), Long: a.text.T("cli.backup_create_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clean, err := backup.CleanName(name)
			if err != nil {
				return err
			}
			if clean == "" && cmd.Flags().Changed("name") {
				return fail("backup.bad_name", strconv.Itoa(backup.NameMost))
			}
			return a.createBackup(cmd.Context(), api.BackupRequest{ID: api.NewID(), Temp: temp, Now: now, Name: clean})
		},
	}
	cmd.Flags().StringVar(&name, "name", "", a.text.T("cli.flag.backup_name", strconv.Itoa(backup.NameMost)))
	cmd.Flags().BoolVar(&temp, "temp", false, a.text.T("cli.flag.temp"))
	cmd.Flags().BoolVar(&now, "now", false, a.text.T("cli.flag.now"))
	return cmd
}

// createBackup makes a backup and says how it goes. Ctrl+C cancels it while the players
// are warned.
func (a *app) createBackup(ctx context.Context, r api.BackupRequest) error {
	name := r.Name
	made, err := a.perform(ctx, r.ID, "daemon.backup.done", "--backup", nil, func(ctx context.Context, c *api.Client, on func(api.Progress)) error {
		return c.CreateBackup(ctx, r, func(p api.Progress) {
			if p.Warning.Key == "backup.name_lost" {
				name = ""
			}
			on(p)
		})
	})
	if err != nil {
		return err
	}
	a.saidBackup(made, name)
	if r.Temp && name != "" {
		a.say("backup.name_temporary")
	}
	return nil
}

// perform connects, lets ask say whether to go on, and then runs do while it says how it
// goes. Ctrl+C before that leaves everything as it was; after it, it cancels while the
// players are warned. It returns the last step with the key hold, which it does not say.
// freeFor is the option of backup free that makes room for it; if it is empty, a lack of room
// is left to the caller.
func (a *app) perform(ctx context.Context, id, hold, freeFor string, ask func(*api.Client) error, do func(context.Context, *api.Client, func(api.Progress)) error) (i18n.Message, error) {
	pressed, ignore := a.interrupts()
	defer ignore()
	ctx, leave := context.WithCancel(ctx)
	defer leave()
	c, err := a.connectUnlessInterrupted(ctx, pressed)
	if err != nil {
		return i18n.Message{}, err
	}
	if ask != nil {
		ignore() // a question is answered or interrupted as usual
		if err := ask(c); err != nil {
			return i18n.Message{}, err
		}
		var again func()
		pressed, again = a.interrupts()
		defer again()
	}
	steps, done := make(chan api.Progress), make(chan error, 1)
	go func() {
		done <- do(ctx, c, func(p api.Progress) {
			select {
			case steps <- p:
			case <-ctx.Done():
			}
		})
	}()
	p := &progress{a: a, id: id}
	var held i18n.Message
	end := func(err error) error {
		p.newLine()
		if freeFor != "" {
			err = a.blocked(err, freeFor)
		}
		return a.blamedHints(ctx, c, err)
	}
	news := a.watch(ctx, c)
	for {
		select {
		case err := <-done:
			return held, end(err)
		case <-pressed:
			return held, a.interrupted(ctx, c, p, done, pressed, "cli.nothing_done", end)
		case st := <-news:
			p.show(st)
		case s := <-steps:
			p.newLine()
			switch {
			case s.Warning.Key != "":
				a.line("! " + a.text.M(s.Warning))
			case hold != "" && s.Step.Key == hold:
				held = s.Step
			default:
				a.line(a.text.M(s.Step))
			}
		}
	}
}

// blocked says why an action could not begin, and how to make room if that is what it
// needs. Other errors go on as they are.
func (a *app) blocked(err error, freeFor string) error {
	var e *api.Error
	if !errors.As(err, &e) || e.Free == nil {
		return err
	}
	return a.refuse(e.Msgs, e.Free, freeFor)
}

// refuse says the reasons that an action cannot begin, and the command of backup free,
// with the option freeFor, if there are old backups to delete to make room.
func (a *app) refuse(reasons []i18n.Message, free *api.FreeOffer, freeFor string) error {
	a.sayErrors(reasons)
	if free != nil && len(free.IDs) > 0 {
		fmt.Fprintln(a.err, a.text.T("cli.free_hint", a.text.Bytes(int64(free.Bytes)), freeFor))
	}
	return &exitError{1, nil}
}

// blamedHints says err and, if a start failed with mods that the log blames, how to turn off
// those that can be.
func (a *app) blamedHints(ctx context.Context, c *api.Client, err error) error {
	if !slices.ContainsFunc(api.Messages(err), func(m i18n.Message) bool { return m.Key == "mods.blamed" }) {
		return err
	}
	st, serr := c.Status(ctx)
	if serr != nil {
		return err
	}
	a.sayErrors(api.Messages(err))
	for _, b := range st.Blamed {
		if b.Offer {
			fmt.Fprintln(a.err, logs.Sanitize(a.disableHint(b)))
		}
	}
	return &exitError{1, nil}
}

// saidBackup says when a backup was made and how big it is, from its last step.
func (a *app) saidBackup(done i18n.Message, name string) {
	if len(done.Args) != 3 {
		if done.Key != "" {
			a.line(a.text.M(done))
		}
		return
	}
	at, err := time.Parse(time.RFC3339, done.Args[1])
	size, ok := i18n.SizeOf(done.Args[2])
	if err != nil || !ok {
		a.line(a.text.M(done))
		return
	}
	a.line(a.text.T("tui.backups.made", present.Named(name, when(at)), a.text.Bytes(size)))
}

func when(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }

// named is how a backup is called: its name, if it has one, and its date.
func named(i backup.Info) string { return present.Named(logs.Sanitize(i.Name), when(i.Created)) }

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
	if first {
		t := l.Page.Totals
		for _, g := range []struct {
			name, note string
			totals     backup.Group
		}{
			{"tui.backups.temporary", "tui.backups.temporary_note", t.Temporary},
			{"tui.backups.permanent", "tui.backups.permanent_note", t.Permanent},
		} {
			if g.totals.Count > 0 {
				a.line(a.text.T(g.name) + " · " + a.text.T(g.note) + " · " + a.text.Bytes(g.totals.Bytes))
			}
		}
	}
	a.rows(l.Page.Items)
	return nil
}

// rows writes a line for each backup, in columns: ID, name and date, kind, size, game version,
// and whether it was copied as it was.
func (a *app) rows(items []backup.Info) {
	cells := make([][5]string, len(items))
	var width [5]int
	for n, i := range items {
		cells[n] = [5]string{i.ID, named(i), present.KindName(a.text, i.Kind), a.text.Bytes(i.Size), i.GameVersion}
		for c, text := range cells[n] {
			cells[n][c] = logs.Sanitize(text)
			width[c] = max(width[c], ansi.StringWidth(cells[n][c]))
		}
	}
	for n, i := range items {
		line := "  "
		for c, text := range cells[n] {
			line += text + strings.Repeat(" ", width[c]-ansi.StringWidth(text)+2)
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
		Use: "keep ID", Short: a.text.T("cli.backup_keep"), Args: oneBackup, ValidArgsFunction: a.backupIDs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.connect(cmd.Context())
			if err != nil {
				return err
			}
			info, err := c.KeepBackup(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			a.line(a.text.T("tui.backups.kept", named(info)))
			return nil
		},
	}
}

func (a *app) backupRename() *cobra.Command {
	var remove bool
	cmd := &cobra.Command{
		Use: "rename ID NAME", Short: a.text.T("cli.backup_rename"), Long: a.text.T("cli.backup_rename_long", strconv.Itoa(backup.NameMost)),
		ValidArgsFunction: a.backupIDs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return fail("cli.rename_args")
			}
			name, err := backup.CleanName(strings.Join(args[1:], " ")) // without quotes, it comes in several
			if err != nil {
				return err
			}
			if remove != (name == "") || remove && len(args) > 1 {
				return fail("cli.rename_args")
			}
			c, err := a.connect(cmd.Context())
			if err != nil {
				return err
			}
			info, err := c.RenameBackup(cmd.Context(), args[0], name)
			if err != nil {
				return err
			}
			if info.Name == "" {
				a.line(a.text.T("tui.backups.unnamed", when(info.Created)))
				return nil
			}
			a.line(a.text.T("tui.backups.renamed", when(info.Created), info.Name))
			if !present.Permanent(info) {
				a.say("backup.name_temporary")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&remove, "clear", false, a.text.T("cli.flag.clear_name"))
	return cmd
}

// completionWait is the most that a shell waits for the IDs of the backups.
const completionWait = 2 * time.Second

// backupIDs completes the ID of a backup with the newest ones, and says what each one is.
func (a *app) backupIDs(_ *cobra.Command, args []string, start string) (all []cobra.Completion, _ cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ctx, cancel := context.WithTimeout(context.Background(), completionWait)
	defer cancel()
	l, err := api.Dial(a.p.Socket).Backups(ctx, backup.Query{Limit: backup.MaxPage})
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	for _, i := range l.Page.Items {
		if strings.HasPrefix(i.ID, start) {
			all = append(all, cobra.CompletionWithDesc(i.ID, named(i)))
		}
	}
	return all, cobra.ShellCompDirectiveNoFileComp
}

// agreed reports whether the person agrees, or says why not.
func (a *app) agreed(yes bool, nothing, ask string, args ...any) error {
	switch {
	case yes:
	case !a.terminal():
		return fail("cli.needs_yes_backup")
	case !a.confirm(ask, args...):
		return fail(nothing)
	}
	return nil
}

func (a *app) backupDelete() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use: "delete ID", Short: a.text.T("cli.backup_delete"), Args: oneBackup, ValidArgsFunction: a.backupIDs,
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if !backup.ValidID(id) {
				return fail("backup.bad_id", id)
			}
			c, err := a.connect(cmd.Context())
			if err != nil {
				return err
			}
			ask := []any{id}
			if !yes && a.terminal() {
				i, err := c.BackupInfo(cmd.Context(), id) // to say which it is
				if err != nil {
					return err
				}
				ask = []any{named(i), present.KindName(a.text, i.Kind), a.text.Bytes(i.Size)}
			}
			if err := a.agreed(yes, "cli.nothing_deleted", "cli.backup_delete_ask", ask...); err != nil {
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

func (a *app) backupRestore() *cobra.Command {
	var confirm string
	var yes, now, first bool
	cmd := &cobra.Command{
		Use: "restore ID", Short: a.text.T("cli.backup_restore"), Long: a.text.T("cli.backup_restore_long"), Args: oneBackup, ValidArgsFunction: a.backupIDs,
		RunE: func(cmd *cobra.Command, args []string) error {
			r := api.RestoreRequest{ID: api.NewID(), Backup: args[0], Now: now, NoBackup: !first}
			if !backup.ValidID(r.Backup) {
				return fail("backup.bad_id", r.Backup)
			}
			ctx, freeFor := cmd.Context(), "--restore "+r.Backup
			if first {
				freeFor += " --backup-first"
			}
			ask := func(c *api.Client) error {
				plan, err := c.RestorePlan(ctx, r.Backup)
				if err != nil {
					return err
				}
				if p := plan.Of(first); len(p.Problems) > 0 {
					return a.refuse(p.Problems, p.Free, freeFor)
				}
				r.Confirm, err = a.restoreAgreed(plan, first, confirm, yes)
				return err
			}
			_, err := a.perform(ctx, r.ID, "", freeFor, ask, func(ctx context.Context, c *api.Client, on func(api.Progress)) error {
				return c.Restore(ctx, r, on)
			})
			return err
		},
	}
	cmd.Flags().StringVar(&confirm, "confirm", "", a.text.T("cli.flag.confirm_version"))
	cmd.Flags().BoolVar(&first, "backup-first", false, a.text.T("cli.flag.backup_first"))
	cmd.Flags().BoolVar(&yes, "yes", false, a.text.T("cli.flag.yes"))
	cmd.Flags().BoolVar(&now, "now", false, a.text.T("cli.flag.now"))
	return cmd
}

// restoreAgreed returns what the request carries as Confirm. A backup of another version
// or loader needs its version typed; a yes never counts for it. It always
// says what is lost.
func (a *app) restoreAgreed(plan api.RestorePlan, first bool, given string, yes bool) (string, error) {
	name := named(plan.Backup)
	ask := "cli.restore_ask_short"
	switch {
	case plan.NoBackup == nil: // no server: nothing is lost
	case first:
		ask = "cli.restore_ask"
	default:
		a.say("cli.restore_loses")
	}
	a.sayUnsaved(plan.Unsaved)
	if plan.Confirm == "" {
		if plan.Players != nil && !yes && a.terminal() {
			a.line(present.Connected(a.text, plan.Players))
		}
		return "", a.agreed(yes, "cli.nothing_restored", ask, name)
	}
	if given == "" && a.terminal() {
		given = a.ask("cli.restore_type", name, plan.Confirm)
	}
	if given != plan.Confirm {
		return "", fail("cli.restore_needs_confirm", plan.Confirm, plan.Backup.ID)
	}
	return given, nil
}

// sayUnsaved says which servers set aside go too, that no backup has.
func (a *app) sayUnsaved(all []api.SetAside) {
	if len(all) == 0 {
		return
	}
	a.say("backup.unsaved_lost")
	for _, s := range all {
		row := "  " + s.Dir
		if !s.At.IsZero() {
			row += " (" + when(s.At) + ")"
		}
		a.line(row)
	}
}

func (a *app) backupFree() *cobra.Command {
	var yes, first, forDelete, forBackup, forUpdate, forMods, forUndo bool
	var forRestore, forUpgrade string
	cmd := &cobra.Command{
		Use: "free", Short: a.text.T("cli.backup_free"), Long: a.text.T("cli.backup_free_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			named := 0
			for _, on := range []bool{forRestore != "", forDelete, forBackup, forUpdate, forUpgrade != "", forMods, forUndo} {
				if on {
					named++
				}
			}
			if named > 1 {
				return fail("cli.free_one")
			}
			if first && forRestore == "" && !forMods && !forUndo {
				return fail("cli.free_first")
			}
			if forRestore != "" && !backup.ValidID(forRestore) {
				return fail("backup.bad_id", forRestore)
			}
			ctx := cmd.Context()
			c, err := a.connect(ctx)
			if err != nil {
				return err
			}
			if !yes && !a.terminal() {
				return fail("cli.needs_yes_backup")
			}
			offer, protect, err := planFree(ctx, c, freeing{forRestore, first, forUpgrade, forDelete, forBackup, forUpdate, forMods, forUndo})
			if err != nil {
				return err
			}
			l, err := c.Backups(ctx, backup.Query{Limit: backup.MaxPage})
			if err != nil {
				return err
			}
			if named == 0 {
				offer = l.Free
			}
			if offer == nil || len(offer.IDs) == 0 {
				a.say("cli.free_nothing")
				return nil
			}
			found := map[string]backup.Info{}
			for {
				for _, i := range l.Page.Items {
					if slices.Contains(offer.IDs, i.ID) {
						found[i.ID] = i
					}
				}
				if len(found) == len(offer.IDs) || !l.Page.More || len(l.Page.Items) == 0 {
					break
				}
				q := backup.Query{Limit: backup.MaxPage, Before: l.Page.Items[len(l.Page.Items)-1].ID}
				if l, err = c.Backups(ctx, q); err != nil {
					return err
				}
			}
			var items []backup.Info
			for _, id := range offer.IDs {
				if i, ok := found[id]; ok {
					items = append(items, i)
				}
			}
			freed := a.text.Bytes(int64(offer.Bytes))
			a.line(a.text.T("tui.backups.free_info", freed))
			a.rows(items)
			if err := a.agreed(yes, "cli.nothing_deleted", "cli.free_ask"); err != nil {
				return err
			}
			if err := c.FreeBackups(ctx, offer.IDs, protect...); err != nil {
				return err
			}
			a.line(a.text.T("tui.backups.freed", freed))
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, a.text.T("cli.flag.yes"))
	cmd.Flags().StringVar(&forRestore, "restore", "", a.text.T("cli.flag.free_restore"))
	cmd.Flags().BoolVar(&first, "backup-first", false, a.text.T("cli.flag.free_first"))
	cmd.Flags().BoolVar(&forDelete, "delete-server", false, a.text.T("cli.flag.free_delete"))
	cmd.Flags().BoolVar(&forBackup, "backup", false, a.text.T("cli.flag.free_backup"))
	cmd.Flags().BoolVar(&forUpdate, "update", false, a.text.T("cli.flag.free_update"))
	cmd.Flags().StringVar(&forUpgrade, "upgrade", "", a.text.T("cli.flag.free_upgrade"))
	cmd.Flags().BoolVar(&forMods, "mods", false, a.text.T("cli.flag.free_mods"))
	cmd.Flags().BoolVar(&forUndo, "mods-undo", false, a.text.T("cli.flag.free_mods_undo"))
	return cmd
}

// freeing is what backup free makes room for: at most one of them, with first for a restore
// and the changes to mods.
type freeing struct {
	restore             string
	first               bool
	upgrade             string
	del, create, update bool
	mods, modsUndo      bool
}

// planFree asks the plan of the action that frees for, if one is named, for its offer of
// room, and what freeing for it keeps.
func planFree(ctx context.Context, c *api.Client, f freeing) (*api.FreeOffer, []string, error) {
	switch {
	case f.restore != "":
		p, err := c.RestorePlan(ctx, f.restore)
		return p.Of(f.first).Free, []string{f.restore}, err
	case f.del:
		p, err := c.DeletePlan(ctx)
		return p.Free, nil, err
	case f.create:
		p, err := c.BackupPlan(ctx)
		return p.Free, nil, err
	case f.update:
		p, err := c.UpdatePlan(ctx)
		return p.Free, nil, err
	case f.upgrade != "":
		p, err := c.UpgradePlan(ctx, f.upgrade, true) // only the room is asked; any version has one
		return p.Free, nil, err
	case f.mods, f.modsUndo:
		plan := (*api.Client).ModsPlan
		if f.modsUndo {
			plan = (*api.Client).RevertPlan
		}
		p, err := plan(c, ctx)
		if f.first {
			return p.Free, nil, err
		}
		return p.NoBackup.Free, nil, err
	}
	return nil, nil, nil
}
