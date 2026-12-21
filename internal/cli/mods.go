package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/state"
)

// Widths of the name and the version in the list of mods, for 80 columns.
const (
	nameWidth    = 24
	versionWidth = 12
)

func (a *app) mods() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use: "mods", Short: a.text.T("cli.mods"), Long: a.text.T("cli.mods_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.connect(cmd.Context())
			if err != nil {
				return err
			}
			m, err := c.Mods(cmd.Context())
			if err != nil {
				return err
			}
			if asJSON {
				return a.printJSON(m)
			}
			a.showMods(m)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, a.text.T("cli.flag.json"))
	cmd.AddCommand(
		a.modsMark("enable", func(m api.Mod, _ []state.PendingChange) bool { return m.Disabled }),
		a.modsMark("disable", func(m api.Mod, _ []state.PendingChange) bool { return !m.Disabled }),
		a.modsMark("remove", anyMod), a.modsMark("update", anyMod),
		a.modsCheck(), a.modsVersions(), a.modsApply(), a.modsDiscard(), a.modsUndo(),
	)
	return cmd
}

func anyMod(api.Mod, []state.PendingChange) bool { return true }

// showMods says each jar, then the changes not applied yet, the last failure and the undo.
func (a *app) showMods(m api.Mods) {
	if len(m.Installed) == 0 {
		a.say("cli.mods_none")
	} else {
		a.modRows(m)
	}
	if m.Cut {
		a.line("! " + a.text.T("cli.update_cut"))
	}
	if len(m.Pending) > 0 {
		a.say("cli.mods_pending")
		for _, p := range m.Pending {
			a.line("  " + a.text.T("cli.mods_by", present.Change(a.text, p), p.User, when(p.At)))
		}
		a.say("cli.mods_apply_how")
	}
	if f := m.LastFailure; f != nil {
		a.line(a.text.T("cli.mods_failed", when(f.At)))
		for _, r := range f.Reason {
			a.line("  " + a.text.M(r))
		}
		for _, b := range f.Blamed {
			a.line("  " + a.text.M(b.Message()))
			if b.Offer {
				a.line("    " + a.disableHint(b))
			}
		}
	}
	if m.Undo {
		a.say("cli.mods_undo_how")
	}
	for _, why := range m.NoUndo {
		a.line(present.Capital(a.text.M(why)))
	}
}

// modRows writes a line for each jar, in columns: name, version, on or off, where it is from,
// and the update found and the change not applied yet; then when the updates were looked for.
func (a *app) modRows(m api.Mods) {
	cells := make([][5]string, len(m.Installed))
	var width [4]int
	byChange, checked := false, false
	for n, mod := range m.Installed {
		name := mod.Name
		if mod.Copy {
			name = mod.File
		}
		on := a.text.T("cli.mods_state_on")
		if mod.Disabled {
			on = a.text.T("cli.mods_state_off")
		}
		if mod.ByChange {
			on, byChange = on+"*", true
		}
		var extra []string
		if u := mod.Update; u != nil {
			to := "→ " + u.To
			if u.Older {
				to = a.text.T("cli.update_older", to)
			}
			extra, checked = append(extra, to), true
		}
		if at := slices.IndexFunc(m.Pending, func(p state.PendingChange) bool { return p.File == mod.File && p.SHA512 == mod.SHA512 }); at >= 0 {
			extra = append(extra, "["+present.Action(a.text, m.Pending[at].Action)+"]")
		}
		cells[n] = [5]string{
			i18n.Clip(logs.Sanitize(name), nameWidth), i18n.Clip(logs.Sanitize(mod.Version), versionWidth), on,
			a.source(mod), logs.Sanitize(strings.Join(extra, " ")),
		}
		for c := range width {
			width[c] = max(width[c], ansi.StringWidth(cells[n][c]))
		}
	}
	for _, row := range cells {
		line := "  "
		for c, text := range row[:4] {
			line += text + strings.Repeat(" ", width[c]-ansi.StringWidth(text)+2)
		}
		a.line(line + row[4])
	}
	if byChange {
		a.say("cli.mods_by_change")
	}
	switch {
	case !m.Checked.IsZero():
		a.line(a.text.T("cli.updates_checked", when(m.Checked)))
	case checked: // a check of one mod before any look
		a.say("cli.mods_some_checked")
	default:
		a.say("cli.updates_never")
	}
}

