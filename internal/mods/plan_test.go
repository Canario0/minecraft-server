// SPDX-License-Identifier: GPL-3.0-only

package mods_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/mods"
)

var (
	day0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	day1 = day0.AddDate(0, 0, 1)
	day2 = day0.AddDate(0, 0, 2)
)

// ver is version id of project, published on day for games, with file project-id.jar.
func ver(project, id string, day time.Time, games ...string) mods.Version {
	return mods.Version{ID: id, Project: project, Number: id + ".0", Published: day, Games: games,
		Files: []mods.File{{Name: project + "-" + id + ".jar", Primary: true}}}
}

func needs(v mods.Version, deps ...mods.Dep) mods.Version {
	v.Deps = deps
	return v
}

// bad is v with a file that cannot be downloaded safely.
func bad(v mods.Version) mods.Version {
	v.BadFile = true
	return v
}

func named(v mods.Version, file string) mods.Version {
	v.Files = []mods.File{{Name: file, Primary: true}}
	return v
}

func jar(file, sha string) mods.Jar {
	return mods.Jar{File: file, SHA512: sha, Disabled: strings.HasSuffix(file, ".disabled")}
}

func withID(j mods.Jar, id string) mods.Jar {
	j.Meta.ID = id
	return j
}

func off(file, name, needs string, why mods.Reason) mods.Off {
	return mods.Off{File: file, Name: name, Needs: needs, Why: why}
}

func unchecked(j mods.Jar, why mods.Reason, needs string) mods.Unchecked {
	return mods.Unchecked{Jar: j, Why: why, Needs: needs}
}

// needing is u, which needs the new dependencies of projects.
func needing(u mods.Update, projects ...string) mods.Update {
	u.Needs = projects
	return u
}

func update(file string, from, to mods.Version, name string) mods.Update {
	f, _ := to.Primary()
	return mods.Update{Jar: file, To: f, Project: to.Project, Name: name,
		FromNumber: from.Number, ToNumber: to.Number, Version: to.ID}
}

