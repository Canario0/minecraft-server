// SPDX-License-Identifier: GPL-3.0-only

package loader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
)

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (f *fake) paperLoader(t *testing.T) Loader {
	t.Helper()
	l, err := f.client().Get("paper")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// requested returns the paths asked for that start with prefix, sorted.
func (f *fake) requested(prefix string) []string {
	var got []string
	f.hits.Range(func(path, _ any) bool {
		if strings.HasPrefix(path.(string), prefix) {
			got = append(got, path.(string))
		}
		return true
	})
	slices.Sort(got)
	return got
}

// serveBuilds makes the fake answer for the builds of every version with these,
// newest first: id and channel, each with a download of its own on the fake.
func (f *fake) serveBuilds(builds ...any) {
	f.serveBuildsOf("", builds...)
}

// serveBuildsOf is serveBuilds for only the builds of version, or of every one
// if version is empty.
func (f *fake) serveBuildsOf(version string, builds ...any) {
	var list []map[string]any
	for i := 0; i < len(builds); i += 2 {
		list = append(list, map[string]any{
			"id": builds[i], "time": "2026-12-12T21:58:22Z", "channel": builds[i+1], "commits": []any{},
			"downloads": map[string]any{"server:default": map[string]any{
				"name": "paper.jar", "url": f.srv.URL + "/objects/paper.jar?build=" + jsonText(builds[i]),
				"checksums": map[string]any{"sha256": f.paperSHA256}, "size": f.paperSize,
			}},
		})
	}
	data, _ := json.Marshal(list)
	paths := []string{"/v3/projects/paper/versions/" + version + "/builds"}
	if version == "" {
		paths = []string{"/v3/projects/paper/versions/26.3/builds", "/v3/projects/paper/versions/26.2/builds"}
	}
	for _, p := range paths {
		f.overrides[p] = func(w http.ResponseWriter, r *http.Request) { w.Write(data) }
	}
}

func jsonText(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

func TestPaperOnlyStable(t *testing.T) {
	f := newFake(t)
	f.serveBuilds(50, "ALPHA", 49, "BETA", 48, "STABLE", 47, "STABLE")
	r, err := f.paperLoader(t).Resolve(context.Background(), "26.3", Stable)
	if err != nil {
		t.Fatal(err)
	}
	if r.Build != "48" || r.Files[0].URL != f.srv.URL+"/objects/paper.jar?build=48" {
		t.Errorf("build %q from %s, want the newest STABLE one, 48", r.Build, r.Files[0].URL)
	}

	// Without a stable build there is nothing to install, and no other version
	// takes its place. A BETA one would need the opt-in: see
	// TestResolveRefusesUnstableWithoutOptIn.
	f = newFake(t)
	f.serveBuilds(50, "ALPHA")
	r, err = f.paperLoader(t).Resolve(context.Background(), "26.3", Stable)
	if err == nil {
		t.Fatalf("got %+v", r)
	}
	var le *i18n.Error
	if !errors.As(err, &le) || le.Msg.Key != "paper.no_stable" {
		t.Fatalf("err = %v", err)
	}
	wantMessage(t, err, "26.3")
	if got := f.requested("/v3/projects/paper/versions/"); !slices.Equal(got, []string{"/v3/projects/paper/versions/26.3/builds"}) {
		t.Errorf("asked for %v", got)
	}
	if n := f.downloads(); n != 0 {
		t.Errorf("%d downloads", n)
	}
}

// The recording has an ALPHA and a BETA build after the stable ones, as Fill
// lists 26.3's.
func TestPaperResolveFiles(t *testing.T) {
	f := newFake(t)
	got, err := f.paperLoader(t).Resolve(context.Background(), "26.3", Stable)
	if err != nil {
		t.Fatal(err)
	}
	want := Release{
		Loader: "paper", Game: "26.3", Build: "277", JavaMajor: 25,
		Files: []File{
			{URL: f.srv.URL + "/objects/paper.jar", Path: "paper.jar", Size: int64(f.paperSize), Hash: "sha256", Sum: f.paperSHA256},
			{URL: f.srv.URL + "/objects/server.jar", Path: "cache/mojang_26.3.jar", Size: int64(f.declaredSize), Hash: "sha1", Sum: f.declaredSHA1, Game: true},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// Java is the newest that either Mojang or Paper asks for.
func TestPaperResolveJava(t *testing.T) {
	setFill := func(f *fake, java any) {
		var doc map[string]any
		json.Unmarshal(f.files["paper/version-26.3.json"], &doc)
		v := doc["version"].(map[string]any)
		if java == nil {
			delete(v, "java")
		} else {
			v["java"].(map[string]any)["version"].(map[string]any)["minimum"] = java
		}
		f.files["paper/version-26.3.json"], _ = json.Marshal(doc)
	}
	setMojang := func(f *fake, java int) {
		var doc map[string]any
		json.Unmarshal(f.files["version-26.3.json"], &doc)
		doc["javaVersion"] = map[string]any{"component": "java-runtime-zeta", "majorVersion": java}
		f.files["version-26.3.json"], _ = json.Marshal(doc)
	}
	for _, tt := range []struct {
		fill   any
		mojang int
		want   int
	}{{27, 25, 27}, {25, 27, 27}, {nil, 26, 26}} {
		f := newFake(t)
		setFill(f, tt.fill)
		setMojang(f, tt.mojang)
		if r, err := f.paperLoader(t).Resolve(context.Background(), "26.3", Stable); err != nil || r.JavaMajor != tt.want {
			t.Errorf("Fill %v, Mojang %d: JavaMajor = %d, %v; want %d", tt.fill, tt.mojang, r.JavaMajor, err, tt.want)
		}
	}
}

func TestPaperUserAgent(t *testing.T) {
	f := newFake(t)
	c := f.client()
	c.Version = "1.2.3"
	l, _ := c.Get("paper")
	if _, err := l.Versions(context.Background(), Stable); err != nil {
		t.Fatal(err)
	}
	r, err := l.Resolve(context.Background(), "26.3", Stable)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Install(context.Background(), t.TempDir(), l, r, nil); err != nil {
		t.Fatal(err)
	}
	paths := append(f.requested("/v3/"), "/objects/paper.jar")
	if len(paths) < 4 {
		t.Fatalf("asked for %v", paths)
	}
	for _, p := range paths {
		if ua, _ := f.hits.Load(p); ua != "mcsctl/1.2.3 (https://github.com/Canario0/minecraft-server)" {
			t.Errorf("%s: user agent %q", p, ua)
		}
	}
}

func TestPaperVersions(t *testing.T) {
	f := newFake(t)
	// Paper lists 26.4 and its release candidates, which Mojang has not
	// released, and 26.1.1 and 26.1.2 but not 26.1.
	got, err := f.paperLoader(t).Versions(context.Background(), Stable)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"26.3", "26.2"}; !slices.Equal(got, want) {
		t.Errorf("Versions = %v, want %v", got, want)
	}
	if p := f.packages(); len(p) != 0 {
		t.Errorf("fetched %v to list the versions", p)
	}

	// Only versions with a stable build.
	f = newFake(t)
	f.serveBuildsOf("26.2", 10, "BETA")
	if got, err := f.paperLoader(t).Versions(context.Background(), Stable); err != nil || !slices.Equal(got, []string{"26.3"}) {
		t.Errorf("Versions = %v, %v", got, err)
	}

	// A pre-release is not a release, even if Mojang lists it.
	f = newFake(t)
	f.overrides["/v3/projects/paper"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"project": {"id": "paper", "name": "Paper"}, "versions": {"26.4": ["26.4-pre1"], "26.3": ["26.3", "../26.3"]}}`))
	}
	f.overrides["/mc/game/version_manifest_v2.json"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"versions": [{"id": "26.4-pre1", "type": "snapshot"}, {"id": "../26.3", "type": "release"}, {"id": "26.3", "type": "release"}]}`))
	}
	if got, err := f.paperLoader(t).Versions(context.Background(), Stable); err != nil || !slices.Equal(got, []string{"26.3"}) {
		t.Errorf("Versions = %v, %v", got, err)
	}
	if got := f.requested("/v3/projects/paper/versions/"); !slices.Equal(got, []string{"/v3/projects/paper/versions/26.3/builds"}) {
		t.Errorf("asked for %v", got)
	}

	// None: an error, not an empty list.
	f = newFake(t)
	f.serveBuilds(10, "ALPHA")
	_, err = f.paperLoader(t).Versions(context.Background(), Stable)
	var le *i18n.Error
	if !errors.As(err, &le) || le.Msg.Key != "paper.no_game" {
		t.Fatalf("err = %v", err)
	}
	wantMessage(t, err, "Paper")
}

// A list of builds that cannot be read leaves out its version, unless it may be
// the newest with a stable build: that is the one a setup takes by default.
func TestPaperVersionsWhenABuildListFails(t *testing.T) {
	fails := func(f *fake, version string) {
		f.overrides["/v3/projects/paper/versions/"+version+"/builds"] = func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "no", 503)
		}
	}

	f := newFake(t)
	fails(f, "26.2")
	c := f.client()
	var logged []string
	c.Logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	l, _ := c.Get("paper")
	if got, err := l.Versions(context.Background(), Stable); err != nil || !slices.Equal(got, []string{"26.3"}) {
		t.Errorf("Versions = %v, %v", got, err)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "26.2") || !strings.Contains(logged[0], "503") {
		t.Errorf("logged %q", logged)
	}

	// Without a log it says nothing.
	f = newFake(t)
	fails(f, "26.2")
	if got, err := f.paperLoader(t).Versions(context.Background(), Stable); err != nil || !slices.Equal(got, []string{"26.3"}) {
		t.Errorf("Versions = %v, %v", got, err)
	}

	// The newest cannot be known.
	f = newFake(t)
	fails(f, "26.3")
	if got, err := f.paperLoader(t).Versions(context.Background(), Stable); err == nil {
		t.Fatalf("got %v", got)
	} else {
		wantMessage(t, err, "26.3")
	}
	f = newFake(t)
	f.serveBuildsOf("26.3", 10, "BETA")
	fails(f, "26.2")
	if got, err := f.paperLoader(t).Versions(context.Background(), Stable); err == nil {
		t.Fatalf("got %v", got)
	} else {
		wantMessage(t, err, "26.2")
	}
}

