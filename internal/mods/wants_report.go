// SPDX-License-Identifier: GPL-3.0-only

package mods

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// gameName is how a conflict names the game.
const gameName = "Minecraft"

// Conflict is a mod that cannot be with another, or without it; Certain only if
// everything that says so could be read.
type Conflict struct {
	Name, With string
	Certain    bool
}

// finish says in the plan what the changes do to each jar, and what comes of it.
func (w *wanting) finish() Plan {
	slices.SortFunc(w.pieces[len(w.in.Jars):], func(x, y *piece) int { return strings.Compare(fileTo(x), fileTo(y)) })
	plan, end := &w.plan, w.outcome()
	for _, p := range w.pieces {
		label := w.label(p)
		updated := p.to != nil && (!p.down || p.kept && !p.removed) // kept: the owner turns it off and updates it
		switch {
		case p.removed:
			plan.Removed = append(plan.Removed, Off{File: p.File, Name: label, Why: Asked})
		case p.was() && !p.on && updated: // its update is written disabled
		case p.was() && !p.on && p.needs == "":
			plan.Off = append(plan.Off, Off{File: p.File, Name: label, Why: Asked})
		case p.was() && !p.on:
			plan.Off = append(plan.Off, Off{File: p.File, Name: label, Needs: p.needs, Why: MissingDependency})
		case p.on && p.Disabled:
			plan.Enabled = append(plan.Enabled, On{File: p.File, Name: label, NeededBy: p.neededBy})
		}
		if updated {
			f, _ := p.to.Primary()
			number := p.to.Number
			if p.to.ID == "" { // a jar sent up says its own
				number = p.now.Version
			}
			u := Update{Jar: p.File, To: f, Project: p.to.Project, Name: label, FromNumber: p.from.Number, ToNumber: number,
				Version: p.to.ID, Dependency: p.fresh() && !p.added, Added: p.added, Disabled: !p.on, Older: older(*p.to, p.from)}
			if !u.Dependency {
				u.Needs = w.news(p, nil)
			}
			plan.Updates = append(plan.Updates, u)
		}
		if why := w.doubt(p); why != "" {
			jar := p.Jar
			if p.fresh() {
				jar.File = fileTo(p)
			}
			plan.Unchecked = append(plan.Unchecked, Unchecked{Jar: jar, Why: why})
		}
		w.lost(p)
		w.lacks(p, end)
		w.conflicts(p, end)
	}
	w.waiting()
	w.mayHave()
	slices.Sort(plan.Lost)
	plan.Lost = slices.Compact(plan.Lost)
	slices.Sort(plan.Copies)
	plan.Copies = slices.Compact(plan.Copies)
	plan.Broken, plan.Missing = sorted(plan.Broken), sorted(plan.Missing)
	for _, wants := range [][]Want{plan.Stale, plan.Done} {
		slices.SortFunc(wants, func(x, y Want) int {
			return cmp.Or(strings.Compare(x.Project, y.Project), strings.Compare(x.File, y.File), strings.Compare(x.SHA512, y.SHA512))
		})
	}
	return *plan
}

// sorted is cs by name and each pair once, as the surest of its kind.
func sorted(cs []Conflict) []Conflict {
	slices.SortFunc(cs, func(x, y Conflict) int {
		c := cmp.Or(strings.Compare(x.Name, y.Name), strings.Compare(x.With, y.With))
		if c == 0 && x.Certain != y.Certain {
			if x.Certain {
				return -1
			}
			return 1
		}
		return c
	})
	return slices.CompactFunc(cs, func(x, y Conflict) bool { return x.Name == y.Name && x.With == y.With })
}

func fileTo(p *piece) string {
	f, _ := p.running().Primary()
	return f.Name
}

// news adds to projects those of the new dependencies that p needs, all the way down.
func (w *wanting) news(p *piece, projects []string) []string {
	if !p.loads() {
		return projects
	}
	for _, d := range p.running().Deps {
		for _, o := range w.pieces {
			if d.Required && o.fresh() && o.on && o.is(d) && !slices.Contains(projects, o.to.Project) {
				projects = w.news(o, append(projects, o.to.Project))
			}
		}
	}
	return projects
}

