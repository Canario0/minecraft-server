// SPDX-License-Identifier: GPL-3.0-only

package loader

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/fetch"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// oneFile is a loader whose server is a single jar, served by srv.
type oneFile struct {
	srv *httptest.Server
	jar []byte
}

func (oneFile) Name() string { return "test" }

func (oneFile) Versions(context.Context, Channel) ([]string, error) { return []string{"1.0"}, nil }

func (l oneFile) Resolve(_ context.Context, game string, _ Channel) (Release, error) {
	return Release{Loader: "test", Game: game, JavaMajor: 21, Files: []File{{
		URL: l.srv.URL + "/server.jar", Path: "server.jar", Size: int64(len(l.jar)), Hash: "sha1", Sum: sha1Hex(l.jar),
		Game: true,
	}}}, nil
}

// Manifest gives one that the instance package can check: a server that is
// Mojang's jar alone.
func (oneFile) Manifest(r Release, sums map[string]string) instance.Manifest {
	return instance.Manifest{Loader: "vanilla", GameVersion: r.Game, JavaMajor: r.JavaMajor, GameJarSHA1: sums["server.jar"]}
}

func (oneFile) AddonsDir() string { return "" }

// newOneFile serves a jar of game version game.
func newOneFile(t *testing.T, game string, serve http.HandlerFunc) oneFile {
	t.Helper()
	l := oneFile{jar: zipOf(t, "version.json", fmt.Sprintf(`{"id": %q, "java_version": 21}`, game))}
	if serve == nil {
		serve = func(w http.ResponseWriter, r *http.Request) { w.Write(l.jar) }
	}
	l.srv = httptest.NewServer(serve)
	t.Cleanup(l.srv.Close)
	return l
}

func (l oneFile) client() *Client {
	return &Client{Client: fetch.Client{HTTP: l.srv.Client(), IdleTimeout: 2 * time.Second}}
}

func TestInstallIsLoaderAgnostic(t *testing.T) {
	l := newOneFile(t, "1.0", nil)
	r, err := l.Resolve(context.Background(), "1.0", Stable)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var steps []string
	m, err := l.client().Install(context.Background(), dir, l, r, func(s string) { steps = append(steps, s) })
	if err != nil {
		t.Fatal(err)
	}
	if want := l.Manifest(r, map[string]string{"server.jar": sha1Hex(l.jar)}); m != want {
		t.Errorf("manifest %+v, want %+v", m, want)
	}
	if got, err := instance.ReadManifest(dir); err != nil || got != m {
		t.Errorf("manifest on disk %+v, %v", got, err)
	}
	wantFile(t, filepath.Join(dir, "server.jar"), string(l.jar))
	wantFile(t, filepath.Join(dir, "eula.txt"), "eula=true\n")
	wantGone(t, filepath.Join(dir, ".mcsctl"))
	if got := entries(t, dir); !slices.Equal(got, []string{"eula.txt", "mcsctl.json", "server.jar"}) {
		t.Errorf("entries %v", got)
	}
	if err := instance.Check(dir); err != nil {
		t.Errorf("Check: %v", err)
	}
	if want := []string{"loader.step.game", "loader.step.verify", "loader.step.install"}; !slices.Equal(steps, want) {
		t.Errorf("steps %v, want %v", steps, want)
	}
}

func TestInstallOfAnyLoaderRefusesAFolderThatIsNotEmpty(t *testing.T) {
	var hits atomic.Int32
	l := newOneFile(t, "1.0", func(w http.ResponseWriter, r *http.Request) { hits.Add(1) })
	r, _ := l.Resolve(context.Background(), "1.0", Stable)
	dir := t.TempDir()
	put(t, filepath.Join(dir, "world", "level.dat"), "WORLD")
	_, err := l.client().Install(context.Background(), dir, l, r, nil)
	if !errors.Is(err, instance.ErrNotEmpty) {
		t.Fatalf("err = %v", err)
	}
	wantMessage(t, err, dir)
	if got := entries(t, dir); !slices.Equal(got, []string{"world", "world/level.dat"}) {
		t.Errorf("entries %v", got)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("%d downloads", n)
	}
}

func TestInstallOfAnyLoaderChecksTheSum(t *testing.T) {
	l := newOneFile(t, "1.0", nil)
	r, _ := l.Resolve(context.Background(), "1.0", Stable)
	r.Files[0].Sum = strings.Repeat("0", 40)
	dir := t.TempDir()
	_, err := l.client().Install(context.Background(), dir, l, r, nil)
	wantMessage(t, err, "server.jar")
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestInstallOfAnyLoaderCancelled(t *testing.T) {
	started := make(chan struct{})
	var l oneFile
	l = newOneFile(t, "1.0", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(l.jar)))
		w.Write(l.jar[:3])
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	})
	r, _ := l.Resolve(context.Background(), "1.0", Stable)
	dir := filepath.Join(t.TempDir(), "srv")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()
	_, err := l.client().Install(ctx, dir, l, r, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	wantGone(t, dir)
}

