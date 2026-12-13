package fabric

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
)

func testdata(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func zipOf(t *testing.T, name, body string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	f, err := w.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte(body))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// fake serves Fabric's meta API and Mojang's piston API, with the recorded
// answers for 26.3 and fake jars that pass instance.Check.
type fake struct {
	srv       *httptest.Server
	launcher  []byte
	game      []byte
	files     map[string][]byte // recorded answers by file name
	hits      sync.Map          // path -> user agent
	overrides map[string]http.HandlerFunc
	// declared is what the version document says about the game jar.
	declaredSize int
	declaredSHA1 string
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{overrides: map[string]http.HandlerFunc{}, files: map[string][]byte{}}
	for _, name := range []string{"game.json", "loader.json", "installer.json", "version-26.3.json"} {
		f.files[name] = testdata(t, name)
	}
	f.launcher = zipOf(t, "install.properties", "fabric-loader-version=0.20.1\r\ngame-version=26.3\r\n")
	f.game = zipOf(t, "version.json", `{"id": "26.3", "name": "26.3", "java_version": 25}`)
	f.declaredSize, f.declaredSHA1 = len(f.game), sha1Hex(f.game)
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) versionDoc() []byte {
	var doc map[string]any
	if err := json.Unmarshal(f.files["version-26.3.json"], &doc); err != nil {
		panic(err)
	}
	doc["downloads"] = map[string]any{"server": map[string]any{
		"url": f.srv.URL + "/objects/server.jar", "sha1": f.declaredSHA1, "size": f.declaredSize,
	}}
	out, _ := json.Marshal(doc)
	return out
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.hits.Store(r.URL.Path, r.UserAgent())
	if h, ok := f.overrides[r.URL.Path]; ok {
		h(w, r)
		return
	}
	switch r.URL.Path {
	case "/v2/versions/game", "/v2/versions/loader", "/v2/versions/installer":
		w.Write(f.files[filepath.Base(r.URL.Path)+".json"])
	case "/v2/versions/loader/26.3/0.20.1/1.1.2/server/jar":
		w.Write(f.launcher)
	case "/mc/game/version_manifest_v2.json":
		doc := f.versionDoc()
		fmt.Fprintf(w, `{"latest": {}, "versions": [{"id": "26.3", "type": "release", "url": %q, "sha1": %q}]}`,
			f.srv.URL+"/v1/packages/26.3.json", sha1Hex(doc))
	case "/v1/packages/26.3.json":
		w.Write(f.versionDoc())
	case "/objects/server.jar":
		w.Write(f.game)
	default:
		http.NotFound(w, r)
	}
}

func (f *fake) client() *Client {
	return &Client{MetaURL: f.srv.URL + "/v2", PistonURL: f.srv.URL, HTTP: f.srv.Client(), IdleTimeout: 2 * time.Second}
}

func (f *fake) release(t *testing.T) Release {
	t.Helper()
	r, err := f.client().Resolve(context.Background(), "26.3")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func wantMessage(t *testing.T, err error, mentions string) {
	t.Helper()
	var m interface{ Message() i18n.Message }
	if !errors.As(err, &m) {
		t.Fatalf("not translatable: %T %v", err, err)
	}
	if !strings.Contains(err.Error(), mentions) {
		t.Errorf("error %q does not mention %q", err, mentions)
	}
	for _, lang := range []string{"en", "es"} {
		if got := i18n.New(lang).M(m.Message()); got == m.Message().Key {
			t.Errorf("%s: key %q has no entry", lang, got)
		}
	}
}

func TestResolve(t *testing.T) {
	f := newFake(t)
	got, err := f.client().Resolve(context.Background(), "26.3")
	if err != nil {
		t.Fatal(err)
	}
	want := Release{
		Game: "26.3", Loader: "0.20.1", Installer: "1.1.2", JavaMajor: 25,
		ServerURL: f.srv.URL + "/objects/server.jar", ServerSHA1: f.declaredSHA1, ServerSize: int64(f.declaredSize),
	}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestResolveSendsUserAgent(t *testing.T) {
	f := newFake(t)
	c := f.client()
	c.Version = "1.2.3"
	if _, err := c.Resolve(context.Background(), "26.3"); err != nil {
		t.Fatal(err)
	}
	if ua, _ := f.hits.Load("/v2/versions/game"); ua != "mcsctl/1.2.3" {
		t.Errorf("user agent %q", ua)
	}
	c.Version = ""
	c.Resolve(context.Background(), "26.3")
	if ua, _ := f.hits.Load("/v2/versions/loader"); ua != "mcsctl/dev" {
		t.Errorf("default user agent %q", ua)
	}
}

func TestResolveUnknownVersion(t *testing.T) {
	f := newFake(t)
	_, err := f.client().Resolve(context.Background(), "26.9")
	if err == nil {
		t.Fatal("expected an error")
	}
	wantMessage(t, err, "26.9")
}

func TestResolveNeverSubstitutes(t *testing.T) {
	f := newFake(t)
	// 26.4 is in Fabric's list but Mojang's manifest here only has 26.3.
	_, err := f.client().Resolve(context.Background(), "26.4")
	wantMessage(t, err, "26.4")
}

func TestResolveRejectsUnsafeVersions(t *testing.T) {
	f := newFake(t)
	for _, v := range []string{"", "../x", "a/b", "1..2", "-x", "26.3?x=1", "a b"} {
		if _, err := f.client().Resolve(context.Background(), v); err == nil {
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

func TestResolveRejectsUnsafeFabricVersions(t *testing.T) {
	f := newFake(t)
	f.overrides["/v2/versions/loader"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"version": "../../x", "stable": true}]`))
	}
	_, err := f.client().Resolve(context.Background(), "26.3")
	wantMessage(t, err, "../../x")
}

func TestLatestSkipsUnstable(t *testing.T) {
	f := newFake(t)
	got, err := f.client().Latest(context.Background())
	if err != nil || got != "26.4" {
		t.Errorf("Latest = %q, %v; want 26.4 (26.4.1-rc-1 is not stable)", got, err)
	}
}

func TestResolvePicksNewestStableLoaderAndInstaller(t *testing.T) {
	f := newFake(t)
	f.overrides["/v2/versions/loader"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"version": "0.21.0-beta.1", "stable": false}, {"version": "0.20.1", "stable": true}]`))
	}
	f.overrides["/v2/versions/installer"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"version": "1.2.0-rc1", "stable": false}, {"version": "1.1.2", "stable": true}]`))
	}
	r, err := f.client().Resolve(context.Background(), "26.3")
	if err != nil || r.Loader != "0.20.1" || r.Installer != "1.1.2" {
		t.Errorf("got %+v, %v", r, err)
	}
}

func TestResolveNoStableLoader(t *testing.T) {
	f := newFake(t)
	f.overrides["/v2/versions/loader"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"version": "0.21.0-beta.1", "stable": false}]`))
	}
	_, err := f.client().Resolve(context.Background(), "26.3")
	wantMessage(t, err, "loader")
}

