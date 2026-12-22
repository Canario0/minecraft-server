// SPDX-License-Identifier: GPL-3.0-only

package mods_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/state"
)

var day = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func client(s *modrinthtest.Server) *mods.Client {
	c := mods.NewClient("test")
	c.API = s.URL + "/v2"
	return c
}

func errKey(t *testing.T, err error) string {
	t.Helper()
	var e *i18n.Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v has no key", err)
	}
	return e.Msg.Key
}

// body is the JSON body of a hit.
func body(t *testing.T, hit string) map[string]any {
	t.Helper()
	_, raw, ok := strings.Cut(hit, " {")
	if !ok {
		t.Fatalf("hit %q has no body", hit)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte("{"+raw), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func list(s ...string) []any {
	out := []any{}
	for _, v := range s {
		out = append(out, v)
	}
	return out
}

func TestIdentify(t *testing.T) {
	lithium := modrinthtest.Version{ID: "LiTh0001", Project: "gvQqBUqZ", Number: "0.14.0", Published: day,
		Games: []string{"26.3"}, Loaders: []string{"fabric"}, Jar: modrinthtest.FabricJar("lithium", "0.14.0")}
	sodium := modrinthtest.Version{ID: "SoDi0001", Project: "AANobbMI", Number: "0.6.0", Published: day.Add(time.Hour),
		Games: []string{"26.3"}, Loaders: []string{"fabric"}, Jar: modrinthtest.FabricJar("sodium", "0.6.0"),
		Deps: []mods.Dep{{Project: "P7dR8mSH", Required: true}, {Project: "YL57xq9U", Incompatible: true}, {Version: "VeRs0001", Required: true}}}
	s := modrinthtest.New(t, lithium, sodium)
	unknown := sum([]byte("not on modrinth"))

	got, err := client(s).Identify(context.Background(), []string{sum(lithium.Jar), sum(sodium.Jar), unknown, ""})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d versions, want 2: %v", len(got), got)
	}
	l := got[sum(lithium.Jar)]
	if l.ID != "LiTh0001" || l.Project != "gvQqBUqZ" || l.Number != "0.14.0" || !l.Published.Equal(day) || l.Type != "release" {
		t.Errorf("lithium = %+v", l)
	}
	f, ok := l.Primary()
	if !ok || f.Name != "LiTh0001.jar" || f.SHA512 != sum(lithium.Jar) || f.Size != int64(len(lithium.Jar)) || !strings.HasPrefix(f.URL, s.URL) {
		t.Errorf("lithium file = %+v, %v", f, ok)
	}
	if d := got[sum(sodium.Jar)].Deps; !reflect.DeepEqual(d, sodium.Deps) {
		t.Errorf("sodium deps = %+v, want %+v", d, sodium.Deps)
	}

	hits := s.Hits()
	if len(hits) != 1 || !strings.HasPrefix(hits[0], "POST /v2/version_files {") {
		t.Fatalf("hits = %q", hits)
	}
	want := map[string]any{"hashes": list(sum(lithium.Jar), sum(sodium.Jar), unknown), "algorithm": "sha512"}
	if b := body(t, hits[0]); !reflect.DeepEqual(b, want) {
		t.Errorf("body = %v, want %v", b, want)
	}
}

func TestCallsGoInBatches(t *testing.T) {
	s := modrinthtest.New(t)
	var hashes, ids []string
	for i := range 201 {
		hashes = append(hashes, sum(fmt.Append(nil, i)))
		ids = append(ids, fmt.Sprintf("id%d", i))
	}
	c := client(s)
	if _, err := c.Identify(context.Background(), hashes); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Latest(context.Background(), hashes, "fabric", "26.3", false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Projects(context.Background(), ids); err != nil {
		t.Fatal(err)
	}
	hits := s.Hits()
	if len(hits) != 9 {
		t.Fatalf("%d requests, want 3 of each: %q", len(hits), hits)
	}
	sent := func(hits []string, values func(string) []any) {
		t.Helper()
		var all []string
		for _, h := range hits {
			vs := values(h)
			if len(vs) > 100 {
				t.Errorf("%d values in one request", len(vs))
			}
			for _, v := range vs {
				all = append(all, v.(string))
			}
		}
		slices.Sort(all)
		want := slices.Sorted(slices.Values(hashes))
		if strings.HasPrefix(hits[0], "GET") {
			want = slices.Sorted(slices.Values(ids))
		}
		if !slices.Equal(all, want) {
			t.Errorf("sent %d values, want each of %d once", len(all), len(want))
		}
	}
	hashesOf := func(h string) []any { return body(t, h)["hashes"].([]any) }
	sent(hits[:3], hashesOf)
	sent(hits[3:6], hashesOf)
	sent(hits[6:], func(h string) []any {
		u, err := url.Parse(strings.TrimPrefix(h, "GET "))
		if err != nil {
			t.Fatal(err)
		}
		var ids []any
		if err := json.Unmarshal([]byte(u.Query().Get("ids")), &ids); err != nil {
			t.Fatal(err)
		}
		return ids
	})
}

func TestLatest(t *testing.T) {
	fabric := []string{"fabric"}
	v := func(id, number, kind string, at int, games, loaders []string) modrinthtest.Version {
		return modrinthtest.Version{ID: id, Project: "gvQqBUqZ", Number: number, Type: kind, Published: day.Add(time.Duration(at) * time.Hour),
			Games: games, Loaders: loaders, Jar: modrinthtest.FabricJar("lithium", number)}
	}
	installed := v("Lith0001", "1", "release", 0, []string{"26.3"}, fabric)
	stable := v("Lith0002", "2", "release", 1, []string{"26.3"}, fabric)
	beta := v("Lith0003", "3", "beta", 2, []string{"26.3"}, fabric)
	alpha := v("Lith0004", "4", "alpha", 3, []string{"26.3"}, fabric)
	newer := v("Lith0005", "5", "release", 4, []string{"26.4"}, fabric)
	quilt := v("Lith0006", "6", "release", 5, []string{"26.3"}, []string{"quilt"})
	plugin := modrinthtest.Version{ID: "Auth0001", Project: "EasyAuth", Number: "3.0", Published: day,
		Games: []string{"26.3"}, Loaders: []string{"paper"}, Jar: modrinthtest.PluginJar("EasyAuth", "3.0")}
	pluginNew := modrinthtest.Version{ID: "Auth0002", Project: "EasyAuth", Number: "3.1", Published: day.Add(time.Hour),
		Games: []string{"26.3"}, Loaders: []string{"bukkit"}, Jar: modrinthtest.PluginJar("EasyAuth", "3.1")}
	s := modrinthtest.New(t, installed, stable, beta, alpha, newer, quilt, plugin, pluginNew)
	c := client(s)
	ctx := context.Background()

	for _, tc := range []struct {
		hash, loader string
		unstable     bool
		want         string
		loaders      []any
		types        []any
	}{
		{sum(installed.Jar), "fabric", false, "Lith0002", list("fabric"), list("release")},
		{sum(installed.Jar), "fabric", true, "Lith0003", list("fabric"), list("release", "beta")},
		{sum(plugin.Jar), "paper", false, "Auth0002", list("paper", "spigot", "bukkit"), list("release")},
	} {
		before := len(s.Hits())
		got, err := c.Latest(ctx, []string{tc.hash}, tc.loader, "26.3", tc.unstable)
		if err != nil {
			t.Fatal(err)
		}
		if got[tc.hash].ID != tc.want || len(got) != 1 {
			t.Errorf("%s unstable=%v: got %+v, want %s", tc.loader, tc.unstable, got, tc.want)
		}
		hits := s.Hits()[before:]
		if len(hits) != 1 || !strings.HasPrefix(hits[0], "POST /v2/version_files/update {") {
			t.Fatalf("hits = %q", hits)
		}
		want := map[string]any{"hashes": list(tc.hash), "algorithm": "sha512", "loaders": tc.loaders,
			"game_versions": list("26.3"), "version_types": tc.types}
		if b := body(t, hits[0]); !reflect.DeepEqual(b, want) {
			t.Errorf("body = %v, want %v", b, want)
		}
	}

	got, err := c.Latest(ctx, []string{sum(installed.Jar)}, "vanilla", "26.3", false)
	if err != nil || len(got) != 0 {
		t.Errorf("vanilla: %v, %v", got, err)
	}
	if n := len(s.Hits()); n != 3 {
		t.Errorf("vanilla asked Modrinth: %d hits", n)
	}
}

func TestProjects(t *testing.T) {
	s := modrinthtest.New(t,
		modrinthtest.Version{ID: "Lith0001", Project: "gvQqBUqZ", Title: "Lithium", Published: day, Jar: []byte("a")},
		modrinthtest.Version{ID: "Sodi0001", Project: "AANobbMI", Title: "Sodium", Published: day, Jar: []byte("b")})

	got, err := client(s).Projects(context.Background(), []string{"gvQqBUqZ", "AANobbMI", "unknown1"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]mods.Project{"gvQqBUqZ": {ID: "gvQqBUqZ", Title: "Lithium"}, "AANobbMI": {ID: "AANobbMI", Title: "Sodium"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if hits := s.Hits(); len(hits) != 1 || hits[0] != `GET /v2/projects?ids=%5B%22gvQqBUqZ%22%2C%22AANobbMI%22%2C%22unknown1%22%5D` {
		t.Errorf("hits = %q", hits)
	}
}

func TestProjectLatest(t *testing.T) {
	v := func(id, kind string, at int, games ...string) modrinthtest.Version {
		return modrinthtest.Version{ID: id, Project: "P7dR8mSH", Type: kind, Published: day.Add(time.Duration(at) * time.Hour),
			Games: games, Loaders: []string{"fabric"}, Jar: []byte(id)}
	}
	s := modrinthtest.New(t, v("Api00001", "release", 0, "26.3"), v("Api00002", "release", 1, "26.3"),
		v("Api00003", "beta", 2, "26.3"), v("Api00004", "release", 3, "26.4"))
	c := client(s)
	ctx := context.Background()

	got, ok, err := c.ProjectLatest(ctx, "P7dR8mSH", "fabric", "26.3", false)
	if err != nil || !ok || got.ID != "Api00002" {
		t.Errorf("stable: %+v, %v, %v", got, ok, err)
	}
	got, ok, err = c.ProjectLatest(ctx, "P7dR8mSH", "fabric", "26.3", true)
	if err != nil || !ok || got.ID != "Api00003" {
		t.Errorf("unstable: %+v, %v, %v", got, ok, err)
	}
	if _, ok, err := c.ProjectLatest(ctx, "P7dR8mSH", "fabric", "26.2", false); err != nil || ok {
		t.Errorf("no version for 26.2: %v, %v", ok, err)
	}
	if h := s.Hits(); len(h) == 0 || h[0] != `GET /v2/project/P7dR8mSH/version?game_versions=%5B%2226.3%22%5D&include_changelog=false&loaders=%5B%22fabric%22%5D` {
		t.Errorf("hits %q", h)
	}
	if _, ok, err := c.ProjectLatest(ctx, "../x", "fabric", "26.3", false); err != nil || ok || len(s.Hits()) != 3 {
		t.Errorf("a bad project id was asked for: %v, %v, %q", ok, err, s.Hits())
	}
}

func TestDownloadChecksSHA512(t *testing.T) {
	jar := modrinthtest.FabricJar("lithium", "1")
	s := modrinthtest.New(t, modrinthtest.Version{ID: "Lith0001", Project: "gvQqBUqZ", Published: day, Jar: jar})
	c := client(s)
	ctx := context.Background()
	got, err := c.Identify(ctx, []string{sum(jar)})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := got[sum(jar)].Primary()
	dir := t.TempDir()

	path := filepath.Join(dir, f.Name)
	if err := c.Download(ctx, f, path); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, jar) {
		t.Errorf("downloaded %d bytes, %v", len(data), err)
	}

	other := f
	other.SHA512 = sum([]byte("other content"))
	path = filepath.Join(dir, "other.jar")
	if err := c.Download(ctx, other, path); err == nil || errKey(t, err) != "fetch.checksum" {
		t.Errorf("err = %v, want fetch.checksum", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the bad download was left: %v", err)
	}

	taken := filepath.Join(dir, "taken.jar")
	if err := os.WriteFile(taken, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := c.Download(ctx, f, taken); err == nil {
		t.Error("downloaded over a file")
	}
	if data, _ := os.ReadFile(taken); string(data) != "mine" {
		t.Errorf("the file there was changed: %q", data)
	}
}

func TestDownloadRefusesBadFiles(t *testing.T) {
	s := modrinthtest.New(t)
	good := mods.File{URL: s.URL + "/files/x/x.jar", Name: "x.jar", SHA512: sum([]byte("x")), Size: 1}
	for name, change := range map[string]func(*mods.File){
		"escape": func(f *mods.File) { f.Name = "../x.jar" },
		"folder": func(f *mods.File) { f.Name = "a/b.jar" },
		"sum":    func(f *mods.File) { f.SHA512 = f.SHA512[1:] },
		"http":   func(f *mods.File) { f.URL = "http://example.com/x.jar" },
		"size":   func(f *mods.File) { f.Size = 0 },
	} {
		f := good
		change(&f)
		path := filepath.Join(t.TempDir(), "x.jar")
		if err := client(s).Download(context.Background(), f, path); err == nil || errKey(t, err) != "mods.bad_answer" {
			t.Errorf("%s: err = %v, want mods.bad_answer", name, err)
		}
	}
	if hits := s.Hits(); len(hits) != 0 {
		t.Errorf("hits = %q", hits)
	}
}

// wire is a version as Modrinth sends it, valid for 26.3 unless changed.
func wire(id string, change func(v, file map[string]any)) map[string]any {
	file := map[string]any{"url": "https://cdn.modrinth.com/data/x/" + id + ".jar", "filename": id + ".jar",
		"primary": true, "size": 10, "hashes": map[string]any{"sha512": sum([]byte(id))}}
	v := map[string]any{"id": id, "project_id": "Proj" + id, "version_number": "1.0", "version_type": "release",
		"date_published": "2026-12-01T10:00:00.123456Z", "game_versions": list("26.3"), "loaders": list("fabric"),
		"files": []any{file}, "dependencies": []any{}}
	if change != nil {
		change(v, file)
	}
	return v
}

// A file name is used if it is a plain name in a folder; a version whose file cannot
// be used is kept, marked, and never downloaded.
func TestFileNames(t *testing.T) {
	s := modrinthtest.New(t)
	c := client(s)
	ctx := context.Background()
	names := map[string]bool{
		"x.jar": true, "TAB v5.0.0.jar": true, "[Fabric] Foo (1.2).jar": true, "a!,'~@#+_-.jar": true, "Café.jar": true,
		strings.Repeat("a", 196) + ".jar": true,
		"../x.jar":                        false, "a/b.jar": false, `a\b.jar`: false, "a..b.jar": false, ".x.jar": false, "-x.jar": false,
		".jar": false, "x.zip": false, "x.jar\n": false, "a\x00b.jar": false, "a\u202eb.jar": false, "\u3164.jar": false, "a\u2800.jar": false, strings.Repeat("a", 197) + ".jar": false,
	}
	answer, hashes := map[string]any{}, []string{}
	for name := range names {
		h := sum([]byte(name))
		answer[h] = wire("Name0001", func(_, f map[string]any) {
			f["filename"], f["hashes"] = name, map[string]any{"sha512": h}
		})
		hashes = append(hashes, h)
	}
	data, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	s.Raw(data)
	got, err := c.Identify(ctx, hashes)
	if err != nil {
		t.Fatal(err)
	}
	for name, ok := range names {
		v, found := got[sum([]byte(name))]
		if !found || v.BadFile == ok {
			t.Errorf("%q: found %v, bad file %v", name, found, v.BadFile)
			continue
		}
		f, _ := v.Primary()
		err := c.Download(ctx, f, filepath.Join(t.TempDir(), "x.jar"))
		if refused := err != nil && errKey(t, err) == "mods.bad_answer"; refused == ok {
			t.Errorf("%q: download %v", name, err)
		}
	}
}

func TestOddAnswersDegrade(t *testing.T) {
	s := modrinthtest.New(t)
	c := client(s)
	ctx := context.Background()
	odd := map[string]func(v, file map[string]any){
		"otherGame":    func(v, _ map[string]any) { v["game_versions"] = list("26.4") },
		"alpha":        func(v, _ map[string]any) { v["version_type"] = "alpha" },
		"betaOnStable": func(v, _ map[string]any) { v["version_type"] = "beta" },
		"otherLoader":  func(v, _ map[string]any) { v["loaders"] = list("quilt", "forge") },
		"noFiles":      func(v, _ map[string]any) { v["files"] = []any{} },
		"escape":       func(_, f map[string]any) { f["filename"] = "../x.jar" },
		"folder":       func(_, f map[string]any) { f["filename"] = "a/b.jar" },
		"shortSum":     func(_, f map[string]any) { f["hashes"] = map[string]any{"sha512": sum(nil)[1:]} },
		"plainHttp":    func(_, f map[string]any) { f["url"] = "http://example.com/x.jar" },
		"noSize":       func(_, f map[string]any) { f["size"] = 0 },
		"sizeText":     func(_, f map[string]any) { f["size"] = "10" },
		"badDate":      func(v, _ map[string]any) { v["date_published"] = "yesterday" },
		"badID":        func(v, _ map[string]any) { v["id"] = "../x" },
		"numberID":     func(v, _ map[string]any) { v["id"] = 5 },
		"badProj":      func(v, _ map[string]any) { v["project_id"] = "" },
		"notPrime": func(v, f map[string]any) {
			v["files"] = []any{f, map[string]any{"url": "https://cdn.modrinth.com/x.jar", "filename": "../x.jar",
				"primary": true, "size": 10, "hashes": map[string]any{"sha512": sum(nil)}}}
			f["primary"] = false
		},
		// a good update, but not the file asked about
		"newFile": func(_, f map[string]any) { f["hashes"] = map[string]any{"sha512": sum([]byte("someone else"))} },
	}
	good := wire("Good0001", func(v, _ map[string]any) {
		v["dependencies"] = []any{
			map[string]any{"project_id": "P7dR8mSH", "version_id": "../x", "dependency_type": "required"},
			map[string]any{"project_id": nil, "version_id": "VeRs0001", "dependency_type": "required"},
			map[string]any{"project_id": "a/b", "version_id": nil, "dependency_type": "incompatible"},
		}
	})
	answer := map[string]any{sum([]byte("Good0001")): good}
	hashes := []string{sum([]byte("Good0001"))}
	for name, change := range odd {
		answer[sum([]byte(name))] = wire(name, change)
		hashes = append(hashes, sum([]byte(name)))
	}
	data, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	s.Raw(data)
	kept := func(got map[string]mods.Version) []string {
		var ids []string
		for _, v := range got {
			id := v.ID
			if v.BadFile {
				id += "!"
			}
			ids = append(ids, id)
		}
		slices.Sort(ids)
		return ids
	}

	got, err := c.Latest(ctx, hashes, "fabric", "26.3", false)
	if err != nil {
		t.Fatal(err)
	}
	if ids := kept(got); !slices.Equal(ids, []string{"Good0001", "escape!", "folder!", "newFile", "noSize!", "notPrime!", "plainHttp!", "shortSum!"}) {
		t.Errorf("Latest kept %v", ids)
	}
	wantDeps := []mods.Dep{{Project: "P7dR8mSH", Required: true}, {Version: "VeRs0001", Required: true}}
	if d := got[sum([]byte("Good0001"))].Deps; !reflect.DeepEqual(d, wantDeps) {
		t.Errorf("deps = %+v, want %+v", d, wantDeps)
	}
	got, err = c.Identify(ctx, hashes)
	if err != nil {
		t.Fatal(err)
	}
	if ids := kept(got); !slices.Equal(ids, []string{"Good0001", "alpha", "betaOnStable", "escape!", "folder!", "noSize!", "notPrime!", "otherGame", "otherLoader", "plainHttp!"}) {
		t.Errorf("Identify kept %v", ids)
	}
	if got, err := c.Identify(ctx, []string{sum([]byte("absent"))}); err != nil || len(got) != 0 {
		t.Errorf("a version not asked for was kept: %v, %v", got, err)
	}

	s.Raw([]byte(`[{"id":"AAAA1111","title":"A"},{"id":5,"title":"B"},{"id":"BBBB2222","title":["B"]}]`))
	if got, err := c.Projects(ctx, []string{"AAAA1111", "BBBB2222"}); err != nil || !reflect.DeepEqual(got, map[string]mods.Project{"AAAA1111": {ID: "AAAA1111", Title: "A"}}) {
		t.Errorf("projects: %v, %v", got, err)
	}
	versions, err := json.Marshal([]any{wire("numberID", odd["numberID"]), wire("ProjGood", func(v, _ map[string]any) { v["project_id"] = "P7dR8mSH" })})
	if err != nil {
		t.Fatal(err)
	}
	s.Raw(versions)
	if v, ok, err := c.ProjectLatest(ctx, "P7dR8mSH", "fabric", "26.3", false); err != nil || !ok || v.ID != "ProjGood" {
		t.Errorf("project versions: %+v, %v, %v", v, ok, err)
	}

	// An older version whose file can be used goes before a newer one whose cannot.
	project := func(v map[string]any) { v["project_id"] = "P7dR8mSH" }
	older := wire("ProjGood", func(v, _ map[string]any) { project(v) })
	newer := wire("ProjOdd", func(v, f map[string]any) {
		project(v)
		v["date_published"], f["filename"] = "2026-12-02T10:00:00Z", "../x.jar"
	})
	for _, tt := range []struct {
		answer []any
		want   string
		bad    bool
	}{{[]any{newer, older}, "ProjGood", false}, {[]any{older, newer}, "ProjGood", false}, {[]any{newer}, "ProjOdd", true}} {
		data, err := json.Marshal(tt.answer)
		if err != nil {
			t.Fatal(err)
		}
		s.Raw(data)
		if v, ok, err := c.ProjectLatest(ctx, "P7dR8mSH", "fabric", "26.3", false); err != nil || !ok || v.ID != tt.want || v.BadFile != tt.bad {
			t.Errorf("project versions: %+v, %v, %v; want %s", v, ok, err, tt.want)
		}
	}

	s.Raw(bytes.Repeat([]byte(" "), 9<<20))
	if _, err := c.Identify(ctx, hashes); err == nil || errKey(t, err) != "fetch.too_big" {
		t.Errorf("9 MiB: err = %v, want fetch.too_big", err)
	}
	s.Raw(nil)

	for _, code := range []int{429, 503} {
		s.Fail(code)
		before := len(s.Hits())
		if _, err := c.Latest(ctx, hashes, "fabric", "26.3", false); err == nil || errKey(t, err) != "fetch.http_status" {
			t.Errorf("%d: err = %v, want fetch.http_status", code, err)
		}
		if n := len(s.Hits()) - before; n != 1 {
			t.Errorf("%d: %d requests, want 1", code, n)
		}
	}
}

func TestDownloadURLsFollowTheAPI(t *testing.T) {
	answer, err := json.Marshal(map[string]any{
		sum([]byte("Safe0001")):  wire("Safe0001", nil),
		sum([]byte("Local0001")): wire("Local0001", func(_, f map[string]any) { f["url"] = "http://127.0.0.1:1/x.jar" }),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(answer) }))
	defer srv.Close()
	c := mods.NewClient("test")
	c.API, c.HTTP = srv.URL+"/v2", srv.Client()

	got, err := c.Identify(context.Background(), []string{sum([]byte("Safe0001")), sum([]byte("Local0001"))})
	if err != nil {
		t.Fatal(err)
	}
	if safe, ok := got[sum([]byte("Safe0001"))]; !ok || safe.BadFile || !got[sum([]byte("Local0001"))].BadFile {
		t.Errorf("with an https API, a plain http file can be used: %v", got)
	}
	f := mods.File{URL: "http://127.0.0.1:1/x.jar", Name: "x.jar", SHA512: sum([]byte("x")), Size: 1}
	if err := mods.NewClient("test").Download(context.Background(), f, filepath.Join(t.TempDir(), "x.jar")); err == nil || errKey(t, err) != "mods.bad_answer" {
		t.Errorf("real API, loopback file: err = %v, want mods.bad_answer", err)
	}
}

func TestDownloadKeepsAFileThatAppears(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.jar")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		os.WriteFile(path, []byte("theirs"), 0o644)
		w.Write([]byte("x"))
	}))
	defer srv.Close()
	c := mods.NewClient("test")
	c.API = srv.URL + "/v2"
	f := mods.File{URL: srv.URL + "/x.jar", Name: "x.jar", SHA512: sum([]byte("x")), Size: 1}
	if err := c.Download(context.Background(), f, path); err == nil {
		t.Fatal("downloaded over a file")
	}
	if data, _ := os.ReadFile(path); string(data) != "theirs" {
		t.Errorf("the file that appeared was removed or changed: %q", data)
	}
}

func TestProjectVersions(t *testing.T) {
	v := func(id, kind string, at int, loaders []string, games ...string) modrinthtest.Version {
		return modrinthtest.Version{ID: id, Project: "P7dR8mSH", Type: kind, Published: day.Add(time.Duration(at) * time.Hour),
			Games: games, Loaders: loaders, Jar: []byte(id)}
	}
	fabric, quilt := []string{"fabric"}, []string{"quilt"}
	s := modrinthtest.New(t, v("Api00001", "release", 0, fabric, "26.3", "26.2"), v("Api00002", "beta", 1, fabric, "26.4"),
		v("Api00003", "release", 2, quilt, "26.4"))
	c := client(s)
	ctx := context.Background()

	got, err := c.ProjectVersions(ctx, "P7dR8mSH", "fabric")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, v := range got {
		ids = append(ids, v.ID)
	}
	if !slices.Equal(ids, []string{"Api00002", "Api00001"}) {
		t.Errorf("versions %q", ids)
	}
	if h := s.Hits(); len(h) != 1 || h[0] != `GET /v2/project/P7dR8mSH/version?include_changelog=false&loaders=%5B%22fabric%22%5D` {
		t.Errorf("hits %q", h)
	}
	for _, tt := range [][2]string{{"../x", "fabric"}, {"P7dR8mSH", "vanilla"}} {
		if got, err := c.ProjectVersions(ctx, tt[0], tt[1]); err != nil || got != nil || len(s.Hits()) != 1 {
			t.Errorf("%q was asked for: %v, %v", tt, got, err)
		}
	}

	// What cannot be read, or is of another project or loader, is left out; only so many are read.
	project := func(v, _ map[string]any) { v["project_id"] = "P7dR8mSH" }
	answer := []any{wire("Good0001", project), wire("BadDate1", func(v, f map[string]any) { project(v, f); v["date_published"] = "today" }),
		wire("Other001", nil), wire("Quilt001", func(v, f map[string]any) { project(v, f); v["loaders"] = list("quilt") })}
	for range 5000 {
		answer = append(answer, wire("Late0001", project))
	}
	data, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	s.Raw(data)
	got, err = c.ProjectVersions(ctx, "P7dR8mSH", "fabric")
	if err != nil || len(got) != 4997 || got[0].ID != "Good0001" {
		t.Errorf("odd answer: %d versions, %v", len(got), err)
	}
	s.Raw(nil)
	s.Fail(503)
	if _, err := c.ProjectVersions(ctx, "P7dR8mSH", "fabric"); err == nil || errKey(t, err) != "fetch.http_status" {
		t.Errorf("a failure: %v", err)
	}
}

func TestSupports(t *testing.T) {
	v := func(number, kind string, at int, games ...string) mods.Version {
		return mods.Version{Number: number, Type: kind, Published: day.Add(time.Duration(at) * time.Hour), Games: games}
	}
	versions := []mods.Version{
		v("3.0", "release", 5, "26.4"),
		v("3.1-beta", "beta", 6, "26.4"),
		v("2.9", "release", 1, "26.3", "26.3.1"),
		v("3.0", "release", 4, "26.3"),
		v("2.5-alpha", "alpha", 0, "26.2"),
		v("2.6-beta", "beta", 2, "26.2"),
		v("1.0", "release", 0, "1.20.1", "weird", "1.21", "26.1-pre1"),
		v("0.9", "snapshot", 9, "26.1"),
		v("bad\x1b[2J", "release", 9, "26.0"),
		v("1.0", "release", 0, "bad\ngame", ""),
		v("4.0", "release", 9),
	}
	got, more := mods.Supports(versions, []string{"26.4", "26.3.1", "26.3", "26.2", "26.1"})
	want := []mods.Support{
		{Game: "26.4", Number: "3.0"},
		{Game: "26.3.1", Number: "2.9"},
		{Game: "26.3", Number: "3.0"},
		{Game: "26.2", Number: "2.6-beta", Beta: true},
		{Game: "26.1-pre1", Number: "1.0"},
		{Game: "1.21", Number: "1.0"},
		{Game: "1.20.1", Number: "1.0"},
		{Game: "weird", Number: "1.0"},
	}
	if !reflect.DeepEqual(got, want) || more {
		t.Errorf("got  %+v, %v\nwant %+v", got, more, want)
	}
	if got, more := mods.Supports(nil, nil); len(got) != 0 || more {
		t.Errorf("none: %+v, %v", got, more)
	}

	// Only the newest games are given.
	many := v("1.0", "release", 0)
	for i := range mods.MaxGames + 100 {
		many.Games = append(many.Games, fmt.Sprintf("1.0.%d", i))
	}
	got, more = mods.Supports([]mods.Version{many}, []string{"1.0.3"})
	if len(got) != mods.MaxGames || !more || got[0].Game != "1.0.3" || got[1].Game != "1.0.599" || got[len(got)-1].Game != "1.0.101" {
		t.Errorf("%d games, more %v, first %+v, last %+v", len(got), more, got[:2], got[len(got)-1])
	}
}

func TestGamesOf(t *testing.T) {
	v := mods.Version{Games: []string{"1.21.4", "26.3", "24w14a", "1.21.10", "bad\x1b", "1.21.5-rc1"}}
	if got, want := mods.GamesOf(v), []string{"26.3", "1.21.10", "1.21.4"}; !slices.Equal(got, want) {
		t.Errorf("GamesOf = %q, want %q", got, want)
	}
	if got := mods.GamesOf(mods.Version{Games: []string{"24w14a"}}); got != nil {
		t.Errorf("no readable game: %q", got)
	}
	var many mods.Version
	for i := range 100 {
		many.Games = append(many.Games, fmt.Sprintf("1.0.%d", i))
	}
	got := mods.GamesOf(many)
	if len(got) != state.MaxKnownGames || got[0] != "1.0.99" || got[len(got)-1] != "1.0.36" {
		t.Errorf("%d games: %q", len(got), got)
	}
}
