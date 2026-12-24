// SPDX-License-Identifier: GPL-3.0-only

package mods_test

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/mods"
)

const game = "26.3"

// folder is a set of jars, on Modrinth or not, to make plans of.
type folder struct{ in mods.Input }

func newFolder() *folder {
	return &folder{mods.Input{Game: game, Same: true, Installed: map[string]mods.Version{}, Latest: map[string]mods.Version{},
		Deps: map[string]mods.Version{}, Downloaded: map[string]mods.Meta{}}}
}

// own adds a jar that is not on Modrinth, with its file name as SHA-512.
func (f *folder) own(file string, m mods.Meta) *folder {
	j := jar(file, "sha-"+file)
	j.Meta = m
	f.in.Jars = append(f.in.Jars, j)
	return f
}

// known adds a jar that is v on Modrinth.
func (f *folder) known(file string, m mods.Meta, v mods.Version) *folder {
	f.in.Installed["sha-"+file] = v
	return f.own(file, m)
}

// offers makes v the latest of the jar file.
func (f *folder) offers(file string, v mods.Version) *folder {
	f.in.Latest["sha-"+file] = v
	return f
}

func (f *folder) plan(wants ...mods.Want) mods.Plan {
	in := f.in
	in.Wants = wants
	return mods.Build(in)
}

// meta is a mod called id in capitals, which needs any version of requires.
func meta(id string, requires ...string) mods.Meta {
	m := mods.Meta{ID: id, Name: strings.ToUpper(id), Version: "1.0.0", Requires: map[string]string{}, AddsContent: new(false)}
	for _, r := range requires {
		m.Requires[r] = "*"
	}
	return m
}

func want(action mods.Action, file string) mods.Want {
	return mods.Want{Action: action, File: file, SHA512: "sha-" + file}
}

func wantProject(action mods.Action, project string) mods.Want {
	return mods.Want{Action: action, Project: project, File: "before.jar", SHA512: "before"}
}

func stale(w mods.Want, why mods.Reason, needs string) mods.Want {
	w.Reason, w.Needs = why, needs
	return w
}

func with(m mods.Meta, change func(*mods.Meta)) mods.Meta {
	change(&m)
	return m
}

// downloadable is v with a SHA-512, by which what its file says is found.
func downloadable(v mods.Version) mods.Version {
	v.Files = slices.Clone(v.Files)
	v.Files[0].SHA512 = "sha-" + v.Files[0].Name
	return v
}

func required(project string) mods.Dep { return mods.Dep{Project: project, Required: true} }

func check(t *testing.T, got, expected mods.Plan) {
	t.Helper()
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("Build =\n%+v\nwant\n%+v", got, expected)
	}
}

func TestWantsTouchOnlyWhatTheyAsk(t *testing.T) {
	a1, a2 := ver("pa", "a1", day1, game), ver("pa", "a2", day2, game)
	f := newFolder().known("a.jar", meta("a"), a1).offers("a.jar", a2).own("b.jar", meta("b")).
		known("c.jar.disabled", meta("c"), ver("pc", "c1", day1, game))
	f.in.ByChange = []string{"c.jar"}
	check(t, f.plan(want(mods.ActionDisable, "b.jar")), mods.Plan{Off: []mods.Off{off("b.jar", "B", "", mods.Asked)}})
	check(t, f.plan(wantProject(mods.ActionUpdate, "pa")), mods.Plan{Updates: []mods.Update{update("a.jar", a1, a2, "A")}})
	check(t, f.plan(want(mods.ActionRemove, "b.jar")), mods.Plan{Removed: []mods.Off{off("b.jar", "B", "", mods.Asked)}})
	if got := f.plan(want(mods.ActionRemove, "b.jar")); got.Empty() {
		t.Error("a plan that deletes is empty")
	}
	check(t, f.plan(wantProject(mods.ActionEnable, "pc")), mods.Plan{Enabled: []mods.On{{File: "c.jar.disabled", Name: "C"}}})
	if got := f.plan(wantProject(mods.ActionEnable, "pc")); got.Empty() {
		t.Error("a plan that enables is empty")
	}
}

func TestDisablingTurnsOffWhatNeedsIt(t *testing.T) {
	chain := func() *folder {
		return newFolder().own("a.jar", meta("a")).own("b.jar", meta("b", "a")).own("c.jar", meta("c", "b", "minecraft")).own("d.jar", meta("d"))
	}
	bOff, cOff := off("b.jar", "B", "A", mods.MissingDependency), off("c.jar", "C", "B", mods.MissingDependency)
	check(t, chain().plan(want(mods.ActionDisable, "a.jar")), mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.Asked), bOff, cOff}})
	check(t, chain().plan(want(mods.ActionRemove, "a.jar")),
		mods.Plan{Off: []mods.Off{bOff, cOff}, Removed: []mods.Off{off("a.jar", "A", "", mods.Asked)}})

	t.Run("by Modrinth", func(t *testing.T) {
		f := newFolder().known("a.jar", meta("a"), ver("pa", "a1", day1, game)).
			known("b.jar", meta("b"), needs(ver("pb", "b1", day1, game), required("pa")))
		check(t, f.plan(wantProject(mods.ActionDisable, "pa")), mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.Asked), bOff}})
	})
	t.Run("by Modrinth, but another has it", func(t *testing.T) {
		f := newFolder().known("a.jar", meta("a"), onModrinth("a")).known("b.jar", meta("b"), onModrinth("b", required("pa"))).
			own("e.jar", with(meta("e"), func(m *mods.Meta) { m.Bundled = []mods.Meta{{ID: "a"}} }))
		check(t, f.plan(wantProject(mods.ActionDisable, "pa")), mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.Asked)}})
	})
	t.Run("another has it inside", func(t *testing.T) {
		f := chain().own("e.jar", with(meta("e"), func(m *mods.Meta) { m.Bundled = []mods.Meta{{ID: "a", Version: "1"}} }))
		check(t, f.plan(want(mods.ActionDisable, "a.jar")), mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.Asked)}})
	})
	t.Run("it was inside", func(t *testing.T) {
		f := newFolder().own("a.jar", with(meta("a"), func(m *mods.Meta) { m.Bundled = []mods.Meta{{ID: "lib", Version: "1"}} })).own("b.jar", meta("b", "lib"))
		check(t, f.plan(want(mods.ActionDisable, "a.jar")), mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.Asked), bOff}})
	})
	for name, tt := range map[string]struct {
		odd     mods.Meta
		mayHave []string
	}{
		"a jar that cannot be read": {mods.Meta{}, []string{"e.jar"}},
		"a jar read in part":        {with(meta("e"), func(m *mods.Meta) { m.Partial = true }), []string{"E"}},
		"a jar whose needs are not": {with(meta("e"), func(m *mods.Meta) { m.Unsure = true }), nil},
		"a jar that is no mod":      {mods.Meta{Plain: true}, nil},
		"one only for the client":   {with(meta("e"), func(m *mods.Meta) { m.Partial, m.ClientOnly = true, true }), nil},
		"one that needs it":         {with(meta("e", "a"), func(m *mods.Meta) { m.Partial = true }), []string{"E"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := chain().own("e.jar", tt.odd).plan(want(mods.ActionDisable, "a.jar"))
			expected := mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.Asked), bOff, cOff}, MayHave: tt.mayHave}
			if tt.odd.Requires["a"] != "" {
				expected.Off = append(expected.Off, off("e.jar", "E", "A", mods.MissingDependency))
			}
			check(t, got, expected)
		})
	}
	t.Run("nothing is lacked", func(t *testing.T) {
		check(t, chain().own("e.jar", mods.Meta{}).plan(want(mods.ActionDisable, "d.jar")), mods.Plan{Off: []mods.Off{off("d.jar", "D", "", mods.Asked)}})
	})
	t.Run("only for the client", func(t *testing.T) {
		f := newFolder().own("a.jar", meta("a")).own("b.jar", with(meta("b", "a"), func(m *mods.Meta) { m.ClientOnly = true }))
		check(t, f.plan(want(mods.ActionDisable, "a.jar")), mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.Asked)}})
	})
	t.Run("one lacked before is not its doing", func(t *testing.T) {
		f := newFolder().own("a.jar", meta("a")).own("b.jar", meta("b", "zzz"))
		check(t, f.plan(want(mods.ActionDisable, "a.jar")), mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.Asked)}})
	})
	t.Run("one is enabled in its place", func(t *testing.T) {
		f := newFolder().own("a.jar", meta("a")).own("b.jar", meta("b", "lib")).known("c.jar.disabled", with(meta("c"), func(m *mods.Meta) { m.Provides = []string{"lib"} }), onModrinth("c"))
		f.in.Jars[0].Meta.Provides = []string{"lib"}
		check(t, f.plan(want(mods.ActionDisable, "a.jar"), want(mods.ActionEnable, "c.jar.disabled")),
			mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.Asked)}, Enabled: []mods.On{{File: "c.jar.disabled", Name: "C"}}})
	})
	t.Run("a name that is taken", func(t *testing.T) {
		f := chain().own("a.jar.disabled", meta("x"))
		w := want(mods.ActionDisable, "a.jar")
		check(t, f.plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.NameTaken, "")}})
		f = chain().own("c.jar.disabled", meta("x"))
		check(t, f.plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.NameTaken, "C")}})
	})
}

