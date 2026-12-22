// SPDX-License-Identifier: GPL-3.0-only

package loader

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// testVersions makes Paper list a snapshot that Mojang lists under the same
// name, with BETA builds only, and gives 26.2 only BETA builds and 26.3 a stable
// one.
func (f *fake) testVersions() {
	f.overrides["/v3/projects/paper"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"project": {"id": "paper", "name": "Paper"}, "versions": {"26.4": ["26.4-snapshot-2", "26.4-snapshot-1"], "26.3": ["26.3", "26.3-rc-3"], "26.2": ["26.2"]}}`))
	}
	f.serveBuildsOf("26.4-snapshot-2", 12, "ALPHA", 11, "BETA")
	f.serveBuildsOf("26.4-snapshot-1", 10, "ALPHA") // never offered
	f.serveBuildsOf("26.3", 50, "ALPHA", 49, "BETA", 48, "STABLE")
	f.serveBuildsOf("26.2", 20, "BETA")
}

func TestVersionsOfEachChannel(t *testing.T) {
	for _, tt := range []struct {
		loader           string
		stable, unstable []string
	}{
		// The recordings: Fabric's game versions, some not stable; Mojang's
		// manifest, with snapshots, a release candidate and old alphas and betas.
		{"fabric", []string{"26.4", "26.3", "26.2"}, []string{"26.4.1-rc-1", "26.4", "26.4-rc-2", "26.3", "26.2"}},
		{"vanilla", []string{"26.3", "26.2", "26.1"}, []string{"26.4-snapshot-2", "26.4-snapshot-1", "26.3", "26.3-rc1", "26.2", "26.1"}},
		// Paper names its release candidates otherwise than Mojang: 26.3-rc-3 is
		// not offered, because Mojang has no jar of that name.
		{"paper", []string{"26.3"}, []string{"26.4-snapshot-2", "26.3", "26.2"}},
	} {
		t.Run(tt.loader, func(t *testing.T) {
			f := newFake(t)
			f.testVersions()
			l, err := f.client().Get(tt.loader)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := l.Versions(context.Background(), Stable); err != nil || !slices.Equal(got, tt.stable) {
				t.Errorf("stable: %v, %v; want %v", got, err, tt.stable)
			}
			if got, err := l.Versions(context.Background(), Unstable); err != nil || !slices.Equal(got, tt.unstable) {
				t.Errorf("unstable: %v, %v; want %v", got, err, tt.unstable)
			}
			if n := f.downloads(); n != 0 {
				t.Errorf("%d downloads", n)
			}
		})
	}
}

func TestResolveRefusesUnstableWithoutOptIn(t *testing.T) {
	for _, tt := range []struct{ loader, game, key string }{
		{"fabric", "26.4-rc-2", "loader.unstable"},
		{"vanilla", "26.4-snapshot-1", "loader.unstable"},
		{"vanilla", "26.3-rc1", "loader.unstable"},
		{"paper", "26.4-snapshot-2", "loader.unstable"},
		{"paper", "26.2", "paper.only_beta"},
	} {
		t.Run(tt.loader+" "+tt.game, func(t *testing.T) {
			f := newFake(t)
			f.testVersions()
			l, err := f.client().Get(tt.loader)
			if err != nil {
				t.Fatal(err)
			}
			r, err := l.Resolve(context.Background(), tt.game, Stable)
			var le *i18n.Error
			if !errors.As(err, &le) || le.Msg.Key != tt.key {
				t.Fatalf("got %+v, %v; want %s", r, err, tt.key)
			}
			wantMessage(t, err, tt.game)
			wantMessage(t, err, "--unstable")
			if p := f.packages(); len(p) != 0 {
				t.Errorf("fetched %v", p)
			}
			if n := f.downloads(); n != 0 {
				t.Errorf("%d downloads", n)
			}
		})
	}
}

// docsFor makes Mojang list ids, as snapshots if the recording does not have
// them, each with 26.3's document, which is enough to resolve them.
func (f *fake) docsFor(ids ...string) {
	f.overrides["/mc/game/version_manifest_v2.json"] = func(w http.ResponseWriter, r *http.Request) {
		var manifest struct {
			Versions []map[string]any `json:"versions"`
		}
		json.Unmarshal(f.versionManifest(), &manifest)
		for _, id := range ids {
			i := slices.IndexFunc(manifest.Versions, func(v map[string]any) bool { return v["id"] == id })
			if i < 0 {
				manifest.Versions = append([]map[string]any{{"id": id, "type": "snapshot"}}, manifest.Versions...)
				i = 0
			}
			manifest.Versions[i]["url"] = f.srv.URL + "/v1/packages/" + id + ".json"
			manifest.Versions[i]["sha1"] = sha1Hex(f.versionDoc())
		}
		data, _ := json.Marshal(manifest)
		w.Write(data)
	}
	for _, id := range ids {
		f.overrides["/v1/packages/"+id+".json"] = func(w http.ResponseWriter, r *http.Request) { w.Write(f.versionDoc()) }
	}
}

// With the opt-in, what is resolved says whether it is a test version, and so
// does its manifest.
func TestResolveUnstable(t *testing.T) {
	for _, tt := range []struct {
		loader, game, build string
		unstable            bool
	}{
		{"fabric", "26.3", "0.20.1", false},
		{"fabric", "26.4-rc-2", "0.20.1", true},
		{"vanilla", "26.3", "", false},
		{"vanilla", "26.4-snapshot-1", "", true},
		{"paper", "26.3", "48", false}, // a stable build first, even if a BETA one is newer
		{"paper", "26.4-snapshot-2", "11", true},
	} {
		t.Run(tt.loader+" "+tt.game, func(t *testing.T) {
			f := newFake(t)
			f.testVersions()
			f.docsFor(tt.game)
			f.overrides["/v3/projects/paper/versions/"+tt.game] = func(w http.ResponseWriter, r *http.Request) {
				w.Write(f.files["paper/version-26.3.json"])
			}
			l, err := f.client().Get(tt.loader)
			if err != nil {
				t.Fatal(err)
			}
			r, err := l.Resolve(context.Background(), tt.game, Unstable)
			if err != nil {
				t.Fatal(err)
			}
			if r.Game != tt.game || r.Build != tt.build || r.Unstable != tt.unstable {
				t.Errorf("%s build %q, unstable %v; want %q, %v", r.Game, r.Build, r.Unstable, tt.build, tt.unstable)
			}
			if m := l.Manifest(r, nil); m.Unstable != tt.unstable {
				t.Errorf("manifest %+v", m)
			}
		})
	}
}

// The manifest keeps it, and one of before, without it, is of a stable version.
func TestManifestRecordsUnstable(t *testing.T) {
	f := newFake(t)
	f.serveBuildsOf("26.3", 49, "BETA")
	c := f.client()
	l, err := c.Get("paper")
	if err != nil {
		t.Fatal(err)
	}
	r, err := l.Resolve(context.Background(), "26.3", Unstable)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "server")
	m, err := c.Install(context.Background(), dir, l, r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := instance.ReadManifest(dir); err != nil || !got.Unstable || got != m {
		t.Errorf("manifest %+v, %v", got, err)
	}
	if err := instance.Check(dir); err != nil {
		t.Error(err)
	}
}
