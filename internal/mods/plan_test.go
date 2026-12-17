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

func named(v mods.Version, file string) mods.Version {
	v.Files = []mods.File{{Name: file, Primary: true}}
	return v
}

func jar(file, sha string) mods.Jar {
	return mods.Jar{File: file, SHA512: sha, Disabled: strings.HasSuffix(file, ".disabled")}
}

func update(file string, from, to mods.Version, name string) mods.Update {
	f, _ := to.Primary()
	return mods.Update{Jar: file, To: f, Project: to.Project, Name: name,
		FromNumber: from.Number, ToNumber: to.Number, Version: to.ID}
}

func TestBuild(t *testing.T) {
	names := map[string]string{"lith": "Lithium", "perms": "LuckPerms", "sod": "Sodium", "pa": "A", "pb": "B", "x": "X"}
	lith := jar("lithium.jar", "l1")
	v1 := ver("lith", "v1", day1, "26.3")
	v2 := ver("lith", "v2", day2, "26.3")
	perms := ver("perms", "p1", day1, "26.3")
	disabled := jar("lithium.jar.disabled", "l1")

	reenable := update("lithium.jar.disabled", ver("lith", "v1", day1, "26.2"), ver("lith", "v0", day0, "26.3"), "Lithium")
	reenable.Reenable = true
	owner := update("lithium.jar.disabled", v1, v2, "Lithium")
	owner.Disabled = true
	dependency := mods.Update{To: perms.Files[0], Project: "perms", Name: "LuckPerms", ToNumber: "p1.0", Version: "p1", Dependency: true}
	byVersion := needs(v2, mods.Dep{Version: "s1", Required: true})

	cChain := jar("c.jar", "")
	cChain.Meta = mods.Meta{ID: "cmod", Name: "C", Depends: []string{"bmod", "minecraft", "fabricloader"}}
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
			mods.Plan{Off: []mods.Off{{File: "lithium.jar", Name: "Lithium"}}}},
		{"version change, newer for target", mods.Input{Game: "26.4", Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": ver("lith", "v2", day2, "26.4")}},
			mods.Plan{Updates: []mods.Update{update("lithium.jar", v1, ver("lith", "v2", day2, "26.4"), "Lithium")}}},
		{"version change, older for target", mods.Input{Game: "26.2", Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": ver("lith", "v0", day0, "26.2")}},
			mods.Plan{Updates: []mods.Update{update("lithium.jar", v1, ver("lith", "v0", day0, "26.2"), "Lithium")}}},
		{"version change, installed already lists target", mods.Input{Game: "26.2",
			Jars:      []mods.Jar{jar("a.jar", "a1"), lith},
			Installed: map[string]mods.Version{"l1": ver("lith", "v1", day1, "26.2", "26.3"), "a1": ver("pa", "a1", day1, "26.2", "26.3")},
			Latest:    map[string]mods.Version{"l1": ver("lith", "v0", day0, "26.2")}}, mods.Plan{}},
		{"version change, no version", mods.Input{Game: "26.4", Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}},
			mods.Plan{Off: []mods.Off{{File: "lithium.jar", Name: "Lithium"}}}},
		{"dependent chain", mods.Input{Game: "26.4", Jars: []mods.Jar{jar("a.jar", "a1"), bChain, cChain},
			Installed: map[string]mods.Version{"a1": ver("pa", "a1", day1, "26.3"), "b1": ver("pb", "b1", day1, "26.3")},
			Latest:    map[string]mods.Version{"b1": needs(ver("pb", "b2", day2, "26.4"), mods.Dep{Project: "pa", Required: true})}},
			mods.Plan{Off: []mods.Off{{File: "a.jar", Name: "A"}, {File: "b.jar", Name: "B", Needs: "A"}, {File: "c.jar", Name: "C", Needs: "B"}}}},
		{"new dependency", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": needs(v2, mods.Dep{Project: "perms", Required: true})},
			Deps: map[string]mods.Version{"perms": perms}},
			mods.Plan{Updates: []mods.Update{update("lithium.jar", v1, v2, "Lithium"), dependency}}},
		{"new dependency of a dependency", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": needs(v2, mods.Dep{Project: "sod", Required: true})},
			Deps: map[string]mods.Version{"sod": needs(ver("sod", "s1", day1, "26.3"), mods.Dep{Project: "perms", Required: true}), "perms": perms}},
			mods.Plan{Updates: []mods.Update{update("lithium.jar", v1, v2, "Lithium"), dependency,
				{To: mods.File{Name: "sod-s1.jar", Primary: true}, Project: "sod", Name: "Sodium", ToNumber: "s1.0", Version: "s1", Dependency: true}}}},
		{"dependency without version", mods.Input{Game: "26.4", Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1},
			Latest:    map[string]mods.Version{"l1": needs(ver("lith", "v2", day2, "26.4"), mods.Dep{Project: "perms", Required: true})}},
			mods.Plan{Off: []mods.Off{{File: "lithium.jar", Name: "Lithium", Needs: "LuckPerms"}}}},
		{"same game, dependency without version", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": needs(v2, mods.Dep{Project: "perms", Required: true})}},
			mods.Plan{Unchecked: []mods.Jar{lith}}},
		{"dependency by version, installed", mods.Input{Jars: []mods.Jar{lith, jar("sodium.jar", "s1")},
			Installed: map[string]mods.Version{"l1": v1, "s1": ver("sod", "s1", day1, "26.3")}, Latest: map[string]mods.Version{"l1": byVersion}},
			mods.Plan{Updates: []mods.Update{update("lithium.jar", v1, byVersion, "Lithium")}}},
		{"dependency by version, unknown", mods.Input{Jars: []mods.Jar{lith},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": byVersion}},
			mods.Plan{Unchecked: []mods.Jar{lith}}},
		{"not on Modrinth", mods.Input{Game: "26.4", Jars: []mods.Jar{jar("own.jar", "o1"), jar("other.jar.disabled", "o2"), jar("broken.jar", "")}},
			mods.Plan{Unchecked: []mods.Jar{jar("broken.jar", ""), jar("own.jar", "o1")}}},
		{"owner disabled", mods.Input{Jars: []mods.Jar{disabled},
			Installed: map[string]mods.Version{"l1": v1}, Latest: map[string]mods.Version{"l1": v2}},
			mods.Plan{Updates: []mods.Update{owner}}},
		{"owner disabled, version change, no version", mods.Input{Game: "26.4", Jars: []mods.Jar{disabled},
			Installed: map[string]mods.Version{"l1": v1}}, mods.Plan{}},
		{"by change, now has a version", mods.Input{Jars: []mods.Jar{disabled}, ByChange: []string{"lithium.jar"},
			Installed: map[string]mods.Version{"l1": ver("lith", "v1", day1, "26.2")}, Latest: map[string]mods.Version{"l1": ver("lith", "v0", day0, "26.3")}},
			mods.Plan{Updates: []mods.Update{reenable}}},
		{"by change, no version", mods.Input{Jars: []mods.Jar{disabled}, ByChange: []string{"lithium.jar"},
			Installed: map[string]mods.Version{"l1": ver("lith", "v1", day1, "26.2")}}, mods.Plan{}},
		{"by change, needs a mod that stays off", mods.Input{Jars: []mods.Jar{jar("a.jar.disabled", "a1"), disabled}, ByChange: []string{"a.jar", "lithium.jar"},
			Installed: map[string]mods.Version{"a1": ver("pa", "a1", day1, "26.2"), "l1": ver("lith", "v1", day1, "26.2")},
			Latest:    map[string]mods.Version{"l1": needs(ver("lith", "v0", day0, "26.3"), mods.Dep{Project: "pa", Required: true})}}, mods.Plan{}},
		{"name taken", mods.Input{Jars: []mods.Jar{jar("a.jar", "a1"), jar("b.jar", "b1")},
			Installed: map[string]mods.Version{"a1": ver("pa", "a1", day1, "26.3"), "b1": ver("pb", "b1", day1, "26.3")},
			Latest:    map[string]mods.Version{"a1": named(ver("pa", "a2", day2, "26.3"), "b.jar")}},
			mods.Plan{Unchecked: []mods.Jar{jar("a.jar", "a1")}}},
		{"both forms", mods.Input{Jars: []mods.Jar{jar("x.jar", "x1"), jar("x.jar.disabled", "x0")}, ByChange: []string{"x.jar"},
			Installed: map[string]mods.Version{"x1": ver("x", "x1", day1, "26.3"), "x0": ver("x", "x0", day0, "26.2")},
			Latest:    map[string]mods.Version{"x1": named(ver("x", "x2", day2, "26.3"), "x.jar"), "x0": named(ver("x", "x2", day2, "26.3"), "x.jar")}},
			mods.Plan{Updates: []mods.Update{update("x.jar", ver("x", "x1", day1), named(ver("x", "x2", day2), "x.jar"), "X")},
				Unchecked: []mods.Jar{jar("x.jar.disabled", "x0")}}},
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

func TestPlanEmpty(t *testing.T) {
	if !(mods.Plan{Unchecked: []mods.Jar{jar("own.jar", "")}}).Empty() {
		t.Error("a plan with only unchecked jars changes something")
	}
	if (mods.Plan{Off: []mods.Off{{File: "a.jar"}}}).Empty() || (mods.Plan{Updates: []mods.Update{{}}}).Empty() {
		t.Error("a plan that turns off or updates a jar is empty")
	}
}