func TestDisablingSaysWhatIsLost(t *testing.T) {
	blocks := func(m mods.Meta) mods.Meta { return with(m, func(m *mods.Meta) { m.AddsContent = new(true) }) }
	f := newFolder().own("a.jar", meta("a")).own("b.jar", blocks(meta("b", "a"))).own("c.jar.disabled", blocks(meta("c"))).
		own("d.jar", with(meta("d"), func(m *mods.Meta) { m.AddsContent = nil }))
	if got := f.plan(want(mods.ActionRemove, "a.jar"), want(mods.ActionRemove, "c.jar.disabled"), want(mods.ActionRemove, "d.jar")); !slices.Equal(got.Lost, []string{"B"}) {
		t.Errorf("Lost = %v, want B", got.Lost)
	}
}

func TestCopies(t *testing.T) {
	a := func(id string) mods.Version { return ver("pa", id, day1, game) }
	f := newFolder().known("a1.jar", meta("a"), a("a1")).known("a2.jar", with(meta("a"), func(m *mods.Meta) { m.AddsContent = new(true) }), a("a2")).
		known("a0.jar.disabled", meta("a"), a("a0")).own("b.jar", meta("b", "a"))
	bOff := off("b.jar", "B", "A", mods.MissingDependency)
	check(t, f.plan(wantProject(mods.ActionDisable, "pa")), mods.Plan{
		Off: []mods.Off{off("a1.jar", "A", "", mods.Asked), off("a2.jar", "A", "", mods.Asked), bOff}, Lost: []string{"A"}, Copies: []string{"A"}})
	a0Off, a1Off, a2Off := off("a0.jar.disabled", "A", "", mods.Asked), off("a1.jar", "A", "", mods.Asked), off("a2.jar", "A", "", mods.Asked)
	whole := mods.Want{Action: mods.ActionRemove, Project: "pa"}
	check(t, f.plan(whole), mods.Plan{Off: []mods.Off{bOff}, Removed: []mods.Off{a0Off, a1Off, a2Off}, Lost: []string{"A"}, Copies: []string{"A"}})
	one := want(mods.ActionRemove, "a1.jar")
	one.Project = "pa"
	check(t, f.plan(one), mods.Plan{Removed: []mods.Off{a1Off}, Copies: []string{"A"}})
	gone := wantProject(mods.ActionRemove, "pa")
	check(t, f.plan(gone), mods.Plan{Done: []mods.Want{gone}})
	gone.File = "a1.jar" // there is another version of it with the same name
	check(t, f.plan(gone), mods.Plan{Done: []mods.Want{gone}})
	off0 := newFolder().known("a0.jar.disabled", meta("a"), a("a0"))
	check(t, off0.plan(whole), mods.Plan{Removed: []mods.Off{a0Off}})
	check(t, off0.plan(gone), mods.Plan{Done: []mods.Want{gone}})
	pointed := want(mods.ActionRemove, "a0.jar.disabled")
	pointed.Project = "pa"
	check(t, f.plan(pointed), mods.Plan{Removed: []mods.Off{off("a0.jar.disabled", "A", "", mods.Asked)}})

	two := newFolder().own("x1.jar", meta("x")).own("x2.jar", with(meta("x"), func(m *mods.Meta) { m.AddsContent = new(true) })).own("y.jar", meta("y", "x"))
	check(t, two.plan(want(mods.ActionDisable, "x2.jar")), mods.Plan{Off: []mods.Off{off("x2.jar", "X", "", mods.Asked)}, Copies: []string{"X"}})
}

// The jar that a change was marked on is the one with its name; the same one with or
// without .disabled counts only if that is not there.
func TestWantsOfTheTwoFormsOfAJar(t *testing.T) {
	v1, v2 := onModrinth("a"), ver("pa", "a2", day2, game)
	marked := func(action mods.Action, file string) mods.Want {
		return mods.Want{Action: action, Project: "pa", File: file, SHA512: "sha-a.jar"}
	}
	both := newFolder().known("a.jar", meta("a"), v1).offers("a.jar", v2).own("a.jar.disabled", meta("a")).own("b.jar", meta("b", "a"))
	both.in.Jars[1].SHA512 = "sha-a.jar"
	single := func(file string) *folder {
		f := newFolder().known("a.jar", meta("a"), v1).offers("a.jar", v2)
		f.in.Jars[0].File, f.in.Jars[0].Disabled = file, strings.HasSuffix(file, ".disabled")
		return f
	}
	removed := func(file string) []mods.Off { return []mods.Off{off(file, "A", "", mods.Asked)} }
	turned := update("a.jar.disabled", v1, v2, "A")
	turned.Disabled = true
	remove, disable, enable, updated := marked(mods.ActionRemove, "a.jar.disabled"), marked(mods.ActionDisable, "a.jar.disabled"),
		marked(mods.ActionEnable, "a.jar.disabled"), marked(mods.ActionUpdate, "a.jar.disabled")

	check(t, both.plan(remove), mods.Plan{Removed: removed("a.jar.disabled")})
	check(t, both.plan(marked(mods.ActionRemove, "a.jar")), mods.Plan{Removed: removed("a.jar"), Off: []mods.Off{off("b.jar", "B", "A", mods.MissingDependency)}})
	check(t, both.plan(disable), mods.Plan{Done: []mods.Want{disable}})
	check(t, both.plan(enable), mods.Plan{Done: []mods.Want{enable}})
	check(t, both.plan(updated), mods.Plan{Updates: []mods.Update{turned}})
	check(t, both.plan(marked(mods.ActionUpdate, "a.jar")), mods.Plan{Updates: []mods.Update{update("a.jar", v1, v2, "A")}})

	check(t, single("a.jar").plan(remove), mods.Plan{Removed: removed("a.jar")})
	check(t, single("a.jar").plan(disable), mods.Plan{Off: removed("a.jar")})
	check(t, single("a.jar").plan(updated), mods.Plan{Updates: []mods.Update{update("a.jar", v1, v2, "A")}})
	check(t, single("a.jar.disabled").plan(marked(mods.ActionEnable, "a.jar")), mods.Plan{Enabled: []mods.On{{File: "a.jar.disabled", Name: "A"}}})
	other := single("a.jar.disabled").known("a-new.jar.disabled", meta("a"), v2)
	check(t, other.plan(marked(mods.ActionEnable, "a.jar")), mods.Plan{Enabled: []mods.On{{File: "a.jar.disabled", Name: "A"}}})
	// Once a disabled copy is updated, the change does not go on to the active one.
	done := newFolder().known("a.jar", meta("a"), v1).offers("a.jar", v2).known("a2.jar.disabled", meta("a"), v2).offers("a2.jar.disabled", v2)
	gone := mods.Want{Action: mods.ActionUpdate, Project: "pa", File: "a-old.jar.disabled", SHA512: "old"}
	check(t, done.plan(gone), mods.Plan{Done: []mods.Want{gone}})
}

func TestEnabling(t *testing.T) {
	a1, a2 := ver("pa", "a1", day1, "26.2"), ver("pa", "a2", day2, game)
	w := wantProject(mods.ActionEnable, "pa")
	newer := update("a.jar.disabled", a1, a2, "A")
	aOn := []mods.On{{File: "a.jar.disabled", Name: "A"}}
	folderA := func() *folder { return newFolder().known("a.jar.disabled", meta("a"), a1) }
	named2 := func(name string) mods.Version { return named(a2, name) }

	check(t, folderA().offers("a.jar.disabled", a2).plan(w), mods.Plan{Enabled: aOn, Updates: []mods.Update{newer}})
	check(t, folderA().plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.NoVersion, "")}})
	check(t, folderA().offers("a.jar.disabled", bad(a2)).plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.BadFile, "")}})
	lower := ver("pa", "a0", day2, game)
	lower.Number = "0.9"
	from := a1
	from.Number = "1.0"
	check(t, newFolder().known("a.jar.disabled", meta("a"), from).offers("a.jar.disabled", lower).plan(w),
		mods.Plan{Stale: []mods.Want{stale(w, mods.OlderVersion, "")}})
	check(t, folderA().own("b.jar", meta("b")).offers("a.jar.disabled", named2("b.jar")).plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.NameTaken, "")}})
	taken := newFolder().known("a.jar.disabled", meta("a"), ver("pa", "a1", day1, game)).own("a.jar", meta("other"))
	check(t, taken.plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.NameTaken, "")}})

	works := ver("pa", "a1", day1, game)
	check(t, newFolder().known("a.jar.disabled", meta("a"), works).offers("a.jar.disabled", a2).plan(w), mods.Plan{Enabled: aOn})

	t.Run("not on Modrinth", func(t *testing.T) {
		for _, tt := range []struct {
			game, games string
			plugins     bool
			why         mods.Reason
		}{
			{game, "~26.3", false, mods.NotOnModrinth},
			{game, "<26", false, mods.OtherGame},
			{game, "", false, mods.NotOnModrinth},
			{"26.3-rc-1", "<26", false, mods.NotOnModrinth},
			{"26w14a", "<26", false, mods.NotOnModrinth},
			{game, "1.20", true, mods.NotOnModrinth},
			{game, "26.4", true, mods.OtherGame},
			{game, "none", true, mods.NotOnModrinth},
		} {
			f := newFolder().own("own.jar.disabled", with(meta("own"), func(m *mods.Meta) { m.Games = tt.games }))
			f.in.Game, f.in.Plugins = tt.game, tt.plugins
			check(t, f.plan(want(mods.ActionEnable, "own.jar.disabled")), mods.Plan{Enabled: []mods.On{{File: "own.jar.disabled", Name: "OWN"}},
				Unchecked: []mods.Unchecked{unchecked(f.in.Jars[0], tt.why, "")}})
		}
	})
}

