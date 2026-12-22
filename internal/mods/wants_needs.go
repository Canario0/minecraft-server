// SPDX-License-Identifier: GPL-3.0-only

package mods

import (
	"cmp"
	"maps"
	"slices"
)

// enable turns p on as it is if it runs on the game, or else with the newest version
// that does, and with what it needs.
func (w *wanting) enable(p *piece, by string, want *Want) problem {
	p.neededBy, p.asked = by, want
	if p.on {
		return problem{}
	}
	if p.from.ID == "" || slices.Contains(p.from.Games, w.in.Game) {
		if !w.claim(p, p.Base()) {
			return problem{why: NameTaken}
		}
	} else {
		next, ok := w.in.Latest[p.SHA512]
		f, _ := next.Primary()
		switch {
		case !ok || !replaces(next, p.from, w.in.Game):
			return problem{why: NoVersion}
		case lower(next, p.from):
			return problem{why: OlderVersion}
		case next.BadFile:
			return problem{why: BadFile}
		case !w.claim(p, f.Name):
			return problem{why: NameTaken}
		}
		w.become(p, next)
	}
	p.on = true
	return w.settle(p, true)
}

// lower reports whether next is older than from: by number, or by date if the numbers
// cannot be compared.
func lower(next, from Version) bool {
	_, ok := numberOf(next)
	_, ok2 := numberOf(from)
	if ok && ok2 {
		return older(next, from)
	}
	return next.Published.Before(from.Published)
}

// update gives p its newest version or the chosen one, maybe older, and what it needs if on.
func (w *wanting) update(p *piece, want *Want) problem {
	p.asked = want
	next, ok := w.in.Latest[p.SHA512]
	chosen := want.Version != ""
	if chosen {
		next, ok = w.in.Picked[want.Version]
	}
	f, _ := next.Primary()
	names := []string{f.Name}
	if !p.on { // it is downloaded with the first name
		names = append(names, f.Name+".disabled")
	}
	switch {
	case p.from.ID == "":
		return problem{why: NotOnModrinth}
	case p.to != nil && p.to.Project != p.from.Project: // a jar sent by the owner takes its place
		return problem{why: Changed}
	case chosen && ok && (next.Project != p.from.Project || p.to != nil && next.ID != p.to.ID): // or another change brings another
		return problem{why: Changed}
	case ok && next.ID == p.from.ID:
		w.done(want)
		return problem{}
	case !ok || !replaces(next, p.from, w.in.Game):
		return problem{why: NoVersion}
	case !chosen && older(next, p.from):
		return problem{why: OlderVersion}
	case p.to != nil: // another change has brought it
		return problem{}
	case !chosen && !next.Published.After(p.from.Published):
		w.done(want)
		return problem{}
	case next.BadFile:
		return problem{why: BadFile}
	case !w.claim(p, names...):
		return problem{why: NameTaken}
	}
	w.become(p, next)
	p.settled = false
	return w.settle(p, false)
}

// addNew brings the chosen version or the jar sent, and enables even disabled dependencies.
func (w *wanting) addNew(want *Want, up Jar) problem {
	p := &piece{on: true, added: true, asked: want}
	if want.Project == "" {
		w.upload(p, up)
	} else {
		v, bad := w.pick(want)
		if bad != (problem{}) {
			return bad
		}
		w.become(p, v)
	}
	name := fileTo(p)
	if w.taken[name] {
		return problem{why: NameTaken}
	}
	if i := slices.IndexFunc(w.pieces, func(q *piece) bool { return q.on && p.now.ID != "" && q.now.ID == p.now.ID }); i >= 0 {
		return problem{Changed, w.label(w.pieces[i])} // two jars of one id do not start
	}
	w.taken[name] = true
	w.pieces = append(w.pieces, p)
	return w.settle(p, true)
}

// pick is the version that want adds, or why it cannot be added.
func (w *wanting) pick(want *Want) (Version, problem) {
	v, ok := w.in.Picked[want.Version]
	_, primary := v.Primary()
	switch {
	case ok && v.Project != want.Project:
		return v, problem{why: Changed}
	case !ok || !primary || !slices.Contains(v.Games, w.in.Game):
		return v, problem{why: NoVersion}
	case v.BadFile:
		return v, problem{why: BadFile}
	}
	return v, problem{}
}

// replace puts the jar sent up in the place of p, another version of it.
func (w *wanting) replace(p *piece, want *Want, up Jar) problem {
	if p.asked != nil {
		return problem{why: Changed} // another change of the owner is for this jar
	}
	p.asked, p.added = want, true
	if !w.claim(p, up.File) {
		return problem{why: NameTaken}
	}
	w.upload(p, up)
	p.settled = false
	return w.settle(p, false)
}

