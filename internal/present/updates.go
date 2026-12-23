// SPDX-License-Identifier: GPL-3.0-only

package present

import (
	"slices"
	"strconv"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

// FoundLines say each update found, and last the hotfix of the game, and whether there is any.
func FoundLines(p *i18n.Printer, f *state.Found) ([]string, bool) {
	var step state.Step
	if f.Loader != nil {
		step = *f.Loader
	}
	lines := changeLines(p, f.Mods, step.From, step.To, nil, f.Unchecked)
	if f.Hotfix != nil {
		lines = append(lines, hotfixLine(p, f.Hotfix))
	}
	return lines, f.Any() || f.Hotfix != nil
}

// PlanLines say what a change would do, and what it warns of.
func PlanLines(p *i18n.Printer, plan api.ChangePlan) (lines, warnings []string) {
	if plan.To != plan.From {
		lines = append(lines, p.T("cli.update_game", plan.From, plan.To))
	}
	lines = append(lines, changeLines(p, plan.Mods, plan.LoaderFrom, plan.LoaderTo, plan.Off, plan.Unchecked)...)
	if len(plan.Conflicts) > 0 {
		warnings = append(warnings, p.T("cli.update_conflicts", strings.Join(plan.Conflicts, ", ")))
	}
	if plan.Cut {
		warnings = append(warnings, p.T("cli.update_cut"))
	}
	if plan.FailedBefore {
		warnings = append(warnings, p.T("cli.update_failed_before"))
	}
	return lines, warnings
}

// changeLines say the mods, the loader and the jars that are turned off or stay.
func changeLines(p *i18n.Printer, mods []state.ModUpdate, loaderFrom, loaderTo string, off, unchecked []state.Jar) []string {
	var lines []string
	for _, m := range mods {
		lines = append(lines, ModLine(p, m))
	}
	if loaderTo != "" && loaderTo != loaderFrom {
		lines = append(lines, p.T("cli.update_loader", loaderFrom, loaderTo))
	}
	for _, j := range off {
		lines = append(lines, p.T("cli.update_off", JarName(j), why(p, j)))
	}
	for _, j := range unchecked {
		lines = append(lines, why(p, j)+": "+j.File)
	}
	return lines
}

// ModLine says a new version of a mod, or a mod that comes or is turned on again.
func ModLine(p *i18n.Printer, m state.ModUpdate) string {
	line := modStep(p, m)
	if m.Older {
		return p.T("cli.update_older", line)
	}
	return line
}

func modStep(p *i18n.Printer, m state.ModUpdate) string {
	name := m.Name
	if name == "" {
		name = m.File
	}
	switch {
	case m.Added && m.File != "": // a jar sent up in the place of another
		return p.T("cli.mods_added_over", strings.TrimSpace(p.T("cli.mods_added", name, m.To)), m.File)
	case m.Added:
		return strings.TrimSpace(p.T("cli.mods_added", name, m.To))
	case m.Dependency:
		return p.T("cli.update_dependency", name)
	case m.Reenable:
		return p.T("cli.update_reenable", name, m.From, m.To)
	case m.Disabled && !strings.HasSuffix(m.File, ".disabled"): // on now
		return p.T("cli.update_turns_off", name, m.From, m.To)
	case m.Disabled:
		return p.T("cli.update_stays_off", name, m.From, m.To)
	}
	return p.T("cli.update_mod", name, m.From, m.To)
}

// hotfixLine says that the hotfix is out, and how many mods have no version for it yet.
func hotfixLine(p *i18n.Printer, h *state.Hotfix) string {
	switch n := len(h.Missing); n {
	case 0:
		return p.T("cli.update_hotfix", h.Version)
	case 1:
		return p.T("cli.update_hotfix_missing_one", h.Version)
	default:
		return p.T("cli.update_hotfix_missing", h.Version, strconv.Itoa(n))
	}
}

// JarName is the name of a jar's mod, or the file if it has none.
func JarName(j state.Jar) string {
	if j.Name != "" {
		return j.Name
	}
	return j.File
}

// why says the reason that a jar is turned off or stays, in words.
func why(p *i18n.Printer, j state.Jar) string { return Why(p, j.Why, j.Needs) }

// reasons are those of internal/mods that are said alike whatever they are about.
var reasons = []string{"no_version", "not_on_modrinth", "unknown_dependency", "name_taken", "bad_file", "other_game", "older_version", "gone", "changed", "unknown_action", "already_off"}

// Why says reason, of internal/mods, in words; needs is the mod that it is about, if any.
func Why(p *i18n.Printer, reason, needs string) string {
	switch {
	case reason == "missing_dependency" && needs == "":
		return p.T("cli.why.unknown_dependency")
	case reason == "missing_dependency":
		return p.T("cli.why.missing_dependency", needs)
	case slices.Contains(reasons, reason):
		return p.T("cli.why." + reason)
	}
	return reason // of a newer service
}

// Automatic says what the service applies by itself, or is empty if nothing.
func Automatic(p *i18n.Printer, u api.Updates) string {
	if u.AutoMods {
		return p.T("cli.updates_auto_mods")
	}
	return ""
}

// UpdatesFound says what the last look found, in short, or nothing if it found nothing.
func UpdatesFound(p *i18n.Printer, u api.UpdatesBrief) []string {
	var found []string
	switch {
	case u.Mods == 1:
		found = append(found, p.T("cli.updates_mod_one"))
	case u.Mods > 1:
		found = append(found, p.T("cli.updates_mods", strconv.Itoa(u.Mods)))
	}
	if u.Loader != "" {
		found = append(found, p.T("cli.updates_loader", u.Loader))
	}
	if u.Hotfix != "" {
		found = append(found, p.T("cli.update_hotfix", u.Hotfix))
	}
	return found
}
