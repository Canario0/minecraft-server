// SPDX-License-Identifier: GPL-3.0-only

package loader

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// serveLoaders makes the fake list these stable Fabric loaders, newest first.
// It returns how many times the list was asked for.
func (f *fake) serveLoaders(versions ...string) *atomic.Int32 {
	var list []map[string]any
	for _, v := range versions {
		list = append(list, map[string]any{"version": v, "stable": true})
	}
	data, _ := json.Marshal(list)
	var asked atomic.Int32
	f.overrides["/v2/versions/loader"] = func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		w.Write(data)
	}
	return &asked
}

// serve262 makes the fake serve 26.2 with the documents of 26.3.
func (f *fake) serve262() {
	f.overrides["/mc/game/version_manifest_v2.json"] = func(w http.ResponseWriter, r *http.Request) {
		var manifest map[string]any
		json.Unmarshal(f.versionManifest(), &manifest)
		for _, v := range manifest["versions"].([]any) {
			if v := v.(map[string]any); v["id"] == "26.2" {
				v["sha1"] = sha1Hex(f.versionDoc())
			}
		}
		data, _ := json.Marshal(manifest)
		w.Write(data)
	}
	f.overrides["/v1/packages/26.2.json"] = func(w http.ResponseWriter, r *http.Request) { w.Write(f.versionDoc()) }
	f.overrides["/v3/projects/paper/versions/26.2"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write(f.files["paper/version-26.3.json"])
	}
}

// fabricKeeps makes the fake answer for loader on game: 200 with that loader,
// or the status.
func (f *fake) fabricKeeps(game, loader string, status int) {
	f.fabricAnswers(game, loader, loader, status)
}

// fabricAnswers is fabricKeeps naming named in the answer.
func (f *fake) fabricAnswers(game, loader, named string, status int) {
	f.overrides["/v2/versions/loader/"+game+"/"+loader] = func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			w.WriteHeader(status)
			w.Write([]byte("no loader version found for " + loader))
			return
		}
		w.Write([]byte(`{"loader": {"separator": ".", "build": 1, "maven": "net.fabricmc:fabric-loader:` + named +
			`", "version": "` + named + `", "stable": true}, "intermediary": {}, "launcherMeta": {}}`))
	}
}

func loaderOf(t *testing.T, f *fake, name string) (*Client, Loader) {
	t.Helper()
	c := f.client()
	l, err := c.Get(name)
	if err != nil {
		t.Fatal(err)
	}
	return c, l
}

func wantKey(t *testing.T, err error, key string) {
	t.Helper()
	var le *i18n.Error
	if !errors.As(err, &le) || le.Msg.Key != key {
		t.Fatalf("err = %v, want %s", err, key)
	}
}

func TestFabricLoaderUpdate(t *testing.T) {
	for _, tt := range []struct {
		installed string
		want      bool
	}{{"0.20.1", true}, {"0.20.2", false}, {"0.19.9", false}} {
		f := newFake(t)
		asked := f.serveLoaders("0.20.2", "0.20.1")
		c, l := loaderOf(t, f, "fabric")
		m := instance.Manifest{Loader: "fabric", GameVersion: "26.3", LoaderVersion: tt.installed}
		r, ok, err := c.LoaderUpdate(context.Background(), l, m)
		if err != nil || ok != tt.want {
			t.Fatalf("%s: ok = %v, err = %v, want %v", tt.installed, ok, err, tt.want)
		}
		if ok && (r.Build != "0.20.2" || r.Game != "26.3") {
			t.Errorf("%s: got %+v", tt.installed, r)
		}
		if n := asked.Load(); n != 1 {
			t.Errorf("%s: asked for the loaders %d times", tt.installed, n)
		}
	}
}

