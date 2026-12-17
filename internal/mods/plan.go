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
}

// Update is a jar replaced by a new version, or a new dependency.
type Update struct {
	Jar                                          string // File it replaces; empty for a new dependency
	To                                           File
	Project, Name, FromNumber, ToNumber, Version string
	Dependency, Reenable, Disabled               bool
}

// Off is a jar a change disables; Needs is empty when it has no version for the game.
type Off struct{ File, Name, Needs string }

// Plan is what a change does to each jar.
type Plan struct {
	Updates   []Update
	Off       []Off
	Unchecked []Jar
	Conflicts []string // names of installed projects that a new version says it breaks
}

// Empty reports whether the plan changes no jar.
func (p Plan) Empty() bool { return len(p.Updates) == 0 && len(p.Off) == 0 }

// item is a jar and what the plan does with it.
type item struct {
	Jar
	from           Version  // installed; zero if not on Modrinth
	to             *Version // the new version, if any
	byChange       bool
	off, unchecked bool
}

// runs reports whether the jar is active after the change.
func (it *item) runs() bool { return !it.off && (!it.Disabled || it.byChange && it.to != nil) }

// down reports whether the jar will not run because of a change of the game.
func (it *item) down() bool { return it.off || it.byChange && it.to == nil }

func (it *item) running() Version {
	if it.to != nil {
		return *it.to
	}
	return it.from
}

type builder struct {
	in                 Input
	items              []*item
	plan               Plan
	taken              map[string]bool // files in the folder and the ones the plan writes
	projects, versions map[string]bool // installed
}

// Build plans what a change to in.Game does to each jar, without touching any.
func Build(in Input) Plan {
	b := builder{in: in, taken: map[string]bool{}, projects: map[string]bool{}, versions: map[string]bool{}}
	jars := slices.SortedFunc(slices.Values(in.Jars), func(x, y Jar) int { return strings.Compare(x.File, y.File) })
	for _, j := range jars {
		it := &item{Jar: j, byChange: j.Disabled && slices.Contains(in.ByChange, j.Base())}
		if v, ok := in.Installed[j.SHA512]; ok && j.SHA512 != "" {
			it.from = v
			b.projects[v.Project], b.versions[v.ID] = true, true
		}
		b.taken[j.File] = true
		b.items = append(b.items, it)
	}
	for _, it := range b.items {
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
		it.unchecked = !it.Disabled
		return
	}
	works := slices.Contains(it.from.Games, b.in.Game)
	next, ok := b.in.Latest[it.SHA512]
	switch {
	case ok && b.newer(it, next, works):
		if b.claim(it, next) {
			it.to = &next
		} else {
			it.unchecked = true
		}
	case !b.in.Same && !works && !it.Disabled:
		b.turnOff(it, "")
	}
}

// newer reports whether next may replace the installed version: of the same project,
// for the game and, unless the jar must move to another game, published later.
func (b *builder) newer(it *item, next Version, works bool) bool {
	if next.Project != it.from.Project || next.ID == it.from.ID || !slices.Contains(next.Games, b.in.Game) {
		return false
	}
	if works || b.in.Same && !it.byChange {
		return !it.from.Published.IsZero() && next.Published.After(it.from.Published)
	}
	return true
}

// claim takes the file that v puts in the folder for it; false if another jar has it.
func (b *builder) claim(it *item, v Version) bool {
	f, ok := v.Primary()
	name := f.Name
	if it.Disabled && !it.byChange {
		name += ".disabled"
	}
	if !ok || name != it.File && b.taken[name] {
		return false
	}
	b.taken[name] = true
	return true
}

// block drops an update whose required dependencies cannot be had: the jar stays
// unchecked if it still runs on the game, or else is turned off.
func (b *builder) block(it *item) {
	if it.to == nil || !it.runs() {
		return
	}
	missing := b.lacks(*it.to, func(Version) bool { return true })
	if missing == "" {
		return
	}
	it.to = nil
	switch {
	case it.Disabled:
	case b.in.Same || slices.Contains(it.from.Games, b.in.Game):
		it.unchecked = true
	default:
		b.turnOff(it, missing)
	}
}

// lacks walks the required dependencies of v that are not installed, calling add for
// each one found in Deps (false: seen before), and names the first that cannot be had.
func (b *builder) lacks(v Version, add func(Version) bool) string {
	for _, d := range v.Deps {
		switch {
		case !d.Required || b.projects[d.Project] || d.Project == "" && b.versions[d.Version]:
			continue
		case d.Project == "":
			return d.Version
		}
		dep, ok := b.in.Deps[d.Project]
		f, primary := dep.Primary()
		if !ok || dep.Project != d.Project || !slices.Contains(dep.Games, b.in.Game) || !primary || b.taken[f.Name] {
			return b.name(d.Project, d.Project)
		}
		if !add(dep) {
			continue
		}
		if missing := b.lacks(dep, add); missing != "" {
			return missing
		}
	}
	return ""
}

// cascade turns off, until nothing changes, the jars that need one that will not run.
func (b *builder) cascade() {
	for changed := true; changed; {
		changed = false
		down, up := map[string]string{}, map[string]bool{}
		for _, it := range b.items {
			for _, k := range b.keys(it) {
				if it.runs() {
					up[k] = true
				} else if _, seen := down[k]; it.down() && !seen {
					down[k] = b.label(it)
				}
			}
		}
		for _, it := range b.items {
			if !it.runs() {
				continue
			}
			for _, k := range wanted(it) {
				if name, ok := down[k]; ok && !up[k] {
					it.to = nil
					if !it.Disabled {
						b.turnOff(it, name)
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
	for _, id := range it.Meta.Depends {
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

func (b *builder) turnOff(it *item, needs string) {
	it.off = true
	b.plan.Off = append(b.plan.Off, Off{File: it.File, Name: b.label(it), Needs: needs})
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
		if it.runs() {
			for _, k := range b.keys(it) {
				running[k] = b.label(it)
			}
		}
	}
	deps := map[string]Version{}
	var installs []Version
	for _, it := range b.items {
		if it.unchecked && !it.off {
			b.plan.Unchecked = append(b.plan.Unchecked, it.Jar)
		}
		if it.to == nil {
			continue
		}
		f, _ := it.to.Primary()
		b.plan.Updates = append(b.plan.Updates, Update{Jar: it.File, To: f, Project: it.to.Project, Name: b.label(it),
			FromNumber: it.from.Number, ToNumber: it.to.Number, Version: it.to.ID,
			Reenable: it.byChange, Disabled: it.Disabled && !it.byChange})
		if it.runs() {
			installs = append(installs, *it.to)
			b.lacks(*it.to, func(v Version) bool {
				_, seen := deps[v.Project]
				deps[v.Project] = v
				return !seen
			})
		}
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
	return b.plan
}
