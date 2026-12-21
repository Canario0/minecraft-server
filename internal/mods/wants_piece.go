package mods

import "slices"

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
func (p *piece) loads() bool { return p.on && p.now.loads() }

func (p *piece) touched() bool { return p.on != p.was() || p.to != nil || p.removed }

func (p *piece) running() Version {
	if p.to != nil {
		return *p.to
	}
	return p.from
}

// isOf reports whether p is the jar that want was asked for, on or off.
func (p *piece) isOf(want *Want) bool {
	return p.SHA512 == want.SHA512 && p.Base() == baseOf(want.File)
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