// source says where a jar is from.
func (a *app) source(m api.Mod) string {
	switch {
	case m.Unreadable:
		return a.text.T("cli.mods_src_unreadable")
	case m.Project != "":
		return "Modrinth"
	case m.Own:
		return a.text.T("cli.mods_src_own")
	}
	return a.text.T("cli.mods_src_unknown")
}

// disableHint is the command that turns off a mod that a start blamed.
func (a *app) disableHint(b state.Blamed) string {
	return a.text.T("cli.mods_disable_hint", shellWord(b.File))
}

// shellWord is s as a shell takes it as one word.
func shellWord(s string) string {
	plain := s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("._+-@:,=/", r))
	})
	if plain {
		return s
	}
	return quote([]string{s})
}

// modsCalled are the jars of installed that name is, in any case: their name, id or file.
func modsCalled(installed []api.Mod, name string) []api.Mod {
	var found []api.Mod
	for _, m := range installed {
		if strings.EqualFold(m.Name, name) || m.ID != "" && strings.EqualFold(m.ID, name) || strings.EqualFold(m.File, name) {
			found = append(found, m)
		}
	}
	return found
}

// pick is the jar of installed that each of names is, once each; if one is none or more
// than one, nothing, and why for all of those.
func pick(installed []api.Mod, names []string) ([]api.Mod, error) {
	var picked []api.Mod
	var wrong []i18n.Message
	for _, name := range names {
		switch found := modsCalled(installed, name); len(found) {
		case 0:
			wrong = append(wrong, i18n.Message{Key: "cli.mods_no_match", Args: []string{name}})
		case 1:
			if !slices.ContainsFunc(picked, func(m api.Mod) bool { return m.File == found[0].File }) {
				picked = append(picked, found[0])
			}
		default:
			wrong = append(wrong, i18n.Message{Key: "cli.mods_many", Args: []string{name, files(found)}})
		}
	}
	if len(wrong) > 0 {
		return nil, &api.Error{Msgs: wrong}
	}
	return picked, nil
}

func files(mods []api.Mod) string {
	names := make([]string, len(mods))
	for i, m := range mods {
		names[i] = m.File
	}
	return strings.Join(names, ", ")
}

// pendingOn is the place in list of the change of the jar m, or -1.
func pendingOn(list []state.PendingChange, m api.Mod) int {
	return slices.IndexFunc(list, func(p state.PendingChange) bool { return p.File == m.File && p.SHA512 == m.SHA512 })
}

// someNames checks that a command that takes names has some.
func someNames(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return fail("cli.mods_names", cmd.Name())
	}
	return nil
}

// applying are the options of a command that applies changes to mods, or undoes them.
type applying struct{ yes, now, first, none bool }

func (f *applying) flags(a *app, cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.yes, "yes", false, a.text.T("cli.flag.yes"))
	cmd.Flags().BoolVar(&f.now, "now", false, a.text.T("cli.flag.now"))
	cmd.Flags().BoolVar(&f.first, "backup-first", false, a.text.T("cli.flag.backup_first"))
	cmd.Flags().BoolVar(&f.none, "no-backup", false, a.text.T("cli.flag.no_backup"))
}