func TestResolveVersionDocumentHash(t *testing.T) {
	f := newFake(t)
	f.overrides["/v1/packages/26.3.json"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write(bytes.Replace(f.versionDoc(), []byte("release"), []byte("hacked"), 1))
	}
	_, err := f.client().Resolve(context.Background(), "26.3")
	wantMessage(t, err, "26.3.json")
}

func TestResolveRejectsBadGameDownload(t *testing.T) {
	for name, mutate := range map[string]func(*fake){
		"size zero": func(f *fake) { f.declaredSize = 0 },
		"size huge": func(f *fake) { f.declaredSize = 1 << 40 },
		"bad sha1":  func(f *fake) { f.declaredSHA1 = "xyz" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			mutate(f)
			if _, err := f.client().Resolve(context.Background(), "26.3"); err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestHTTPSOnlyExceptLoopback(t *testing.T) {
	for url, ok := range map[string]bool{
		"https://example.com/a":     true,
		"http://example.com/a":      false,
		"http://127.0.0.1:80/a":     true,
		"http://localhost:8080/a":   true,
		"http://[::1]:80/a":         true,
		"http://127.0.0.1.evil.com": false,
		"ftp://example.com/a":       false,
		"file:///etc/passwd":        false,
		"https:///nohost":           false,
		"example.com/a":             false,
	} {
		if err := checkURL(url); (err == nil) != ok {
			t.Errorf("%s: err = %v, want ok=%v", url, err, ok)
		}
	}
}

func TestResolveRefusesPlainHTTPFromNetwork(t *testing.T) {
	f := newFake(t)
	f.overrides["/v1/packages/26.3.json"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write(bytes.Replace(f.versionDoc(), []byte(f.srv.URL), []byte("http://example.com"), 1))
	}
	// the document no longer matches its hash; serve a manifest that matches
	doc := bytes.Replace(f.versionDoc(), []byte(f.srv.URL), []byte("http://example.com"), 1)
	f.overrides["/mc/game/version_manifest_v2.json"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"versions": [{"id": "26.3", "url": %q, "sha1": %q}]}`, f.srv.URL+"/v1/packages/26.3.json", sha1Hex(doc))
	}
	f.overrides["/v1/packages/26.3.json"] = func(w http.ResponseWriter, r *http.Request) { w.Write(doc) }
	_, err := f.client().Resolve(context.Background(), "26.3")
	wantMessage(t, err, "http://example.com")

	c := f.client()
	c.PistonURL = "http://example.com"
	_, err = c.Resolve(context.Background(), "26.3")
	wantMessage(t, err, "http://example.com")
}

func TestRedirectCannotDowngrade(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.com/x", http.StatusFound)
	}))
	defer srv.Close()
	c := &Client{MetaURL: srv.URL + "/v2", PistonURL: srv.URL, HTTP: srv.Client()}
	_, err := c.Latest(context.Background())
	wantMessage(t, err, "http://example.com/x")
}

func TestJSONResponsesAreCapped(t *testing.T) {
	defer func(old int64) { maxJSON = old }(maxJSON)
	maxJSON = 100
	f := newFake(t)
	f.overrides["/v2/versions/game"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("[" + strings.Repeat(" ", 200) + "]"))
	}
	_, err := f.client().Latest(context.Background())
	wantMessage(t, err, "/v2/versions/game")
}

func TestStalledConnectionTimesOut(t *testing.T) {
	f := newFake(t)
	f.overrides["/v2/versions/game"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("["))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
	c := f.client()
	c.IdleTimeout = 100 * time.Millisecond
	_, err := c.Latest(context.Background())
	wantMessage(t, err, "/v2/versions/game")
	if errors.Is(err, context.Canceled) {
		t.Error("a timeout is not a cancellation")
	}
}

func TestSlowButLiveConnectionSucceeds(t *testing.T) {
	f := newFake(t)
	f.overrides["/v2/versions/game"] = func(w http.ResponseWriter, r *http.Request) {
		body := f.files["game.json"]
		for i := 0; i < len(body); i += 10 {
			w.Write(body[i:min(i+10, len(body))])
			w.(http.Flusher).Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}
	c := f.client()
	c.IdleTimeout = 200 * time.Millisecond // shorter than the whole download
	if _, err := c.Latest(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPErrorStatus(t *testing.T) {
	f := newFake(t)
	f.overrides["/v2/versions/game"] = func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", 503) }
	_, err := f.client().Latest(context.Background())
	wantMessage(t, err, "503")
}

// installDir returns a new empty directory.
func installDir(t *testing.T) string { return t.TempDir() }

func entries(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && p != dir {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, rel)
		}
		return nil
	})
	return out
}

func TestInstall(t *testing.T) {
	f := newFake(t)
	dir := installDir(t)
	var steps []string
	m, err := f.client().Install(context.Background(), dir, f.release(t), func(s string) { steps = append(steps, s) })
	if err != nil {
		t.Fatal(err)
	}
	if err := instance.Check(dir); err != nil {
		t.Fatalf("Check: %v", err)
	}
	got, err := instance.ReadManifest(dir)
	if err != nil || got != m {
		t.Errorf("manifest %+v, %v; returned %+v", got, err, m)
	}
	if m.GameVersion != "26.3" || m.LoaderVersion != "0.20.1" || m.JavaMajor != 25 {
		t.Errorf("manifest %+v", m)
	}
	for path, want := range map[string]string{
		"fabric-server-launch.jar":       string(f.launcher),
		".fabric/server/26.3-server.jar": string(f.game),
		"eula.txt":                       "eula=true\n",
	} {
		if data, err := os.ReadFile(filepath.Join(dir, path)); err != nil || string(data) != want {
			t.Errorf("%s: %q, %v", path, data, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, ".mcsctl")); err == nil {
		t.Error(".mcsctl left behind")
	}
	if len(steps) == 0 {
		t.Fatal("no progress")
	}
	for _, s := range steps {
		if i18n.New("en").T(s) == s {
			t.Errorf("progress step %q is not an i18n key", s)
		}
	}
}

func TestInstallNilProgress(t *testing.T) {
	f := newFake(t)
	if _, err := f.client().Install(context.Background(), installDir(t), f.release(t), nil); err != nil {
		t.Fatal(err)
	}
}

func TestInstallBadHash(t *testing.T) {
	f := newFake(t)
	r := f.release(t)
	r.ServerSHA1 = strings.Repeat("0", 40)
	dir := installDir(t)
	_, err := f.client().Install(context.Background(), dir, r, nil)
	wantMessage(t, err, "server.jar")
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestInstallLauncherOfAnotherVersion(t *testing.T) {
	f := newFake(t)
	f.launcher = zipOf(t, "install.properties", "fabric-loader-version=0.20.1\r\ngame-version=26.2\r\n")
	dir := installDir(t)
	if _, err := f.client().Install(context.Background(), dir, f.release(t), nil); err == nil {
		t.Fatal("expected an error")
	}
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestInstallRefusesNonEmpty(t *testing.T) {
	f := newFake(t)
	for _, name := range []string{"a.txt", ".hidden", "world", ".mcsctl-file"} {
		dir := installDir(t)
		p := filepath.Join(dir, name)
		if name == "world" {
			os.Mkdir(p, 0o755)
		} else {
			os.WriteFile(p, []byte("x"), 0o644)
		}
		before := entries(t, dir)
		_, err := f.client().Install(context.Background(), dir, f.release(t), nil)
		if !errors.Is(err, instance.ErrNotEmpty) {
			t.Errorf("%s: err = %v", name, err)
			continue
		}
		wantMessage(t, err, dir)
		if after := entries(t, dir); strings.Join(after, ",") != strings.Join(before, ",") {
			t.Errorf("%s: changed %v -> %v", name, before, after)
		}
	}
}

func TestInstallRefusesAFileAsDirectory(t *testing.T) {
	f := newFake(t)
	p := filepath.Join(t.TempDir(), "file")
	os.WriteFile(p, []byte("x"), 0o644)
	if _, err := f.client().Install(context.Background(), p, f.release(t), nil); err == nil {
		t.Fatal("expected an error")
	}
	if data, _ := os.ReadFile(p); string(data) != "x" {
		t.Error("file changed")
	}
}

func TestInstallRefusesMcsctlThatIsNotADirectory(t *testing.T) {
	f := newFake(t)
	dir := installDir(t)
	os.WriteFile(filepath.Join(dir, ".mcsctl"), []byte("mine"), 0o644)
	_, err := f.client().Install(context.Background(), dir, f.release(t), nil)
	if !errors.Is(err, instance.ErrNotEmpty) {
		t.Errorf("err = %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, ".mcsctl")); string(data) != "mine" {
		t.Error("file changed")
	}
}

func TestInstallIgnoresLeftoversOfAKilledRun(t *testing.T) {
	f := newFake(t)
	dir := installDir(t)
	stale := filepath.Join(dir, ".mcsctl", "stage", ".fabric", "server")
	os.MkdirAll(stale, 0o755)
	os.WriteFile(filepath.Join(stale, "26.3-server.jar"), []byte("half"), 0o644)
	os.WriteFile(filepath.Join(dir, ".mcsctl", "fabric-server-launch.jar"), []byte("half"), 0o644)
	if _, err := f.client().Install(context.Background(), dir, f.release(t), nil); err != nil {
		t.Fatal(err)
	}
	if err := instance.Check(dir); err != nil {
		t.Fatal(err)
	}
}

func TestInstallCreatesMissingDirectoryAndRemovesItOnFailure(t *testing.T) {
	f := newFake(t)
	base := t.TempDir()
	dir := filepath.Join(base, "a", "b", "server")
	if _, err := f.client().Install(context.Background(), dir, f.release(t), nil); err != nil {
		t.Fatal(err)
	}
	if err := instance.Check(dir); err != nil {
		t.Fatal(err)
	}

	bad := f.release(t)
	bad.ServerSHA1 = strings.Repeat("0", 40)
	dir2 := filepath.Join(base, "c", "d", "server")
	if _, err := f.client().Install(context.Background(), dir2, bad, nil); err == nil {
		t.Fatal("expected an error")
	}
	if left := entries(t, filepath.Join(base, "c")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
	if _, err := os.Lstat(filepath.Join(base, "c")); err == nil {
		t.Error("created parents left behind")
	}
}

func TestInstallKeepsExistingEmptyDirectory(t *testing.T) {
	f := newFake(t)
	dir := installDir(t)
	bad := f.release(t)
	bad.ServerSHA1 = strings.Repeat("0", 40)
	f.client().Install(context.Background(), dir, bad, nil)
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("directory removed: %v", err)
	}
}

func TestInstallCancelled(t *testing.T) {
	f := newFake(t)
	started := make(chan struct{})
	f.overrides["/objects/server.jar"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(f.game)))
		w.Write(f.game[:len(f.game)/2])
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}
	r := f.release(t)
	dir := installDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()
	_, err := f.client().Install(ctx, dir, r, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestInstallGameJarLargerThanDeclared(t *testing.T) {
	f := newFake(t)
	r := f.release(t)
	r.ServerSize = int64(len(f.game)) - 1
	dir := installDir(t)
	_, err := f.client().Install(context.Background(), dir, r, nil)
	wantMessage(t, err, "server.jar")
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestInstallRejectsUnsafeRelease(t *testing.T) {
	f := newFake(t)
	for name, mutate := range map[string]func(*Release){
		"game":      func(r *Release) { r.Game = "../x" },
		"loader":    func(r *Release) { r.Loader = "a/b" },
		"installer": func(r *Release) { r.Installer = "" },
		"url":       func(r *Release) { r.ServerURL = "http://example.com/server.jar" },
		"sha1":      func(r *Release) { r.ServerSHA1 = "abc" },
		"size":      func(r *Release) { r.ServerSize = 0 },
		"java":      func(r *Release) { r.JavaMajor = 0 },
	} {
		r := f.release(t)
		mutate(&r)
		dir := installDir(t)
		if _, err := f.client().Install(context.Background(), dir, r, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if left := entries(t, dir); len(left) != 0 {
			t.Errorf("%s: left %v", name, left)
		}
	}
}
