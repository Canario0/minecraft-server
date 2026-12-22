// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/state"
)

func oneName(cmd *cobra.Command, args []string) error {
	if len(args) != 1 {
		return fail("cli.mods_names", cmd.Name())
	}
	return nil
}

func (a *app) modsSearch() *cobra.Command {
	var asJSON bool
	page := 1
	cmd := &cobra.Command{
		Use: "search TEXT...", Short: a.text.T("cli.mods_search"), Long: a.text.T("cli.mods_search_long"),
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 {
				return fail("cli.mods_search_words")
			}
			if last := mods.MaxOffset/mods.PageSize + 1; page < 1 || page > last {
				return fail("cli.mods_page", strconv.Itoa(last))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			c, err := a.connect(ctx)
			if err != nil {
				return err
			}
			found, err := c.SearchMods(ctx, api.ModQuery{Text: strings.Join(args, " "), Offset: (page - 1) * mods.PageSize})
			if err != nil {
				return err
			}
			if asJSON {
				return a.printJSON(found)
			}
			a.showHits(found, args, page)
			return nil
		},
	}
	cmd.Flags().IntVar(&page, "page", 1, a.text.T("cli.flag.page"))
	cmd.Flags().BoolVar(&asJSON, "json", false, a.text.T("cli.flag.json"))
	return cmd
}

// showHits says a row for each hit, its description under it, and how many more there are.
func (a *app) showHits(found api.ModResults, words []string, page int) {
	if len(found.Hits) == 0 {
		a.line(a.text.T("cli.mods_search_none", strings.Join(words, " ")))
		return
	}
	for _, h := range found.Hits {
		a.line("  " + fmt.Sprintf("%-*s", nameWidth, cmp.Or(h.Slug, h.Project)) + "  " + h.Title + "  " + a.text.T("cli.mods_by", h.Author) +
			"  " + present.Downloads(a.text, h.Downloads))
		if h.Description != "" {
			a.line("    " + h.Description)
		}
	}
	more := found.Total - found.Offset - len(found.Hits)
	if more > 0 && page <= mods.MaxOffset/mods.PageSize {
		shown := make([]string, len(words))
		for i, w := range words {
			shown[i] = shellWord(w)
		}
		a.line(a.text.T("cli.mods_search_more", strconv.Itoa(more), strings.Join(shown, " "), strconv.Itoa(page+1)))
	}
}

func (a *app) modsShow() *cobra.Command {
	var asJSON, unstable bool
	cmd := &cobra.Command{
		Use: "show NAME", Short: a.text.T("cli.mods_show"), Long: a.text.T("cli.mods_show_long"),
		Args: oneName, ValidArgsFunction: a.modNames(anyMod, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			c, err := a.connect(ctx)
			if err != nil {
				return err
			}
			card, err := c.ModCard(ctx, api.ModQuery{Name: args[0]})
			if err != nil {
				return err
			}
			if asJSON && (card.Project != "" || card.Own) {
				return a.printJSON(card)
			}
			m, err := c.Mods(ctx)
			if err != nil {
				return err
			}
			return a.showCard(card, args[0], m, unstable)
		},
	}
	cmd.Flags().BoolVar(&unstable, "unstable", false, a.text.T("cli.flag.mod_unstable"))
	cmd.Flags().BoolVar(&asJSON, "json", false, a.text.T("cli.flag.json"))
	return cmd
}

// showCard says what a card is; a name that is no mod is said as an error, after the mods like it.
func (a *app) showCard(card api.ModCard, name string, m api.Mods, unstable bool) error {
	if card.Project == "" && !card.Own {
		a.showSimilar(card)
		if card.File != "" {
			a.line(a.text.T("cli.mods_installed_file", card.File))
		}
		return fail("cli.mods_not_found", name)
	}
	if card.Own {
		a.line(card.Title + "  " + a.text.T("cli.mods_own_card"))
		a.line("  " + a.declares(card, m.Loader))
	} else {
		a.line(card.Title + " (" + cmp.Or(card.Slug, card.Project) + ")")
		facts := []string{a.text.T("cli.mods_downloads", present.Downloads(a.text, card.Downloads))}
		if card.Author != "" {
			facts = slices.Insert(facts, 0, a.text.T("cli.mods_by", card.Author))
		}
		a.line("  " + strings.Join(facts, ", "))
		if card.Description != "" {
			a.line("  " + card.Description)
		}
	}
	if card.File != "" {
		a.line("  " + a.text.T("cli.mods_installed_file", card.File))
	}
	if card.Own {
		return nil
	}
	a.line("  " + a.text.T("cli.mods_versions_for", m.Game, m.Loader))
	shown := 0
	for _, v := range card.Versions {
		if v.Beta && !unstable && !v.Installed {
			continue
		}
		line := "    " + v.Number
		if v.Installed {
			line += "  " + a.text.T("cli.upgrade_installed")
		}
		if v.Beta {
			line += "  " + a.text.T("cli.mods_beta")
		}
		a.line(line)
		shown++
	}
	if shown == 0 {
		a.line("    " + a.text.T("cli.mods_no_versions"))
	}
	return nil
}