func onModrinth(id string, deps ...mods.Dep) mods.Version {
	return needs(ver("p"+id, id+"1", day1, game), deps...)
}

func TestEnablingBringsWhatItNeeds(t *testing.T) {
	w := wantProject(mods.ActionEnable, "pa")
	aOn := func() mods.On { return mods.On{File: "a.jar.disabled", Name: "A"} }
	t.Run("disabled, in chain", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", meta("a", "b"), onModrinth("a")).
			known("b.jar.disabled", meta("b"), onModrinth("b", required("pc"))).known("c.jar.disabled", meta("c"), onModrinth("c"))
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn(), {File: "b.jar.disabled", Name: "B", NeededBy: "A"}, {File: "c.jar.disabled", Name: "C", NeededBy: "B"}}})
	})
	t.Run("in a cycle", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", meta("a", "b"), onModrinth("a")).known("b.jar.disabled", meta("b", "a"), onModrinth("b"))
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn(), {File: "b.jar.disabled", Name: "B", NeededBy: "A"}}})
	})
	t.Run("the one of another jar will do", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", meta("a", "b"), onModrinth("a", required("pb"))).known("b.jar.disabled", meta("b"), onModrinth("b")).
			own("c.jar", with(meta("c"), func(m *mods.Meta) { m.Bundled = []mods.Meta{{ID: "b"}} }))
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn()}, Waiting: nil})
	})
	t.Run("not installed", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", meta("a", "b"), onModrinth("a", required("pb")))
		f.in.Deps["pb"] = downloadable(onModrinth("b"))
		file, _ := f.in.Deps["pb"].Primary()
		expected := mods.Plan{Enabled: []mods.On{aOn()},
			Updates: []mods.Update{{To: file, Project: "pb", Name: "pb", ToNumber: "b1.0", Version: "b1", Dependency: true}}}
		check(t, f.plan(w), expected)
		f.in.Downloaded[file.SHA512] = meta("b")
		check(t, f.plan(w), expected)
		f.in.Downloaded[file.SHA512] = meta("b", "zzz")
		expected.Missing = []mods.Conflict{{Name: "pb", With: "zzz", Certain: true}}
		check(t, f.plan(w), expected)
	})
	t.Run("not installed nor to be had", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", meta("a", "b"), onModrinth("a", required("pb")))
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn()}, Missing: []mods.Conflict{{Name: "A", With: "b", Certain: true}, {Name: "A", With: "pb"}}})
		f.own("odd.jar", mods.Meta{})
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn()}, Missing: []mods.Conflict{{Name: "A", With: "b"}, {Name: "A", With: "pb"}}, MayHave: []string{"odd.jar"}})
	})
	t.Run("not installed, and it lacks another", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", meta("a", "b"), onModrinth("a", required("pb"))).known("c.jar.disabled", meta("c"), onModrinth("c"))
		f.in.Deps["pb"] = onModrinth("b", required("pc"), required("pd"))
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn()}, Missing: []mods.Conflict{{Name: "A", With: "b", Certain: true}, {Name: "A", With: "pb"}}})
		f.in.Jars[0].Meta = meta("a")
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn()}, Missing: []mods.Conflict{{Name: "A", With: "pb"}}})
	})
	t.Run("one can be had and another cannot", func(t *testing.T) {
		for _, deps := range [][]mods.Dep{{required("pb"), required("pc")}, {required("pc"), required("pb")}} {
			for _, says := range []mods.Meta{meta("a", "b", "c"), meta("a", "b"), meta("a"), {Name: "A"}} {
				f := newFolder().known("a.jar.disabled", says, onModrinth("a", deps...))
				f.in.Deps["pb"] = downloadable(onModrinth("b"))
				for _, read := range []bool{false, true} {
					if read {
						f.in.Downloaded["sha-pb-b1.jar"] = meta("b")
					}
					got := f.plan(w)
					noted := []mods.Conflict{{Name: "A", With: "pc"}}
					if read && says.Requires["c"] != "" {
						noted = []mods.Conflict{{Name: "A", With: "c", Certain: true}, {Name: "A", With: "pc"}}
					}
					if len(got.Updates) != 1 || !slices.Equal(got.Missing, noted) {
						t.Errorf("%v of %v, read %v: Missing = %+v, want %+v, in %+v", deps, says.Requires, read, got.Missing, noted, got)
					}
				}
			}
		}
	})
	t.Run("the copy with the version that it needs goes", func(t *testing.T) {
		b1, b2 := onModrinth("b"), needs(ver("pb", "b2", day2, game), required("pc"))
		f := newFolder().known("a.jar.disabled", meta("a"), onModrinth("a", mods.Dep{Project: "pb", Version: "b2", Required: true})).
			known("b.jar", meta("b"), b1).known("b2.jar", meta("b"), b2).known("c.jar", meta("c"), onModrinth("c"))
		check(t, f.plan(w, wantProject(mods.ActionDisable, "pc")), mods.Plan{Enabled: []mods.On{aOn()}, Copies: []string{"B"},
			Off: []mods.Off{off("b2.jar", "B", "C", mods.MissingDependency), off("c.jar", "C", "", mods.Asked)}, Broken: []mods.Conflict{{Name: "A", With: "B"}}})
	})
	t.Run("only Modrinth says it", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", meta("a"), onModrinth("a", required("pb"))).known("b.jar.disabled", meta("b"), onModrinth("b"))
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn(), {File: "b.jar.disabled", Name: "B", NeededBy: "A"}}})
		f.in.Jars = f.in.Jars[:1]
		f.in.Deps["pb"] = downloadable(onModrinth("b"))
		file, _ := f.in.Deps["pb"].Primary()
		brought := mods.Plan{Enabled: []mods.On{aOn()}, Updates: []mods.Update{{To: file, Project: "pb", Name: "pb", ToNumber: "b1.0", Version: "b1", Dependency: true}}}
		check(t, f.plan(w), brought)
		f.in.Downloaded[file.SHA512] = meta("b")
		check(t, f.plan(w), brought)
		f.own("c.jar", with(meta("c"), func(m *mods.Meta) { m.Bundled = []mods.Meta{{ID: "b"}} }))
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn()}})
	})
	t.Run("disabled, in the version that it needs", func(t *testing.T) {
		b1, b2 := onModrinth("b"), ver("pb", "b2", day2, game)
		f := newFolder().known("a.jar.disabled", meta("a"), onModrinth("a", mods.Dep{Project: "pb", Version: "b2", Required: true})).
			known("b.jar.disabled", meta("b"), b1).offers("b.jar.disabled", b2)
		bOn := mods.On{File: "b.jar.disabled", Name: "B", NeededBy: "A"}
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn(), bOn}, Updates: []mods.Update{update("b.jar.disabled", b1, b2, "B")}})
		f.offers("b.jar.disabled", bad(b2))
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn(), bOn}, Broken: []mods.Conflict{{Name: "A", With: "B"}}})
	})
	t.Run("a newer version of what others have inside", func(t *testing.T) {
		b1, b2 := onModrinth("b"), ver("pb", "b2", day2, game)
		f := newFolder().known("a.jar.disabled", with(meta("a"), func(m *mods.Meta) { m.Requires["b"] = ">=2" }), onModrinth("a")).
			own("aa.jar", with(meta("aa"), func(m *mods.Meta) { m.Bundled = []mods.Meta{{ID: "b", Version: "1.0"}} })).
			known("b.jar", meta("b"), b1).offers("b.jar", b2)
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn()}, Updates: []mods.Update{update("b.jar", b1, b2, "B")}})
	})
	t.Run("a newer version of the mod itself, or else of one that has it inside", func(t *testing.T) {
		b1, b2, c1, c2 := onModrinth("b"), ver("pb", "b2", day2, game), onModrinth("aa"), ver("paa", "aa2", day2, game)
		f := newFolder().known("a.jar.disabled", with(meta("a"), func(m *mods.Meta) { m.Requires["b"] = ">=2" }), onModrinth("a")).
			known("aa.jar", with(meta("aa"), func(m *mods.Meta) { m.Bundled = []mods.Meta{{ID: "b", Version: "1.0"}} }), c1).offers("aa.jar", c2).
			known("b.jar", meta("b"), b1).offers("b.jar", b2)
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn()}, Updates: []mods.Update{update("b.jar", b1, b2, "B")}})
		f.offers("b.jar", bad(b2))
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn()}, Updates: []mods.Update{update("aa.jar", c1, c2, "AA")}})
	})
	t.Run("a new one that is not read yet is not a doubtful jar", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", meta("a"), onModrinth("a", required("pb"))).known("c.jar.disabled", meta("c", "zzz"), onModrinth("c"))
		f.in.Deps["pb"] = onModrinth("b")
		if got := f.plan(w, wantProject(mods.ActionEnable, "pc")); got.MayHave != nil || !slices.Equal(got.Missing, []mods.Conflict{{Name: "C", With: "zzz"}}) {
			t.Errorf("Build = %+v", got)
		}
	})
	t.Run("a newer version that does not help", func(t *testing.T) {
		b1, b2 := onModrinth("b"), downloadable(ver("pb", "b2", day2, game))
		b2.Number = "2.0"
		f := newFolder().known("a.jar.disabled", with(meta("a"), func(m *mods.Meta) { m.Requires["b"] = "<1" }), onModrinth("a")).
			known("b.jar", meta("b"), b1).offers("b.jar", b2)
		broken := mods.Plan{Enabled: []mods.On{aOn()}, Broken: []mods.Conflict{{Name: "A", With: "B", Certain: true}}}
		check(t, f.plan(w), broken)
		b2.Number = "summer" // not known until its file is read
		f.offers("b.jar", b2)
		check(t, f.plan(w), mods.Plan{Enabled: broken.Enabled, Updates: []mods.Update{update("b.jar", b1, b2, "B")}})
		f.in.Downloaded[b2.Files[0].SHA512] = mods.Meta{} // nor then
		if got := f.plan(w); len(got.Updates) != 1 {
			t.Errorf("Build = %+v, want b updated", got)
		}
		f.in.Downloaded[b2.Files[0].SHA512] = with(meta("b"), func(m *mods.Meta) { m.Version = "2.0.0" })
		check(t, f.plan(w), broken)
	})
	t.Run("nor to be had, with one not read yet", func(t *testing.T) {
		c1, c2 := onModrinth("c"), ver("pc", "c2", day2, game)
		f := newFolder().known("a.jar.disabled", meta("a", "b"), onModrinth("a")).known("c.jar", meta("c"), c1).offers("c.jar", c2)
		check(t, f.plan(w, wantProject(mods.ActionUpdate, "pc")), mods.Plan{Enabled: []mods.On{aOn()}, Updates: []mods.Update{update("c.jar", c1, c2, "C")},
			Missing: []mods.Conflict{{Name: "A", With: "b"}}})
	})
	t.Run("a jar that says nothing", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", mods.Meta{Name: "A"}, onModrinth("a", required("pb")))
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn()}, Missing: []mods.Conflict{{Name: "A", With: "pb"}}, MayHave: []string{"A"}})
	})
	t.Run("two that are asked for, one by the other", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", meta("a", "b"), onModrinth("a")).known("b.jar.disabled", meta("b"), onModrinth("b"))
		check(t, f.plan(w, wantProject(mods.ActionEnable, "pb")), mods.Plan{Enabled: []mods.On{aOn(), {File: "b.jar.disabled", Name: "B"}}})
	})
	t.Run("it falls with what it brought", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", meta("a", "b", "c"), onModrinth("a")).known("b.jar.disabled", meta("b"), onModrinth("b")).
			known("c.jar.disabled", meta("c"), ver("pc", "c1", day1, "26.2"))
		check(t, f.plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.MissingDependency, "C")}})
	})
	t.Run("what goes needs it in chain", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", meta("a", "b"), onModrinth("a")).own("b.jar", meta("b", "z")).own("z.jar", meta("z"))
		check(t, f.plan(w, want(mods.ActionDisable, "z.jar")), mods.Plan{Off: []mods.Off{off("b.jar", "B", "Z", mods.MissingDependency), off("z.jar", "Z", "", mods.Asked)},
			Stale: []mods.Want{stale(w, mods.MissingDependency, "B")}})
	})
	t.Run("the owner takes it away", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", meta("a", "b"), onModrinth("a")).known("b.jar", meta("b"), onModrinth("b"))
		check(t, f.plan(w, wantProject(mods.ActionDisable, "pb")),
			mods.Plan{Off: []mods.Off{off("b.jar", "B", "", mods.Asked)}, Stale: []mods.Want{stale(w, mods.MissingDependency, "B")}})
	})
	t.Run("what needed it waits", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", meta("a"), onModrinth("a")).own("b.jar.disabled", meta("b", "a")).own("c.jar.disabled", meta("c", "b")).own("d.jar.disabled", meta("d"))
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn()},
			Waiting: []mods.Off{off("b.jar.disabled", "B", "A", mods.MissingDependency), off("c.jar.disabled", "C", "B", mods.MissingDependency)}})
	})
}

