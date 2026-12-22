// SPDX-License-Identifier: GPL-3.0-only

package loader

import (
	"context"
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

func (f *fake) vanilla(t *testing.T) Loader {
	t.Helper()
	l, err := f.client().Get("vanilla")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// packages counts the requests for version documents.
func (f *fake) packages() []string {
	var got []string
	f.hits.Range(func(path, _ any) bool {
		if strings.HasPrefix(path.(string), "/v1/packages/") {
			got = append(got, path.(string))
		}
		return true
	})
	return got
}

func TestVanillaVersions(t *testing.T) {
	f := newFake(t)
	got, err := f.vanilla(t).Versions(context.Background(), Stable)
	if err != nil {
		t.Fatal(err)
	}
	// The recording also has snapshots, a release candidate and old betas and
	// alphas, newest first.
	if want := []string{"26.3", "26.2", "26.1"}; !slices.Equal(got, want) {
		t.Errorf("Versions = %v, want %v", got, want)
	}
	if p := f.packages(); len(p) != 0 {
		t.Errorf("fetched %v to list the versions", p)
	}
}

func TestVanillaVersionsSkipsWhatCannotBeAFileName(t *testing.T) {
	f := newFake(t)
	f.overrides["/mc/game/version_manifest_v2.json"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"versions": [{"id": "../26.5", "type": "release"}, {"id": "26.4", "type": "release"}]}`))
	}
	if got, err := f.vanilla(t).Versions(context.Background(), Stable); err != nil || !slices.Equal(got, []string{"26.4"}) {
		t.Errorf("Versions = %v, %v", got, err)
	}
	f.overrides["/mc/game/version_manifest_v2.json"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"versions": [{"id": "26.4-snapshot-1", "type": "snapshot"}]}`))
	}
	_, err := f.vanilla(t).Versions(context.Background(), Stable)
	var le *i18n.Error
	if !errors.As(err, &le) || le.Msg.Key != "vanilla.no_game" {
		t.Fatalf("err = %v", err)
	}
	wantMessage(t, err, "Mojang")
}

