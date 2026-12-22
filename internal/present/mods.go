// SPDX-License-Identifier: GPL-3.0-only

package present

import (
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

// actions are those of internal/mods that can be asked for.
var actions = []string{"enable", "disable", "remove", "update", "add"}

// Action says what a change asked for does, without the mod.
func Action(p *i18n.Printer, action string) string {
	if !slices.Contains(actions, action) {
		return action // of a newer service
	}
	return p.T("cli.mods_action." + action)
}

// Change says a change asked for.
func Change(p *i18n.Printer, c state.ModChange) string { return Action(p, c.Action) + " " + c.Name }

// ModsPlanLines say what applying changes to mods would do, but for the jars that
// stay off and wait for another mod, and what it warns of.
func ModsPlanLines(p *i18n.Printer, plan api.ModsPlan) (lines, warnings []string) {
	for _, m := range plan.Updates {
		lines = append(lines, ModLine(p, m))
	}
	if plan.Downgrade {
		warnings = append(warnings, p.T("mods.downgrade"))
	}
	for _, on := range plan.Enabled {
		if on.NeededBy == "" {
			lines = append(lines, p.T("cli.mods_turned_on", on.Name))
		} else {
			lines = append(lines, p.T("cli.mods_turned_on_for", on.Name, on.NeededBy))
		}
	}
	for _, j := range plan.Off {
		lines = append(lines, OffLine(p, j))
	}
	for _, j := range plan.Removed {
		lines = append(lines, p.T("cli.mods_deleted", JarName(j)))
	}
	for _, j := range plan.Unchecked {
		lines = append(lines, why(p, j)+": "+j.File)
	}
	for _, c := range plan.Done {
		lines = append(lines, p.T("cli.mods_as_asked", Change(p, c)))
	}
	for _, s := range plan.Stale {
		warnings = append(warnings, p.T("cli.mods_stale", Change(p, s.ModChange), Why(p, s.Why, s.Needs)))
	}
	if len(plan.Lost) > 0 {
		warnings = append(warnings, p.T("cli.mods_lost", strings.Join(plan.Lost, ", ")))
	}
	if len(plan.Copies) > 0 {
		warnings = append(warnings, p.T("cli.mods_copies", strings.Join(plan.Copies, ", ")))
	}
	warnings = append(warnings, Conflicts(p, plan.Broken, plan.Missing)...)
	if len(plan.MayHave) > 0 {
		warnings = append(warnings, p.T("cli.mods_may_have", strings.Join(plan.MayHave, ", ")))
	}
	if plan.Cut {
		warnings = append(warnings, p.T("cli.update_cut"))
	}
	if plan.Offline {
		warnings = append(warnings, p.T("cli.mods_offline"))
	}
	for _, n := range plan.Notes {
		warnings = append(warnings, p.M(n))
	}
	return lines, warnings
}

// OffLine says a jar that a change to mods turns off.
func OffLine(p *i18n.Printer, j state.Jar) string {
	switch {
	case j.Why == "asked":
		return p.T("cli.mods_turned_off", JarName(j))
	case j.Why == "missing_dependency" && j.Needs != "":
		return p.T("cli.mods_turned_off_needs", JarName(j), j.Needs)
	}
	return p.T("cli.update_off", JarName(j), why(p, j))
}

// Conflicts say the mods that would not go together, or would lack another; "may" if that is
// not certain.
func Conflicts(p *i18n.Printer, broken, missing []api.ModConflict) []string {
	var out []string
	for _, kind := range []struct {
		key  string
		list []api.ModConflict
	}{{"cli.mods_broken", broken}, {"cli.mods_missing", missing}} {
		for _, c := range kind.list {
			key := kind.key
			if !c.Certain {
				key += "_may"
			}
			out = append(out, p.T(key, c.Name, c.With))
		}
	}
	return out
}

// Differing is version in width screen columns, from the part where it begins to differ
// from other.
func Differing(version, other string, width int) string {
	if width <= 0 {
		return ""
	}
	if ansi.StringWidth(version) <= width {
		return version
	}
	r, o := []rune(version), []rune(other)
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

// Declares says the games that a jar not on Modrinth is for; a plugin's are that one or later.
func Declares(p *i18n.Printer, title, declared, loader string) string {
	switch {
	case declared == "":
		return p.T("cli.mods_declares_none", title)
	case loader == "paper":
		return p.T("cli.mods_declares_later", title, declared)
	}
	return p.T("cli.mods_declares", title, declared)
}