func TestPaperLoaderUpdate(t *testing.T) {
	for _, tt := range []struct {
		builds    []any
		installed string
		want      bool
	}{
		{[]any{120, "STABLE", 118, "STABLE"}, "118", true},
		{[]any{118, "STABLE"}, "118", false},
		{[]any{121, "BETA", 118, "STABLE"}, "118", false},
	} {
		f := newFake(t)
		f.serveBuilds(tt.builds...)
		c, l := loaderOf(t, f, "paper")
		m := instance.Manifest{Loader: "paper", GameVersion: "26.3", LoaderVersion: tt.installed}
		r, ok, err := c.LoaderUpdate(context.Background(), l, m)
		if err != nil || ok != tt.want {
			t.Fatalf("%v: ok = %v, err = %v, want %v", tt.builds, ok, err, tt.want)
		}
		if ok && r.Build != "120" {
			t.Errorf("%v: got build %s", tt.builds, r.Build)
		}
	}
}

// A server with a test build gets newer ones, and another one is not offered them.
func TestLoaderUpdateKeepsTheChannel(t *testing.T) {
	f := newFake(t)
	f.serveBuilds(121, "BETA", 118, "BETA")
	c, l := loaderOf(t, f, "paper")
	m := instance.Manifest{Loader: "paper", GameVersion: "26.3", LoaderVersion: "118", Unstable: true}
	if r, ok, err := c.LoaderUpdate(t.Context(), l, m); err != nil || !ok || r.Build != "121" {
		t.Errorf("%+v %v %v", r, ok, err)
	}
	m.Unstable = false
	_, _, err := c.LoaderUpdate(t.Context(), l, m)
	wantKey(t, err, "paper.only_beta")
}

func TestVanillaHasNoLoaderUpdate(t *testing.T) {
	f := newFake(t)
	c, l := loaderOf(t, f, "vanilla")
	_, ok, err := c.LoaderUpdate(context.Background(), l, instance.Manifest{Loader: "vanilla", GameVersion: "26.3"})
	if ok || err != nil {
		t.Errorf("ok = %v, err = %v", ok, err)
	}
}

func TestHotfix(t *testing.T) {
	for _, tt := range []struct {
		game    string
		offered []string
		want    string
	}{
		{"26.3", []string{"26.4", "26.3.2", "26.3.1", "26.3"}, "26.3.2"},
		{"26.3.1", []string{"26.4", "26.3.2", "26.3.1", "26.3"}, "26.3.2"},
		{"26.3.2", []string{"26.4", "26.3.2", "26.3.1", "26.3"}, ""},
		{"26.3", []string{"26.4"}, ""},
		{"26.3", []string{"26.3-rc-1", "26.3.1a"}, ""},
		{"1.21", []string{"1.21.11", "1.21.9"}, "1.21.11"},
		{"26.3-rc-1", []string{"26.3.1"}, ""},
		{"26.3", []string{"27.3.4", "26.4.5", "26.3.1.9", "26", "", "26.3.-1"}, ""},
	} {
		got, ok := Hotfix(tt.game, tt.offered)
		if got != tt.want || ok != (tt.want != "") {
			t.Errorf("Hotfix(%s, %v) = %q, %v, want %q", tt.game, tt.offered, got, ok, tt.want)
		}
	}
}

func TestOlder(t *testing.T) {
	offered := []string{"26.4", "26.3", "26.2"}
	for _, tt := range []struct {
		game, target string
		want         bool
	}{
		{"26.3", "26.2", true}, {"26.3", "26.4", false}, {"26.3", "26.3", false},
		{"26.4", "26.2", true},
		{"26.1", "26.2", false}, // installed not listed
		{"26.3", "26.0", false}, // target not listed
	} {
		if got := Older(tt.game, tt.target, offered); got != tt.want {
			t.Errorf("Older(%s, %s) = %v, want %v", tt.game, tt.target, got, tt.want)
		}
	}
}