func (a *app) modsMark(action string, offer func(api.Mod, []state.PendingChange) bool) *cobra.Command {
	var apply bool
	var f applying
	cmd := &cobra.Command{
		Use: action + " NAME...", Short: a.text.T("cli.mods_" + action), Long: a.text.T("cli.mods_mark_long"),
		Args: someNames, ValidArgsFunction: a.modNames(offer, 0),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !apply && f != (applying{}) {
				return fail("cli.mods_needs_apply")
			}
			ctx := cmd.Context()
			c, err := a.connect(ctx)
			if err != nil {
				return err
			}
			m, err := c.Mods(ctx)
			if err != nil {
				return err
			}
			picked, err := pick(m.Installed, args)
			if err != nil {
				return err
			}
			if apply && f.yes && slices.ContainsFunc(m.Pending, func(p state.PendingChange) bool {
				return !slices.ContainsFunc(picked, func(j api.Mod) bool { return p.File == j.File && p.SHA512 == j.SHA512 })
			}) {
				return fail("cli.mods_others_pending")
			}
			refused := false
			for _, j := range picked {
				before := pendingOn(m.Pending, j)
				after, err := c.MarkMod(ctx, api.MarkRequest{Action: action, File: j.File, SHA512: j.SHA512})
				if err != nil {
					a.sayErrors(api.Messages(err))
					a.markHint(api.First(err))
					refused = true
					continue
				}
				m = after
				switch at := pendingOn(m.Pending, j); {
				case at >= 0 && m.Pending[at].Action == action:
					a.line(a.text.T("cli.mods_marked", present.Change(a.text, m.Pending[at])))
				case before >= 0:
					a.line(a.text.T("cli.mods_unmarked", j.Name))
				default: // one that a change of version turned off, which now its owner keeps off
					a.line(a.text.T("cli.mods_kept_off", j.Name))
				}
			}
			switch {
			case refused:
				return &exitError{1, nil}
			case apply:
				return a.applyMods(ctx, f, false)
			case len(m.Pending) > 0:
				a.say("cli.mods_apply_how")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, a.text.T("cli.flag.apply"))
	f.flags(a, cmd)
	return cmd
}

// sayErrors says reasons as errors.
func (a *app) sayErrors(reasons []i18n.Message) {
	for _, m := range reasons {
		fmt.Fprintln(a.err, logs.Sanitize(a.text.T("cli.error", a.text.M(m))))
	}
}

// markHint says the command that would let a mark that was refused for m be made.
func (a *app) markHint(m i18n.Message) {
	switch {
	case m.Key == "mods.other_copy" && len(m.Args) == 2:
		fmt.Fprintln(a.err, logs.Sanitize(a.text.T("cli.mods_discard_hint", shellWord(m.Args[1]))))
	case m.Key == "mods.too_many":
		fmt.Fprintln(a.err, a.text.T("cli.mods_apply_how"))
	}
}

func (a *app) modsDiscard() *cobra.Command {
	return &cobra.Command{
		Use: "discard [NAME...]", Short: a.text.T("cli.mods_discard"),
		ValidArgsFunction: a.modNames(func(m api.Mod, pending []state.PendingChange) bool { return pendingOn(pending, m) >= 0 }, 0),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			c, err := a.connect(ctx)
			if err != nil {
				return err
			}
			if len(args) == 0 {
				if _, err := c.DiscardMods(ctx, api.DiscardRequest{All: true}); err != nil {
					return err
				}
				a.say("cli.mods_discarded_all")
				return nil
			}
			m, err := c.Mods(ctx)
			if err != nil {
				return err
			}
			changes, err := pickPending(m, args)
			if err != nil {
				return err
			}
			for _, p := range changes {
				if _, err := c.DiscardMods(ctx, api.DiscardRequest{File: p.File, SHA512: p.SHA512}); err != nil {
					return err
				}
				a.line(a.text.T("cli.mods_unmarked", p.Name))
			}
			return nil
		},
	}
}

// pickPending is the pending change that each of names is, by its name or file, or by the
// jar that it is of; as pick, nothing if one is none or more than one.
func pickPending(m api.Mods, names []string) ([]state.PendingChange, error) {
	var picked []state.PendingChange
	var wrong []i18n.Message
	for _, name := range names {
		jars := modsCalled(m.Installed, name)
		var found []state.PendingChange
		for _, p := range m.Pending {
			if strings.EqualFold(p.Name, name) || strings.EqualFold(p.File, name) ||
				slices.ContainsFunc(jars, func(j api.Mod) bool { return j.File == p.File && j.SHA512 == p.SHA512 }) {
				found = append(found, p)
			}
		}
		switch {
		case len(found) == 1:
			if !slices.Contains(picked, found[0]) {
				picked = append(picked, found[0])
			}
		case len(found) > 1:
			var all []string
			for _, p := range found {
				all = append(all, p.File)
			}
			wrong = append(wrong, i18n.Message{Key: "cli.mods_many", Args: []string{name, strings.Join(all, ", ")}})
		case len(jars) == 1:
			wrong = append(wrong, i18n.Message{Key: "cli.mods_no_pending", Args: []string{jars[0].Name}})
		default:
			wrong = append(wrong, i18n.Message{Key: "cli.mods_no_match", Args: []string{name}})
		}
	}
	if len(wrong) > 0 {
		return nil, &api.Error{Msgs: wrong}
	}
	return picked, nil
}

