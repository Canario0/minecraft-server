// SPDX-License-Identifier: GPL-3.0-only

package mods

import (
	"maps"
	"slices"
	"strings"
)

// Input is what a plan of a change is built from.
type Input struct {
	Game      string // the target game
	Same      bool   // it is the game installed
	Jars      []Jar
	Installed map[string]Version // by SHA512: Identify
	Latest    map[string]Version // by SHA512, for Game: Latest
	Deps      map[string]Version // by project, for Game: required ones not installed
	Names     map[string]string  // project → title
	ByChange  []string           // Base() of jars that a change of the game disabled

	Wants      []Want             // the changes of the owner, the later ones last; with any, the plan is only of them
	Plugins    bool               // the jars are plugins, whose Games is the api-version
	Downloaded map[string]Meta    // by SHA512: what the new files say, once they are here
	Picked     map[string]Version // by ID: the versions that Wants name
	Uploads    map[string]Jar     // by SHA512: the jars that the owner sent, read
}

// Update is a jar replaced by a new version, or a new dependency.
type Update struct {
	Jar                                          string // File it replaces; empty for a new dependency
	To                                           File
	Project, Name, FromNumber, ToNumber, Version string
	Dependency, Reenable, Disabled               bool
	Added                                        bool     // a new mod that the owner asks for
	Older                                        bool     // ToNumber is lower than FromNumber
	Needs                                        []string // projects of the new dependencies it needs, all the way down
}

// Reason says why a jar is turned off or left as it is.
type Reason string

const (
	NoVersion         Reason = "no_version"
	NotOnModrinth     Reason = "not_on_modrinth"
	MissingDependency Reason = "missing_dependency" // Needs names it
	UnknownDependency Reason = "unknown_dependency"
	NameTaken         Reason = "name_taken"
	BadFile           Reason = "bad_file" // there is a version, but its file cannot be used
	Asked             Reason = "asked"
	OtherGame         Reason = "other_game"     // it says that it is not for the game
	OlderVersion      Reason = "older_version"  // the version offered is lower than the installed one
	Gone              Reason = "gone"           // the jar is not there any more
	Changed           Reason = "changed"        // there is another jar with its name, or it has another name
	UnknownAction     Reason = "unknown_action" // of another version of the program
	AlreadyOff        Reason = "already_off"    // the mod to add is there, disabled
)

// Off is a jar a change disables or deletes.
type Off struct {
	File, Name, Needs string
	Why               Reason
}

// Unchecked is a jar that stays as it is, unchecked or not updated.
type Unchecked struct {
	Jar
	Why   Reason
	Needs string
}

// Plan is what a change does to each jar.
type Plan struct {
	Updates   []Update
	Off       []Off
	Unchecked []Unchecked
	Conflicts []string // names of installed projects that a new version says it breaks; Broken with Wants

	// What follows is only of a plan of Wants.
	Enabled []On
	Removed []Off
	Waiting []Off      // jars that stay disabled and need one that the plan enables
	Lost    []string   // names of the mods whose going takes blocks or items
	Copies  []string   // names of the mods it touches that have more than one copy active
	Broken  []Conflict // mods that do not go together
	Missing []Conflict // mods that lack another
	MayHave []string   // names of the jars that could not be read whole: they may have what others lack or go off for
	Stale   []Want     // cannot be done, for their Reason
	Done    []Want     // are so already
}

// Empty reports whether the plan changes no jar.
func (p Plan) Empty() bool {
	return len(p.Updates) == 0 && len(p.Off) == 0 && len(p.Enabled) == 0 && len(p.Removed) == 0
}

// item is a jar and what the plan does with it.
type item struct {
	Jar
	from     Version  // installed; zero if not on Modrinth
	to       *Version // the version it will have, if it changes
	asIs     bool     // to is from: reenabled without a download
	byChange bool
	off      bool
	why      Reason // set when it stays unchecked
	needs    string
}

func (it *item) owner() bool { return it.Disabled && !it.byChange }