// doubt is why it is not sure that p, which the changes have on, runs.
func (w *wanting) doubt(p *piece) Reason {
	switch {
	case !p.loads() || !p.touched():
		return ""
	case p.read && !w.forGame(p.now.Games):
		return OtherGame
	case p.from.ID == "" && p.to == nil:
		return NotOnModrinth
	}
	return ""
}

var releaseRe = regexp.MustCompile(`^\d+(\.\d+)+$`)

func (w *wanting) forGame(games string) bool { return ForGame(games, w.in.Game, w.in.Plugins) }

// ForGame reports whether a jar for games may run on game. Of a game that is not a
// release nothing is said, as Fabric changes its number before it compares it. A plugin
// runs on its api-version and later ones: https://docs.papermc.io/paper/dev/plugin-yml/
func ForGame(games, game string, plugins bool) bool {
	if games == "" || !releaseRe.MatchString(game) {
		return true
	}
	if plugins {
		games = ">=" + games
	}
	in, known := Satisfies(game, games)
	return in || !known
}

// lost notes p if blocks or items go with it, and if other copies of it are active.
func (w *wanting) lost(p *piece) {
	stays := false
	for _, o := range w.pieces {
		if p.copyOf(o) {
			stays = stays || o.loads()
			if p.touched() && (p.was() && o.was() || p.on && o.on) {
				w.plan.Copies = append(w.plan.Copies, w.label(p))
			}
		}
	}
	if p.was() && !p.on && !stays && p.Meta.loads() && p.Meta.AddsContent != nil && *p.Meta.AddsContent {
		w.plan.Lost = append(w.plan.Lost, w.label(p))
	}
}

// outcome is what the server has before and after the changes.
type outcome struct {
	before, have map[string]bool // ids
	known        bool            // no jar may have more than have
	unread       bool            // one is not here yet
}

func (w *wanting) outcome() (end outcome) {
	var past []Meta
	for _, p := range w.pieces {
		if p.was() {
			past = append(past, p.Meta)
		}
		end.unread = end.unread || p.loads() && !p.read
	}
	end.before, _ = provided(past)
	end.have, end.known = provided(w.metas())
	return end
}

// lacks notes what p needs and nobody has, if the changes touch p or took it away.
func (w *wanting) lacks(p *piece, end outcome) {
	if p.loads() && p.to == nil { // another version may not need it
		for _, with := range p.without {
			w.plan.Missing = append(w.plan.Missing, Conflict{Name: w.label(p), With: with})
		}
	}
	if !p.loads() || !p.read || w.awaits(p) {
		return
	}
	for _, id := range lacking(p.now, end.have) {
		if p.touched() || end.before[id] {
			w.plan.Missing = append(w.plan.Missing, Conflict{Name: w.label(p), With: id, Certain: end.known && !end.unread})
		}
	}
}

// awaits reports whether p has a new dependency that is not here yet: what p lacks is
// known once it can be read.
func (w *wanting) awaits(p *piece) bool {
	projects := w.news(p, nil)
	return slices.ContainsFunc(w.pieces, func(o *piece) bool {
		return o.fresh() && !o.read && slices.Contains(projects, o.to.Project)
	})
}

