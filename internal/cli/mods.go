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

// Widths of the name and the versions in the list of mods, for 80 columns.
const (
	nameWidth    = 22
	versionWidth = 11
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
		a.modsChange("enable", func(m api.Mod) bool { return m.Disabled }),
		a.modsChange("disable", func(m api.Mod) bool { return !m.Disabled }),
		a.modsChange("remove", anyMod), a.modsChange("update", anyMod),
		a.modsCheck(), a.modsVersions(), a.modsUndo(),
	)
	return cmd
}

func anyMod(api.Mod) bool { return true }

// showMods says each jar, then the last failure and the undo.
func (a *app) showMods(m api.Mods) {
	if len(m.Installed) == 0 {
		a.say("cli.mods_none")
	} else {
		a.modRows(m)
	}
	if m.Cut {
		a.line("! " + a.text.T("cli.update_cut"))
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
// and the update found; then when the updates were looked for.
func (a *app) modRows(m api.Mods) {
	cells := make([][5]string, len(m.Installed))
	var width [4]int
	byChange := false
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
		version, update := i18n.Clip(logs.Sanitize(mod.Version), versionWidth), ""
		if u := mod.Update; u != nil {
			arrow := "→ "
			if u.Older {
				arrow = "↓ " // a lower number; mcsctl updates says it
			}
			from, to := logs.Sanitize(mod.Version), logs.Sanitize(u.To)
			version, update = differing(from, to, versionWidth), arrow+differing(to, from, versionWidth)
		}
		cells[n] = [5]string{i18n.Clip(logs.Sanitize(name), nameWidth), version, on, a.source(mod), update}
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
	case m.SomeChecked:
		a.say("cli.mods_some_checked")
	default:
		a.say("cli.updates_never")
	}
}

// differing is version in width screen columns, from the part where it begins to differ from other.
func differing(version, other string, width int) string {
	r, o := []rune(version), []rune(other)
	if ansi.StringWidth(version) <= width {
		return version
	}
	same := 0
	for same < min(len(r), len(o)) && r[same] == o[same] {
		same++
	}
	for i := same - 1; i > 0; i-- {
		if strings.ContainsRune("-+._", r[i]) {
			r = append([]rune("…"), r[i+1:]...)
			break
		}
	}
	return ansi.TruncateWc(ansi.Truncate(string(r), width, "…"), width, "…")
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

// shellWord is s as a shell takes it as one word, the last of a command of mcsctl, which
// does not take it for an option.
func shellWord(s string) string {
	word := s
	if s == "" || strings.ContainsFunc(s, func(r rune) bool {
		return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("._+-@:,=/", r))
	}) {
		word = quote([]string{s})
	}
	if strings.HasPrefix(s, "-") {
		word = "-- " + word
	}
	return word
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

// modsChange asks for action on the mods named, shows what it does and applies it once agreed.
func (a *app) modsChange(action string, offer func(api.Mod) bool) *cobra.Command {
	var f applying
	cmd := &cobra.Command{
		Use: action + " NAME...", Short: a.text.T("cli.mods_" + action), Long: a.text.T("cli.mods_change_long"),
		Args: someNames, ValidArgsFunction: a.modNames(offer, 0),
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
			changes := make([]state.ModChange, len(picked))
			for i, j := range picked {
				changes[i] = state.ModChange{Action: action, File: j.File, SHA512: j.SHA512}
			}
			return a.applyMods(ctx, f, changes, false)
		},
	}
	f.flags(a, cmd)
	return cmd
}

// sayErrors says reasons as errors.
func (a *app) sayErrors(reasons []i18n.Message) {
	for _, m := range reasons {
		fmt.Fprintln(a.err, logs.Sanitize(a.text.T("cli.error", a.text.M(m))))
	}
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
		a.line("  " + a.text.T("cli.mods_update_hint", shellWord(c.File)))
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

func (a *app) modsUndo() *cobra.Command {
	var f applying
	cmd := &cobra.Command{
		Use: "undo", Short: a.text.T("cli.mods_undo"), Long: a.text.T("cli.mods_undo_long"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return a.applyMods(cmd.Context(), f, nil, true) },
	}
	f.flags(a, cmd)
	return cmd
}

// applyMods shows what applying changes, or undoing the last ones if undo, would do, gets the
// agreement of the person and does it, again while it is not what was shown any more.
func (a *app) applyMods(ctx context.Context, f applying, changes []state.ModChange, undo bool) error {
	if f.first && f.none {
		return fail("cli.mods_backup_both")
	}
	plan := func(c *api.Client) (api.ModsPlan, error) { return c.ModsPlan(ctx, changes) }
	apply, ask := (*api.Client).ApplyMods, "cli.mods_ask"
	if undo {
		plan = func(c *api.Client) (api.ModsPlan, error) { return c.RevertPlan(ctx) }
		apply, ask = (*api.Client).RevertMods, "cli.mods_undo_ask"
	}
	r := api.ApplyModsRequest{Now: f.now, Changes: changes}
	agree := func(c *api.Client) error {
		p, err := plan(c)
		if err != nil {
			return err
		}
		backup := f.first || p.Backup && !f.none
		r.Plan, r.Backup = p.ID, &backup
		a.showModsPlan(p)
		room, key := p.NoBackup, ask+"_no_backup"
		if backup {
			room, key = api.BackupPlan{Problems: p.Problems, Free: p.Free}, ask
		}
		if len(room.Problems) > 0 {
			return a.refuse(room.Problems, room.Free)
		}
		a.sayUnsaved(p.Unsaved)
		if p.Players != nil && !f.yes && a.terminal() {
			a.line(present.Connected(a.text, p.Players))
		}
		return a.agreed(f.yes, "cli.nothing_changed_mods", key)
	}
	return a.untilAgreed(!f.yes, func() error {
		r.ID = api.NewID()
		_, err := a.perform(ctx, r.ID, "", agree, func(ctx context.Context, c *api.Client, on func(api.Progress)) error {
			return apply(c, ctx, r, on)
		})
		return err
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
	} else {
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
func (a *app) modNames(offer func(api.Mod) bool, most int) cobra.CompletionFunc {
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
			if word != logs.Sanitize(word) || strings.HasPrefix(word, "-") { // it cannot be typed as it is
				continue
			}
			given := slices.ContainsFunc(args, func(s string) bool { return strings.EqualFold(s, word) })
			if offer(j) && !given && strings.HasPrefix(strings.ToLower(word), strings.ToLower(start)) {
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