// Asked for a version that Paper or Mojang does not release, it fails rather
// than give another, and downloads nothing.
func TestPaperResolveNeverSubstitutes(t *testing.T) {
	for _, v := range []string{"26.1", "26.4", "26.4-rc-1", "26.3-rc1", "26.5", "26.3.1"} {
		t.Run(v, func(t *testing.T) {
			f := newFake(t)
			r, err := f.paperLoader(t).Resolve(context.Background(), v, Stable)
			if err == nil {
				t.Fatalf("got %+v", r)
			}
			var le *i18n.Error
			if !errors.As(err, &le) || le.Msg.Key != "paper.unknown_version" {
				t.Errorf("err = %v", err)
			}
			wantMessage(t, err, v)
			if p := f.packages(); len(p) != 0 {
				t.Errorf("fetched %v", p)
			}
			if got := f.requested("/v3/projects/paper/versions/"); len(got) != 0 {
				t.Errorf("asked for %v", got)
			}
		})
	}
}

func TestPaperResolveRejectsUnsafeVersions(t *testing.T) {
	f := newFake(t)
	for _, v := range []string{"", "../x", "a/b", "1..2", "-x", "26.3?x=1", "a b"} {
		if _, err := f.paperLoader(t).Resolve(context.Background(), v, Stable); err == nil {
			t.Errorf("%q accepted", v)
		} else {
			wantMessage(t, err, v)
		}
	}
	if got := f.requested("/"); len(got) != 0 {
		t.Errorf("asked for %v", got)
	}
}