func TestVanillaResolve(t *testing.T) {
	f := newFake(t)
	got, err := f.vanilla(t).Resolve(context.Background(), "26.3", Stable)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		JavaVersion struct{ MajorVersion int } `json:"javaVersion"`
	}
	if err := json.Unmarshal(f.files["version-26.3.json"], &doc); err != nil || doc.JavaVersion.MajorVersion == 0 {
		t.Fatalf("recording: %v", err)
	}
	want := Release{
		Loader: "vanilla", Game: "26.3", JavaMajor: doc.JavaVersion.MajorVersion,
		Files: []File{{
			URL: f.srv.URL + "/objects/server.jar", Path: "server.jar", Size: int64(f.declaredSize),
			Hash: "sha1", Sum: f.declaredSHA1, Game: true,
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestVanillaResolveJavaOfTheDocument(t *testing.T) {
	f := newFake(t)
	var doc map[string]any
	json.Unmarshal(f.files["version-26.3.json"], &doc)
	doc["javaVersion"] = map[string]any{"component": "java-runtime-zeta", "majorVersion": 27}
	f.files["version-26.3.json"], _ = json.Marshal(doc)
	if r, err := f.vanilla(t).Resolve(context.Background(), "26.3", Stable); err != nil || r.JavaMajor != 27 {
		t.Errorf("JavaMajor = %d, %v", r.JavaMajor, err)
	}
}

// Asked for a version that Mojang does not release, it fails rather than give
// another. Snapshots are test versions: see TestResolveRefusesUnstableWithoutOptIn.
func TestVanillaResolveNeverSubstitutes(t *testing.T) {
	for _, v := range []string{"26.5", "26.4", "26.3.1", "b1.7.3", "rd-132211"} {
		t.Run(v, func(t *testing.T) {
			f := newFake(t)
			r, err := f.vanilla(t).Resolve(context.Background(), v, Stable)
			if err == nil {
				t.Fatalf("got %+v", r)
			}
			var le *i18n.Error
			if !errors.As(err, &le) || le.Msg.Key != "vanilla.unknown_version" {
				t.Errorf("err = %v", err)
			}
			wantMessage(t, err, v)
			if p := f.packages(); len(p) != 0 {
				t.Errorf("fetched %v", p)
			}
		})
	}
}

func TestVanillaResolveRejectsUnsafeVersions(t *testing.T) {
	f := newFake(t)
	for _, v := range []string{"", "../x", "a/b", "1..2", "-x", "26.3?x=1", "a b"} {
		if _, err := f.vanilla(t).Resolve(context.Background(), v, Stable); err == nil {
			t.Errorf("%q accepted", v)
		} else {
			wantMessage(t, err, v)
		}
	}
	n := 0
	f.hits.Range(func(any, any) bool { n++; return true })
	if n != 0 {
		t.Errorf("%d requests made for invalid versions", n)
	}
}

func TestVanillaResolveChecksTheVersionDocument(t *testing.T) {
	f := newFake(t)
	f.overrides["/v1/packages/26.3.json"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write(append(f.versionDoc(), ' '))
	}
	_, err := f.vanilla(t).Resolve(context.Background(), "26.3", Stable)
	wantMessage(t, err, "26.3.json")
}

func installVanilla(t *testing.T, f *fake, dir string, progress func(string)) (instance.Manifest, error) {
	t.Helper()
	c := f.client()
	l, err := c.Get("vanilla")
	if err != nil {
		t.Fatal(err)
	}
	r, err := l.Resolve(context.Background(), "26.3", Stable)
	if err != nil {
		t.Fatal(err)
	}
	return c.Install(context.Background(), dir, l, r, progress)
}

func TestVanillaInstall(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	var steps []string
	m, err := installVanilla(t, f, dir, func(s string) { steps = append(steps, s) })
	if err != nil {
		t.Fatal(err)
	}
	want := instance.Manifest{Loader: "vanilla", GameVersion: "26.3", JavaMajor: 25, GameJarSHA1: sha1Hex(f.game)}
	if m != want {
		t.Errorf("manifest %+v, want %+v", m, want)
	}
	if got, err := instance.ReadManifest(dir); err != nil || got != want {
		t.Errorf("manifest on disk %+v, %v", got, err)
	}
	if err := instance.Check(dir); err != nil {
		t.Errorf("Check: %v", err)
	}
	wantFile(t, filepath.Join(dir, "server.jar"), string(f.game))
	wantFile(t, filepath.Join(dir, "eula.txt"), "eula=true\n")
	if got := entries(t, dir); !slices.Equal(got, []string{"eula.txt", "mcsctl.json", "server.jar"}) {
		t.Errorf("entries %v", got)
	}
	if want := []string{"loader.step.game", "loader.step.verify", "loader.step.install"}; !slices.Equal(steps, want) {
		t.Errorf("steps %v, want %v", steps, want)
	}
	if n := f.downloads(); n != 1 {
		t.Errorf("%d downloads, want only Mojang's jar", n)
	}
}

func TestVanillaInstallChecksTheSHA1(t *testing.T) {
	f := newFake(t)
	f.game = zipOf(t, "version.json", `{"id": "26.3", "name": "26.3", "java_version": 25, "x": 1}`)
	dir := t.TempDir()
	_, err := installVanilla(t, f, dir, nil)
	wantMessage(t, err, "server.jar")
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// Mojang's SHA-1 is of a jar of another version: the check of what was
// downloaded stops it before anything is placed.
func TestVanillaInstallOfAJarOfAnotherVersion(t *testing.T) {
	f := newFake(t)
	f.game = zipOf(t, "version.json", `{"id": "26.2", "name": "26.2", "java_version": 25}`)
	f.declaredSize, f.declaredSHA1 = len(f.game), sha1Hex(f.game)
	dir := t.TempDir()
	_, err := installVanilla(t, f, dir, nil)
	var mm *instance.MismatchError
	if !errors.As(err, &mm) || *mm != (instance.MismatchError{Manifest: "26.3", Jar: "26.2"}) {
		t.Fatalf("err = %v", err)
	}
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestVanillaAndFabricReleasesAreNotInterchangeable(t *testing.T) {
	f := newFake(t)
	c := f.client()
	v, fab := f.vanilla(t), f.fabric(t)
	for _, tt := range []struct {
		l Loader
		r Release
	}{{v, f.release(t)}, {fab, mustResolve(t, v, "26.3")}} {
		dir := t.TempDir()
		if _, err := c.Install(context.Background(), dir, tt.l, tt.r, nil); err == nil {
			t.Errorf("%s installed a release of %s", tt.l.Name(), tt.r.Loader)
		} else {
			wantMessage(t, err, "26.3")
		}
		if left := entries(t, dir); len(left) != 0 {
			t.Errorf("left %v", left)
		}
	}
	if n := f.downloads(); n != 0 {
		t.Errorf("%d downloads", n)
	}
}

func mustResolve(t *testing.T, l Loader, game string) Release {
	t.Helper()
	r, err := l.Resolve(context.Background(), game, Stable)
	if err != nil {
		t.Fatal(fmt.Errorf("%s %s: %w", l.Name(), game, err))
	}
	return r
}

// A version that Mojang gives without a server says so, and does not blame the address.
func TestAVersionWithoutAServerSaysSo(t *testing.T) {
	doc := `{"javaVersion":{"majorVersion":8},"downloads":{"client":{"url":"https://piston-data.mojang.com/x/client.jar","sha1":"` + strings.Repeat("a", 40) + `","size":1}}}`
	_, err := serverOf("a1.0.4", "https://piston-meta.mojang.com/v1/packages/x/a1.0.4.json", []byte(doc))
	var e *i18n.Error
	if !errors.As(err, &e) || e.Msg.Key != "loader.no_server" || e.Msg.Args[0] != "a1.0.4" {
		t.Fatalf("got %v", err)
	}
}