func TestUpdating(t *testing.T) {
	a1, a2 := ver("pa", "a1", day1, game), ver("pa", "a2", day2, game)
	b1, b2 := ver("pb", "b1", day1, game), ver("pb", "b2", day2, game)
	w := wantProject(mods.ActionUpdate, "pa")
	base := func(next mods.Version) *folder {
		return newFolder().known("a.jar", meta("a"), a1).offers("a.jar", next).known("b.jar", meta("b"), b1).offers("b.jar", b2)
	}
	check(t, base(a1).plan(w), mods.Plan{Done: []mods.Want{w}})
	lower := ver("pa", "a0", day2, game)
	lower.Number = "0.9"
	f := base(lower)
	from := a1
	from.Number = "1.0"
	f.in.Installed["sha-a.jar"] = from
	check(t, f.plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.OlderVersion, "")}})
	check(t, newFolder().known("a.jar", meta("a"), a1).plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.NoVersion, "")}})
	own := want(mods.ActionUpdate, "own.jar")
	check(t, newFolder().own("own.jar", meta("own")).plan(own), mods.Plan{Stale: []mods.Want{stale(own, mods.NotOnModrinth, "")}})
	missing := needs(a2, required("pz"))
	check(t, base(missing).plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.UnknownDependency, "")}})

	t.Run("a disabled one stays so", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", meta("a"), a1).offers("a.jar.disabled", missing)
		u := update("a.jar.disabled", a1, missing, "A")
		u.Disabled = true
		check(t, f.plan(w), mods.Plan{Updates: []mods.Update{u}})
	})
	t.Run("what it needs is disabled", func(t *testing.T) {
		f := newFolder().known("a.jar", meta("a"), a1).offers("a.jar", needs(a2, required("pb"))).known("b.jar.disabled", meta("b"), b1)
		check(t, f.plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.MissingDependency, "B")}})
		on := wantProject(mods.ActionEnable, "pb")
		check(t, f.plan(w, on), mods.Plan{Enabled: []mods.On{{File: "b.jar.disabled", Name: "B"}}, Updates: []mods.Update{update("a.jar", a1, a2, "A")}})
	})
	t.Run("a newer one of another, by Modrinth", func(t *testing.T) {
		next := needs(a2, mods.Dep{Project: "pb", Version: "b2", Required: true})
		check(t, base(next).plan(w), mods.Plan{Updates: []mods.Update{update("a.jar", a1, a2, "A"), update("b.jar", b1, b2, "B")}})
		next = needs(a2, mods.Dep{Project: "pb", Version: "b0", Required: true}) // may be older than the installed one
		check(t, base(next).plan(w), mods.Plan{Updates: []mods.Update{update("a.jar", a1, a2, "A")}})
	})
	t.Run("a newer one of another, by the jar", func(t *testing.T) {
		next, nextB := downloadable(a2), downloadable(b2)
		f := base(next).offers("b.jar", nextB)
		f.in.Downloaded[next.Files[0].SHA512] = with(meta("a"), func(m *mods.Meta) { m.Version, m.Requires = "2.0.0", map[string]string{"b": ">=2"} })
		both := mods.Plan{Updates: []mods.Update{update("a.jar", a1, next, "A"), update("b.jar", b1, nextB, "B")}}
		check(t, f.plan(w), both)
		f.in.Downloaded[nextB.Files[0].SHA512] = with(meta("b"), func(m *mods.Meta) { m.Version = "2.0.0" })
		check(t, f.plan(w), both)
		f.in.Downloaded[nextB.Files[0].SHA512] = with(meta("b"), func(m *mods.Meta) { m.Version = "1.5.0" })
		both = mods.Plan{Updates: both.Updates[:1], Broken: []mods.Conflict{{Name: "A", With: "B", Certain: true}}}
		check(t, f.plan(w), both)
		f.own("odd.jar", mods.Meta{})
		both.Broken, both.MayHave = []mods.Conflict{{Name: "A", With: "B"}}, []string{"odd.jar"} // it may have another b inside
		check(t, f.plan(w), both)
		both.MayHave = nil
		f.in.Jars = f.in.Jars[:2]
		both.Broken = []mods.Conflict{{Name: "A", With: "B", Certain: true}}
		delete(f.in.Latest, "sha-b.jar")
		check(t, f.plan(w), mods.Plan{Updates: both.Updates[:1], Broken: both.Broken})
	})
	t.Run("another needs what it had", func(t *testing.T) {
		next := downloadable(a2)
		f := newFolder().known("a.jar", with(meta("a"), func(m *mods.Meta) { m.Provides = []string{"lib"} }), a1).offers("a.jar", next).own("c.jar", meta("c", "lib"))
		f.in.Downloaded[next.Files[0].SHA512] = meta("a")
		check(t, f.plan(w), mods.Plan{Updates: []mods.Update{update("a.jar", a1, next, "A")}, Missing: []mods.Conflict{{Name: "C", With: "lib", Certain: true}}})
	})
}

