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
// jar that has it now; otherwise it is only for the jar with File and SHA512.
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

// piece is a jar of the folder, or a new dependency, and what the changes do with it.
type piece struct {
	Jar
	from Version  // installed; zero if not on Modrinth
	to   *Version // the version it will have, if it changes
	now  Meta     // what the version it will have says
	read bool     // now is read from its file, and not guessed from the installed one

	on       bool // active after the changes
	removed  bool
	kept     bool   // the owner wants it off
	down     bool   // it was on, or was to be, and no longer
	asked    *Want  // the change that wants it on, or updated
	cause    *Want  // the change that takes it down
	needs    string // the mod whose going takes it down
	neededBy string
	settled  bool // what it needs has been looked for
}

func (p *piece) fresh() bool { return p.File == "" }

func (p *piece) was() bool { return !p.fresh() && !p.Disabled }

// loads reports whether the server uses the jar after the changes.
func (p *piece) loads() bool { return p.on && !p.now.ClientOnly }

func (p *piece) touched() bool { return p.on != p.was() || p.to != nil || p.removed }

func (p *piece) running() Version {
	if p.to != nil {
		return *p.to
	}
	return p.from
}

// is reports whether p is of the project of d, or its version if d names no project.
func (p *piece) is(d Dep) bool {
	if d.Project != "" {
		return p.running().Project == d.Project
	}
	return p.running().ID == d.Version
}

// has reports whether p provides id, before or after the changes.
func (p *piece) has(id string) bool {
	for _, m := range []Meta{p.Meta, p.now} {
		for provided := range m.provides() {
			if provided == id {
				return true
			}
		}
	}
	return false
}

// needsOf reports whether p needs something of d.
func (p *piece) needsOf(d *piece) bool {
	for id := range p.now.Requires {
		if d.has(id) {
			return true
		}
	}
	return slices.ContainsFunc(p.running().Deps, func(dep Dep) bool { return dep.Required && d.is(dep) })
}

func (p *piece) copyOf(o *piece) bool {
	project := p.running().Project
	return p != o && (project != "" && project == o.running().Project || p.now.ID != "" && p.now.ID == o.now.ID)
}