// The jar is the one listed, but it is of another game version: instance.Check
// of the stage stops it.
func TestInstallOfAnyLoaderUndoesWhatFailsTheCheck(t *testing.T) {
	l := newOneFile(t, "1.1", nil)
	r, _ := l.Resolve(context.Background(), "1.0", Stable)
	dir := t.TempDir()
	var mm *instance.MismatchError
	if _, err := l.client().Install(context.Background(), dir, l, r, nil); !errors.As(err, &mm) {
		t.Fatalf("err = %v", err)
	}
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestInstallRefusesTheReleaseOfAnotherLoader(t *testing.T) {
	var hits atomic.Int32
	l := newOneFile(t, "1.0", func(w http.ResponseWriter, r *http.Request) { hits.Add(1) })
	r, _ := l.Resolve(context.Background(), "1.0", Stable)
	r.Loader = "fabric"
	dir := t.TempDir()
	_, err := l.client().Install(context.Background(), dir, l, r, nil)
	wantMessage(t, err, "1.0")
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("%d downloads", n)
	}
}

func TestUnknownLoader(t *testing.T) {
	_, err := NewClient("1.2.3").Get("forge")
	var le *i18n.Error
	if !errors.As(err, &le) || le.Msg.Key != "loader.unknown" {
		t.Fatalf("err = %v", err)
	}
	wantMessage(t, err, "forge")
}

func TestNames(t *testing.T) {
	c := NewClient("1.2.3")
	if got := c.Names(); !slices.Equal(got, []string{"fabric", "paper", "vanilla"}) {
		t.Errorf("Names = %v", got)
	}
	for _, name := range c.Names() {
		l, err := c.Get(name)
		if err != nil || l.Name() != name {
			t.Errorf("Get(%q) = %v, %v", name, l, err)
		}
	}
	if l, _ := c.Get("fabric"); l.AddonsDir() != "mods" {
		t.Errorf("Fabric's addons are in %q", l.AddonsDir())
	}
	if l, err := c.Get("vanilla"); err != nil || l.AddonsDir() != "" {
		t.Errorf("Vanilla: %v, %v", l, err)
	}
	if l, err := c.Get("paper"); err != nil || l.AddonsDir() != "plugins" {
		t.Errorf("Paper: %v, %v", l, err)
	}
}

func TestNewClient(t *testing.T) {
	c := NewClient("1.2.3")
	if c.Version != "1.2.3" || c.HTTP == nil || c.IdleTimeout <= 0 {
		t.Errorf("client %+v", c)
	}
	for _, u := range []string{c.FabricMeta, c.Piston, c.Fill} {
		if !strings.HasPrefix(u, "https://") {
			t.Errorf("%q is not https", u)
		}
	}
}

// What each file of every loader shows while it downloads has a text, and
// Mojang's jar shows as the game whatever loader it comes with.
func TestStepsOfEveryLoaderAreTranslated(t *testing.T) {
	f := newFake(t)
	c := f.client()
	for _, name := range c.Names() {
		l, err := c.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		r, err := l.Resolve(context.Background(), "26.3", Stable)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, file := range r.Files {
			key := downloadStep(r, file)
			if file.URL == f.srv.URL+"/objects/server.jar" && key != "loader.step.game" {
				t.Errorf("%s: Mojang's jar shows as %q", name, key)
			}
			for _, lang := range []string{"en", "es"} {
				if i18n.New(lang).T(key) == key {
					t.Errorf("%s: %s: %q has no entry", name, lang, key)
				}
			}
		}
	}
}

func TestSizesOfAFile(t *testing.T) {
	for _, tt := range []struct {
		size, max int64
		want      bool
	}{
		{1, 0, true}, {maxGameJar, 0, true}, {maxGameJar + 1, 0, false}, {-1, 0, false}, {-1, 1, false},
		{0, 0, false}, {0, 1, true}, {0, maxGameJar, true}, {0, maxGameJar + 1, false}, {0, -1, false}, {maxGameJar + 1, 1, false},
	} {
		if got := (File{Path: "a.jar", Hash: "sha256", Size: tt.size, Max: tt.max}).valid(); got != tt.want {
			t.Errorf("size %d, at most %d: %v", tt.size, tt.max, got)
		}
	}
}
