// SPDX-License-Identifier: GPL-3.0-only

package mods_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
)

func mv(id, project, number, typ string, age int, games, loaders []string, deps ...mods.Dep) modrinthtest.Version {
	return modrinthtest.Version{ID: id, Project: project, Title: project, Number: number, Type: typ,
		Published: day.Add(time.Duration(age) * time.Hour), Games: games, Loaders: loaders, Jar: []byte(id), Deps: deps}
}

func numbers(vs []mods.Version) []string {
	var out []string
	for _, v := range vs {
		out = append(out, v.Number)
	}
	return out
}

func TestVersionsByChannel(t *testing.T) {
	g, f := []string{game}, []string{"fabric"}
	s := modrinthtest.New(t,
		mv("v1", "p", "1", "release", 1, g, f),
		mv("v2", "p", "2", "beta", 2, g, f),
		mv("v3", "p", "3", "alpha", 3, g, f),
		mv("v4", "p", "4", "release", 4, []string{"1.20"}, f),
		mv("v5", "p", "5", "release", 5, g, []string{"quilt"}),
	)
	got, err := client(s).Versions(context.Background(), "p", "fabric", game)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"2", "1"}; !slices.Equal(numbers(got), want) {
		t.Fatalf("numbers = %v, want %v", numbers(got), want)
	}
	if got, _ := client(s).Versions(context.Background(), "p", "forge", game); got != nil {
		t.Fatalf("invalid loader gave %v", got)
	}
	if got, _ := client(s).Versions(context.Background(), "../x", "fabric", game); got != nil {
		t.Fatalf("invalid project gave %v", got)
	}
}

func TestVersionsBounded(t *testing.T) {
	var vs []modrinthtest.Version
	for i := range 150 {
		vs = append(vs, mv(fmt.Sprintf("v%d", i), "p", fmt.Sprint(i), "release", i, []string{game}, []string{"fabric"}))
	}
	got, err := client(modrinthtest.New(t, vs...)).Versions(context.Background(), "p", "fabric", game)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != mods.MaxShown || got[0].Number != "149" {
		t.Fatalf("len %d, first %q", len(got), got[0].Number)
	}
}

func TestChoose(t *testing.T) {
	g, f := []string{game}, []string{"fabric"}
	s := modrinthtest.New(t,
		mv("v1", "p", "1", "release", 1, g, f),
		mv("v2", "p", "2", "beta", 2, g, f),
	)
	vs, err := client(s).Versions(context.Background(), "p", "fabric", game)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := mods.Choose(vs, "", false); !ok || v.Number != "1" {
		t.Fatalf("stable = %v %v", v.Number, ok)
	}
	if v, ok := mods.Choose(vs, "", true); !ok || v.Number != "2" {
		t.Fatalf("unstable = %v %v", v.Number, ok)
	}
	if _, ok := mods.Choose(vs, "2", false); ok {
		t.Fatal("a beta was chosen without unstable")
	}
	if v, ok := mods.Choose(vs, "v1", false); !ok || v.Number != "1" {
		t.Fatalf("by id = %v %v", v.Number, ok)
	}
	if _, ok := mods.Choose(vs, "9", true); ok {
		t.Fatal("a missing version was chosen")
	}

	twins := []mods.Version{{ID: "new", Number: "1", Type: "release"}, {ID: "old", Number: "1", Type: "release"}}
	if v, _ := mods.Choose(twins, "1", false); v.ID != "new" {
		t.Fatalf("by number = %s, want the newest", v.ID)
	}
	bad := []mods.Version{{ID: "new", Number: "2", Type: "release", BadFile: true}, {ID: "old", Number: "1", Type: "release"}}
	if v, _ := mods.Choose(bad, "", false); v.ID != "old" {
		t.Fatalf("chose %s, want the usable one", v.ID)
	}
	if v, ok := mods.Choose(bad[:1], "", false); !ok || v.ID != "new" {
		t.Fatalf("only a bad file: %v %v", v.ID, ok)
	}
}

func req(p string) mods.Dep { return mods.Dep{Project: p, Required: true} }

func keys(m map[string]mods.Version) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestNeedsChain(t *testing.T) {
	g, f := []string{game}, []string{"fabric"}
	a := mv("va", "A", "1", "release", 1, g, f, req("B"), mods.Dep{Project: "D"}, mods.Dep{Project: "E", Incompatible: true})
	s := modrinthtest.New(t, a,
		mv("vb", "B", "1", "release", 1, g, f, req("C")),
		mv("vc", "C", "1", "release", 1, g, f, mods.Dep{Project: "F", Version: "vf"}),
		mv("vd", "D", "1", "release", 1, g, f),
		mv("ve", "E", "1", "release", 1, g, f),
		mv("vf", "F", "1", "release", 1, g, f),
	)
	root := mods.Version{ID: "va", Project: "A", Deps: a.Deps}
	none := func(string) bool { return false }
	got, err := client(s).Needs(context.Background(), []mods.Version{root}, none, "fabric", game, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"B", "C"}; !slices.Equal(keys(got), want) {
		t.Fatalf("needs = %v, want %v", keys(got), want)
	}
	for _, hit := range s.Hits() {
		for _, p := range []string{"/project/D/", "/project/E/", "/project/F/"} {
			if strings.Contains(hit, p) {
				t.Fatalf("asked for %s", hit)
			}
		}
	}

	s2 := modrinthtest.New(t, a)
	got, err = client(s2).Needs(context.Background(), []mods.Version{root}, func(p string) bool { return p == "B" }, "fabric", game, false)
	if err != nil || len(got) != 0 {
		t.Fatalf("with B installed: %v, %v", keys(got), err)
	}
	for _, hit := range s2.Hits() {
		if strings.Contains(hit, "/project/") {
			t.Fatalf("asked for %s", hit)
		}
	}
}

func TestNeedsBounded(t *testing.T) {
	g, f := []string{game}, []string{"fabric"}
	var vs []modrinthtest.Version
	for i := range 150 {
		vs = append(vs, mv(fmt.Sprintf("v%d", i), fmt.Sprintf("P%d", i), "1", "release", 1, g, f, req(fmt.Sprintf("P%d", i+1))))
	}
	root := mods.Version{ID: "r", Project: "R", Deps: []mods.Dep{req("P0")}}
	got, err := client(modrinthtest.New(t, vs...)).Needs(context.Background(), []mods.Version{root}, func(string) bool { return false }, "fabric", game, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != mods.MaxDeps {
		t.Fatalf("len = %d, want %d", len(got), mods.MaxDeps)
	}
}