// upload gives p the jar sent up, which says what it is.
func (w *wanting) upload(p *piece, up Jar) {
	p.to = &Version{Files: []File{{Name: up.File, SHA512: up.SHA512, Size: up.Size, Primary: true}}}
	p.now, p.read = up.Meta, true
}

// raise updates y because another needs a newer one; false if there is none to be had.
func (w *wanting) raise(y *piece, wake bool) (problem, bool) {
	next := w.in.Latest[y.SHA512]
	f, _ := next.Primary()
	if y.to != nil || !replaces(next, y.from, w.in.Game) || older(next, y.from) || !next.Published.After(y.from.Published) ||
		next.BadFile || !w.claim(y, f.Name) {
		return problem{}, false
	}
	w.become(y, next)
	y.settled = false
	return w.settle(y, wake), true
}

// settle looks for what p needs. What is disabled is turned on only if wake: the owner
// enables p, or what needs it.
func (w *wanting) settle(p *piece, wake bool) problem {
	if p.settled || !p.loads() {
		return problem{}
	}
	p.settled = true
	for _, d := range p.running().Deps {
		if d.Required {
			if bad := w.need(p, d, wake); bad != (problem{}) {
				return bad
			}
		}
	}
	if !p.read {
		return problem{}
	}
	for _, id := range sortedKeys(p.now.Requires) {
		if bad := w.needID(p, id, wake); bad != (problem{}) {
			return bad
		}
	}
	return problem{}
}

// need has what d, a dependency of p on Modrinth, asks for: a jar that is on, one that is
// disabled or a new one.
func (w *wanting) need(p *piece, d Dep, wake bool) problem {
	have, _ := provided(w.metas())
	var awake, asleep []*piece
	stands := false // another jar provides it
	for _, y := range w.pieces {
		switch {
		case !y.is(d):
		case y.on:
			awake = append(awake, y)
		default:
			asleep = append(asleep, y)
			stands = stands || !y.now.loads() || have[y.now.ID]
		}
	}
	if len(awake) == 0 {
		if stands {
			return problem{}
		}
		if len(asleep) == 0 {
			return w.bring(p, d, wake)
		}
		y := best(asleep, "")
		if !wake || y.kept || w.enable(y, w.label(p), nil) != (problem{}) {
			return problem{MissingDependency, w.label(y)}
		}
		awake = []*piece{y}
	}
	if d.Version == "" || slices.ContainsFunc(awake, func(y *piece) bool { return y.running().ID == d.Version }) {
		return problem{}
	}
	for _, y := range awake {
		if w.in.Latest[y.SHA512].ID != d.Version {
			continue // only the newest is surely newer than the installed one
		}
		bad, raised := w.raise(y, wake)
		if !raised {
			w.plan.Broken = append(w.plan.Broken, Conflict{Name: w.label(p), With: w.label(y)})
		}
		return bad
	}
	return problem{}
}

// bring adds d, which p needs and is not installed. A jar that stays as it is has been on
// without it, so it is only said that it lacks it.
func (w *wanting) bring(p *piece, d Dep, wake bool) problem {
	if p.to != nil {
		return w.add(d, wake)
	}
	saved, taken, plan := make([]piece, len(w.pieces)), maps.Clone(w.taken), w.plan
	for i, o := range w.pieces {
		saved[i] = *o
	}
	if w.add(d, wake) == (problem{}) {
		return problem{}
	}
	for i := range saved { // nothing stays of what it brought
		*w.pieces[i] = saved[i]
	}
	w.pieces, w.taken, w.plan = w.pieces[:len(saved)], taken, plan
	// The jar may name it by its id too, and nothing tells that both are the same.
	p.without = append(p.without, cmp.Or(w.in.Names[d.Project], d.Project, d.Version))
	return problem{}
}

// add brings the new dependency d, with what it needs, if no other jar has it.
func (w *wanting) add(d Dep, wake bool) problem {
	next, ok := w.in.Deps[d.Project]
	if v, mine := w.chosen[d.Project]; mine {
		next, ok = v, true
	}
	f, primary := next.Primary()
	name := w.in.Names[d.Project]
	switch {
	case d.Project != "" && ok && next.BadFile:
		return problem{BadFile, name}
	case !ok || next.Project != d.Project || !primary || !slices.Contains(next.Games, w.in.Game) || w.taken[f.Name]:
		if name == "" {
			return problem{why: UnknownDependency}
		}
		return problem{MissingDependency, name}
	}
	p := &piece{on: true}
	w.become(p, next)
	if have, _ := provided(w.metas()); have[p.now.ID] {
		return problem{}
	}
	w.taken[f.Name] = true
	w.pieces = append(w.pieces, p)
	return w.settle(p, wake)
}