// turn is when the jar chooses its file: those in use first, then those that a change
// turned off, and those that the owner did last.
func (it *item) turn() int {
	switch {
	case !it.Disabled:
		return 0
	case it.byChange:
		return 1
	}
	return 2
}

// runs reports whether the jar is active after the change.
func (it *item) runs() bool { return !it.off && (!it.Disabled || it.byChange && it.to != nil) }

// loads reports whether the server uses the jar after the change.
func (it *item) loads() bool { return it.runs() && !it.Meta.ClientOnly }

// down reports whether the jar will not run because of a change of the game.
func (it *item) down() bool { return it.off || it.byChange && it.to == nil }

func (it *item) running() Version {
	if it.to != nil {
		return *it.to
	}
	return it.from
}

type builder struct {
	in       Input
	items    []*item
	plan     Plan
	taken    map[string]bool   // files in the folder and the ones the plan writes
	depFiles map[string]string // files of the new dependencies, to their projects
	have     map[string]bool   // keys of the installed jars that no change has to bring
	ownerOff map[string]string // keys of the jars the owner disabled, to their names
}

// Build plans what a change to in.Game does to each jar, or what in.Wants do if there
// are any, without touching any.
func Build(in Input) Plan {
	if len(in.Wants) > 0 {
		return buildWants(in)
	}
	b := builder{in: in, taken: map[string]bool{}, depFiles: map[string]string{}, have: map[string]bool{}, ownerOff: map[string]string{}}
	jars := slices.SortedFunc(slices.Values(in.Jars), func(x, y Jar) int { return strings.Compare(x.File, y.File) })
	project := func(j Jar) string { return in.Installed[j.SHA512].Project }
	inUse := func(j Jar) bool { // another copy, as when the owner put a newer one by hand
		return slices.ContainsFunc(jars, func(o Jar) bool {
			return !o.Disabled && (project(j) != "" && project(o) == project(j) || j.Meta.ID != "" && o.Meta.ID == j.Meta.ID)
		})
	}
	for _, j := range jars {
		it := &item{Jar: j, byChange: j.Disabled && slices.Contains(in.ByChange, j.Base()) && !inUse(j)}
		if v, ok := in.Installed[j.SHA512]; ok && j.SHA512 != "" {
			it.from = v
		}
		for _, k := range b.keys(it) {
			if !it.owner() || it.Meta.ClientOnly {
				b.have[k] = true
			} else if _, seen := b.ownerOff[k]; !seen {
				b.ownerOff[k] = b.label(it)
			}
		}
		b.taken[j.File] = true
		b.items = append(b.items, it)
	}
	for _, it := range slices.SortedStableFunc(slices.Values(b.items), func(x, y *item) int { return x.turn() - y.turn() }) {
		b.choose(it)
	}
	for _, it := range b.items {
		b.block(it)
	}
	b.cascade()
	return b.finish()
}

func (b *builder) choose(it *item) {
	if it.from.ID == "" {
		if !it.Disabled {
			it.why = NotOnModrinth
		}
		return
	}
	why := NoVersion
	if next, ok := b.in.Latest[it.SHA512]; ok && b.newer(it, next) {
		f, _ := next.Primary()
		switch {
		case next.BadFile:
			why = BadFile
		case b.claim(it, f.Name):
			it.to = &next
			return
		default:
			why = NameTaken
		}
	}
	if it.byChange && b.works(it) {
		if b.reenable(it) {
			return
		}
		why = NameTaken
	}
	b.leave(it, why, "")
}

func (b *builder) works(it *item) bool { return slices.Contains(it.from.Games, b.in.Game) }

// reenable brings back a jar disabled by a change as it is, if its name is free.
func (b *builder) reenable(it *item) bool {
	if !b.claim(it, it.Base()) {
		return false
	}
	it.to, it.asIs = &it.from, true
	return true
}