func TestResolveChange(t *testing.T) {
	for _, tt := range []struct {
		name      string
		loader    string
		installed string // Fabric's, if not 0.20.1
		setup     func(*fake)
		ch        Channel
		down      bool
		build     string
		err       string
	}{
		{name: "fabric keeps a loader that serves", loader: "fabric", down: true, build: "0.20.1",
			setup: func(f *fake) { f.fabricKeeps("26.2", "0.20.1", http.StatusOK) }},
		{name: "fabric 404 takes the newest", loader: "fabric", down: true, build: "0.20.2",
			setup: func(f *fake) { f.fabricKeeps("26.2", "0.20.1", http.StatusNotFound) }},
		{name: "fabric 400 takes the newest", loader: "fabric", down: true, build: "0.20.2",
			setup: func(f *fake) { f.fabricKeeps("26.2", "0.20.1", http.StatusBadRequest) }},
		{name: "fabric going up takes the newest", loader: "fabric", build: "0.20.2",
			setup: func(f *fake) { f.fabricKeeps("26.2", "0.20.1", http.StatusOK) }},
		{name: "fabric 200 naming another loader takes the newest", loader: "fabric", down: true, build: "0.20.2",
			setup: func(f *fake) { f.fabricAnswers("26.2", "0.20.1", "0.19.0", http.StatusOK) }},
		{name: "fabric without a loader takes the newest", loader: "fabric", installed: "-", down: true, build: "0.20.2",
			setup: func(f *fake) {}},
		{name: "fabric with a bad loader takes the newest", loader: "fabric", installed: "0..1", down: true, build: "0.20.2",
			setup: func(f *fake) {}},
		{name: "fabric 503 is an error", loader: "fabric", down: true, err: "fetch.http_status",
			setup: func(f *fake) { f.fabricKeeps("26.2", "0.20.1", http.StatusServiceUnavailable) }},
		{name: "paper down takes STABLE", loader: "paper", down: true, ch: Unstable, build: "120",
			setup: func(f *fake) { f.serveBuildsOf("26.2", 121, "BETA", 120, "STABLE") }},
		{name: "paper down with only BETA", loader: "paper", down: true, ch: Unstable, err: "paper.only_beta",
			setup: func(f *fake) { f.serveBuildsOf("26.2", 121, "BETA") }},
		{name: "paper up takes the channel", loader: "paper", ch: Unstable, build: "121",
			setup: func(f *fake) { f.serveBuildsOf("26.2", 121, "BETA") }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.serve262()
			f.serveLoaders("0.20.2", "0.20.1")
			tt.setup(f)
			c, l := loaderOf(t, f, tt.loader)
			installed := map[string]string{"fabric": "0.20.1", "paper": "130"}[tt.loader]
			switch tt.installed {
			case "":
			case "-":
				installed = ""
			default:
				installed = tt.installed
			}
			m := instance.Manifest{Loader: tt.loader, GameVersion: "26.3", LoaderVersion: installed}
			r, err := c.ResolveChange(context.Background(), l, m, "26.2", tt.ch, tt.down)
			if tt.err != "" {
				wantKey(t, err, tt.err)
				return
			}
			if err != nil || r.Build != tt.build || r.Game != "26.2" {
				t.Fatalf("got %+v, %v, want build %s", r, err, tt.build)
			}
			if tt.loader == "fabric" && !strings.Contains(r.Files[0].URL, "/26.2/"+tt.build+"/") {
				t.Errorf("launcher from %s, want loader %s", r.Files[0].URL, tt.build)
			}
			if tt.installed != "" {
				if got := f.requested("/v2/versions/loader/26.2/"); len(got) != 0 {
					t.Errorf("asked Fabric Meta %v", got)
				}
			}
		})
	}
}

// Without a number that says which build is installed, none is newer.
func TestPaperLoaderUpdateOfAnUnknownBuild(t *testing.T) {
	for _, installed := range []string{"", "x", "118-x"} {
		f := newFake(t)
		f.serveBuilds(120, "STABLE")
		c, l := loaderOf(t, f, "paper")
		m := instance.Manifest{Loader: "paper", GameVersion: "26.3", LoaderVersion: installed}
		if r, ok, err := c.LoaderUpdate(t.Context(), l, m); ok || err != nil {
			t.Errorf("%q: %+v %v", installed, r, err)
		}
	}
}
