package present

import (
	"strconv"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

// FoundLines say each update found, and whether there is any.
func FoundLines(p *i18n.Printer, f *state.Found) ([]string, bool) {
	var step state.Step
	if f.Loader != nil {
		step = *f.Loader
	}
	return changeLines(p, f.Mods, step.From, step.To, f.Hotfix, nil, f.Unchecked)
}

// PlanLines say what a change would do, and what it warns of.
func PlanLines(p *i18n.Printer, plan api.ChangePlan) (lines, warnings []string) {
	hotfix := plan.Hotfix
	if plan.To != plan.From {
		lines = append(lines, p.T("cli.update_game", plan.From, plan.To))
		hotfix = nil // it is the change
	}
	more, _ := changeLines(p, plan.Mods, plan.LoaderFrom, plan.LoaderTo, hotfix, plan.Off, plan.Unchecked)
	lines = append(lines, more...)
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

// changeLines say the mods, the loader, the hotfix and the jars that are turned off or
// stay, and whether anything changes.
func changeLines(p *i18n.Printer, mods []state.ModUpdate, loaderFrom, loaderTo string, hotfix *state.Hotfix, off, unchecked []state.Jar) ([]string, bool) {
	var lines []string
	for _, m := range mods {
		lines = append(lines, modLine(p, m))
	}
	loader := loaderTo != "" && loaderTo != loaderFrom
	if loader {
		lines = append(lines, p.T("cli.update_loader", loaderFrom, loaderTo))
	}
	if hotfix != nil {
		lines = append(lines, HotfixLine(p, hotfix))
	}
	for _, j := range off {
		lines = append(lines, p.T("cli.update_off", JarName(j), why(p, j)))
	}
	for _, j := range unchecked {
		lines = append(lines, why(p, j)+": "+j.File)
	}
	return lines, len(mods) > 0 || loader || hotfix != nil || len(off) > 0
}

func modLine(p *i18n.Printer, m state.ModUpdate) string {
	name := m.Name
	if name == "" {
		name = m.File
	}
	switch {
	case m.Dependency:
		return p.T("cli.update_dependency", name)
	case m.Reenable:
		return p.T("cli.update_reenable", name, m.From, m.To)
	case m.Disabled:
		return p.T("cli.update_stays_off", name, m.From, m.To)
	}
	return p.T("cli.update_mod", name, m.From, m.To)
}

// HotfixLine says the hotfix, and the mods that have no version for it yet.
func HotfixLine(p *i18n.Printer, h *state.Hotfix) string {
	switch names := MissingNames(h); len(names) {
	case 0:
		return p.T("cli.update_hotfix", h.Version)
	case 1:
		return p.T("cli.update_hotfix_missing_one", h.Version, names[0])
	default:
		return p.T("cli.update_hotfix_missing", h.Version, strings.Join(names, ", "))
	}
}

// MissingNames are the mods that have no version for the hotfix yet.
func MissingNames(h *state.Hotfix) []string {
	var names []string
	for _, j := range h.Missing {
		names = append(names, JarName(j))
	}
	return names
}

// JarName is the name of a jar's mod, or the file if it has none.
func JarName(j state.Jar) string {
	if j.Name != "" {
		return j.Name
	}
	return j.File
}

// why says the reason that a jar is turned off or stays, in words.
func why(p *i18n.Printer, j state.Jar) string {
	if j.Why == "missing_dependency" && j.Needs == "" {
		return p.T("cli.why.unknown_dependency")
	}
	switch j.Why {
	case "missing_dependency":
		return p.T("cli.why.missing_dependency", j.Needs)
	case "no_version", "not_on_modrinth", "unknown_dependency", "name_taken", "bad_file":
		return p.T("cli.why." + j.Why)
	}
	return j.Why // of a newer service
}

// Automatic says what the service applies by itself, or is empty if nothing.
func Automatic(p *i18n.Printer, u api.Updates) string {
	switch {
	case u.AutoMods && u.AutoHotfix:
		return p.T("cli.updates_auto_both")
	case u.AutoMods:
		return p.T("cli.updates_auto_mods")
	case u.AutoHotfix:
		return p.T("cli.updates_auto_hotfix")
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
