package mods

import (
	"cmp"
	"slices"
	"strings"
)

// Action is what the owner wants done with a mod.
type Action string

const (
	ActionEnable  Action = "enable"
	ActionDisable Action = "disable"
	ActionRemove  Action = "remove"
	ActionUpdate  Action = "update"
)

// Want is a change that the owner asks for. It follows Project, if it has one, to the
// jars that have it now; otherwise it is only for the jar with File and SHA512. A removal
// is only for that jar whenever File is given, and for every copy of Project if not.
type Want struct {
	Action                Action
	Project, File, SHA512 string

	Reason Reason // in Plan.Stale, why it cannot be done
	Needs  string // the mod that Reason is about, if it is another
}

// On is a jar that the plan enables; if an Update has it too, with a new version.
type On struct {
	File, Name string
	NeededBy   string   // the mod that needs it; empty if the owner asked for it
	Needs      []string // projects of the new dependencies it needs, all the way down
}

// wanting plans the changes that the owner asks for.
type wanting struct {
	in     Input
	pieces []*piece // by file name, and then the new dependencies
	taken  map[string]bool
	plan   Plan

	doubted bool // a jar that could not be read may have the version that another needs
}

// problem is why a change cannot be done with the others; the zero one is none.
type problem struct {
	why   Reason
	needs string
}

// buildWants plans in.Wants. When one cannot be done it starts again without it, so that
// nothing is left of what it brought.
func buildWants(in Input) Plan {
	wants := newWanting(in).last()
	var stale []Want
	for {
		w := newWanting(in)
		bad, why := w.apply(wants)
		if bad == nil {
			w.plan.Stale = stale
			return w.finish()
		}
		wants = slices.DeleteFunc(wants, func(o *Want) bool { return o == bad })
		s := *bad
		s.Reason, s.Needs = why.why, why.needs
		stale = append(stale, s)
	}
}

func newWanting(in Input) *wanting {
	w := &wanting{in: in, taken: map[string]bool{}}
	for _, j := range in.Jars {
		p := &piece{Jar: j, now: j.Meta, read: true, on: !j.Disabled}
		if j.SHA512 != "" {
			p.from = in.Installed[j.SHA512]
		}
		w.taken[j.File] = true
		w.pieces = append(w.pieces, p)
	}
	slices.SortFunc(w.pieces, func(x, y *piece) int { return strings.Compare(x.File, y.File) })
	return w
}

func (w *wanting) label(p *piece) string {
	project := p.running().Project
	if p.fresh() {
		return cmp.Or(w.in.Names[project], project)
	}
	return cmp.Or(w.in.Names[project], p.Label())
}

// last is the last change asked for each mod, always in the same order: those that take
// jars away go first, as the rest must do without them.
func (w *wanting) last() []*Want {
	byMod := map[string]*Want{}
	for _, want := range w.in.Wants {
		want.Reason, want.Needs = "", ""
		project, file := want.Project, baseOf(want.File)+"/"+want.SHA512
		if jars := w.jarsOf(&want); len(jars) > 0 {
			project = jars[0].from.Project
		}
		mod := "p:" + project
		if project == "" {
			mod = "f:" + file
		}
		byMod[mod] = &want
	}
	var out []*Want
	for _, mod := range sortedKeys(byMod) {
		out = append(out, byMod[mod])
	}
	order := []Action{ActionRemove, ActionDisable, ActionEnable, ActionUpdate}
	slices.SortStableFunc(out, func(x, y *Want) int { return slices.Index(order, x.Action) - slices.Index(order, y.Action) })
	return out
}

func baseOf(file string) string { return strings.TrimSuffix(file, ".disabled") }

// jarsOf are the copies of the project of want, or the one jar that it is for.
func (w *wanting) jarsOf(want *Want) []*piece {
	var copies, same []*piece
	for _, p := range w.pieces {
		if want.Project != "" && p.from.Project == want.Project {
			copies = append(copies, p)
		}
		if p.isOf(want) {
			same = append(same, p)
		}
	}
	if len(copies) > 0 || len(same) == 0 {
		return copies
	}
	return []*piece{pointed(same, want)}
}

// pointed is the jar that want was asked for, or else the newest.
func pointed(jars []*piece, want *Want) *piece {
	if i := slices.IndexFunc(jars, func(p *piece) bool { return p.File == want.File && p.SHA512 == want.SHA512 }); i >= 0 {
		return jars[i]
	}
	return newest(jars)
}

func newest(jars []*piece) *piece {
	return slices.MaxFunc(jars, func(x, y *piece) int { return x.from.Published.Compare(y.from.Published) })
}

// apply does wants, and says which first cannot be done.
func (w *wanting) apply(wants []*Want) (*Want, problem) {
	for _, want := range wants {
		if bad := w.do(want); bad != (problem{}) {
			return want, bad
		}
	}
	return w.chain()
}

func (w *wanting) do(want *Want) problem {
	jars := w.jarsOf(want)
	var active, disabled []*piece
	for _, p := range jars {
		if p.Disabled {
			disabled = append(disabled, p)
		} else {
			active = append(active, p)
		}
	}
	switch {
	case len(jars) > 0:
	case w.changed(want):
		return problem{why: Changed}
	case want.Action == ActionRemove:
		w.done(want)
		return problem{}
	default:
		return problem{why: Gone}
	}
	switch want.Action {
	case ActionRemove:
		if want.File != "" { // only that copy, and never another in its place
			i := slices.IndexFunc(jars, func(p *piece) bool { return p.isOf(want) })
			if i < 0 {
				w.done(want)
				return problem{}
			}
			jars = jars[i : i+1]
		}
		for _, p := range jars {
			p.on, p.kept, p.down, p.removed, p.cause = false, true, p.was(), true, want
		}
	case ActionDisable:
		if len(active) == 0 {
			w.done(want)
		}
		for _, p := range active {
			if !w.claim(p, p.File+".disabled") {
				return problem{why: NameTaken}
			}
			p.on, p.down, p.cause = false, true, want
		}
		for _, p := range jars {
			p.kept = true
		}
	case ActionEnable:
		if len(active) == 0 {
			p := pointed(disabled, want)
			if i := slices.IndexFunc(disabled, func(o *piece) bool { return o.on }); i >= 0 {
				p = disabled[i] // another change has turned it on
			}
			return w.enable(p, "", want)
		}
		for _, p := range active {
			p.asked = want
		}
		w.done(want)
	case ActionUpdate:
		if i := slices.IndexFunc(disabled, func(o *piece) bool { return o.on }); i >= 0 {
			active = append(active, disabled[i])
		}
		if len(active) == 0 {
			active = disabled
		}
		return w.update(pointed(active, want), want)
	default:
		return problem{why: UnknownAction}
	}
	return problem{}
}

func (w *wanting) done(want *Want) { w.plan.Done = append(w.plan.Done, *want) }

// changed reports whether the jar of want may be there with another name or content.
func (w *wanting) changed(want *Want) bool {
	return slices.ContainsFunc(w.pieces, func(p *piece) bool {
		return want.File != "" && p.Base() == baseOf(want.File) || want.SHA512 != "" && p.SHA512 == want.SHA512
	})
}

// claim takes the file names for p; false if there is another jar with one of them.
func (w *wanting) claim(p *piece, names ...string) bool {
	for _, name := range names {
		if name != p.File && w.taken[name] {
			return false
		}
	}
	for _, name := range names {
		w.taken[name] = true
	}
	return true
}