// declares says the games that a jar not on Modrinth is for; a plugin's are that one or later.
func (a *app) declares(card api.ModCard, loader string) string {
	switch {
	case card.Declared == "":
		return a.text.T("cli.mods_declares_none", card.Title)
	case loader == "paper":
		return a.text.T("cli.mods_declares_later", card.Title, card.Declared)
	}
	return a.text.T("cli.mods_declares", card.Title, card.Declared)
}

func (a *app) showSimilar(card api.ModCard) {
	if len(card.Similar) == 0 {
		return
	}
	a.say("cli.mods_similar")
	for _, h := range card.Similar {
		a.line("  " + cmp.Or(h.Slug, h.Project) + "  " + h.Title)
	}
}

func (a *app) modsAdd() *cobra.Command {
	var f applying
	var version string
	var unstable bool
	cmd := &cobra.Command{
		Use: "add NAME|FILE.jar...", Short: a.text.T("cli.mods_add"), Long: a.text.T("cli.mods_add_long"),
		Args: someNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			if version != "" && len(args) > 1 {
				return fail("cli.mods_one_version")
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
			jars := slices.DeleteFunc(slices.Clone(args), func(arg string) bool { return !isJar(arg) })
			if len(jars) > mods.MaxUploads {
				return fail("cli.mods_many_jars", strconv.Itoa(mods.MaxUploads))
			}
			if version != "" && len(jars) > 0 {
				return fail("cli.mods_version_jar")
			}
			// The names are all checked before any jar is sent.
			changes := make([]*state.ModChange, len(args))
			var wrong []i18n.Message
			f.enable = map[string]string{}
			for i, arg := range args {
				if isJar(arg) {
					continue
				}
				card, err := c.ModCard(ctx, api.ModQuery{Name: arg})
				if err != nil {
					return err
				}
				var why *i18n.Message
				if changes[i], why = a.addFrom(card, arg, version, unstable, m, f.enable); why != nil {
					wrong = append(wrong, *why)
				}
			}
			if len(wrong) > 0 {
				return &api.Error{Msgs: wrong}
			}
			for i, arg := range args {
				if isJar(arg) {
					if changes[i], err = a.upload(ctx, c, arg); err != nil {
						return err
					}
				}
			}
			var all []state.ModChange
			for _, change := range changes {
				if change != nil {
					all = append(all, *change)
				}
			}
			if len(all) == 0 {
				return nil
			}
			return a.applyMods(ctx, f, all)
		},
	}
	f.flags(a, cmd)
	cmd.Flags().StringVar(&version, "version", "", a.text.T("cli.flag.mod_version"))
	cmd.Flags().BoolVar(&unstable, "unstable", false, a.text.T("cli.flag.mod_unstable"))
	return cmd
}

// isJar is an argument that ends in .jar and is a file that is there.
func isJar(arg string) bool {
	info, err := os.Stat(arg)
	return err == nil && info.Mode().IsRegular() && strings.HasSuffix(arg, ".jar")
}

// upload sends the jar at path and says what the service found of it, and the change that adds it.
func (a *app) upload(ctx context.Context, c *api.Client, path string) (*state.ModChange, error) {
	up, err := c.UploadMod(ctx, path)
	if err != nil {
		return nil, err
	}
	name := cmp.Or(up.Name, up.File)
	if up.OtherGame != "" {
		a.line("! " + a.text.T("cli.mods_up_other_game", name, up.OtherGame))
	}
	if up.Replaces != "" {
		a.line(a.text.T("cli.mods_up_replaces", name, up.Replaces))
	}
	if up.Offline {
		a.line("! " + a.text.T("mods.upload_offline"))
	}
	if up.Project != "" && up.Version != "" {
		return &state.ModChange{Action: "add", Project: up.Project, Version: up.Version}, nil
	}
	return &state.ModChange{Action: "add", File: up.File, SHA512: up.SHA512}, nil
}

