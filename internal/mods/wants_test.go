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
	t.Run("by Modrinth, but another may have it", func(t *testing.T) {
		f := newFolder().known("a.jar", meta("a"), onModrinth("a")).known("b.jar", meta("b"), onModrinth("b", required("pa"))).own("e.jar", mods.Meta{})
		aOff := []mods.Off{off("a.jar", "A", "", mods.Asked)}
		check(t, f.plan(wantProject(mods.ActionDisable, "pa")), mods.Plan{Off: aOff, Missing: []mods.Conflict{{Name: "B", With: "A"}}})
		f.in.Jars[2].Meta = with(meta("e"), func(m *mods.Meta) { m.Bundled = []mods.Meta{{ID: "a"}} })
		check(t, f.plan(wantProject(mods.ActionDisable, "pa")), mods.Plan{Off: aOff})
	})
	t.Run("another has it inside", func(t *testing.T) {
		f := chain().own("e.jar", with(meta("e"), func(m *mods.Meta) { m.Bundled = []mods.Meta{{ID: "a", Version: "1"}} }))
		check(t, f.plan(want(mods.ActionDisable, "a.jar")), mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.Asked)}})
	})
	t.Run("it was inside", func(t *testing.T) {
		f := newFolder().own("a.jar", with(meta("a"), func(m *mods.Meta) { m.Bundled = []mods.Meta{{ID: "lib", Version: "1"}} })).own("b.jar", meta("b", "lib"))
		check(t, f.plan(want(mods.ActionDisable, "a.jar")), mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.Asked), bOff}})
	})
	for name, m := range map[string]mods.Meta{"a jar that nobody can identify": {}, "a jar read in part": with(meta("e"), func(m *mods.Meta) { m.Partial = true })} {
		t.Run(name, func(t *testing.T) {
			check(t, chain().own("e.jar", m).plan(want(mods.ActionDisable, "a.jar")),
				mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.Asked)}, Missing: []mods.Conflict{{Name: "B", With: "A"}}})
		})
	}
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
	check(t, f.plan(wantProject(mods.ActionRemove, "pa")), mods.Plan{Off: []mods.Off{bOff},
		Removed: []mods.Off{off("a1.jar", "A", "", mods.Asked), off("a2.jar", "A", "", mods.Asked)}, Lost: []string{"A"}, Copies: []string{"A"}})
	pointed := want(mods.ActionRemove, "a0.jar.disabled")
	pointed.Project = "pa"
	check(t, f.plan(pointed), mods.Plan{Removed: []mods.Off{off("a0.jar.disabled", "A", "", mods.Asked)}})

	two := newFolder().own("x1.jar", meta("x")).own("x2.jar", with(meta("x"), func(m *mods.Meta) { m.AddsContent = new(true) })).own("y.jar", meta("y", "x"))
	check(t, two.plan(want(mods.ActionDisable, "x2.jar")), mods.Plan{Off: []mods.Off{off("x2.jar", "X", "", mods.Asked)}, Copies: []string{"X"}})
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
	aOn := func(needs ...string) mods.On { return mods.On{File: "a.jar.disabled", Name: "A", Needs: needs} }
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
		expected := mods.Plan{Enabled: []mods.On{aOn("pb")},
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
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn()}, Missing: []mods.Conflict{{Name: "A", With: "b", Certain: true}}})
		f.own("odd.jar", mods.Meta{})
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn()}, Missing: []mods.Conflict{{Name: "A", With: "b"}}})
	})
	t.Run("nor to be had, with one not read yet", func(t *testing.T) {
		c1, c2 := onModrinth("c"), ver("pc", "c2", day2, game)
		f := newFolder().known("a.jar.disabled", meta("a", "b"), onModrinth("a")).known("c.jar", meta("c"), c1).offers("c.jar", c2)
		check(t, f.plan(w, wantProject(mods.ActionUpdate, "pc")), mods.Plan{Enabled: []mods.On{aOn()}, Updates: []mods.Update{update("c.jar", c1, c2, "C")},
			Missing: []mods.Conflict{{Name: "A", With: "b"}}})
	})
	t.Run("a jar that says nothing", func(t *testing.T) {
		f := newFolder().known("a.jar.disabled", mods.Meta{Name: "A"}, onModrinth("a", required("pb")))
		check(t, f.plan(w), mods.Plan{Enabled: []mods.On{aOn()}, Missing: []mods.Conflict{{Name: "A", With: "pb"}}})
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
		both.Broken = []mods.Conflict{{Name: "A", With: "B", Certain: true}}
		check(t, f.plan(w), both)
		f.own("odd.jar", mods.Meta{})
		both.Broken = []mods.Conflict{{Name: "A", With: "B"}} // the odd one may have another b inside
		check(t, f.plan(w), both)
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
		mods.Plan{Updates: updated, Missing: []mods.Conflict{{Name: "A", With: "b"}}})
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

// TestWantsOfAnyFolder makes plans of random folders: they do not depend on the order,
// write only free names, turn nothing on by themselves and keep nothing of a stale change.
func TestWantsOfAnyFolder(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	actions := []mods.Action{mods.ActionEnable, mods.ActionDisable, mods.ActionRemove, mods.ActionUpdate}
	ids := strings.Split("abcdefgh", "")
	some := func() string { return ids[r.IntN(len(ids))] }
	version := func(id, v string, day int) mods.Version {
		out := ver("p"+id, v, day0.AddDate(0, 0, day), []string{game, "26.2"}[r.IntN(5)/4])
		if r.IntN(3) == 0 {
			out.Deps = []mods.Dep{{Project: "p" + some(), Required: r.IntN(4) > 0, Incompatible: r.IntN(4) == 0}}
		}
		return downloadable(named(out, []string{id, some()}[r.IntN(4)/3]+v+".jar"))
	}
	says := func(id string) mods.Meta {
		m := meta(id)
		if r.IntN(2) == 0 {
			m.Requires[some()] = []string{"*", ">=2", "?"}[r.IntN(3)]
		}
		if r.IntN(4) == 0 {
			m.Breaks = map[string]string{some(): "<2"}
		}
		if r.IntN(6) == 0 {
			m.Bundled = []mods.Meta{{ID: some(), Version: "1.0"}}
		}
		m.Partial, m.ClientOnly = r.IntN(20) == 0, r.IntN(12) == 0
		return m
	}
	var wantsDone, wantsStale int
	for range 3000 {
		f := newFolder()
		var wants []mods.Want
		for _, id := range ids {
			file := id + ".jar" + []string{"", "", ".disabled"}[r.IntN(3)]
			next := version(id, "2", 2)
			switch r.IntN(6) {
			case 0:
				f.in.Deps["p"+id] = version(id, "1", 1)
				continue
			case 1:
				f.own(file, says(id))
			default:
				f.known(file, says(id), version(id, "1", 1)).offers(file, next)
			}
			if r.IntN(2) == 0 {
				f.in.Downloaded[next.Files[0].SHA512] = says(id)
			}
			if r.IntN(2) == 0 {
				wants = append(wants, want(actions[r.IntN(4)], file))
			}
		}
		if len(wants) == 0 {
			continue
		}
		got := f.plan(wants...)
		wantsDone, wantsStale = wantsDone+len(wants)-len(got.Stale), wantsStale+len(got.Stale)

		taken := map[string]bool{}
		for _, j := range f.in.Jars {
			taken[j.File] = true
		}
		write := func(name, own string) {
			if name != own && taken[name] {
				t.Fatalf("%s is written twice in %+v", name, got)
			}
			taken[name] = true
		}
		for _, o := range got.Off {
			write(o.File+".disabled", "")
		}
		for _, u := range got.Updates {
			if u.Disabled {
				write(u.To.Name+".disabled", u.Jar)
			} else {
				write(u.To.Name, u.Jar)
			}
		}
		for _, on := range got.Enabled {
			if !slices.ContainsFunc(got.Updates, func(u mods.Update) bool { return u.Jar == on.File }) {
				write(strings.TrimSuffix(on.File, ".disabled"), "")
			}
			if on.NeededBy == "" && !slices.Contains(wants, want(mods.ActionEnable, on.File)) {
				t.Fatalf("%s is enabled by itself in %+v", on.File, got)
			}
		}

		left := slices.DeleteFunc(slices.Clone(wants), func(w mods.Want) bool {
			return slices.ContainsFunc(got.Stale, func(s mods.Want) bool { return s.File == w.File })
		})
		if len(left) > 0 {
			without := got
			without.Stale = nil
			check(t, f.plan(left...), without)
		}
		r.Shuffle(len(wants), func(i, j int) { wants[i], wants[j] = wants[j], wants[i] })
		r.Shuffle(len(f.in.Jars), func(i, j int) { f.in.Jars[i], f.in.Jars[j] = f.in.Jars[j], f.in.Jars[i] })
		check(t, f.plan(wants...), got)
		if t.Failed() {
			return
		}
	}
	if wantsDone < 1000 || wantsStale < 1000 {
		t.Errorf("%d changes done and %d stale: the folders are not varied", wantsDone, wantsStale)
	}
}
