package mods_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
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
		Deps: []mods.Dep{{Project: "P7dR8mSH", Required: true}, {Project: "YL57xq9U", Incompatible: true}}}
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
	for _, h := range hits[:6] {
		if n := len(body(t, h)["hashes"].([]any)); n > 100 {
			t.Errorf("%d hashes in one request", n)
		}
	}
	for _, h := range hits[6:] {
		if !strings.HasPrefix(h, "GET /v2/projects?ids=") {
			t.Errorf("hit %q", h)
		}
	}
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
	if h := s.Hits(); len(h) == 0 || h[0] != `GET /v2/project/P7dR8mSH/version?game_versions=%5B%2226.3%22%5D&loaders=%5B%22fabric%22%5D` {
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

func TestOddAnswersDegrade(t *testing.T) {
	s := modrinthtest.New(t)
	c := client(s)
	ctx := context.Background()
	odd := map[string]func(v, file map[string]any){
		"otherGame": func(v, _ map[string]any) { v["game_versions"] = list("26.4") },
		"noFiles":   func(v, _ map[string]any) { v["files"] = []any{} },
		"escape":    func(_, f map[string]any) { f["filename"] = "../x.jar" },
		"folder":    func(_, f map[string]any) { f["filename"] = "a/b.jar" },
		"shortSum":  func(_, f map[string]any) { f["hashes"] = map[string]any{"sha512": sum(nil)[1:]} },
		"plainHttp": func(_, f map[string]any) { f["url"] = "http://example.com/x.jar" },
		"noSize":    func(_, f map[string]any) { f["size"] = 0 },
		"badDate":   func(v, _ map[string]any) { v["date_published"] = "yesterday" },
		"badID":     func(v, _ map[string]any) { v["id"] = "../x" },
		"badProj":   func(v, _ map[string]any) { v["project_id"] = "" },
		"notPrime": func(v, f map[string]any) {
			v["files"] = []any{f, map[string]any{"url": "https://cdn.modrinth.com/x.jar", "filename": "../x.jar",
				"primary": true, "size": 10, "hashes": map[string]any{"sha512": sum(nil)}}}
			f["primary"] = false
		},
	}
	answer := map[string]any{sum([]byte("good")): wire("Good0001", nil)}
	var hashes []string
	for name, change := range odd {
		h := sum([]byte(name))
		answer[h] = wire(name, change)
		hashes = append(hashes, h)
	}
	hashes = append(hashes, sum([]byte("good")))
	data, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	s.Raw(data)

	got, err := c.Latest(ctx, hashes, "fabric", "26.3", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[sum([]byte("good"))].ID != "Good0001" {
		t.Errorf("got %v, want only the good one", got)
	}
	got, err = c.Identify(ctx, hashes)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[sum([]byte("otherGame"))]; len(got) != 2 || !ok {
		t.Errorf("Identify kept %d, want the good one and the one of another game", len(got))
	}
	if got, err := c.Identify(ctx, hashes[:1]); err != nil || len(got) != 0 {
		t.Errorf("a version not asked for was kept: %v, %v", got, err)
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
