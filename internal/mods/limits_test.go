// SPDX-License-Identifier: GPL-3.0-only

package mods_test

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
)

func TestPrimary(t *testing.T) {
	a, b, marked := mods.File{Name: "a"}, mods.File{Name: "b"}, mods.File{Name: "c", Primary: true}
	for name, tt := range map[string]struct {
		files []mods.File
		want  string
	}{
		"none": {nil, ""}, "the first": {[]mods.File{a, b}, "a"}, "the marked one": {[]mods.File{a, marked}, "c"},
	} {
		if f, ok := (mods.Version{Files: tt.files}).Primary(); f.Name != tt.want || ok != (tt.want != "") {
			t.Errorf("%s: %q %v", name, f.Name, ok)
		}
	}
}

func raw(t *testing.T, s *modrinthtest.Server, answer any) {
	t.Helper()
	data, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	s.Raw(data)
}

// The most that a jar may take, and one byte more.
func TestAFileTooBigIsNotUsed(t *testing.T) {
	for size, bad := range map[int]bool{0: true, 1: false, mods.MaxJarSize: false, mods.MaxJarSize + 1: true} {
		s := modrinthtest.New(t)
		h := sum([]byte("Size0001"))
		raw(t, s, map[string]any{h: wire("Size0001", func(_, f map[string]any) { f["size"] = size })})
		got, err := client(s).Identify(t.Context(), []string{h})
		if v, ok := got[h]; err != nil || !ok || v.BadFile != bad {
			t.Errorf("%d bytes: found %v, bad %v, %v", size, ok, v.BadFile, err)
		}
	}
}

func TestProjectsTakesOnlyWhatItAsked(t *testing.T) {
	s := modrinthtest.New(t)
	raw(t, s, []mods.Project{{ID: "gvQqBUqZ", Title: "Lithium"}, {ID: "AANobbMI", Title: "Sodium"}})
	got, err := client(s).Projects(t.Context(), []string{"gvQqBUqZ"})
	if err != nil || !reflect.DeepEqual(got, map[string]mods.Project{"gvQqBUqZ": {ID: "gvQqBUqZ", Title: "Lithium"}}) {
		t.Errorf("%v %v", got, err)
	}
}

// A version whose file cannot be used is taken only if there is no other.
func TestProjectLatestPrefersAFileThatCanBeUsed(t *testing.T) {
	version := func(id, date string, bad bool) map[string]any {
		return wire(id, func(v, f map[string]any) {
			v["project_id"], v["date_published"] = "P7dR8mSH", date
			if bad {
				f["filename"] = "../x.jar"
			}
		})
	}
	badNew, badOld := version("BadNew01", "2026-12-09T10:00:00Z", true), version("BadOld01", "2026-12-01T10:00:00Z", true)
	good := version("Good0001", "2026-12-05T10:00:00Z", false)
	for want, answers := range map[string][][]any{
		"Good0001": {{badNew, good, badOld}, {good, badNew}, {badOld, good}},
		"BadNew01": {{badNew, badOld}, {badOld, badNew}},
	} {
		for _, answer := range answers {
			s := modrinthtest.New(t)
			raw(t, s, answer)
			if got, ok, err := client(s).ProjectLatest(t.Context(), "P7dR8mSH", "fabric", "26.3", false); err != nil || !ok || got.ID != want {
				t.Errorf("%s, want %s: %v %v", got.ID, want, ok, err)
			}
		}
	}
	s := modrinthtest.New(t)
	if _, ok, err := client(s).ProjectLatest(t.Context(), "P7dR8mSH", "vanilla", "26.3", false); ok || err != nil || len(s.Hits()) != 0 {
		t.Errorf("vanilla: %v %v %q", ok, err, s.Hits())
	}
}

// A plain http API out of this machine is not the local fake: its files are refused.
func TestAPlainAPIElsewhereIsNotLocal(t *testing.T) {
	c := mods.NewClient("test")
	c.API = "http://example.com/v2"
	f := mods.File{URL: "http://127.0.0.1:1/x.jar", Name: "x.jar", SHA512: sum([]byte("x")), Size: 1}
	if err := c.Download(t.Context(), f, filepath.Join(t.TempDir(), "x.jar")); err == nil || errKey(t, err) != "mods.bad_answer" {
		t.Errorf("err = %v, want mods.bad_answer", err)
	}
}

func TestSupportsLeavesOutLongNames(t *testing.T) {
	longest := strings.Repeat("g", 64)
	got, _ := mods.Supports([]mods.Version{{Number: "1.0", Type: "release", Published: day, Games: []string{longest, longest + "g"}}}, nil)
	if want := []mods.Support{{Game: longest, Number: "1.0"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestReadable(t *testing.T) {
	for name, tt := range map[string]struct {
		jar  mods.Jar
		want bool
	}{
		"with an id":       {mods.Jar{SHA512: "x", Meta: mods.Meta{ID: "a"}}, true},
		"says nothing":     {mods.Jar{SHA512: "x", Meta: mods.Meta{Plain: true}}, true},
		"cannot be parsed": {mods.Jar{SHA512: "x"}, false},
		"cannot be read":   {mods.Jar{Meta: mods.Meta{ID: "a"}}, false},
	} {
		if got := tt.jar.Readable(); got != tt.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestNeedsGivesEveryActiveCopy(t *testing.T) {
	lib := mods.Meta{ID: "lib"}
	got := mods.Needs([]mods.Jar{{Meta: mods.Meta{ID: "a", Requires: map[string]string{"lib": "*"}}}, {Meta: lib}, {Meta: lib}, {Disabled: true, Meta: lib}})
	if want := []mods.Need{{ID: "lib", Jars: []int{1, 2}}}; !reflect.DeepEqual(got[0], want) {
		t.Errorf("%+v, want %+v", got[0], want)
	}
}

func TestScanTakesTheRequiredDependenciesOfAPaperPlugin(t *testing.T) {
	got := scanned(t, map[string][]byte{"paper-plugin.yml": []byte("name: x\ndependencies:\n  server:\n    Yes: {required: true}\n    No: {required: false}\n    Unsaid: {load: BEFORE}\n")})
	if want := map[string]string{"Yes": "*", "Unsaid": "*"}; !reflect.DeepEqual(got.Requires, want) {
		t.Errorf("%v, want %v", got.Requires, want)
	}
}

func TestScanBoundsTheKeysOfAPlugin(t *testing.T) {
	for keys, want := range map[int]string{2000: "x", 2001: ""} {
		var text strings.Builder
		text.WriteString("name: x\n")
		for i := range keys - 1 {
			text.WriteString("k" + strconv.Itoa(i) + ": 1\n")
		}
		if got := scanned(t, map[string][]byte{"plugin.yml": []byte(text.String())}); got.ID != want {
			t.Errorf("%d keys: id %q, want %q", keys, got.ID, want)
		}
	}
}

func TestScanOfABundledJarWithoutID(t *testing.T) {
	if got := scanJar(t, nesting("x", "", nesting("", ""))); got.ID != "x" || !got.Partial || got.Bundled != nil {
		t.Errorf("%+v", got)
	}
}

func TestScanReadsTheLongestRange(t *testing.T) {
	longest := strings.Repeat("1", mods.MaxText)
	got := scanned(t, map[string][]byte{"fabric.mod.json": []byte(`{"id":"x","depends":{"minecraft":"` + longest + `","null":["1",null]}}`)})
	if want := map[string]string{"minecraft": longest, "null": "?"}; got.Games != longest || !reflect.DeepEqual(got.Requires, want) {
		t.Errorf("games %q, %v", got.Games, got.Requires)
	}
}