// What an update needs is brought or stops it, down to the jars that are here.
func TestUpdatingWithTheNewJars(t *testing.T) {
	a1, a2 := ver("pa", "a1", day1, game), downloadable(ver("pa", "a2", day2, game))
	w := wantProject(mods.ActionUpdate, "pa")
	base := func(says mods.Meta) *folder {
		f := newFolder().known("a.jar", meta("a"), a1).offers("a.jar", a2)
		f.in.Downloaded[a2.Files[0].SHA512] = says
		return f
	}
	updated := []mods.Update{update("a.jar", a1, a2, "A")}
	check(t, base(meta("a", "b")).own("b.jar.disabled", meta("b")).plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.MissingDependency, "B")}})
	check(t, base(meta("a", "b")).own("b.jar.disabled", meta("b")).own("odd.jar", mods.Meta{}).plan(w),
		mods.Plan{Stale: []mods.Want{stale(w, mods.MissingDependency, "B")}, MayHave: []string{"odd.jar"}})
	check(t, base(with(meta("a"), func(m *mods.Meta) { m.Games = "<26" })).plan(w),
		mods.Plan{Updates: updated, Unchecked: []mods.Unchecked{unchecked(jarWith("a.jar", meta("a")), mods.OtherGame, "")}})
	check(t, base(with(meta("a"), func(m *mods.Meta) { m.Breaks = map[string]string{"c": "1.x"} })).own("c.jar", meta("c")).plan(w),
		mods.Plan{Updates: updated, Broken: []mods.Conflict{{Name: "A", With: "C", Certain: true}}})

	next := needs(a2, required("pb"))
	f := newFolder().known("a.jar", meta("a"), a1).offers("a.jar", next)
	f.in.Names = map[string]string{"pb": "Bee"}
	check(t, f.plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.MissingDependency, "Bee")}})
	f.in.Deps["pb"] = bad(onModrinth("b"))
	check(t, f.plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.BadFile, "Bee")}})
	f.in.Deps["pb"] = named(onModrinth("b"), "a.jar")
	check(t, f.plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.MissingDependency, "Bee")}})

	pinned := needs(a2, mods.Dep{Project: "pb", Version: "b2", Required: true})
	f = newFolder().known("a.jar", meta("a"), a1).offers("a.jar", pinned).known("b.jar", meta("b"), onModrinth("b")).offers("b.jar", bad(ver("pb", "b2", day2, game)))
	check(t, f.plan(w), mods.Plan{Updates: updated, Broken: []mods.Conflict{{Name: "A", With: "B"}}})
}

func jarWith(file string, m mods.Meta) mods.Jar {
	j := jar(file, "sha-"+file)
	j.Meta = m
	return j
}

func TestBroken(t *testing.T) {
	breaks := func(rng string) mods.Meta {
		return with(meta("a"), func(m *mods.Meta) { m.Breaks = map[string]string{"b": rng} })
	}
	on, aOn := want(mods.ActionEnable, "a.jar.disabled"), mods.On{File: "a.jar.disabled", Name: "A"}
	for name, tt := range map[string]struct {
		a, b mods.Meta
		want []mods.Conflict
	}{
		"in the range":      {breaks("<2"), meta("b"), []mods.Conflict{{Name: "A", With: "B", Certain: true}}},
		"out of the range":  {breaks(">=2"), meta("b"), nil},
		"range unread":      {breaks("?"), meta("b"), []mods.Conflict{{Name: "A", With: "B"}}},
		"version unread":    {breaks("<2"), with(meta("b"), func(m *mods.Meta) { m.Version = "summer" }), []mods.Conflict{{Name: "A", With: "B"}}},
		"version not said":  {breaks("*"), with(meta("b"), func(m *mods.Meta) { m.Version = "" }), []mods.Conflict{{Name: "A", With: "B"}}},
		"the other says it": {meta("a"), with(meta("b"), func(m *mods.Meta) { m.Breaks = map[string]string{"a": "1.x"} }), []mods.Conflict{{Name: "B", With: "A", Certain: true}}},
		"inside another": {breaks("<2"), with(meta("c"), func(m *mods.Meta) { m.Bundled = []mods.Meta{{ID: "b", Version: "1.1"}} }),
			[]mods.Conflict{{Name: "A", With: "C", Certain: true}}},
		"the game":          {with(meta("a"), func(m *mods.Meta) { m.Breaks = map[string]string{"minecraft": ">=26.3"} }), meta("b"), []mods.Conflict{{Name: "A", With: "Minecraft", Certain: true}}},
		"only the client's": {breaks("<2"), with(meta("b"), func(m *mods.Meta) { m.ClientOnly = true }), nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFolder().own("a.jar.disabled", tt.a).own("b.jar", tt.b)
			got := f.plan(on)
			if !reflect.DeepEqual(got.Broken, tt.want) || !reflect.DeepEqual(got.Enabled, []mods.On{aOn}) {
				t.Errorf("Broken = %+v, want %+v, with %+v", got.Broken, tt.want, got)
			}
		})
	}
	t.Run("there before", func(t *testing.T) {
		f := newFolder().own("a.jar", breaks("<2")).own("b.jar", meta("b")).own("c.jar", meta("c"))
		check(t, f.plan(want(mods.ActionDisable, "c.jar")), mods.Plan{Off: []mods.Off{off("c.jar", "C", "", mods.Asked)}})
	})
	t.Run("a test version of the game", func(t *testing.T) {
		f := newFolder().own("a.jar.disabled", with(meta("a"), func(m *mods.Meta) { m.Breaks = map[string]string{"minecraft": "*"} }))
		f.in.Game = "26.3-rc-1"
		if got := f.plan(on); got.Broken != nil {
			t.Errorf("Broken = %+v", got.Broken)
		}
	})
	t.Run("by Modrinth", func(t *testing.T) {
		a := onModrinth("a", mods.Dep{Project: "pb", Incompatible: true})
		f := newFolder().known("a.jar.disabled", meta("a"), a).known("b.jar", meta("b"), onModrinth("b"))
		check(t, f.plan(on), mods.Plan{Enabled: []mods.On{aOn}, Broken: []mods.Conflict{{Name: "A", With: "B"}}})
		f = newFolder().known("a.jar.disabled", breaks(">=2"), a).known("b.jar", meta("b"), onModrinth("b"))
		check(t, f.plan(on), mods.Plan{Enabled: []mods.On{aOn}})
		f = newFolder().known("a.jar.disabled", breaks("<2"), a).known("b.jar", meta("b"), onModrinth("b"))
		check(t, f.plan(on), mods.Plan{Enabled: []mods.On{aOn}, Broken: []mods.Conflict{{Name: "A", With: "B", Certain: true}}})
	})
}

func TestWantsThatNoLongerApply(t *testing.T) {
	f := newFolder().own("on.jar", meta("on")).own("off.jar.disabled", meta("off")).known("p.jar", meta("p"), onModrinth("p"))
	other := func(action mods.Action, file string) mods.Want {
		return mods.Want{Action: action, File: file, SHA512: "x"}
	}
	renamed := mods.Want{Action: mods.ActionRemove, File: "old.jar", SHA512: "sha-on.jar"}
	byHand := mods.Want{Action: mods.ActionDisable, File: "off.jar", SHA512: "sha-off.jar.disabled"}
	for name, tt := range map[string]struct {
		w    mods.Want
		done bool
		why  mods.Reason
	}{
		"on already":        {want(mods.ActionEnable, "on.jar"), true, ""},
		"off already":       {want(mods.ActionDisable, "off.jar.disabled"), true, ""},
		"turned off since":  {byHand, true, ""},
		"project on":        {wantProject(mods.ActionEnable, "pp"), true, ""},
		"deleted already":   {other(mods.ActionRemove, "gone.jar"), true, ""},
		"project deleted":   {wantProject(mods.ActionRemove, "pz"), true, ""},
		"renamed":           {renamed, false, mods.Changed},
		"gone":              {other(mods.ActionDisable, "gone.jar"), false, mods.Gone},
		"another file":      {other(mods.ActionRemove, "on.jar"), false, mods.Changed},
		"project gone":      {wantProject(mods.ActionUpdate, "pz"), false, mods.Gone},
		"of a newer mcsctl": {want("dance", "on.jar"), false, mods.UnknownAction},
	} {
		expected := mods.Plan{Stale: []mods.Want{stale(tt.w, tt.why, "")}}
		if tt.done {
			expected = mods.Plan{Done: []mods.Want{tt.w}}
		}
		t.Run(name, func(t *testing.T) { check(t, f.plan(tt.w), expected) })
	}
}

