// SPDX-License-Identifier: GPL-3.0-only

package mods_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
)

func TestFolderReadsOnlyWhatChanged(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	write := func(name string, data []byte, at time.Time) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	var f mods.Folder
	versions := func() map[string]string {
		t.Helper()
		jars, cut, err := f.Scan(dir)
		if err != nil || cut {
			t.Fatal(cut, err)
		}
		all := map[string]string{}
		for _, j := range jars {
			all[j.File] = j.Meta.Version
		}
		return all
	}
	want := func(want map[string]string) {
		t.Helper()
		if got := versions(); !reflect.DeepEqual(got, want) {
			t.Errorf("%v, want %v", got, want)
		}
	}
	write("a.jar", modrinthtest.FabricJar("a", "1"), at)
	want(map[string]string{"a.jar": "1"})
	first, _, _ := f.Scan(dir)
	if again, _, _ := f.Scan(dir); first[0].Meta.AddsContent == nil || again[0].Meta.AddsContent != first[0].Meta.AddsContent {
		t.Error("it is read again, and nothing changed")
	}
	write("a.jar", modrinthtest.FabricJar("a", "2"), at) // the same size and time
	want(map[string]string{"a.jar": "2"})
	write("new", modrinthtest.FabricJar("a", "3"), at)
	if err := os.Rename(filepath.Join(dir, "new"), filepath.Join(dir, "a.jar")); err != nil {
		t.Fatal(err)
	}
	want(map[string]string{"a.jar": "3"})
	write("a.jar", modrinthtest.FabricJar("a", "10"), at.Add(1))
	want(map[string]string{"a.jar": "10"})
	write("b.jar.disabled", modrinthtest.FabricJar("b", "1"), at)
	want(map[string]string{"a.jar": "10", "b.jar.disabled": "1"})
	if err := os.Remove(filepath.Join(dir, "b.jar.disabled")); err != nil {
		t.Fatal(err)
	}
	want(map[string]string{"a.jar": "10"})
	write("b.jar.disabled", modrinthtest.FabricJar("b", "2"), at) // what is gone is forgotten
	want(map[string]string{"a.jar": "10", "b.jar.disabled": "2"})
}

// A jar that cannot be read is tried again, as its permissions change neither size nor time.
func TestFolderTriesAgainWhatItCannotRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jar")
	if err := os.WriteFile(path, modrinthtest.FabricJar("a", "1"), 0); err != nil {
		t.Fatal(err)
	}
	var f mods.Folder
	jars, _, err := f.Scan(filepath.Dir(path))
	if err != nil || len(jars) != 1 || jars[0].Readable() {
		t.Fatalf("%+v, %v", jars, err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if jars, _, err = f.Scan(filepath.Dir(path)); err != nil || !jars[0].Readable() {
		t.Errorf("%+v, %v", jars, err)
	}
}

func TestNeeds(t *testing.T) {
	need := func(ids ...string) map[string]string {
		all := map[string]string{}
		for _, id := range ids {
			all[id] = "*"
		}
		return all
	}
	jars := []mods.Jar{
		{File: "a.jar", Meta: mods.Meta{ID: "a", Requires: need("minecraft", "java", "lib", "inside", "none", "off")}},
		{File: "lib-old.jar.disabled", Disabled: true, Meta: mods.Meta{ID: "lib"}},
		{File: "lib.jar", Meta: mods.Meta{ID: "lib", Provides: []string{"lib"}}},
		{File: "has.jar", Meta: mods.Meta{ID: "has", Requires: need("inside"), Bundled: []mods.Meta{{ID: "inside"}}}},
		{File: "off.jar.disabled", Disabled: true, Meta: mods.Meta{ID: "off", Requires: need("a")}},
		{File: "client.jar", Meta: mods.Meta{ID: "none", ClientOnly: true, Requires: need("lib")}},
		{File: "plain.jar", Meta: mods.Meta{Plain: true}},
	}
	want := [][]mods.Need{
		{{ID: "inside", Jars: []int{3}}, {ID: "lib", Jars: []int{2}}, {ID: "none"}, {ID: "off", Jars: []int{4}}},
		nil, nil, nil, {{ID: "a", Jars: []int{0}}}, nil, nil,
	}
	if got := mods.Needs(jars); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v\nwant %+v", got, want)
	}
}

func TestFind(t *testing.T) {
	jars := []mods.Jar{{File: "x.jar", SHA512: "1"}, {File: "x.jar.disabled", Disabled: true, SHA512: "1"}, {File: "y.jar.disabled", Disabled: true, SHA512: "2"}}
	for _, tt := range []struct{ file, sha, want string }{
		{"x.jar", "1", "x.jar"}, {"x.jar.disabled", "1", "x.jar.disabled"}, {"y.jar", "2", "y.jar.disabled"}, {"y.jar", "1", ""}, {"z.jar", "2", ""},
	} {
		if j, ok := mods.Find(jars, tt.file, tt.sha); j.File != tt.want || ok != (tt.want != "") {
			t.Errorf("%s %s: %q", tt.file, tt.sha, j.File)
		}
	}
}