// newer reports whether next may replace the installed version: of the same project,
// for the game and, unless the jar must move to another game, published later.
func (b *builder) newer(it *item, next Version) bool {
	if !replaces(next, it.from, b.in.Game) {
		return false
	}
	if b.works(it) || b.in.Same && !it.byChange {
		return !it.from.Published.IsZero() && next.Published.After(it.from.Published)
	}
	return true
}

// replaces reports whether next is another version of the project of from, for game.
func replaces(next, from Version, game string) bool {
	_, primary := next.Primary()
	return primary && next.Project == from.Project && next.ID != from.ID && slices.Contains(next.Games, game)
}

// claim takes the file name for it; false if another jar has it. A jar that the owner
// turned off takes the name without .disabled too, as it is downloaded with it.
func (b *builder) claim(it *item, name string) bool {
	place := name
	if it.owner() {
		place += ".disabled"
	}
	if name != it.File && b.taken[name] || place != it.File && b.taken[place] || b.depFiles[name] != "" {
		return false
	}
	b.taken[name], b.taken[place] = true, true
	return true
}

// claimDep takes the file name for a new dependency on project; false if a jar or
// another dependency has it.
func (b *builder) claimDep(project, name string) bool {
	if by := b.depFiles[name]; b.taken[name] || by != "" && by != project {
		return false
	}
	b.depFiles[name] = project
	return true
}

// leave keeps the jar without a new version: off if it does not run on the game it
// must move to, unchecked if it runs and why is worth telling. A bad file never turns
// it off: there is a version, which cannot be had.
func (b *builder) leave(it *item, why Reason, needs string) {
	switch {
	case it.Disabled:
		if why != NoVersion {
			it.why, it.needs = why, needs
		}
	case !b.in.Same && !b.works(it) && why != BadFile:
		b.turnOff(it, needs, why)
	case why != NoVersion:
		it.why, it.needs = why, needs
	}
}

// block drops a change whose required dependencies cannot be had.
func (b *builder) block(it *item) {
	if it.to == nil || !it.loads() {
		return
	}
	needs, why := b.lacks(*it.to, map[string]bool{}, nil)
	if why != "" && !it.asIs && it.byChange && b.works(it) && b.reenable(it) {
		needs, why = b.lacks(*it.to, map[string]bool{}, nil)
	}
	if why != "" {
		it.to, it.asIs = nil, false
		b.leave(it, why, needs)
	}
}

// lacks walks the required dependencies of v that are not installed and not in seen,
// calling add for each one found in Deps, and says which first cannot be had.
func (b *builder) lacks(v Version, seen map[string]bool, add func(Version)) (string, Reason) {
	for _, d := range v.Deps {
		k := depKey(d)
		if !d.Required || b.have[k] || d.Project != "" && seen[d.Project] {
			continue
		}
		if name, ok := b.ownerOff[k]; ok {
			return name, MissingDependency
		}
		if d.Project == "" {
			return "", UnknownDependency
		}
		dep, ok := b.in.Deps[d.Project]
		f, primary := dep.Primary()
		if !ok || dep.Project != d.Project || !slices.Contains(dep.Games, b.in.Game) || !primary || !dep.BadFile && !b.claimDep(d.Project, f.Name) {
			if name := b.in.Names[d.Project]; name != "" {
				return name, MissingDependency
			}
			return "", UnknownDependency
		}
		if dep.BadFile {
			return b.in.Names[d.Project], BadFile
		}
		seen[d.Project] = true
		if add != nil {
			add(dep)
		}
		if needs, why := b.lacks(dep, seen, add); why != "" {
			return needs, why
		}
	}
	return "", ""
}

// cascade turns off, until nothing changes, the jars that need one that will not run.
func (b *builder) cascade() {
	for changed := true; changed; {
		changed = false
		down, up := map[string]string{}, map[string]bool{}
		for _, it := range b.items {
			if it.Meta.ClientOnly {
				continue
			}
			for _, k := range b.keys(it) {
				if it.runs() {
					up[k] = true
				} else if _, seen := down[k]; it.down() && !seen {
					down[k] = b.label(it)
				}
			}
		}
		for _, it := range b.items {
			if !it.loads() {
				continue
			}
			for _, k := range wanted(it) {
				if name, ok := down[k]; ok && !up[k] {
					it.to, it.asIs = nil, false
					if it.Disabled {
						it.why, it.needs = MissingDependency, name
					} else {
						b.turnOff(it, name, MissingDependency)
					}
					changed = true
					break
				}
			}
		}
	}
}

