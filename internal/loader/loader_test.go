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

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// oneFile is a loader whose server is a single jar, served by srv.
type oneFile struct {
	srv *httptest.Server
	jar []byte
}

func (oneFile) Name() string { return "test" }

func (oneFile) Versions(context.Context) ([]string, error) { return []string{"1.0"}, nil }

func (l oneFile) Resolve(_ context.Context, game string) (Release, error) {
	return Release{Loader: "test", Game: game, JavaMajor: 21, Files: []File{{
		URL: l.srv.URL + "/server.jar", Path: "server.jar", Size: int64(len(l.jar)), Hash: "sha1", Sum: sha1Hex(l.jar),
	}}}, nil
}

// Manifest gives what the instance package accepts today.
func (oneFile) Manifest(r Release, sums map[string]string) instance.Manifest {
	return instance.Manifest{
		Loader: "fabric", GameVersion: r.Game, LoaderVersion: "test", JavaMajor: r.JavaMajor,
		LauncherSHA256: strings.Repeat("a", 64), GameJarSHA1: sums["server.jar"],
	}
}

func (oneFile) AddonsDir() string { return "" }

func newOneFile(t *testing.T, serve http.HandlerFunc) oneFile {
	t.Helper()
	l := oneFile{jar: []byte("the server")}
	if serve == nil {
		serve = func(w http.ResponseWriter, r *http.Request) { w.Write(l.jar) }
	}
	l.srv = httptest.NewServer(serve)
	t.Cleanup(l.srv.Close)
	return l
}

func (l oneFile) client() *Client {
	return &Client{HTTP: l.srv.Client(), IdleTimeout: 2 * time.Second}
}

// checkWith replaces the check of the stage, which only knows Fabric's files.
func checkWith(t *testing.T, fail error) *[]string {
	checked := new([]string)
	setHook(t, &checkStage, func(dir string) error {
		*checked = append(*checked, dir)
		if _, err := instance.ReadManifest(dir); err != nil {
			return err
		}
		return fail
	})
	return checked
}

func TestInstallIsLoaderAgnostic(t *testing.T) {
	l := newOneFile(t, nil)
	checked := checkWith(t, nil)
	r, err := l.Resolve(context.Background(), "1.0")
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
	if len(*checked) != 1 || filepath.Base((*checked)[0]) != "stage" {
		t.Errorf("checked %v, want the stage", *checked)
	}
	if want := []string{"loader.step.game", "loader.step.verify", "loader.step.install"}; !slices.Equal(steps, want) {
		t.Errorf("steps %v, want %v", steps, want)
	}
}

func TestInstallOfAnyLoaderRefusesAFolderThatIsNotEmpty(t *testing.T) {
	var hits atomic.Int32
	l := newOneFile(t, func(w http.ResponseWriter, r *http.Request) { hits.Add(1) })
	checkWith(t, nil)
	r, _ := l.Resolve(context.Background(), "1.0")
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
	l := newOneFile(t, nil)
	checkWith(t, nil)
	r, _ := l.Resolve(context.Background(), "1.0")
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
	l = newOneFile(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(l.jar)))
		w.Write(l.jar[:3])
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	})
	checkWith(t, nil)
	r, _ := l.Resolve(context.Background(), "1.0")
	dir := filepath.Join(t.TempDir(), "srv")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()
	_, err := l.client().Install(ctx, dir, l, r, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	wantGone(t, dir)
}

func TestInstallOfAnyLoaderUndoesWhatFailsTheCheck(t *testing.T) {
	l := newOneFile(t, nil)
	checkWith(t, errors.New("not a server"))
	r, _ := l.Resolve(context.Background(), "1.0")
	dir := t.TempDir()
	if _, err := l.client().Install(context.Background(), dir, l, r, nil); err == nil || !strings.Contains(err.Error(), "not a server") {
		t.Fatalf("err = %v", err)
	}
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestUnknownLoader(t *testing.T) {
	_, err := NewClient("1.2.3").Get("forge")
	var le *Error
	if !errors.As(err, &le) || le.Msg.Key != "loader.unknown" {
		t.Fatalf("err = %v", err)
	}
	wantMessage(t, err, "forge")
}

func TestNames(t *testing.T) {
	c := NewClient("1.2.3")
	if got := c.Names(); !slices.Equal(got, []string{"fabric"}) {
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
}

func TestNewClient(t *testing.T) {
	c := NewClient("1.2.3")
	if c.Version != "1.2.3" || c.HTTP == nil || c.IdleTimeout <= 0 {
		t.Errorf("client %+v", c)
	}
	for _, u := range []string{c.FabricMeta, c.Piston} {
		if !strings.HasPrefix(u, "https://") {
			t.Errorf("%q is not https", u)
		}
	}
}

func TestStepsOfEveryLoaderAreTranslated(t *testing.T) {
	for _, name := range NewClient("").Names() {
		for _, f := range []File{{Hash: "sha1"}, {Hash: "sha256"}} {
			key := downloadStep(Release{Loader: name}, f)
			for _, lang := range []string{"en", "es"} {
				if i18n.New(lang).T(key) == key {
					t.Errorf("%s: %q has no entry", lang, key)
				}
			}
		}
	}
}