func TestPaperResolveRejectsBadDownloads(t *testing.T) {
	for name, change := range map[string]func(f *fake, d map[string]any){
		"no sha256":    func(f *fake, d map[string]any) { d["checksums"] = map[string]any{} },
		"bad sha256":   func(f *fake, d map[string]any) { d["checksums"] = map[string]any{"sha256": "abc"} },
		"size zero":    func(f *fake, d map[string]any) { d["size"] = 0 },
		"size huge":    func(f *fake, d map[string]any) { d["size"] = 1 << 40 },
		"plain http":   func(f *fake, d map[string]any) { d["url"] = "http://fill-data.papermc.io/paper.jar" },
		"no download":  func(f *fake, d map[string]any) { delete(d, "url") },
		"bad build id": nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.overrides["/v3/projects/paper/versions/26.3/builds"] = func(w http.ResponseWriter, r *http.Request) {
				var builds []map[string]any
				json.Unmarshal(f.paperBuilds(), &builds)
				if change == nil {
					builds[0]["id"] = -1
				} else {
					change(f, builds[0]["downloads"].(map[string]any)["server:default"].(map[string]any))
				}
				data, _ := json.Marshal(builds)
				w.Write(data)
			}
			if r, err := f.paperLoader(t).Resolve(context.Background(), "26.3", Stable); err == nil {
				t.Fatalf("got %+v", r)
			} else {
				wantMessage(t, err, "")
			}
		})
	}
}