func TestTheLastWantOfAModCounts(t *testing.T) {
	f := newFolder().known("a.jar", meta("a"), onModrinth("a"))
	byFile := want(mods.ActionRemove, "a.jar") // marked before it was known on Modrinth
	check(t, f.plan(byFile, wantProject(mods.ActionDisable, "pa")), mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.Asked)}})
	check(t, f.plan(wantProject(mods.ActionDisable, "pa"), byFile), mods.Plan{Removed: []mods.Off{off("a.jar", "A", "", mods.Asked)}})
	unknown := newFolder().own("a.jar", meta("a")) // as when Modrinth does not know it any more
	byProject := want(mods.ActionDisable, "a.jar")
	byProject.Project = "pa"
	check(t, unknown.plan(byFile, byProject), mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.Asked)}})
	check(t, f.plan(wantProject(mods.ActionDisable, "pa"), wantProject(mods.ActionEnable, "pa")), mods.Plan{Done: []mods.Want{wantProject(mods.ActionEnable, "pa")}})
}

func TestWantsInAnyOrder(t *testing.T) {
	x2 := named(ver("px", "x2", day2, game), "same.jar")
	y2 := named(ver("py", "y2", day2, game), "same.jar")
	f := newFolder().known("x.jar", meta("x"), onModrinth("x")).offers("x.jar", x2).known("y.jar", meta("y"), onModrinth("y")).offers("y.jar", y2).
		own("a.jar", meta("a")).own("b.jar", meta("b", "a")).own("c.jar.disabled", meta("c", "b")).own("d.jar.disabled", meta("d", "e")).
		own("e.jar.disabled", meta("e")).own("e2.jar.disabled", meta("e")).own("f.jar", meta("f"))
	wants := []mods.Want{wantProject(mods.ActionUpdate, "px"), wantProject(mods.ActionUpdate, "py"), want(mods.ActionDisable, "a.jar"),
		want(mods.ActionEnable, "c.jar.disabled"), want(mods.ActionEnable, "d.jar.disabled"), want(mods.ActionRemove, "f.jar")}
	first := f.plan(wants...)
	if len(first.Stale) != 2 || len(first.Updates) != 1 || len(first.Enabled) != 2 {
		t.Fatalf("Build = %+v", first)
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 50 {
		r.Shuffle(len(wants), func(i, j int) { wants[i], wants[j] = wants[j], wants[i] })
		r.Shuffle(len(f.in.Jars), func(i, j int) { f.in.Jars[i], f.in.Jars[j] = f.in.Jars[j], f.in.Jars[i] })
		if got := f.plan(wants...); !reflect.DeepEqual(got, first) {
			t.Fatalf("Build =\n%+v\nwant\n%+v", got, first)
		}
	}
}

// A change marked on a jar that somebody renamed or replaced is for the copies that are as
// it was, active or disabled: it is not done while one of them stays as it is.
func TestWantsOfARenamedJar(t *testing.T) {
	v1, v2 := onModrinth("a"), ver("pa", "a2", day2, game)
	marked := func(action mods.Action, file, sha string) mods.Want {
		return mods.Want{Action: action, Project: "pa", File: file, SHA512: sha}
	}
	renamed := newFolder().known("f.jar.disabled", meta("a"), v1).offers("f.jar.disabled", v2).known("f-new.jar", meta("a"), v2).offers("f-new.jar", v2)
	disable, updated := marked(mods.ActionDisable, "f.jar", "sha-f.jar.disabled"), marked(mods.ActionUpdate, "f.jar", "sha-f.jar.disabled")
	check(t, renamed.plan(disable), mods.Plan{Off: []mods.Off{off("f-new.jar", "A", "", mods.Asked)}})
	check(t, renamed.plan(updated), mods.Plan{Done: []mods.Want{updated}}) // the one that is on is the newest

	old := newFolder().known("d.jar", meta("a"), v1).offers("d.jar", v2).known("d2.jar.disabled", meta("a"), v2).offers("d2.jar.disabled", v2)
	check(t, old.plan(marked(mods.ActionUpdate, "gone.jar", "gone")), mods.Plan{Updates: []mods.Update{update("d.jar", v1, v2, "A")}})

	// Turned on by hand, and another copy is off: it is still the one that was marked.
	on := newFolder().known("e.jar", meta("a"), v1).offers("e.jar", v2).known("e2.jar.disabled", meta("a"), v2).offers("e2.jar.disabled", v2)
	check(t, on.plan(marked(mods.ActionUpdate, "e.jar.disabled", "sha-e.jar")), mods.Plan{Updates: []mods.Update{update("e.jar", v1, v2, "A")}})
	check(t, on.plan(marked(mods.ActionDisable, "e.jar.disabled", "sha-e.jar")), mods.Plan{Off: []mods.Off{off("e.jar", "A", "", mods.Asked)}})
	gone := marked(mods.ActionDisable, "gone.jar.disabled", "gone")
	check(t, on.plan(gone), mods.Plan{Done: []mods.Want{gone}})
}

// b is enabled as it is, and then raised for c to a version that no longer needs what
// cannot be had.
func TestMissingIsOfTheVersionThatStays(t *testing.T) {
	b1, b2 := needs(ver("pb", "b1", day1, game), required("pg")), ver("pb", "b2", day2, game)
	b2.Number = "2.0.0"
	c := needs(ver("pc", "c1", day1, game), mods.Dep{Project: "pb", Version: "b2", Required: true})
	f := newFolder().known("b.jar.disabled", meta("b"), b1).offers("b.jar.disabled", b2).known("c.jar.disabled", meta("c"), c)
	p := f.plan(wantProject(mods.ActionEnable, "pb"), wantProject(mods.ActionEnable, "pc"))
	if len(p.Enabled) != 2 || len(p.Updates) != 1 || p.Missing != nil {
		t.Errorf("%+v", p)
	}
	p = f.plan(wantProject(mods.ActionEnable, "pb"))
	if len(p.Missing) != 1 || p.Missing[0].Certain {
		t.Errorf("as it is: %+v", p.Missing)
	}
}

// b 1 needs the new f, which needs the new b, which no longer needs f. f is turned off with
// d, that only its new version needs: it should stay as it is.
func TestRaisedForAVersionThatIsNotUsed(t *testing.T) {
	t.Skip("known: only not raising f would leave b 1 on with an f that it cannot use; it is b that has to be raised, and first")
	requires := func(id, version string, ranges map[string]string) mods.Meta {
		return with(meta(id), func(m *mods.Meta) { m.Version, m.Requires = version, ranges })
	}
	second := func(id string) mods.Version {
		v := ver("p"+id, id+"2", day2, game)
		v.Number = "2.0.0"
		return downloadable(v)
	}
	b2, f2 := second("b"), second("f")
	f := newFolder().known("b.jar.disabled", requires("b", "1.0.0", map[string]string{"f": ">=2"}), onModrinth("b")).offers("b.jar.disabled", b2).
		own("d.jar", meta("d", "g")).known("f.jar", meta("f"), onModrinth("f")).offers("f.jar", f2).own("g.jar", meta("g"))
	f.in.Downloaded[b2.Files[0].SHA512] = requires("b", "2.0.0", nil)
	f.in.Downloaded[f2.Files[0].SHA512] = requires("f", "2.0.0", map[string]string{"b": ">=2", "d": "*"})
	p := f.plan(want(mods.ActionEnable, "b.jar.disabled"), want(mods.ActionRemove, "g.jar"))
	if !reflect.DeepEqual(p.Off, []mods.Off{off("d.jar", "D", "G", mods.MissingDependency)}) || len(p.Enabled) != 1 || p.Broken != nil || p.Stale != nil {
		t.Errorf("%+v", p)
	}
}

// Fabric API is one jar with its modules inside: turning it off turns off what needs it or
// only one of its modules, unless another jar has that module too.
func TestDisablingFabricAPI(t *testing.T) {
	fabric := scanJar(t, nesting("fabric-api", `,"name":"Fabric API"`, nesting("fabric-api-base", ""), nesting("fabric-networking-api-v1", "")))
	folder := func() *folder {
		return newFolder().own("fabric-api.jar", fabric).own("a.jar", meta("a", "fabric-api")).own("b.jar", meta("b", "fabric-api-base")).own("c.jar", meta("c"))
	}
	apiOff, aOff := off("fabric-api.jar", "Fabric API", "", mods.Asked), off("a.jar", "A", "Fabric API", mods.MissingDependency)
	check(t, folder().plan(want(mods.ActionDisable, "fabric-api.jar")),
		mods.Plan{Off: []mods.Off{aOff, off("b.jar", "B", "Fabric API", mods.MissingDependency), apiOff}})

	d := scanJar(t, nesting("d", `,"name":"D"`, nesting("fabric-api-base", "")))
	check(t, folder().own("d.jar", d).plan(want(mods.ActionDisable, "fabric-api.jar")), mods.Plan{Off: []mods.Off{aOff, apiOff}})
}

func TestEnableAndUpdateOneMod(t *testing.T) {
	x1, x2 := onModrinth("x"), ver("px", "x2", day2, game)
	f := newFolder().known("x.jar.disabled", meta("x"), x1).offers("x.jar.disabled", x2)
	on, up := want(mods.ActionEnable, "x.jar.disabled"), want(mods.ActionUpdate, "x.jar.disabled")
	expected := mods.Plan{Enabled: []mods.On{{File: "x.jar.disabled", Name: "X"}}, Updates: []mods.Update{update("x.jar.disabled", x1, x2, "X")}}
	check(t, f.plan(up, on), expected)
	check(t, f.plan(on, up), expected)
}

func TestDisableAndUpdateOneMod(t *testing.T) {
	x1, x2 := onModrinth("x"), ver("px", "x2", day2, game)
	f := newFolder().known("x.jar", meta("x"), x1).offers("x.jar", x2)
	u := update("x.jar", x1, x2, "X")
	u.Disabled = true
	check(t, f.plan(want(mods.ActionDisable, "x.jar"), want(mods.ActionUpdate, "x.jar")), mods.Plan{Updates: []mods.Update{u}})
}

func TestTwoMarksOneStale(t *testing.T) {
	f := newFolder().known("x.jar", meta("x"), onModrinth("x"))
	up := want(mods.ActionUpdate, "x.jar")
	check(t, f.plan(up, want(mods.ActionDisable, "x.jar")),
		mods.Plan{Off: []mods.Off{off("x.jar", "X", "", mods.Asked)}, Stale: []mods.Want{stale(up, mods.NoVersion, "")}})
}

func TestRemoveDropsTheUpdate(t *testing.T) {
	f := newFolder().known("x.jar", meta("x"), onModrinth("x")).offers("x.jar", ver("px", "x2", day2, game))
	removed := mods.Plan{Removed: []mods.Off{off("x.jar", "X", "", mods.Asked)}}
	check(t, f.plan(want(mods.ActionRemove, "x.jar"), want(mods.ActionUpdate, "x.jar")), removed)
	check(t, f.plan(want(mods.ActionUpdate, "x.jar"), want(mods.ActionRemove, "x.jar")), removed)
}

// picks makes vs the versions that wants may name.
func (f *folder) picks(vs ...mods.Version) *folder {
	if f.in.Picked == nil {
		f.in.Picked = map[string]mods.Version{}
	}
	for _, v := range vs {
		f.in.Picked[v.ID] = v
	}
	return f
}

// uploads makes js the jars that the owner sent.
func (f *folder) uploads(js ...mods.Jar) *folder {
	if f.in.Uploads == nil {
		f.in.Uploads = map[string]mods.Jar{}
	}
	for _, j := range js {
		f.in.Uploads[j.SHA512] = j
	}
	return f
}

func addOf(v mods.Version) mods.Want {
	return mods.Want{Action: mods.ActionAdd, Project: v.Project, Version: v.ID}
}

func addUpload(j mods.Jar) mods.Want {
	return mods.Want{Action: mods.ActionAdd, File: j.File, SHA512: j.SHA512}
}

// fresh is the new jar of v, which the owner adds or a mod needs.
func fresh(v mods.Version, name string, added bool) mods.Update {
	f, _ := v.Primary()
	return mods.Update{To: f, Project: v.Project, Name: name, ToNumber: v.Number, Version: v.ID, Added: added, Dependency: !added}
}

func TestAddBringsRequiredDependencies(t *testing.T) {
	a, b := needs(onModrinth("a"), required("pb"), mods.Dep{Project: "pd"}), onModrinth("b")
	f := newFolder().picks(a)
	f.in.Deps["pb"], f.in.Deps["pd"] = b, onModrinth("d")
	f.in.Names = map[string]string{"pa": "A", "pb": "B", "pd": "D"}
	check(t, f.plan(addOf(a)), mods.Plan{Updates: []mods.Update{needing(fresh(a, "A", true), "pb"), fresh(b, "B", false)}})
}

func TestAddEnablesDisabledDependency(t *testing.T) {
	a := needs(onModrinth("a"), required("pb"))
	f := newFolder().known("b.jar.disabled", meta("b"), onModrinth("b")).picks(a)
	f.in.Names = map[string]string{"pa": "A"}
	check(t, f.plan(addOf(a)), mods.Plan{Updates: []mods.Update{fresh(a, "A", true)},
		Enabled: []mods.On{{File: "b.jar.disabled", Name: "B", NeededBy: "A"}}})
}

func TestAddInstalled(t *testing.T) {
	a1, a2 := onModrinth("a"), ver("pa", "a2", day2, game)
	f := newFolder().known("a.jar", meta("a"), a1).picks(a1, a2)
	same := addOf(a1)
	got := f.plan(same)
	check(t, got, mods.Plan{Done: []mods.Want{same}})
	if !got.Empty() {
		t.Error("adding what is there changes something")
	}
	check(t, f.plan(addOf(a2)), mods.Plan{Updates: []mods.Update{update("a.jar", a1, a2, "A")}})
	off := newFolder().known("a.jar.disabled", meta("a"), a1).picks(a1, a2)
	for _, w := range []mods.Want{addOf(a1), addOf(a2)} {
		check(t, off.plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.AlreadyOff, "")}})
	}
}