func (a *app) modsCheck() *cobra.Command {
	return &cobra.Command{
		Use: "check NAME...", Short: a.text.T("cli.mods_check"), Long: a.text.T("cli.mods_check_long"),
		Args: someNames, ValidArgsFunction: a.modNames(anyMod, 0),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			c, err := a.connect(ctx)
			if err != nil {
				return err
			}
			m, err := c.Mods(ctx)
			if err != nil {
				return err
			}
			picked, err := pick(m.Installed, args)
			if err != nil {
				return err
			}
			for _, j := range picked {
				found, err := c.CheckMod(ctx, j.File)
				if err != nil {
					return err
				}
				a.showCheck(found)
			}
			return nil
		},
	}
}

// showCheck says what a check of one mod found, what it needs and what it warns of.
func (a *app) showCheck(c api.ModCheck) {
	switch {
	case c.Update != nil:
		a.line(present.ModLine(a.text, *c.Update))
		for _, w := range c.With {
			a.line("  " + a.text.T("cli.mods_with", present.ModLine(a.text, w)))
		}
		for _, w := range present.Conflicts(a.text, c.Broken, c.Missing) {
			a.line("! " + w)
		}
		for _, j := range c.Off {
			a.line("! " + present.OffLine(a.text, j))
		}
		a.line("  " + a.text.T("cli.mods_mark_update", shellWord(c.File)))
	case c.Why != "":
		a.line(c.Name + ": " + present.Why(a.text, c.Why, c.Needs))
	default:
		a.line(a.text.T("cli.mods_newest", c.Name))
	}
}

func (a *app) modsVersions() *cobra.Command {
	return &cobra.Command{
		Use: "versions NAME", Short: a.text.T("cli.mods_versions"),
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return fail("cli.mods_one_name")
			}
			return nil
		},
		ValidArgsFunction: a.modNames(anyMod, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			c, err := a.connect(ctx)
			if err != nil {
				return err
			}
			m, err := c.Mods(ctx)
			if err != nil {
				return err
			}
			picked, err := pick(m.Installed, args)
			if err != nil {
				return err
			}
			v, err := c.ModVersions(ctx, picked[0].File)
			if err != nil {
				return err
			}
			a.showVersions(v)
			return nil
		},
	}
}

// showVersions says a line for each game that a mod has a version for, or the games that a
// jar that is not on Modrinth says that it is for.
func (a *app) showVersions(v api.ModVersions) {
	switch {
	case v.Own && v.Declared == "":
		a.line(a.text.T("cli.mods_declares_none", v.Name))
	case v.Own && v.OrLater:
		a.line(a.text.T("cli.mods_declares_later", v.Name, v.Declared))
	case v.Own:
		a.line(a.text.T("cli.mods_declares", v.Name, v.Declared))
	case len(v.Games) == 0:
		a.line(a.text.T("cli.mods_no_games", v.Name))
	}
	for _, g := range v.Games {
		line := g.Game + "  " + g.Version
		if g.Installed {
			line += "  " + a.text.T("cli.upgrade_installed")
		}
		if g.Beta {
			line += "  " + a.text.T("cli.mods_beta")
		}
		a.line(line)
	}
	if v.More {
		a.say("cli.mods_more")
	}
	if v.OwnOrder {
		a.line("! " + a.text.T("cli.mods_own_order"))
	}
}

