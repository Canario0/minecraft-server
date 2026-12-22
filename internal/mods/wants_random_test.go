// SPDX-License-Identifier: GPL-3.0-only

package mods_test

import (
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/mods"
)

// world makes random folders, and knows what every file on Modrinth says.
type world struct {
	*rand.Rand
	files map[string]mods.Meta // by SHA-512
}

var letters = strings.Split("abcdefg", "")

func (w world) id() string { return letters[w.IntN(len(letters))] }

func (w world) chance(n int) bool { return w.IntN(n) == 0 }

func (w world) says(id, number string, plugins bool) mods.Meta {
	m := meta(id)
	m.Version = number
	for range w.IntN(3) {
		m.Requires[w.id()] = "*"
		if !plugins {
			m.Requires[w.id()] = []string{"*", ">=2", "<2", "?"}[w.IntN(4)]
		}
	}
	if w.chance(6) {
		m.Provides = []string{w.id()}
	}
	if plugins {
		m.Games = []string{"1.20", "26.4"}[w.IntN(2)]
		return m
	}
	if w.chance(4) {
		m.Breaks = map[string]string{w.id(): "<2"}
	}
	if w.chance(5) {
		m.Bundled = []mods.Meta{{ID: w.id(), Version: "1.5.0"}}
	}
	m.Partial, m.ClientOnly = w.chance(20), w.chance(12)
	return m
}

func (w world) version(id, number string, day int, plugins bool) mods.Version {
	v := ver("p"+id, id+number, day0.AddDate(0, 0, day), []string{game, game, game, "26.2"}[w.IntN(4)])
	v.Number = number
	for range w.IntN(3) {
		other := w.id()
		d := mods.Dep{Project: "p" + other, Required: !w.chance(4)}
		d.Incompatible = !d.Required
		if w.chance(4) {
			d.Version = other + []string{"1.0.0", "2.0.0"}[w.IntN(2)]
		}
		v.Deps = append(v.Deps, d)
	}
	name := v.ID + ".jar"
	if w.chance(8) {
		name = "same.jar"
	}
	v.Files = []mods.File{{Name: name, SHA512: "sha-" + v.ID, Primary: true}}
	if _, ok := w.files["sha-"+v.ID]; !ok {
		w.files["sha-"+v.ID] = w.says(id, number, plugins)
	}
	return v
}

// folder is a random one, with changes for some of its mods.
func (w world) folder() (*folder, []mods.Want) {
	f := newFolder()
	f.in.Plugins, f.in.Names = w.chance(3), map[string]string{}
	for _, id := range letters {
		f.in.Names["p"+id] = strings.ToUpper(id)
	}
	var wants []mods.Want
	for _, id := range letters {
		first, last := w.version(id, "1.0.0", 1, f.in.Plugins), w.version(id, "2.0.0", 3, f.in.Plugins)
		if w.chance(8) { // published later, with a lower number
			last.Number = "0.9.0"
		}
		if slices.Contains(first.Games, game) && w.chance(2) {
			f.in.Deps["p"+id] = first
		}
		add := func(file string) {
			j := mods.Jar{File: file, SHA512: "sha-" + first.ID, Disabled: strings.HasSuffix(file, ".disabled"), Meta: w.files["sha-"+first.ID]}
			switch w.IntN(8) {
			case 0:
				j.SHA512 = "own-" + file
				j.Meta = []mods.Meta{{}, {Plain: true}, w.says(id, "1.0.0", f.in.Plugins)}[w.IntN(3)]
			default:
				f.in.Installed[j.SHA512] = first
				if slices.Contains(last.Games, game) {
					f.in.Latest[j.SHA512] = last
				}
			}
			f.in.Jars = append(f.in.Jars, j)
			if w.chance(8) { // the other form too, and the change may be for it
				j.File, j.Disabled = strings.TrimSuffix(file, ".disabled"), !j.Disabled
				if j.Disabled {
					j.File += ".disabled"
				}
				f.in.Jars = append(f.in.Jars, j)
				file = j.File
			}
			if w.chance(2) {
				want := mods.Want{Action: []mods.Action{mods.ActionEnable, mods.ActionDisable, mods.ActionRemove, mods.ActionUpdate}[w.IntN(4)],
					Project: f.in.Installed[j.SHA512].Project, File: file, SHA512: j.SHA512}
				switch {
				case want.Project != "" && w.chance(3):
					want.File, want.SHA512 = "", ""
				case w.chance(6): // somebody renamed it since
					if base, off := strings.CutSuffix(want.File, ".disabled"); off {
						want.File = base
					} else {
						want.File += ".disabled"
					}
				case want.Project != "" && w.chance(6): // or replaced it
					want.File, want.SHA512 = "gone"+want.File, "gone"
				}
				if want.Action == mods.ActionUpdate && want.Project != "" && w.chance(2) { // to a chosen version, maybe older
					want.Version = w.pick(f, first, last)
				}
				wants = slices.DeleteFunc(wants, func(o mods.Want) bool { return want.Project != "" && o.Project == want.Project })
				wants = append(wants, want)
			}
		}
		if !w.chance(5) {
			add(id + ".jar" + []string{"", "", ".disabled"}[w.IntN(3)])
		}
		if w.chance(5) {
			add(id + "-old.jar" + []string{"", ".disabled"}[w.IntN(2)])
		}
		if w.chance(4) && !slices.ContainsFunc(wants, func(o mods.Want) bool { return o.Project == "p"+id }) {
			wants = append(wants, mods.Want{Action: mods.ActionAdd, Project: "p" + id, Version: w.pick(f, first, last)})
		}
	}
	if w.chance(3) { // a jar sent by the owner, maybe of an installed mod or with a name that is taken
		id := w.id()
		j := mods.Jar{File: []string{"up-" + id + ".jar", id + ".jar"}[w.IntN(2)], SHA512: "up-" + id, Meta: w.says(id, "3.0.0", f.in.Plugins)}
		w.files[j.SHA512] = j.Meta
		wants = append(wants, addUpload(f.uploads(j).in.Uploads[j.SHA512]))
	}
	return f, wants
}