// conflicts notes the jars that p cannot be with, by what it says and by Modrinth, if
// the changes touch either.
func (w *wanting) conflicts(p *piece, end outcome) {
	if !p.loads() {
		return
	}
	add := func(with string, certain bool) {
		w.plan.Broken = append(w.plan.Broken, Conflict{Name: w.label(p), With: with, Certain: certain})
	}
	changed := func(id string) bool {
		return p.touched() || slices.ContainsFunc(w.pieces, func(o *piece) bool { return o.touched() && o.has(id) })
	}
	for id, rng := range p.now.Requires {
		if in, sure := w.meets(id, rng); !in && sure && !slices.Contains(loaderIDs, id) && changed(id) {
			if h := w.holders(id)[0].piece; h != p {
				add(w.label(h), end.known)
				w.doubted = w.doubted || !end.known
			}
		}
	}
	for id, rng := range p.now.Breaks {
		if id == "minecraft" && p.touched() && releaseRe.MatchString(w.in.Game) {
			if in, sure := Satisfies(w.in.Game, rng); in || !sure {
				add(gameName, sure)
			}
		}
		if slices.Contains(loaderIDs, id) || !changed(id) {
			continue // the versions of the loader and Java are not known here
		}
		if h, in, sure := w.breaks(p, id, rng); h != nil && (in || !sure) {
			add(w.label(h), sure)
		}
	}
	for _, d := range p.running().Deps {
		for _, o := range w.pieces {
			if d.Required && d.Version != "" && o.down && o.running().ID == d.Version { // another copy may stay, of another version
				if i := slices.IndexFunc(w.pieces, func(c *piece) bool { return c.on && c.is(d) && c.running().ID != d.Version }); i >= 0 {
					add(w.label(w.pieces[i]), false)
				}
			}
			if d.Incompatible && o != p && o.loads() && o.is(d) && (d.Version == "" || o.running().ID == d.Version) &&
				(p.touched() || o.touched()) && !w.goesWith(p, o) {
				add(w.label(o), false)
			}
		}
	}
}

// breaks reports whether all the others that have id are in rng, which p cannot be with,
// and the first of them; sure is false if it cannot be told.
func (w *wanting) breaks(p *piece, id, rng string) (first *piece, in, sure bool) {
	in, sure = true, true
	for _, h := range w.holders(id) {
		if h.piece == p {
			continue
		}
		if first == nil {
			first = h.piece
		}
		bad, known := Satisfies(h.version, rng)
		known = known && h.version != ""
		if known && !bad {
			return first, false, true
		}
		sure = sure && known
	}
	return first, in, sure
}

// goesWith reports whether p surely can be with o, as its breaks are of other versions.
func (w *wanting) goesWith(p, o *piece) bool {
	for id := range o.now.provides() {
		if rng, ok := p.now.Breaks[id]; ok {
			if _, in, sure := w.breaks(p, id, rng); sure && !in {
				return true
			}
		}
	}
	return false
}

// waiting notes the jars that stay disabled and need one that the changes enable, and
// those that need them.
func (w *wanting) waiting() {
	var back []*piece
	for _, p := range w.pieces {
		if p.on && p.Disabled {
			back = append(back, p)
		}
	}
	seen := map[*piece]bool{}
	for i := 0; i < len(back); i++ {
		for _, o := range w.pieces {
			if seen[o] || !o.Disabled || o.on || o.removed || o.kept || !o.now.loads() || !o.needsOf(back[i]) ||
				slices.ContainsFunc(w.pieces, func(c *piece) bool { return c.on && c.copyOf(o) }) {
				continue
			}
			seen[o] = true
			back = append(back, o)
			w.plan.Waiting = append(w.plan.Waiting, Off{File: o.File, Name: w.label(o), Needs: w.label(back[i]), Why: MissingDependency})
		}
	}
	slices.SortFunc(w.plan.Waiting, func(x, y Off) int { return strings.Compare(x.File, y.File) })
}

// mayHave names the jars that could not be read whole, if they may have what is lacked or
// what others are turned off for; one of those may have it inside itself.
func (w *wanting) mayHave() {
	off := func(o Off) bool { return o.Why == MissingDependency }
	if !w.doubted && len(w.plan.Missing) == 0 && !slices.ContainsFunc(w.plan.Off, off) &&
		!slices.ContainsFunc(w.plan.Stale, func(s Want) bool { return s.Reason == MissingDependency }) {
		return
	}
	for _, p := range w.pieces {
		if p.read && p.now.vague() && (p.on || p.was() && p.needs != "") {
			w.plan.MayHave = append(w.plan.MayHave, w.label(p))
		}
	}
}
