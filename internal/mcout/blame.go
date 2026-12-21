package mcout

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// Why the log blames a mod or plugin.
const (
	Needs     = "missing"      // a dependency, or a version of it, is missing
	Breaks    = "incompatible" // it does not work with another one
	Java      = "java"         // it needs another Java
	Crashed   = "crashed"      // it failed as it started
	NotLoaded = "not_loaded"   // Paper did not load it
)

const (
	// MaxLines is how many lines from the end of the log are read, and MaxKept how many lines
	// that Blames knows may come before them, from earlier in the start.
	MaxLines    = 200
	MaxKept     = 20
	maxCulprits = 20
)

// Culprit is a mod or plugin that the log blames, by ID, Name or File; Other is the mod or
// version that the line names with it, if any.
type Culprit struct{ ID, Name, File, Reason, Other string }

// The texts of Fabric Loader 0.20.1, in English only, as ResultAnalyzer.addErrorToList writes
// resolution.depends.missing, resolution.depends.mismatch and resolution.breaks.invalid of
// Messages.properties. Its mod ids are as FabricLoaderImpl checks them.
const fabricMod = `^\s*- Mod '.*' \(([a-z][a-z0-9_-]{1,63})\) \S+ `

var (
	fabricMissing = regexp.MustCompile(fabricMod + `requires (.+?) of (\S+), which is missing!$`)
	fabricWrong   = regexp.MustCompile(fabricMod + `requires (.+?) of (.+), but only the wrong versions? (?:is|are) present: .+!$`)
	fabricBreaks  = regexp.MustCompile(fabricMod + `is incompatible with .+? of (.+), yet (?:a )?conflicting versions? (?:is|are) present: .+!$`)
	// What getName gives of a mod that is there: the game and Java without "mod ".
	fabricName = regexp.MustCompile(`^(?:mod )?'(.*)' \(([a-z][a-z0-9_-]{1,63})\)$`)
	// FabricLoaderImpl.invokeEntrypoints, in the exception that a crash prints.
	fabricCrash = regexp.MustCompile(`^(?:Caused by: )?\S+: Could not execute entrypoint stage '[^']*' due to errors, provided by '([a-z][a-z0-9_-]{1,63})' at '`)

	// Paper at 28342c2: LegacyPluginLoadingStrategy and ModernPluginLoadingStrategy, after the
	// name of their logger, which log4j2.xml writes for those not of the game; and
	// PaperPluginInstanceManager.enablePlugin, through the server's logger, which it does not.
	paperNotLoaded = regexp.MustCompile(`^\[(?:LegacyPluginLoadingStrategy|io\.papermc\.paper\.plugin\.entrypoint\.strategy\.modern\.ModernPluginLoadingStrategy)\] ` +
		`Could not load (?:plugin )?'([^']+)' in (?:folder )?'[^']*'$`)
	paperEnabling = regexp.MustCompile(`^Error occurred while enabling (.+) v\S* \(Is it up to date\?\)$`)
	// UnknownDependencyException, in the exception after "Could not load".
	paperMissing = regexp.MustCompile(`^(?:Caused by: )?\S+: Unknown/missing dependency plugins: \[(.+)\]\. Please download and install these plugins to run '(.+)'\.$`)
)

// Blame reads the end of the log of a start, oldest line first, for the mods and plugins that
// it blames: the last ones, with those that Paper did not load last. A line that no rule
// knows says nothing.
func Blame(lines []string) []Culprit {
	var found []Culprit
	for _, line := range lines[max(0, len(lines)-MaxLines-MaxKept):] {
		if c, ok := culprit(line); ok && !slices.Contains(found, c) {
			found = append(found, c)
		}
	}
	found = found[max(0, len(found)-maxCulprits):]
	slices.SortStableFunc(found, func(a, b Culprit) int { return boolInt(a.Reason == NotLoaded) - boolInt(b.Reason == NotLoaded) })
	return found
}

// Blames reports whether a rule knows line.
func Blames(line string) bool {
	_, ok := culprit(line)
	return ok
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// culprit is what one line blames. Paper says it in its errors; Fabric and the exceptions in
// lines of their own, which players cannot write.
func culprit(line string) (Culprit, bool) {
	if l, ok := Parse(line); ok {
		if l.Level != "ERROR" {
			return Culprit{}, false
		}
		if m := paperNotLoaded.FindStringSubmatch(l.Text); m != nil {
			return Culprit{File: path.Base(m[1]), Reason: NotLoaded}, true
		}
		if m := paperEnabling.FindStringSubmatch(l.Text); m != nil {
			return Culprit{Name: m[1], Reason: Crashed}, true
		}
		return Culprit{}, false
	}
	if m := fabricMissing.FindStringSubmatch(line); m != nil {
		return Culprit{ID: m[1], Reason: Needs, Other: needed(m[3], m[2])}, true
	}
	if m := fabricWrong.FindStringSubmatch(line); m != nil {
		name, id := fabricOther(m[3])
		if id == "java" {
			return Culprit{ID: m[1], Reason: Java, Other: m[2]}, true
		}
		return Culprit{ID: m[1], Reason: Needs, Other: needed(name, m[2])}, true
	}
	if m := fabricBreaks.FindStringSubmatch(line); m != nil {
		name, _ := fabricOther(m[2])
		return Culprit{ID: m[1], Reason: Breaks, Other: name}, true
	}
	if m := fabricCrash.FindStringSubmatch(line); m != nil {
		return Culprit{ID: m[1], Reason: Crashed}, true
	}
	if m := paperMissing.FindStringSubmatch(line); m != nil {
		return Culprit{Name: m[2], Reason: Needs, Other: m[1]}, true
	}
	return Culprit{}, false
}

// fabricOther is the name and id of a mod as Fabric names it, or s itself if it is not so.
func fabricOther(s string) (name, id string) {
	if m := fabricName.FindStringSubmatch(s); m != nil {
		return m[1], m[2]
	}
	return s, ""
}

// needed is mod with the versions that would do, unless any would.
func needed(mod, versions string) string {
	if versions == "any version" {
		return mod
	}
	return mod + " (" + strings.TrimSpace(versions) + ")"
}