// pick is the id of one of vs, which a want may name, or now and then of none.
func (w world) pick(f *folder, vs ...mods.Version) string {
	if w.chance(8) {
		return "none"
	}
	v := vs[w.IntN(len(vs))]
	f.picks(v)
	return v.ID
}

// carried is the folder after p, with what its new files say.
func (w world) carried(t *testing.T, f *folder, p mods.Plan) *folder {
	t.Helper()
	jars, fresh := map[string]mods.Jar{}, []mods.Jar{}
	for _, j := range f.in.Jars {
		jars[j.File] = j
	}
	next := &folder{f.in}
	next.in.Installed, next.in.Latest = maps.Clone(f.in.Installed), maps.Clone(f.in.Latest)
	take := func(file string) mods.Jar {
		j, ok := jars[file]
		if !ok {
			t.Fatalf("%s is taken twice", file)
		}
		delete(jars, file)
		return j
	}
	for _, o := range p.Removed {
		take(o.File)
	}
	on := map[string]bool{}
	for _, e := range p.Enabled {
		on[e.File] = true
	}
	for _, u := range p.Updates {
		j := mods.Jar{File: u.To.Name, SHA512: u.To.SHA512, Meta: w.files[u.To.SHA512]}
		if _, chosen := f.in.Picked[u.Version]; u.Older && !chosen {
			t.Errorf("%s goes to a lower number", u.Jar)
		}
		v := f.in.Deps[u.Project]
		if !u.Dependency && u.Jar != "" {
			old := take(u.Jar)
			v = f.in.Latest[old.SHA512]
			if old.Disabled && !on[u.Jar] {
				j.File, j.Disabled = j.File+".disabled", true
			}
			delete(on, u.Jar)
		}
		if picked, ok := f.in.Picked[u.Version]; ok {
			v = picked
		}
		if u.Project != "" { // a jar sent by the owner is not on Modrinth
			next.in.Installed[j.SHA512], next.in.Latest[j.SHA512] = v, v
		}
		if latest, ok := f.in.Latest["sha-"+strings.TrimPrefix(u.Project, "p")+"1.0.0"]; ok && u.Dependency {
			next.in.Latest[j.SHA512] = latest
		}
		fresh = append(fresh, j)
	}
	for _, o := range p.Off {
		j := take(o.File)
		j.File, j.Disabled = j.File+".disabled", true
		fresh = append(fresh, j)
	}
	for file := range on {
		j := take(file)
		j.File, j.Disabled = strings.TrimSuffix(file, ".disabled"), false
		fresh = append(fresh, j)
	}
	for _, j := range fresh {
		if _, ok := jars[j.File]; ok {
			t.Errorf("%s is written over another", j.File)
		}
		jars[j.File] = j
	}
	next.in.Jars = nil
	for _, file := range slices.Sorted(maps.Keys(jars)) {
		next.in.Jars = append(next.in.Jars, jars[file])
	}
	return next
}

// active are the metas of the jars that are on.
func (f *folder) active() (out []mods.Meta) {
	for _, j := range f.in.Jars {
		if !j.Disabled {
			out = append(out, j.Meta)
		}
	}
	return out
}

func has(running []mods.Meta, id string) bool {
	ids, _ := mods.Missing(mods.Meta{ID: "?", Requires: map[string]string{id: "*"}}, running)
	return ids == nil
}