// wanting plans the changes that the owner asks for.
type wanting struct {
	in     Input
	pieces []*piece // by file name, and then the new dependencies
	taken  map[string]bool
	plan   Plan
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
		if p.SHA512 == want.SHA512 && p.Base() == baseOf(want.File) {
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
		if len(active) == 0 || len(disabled) > 0 && strings.HasSuffix(want.File, ".disabled") {
			active = []*piece{pointed(disabled, want)}
		}
		for _, p := range active {
			p.on, p.down, p.removed, p.cause = false, p.was(), true, want
		}
		keepOff(jars)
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
		keepOff(jars)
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

func keepOff(jars []*piece) {
	for _, p := range jars {
		p.kept = !p.on
	}
}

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

// become gives p the version v, with what its file says if it is here.
func (w *wanting) become(p *piece, v Version) {
	p.to = &v
	f, _ := v.Primary()
	if p.now, p.read = w.in.Downloaded[f.SHA512]; !p.read || f.SHA512 == "" {
		p.now, p.read = guess(p.Meta), false
	}
}

// guess is what another version of m may say: it provides and needs the same, in
// versions that are not known.
func guess(m Meta) Meta {
	g := Meta{ID: m.ID, Name: m.Name, Provides: m.Provides, ClientOnly: m.ClientOnly, Partial: m.Partial, Requires: map[string]string{}}
	for id := range m.Requires {
		g.Requires[id] = unreadable
	}
	for _, part := range m.Bundled {
		g.Bundled = append(g.Bundled, Meta{ID: part.ID, Provides: part.Provides})
	}
	return g
}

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

// update gives p its newest version, and what that needs if p is on.
func (w *wanting) update(p *piece, want *Want) problem {
	p.asked = want
	next, ok := w.in.Latest[p.SHA512]
	f, _ := next.Primary()
	names := []string{f.Name}
	if !p.on { // it is downloaded with the first name
		names = append(names, f.Name+".disabled")
	}
	switch {
	case p.from.ID == "":
		return problem{why: NotOnModrinth}
	case ok && next.ID == p.from.ID:
		w.done(want)
		return problem{}
	case !ok || !replaces(next, p.from, w.in.Game):
		return problem{why: NoVersion}
	case older(next, p.from):
		return problem{why: OlderVersion}
	case p.to != nil: // another change has brought it
		return problem{}
	case !next.Published.After(p.from.Published):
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
	var asleep []*piece
	for _, y := range w.pieces {
		switch {
		case !y.is(d):
		case y.on:
			if d.Version == "" || y.running().ID == d.Version || w.in.Latest[y.SHA512].ID != d.Version {
				return problem{} // only the newest is surely newer than the installed one
			}
			bad, raised := w.raise(y, wake)
			if !raised {
				w.plan.Broken = append(w.plan.Broken, Conflict{Name: w.label(p), With: w.label(y)})
			}
			return bad
		case y.now.ClientOnly || have[y.now.ID]:
			return problem{}
		default:
			asleep = append(asleep, y)
		}
	}
	if len(asleep) > 0 {
		y := newest(asleep)
		if !wake || y.kept || w.enable(y, w.label(p), nil) != (problem{}) {
			return problem{MissingDependency, w.label(y)}
		}
		return problem{}
	}
	asIs, whole := p.to == nil, p.now.ID != "" && !p.now.Partial
	if asIs && whole && len(lacking(p.now, have)) == 0 {
		return problem{} // the jar has all that it says it needs
	}
	bad := w.add(d, wake)
	if !asIs || bad == (problem{}) {
		return bad
	}
	if !whole { // if it is, what the jar lacks is said at the end
		w.plan.Missing = append(w.plan.Missing, Conflict{Name: w.label(p), With: cmp.Or(w.in.Names[d.Project], d.Project, d.Version)})
	}
	return problem{}
}

// needID has what p says that it needs by id: a disabled jar, or a newer version of one
// that is on. What cannot be had is said at the end.
func (w *wanting) needID(p *piece, id string, wake bool) problem {
	have, known := provided(w.metas())
	if y := w.asleep(id); !have[id] && y != nil {
		switch {
		case wake && !y.kept:
			if w.enable(y, w.label(p), nil) != (problem{}) {
				return problem{MissingDependency, w.label(y)}
			}
		case known:
			return problem{MissingDependency, w.label(y)}
		}
	}
	in, sure := w.meets(id, p.now.Requires[id])
	if in || !sure {
		return problem{}
	}
	bad, _ := w.raise(w.holders(id)[0].piece, wake)
	return bad
}

// add brings the new dependency d, with what it needs.
func (w *wanting) add(d Dep, wake bool) problem {
	next, ok := w.in.Deps[d.Project]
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
	w.taken[f.Name] = true
	p := &piece{on: true}
	w.become(p, next)
	w.pieces = append(w.pieces, p)
	return w.settle(p, wake)
}

// asleep is the disabled jar that is best to have id, or nil: first those that the owner
// does not want off, then those called so, then the newest.
func (w *wanting) asleep(id string) *piece {
	rank := func(p *piece) (n int) {
		if !p.kept {
			n += 2
		}
		if p.now.ID == id {
			n++
		}
		return n
	}
	var best *piece
	for _, p := range w.pieces {
		if !p.on && !p.now.ClientOnly && p.has(id) &&
			(best == nil || cmp.Or(rank(p)-rank(best), p.from.Published.Compare(best.from.Published)) > 0) {
			best = p
		}
	}
	return best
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
// else can have it. It says which change cannot be done because of that.
func (w *wanting) chain() (*Want, problem) {
	for changed := true; changed; {
		changed = false
		have, known := provided(w.metas())
		for _, p := range w.pieces {
			d, sure := w.loss(p, have, known)
			switch {
			case !sure:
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
	have, known := provided(w.metas())
	for _, p := range w.pieces {
		if d, _ := w.loss(p, have, known); d != nil {
			w.plan.Missing = append(w.plan.Missing, Conflict{Name: w.label(p), With: w.label(d)})
		}
	}
	return nil, problem{}
}

// loss is a jar that goes and that p needs, or nil; sure is false if one that cannot be
// read may stand in for it.
func (w *wanting) loss(p *piece, have map[string]bool, known bool) (lost *piece, sure bool) {
	if !p.loads() {
		return nil, false
	}
	for _, d := range w.pieces {
		if !d.down || d.Meta.ClientOnly {
			continue
		}
		for id := range p.now.Requires {
			if !have[id] && d.has(id) {
				if known {
					return d, true
				}
				lost = d
			}
		}
		for _, dep := range p.running().Deps {
			if !dep.Required || !d.is(dep) || have[d.now.ID] ||
				slices.ContainsFunc(w.pieces, func(o *piece) bool { return o.on && o.is(dep) }) {
				continue
			}
			if !slices.ContainsFunc(w.pieces, vague) {
				return d, true
			}
			lost = d
		}
	}
	return lost, false
}

// vague reports whether p runs and may have inside what nobody knows of.
func vague(p *piece) bool {
	return p.loads() && (p.now.Partial || p.now.ID == "" && p.running().ID == "")
}