func (a *app) modsApply() *cobra.Command {
	var f applying
	cmd := &cobra.Command{
		Use: "apply", Short: a.text.T("cli.mods_apply"), Long: a.text.T("cli.mods_apply_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return a.applyMods(cmd.Context(), f, false) },
	}
	f.flags(a, cmd)
	return cmd
}

func (a *app) modsUndo() *cobra.Command {
	var f applying
	cmd := &cobra.Command{
		Use: "undo", Short: a.text.T("cli.mods_undo"), Long: a.text.T("cli.mods_undo_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return a.applyMods(cmd.Context(), f, true) },
	}
	f.flags(a, cmd)
	return cmd
}

// applyMods shows what applying the pending changes, or undoing the last ones, would do, gets
// the agreement of the person and does it, again while it is not what was shown any more.
func (a *app) applyMods(ctx context.Context, f applying, undo bool) error {
	if f.first && f.none {
		return fail("cli.mods_backup_both")
	}
	plan, apply, ask, free := (*api.Client).ModsPlan, (*api.Client).ApplyMods, "cli.mods_ask", "--mods"
	if undo {
		plan, apply, ask, free = (*api.Client).RevertPlan, (*api.Client).RevertMods, "cli.mods_undo_ask", "--mods-undo"
	}
	r, freeFor := api.ApplyModsRequest{Now: f.now}, free
	agree := func(c *api.Client) error {
		p, err := plan(c, ctx)
		if err != nil {
			return err
		}
		backup := f.first || p.Backup && !f.none
		r.Plan, r.Backup = p.ID, &backup
		a.showModsPlan(p)
		room, key := p.NoBackup, ask+"_no_backup"
		freeFor = free
		if backup {
			room, key, freeFor = api.BackupPlan{Problems: p.Problems, Free: p.Free}, ask, free+" --backup-first"
		}
		if len(room.Problems) > 0 {
			return a.refuse(room.Problems, room.Free, freeFor)
		}
		a.sayUnsaved(p.Unsaved)
		if p.Players != nil && !f.yes && a.terminal() {
			a.line(present.Connected(a.text, p.Players))
		}
		return a.agreed(f.yes, "cli.nothing_changed_mods", key)
	}
	return a.untilAgreed(!f.yes, func() error {
		r.ID = api.NewID()
		_, err := a.perform(ctx, r.ID, "", "", agree, func(ctx context.Context, c *api.Client, on func(api.Progress)) error {
			return apply(c, ctx, r, on)
		})
		return a.blocked(err, freeFor)
	})
}

// showModsPlan says the changes that a plan is of, and what it would do and warns of.
func (a *app) showModsPlan(p api.ModsPlan) {
	if u := p.Undoes; u != nil {
		if u.Names == "" {
			a.line(a.text.T("cli.mods_undoes_some", u.User, when(u.At)))
		} else {
			a.line(a.text.T("cli.mods_undoes", u.User, when(u.At), u.Names))
		}
	} else if len(p.Pending) > 0 {
		a.say("cli.mods_pending")
		for _, c := range p.Pending {
			a.line("  " + a.text.T("cli.mods_by", present.Change(a.text, c), c.User, when(c.At)))
		}
		a.say("cli.mods_plan")
	}
	lines, warnings := present.ModsPlanLines(a.text, p)
	for _, l := range lines {
		a.line("  " + l)
	}
	for _, j := range p.Waiting {
		a.line("  " + a.text.T("cli.mods_waiting", present.JarName(j), j.Needs, shellWord(j.File)))
	}
	for _, w := range warnings {
		a.line("! " + w)
	}
}

// modNames completes the names of the mods that offer takes, but those given already, and no
// more than most if it is not 0. The list asks nobody, so it is quick.
func (a *app) modNames(offer func(api.Mod, []state.PendingChange) bool, most int) cobra.CompletionFunc {
	return func(_ *cobra.Command, args []string, start string) (all []cobra.Completion, _ cobra.ShellCompDirective) {
		if most > 0 && len(args) >= most {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		ctx, cancel := context.WithTimeout(context.Background(), completionWait)
		defer cancel()
		m, err := api.Dial(a.p.Socket).Mods(ctx)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		for _, j := range m.Installed {
			word := callable(m.Installed, j)
			given := slices.ContainsFunc(args, func(s string) bool { return strings.EqualFold(s, word) })
			if offer(j, m.Pending) && !given && strings.HasPrefix(strings.ToLower(word), strings.ToLower(start)) {
				all = append(all, cobra.CompletionWithDesc(word, logs.Sanitize(strings.TrimSpace(j.Name+" "+j.Version))))
			}
		}
		return all, cobra.ShellCompDirectiveNoFileComp
	}
}

// callable is the first of the name, the id and the file of m that is m alone among
// installed and is one plain word.
func callable(installed []api.Mod, m api.Mod) string {
	for _, w := range []string{m.Name, m.ID} {
		if w != "" && shellWord(w) == w && len(modsCalled(installed, w)) == 1 {
			return w
		}
	}
	return m.File
}