// TestWantsOfAnyFolder carries out the plans of random folders: they do not depend on the
// order, keep nothing of a stale change, lose no need without a word, turn nothing off
// without a lost need, and once done there is nothing more to do.
func TestWantsOfAnyFolder(t *testing.T) {
	w := world{rand.New(rand.NewPCG(3, 4)), nil}
	done, given := 0, 0
	for n := range 1500 {
		w.files = map[string]mods.Meta{}
		f, wants := w.folder()
		if len(wants) == 0 {
			continue
		}
		for _, read := range []bool{false, true} { // before and after the new files are here
			if read {
				f.in.Downloaded = w.files
			}
			p := f.plan(wants...)
			left := slices.DeleteFunc(slices.Clone(wants), func(want mods.Want) bool {
				return slices.ContainsFunc(p.Stale, func(s mods.Want) bool {
					s.Reason, s.Needs = "", ""
					return s == want
				})
			})
			done, given = done+len(left), given+len(wants)
			for _, want := range left {
				if want.Action == mods.ActionAdd && !slices.Contains(p.Done, want) && !slices.ContainsFunc(p.Updates, func(u mods.Update) bool {
					return want.Project != "" && u.Version == want.Version || want.Project == "" && u.To.SHA512 == want.SHA512
				}) {
					t.Errorf("%+v is neither done, nor stale, nor in the plan", want)
				}
			}

			mixed := &folder{f.in}
			mixed.in.Jars = slices.Clone(f.in.Jars)
			w.Shuffle(len(mixed.in.Jars), func(i, j int) { mixed.in.Jars[i], mixed.in.Jars[j] = mixed.in.Jars[j], mixed.in.Jars[i] })
			other := slices.Clone(wants)
			w.Shuffle(len(other), func(i, j int) { other[i], other[j] = other[j], other[i] })
			check(t, mixed.plan(other...), p)

			if len(left) > 0 {
				again := f.plan(left...)
				again.MayHave, p.MayHave, p.Stale = nil, nil, nil
				check(t, again, p)
				after := w.carried(t, f, p)
				w.onlyWhatIsAsked(t, f, p, left)
				doneIsDone(t, f, p)
				left = slices.DeleteFunc(left, func(want mods.Want) bool { // once done, it would go on to the other form, or copy
					return !slices.Contains(p.Done, want) && (f.hasBothForms(want) || want.Action == mods.ActionUpdate && f.copies(want) > 1)
				})
				if more := after.plan(left...); len(left) > 0 && (!more.Empty() || len(more.Stale) > 0) {
					t.Errorf("planned again over its result: %+v", more)
				}
				if read {
					w.needsAreKept(t, f, after, p)
				}
			}
			if t.Failed() {
				t.Fatalf("in folder %d, read %v: %+v\nof %+v\nplan %+v", n, read, wants, f.in, p)
			}
		}
	}
	if done < given/2 || done > given*9/10 {
		t.Errorf("%d of %d changes can be done: the folders are not varied", done, given)
	}
}

func (f *folder) copies(want mods.Want) (n int) {
	for _, j := range f.in.Jars {
		if want.Project != "" && f.in.Installed[j.SHA512].Project == want.Project {
			n++
		}
	}
	return n
}

func (f *folder) hasBothForms(want mods.Want) bool {
	n := 0
	for _, j := range f.in.Jars {
		if j.SHA512 == want.SHA512 && j.Base() == strings.TrimSuffix(want.File, ".disabled") {
			n++
		}
	}
	return n > 1
}

// doneIsDone checks that nothing is said to be done of an active mod while it stays on, or
// can be updated.
func doneIsDone(t *testing.T, f *folder, p mods.Plan) {
	t.Helper()
	for _, want := range p.Done {
		if want.Project == "" || strings.HasSuffix(want.File, ".disabled") {
			continue
		}
		var on, current int
		for _, j := range f.in.Jars {
			if v := f.in.Installed[j.SHA512]; v.Project == want.Project && !j.Disabled {
				on++
				if next, ok := f.in.Latest[j.SHA512]; ok && next.ID == v.ID || ok && !next.Published.After(v.Published) {
					current++
				}
			}
		}
		if want.Action == mods.ActionDisable && on > 0 || want.Action == mods.ActionUpdate && want.Version == "" && on > 0 && current == 0 {
			t.Errorf("%+v is done, and %d are on", want, on)
		}
	}
	for _, c := range p.Missing {
		for _, u := range p.Updates {
			if !u.Dependency && u.Name == c.Name && strings.ToUpper(c.With) == c.With && !c.Certain && !needsOf(f, u, c.With) {
				t.Errorf("%s lacks %s, which its new version does not need", c.Name, c.With)
			}
		}
	}
}

