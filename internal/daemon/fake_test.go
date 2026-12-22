package daemon

import (
	"archive/zip"
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/fetch"
	"github.com/Canario0/minecraft-server/internal/loader"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
)

func zipOf(t *testing.T, name, body string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create(name)
	must(t, err)
	w.Write([]byte(body))
	must(t, z.Close())
	return b.Bytes()
}

func sha1Hex(data []byte) string {
	sum := sha1.Sum(data)
	return hex.EncodeToString(sum[:])
}

// downloads imitates the services of Fabric and Mojang, which have the versions
// 26.3 and 26.2, and those of offer, with jars that pass instance.Check.
type downloads struct {
	*loader.Client
	mu   sync.Mutex
	hits []string
	// jar, if set, runs instead of sending the game.
	jar http.HandlerFunc
	// java is the version that the game needs, 25 by default.
	java int
	// games, if set, is Fabric's list of game versions.
	games string
	// broken makes every answer a 503.
	broken atomic.Bool
	// offered are releases that Fabric and Mojang list before 26.3; see offer.
	offered []string
	// newLoader adds the loader 0.20.2 to Fabric's list, as the newest, and the build 278 to Paper's.
	newLoader atomic.Bool
}

// offer makes Fabric and Mojang list versions, newest first, before 26.3. Each of
// 26.4 and 26.3.1 can be installed.
func (d *downloads) offer(versions ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.offered = versions
}

func (d *downloads) loaders() []string {
	if d.newLoader.Load() {
		return []string{"0.20.2", "0.20.1"}
	}
	return []string{"0.20.1"}
}

