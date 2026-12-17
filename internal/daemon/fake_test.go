package daemon

import (
	"archive/zip"
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/fetch"
	"github.com/Canario0/minecraft-server/internal/loader"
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
// 26.3 and 26.2, with jars that pass instance.Check.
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
}

func newDownloads(t *testing.T) *downloads {
	t.Helper()
	d := &downloads{java: 25}
	games := map[string][2][]byte{}
	for _, v := range []string{"26.3", "26.2"} {
		games[v] = [2][]byte{
			zipOf(t, "install.properties", "fabric-loader-version=0.20.1\ngame-version="+v+"\n"),
			zipOf(t, "version.json", `{"id": "`+v+`", "java_version": 25}`),
		}
	}
	var srv *httptest.Server
	doc := func(v string) []byte {
		return fmt.Appendf(nil, `{"javaVersion": {"majorVersion": %d}, "downloads": {"server": {"url": "%s/jar/%s", "sha1": "%s", "size": %d}}}`,
			d.java, srv.URL, v, sha1Hex(games[v][1]), len(games[v][1]))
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
		return []byte(`[{"version": "26.4-rc-1", "stable": false}, {"version": "26.3", "stable": true}, {"version": "26.2", "stable": true}]`)
	})
	answer("/v2/versions/loader", func(*http.Request) []byte { return []byte(`[{"version": "0.20.1", "stable": true}]`) })
	answer("/v2/versions/installer", func(*http.Request) []byte { return []byte(`[{"version": "1.1.2", "stable": true}]`) })
	answer("/v2/versions/loader/{game}/0.20.1/1.1.2/server/jar", func(r *http.Request) []byte { return games[r.PathValue("game")][0] })
	answer("/mc/game/version_manifest_v2.json", func(*http.Request) []byte {
		return fmt.Appendf(nil, `{"versions": [{"id": "26.4-snapshot-1", "type": "snapshot", "url": "%s/doc/26.4-snapshot-1", "sha1": "%s"}, `+
			`{"id": "26.3", "type": "release", "url": "%[1]s/doc/26.3", "sha1": "%[3]s"}, {"id": "26.2", "type": "release", "url": "%[1]s/doc/26.2", "sha1": "%[4]s"}]}`,
			srv.URL, sha1Hex(doc("26.4-snapshot-1")), sha1Hex(doc("26.3")), sha1Hex(doc("26.2")))
	})
	answer("/doc/{game}", func(r *http.Request) []byte { return doc(r.PathValue("game")) })
	mux.HandleFunc("/jar/{game}", func(w http.ResponseWriter, r *http.Request) {
		if d.jar != nil {
			d.jar(w, r)
			return
		}
		w.Write(games[r.PathValue("game")][1])
	})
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
	d.Client = &loader.Client{FabricMeta: srv.URL + "/v2", Piston: srv.URL, Client: fetch.Client{HTTP: srv.Client(), IdleTimeout: 10 * time.Second}}
	return d
}

func (d *downloads) requests() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.hits)
}