// keys are what others may depend on a jar by.
func (b *builder) keys(it *item) []string {
	var keys []string
	if v := it.running(); v.ID != "" {
		keys = append(keys, "p:"+v.Project, "v:"+v.ID)
	}
	for _, id := range append([]string{it.Meta.ID}, it.Meta.Provides...) {
		if id != "" {
			keys = append(keys, "m:"+id)
		}
	}
	return keys
}

// wanted are the keys of what a jar requires.
func wanted(it *item) []string {
	var keys []string
	for _, d := range it.running().Deps {
		if d.Required {
			keys = append(keys, depKey(d))
		}
	}
	for _, id := range sortedKeys(it.Meta.Requires) {
		keys = append(keys, "m:"+id)
	}
	return keys
}

func depKey(d Dep) string {
	if d.Project != "" {
		return "p:" + d.Project
	}
	return "v:" + d.Version
}

func (b *builder) turnOff(it *item, needs string, why Reason) {
	it.off = true
	b.plan.Off = append(b.plan.Off, Off{File: it.File, Name: b.label(it), Needs: needs, Why: why})
}

func (b *builder) name(project, fallback string) string {
	if n := b.in.Names[project]; n != "" {
		return n
	}
	return fallback
}

func (b *builder) label(it *item) string { return b.name(it.from.Project, it.Label()) }

func (b *builder) finish() Plan {
	running := map[string]string{}
	for _, it := range b.items {
		if it.loads() {
			for _, k := range b.keys(it) {
				running[k] = b.label(it)
			}
		}
	}
	deps, seen := map[string]Version{}, map[string]bool{}
	var installs []Version
	for _, it := range b.items {
		if it.why != "" && !it.off {
			b.plan.Unchecked = append(b.plan.Unchecked, Unchecked{Jar: it.Jar, Why: it.why, Needs: it.needs})
		}
		if it.to == nil {
			continue
		}
		var f File
		if !it.asIs {
			f, _ = it.to.Primary()
		}
		u := Update{Jar: it.File, To: f, Project: it.to.Project, Name: b.label(it),
			FromNumber: it.from.Number, ToNumber: it.to.Number, Version: it.to.ID,
			Reenable: it.byChange, Disabled: it.owner(), Older: older(*it.to, it.from)}
		if it.loads() {
			installs = append(installs, *it.to)
			b.lacks(*it.to, seen, func(v Version) { deps[v.Project] = v })
			b.lacks(*it.to, map[string]bool{}, func(v Version) { u.Needs = append(u.Needs, v.Project) })
		}
		b.plan.Updates = append(b.plan.Updates, u)
	}
	news := slices.SortedFunc(maps.Values(deps), func(x, y Version) int {
		fx, _ := x.Primary()
		fy, _ := y.Primary()
		return strings.Compare(fx.Name, fy.Name)
	})
	for _, v := range news {
		f, _ := v.Primary()
		b.plan.Updates = append(b.plan.Updates, Update{To: f, Project: v.Project, Name: b.name(v.Project, v.Project),
			ToNumber: v.Number, Version: v.ID, Dependency: true})
	}
	for _, v := range append(installs, news...) {
		for _, d := range v.Deps {
			if name, ok := running[depKey(d)]; ok && d.Incompatible {
				b.plan.Conflicts = append(b.plan.Conflicts, name)
			}
		}
	}
	slices.Sort(b.plan.Conflicts)
	b.plan.Conflicts = slices.Compact(b.plan.Conflicts)
	slices.SortFunc(b.plan.Off, func(x, y Off) int { return strings.Compare(x.File, y.File) })
	return b.plan
}
