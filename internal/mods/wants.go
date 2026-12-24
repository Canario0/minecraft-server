// SPDX-License-Identifier: GPL-3.0-only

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
	ActionAdd     Action = "add"
)

// Want is a change that the owner asks for. It follows Project, if it has one, to the
// jars that have it now; otherwise it is only for the jar with File and SHA512. A removal
// is only for that jar whenever File is given, and for every copy of Project if not. The
// others, if that jar has gone or changed its name, are for the copies that are as File
// says: active, or disabled if it has .disabled.
type Want struct {
	Action                Action
	Project, File, SHA512 string
	Version               string // the version of Project chosen to add or update to; for an update, empty is the newest

	Reason Reason // in Plan.Stale, why it cannot be done
	Needs  string // the mod that Reason is about, if it is another
}

// On is a jar that the plan enables; if an Update has it too, with a new version.
type On struct {
	File, Name string
	NeededBy   string // the mod that needs it; empty if the owner asked for it
}

// wanting plans the changes that the owner asks for.
type wanting struct {
	in     Input
	pieces []*piece // by file name, and then the new dependencies
	taken  map[string]bool
	plan   Plan
	chosen map[string]Version // by project, the versions that the owner adds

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
	wants := newWanting(in).marks()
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
	w := &wanting{in: in, taken: map[string]bool{}, chosen: map[string]Version{}}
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
	if p.to != nil && project == "" { // a jar the owner sent
		return cmp.Or(p.now.Name, fileTo(p))
	}
	if p.fresh() {
		return cmp.Or(w.in.Names[project], project)
	}
	return cmp.Or(w.in.Names[project], p.Label())
}

// marks are, for each mod, the last enable, disable, remove or add asked and the last
// update, unless it is removed or a later add of an installed mod replaces it; always in
// the same order: those that take jars away go first, as the rest must do without them.
func (w *wanting) marks() []*Want {
	states, updates, at, installed := map[string]*Want{}, map[string]*Want{}, map[*Want]int{}, map[string]bool{}
	for i, want := range w.in.Wants {
		want.Reason, want.Needs = "", ""
		at[&want] = i
		project, file := want.Project, baseOf(want.File)+"/"+want.SHA512
		jars := w.jarsOf(&want)
		if len(jars) > 0 {
			project = jars[0].from.Project
		}
		mod := "p:" + project
		switch {
		case want.Action == ActionAdd && want.Project == "":
			mod = "f:" + want.SHA512
		case want.Action == ActionAdd:
			mod = "p:" + want.Project
		case project == "":
			mod = "f:" + file
		}
		installed[mod] = installed[mod] || len(jars) > 0
		if want.Action == ActionUpdate {
			updates[mod] = &want
		} else {
			states[mod] = &want
		}
	}
	for mod, add := range states { // both change the version of the mod: the later one wins
		if u := updates[mod]; u != nil && add.Action == ActionAdd && installed[mod] {
			if at[u] < at[add] {
				delete(updates, mod)
			} else {
				delete(states, mod)
			}
		}
	}
	var out []*Want
	for _, mod := range sortedKeys(states) {
		out = append(out, states[mod])
	}
	for _, mod := range sortedKeys(updates) {
		if states[mod] == nil || states[mod].Action != ActionRemove {
			out = append(out, updates[mod])
		}
	}
	order := []Action{ActionRemove, ActionDisable, ActionEnable, ActionAdd, ActionUpdate}
	slices.SortStableFunc(out, func(x, y *Want) int { return slices.Index(order, x.Action) - slices.Index(order, y.Action) })
	return out
}

func baseOf(file string) string { return strings.TrimSuffix(file, ".disabled") }

// jarsOf are the copies of the project of want, or the one jar that it was marked on.
func (w *wanting) jarsOf(want *Want) []*piece {
	var copies []*piece
	for _, p := range w.pieces {
		if want.Project != "" && p.from.Project == want.Project {
			copies = append(copies, p)
		}
	}
	if p := marked(w.pieces, want); p != nil && len(copies) == 0 {
		return []*piece{p}
	}
	return copies
}

// marked is the jar that want was marked on, or nil: the one with its name, or else the
// same one with .disabled if it had not, or without it if it had.
func marked(jars []*piece, want *Want) (other *piece) {
	for _, p := range jars {
		switch {
		case p.SHA512 != want.SHA512:
		case p.File == want.File:
			return p
		case p.Base() == baseOf(want.File):
			other = p
		}
	}
	return other
}