func TestAddNotForGame(t *testing.T) {
	for _, tt := range []struct {
		v   mods.Version
		why mods.Reason
	}{
		{ver("pa", "a1", day1, "26.2"), mods.NoVersion},
		{bad(onModrinth("a")), mods.BadFile},
	} {
		w := addOf(tt.v)
		check(t, newFolder().picks(tt.v).plan(w), mods.Plan{Stale: []mods.Want{stale(w, tt.why, "")}})
	}
	missing := mods.Want{Action: mods.ActionAdd, Project: "pa", Version: "none"}
	check(t, newFolder().plan(missing), mods.Plan{Stale: []mods.Want{stale(missing, mods.NoVersion, "")}})
}

func TestUpdateToChosenOlder(t *testing.T) {
	from, to := ver("pa", "a3", day2, game), ver("pa", "a2", day1, game)
	from.Number, to.Number = "3.0", "2.0"
	f := newFolder().known("a.jar", meta("a"), from).offers("a.jar", from).picks(to)
	w := mods.Want{Action: mods.ActionUpdate, Project: "pa", File: "a.jar", SHA512: "sha-a.jar", Version: "a2"}
	down := update("a.jar", from, to, "A")
	down.Older = true
	check(t, f.plan(w), mods.Plan{Updates: []mods.Update{down}})

	own := want(mods.ActionUpdate, "own.jar")
	own.Version = "a2"
	check(t, newFolder().own("own.jar", meta("own")).picks(to).plan(own), mods.Plan{Stale: []mods.Want{stale(own, mods.NotOnModrinth, "")}})

	other := w
	other.Version = "z1"
	check(t, f.picks(ver("pz", "z1", day2, game)).plan(other), mods.Plan{Stale: []mods.Want{stale(other, mods.Changed, "")}})
}

func TestAddUploadReplacesSameID(t *testing.T) {
	up := mods.Jar{File: "foo-2.jar", SHA512: "sha-up", Size: 10, Meta: with(meta("foo"), func(m *mods.Meta) { m.Name, m.Version = "Foo Mod", "2.0.0" })}
	to := mods.File{Name: "foo-2.jar", SHA512: "sha-up", Size: 10, Primary: true}
	f := newFolder().own("foo-1.jar", meta("foo")).uploads(up)
	check(t, f.plan(addUpload(up)), mods.Plan{Updates: []mods.Update{{Jar: "foo-1.jar", To: to, Name: "Foo Mod", ToNumber: "2.0.0", Added: true}}})

	check(t, newFolder().uploads(up).plan(addUpload(up)), mods.Plan{Updates: []mods.Update{{To: to, Name: "Foo Mod", ToNumber: "2.0.0", Added: true}}})
	there := newFolder().own("foo-2.jar", up.Meta)
	there.in.Jars[0].SHA512 = up.SHA512
	check(t, there.uploads(up).plan(addUpload(up)), mods.Plan{Done: []mods.Want{addUpload(up)}})
}

func TestAddUploadNameTaken(t *testing.T) {
	up := mods.Jar{File: "bar.jar", SHA512: "sha-up", Meta: meta("foo")}
	w := addUpload(up)
	check(t, newFolder().own("bar.jar", meta("bar")).uploads(up).plan(w), mods.Plan{Stale: []mods.Want{stale(w, mods.NameTaken, "")}})
	check(t, newFolder().own("foo.jar", meta("foo")).own("bar.jar", meta("bar")).uploads(up).plan(w),
		mods.Plan{Stale: []mods.Want{stale(w, mods.NameTaken, "")}})
}