func TestBuild(t *testing.T) {
	names := map[string]string{"lith": "Lithium", "perms": "LuckPerms", "sod": "Sodium", "pa": "A", "pb": "B", "pz": "Z", "x": "X"}
	lith := jar("lithium.jar", "l1")
	v1 := ver("lith", "v1", day1, "26.3")
	v2 := ver("lith", "v2", day2, "26.3")
	perms := ver("perms", "p1", day1, "26.3")
	disabled := jar("lithium.jar.disabled", "l1")

	reenable := update("lithium.jar.disabled", ver("lith", "v1", day1, "26.2"), ver("lith", "v0", day0, "26.3"), "Lithium")
	reenable.Reenable, reenable.Older = true, true
	lower := update("lithium.jar", v1, ver("lith", "v0", day0, "26.2"), "Lithium")
	lower.Older = true
	owner := update("lithium.jar.disabled", v1, v2, "Lithium")
	owner.Disabled = true
	dependency := mods.Update{To: perms.Files[0], Project: "perms", Name: "LuckPerms", ToNumber: "p1.0", Version: "p1", Dependency: true}
	byVersion := needs(v2, mods.Dep{Version: "s1", Required: true})
	asIs := mods.Update{Jar: "lithium.jar.disabled", Project: "lith", Name: "Lithium", FromNumber: "v1.0", ToNumber: "v1.0", Version: "v1", Reenable: true}
	aAsIs := mods.Update{Jar: "a.jar.disabled", Project: "pa", Name: "A", FromNumber: "a1.0", ToNumber: "a1.0", Version: "a1", Reenable: true}

	cChain := jar("c.jar", "")
	cChain.Meta = mods.Meta{ID: "cmod", Name: "C", Requires: map[string]string{"bmod": "*", "minecraft": "*", "fabricloader": "*"}}
	bChain := jar("b.jar", "b1")
	bChain.Meta = mods.Meta{ID: "bmod", Name: "b"}

	tests := []struct {
		name string
		in   mods.Input
		want mods.Plan
	}{
		{"same game, newer", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": v2}},
			mods.Plan{Updates: []mods.Update{update("lithium.jar", v1, v2, "Lithium")}}},
		{"same game, same version", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": v1}}, mods.Plan{}},
		{"same game, older", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": ver("lith", "v0", day0, "26.3")}}, mods.Plan{}},
		{"installed date unknown", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": ver("lith", "v1", time.Time{}, "26.3")}, Latest: map[string]mods.Version{"l1": v2}}, mods.Plan{}},
		{"same game, latest of another project", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": ver("sod", "s2", day2, "26.3")}}, mods.Plan{}},
		{"same game, other game", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": ver("lith", "v2", day2, "26.2")}}, mods.Plan{}},
		{"version change, other game", mods.Input{Game: "26.4", Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": v2}},
			mods.Plan{Off: []mods.Off{off("lithium.jar", "Lithium", "", mods.NoVersion)}}},
		{"version change, newer for target", mods.Input{Game: "26.4", Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": ver("lith", "v2", day2, "26.4")}},
			mods.Plan{Updates: []mods.Update{update("lithium.jar", v1, ver("lith", "v2", day2, "26.4"), "Lithium")}}},
		{"version change, older for target", mods.Input{Game: "26.2", Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": ver("lith", "v0", day0, "26.2")}},
			mods.Plan{Updates: []mods.Update{lower}}},
		{"version change, installed already lists target", mods.Input{Game: "26.2",
			Jars:      []mods.Jar{jar("a.jar", "a1"), lith},
			Installed: map[string]mods.Version{"l1": ver("lith", "v1", day1, "26.2", "26.3"), "a1": ver("pa", "a1", day1, "26.2", "26.3")},
			Latest:    map[string]mods.Version{"l1": ver("lith", "v0", day0, "26.2")}}, mods.Plan{}},
		{"version change, no version", mods.Input{Game: "26.4", Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}},
			mods.Plan{Off: []mods.Off{off("lithium.jar", "Lithium", "", mods.NoVersion)}}},
		{"dependent chain", mods.Input{Game: "26.4", Jars: []mods.Jar{jar("a.jar", "a1"), bChain, cChain},
			Installed: map[string]mods.Version{"a1": ver("pa", "a1", day1, "26.3"), "b1": ver("pb", "b1", day1, "26.3")},
			Latest:    map[string]mods.Version{"b1": needs(ver("pb", "b2", day2, "26.4"), mods.Dep{Project: "pa", Required: true})}},
			mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.NoVersion), off("b.jar", "B", "A", mods.MissingDependency), off("c.jar", "C", "B", mods.MissingDependency)}}},
		{"off by file", mods.Input{Game: "26.4", Jars: []mods.Jar{jar("b.jar", "b1"), jar("z.jar", "z1")},
			Installed: map[string]mods.Version{"b1": ver("pb", "b1", day1, "26.3"), "z1": ver("pz", "z1", day1, "26.3")},
			Latest:    map[string]mods.Version{"b1": needs(ver("pb", "b2", day2, "26.4"), mods.Dep{Project: "pz", Required: true})}},
			mods.Plan{Off: []mods.Off{off("b.jar", "B", "Z", mods.MissingDependency), off("z.jar", "Z", "", mods.NoVersion)}}},
		{"new dependency", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": needs(v2, mods.Dep{Project: "perms", Required: true})},
			Deps: map[string]mods.Version{"perms": perms}},
			mods.Plan{Updates: []mods.Update{needing(update("lithium.jar", v1, v2, "Lithium"), "perms"), dependency}}},
		{"new dependency of a dependency", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": needs(v2, mods.Dep{Project: "sod", Required: true})},
			Deps: map[string]mods.Version{"sod": needs(ver("sod", "s1", day1, "26.3"), mods.Dep{Project: "perms", Required: true}), "perms": perms}},
			mods.Plan{Updates: []mods.Update{needing(update("lithium.jar", v1, v2, "Lithium"), "sod", "perms"), dependency,
				{To: mods.File{Name: "sod-s1.jar", Primary: true}, Project: "sod", Name: "Sodium", ToNumber: "s1.0", Version: "s1", Dependency: true}}}},
		{"dependency without version", mods.Input{Game: "26.4", Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1},
			Latest:    map[string]mods.Version{"l1": needs(ver("lith", "v2", day2, "26.4"), mods.Dep{Project: "perms", Required: true})}},
			mods.Plan{Off: []mods.Off{off("lithium.jar", "Lithium", "LuckPerms", mods.MissingDependency)}}},
		{"same game, dependency without version", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": needs(v2, mods.Dep{Project: "perms", Required: true})}},
			mods.Plan{Unchecked: []mods.Unchecked{unchecked(lith, mods.MissingDependency, "LuckPerms")}}},
		{"dependency without a title", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": needs(v2, mods.Dep{Project: "gone", Required: true})}},
			mods.Plan{Unchecked: []mods.Unchecked{unchecked(lith, mods.UnknownDependency, "")}}},
		{"dependency the owner disabled", mods.Input{Jars: []mods.Jar{lith, jar("perms.jar.disabled", "p1")},
			Installed: map[string]mods.Version{"l1": v1, "p1": perms}, Latest: map[string]mods.Version{"l1": needs(v2, mods.Dep{Project: "perms", Required: true})},
			Deps: map[string]mods.Version{"perms": ver("perms", "p2", day2, "26.3")}},
			mods.Plan{Unchecked: []mods.Unchecked{unchecked(lith, mods.MissingDependency, "LuckPerms")}}},
		{"dependency of itself", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": needs(v2, mods.Dep{Project: "perms", Required: true})},
			Deps: map[string]mods.Version{"perms": needs(perms, mods.Dep{Project: "perms", Required: true})}},
			mods.Plan{Updates: []mods.Update{needing(update("lithium.jar", v1, v2, "Lithium"), "perms"), dependency}}},
		{"dependency cycle", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": needs(v2, mods.Dep{Project: "perms", Required: true})},
			Deps: map[string]mods.Version{"perms": needs(perms, mods.Dep{Project: "sod", Required: true}),
				"sod": needs(ver("sod", "s1", day1, "26.3"), mods.Dep{Project: "perms", Required: true})}},
			mods.Plan{Updates: []mods.Update{needing(update("lithium.jar", v1, v2, "Lithium"), "perms", "sod"),
				{To: perms.Files[0], Project: "perms", Name: "LuckPerms", ToNumber: "p1.0", Version: "p1", Dependency: true},
				{To: mods.File{Name: "sod-s1.jar", Primary: true}, Project: "sod", Name: "Sodium", ToNumber: "s1.0", Version: "s1", Dependency: true}}}},
		{"dependency by version, installed", mods.Input{Jars: []mods.Jar{lith, jar("sodium.jar", "s1")},
			Installed: map[string]mods.Version{"l1": v1, "s1": ver("sod", "s1", day1, "26.3")}, Latest: map[string]mods.Version{"l1": byVersion}},
			mods.Plan{Updates: []mods.Update{update("lithium.jar", v1, byVersion, "Lithium")}}},
		{"dependency by version, unknown", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": byVersion}},
			mods.Plan{Unchecked: []mods.Unchecked{unchecked(lith, mods.UnknownDependency, "")}}},
		{"version change, dependency by version, unknown", mods.Input{Game: "26.4", Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": needs(ver("lith", "v2", day2, "26.4"), mods.Dep{Version: "s1", Required: true})}},
			mods.Plan{Off: []mods.Off{off("lithium.jar", "Lithium", "", mods.UnknownDependency)}}},
		{"not on Modrinth", mods.Input{Game: "26.4", Jars: []mods.Jar{jar("own.jar", "o1"), jar("other.jar.disabled", "o2"), jar("broken.jar", "")}},
			mods.Plan{Unchecked: []mods.Unchecked{unchecked(jar("broken.jar", ""), mods.NotOnModrinth, ""), unchecked(jar("own.jar", "o1"), mods.NotOnModrinth, "")}}},
		{"owner disabled", mods.Input{Jars: []mods.Jar{disabled},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": v2}},
			mods.Plan{Updates: []mods.Update{owner}}},
		{"owner disabled, version change, no version", mods.Input{Game: "26.4", Jars: []mods.Jar{disabled},
			Installed: map[string]mods.Version{"l1": v1}}, mods.Plan{}},
		{"by change, now has a version", mods.Input{Jars: []mods.Jar{disabled}, ByChange: []string{"lithium.jar"},
			Installed: map[string]mods.Version{"l1": ver("lith", "v1", day1, "26.2")}, Latest: map[string]mods.Version{"l1": ver("lith", "v0", day0, "26.3")}},
			mods.Plan{Updates: []mods.Update{reenable}}},
		{"by change, back on its game", mods.Input{Game: "26.3", Jars: []mods.Jar{disabled}, ByChange: []string{"lithium.jar"},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": v1}},
			mods.Plan{Updates: []mods.Update{asIs}}},
		{"by change, still on its game", mods.Input{Jars: []mods.Jar{disabled}, ByChange: []string{"lithium.jar"},
			Installed: map[string]mods.Version{"l1": v1}},
			mods.Plan{Updates: []mods.Update{asIs}}},
		{"by change, back with what it needs", mods.Input{Jars: []mods.Jar{jar("a.jar.disabled", "a1"), disabled}, ByChange: []string{"a.jar", "lithium.jar"},
			Installed: map[string]mods.Version{"a1": ver("pa", "a1", day1, "26.3"), "l1": needs(v1, mods.Dep{Project: "pa", Required: true})}},
			mods.Plan{Updates: []mods.Update{aAsIs, {Jar: "lithium.jar.disabled", Project: "lith", Name: "Lithium", FromNumber: "v1.0", ToNumber: "v1.0", Version: "v1", Reenable: true}}}},
		{"by change, back but its name is taken", mods.Input{Jars: []mods.Jar{jar("lithium.jar", "s1"), disabled}, ByChange: []string{"lithium.jar"},
			Installed: map[string]mods.Version{"l1": v1, "s1": ver("sod", "s1", day1, "26.3")}},
			mods.Plan{Unchecked: []mods.Unchecked{unchecked(disabled, mods.NameTaken, "")}}},
		{"by change, but the owner has a newer copy in use", mods.Input{Jars: []mods.Jar{jar("lithium.jar", "l2"), disabled}, ByChange: []string{"lithium.jar"},
			Installed: map[string]mods.Version{"l1": v1, "l2": v2}}, mods.Plan{}},
		{"by change, newer blocked", mods.Input{Game: "26.3", Jars: []mods.Jar{disabled}, ByChange: []string{"lithium.jar"},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": needs(v2, mods.Dep{Project: "perms", Required: true})}},
			mods.Plan{Updates: []mods.Update{asIs}}},
		{"by change, same game, newer blocked", mods.Input{Jars: []mods.Jar{disabled}, ByChange: []string{"lithium.jar"},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": needs(v2, mods.Dep{Version: "zz", Required: true})}},
			mods.Plan{Updates: []mods.Update{asIs}}},
		{"by change, newer name taken", mods.Input{Jars: []mods.Jar{disabled, jar("x.jar", "x1")}, ByChange: []string{"lithium.jar"},
			Installed: map[string]mods.Version{"l1": v1, "x1": ver("x", "x1", day1, "26.3")}, Latest: map[string]mods.Version{"l1": named(v2, "x.jar")}},
			mods.Plan{Updates: []mods.Update{asIs}}},
		{"by change, needs what the owner disabled", mods.Input{Jars: []mods.Jar{disabled, jar("perms.jar.disabled", "p1")}, ByChange: []string{"lithium.jar"},
			Installed: map[string]mods.Version{"l1": needs(v1, mods.Dep{Project: "perms", Required: true}), "p1": perms}},
			mods.Plan{Unchecked: []mods.Unchecked{unchecked(disabled, mods.MissingDependency, "LuckPerms")}}},
		{"by change, back but incompatible", mods.Input{Jars: []mods.Jar{disabled, jar("sodium.jar", "s1")}, ByChange: []string{"lithium.jar"},
			Installed: map[string]mods.Version{"l1": needs(v1, mods.Dep{Project: "sod", Incompatible: true}), "s1": ver("sod", "s1", day1, "26.3")}},
			mods.Plan{Updates: []mods.Update{asIs}, Conflicts: []string{"Sodium"}}},
		{"by change, no version", mods.Input{Jars: []mods.Jar{disabled}, ByChange: []string{"lithium.jar"},
			Installed: map[string]mods.Version{"l1": ver("lith", "v1", day1, "26.2")}}, mods.Plan{}},
		{"by change, needs a mod that stays off", mods.Input{Jars: []mods.Jar{jar("a.jar.disabled", "a1"), disabled}, ByChange: []string{"a.jar", "lithium.jar"},
			Installed: map[string]mods.Version{"a1": ver("pa", "a1", day1, "26.2"), "l1": ver("lith", "v1", day1, "26.2")},
			Latest:    map[string]mods.Version{"l1": needs(ver("lith", "v0", day0, "26.3"), mods.Dep{Project: "pa", Required: true})}}, mods.Plan{Unchecked: []mods.Unchecked{unchecked(disabled, mods.MissingDependency, "A")}}},
		{"name taken", mods.Input{Jars: []mods.Jar{jar("a.jar", "a1"), jar("b.jar", "b1")},
			Installed: map[string]mods.Version{"a1": ver("pa", "a1", day1, "26.3"), "b1": ver("pb", "b1", day1, "26.3")},
			Latest:    map[string]mods.Version{"a1": named(ver("pa", "a2", day2, "26.3"), "b.jar")}},
			mods.Plan{Unchecked: []mods.Unchecked{unchecked(jar("a.jar", "a1"), mods.NameTaken, "")}}},
		{"version change, name taken", mods.Input{Game: "26.4", Jars: []mods.Jar{jar("a.jar", "a1"), jar("b.jar", "b1")},
			Installed: map[string]mods.Version{"a1": ver("pa", "a1", day1, "26.3"), "b1": ver("pb", "b1", day1, "26.3", "26.4")},
			Latest:    map[string]mods.Version{"a1": named(ver("pa", "a2", day2, "26.4"), "b.jar")}},
			mods.Plan{Off: []mods.Off{off("a.jar", "A", "", mods.NameTaken)}}},
		{"both forms", mods.Input{Jars: []mods.Jar{jar("x.jar", "x1"), jar("x.jar.disabled", "x0")}, ByChange: []string{"x.jar"},
			Installed: map[string]mods.Version{"x1": ver("x", "x1", day1, "26.3"), "x0": ver("x", "x0", day0, "26.2")},
			Latest:    map[string]mods.Version{"x1": named(ver("x", "x2", day2, "26.3"), "x.jar"), "x0": named(ver("x", "x2", day2, "26.3"), "x.jar")}},
			mods.Plan{Updates: []mods.Update{update("x.jar", ver("x", "x1", day1), named(ver("x", "x2", day2), "x.jar"), "X")},
				Unchecked: []mods.Unchecked{unchecked(jar("x.jar.disabled", "x0"), mods.NameTaken, "")}}},
		{"same game, bad file", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": bad(v1)}, Latest: map[string]mods.Version{"l1": bad(v2)}},
			mods.Plan{Unchecked: []mods.Unchecked{unchecked(lith, mods.BadFile, "")}}},
		{"version change, bad file", mods.Input{Game: "26.4", Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": bad(ver("lith", "v2", day2, "26.4"))}},
			mods.Plan{Unchecked: []mods.Unchecked{unchecked(lith, mods.BadFile, "")}}},
		{"version change, dependency with a bad file", mods.Input{Game: "26.4", Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1},
			Latest:    map[string]mods.Version{"l1": needs(ver("lith", "v2", day2, "26.4"), mods.Dep{Project: "perms", Required: true})},
			Deps:      map[string]mods.Version{"perms": bad(ver("perms", "p2", day2, "26.4"))}},
			mods.Plan{Unchecked: []mods.Unchecked{unchecked(lith, mods.BadFile, "LuckPerms")}}},
		{"old copy turned off by the owner", mods.Input{Jars: []mods.Jar{jar("a-old.jar.disabled", "a0"), jar("a.jar", "a1")},
			Installed: map[string]mods.Version{"a0": ver("pa", "a0", day0, "26.3"), "a1": ver("pa", "a1", day1, "26.3")},
			Latest:    map[string]mods.Version{"a0": ver("pa", "a2", day2, "26.3"), "a1": ver("pa", "a2", day2, "26.3")}},
			mods.Plan{Updates: []mods.Update{update("a.jar", ver("pa", "a1", day1), ver("pa", "a2", day2), "A")},
				Unchecked: []mods.Unchecked{unchecked(jar("a-old.jar.disabled", "a0"), mods.NameTaken, "")}}},
		{"two new dependencies with one file name", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1},
			Latest:    map[string]mods.Version{"l1": needs(v2, mods.Dep{Project: "perms", Required: true}, mods.Dep{Project: "sod", Required: true})},
			Deps:      map[string]mods.Version{"perms": named(perms, "lib.jar"), "sod": named(ver("sod", "s1", day1, "26.3"), "lib.jar")}},
			mods.Plan{Unchecked: []mods.Unchecked{unchecked(lith, mods.MissingDependency, "Sodium")}}},
		{"new dependencies of two mods with one file name", mods.Input{Jars: []mods.Jar{jar("a.jar", "a1"), jar("b.jar", "b1")},
			Installed: map[string]mods.Version{"a1": ver("pa", "a1", day1, "26.3"), "b1": ver("pb", "b1", day1, "26.3")},
			Latest: map[string]mods.Version{"a1": needs(ver("pa", "a2", day2, "26.3"), mods.Dep{Project: "perms", Required: true}),
				"b1": needs(ver("pb", "b2", day2, "26.3"), mods.Dep{Project: "sod", Required: true})},
			Deps: map[string]mods.Version{"perms": perms, "sod": named(ver("sod", "s1", day1, "26.3"), perms.Files[0].Name)}},
			mods.Plan{Updates: []mods.Update{needing(update("a.jar", ver("pa", "a1", day1), ver("pa", "a2", day2), "A"), "perms"), dependency},
				Unchecked: []mods.Unchecked{unchecked(jar("b.jar", "b1"), mods.MissingDependency, "Sodium")}}},
		{"by change, but another copy is in use, first", mods.Input{Jars: []mods.Jar{jar("a-old.jar.disabled", "a0"), jar("a.jar", "a1")}, ByChange: []string{"a-old.jar"},
			Installed: map[string]mods.Version{"a0": ver("pa", "a0", day0, "26.3"), "a1": ver("pa", "a1", day1, "26.3")},
			Latest:    map[string]mods.Version{"a0": ver("pa", "a2", day2, "26.3"), "a1": ver("pa", "a2", day2, "26.3")}},
			mods.Plan{Updates: []mods.Update{update("a.jar", ver("pa", "a1", day1), ver("pa", "a2", day2), "A")},
				Unchecked: []mods.Unchecked{unchecked(jar("a-old.jar.disabled", "a0"), mods.NameTaken, "")}}},
		{"by change, but another copy is in use, last", mods.Input{Jars: []mods.Jar{jar("a.jar", "a1"), jar("z-old.jar.disabled", "a0")}, ByChange: []string{"z-old.jar"},
			Installed: map[string]mods.Version{"a0": ver("pa", "a0", day0, "26.3"), "a1": ver("pa", "a1", day1, "26.3")},
			Latest:    map[string]mods.Version{"a0": ver("pa", "a2", day2, "26.3"), "a1": ver("pa", "a2", day2, "26.3")}},
			mods.Plan{Updates: []mods.Update{update("a.jar", ver("pa", "a1", day1), ver("pa", "a2", day2), "A")},
				Unchecked: []mods.Unchecked{unchecked(jar("z-old.jar.disabled", "a0"), mods.NameTaken, "")}}},
		{"version change, by change, but another copy is in use, first", mods.Input{Game: "26.4", Jars: []mods.Jar{jar("a-old.jar.disabled", "a0"), jar("a.jar", "a1")}, ByChange: []string{"a-old.jar"},
			Installed: map[string]mods.Version{"a0": ver("pa", "a0", day0, "26.4"), "a1": ver("pa", "a1", day1, "26.3")},
			Latest:    map[string]mods.Version{"a0": ver("pa", "a2", day2, "26.4"), "a1": ver("pa", "a2", day2, "26.4")}},
			mods.Plan{Updates: []mods.Update{update("a.jar", ver("pa", "a1", day1), ver("pa", "a2", day2), "A")},
				Unchecked: []mods.Unchecked{unchecked(jar("a-old.jar.disabled", "a0"), mods.NameTaken, "")}}},
		{"version change, by change, but another copy is in use, last", mods.Input{Game: "26.4", Jars: []mods.Jar{jar("a.jar", "a1"), jar("z-old.jar.disabled", "a0")}, ByChange: []string{"z-old.jar"},
			Installed: map[string]mods.Version{"a0": ver("pa", "a0", day0, "26.4"), "a1": ver("pa", "a1", day1, "26.3")},
			Latest:    map[string]mods.Version{"a0": ver("pa", "a2", day2, "26.4"), "a1": ver("pa", "a2", day2, "26.4")}},
			mods.Plan{Updates: []mods.Update{update("a.jar", ver("pa", "a1", day1), ver("pa", "a2", day2), "A")},
				Unchecked: []mods.Unchecked{unchecked(jar("z-old.jar.disabled", "a0"), mods.NameTaken, "")}}},
		{"by change, but a copy that is not on Modrinth is in use", mods.Input{Jars: []mods.Jar{withID(jar("a.jar", "own"), "amod"), withID(jar("z-old.jar.disabled", "a0"), "amod")}, ByChange: []string{"z-old.jar"},
			Installed: map[string]mods.Version{"a0": ver("pa", "a0", day0, "26.3")}},
			mods.Plan{Unchecked: []mods.Unchecked{unchecked(withID(jar("a.jar", "own"), "amod"), mods.NotOnModrinth, "")}}},
		{"a mod in use takes its file before one turned off by a change", mods.Input{Jars: []mods.Jar{jar("a.jar.disabled", "a1"), jar("b.jar", "b1")}, ByChange: []string{"a.jar"},
			Installed: map[string]mods.Version{"a1": ver("pa", "a1", day1, "26.2"), "b1": ver("pb", "b1", day1, "26.3")},
			Latest:    map[string]mods.Version{"a1": named(ver("pa", "a2", day2, "26.3"), "x.jar"), "b1": named(ver("pb", "b2", day2, "26.3"), "x.jar")}},
			mods.Plan{Updates: []mods.Update{update("b.jar", ver("pb", "b1", day1), named(ver("pb", "b2", day2), "x.jar"), "B")},
				Unchecked: []mods.Unchecked{unchecked(jar("a.jar.disabled", "a1"), mods.NameTaken, "")}}},
		{"incompatible", mods.Input{Jars: []mods.Jar{lith, jar("sodium.jar", "s1")},
			Installed: map[string]mods.Version{"l1": v1, "s1": ver("sod", "s1", day1, "26.3")},
			Latest:    map[string]mods.Version{"l1": needs(v2, mods.Dep{Project: "sod", Incompatible: true})}},
			mods.Plan{Updates: []mods.Update{update("lithium.jar", v1, v2, "Lithium")}, Conflicts: []string{"Sodium"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.in.Game == "" {
				tt.in.Game, tt.in.Same = "26.3", true
			}
			tt.in.Names = names
			if got := mods.Build(tt.in); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Build =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
}

func plugin(t *testing.T, file, sha, text string) mods.Jar {
	t.Helper()
	j := jar(file, sha)
	j.Meta = scanned(t, map[string][]byte{"plugin.yml": []byte(text)})
	return j
}

// What a plugin provides, and names as Bukkit reads them, count for those that need it.
func TestBuildPluginsByWhatTheyProvide(t *testing.T) {
	shop := plugin(t, "shop.jar", "s1", "name: Shop\ndepend: [Vault]")
	economy := plugin(t, "economy.jar", "e1", "name: Economy\nprovides: [Vault]")
	coins := plugin(t, "coins.jar", "c1", "name: Coins\nprovides: [Vault]")
	lib := plugin(t, "lib.jar", "e1", "name: My Lib")
	menu := plugin(t, "menu.jar", "s1", "name: Menu\ndepend: [My_Lib]")
	installed := map[string]mods.Version{"s1": ver("shop", "s1", day1, "26.4"), "e1": ver("eco", "e1", day1, "26.3"), "c1": ver("coins", "c1", day1, "26.4")}
	for name, tt := range map[string]struct {
		jars []mods.Jar
		want []mods.Off
	}{
		"goes":          {[]mods.Jar{shop, economy}, []mods.Off{off("economy.jar", "Economy", "", mods.NoVersion), off("shop.jar", "Shop", "Economy", mods.MissingDependency)}},
		"another stays": {[]mods.Jar{shop, economy, coins}, []mods.Off{off("economy.jar", "Economy", "", mods.NoVersion)}},
		"spaces":        {[]mods.Jar{lib, menu}, []mods.Off{off("lib.jar", "My Lib", "", mods.NoVersion), off("menu.jar", "Menu", "My Lib", mods.MissingDependency)}},
	} {
		if got := mods.Build(mods.Input{Game: "26.4", Jars: tt.jars, Installed: installed}); !reflect.DeepEqual(got, mods.Plan{Off: tt.want}) {
			t.Errorf("%s: %+v, want %+v off", name, got, tt.want)
		}
	}
}

// A server does not load the mods that are only for the client: they turn nothing off,
// nothing turns them off, and they bring and stand in for nothing.
func TestBuildClientOnlyMods(t *testing.T) {
	mod := func(file, sha, id string, requires ...string) mods.Jar {
		j := withID(jar(file, sha), id)
		j.Meta.Requires = map[string]string{}
		for _, r := range requires {
			j.Meta.Requires[r] = "*"
		}
		return j
	}
	client := func(j mods.Jar) mods.Jar {
		j.Meta.ClientOnly = true
		return j
	}
	onHud := mods.Dep{Project: "hud", Required: true}
	hud, core := mod("hud.jar", "h1", "hud"), mod("core.jar", "c1", "core", "hud")
	oldHud, newHud := ver("hud", "h1", day1, "26.3"), ver("hud", "h2", day2, "26.4")
	oldCore, newCore := needs(ver("core", "c1", day1, "26.3", "26.4"), onHud), needs(ver("core", "c2", day2, "26.4"), onHud)
	other := client(mod("other.jar", "", "other"))
	other.Meta.Provides = []string{"hud"}
	hudOff := off("hud.jar", "hud.jar", "", mods.NoVersion)
	for name, tt := range map[string]struct {
		jars   []mods.Jar
		latest map[string]mods.Version
		want   mods.Plan
	}{
		"goes":                {[]mods.Jar{client(hud), core}, nil, mods.Plan{Off: []mods.Off{hudOff}}},
		"needs one that goes": {[]mods.Jar{hud, client(core)}, nil, mods.Plan{Off: []mods.Off{hudOff}}},
		"the owner turned it off": {[]mods.Jar{client(mod("hud.jar.disabled", "h1", "hud")), core}, map[string]mods.Version{"c1": newCore},
			mods.Plan{Updates: []mods.Update{update("core.jar", oldCore, newCore, "core.jar")}}},
		"its new version needs another": {[]mods.Jar{client(core)}, map[string]mods.Version{"c1": newCore},
			mods.Plan{Updates: []mods.Update{update("core.jar", oldCore, newCore, "core.jar")}}},
		"is not brought twice": {[]mods.Jar{client(hud), core}, map[string]mods.Version{"h1": newHud, "c1": newCore},
			mods.Plan{Updates: []mods.Update{update("core.jar", oldCore, newCore, "core.jar"), update("hud.jar", oldHud, newHud, "hud.jar")}}},
		"does not stand in": {[]mods.Jar{hud, other, mod("own.jar", "", "own", "hud")}, nil,
			mods.Plan{Off: []mods.Off{hudOff, off("own.jar", "own.jar", "hud.jar", mods.MissingDependency)},
				Unchecked: []mods.Unchecked{unchecked(other, mods.NotOnModrinth, "")}}},
	} {
		in := mods.Input{Game: "26.4", Jars: tt.jars, Latest: tt.latest, Installed: map[string]mods.Version{"h1": oldHud, "c1": oldCore}}
		if got := mods.Build(in); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: Build =\n%+v\nwant\n%+v", name, got, tt.want)
		}
	}
}

func TestPlanEmpty(t *testing.T) {
	if !(mods.Plan{Unchecked: []mods.Unchecked{unchecked(jar("own.jar", ""), mods.NotOnModrinth, "")}}).Empty() {
		t.Error("a plan with only unchecked jars changes something")
	}
	if (mods.Plan{Off: []mods.Off{{File: "a.jar"}}}).Empty() || (mods.Plan{Updates: []mods.Update{{}}}).Empty() {
		t.Error("a plan that turns off or updates a jar is empty")
	}
}

// TestBuildCycles walks A→B→C→A with D→A from every start: the walk ends and all four
// get the same fate.
func TestBuildCycles(t *testing.T) {
	ids := []string{"a", "b", "c", "d"}
	on := map[string]string{"a": "b", "b": "c", "c": "a", "d": "a"}
	for _, start := range ids[:3] {
		t.Run("installed, "+start+" without version", func(t *testing.T) {
			in := mods.Input{Game: "26.4", Installed: map[string]mods.Version{}}
			for _, id := range ids {
				j := jar(id+".jar", id+"1")
				j.Meta = mods.Meta{ID: id, Name: strings.ToUpper(id), Requires: map[string]string{on[id]: "*"}}
				in.Jars = append(in.Jars, j)
				games := []string{"26.3", "26.4"}
				if id == start {
					games = games[:1]
				}
				in.Installed[id+"1"] = ver("p"+id, id+"1", day1, games...)
			}
			got := mods.Build(in)
			if len(got.Off) != 4 || len(got.Updates)+len(got.Unchecked) != 0 {
				t.Fatalf("Build = %+v, want the four jars off", got)
			}
			for _, o := range got.Off {
				want := mods.MissingDependency
				if o.File == start+".jar" {
					want = mods.NoVersion
				}
				if o.Why != want {
					t.Errorf("%s off for %s, want %s", o.File, o.Why, want)
				}
			}
		})
	}
	for _, start := range ids {
		t.Run("new dependencies from "+start, func(t *testing.T) {
			deps := map[string]mods.Version{}
			for _, id := range ids {
				deps["p"+id] = needs(ver("p"+id, id+"1", day1, "26.3"), mods.Dep{Project: "p" + on[id], Required: true})
			}
			in := mods.Input{Game: "26.3", Same: true, Jars: []mods.Jar{jar("lithium.jar", "l1")}, Deps: deps,
				Installed: map[string]mods.Version{"l1": ver("lith", "v1", day1, "26.3")},
				Latest:    map[string]mods.Version{"l1": needs(ver("lith", "v2", day2, "26.3"), mods.Dep{Project: "p" + start, Required: true})}}
			got := mods.Build(in)
			want := []string{"lith"}
			if start == "d" {
				want = append(want, "pa", "pb", "pc", "pd")
			} else {
				want = append(want, "pa", "pb", "pc")
			}
			var projects []string
			for _, u := range got.Updates {
				projects = append(projects, u.Project)
			}
			if !reflect.DeepEqual(projects, want) || len(got.Off)+len(got.Unchecked) != 0 {
				t.Errorf("Build = %+v, want updates of %v", got, want)
			}
		})
	}
}

// A version published later whose number is lower is marked: it may be of an older line.
func TestOlderNumberIsMarked(t *testing.T) {
	inst := ver("lith", "v1", day1, "26.3")
	inst.Number = "2.0.0-beta.1"
	for number, want := range map[string]bool{"1.9.6": true, "2.0.0": false, "summer": false} {
		next := ver("lith", "v2", day2, "26.3")
		next.Number = number
		p := mods.Build(mods.Input{Game: "26.3", Same: true, Jars: []mods.Jar{jar("lithium.jar", "l1")},
			Installed: map[string]mods.Version{"l1": inst}, Latest: map[string]mods.Version{"l1": next}})
		if len(p.Updates) != 1 || p.Updates[0].Older != want {
			t.Errorf("%s: %+v", number, p.Updates)
		}
	}
}