func newest(jars []*piece) *piece {
	return slices.MaxFunc(jars, func(x, y *piece) int { return x.from.Published.Compare(y.from.Published) })
}

// apply does wants, and says which first cannot be done.
func (w *wanting) apply(wants []*Want) (*Want, problem) {
	for _, want := range wants {
		if v, bad := w.pick(want); want.Action == ActionAdd && want.Project != "" && bad == (problem{}) {
			w.chosen[want.Project] = v
		}
	}
	for _, want := range wants {
		if bad := w.do(want); bad != (problem{}) {
			return want, bad
		}
	}
	return w.chain()
}

func (w *wanting) do(want *Want) problem {
	if want.Action == ActionAdd {
		return w.adding(want)
	}
	jars := w.jarsOf(want)
	mark := marked(jars, want)
	wasOff := strings.HasSuffix(want.File, ".disabled")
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
			if mark == nil {
				w.done(want)
				return problem{}
			}
			jars = []*piece{mark}
		}
		for _, p := range jars {
			p.on, p.kept, p.down, p.removed, p.cause = false, true, p.was(), true, want
		}
	case ActionDisable:
		if wasOff && len(disabled) > 0 && (mark == nil || mark.Disabled) { // that is how it is to be
			active = nil
			if mark != nil {
				jars = []*piece{mark}
			}
		}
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
			p := mark
			if i := slices.IndexFunc(disabled, func(o *piece) bool { return o.on }); i >= 0 {
				p = disabled[i] // another change has turned it on
			} else if p == nil {
				p = newest(disabled)
			}
			return w.enable(p, "", want)
		}
		for _, p := range active {
			p.asked = want
		}
		w.done(want)
	case ActionUpdate:
		switch {
		case mark != nil && (mark.File == want.File || !mark.Disabled):
			return w.update(mark, want)
		case len(active) == 0 || wasOff && len(disabled) > 0:
			return w.update(newest(disabled), want)
		}
		return w.update(newest(active), want)
	default:
		return problem{why: UnknownAction}
	}
	return problem{}
}

// adding is done or off if the mod is here, a new version of the copy that runs, or a new jar.
func (w *wanting) adding(want *Want) problem {
	up, upload := w.in.Uploads[want.SHA512]
	if want.Project == "" && (!upload || want.SHA512 == "") {
		return problem{why: Gone}
	}
	var copies, active []*piece
	for _, p := range w.pieces {
		if !p.removed && (want.Project != "" && p.running().Project == want.Project || want.Project == "" && w.sameJar(p, up)) {
			copies = append(copies, p)
			if p.on {
				active = append(active, p)
			}
		}
	}
	has := func(p *piece) bool {
		return want.Project != "" && p.running().ID == want.Version || want.Project == "" && p.SHA512 == want.SHA512
	}
	switch {
	case len(copies) == 0:
		return w.addNew(want, up)
	case len(active) == 0:
		return problem{why: AlreadyOff}
	case slices.ContainsFunc(active, func(p *piece) bool { return p.fresh() && !has(p) }):
		if _, bad := w.pick(want); want.Project != "" && bad != (problem{}) {
			return bad
		}
		return problem{why: Changed} // another change brought another version of it
	case slices.ContainsFunc(active, func(p *piece) bool { return p.fresh() }):
		p := active[slices.IndexFunc(active, (*piece).fresh)]
		p.added, p.asked = true, want
		return problem{}
	case slices.ContainsFunc(active, has):
		for _, p := range active { // as with an enable, what turns it off cannot be done with it
			p.asked = want
		}
		w.done(want)
		return problem{}
	case want.Project != "":
		return w.update(newest(active), want)
	}
	return w.replace(newest(active), want, up)
}

// sameJar reports whether p is up or another version of it, by its id or plugin name.
func (w *wanting) sameJar(p *piece, up Jar) bool {
	return p.SHA512 == up.SHA512 || up.Meta.ID != "" && (p.Meta.ID == up.Meta.ID || p.now.ID == up.Meta.ID) ||
		w.in.Plugins && up.Meta.Name != "" && (p.Meta.Name == up.Meta.Name || p.now.Name == up.Meta.Name)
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