func TestAddWhatAnotherAddNeeds(t *testing.T) {
	a, b := needs(onModrinth("a"), required("pb")), onModrinth("b")
	f := newFolder().picks(a, b)
	f.in.Deps["pb"] = b
	f.in.Names = map[string]string{"pa": "A", "pb": "B"}
	check(t, f.plan(addOf(a), addOf(b)), mods.Plan{Updates: []mods.Update{needing(fresh(a, "A", true), "pb"), fresh(b, "B", true)}})
}

// The version that the owner adds wins over the one another add would bring, whatever the ids.
func TestAddChosenDependencyWinsInAnyOrder(t *testing.T) {
	b1, b2 := onModrinth("b"), ver("pb", "b2", day2, game)
	for _, id := range []string{"a", "z"} {
		a := needs(onModrinth(id), required("pb"))
		f := newFolder().picks(a, b1)
		f.in.Deps["pb"] = b2
		f.in.Names = map[string]string{a.Project: "A", "pb": "B"}
		updates := []mods.Update{needing(fresh(a, "A", true), "pb"), fresh(b1, "B", true)}
		slices.SortFunc(updates, func(x, y mods.Update) int { return strings.Compare(x.To.Name, y.To.Name) })
		check(t, f.plan(addOf(a), addOf(b1)), mods.Plan{Updates: updates})
		check(t, f.plan(addOf(b1), addOf(a)), mods.Plan{Updates: updates})
	}
}

// An add and an update of an installed mod both choose its version: the later one wins.
func TestAddAndUpdateOfOneMod(t *testing.T) {
	a1, a2, a3 := onModrinth("a"), ver("pa", "a2", day2, game), ver("pa", "a3", day2.AddDate(0, 0, 1), game)
	f := newFolder().known("a.jar", meta("a"), a1).picks(a2, a3)
	up := mods.Want{Action: mods.ActionUpdate, Project: "pa", File: "a.jar", SHA512: "sha-a.jar", Version: "a3"}
	check(t, f.plan(addOf(a2), up), mods.Plan{Updates: []mods.Update{update("a.jar", a1, a3, "A")}})
	check(t, f.plan(up, addOf(a2)), mods.Plan{Updates: []mods.Update{update("a.jar", a1, a2, "A")}})
}

// One jar sent and one from Modrinth with the same id would stop the server.
func TestAddUploadAndModrinthOfOneID(t *testing.T) {
	up := mods.Jar{File: "foo-custom.jar", SHA512: "sha-up", Meta: with(meta("foo"), func(m *mods.Meta) { m.Name = "Foo Mod" })}
	foo := downloadable(ver("pfoo", "foo1", day1, game))
	f := newFolder().uploads(up).picks(foo)
	f.in.Downloaded[foo.Files[0].SHA512] = meta("foo")
	added := mods.Update{To: mods.File{Name: up.File, SHA512: up.SHA512, Primary: true}, Name: "Foo Mod", ToNumber: "1.0.0", Added: true}
	check(t, f.plan(addOf(foo), addUpload(up)), mods.Plan{Updates: []mods.Update{added}, Stale: []mods.Want{stale(addOf(foo), mods.Changed, "Foo Mod")}})
}

func TestAddOtherCases(t *testing.T) {
	a := needs(onModrinth("a"), required("pb"))
	b := onModrinth("b")
	up := mods.Jar{File: "foo-2.jar", SHA512: "sha-up", Meta: meta("foo")}
	plugin := mods.Jar{File: "Lib-2.jar", SHA512: "sha-lib", Meta: mods.Meta{ID: "My Lib", Name: "My Lib"}}
	for name, tt := range map[string]struct {
		f     *folder
		wants []mods.Want
		plan  mods.Plan
	}{
		"its dependency is disabled by the owner": {newFolder().known("b.jar", meta("b"), b).picks(a),
			[]mods.Want{wantProject(mods.ActionDisable, "pb"), addOf(a)},
			mods.Plan{Off: []mods.Off{off("b.jar", "B", "", mods.Asked)}, Stale: []mods.Want{stale(addOf(a), mods.MissingDependency, "B")}}},
		"a new version, whose dependency is off": {newFolder().known("a.jar", meta("a"), onModrinth("a")).known("b.jar.disabled", meta("b"), b).
			picks(needs(ver("pa", "a2", day2, game), required("pb"))), []mods.Want{{Action: mods.ActionAdd, Project: "pa", Version: "a2"}},
			mods.Plan{Stale: []mods.Want{stale(mods.Want{Action: mods.ActionAdd, Project: "pa", Version: "a2"}, mods.MissingDependency, "B")}}},
		"an upload whose copy is off": {newFolder().own("foo-1.jar.disabled", meta("foo")).uploads(up), []mods.Want{addUpload(up)},
			mods.Plan{Stale: []mods.Want{stale(addUpload(up), mods.AlreadyOff, "")}}},
		"an upload that is gone": {newFolder(), []mods.Want{addUpload(up)}, mods.Plan{Stale: []mods.Want{stale(addUpload(up), mods.Gone, "")}}},
		"a version of another project": {newFolder().picks(b), []mods.Want{{Action: mods.ActionAdd, Project: "pa", Version: "b1"}},
			mods.Plan{Stale: []mods.Want{stale(mods.Want{Action: mods.ActionAdd, Project: "pa", Version: "b1"}, mods.Changed, "")}}},
		"a file name that is taken": {newFolder().own("pb-b1.jar", meta("x")).picks(b), []mods.Want{addOf(b)},
			mods.Plan{Stale: []mods.Want{stale(addOf(b), mods.NameTaken, "")}}},
	} {
		t.Run(name, func(t *testing.T) {
			tt.f.in.Names = map[string]string{"pa": "A", "pb": "B"}
			check(t, tt.f.plan(tt.wants...), tt.plan)
		})
	}
	t.Run("a plugin by its name", func(t *testing.T) {
		f := newFolder().own("Lib-1.jar", mods.Meta{ID: "My_Lib", Name: "My Lib"}).uploads(plugin)
		f.in.Plugins = true
		to := mods.File{Name: "Lib-2.jar", SHA512: "sha-lib", Primary: true}
		check(t, f.plan(addUpload(plugin)), mods.Plan{Updates: []mods.Update{{Jar: "Lib-1.jar", To: to, Name: "My Lib", Added: true}}})
	})
}

// An add or update is not said to be done, or dropped, when another change of the plan undoes it.
func TestAddAgainstOtherChanges(t *testing.T) {
	up := func(id string) mods.Jar { return mods.Jar{File: id + "-2.jar", SHA512: "sha-up", Meta: meta(id)} }
	t.Run("an upload over a jar another change is for", func(t *testing.T) {
		f := newFolder().known("e.jar", meta("e"), onModrinth("e")).uploads(up("e"))
		on := wantProject(mods.ActionEnable, "pe")
		check(t, f.plan(on, addUpload(up("e"))), mods.Plan{Done: []mods.Want{on}, Stale: []mods.Want{stale(addUpload(up("e")), mods.Changed, "")}})
	})
	t.Run("an update of a jar an upload replaces", func(t *testing.T) {
		d1 := onModrinth("d")
		f := newFolder().known("d.jar", meta("d"), d1).uploads(up("d")).picks(d1)
		w := mods.Want{Action: mods.ActionUpdate, Project: "pd", File: "d.jar", SHA512: "sha-d.jar", Version: "d1"}
		replaced := mods.Update{Jar: "d.jar", To: mods.File{Name: "d-2.jar", SHA512: "sha-up", Primary: true}, Name: "D", FromNumber: d1.Number, ToNumber: "1.0.0", Added: true}
		check(t, f.plan(w, addUpload(up("d"))), mods.Plan{Updates: []mods.Update{replaced}, Stale: []mods.Want{stale(w, mods.Changed, "")}})
	})
	t.Run("an add of the version that another change moves from", func(t *testing.T) {
		f1, f2 := onModrinth("f"), ver("pf", "f2", day2, game)
		a := needs(onModrinth("a"), mods.Dep{Project: "pf", Version: "f2", Required: true})
		f := newFolder().known("a.jar.disabled", meta("a"), a).known("f.jar", meta("f"), f1).offers("f.jar", f2).picks(f1)
		check(t, f.plan(wantProject(mods.ActionEnable, "pa"), addOf(f1)), mods.Plan{Enabled: []mods.On{{File: "a.jar.disabled", Name: "A"}},
			Updates: []mods.Update{update("f.jar", f1, f2, "F")}, Stale: []mods.Want{stale(addOf(f1), mods.Changed, "")}})
	})
	t.Run("an add that is there, whose dependency goes", func(t *testing.T) {
		a := needs(onModrinth("a"), required("pb"))
		f := newFolder().known("a.jar", meta("a"), a).known("b.jar", meta("b"), onModrinth("b")).picks(a)
		gone := mods.Want{Action: mods.ActionRemove, Project: "pb"}
		check(t, f.plan(gone, addOf(a)), mods.Plan{Off: []mods.Off{off("a.jar", "A", "B", mods.MissingDependency)},
			Removed: []mods.Off{off("b.jar", "B", "", mods.Asked)}, Stale: []mods.Want{stale(addOf(a), mods.MissingDependency, "B")}})
	})
}