func newDownloads(t *testing.T) *downloads {
	t.Helper()
	d := &downloads{java: 25}
	games, launchers := map[string][]byte{}, map[string][]byte{}
	for _, v := range []string{"26.4", "26.3.1", "26.3", "26.2"} {
		games[v] = zipOf(t, "version.json", `{"id": "`+v+`", "java_version": 25}`)
		for _, l := range []string{"0.20.2", "0.20.1"} {
			launchers[v+"/"+l] = zipOf(t, "install.properties", "fabric-loader-version="+l+"\ngame-version="+v+"\n")
		}
	}
	var srv *httptest.Server
	doc := func(v string) []byte {
		return fmt.Appendf(nil, `{"javaVersion": {"majorVersion": %d}, "downloads": {"server": {"url": "%s/jar/%s", "sha1": "%s", "size": %d}}}`,
			d.java, srv.URL, v, sha1Hex(games[v]), len(games[v]))
	}
	mux := http.NewServeMux()
	answer := func(pattern string, f func(r *http.Request) []byte) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { w.Write(f(r)) })
	}
	answer("/v2/versions/game", func(*http.Request) []byte {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.games != "" {
			return []byte(d.games)
		}
		list := `[{"version": "26.4-rc-1", "stable": false}, `
		for _, v := range d.offered {
			list += `{"version": "` + v + `", "stable": true}, `
		}
		return []byte(list + `{"version": "26.3", "stable": true}, {"version": "26.2", "stable": true}]`)
	})
	answer("/v2/versions/loader", func(*http.Request) []byte {
		var list []string
		for _, l := range d.loaders() {
			list = append(list, `{"version": "`+l+`", "stable": true}`)
		}
		return []byte("[" + strings.Join(list, ", ") + "]")
	})
	mux.HandleFunc("/v2/versions/loader/{game}/{loader}", func(w http.ResponseWriter, r *http.Request) {
		l := r.PathValue("loader")
		if _, ok := games[r.PathValue("game")]; !ok || !slices.Contains(d.loaders(), l) {
			http.Error(w, "no such loader", http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `{"loader": {"version": %q, "stable": true}}`, l)
	})
	answer("/v2/versions/installer", func(*http.Request) []byte { return []byte(`[{"version": "1.1.2", "stable": true}]`) })
	answer("/v2/versions/loader/{game}/{loader}/1.1.2/server/jar", func(r *http.Request) []byte {
		return launchers[r.PathValue("game")+"/"+r.PathValue("loader")]
	})
	answer("/mc/game/version_manifest_v2.json", func(*http.Request) []byte {
		d.mu.Lock()
		offered := slices.Clone(d.offered)
		d.mu.Unlock()
		entry := func(v, kind string) string {
			return fmt.Sprintf(`{"id": %q, "type": %q, "url": "%s/doc/%s", "sha1": %q}`, v, kind, srv.URL, v, sha1Hex(doc(v)))
		}
		list := []string{entry("26.4-snapshot-1", "snapshot")}
		for _, v := range append(offered, "26.3", "26.2") {
			list = append(list, entry(v, "release"))
		}
		return []byte(`{"versions": [` + strings.Join(list, ", ") + `]}`)
	})
	answer("/doc/{game}", func(r *http.Request) []byte { return doc(r.PathValue("game")) })
	mux.HandleFunc("/jar/{game}", func(w http.ResponseWriter, r *http.Request) {
		if d.jar != nil {
			d.jar(w, r)
			return
		}
		w.Write(games[r.PathValue("game")])
	})
	paper := map[string][]byte{}
	for v := range games {
		for _, b := range []string{"278", "277"} {
			paper[v+"/"+b] = zipOf(t, "version.json", `{"id": "`+v+`", "java_version": 25, "build": `+b+`}`)
		}
	}
	answer("/v3/projects/paper", func(*http.Request) []byte { return []byte(`{"versions": {"26": ["26.4", "26.3.1", "26.3", "26.2"]}}`) })
	answer("/v3/projects/paper/versions/{game}", func(*http.Request) []byte {
		return []byte(`{"version": {"java": {"version": {"minimum": 25}}}}`)
	})
	answer("/v3/projects/paper/versions/{game}/builds", func(r *http.Request) []byte {
		ids := []string{"277"}
		if d.newLoader.Load() {
			ids = []string{"278", "277"}
		}
		var list []string
		for _, id := range ids {
			jar := r.PathValue("game") + "/" + id
			list = append(list, fmt.Sprintf(`{"id": %s, "channel": "STABLE", "downloads": {"server:default": {"url": "%s/paper/%s", "size": %d, "checksums": {"sha256": "%x"}}}}`,
				id, srv.URL, jar, len(paper[jar]), sha256.Sum256(paper[jar])))
		}
		return []byte("[" + strings.Join(list, ", ") + "]")
	})
	answer("/paper/{game}/{build}", func(r *http.Request) []byte { return paper[r.PathValue("game")+"/"+r.PathValue("build")] })
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.hits = append(d.hits, r.URL.Path)
		d.mu.Unlock()
		if d.broken.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	d.Client = &loader.Client{FabricMeta: srv.URL + "/v2", Piston: srv.URL, Fill: srv.URL, Client: fetch.Client{HTTP: srv.Client(), IdleTimeout: 10 * time.Second}}
	return d
}

// listed is how many times Fabric's game versions were asked for.
func (d *downloads) listed() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(slices.DeleteFunc(slices.Clone(d.hits), func(p string) bool { return p != "/v2/versions/game" }))
}

func (d *downloads) requests() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.hits)
}

// fakeGame makes the fake server save its world as the game version v from its next save.
func (m *machine) fakeGame(v string) {
	m.t.Helper()
	m.fakeEnv += "FAKE_GAME=" + v + "\n"
	m.writeFake()
}

// modrinth makes the service ask a fake Modrinth that has versions.
func (m *machine) modrinth(versions ...modrinthtest.Version) *modrinthtest.Server {
	s := modrinthtest.New(m.t, versions...)
	c := mods.NewClient("test")
	c.API = s.URL + "/v2"
	m.o.modrinth = c
	return s
}