func installPaper(t *testing.T, f *fake, dir string, progress func(string)) (instance.Manifest, error) {
	t.Helper()
	c := f.client()
	l, err := c.Get("paper")
	if err != nil {
		t.Fatal(err)
	}
	return c.Install(context.Background(), dir, l, mustResolve(t, l, "26.3"), progress)
}

func TestPaperInstall(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	var steps []string
	m, err := installPaper(t, f, dir, func(s string) { steps = append(steps, s) })
	if err != nil {
		t.Fatal(err)
	}
	want := instance.Manifest{
		Loader: "paper", GameVersion: "26.3", LoaderVersion: "277", JavaMajor: 25,
		LauncherSHA256: f.paperSHA256, GameJarSHA1: sha1Hex(f.game),
	}
	if m != want {
		t.Errorf("manifest %+v, want %+v", m, want)
	}
	if got, err := instance.ReadManifest(dir); err != nil || got != want {
		t.Errorf("manifest on disk %+v, %v", got, err)
	}
	if err := instance.Check(dir); err != nil {
		t.Errorf("Check: %v", err)
	}
	wantFile(t, filepath.Join(dir, "paper.jar"), string(f.paper))
	wantFile(t, filepath.Join(dir, "cache", "mojang_26.3.jar"), string(f.game))
	wantFile(t, filepath.Join(dir, "eula.txt"), "eula=true\n")
	if got := entries(t, dir); !slices.Equal(got, []string{"cache", "cache/mojang_26.3.jar", "eula.txt", "mcsctl.json", "paper.jar"}) {
		t.Errorf("entries %v", got)
	}
	if want := []string{"paper.step.server", "loader.step.game", "loader.step.verify", "loader.step.install"}; !slices.Equal(steps, want) {
		t.Errorf("steps %v, want %v", steps, want)
	}
	if n := f.downloads(); n != 2 {
		t.Errorf("%d downloads", n)
	}
}

func TestPaperInstallChecksTheSHA256(t *testing.T) {
	f := newFake(t)
	f.paper = zipOf(t, "version.json", `{"id": "26.3", "name": "26.3", "java_version": 25, "x": 1}`)
	f.paperSize = len(f.paper)
	dir := t.TempDir()
	_, err := installPaper(t, f, dir, nil)
	wantMessage(t, err, "paper.jar")
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// Fill's SHA-256 is of a paper.jar of another version: the check of what was
// downloaded stops it before anything is placed.
func TestPaperInstallOfAJarOfAnotherVersion(t *testing.T) {
	f := newFake(t)
	f.paper = zipOf(t, "version.json", `{"id": "26.2", "name": "26.2", "java_version": 25}`)
	f.paperSize, f.paperSHA256 = len(f.paper), sha256Hex(f.paper)
	dir := t.TempDir()
	_, err := installPaper(t, f, dir, nil)
	var mm *instance.MismatchError
	if !errors.As(err, &mm) || *mm != (instance.MismatchError{Manifest: "26.3", Jar: "26.2"}) {
		t.Fatalf("err = %v", err)
	}
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestPaperReleasesAreNotInterchangeable(t *testing.T) {
	f := newFake(t)
	c := f.client()
	p, v := f.paperLoader(t), f.vanilla(t)
	for _, tt := range []struct {
		l Loader
		r Release
	}{{p, mustResolve(t, v, "26.3")}, {p, f.release(t)}, {v, mustResolve(t, p, "26.3")}} {
		dir := t.TempDir()
		if _, err := c.Install(context.Background(), dir, tt.l, tt.r, nil); err == nil {
			t.Errorf("%s installed a release of %s", tt.l.Name(), tt.r.Loader)
		}
		if left := entries(t, dir); len(left) != 0 {
			t.Errorf("left %v", left)
		}
	}
	if n := f.downloads(); n != 0 {
		t.Errorf("%d downloads", n)
	}
}

func TestPaperVersionsCancelled(t *testing.T) {
	f := newFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.overrides["/v3/projects/paper/versions/26.3/builds"] = func(w http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	}
	if got, err := f.paperLoader(t).Versions(ctx, Stable); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, %v", got, err)
	}
}