// addFrom is the change that adds the mod of card, or why not; a mod that is there is no change.
func (a *app) addFrom(card api.ModCard, name, want string, unstable bool, m api.Mods, enable map[string]string) (*state.ModChange, *i18n.Message) {
	if why := a.notAMod(card, name); why != nil {
		return nil, why
	}
	if card.File != "" {
		enable[card.Project] = card.File
	}
	if want == "" && card.File != "" { // another version is only a change if it is asked for
		a.sayThere(card, m)
		return nil, nil
	}
	v, why := chooseVersion(card, want, unstable)
	if why != nil {
		return nil, why
	}
	if v.Installed {
		a.sayThere(card, m)
		return nil, nil
	}
	return &state.ModChange{Action: "add", Project: card.Project, Version: v.ID}, nil
}

// notAMod says, and gives, why a card cannot be added or updated to a version: it is no mod of Modrinth.
func (a *app) notAMod(card api.ModCard, name string) *i18n.Message {
	switch {
	case card.Own:
		return &i18n.Message{Key: "cli.mods_own_jar", Args: []string{name}}
	case card.Project == "":
		a.showSimilar(card)
		if card.File != "" {
			a.line(a.text.T("cli.mods_installed_file", card.File))
		}
		return &i18n.Message{Key: "cli.mods_not_found", Args: []string{name}}
	}
	return nil
}

// sayThere says that the mod of card is there, and how to enable it if it is not.
func (a *app) sayThere(card api.ModCard, m api.Mods) {
	if j := slices.IndexFunc(m.Installed, func(j api.Mod) bool { return j.File == card.File }); j >= 0 && m.Installed[j].Disabled {
		a.line(a.text.T("cli.mods_already_off", card.Title, shellWord(card.File)))
		return
	}
	a.line(a.text.T("cli.mods_already", card.Title))
}

// chooseVersion is the version of card that want, or the newest, is; a beta only if unstable.
func chooseVersion(card api.ModCard, want string, unstable bool) (api.ModVersion, *i18n.Message) {
	all := make([]mods.Version, len(card.Versions))
	for i, v := range card.Versions {
		all[i] = mods.Version{ID: v.ID, Number: v.Number, Type: "release"}
		if v.Beta {
			all[i].Type = "beta"
		}
	}
	if chosen, ok := mods.Choose(all, want, unstable); ok {
		return card.Versions[slices.IndexFunc(card.Versions, func(v api.ModVersion) bool { return v.ID == chosen.ID })], nil
	}
	switch _, beta := mods.Choose(all, want, true); {
	case want == "":
		return api.ModVersion{}, &i18n.Message{Key: "cli.mods_no_version_any", Args: []string{card.Title}}
	case beta:
		return api.ModVersion{}, &i18n.Message{Key: "cli.mods_is_beta", Args: []string{card.Title, want}}
	}
	return api.ModVersion{}, &i18n.Message{Key: "cli.mods_no_version", Args: []string{card.Title, want}}
}

func (a *app) modsUpdate() *cobra.Command {
	var f applying
	var version string
	var unstable bool
	cmd := &cobra.Command{
		Use: "update NAME...", Short: a.text.T("cli.mods_update"), Long: a.text.T("cli.mods_update_long"),
		Args: someNames, ValidArgsFunction: a.modNames(anyMod, 0),
		RunE: func(cmd *cobra.Command, args []string) error {
			if version != "" && len(args) > 1 {
				return fail("cli.mods_one_version")
			}
			ctx := cmd.Context()
			c, m, picked, err := a.installedNamed(ctx, args)
			if err != nil {
				return err
			}
			changes := plainChanges("update", picked)
			if version != "" {
				card, err := c.ModCard(ctx, api.ModQuery{Name: picked[0].File})
				if err != nil {
					return err
				}
				change, why := a.updateTo(card, picked[0], version, unstable, m)
				if why != nil {
					return &api.Error{Msgs: []i18n.Message{*why}}
				}
				if change == nil {
					return nil
				}
				changes = []state.ModChange{*change}
			}
			return a.applyMods(ctx, f, changes)
		},
	}
	f.flags(a, cmd)
	cmd.Flags().StringVar(&version, "version", "", a.text.T("cli.flag.mod_version"))
	cmd.Flags().BoolVar(&unstable, "unstable", false, a.text.T("cli.flag.mod_unstable"))
	return cmd
}

// updateTo is the change that takes jar to version want of card, or why not; none if it is there.
func (a *app) updateTo(card api.ModCard, jar api.Mod, want string, unstable bool, m api.Mods) (*state.ModChange, *i18n.Message) {
	if why := a.notAMod(card, jar.File); why != nil {
		return nil, why
	}
	v, why := chooseVersion(card, want, unstable)
	if why != nil {
		return nil, why
	}
	if v.Installed {
		a.sayThere(card, m)
		return nil, nil
	}
	return &state.ModChange{Action: "update", File: jar.File, SHA512: jar.SHA512, Project: card.Project, Version: v.ID}, nil
}