// needID has what p says that it needs by id: a disabled jar, or a newer version of one
// that is on. What cannot be had is said at the end.
func (w *wanting) needID(p *piece, id string, wake bool) problem {
	have, _ := provided(w.metas())
	if y := w.asleep(id); !have[id] && y != nil {
		if !wake || y.kept || w.enable(y, w.label(p), nil) != (problem{}) {
			return problem{MissingDependency, w.label(y)}
		}
	}
	rng := p.now.Requires[id]
	if in, sure := w.meets(id, rng); in || !sure {
		return problem{}
	}
	holders := w.holders(id)
	slices.SortStableFunc(holders, func(x, y holder) int { // first the mod itself, and then those that have it inside
		return cmp.Compare(rank(y.piece, id), rank(x.piece, id))
	})
	for _, h := range holders {
		if !w.helps(h.piece, id, rng) {
			continue
		}
		if bad, raised := w.raise(h.piece, wake); raised {
			return bad
		}
	}
	return problem{}
}

// helps reports whether the newest version of y may have id in rng: by its file, or by its
// number on Modrinth if it is not here yet.
func (w *wanting) helps(y *piece, id, rng string) bool {
	next := w.in.Latest[y.SHA512]
	f, _ := next.Primary()
	if m, read := w.in.Downloaded[f.SHA512]; read && f.SHA512 != "" {
		for has, version := range m.provides() {
			if in, sure := Satisfies(version, rng); has == id && (in || !sure) {
				return true
			}
		}
		return m.vague()
	}
	if _, ok := numberOf(next); !ok || y.now.ID != id {
		return true
	}
	in, sure := Satisfies(next.Number, rng)
	return in || !sure
}

// asleep is the disabled jar that is best to have id, or nil.
func (w *wanting) asleep(id string) *piece {
	var jars []*piece
	for _, p := range w.pieces {
		if !p.on && p.now.loads() && p.has(id) {
			jars = append(jars, p)
		}
	}
	if jars == nil {
		return nil
	}
	return best(jars, id)
}

// best is the first of jars that the owner does not want off, then of those called id, and
// then the newest.
func best(jars []*piece, id string) *piece {
	return slices.MaxFunc(jars, func(x, y *piece) int {
		return cmp.Or(cmp.Compare(rank(x, id), rank(y, id)), x.from.Published.Compare(y.from.Published))
	})
}

func rank(p *piece, id string) (n int) {
	if !p.kept {
		n += 2
	}
	if p.now.ID == id {
		n++
	}
	return n
}

// metas are what the jars that the server will use say.
func (w *wanting) metas() []Meta {
	var out []Meta
	for _, p := range w.pieces {
		if p.loads() {
			out = append(out, p.now)
		}
	}
	return out
}

// holder is a jar that the server will use and the version of what it provides.
type holder struct {
	piece   *piece
	version string
}

func (w *wanting) holders(id string) (out []holder) {
	for _, p := range w.pieces {
		if !p.loads() {
			continue
		}
		for has, version := range p.now.provides() {
			if has == id {
				out = append(out, holder{p, version})
			}
		}
	}
	return out
}

// meets reports whether one of those that have id is in rng, as one is enough; known is
// false if nobody has it or it cannot be told.
func (w *wanting) meets(id, rng string) (ok, known bool) {
	holders := w.holders(id)
	known = len(holders) > 0
	for _, h := range holders {
		in, sure := Satisfies(h.version, rng)
		if in && sure {
			return true, true
		}
		known = known && sure
	}
	return false, known
}

// chain turns off, until nothing changes, the jars that need one that goes, if nothing
// else is known to have it: one left on without what it needs stops the whole server. It
// says which change cannot be done because of that.
func (w *wanting) chain() (*Want, problem) {
	for changed := true; changed; {
		changed = false
		have, _ := provided(w.metas())
		for _, p := range w.pieces {
			d := w.loss(p, have)
			switch {
			case d == nil:
				continue
			case p.asked != nil:
				return p.asked, problem{MissingDependency, w.label(d)}
			case p.was() && !w.claim(p, p.File+".disabled"):
				return d.cause, problem{NameTaken, w.label(p)}
			}
			p.on, p.down, p.cause, p.needs = false, true, d.cause, w.label(d)
			changed = true
		}
	}
	return nil, problem{}
}

// loss is a jar that goes and that p needs, or nil.
func (w *wanting) loss(p *piece, have map[string]bool) *piece {
	if !p.loads() {
		return nil
	}
	for _, d := range w.pieces {
		if !d.down || !d.Meta.loads() {
			continue
		}
		for id := range p.now.Requires {
			if !have[id] && d.has(id) {
				return d
			}
		}
		for _, dep := range p.running().Deps {
			if dep.Required && d.is(dep) && !have[d.now.ID] &&
				!slices.ContainsFunc(w.pieces, func(o *piece) bool { return o.on && o.is(dep) }) {
				return d
			}
		}
	}
	return nil
}