// needsOf reports whether the new version of u needs the project called name.
func needsOf(f *folder, u mods.Update, name string) bool {
	for _, j := range f.in.Jars {
		if j.File == u.Jar || f.in.Names[f.in.Installed[j.SHA512].Project] == u.Name && j.File != u.Jar { // or another copy that stays
			for _, v := range []mods.Version{f.in.Latest[j.SHA512], f.in.Installed[j.SHA512]} {
				if v.ID == u.Version || j.File != u.Jar {
					if slices.ContainsFunc(v.Deps, func(d mods.Dep) bool { return d.Required && f.in.Names[d.Project] == name }) {
						return true
					}
				}
			}
		}
	}
	return false
}

// onlyWhatIsAsked checks that only marked jars are deleted, and that the needs of the
// enabled ones are met or said.
func (w world) onlyWhatIsAsked(t *testing.T, f *folder, p mods.Plan, wants []mods.Want) {
	t.Helper()
	there := func(file string) bool {
		return slices.ContainsFunc(f.in.Jars, func(j mods.Jar) bool { return j.File == file })
	}
	for _, o := range p.Removed {
		if !slices.ContainsFunc(wants, func(want mods.Want) bool {
			return want.Action == mods.ActionRemove && (want.File == o.File || want.File == "" && want.Project != "" ||
				!there(want.File) && strings.TrimSuffix(want.File, ".disabled") == strings.TrimSuffix(o.File, ".disabled"))
		}) {
			t.Errorf("%s is deleted, and nobody marked it", o.File)
		}
	}
	for _, on := range p.Enabled {
		j := f.in.Jars[slices.IndexFunc(f.in.Jars, func(j mods.Jar) bool { return j.File == on.File })]
		project := f.in.Installed[j.SHA512].Project
		if on.NeededBy == "" && !slices.ContainsFunc(wants, func(want mods.Want) bool {
			return want.Action == mods.ActionEnable && (project != "" && want.Project == project || want.SHA512 == j.SHA512)
		}) {
			t.Errorf("%s is enabled, and nobody asked for it", on.File)
		}
		if j.Meta.ClientOnly || j.Meta.Plain || slices.ContainsFunc(p.Updates, func(u mods.Update) bool { return u.Jar == on.File }) {
			continue
		}
		for _, d := range f.in.Installed[j.SHA512].Deps {
			_, offered := f.in.Deps[d.Project]
			offered = offered || slices.ContainsFunc(p.Updates, func(u mods.Update) bool { return u.Added && u.Project == d.Project })
			installed := slices.ContainsFunc(f.in.Jars, func(o mods.Jar) bool { return f.in.Installed[o.SHA512].Project == d.Project })
			noted := slices.ContainsFunc(p.Missing, func(c mods.Conflict) bool { return c.Name == on.Name && c.With == f.in.Names[d.Project] })
			if d.Required && !offered && !installed && !noted {
				t.Errorf("%s needs %s, which cannot be had, and it is not said", on.Name, d.Project)
			}
		}
	}
}

func (w world) needsAreKept(t *testing.T, before, after *folder, p mods.Plan) {
	t.Helper()
	was, is := before.active(), after.active()
	for _, m := range is {
		if m.ClientOnly {
			continue
		}
		for id := range m.Requires {
			named := slices.ContainsFunc(p.Missing, func(c mods.Conflict) bool { return c.Name == m.Name && c.With == id })
			if has(was, id) && !has(is, id) && !named {
				t.Errorf("%s loses %s without a word", m.Name, id)
			}
		}
	}
	for _, o := range p.Off {
		if o.Why != mods.MissingDependency {
			continue
		}
		j := before.in.Jars[slices.IndexFunc(before.in.Jars, func(j mods.Jar) bool { return j.File == o.File })]
		lost := slices.ContainsFunc(slices.Collect(maps.Keys(j.Meta.Requires)), func(id string) bool { return has(was, id) && !has(is, id) })
		for _, v := range []mods.Version{before.in.Installed[j.SHA512], before.in.Latest[j.SHA512]} { // it may have been going to be updated
			lost = lost || slices.ContainsFunc(v.Deps, func(d mods.Dep) bool {
				return d.Required && !slices.ContainsFunc(after.in.Jars, func(o mods.Jar) bool {
					return !o.Disabled && after.in.Installed[o.SHA512].Project == d.Project
				})
			})
		}
		if !lost {
			t.Errorf("%s is turned off and lacks nothing", o.File)
		}
	}
	if reflect.DeepEqual(before, after) && !p.Empty() {
		t.Error("the plan changes nothing")
	}
}
