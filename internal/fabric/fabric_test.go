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
	"sync/atomic"
	"syscall"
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
	dir := t.TempDir()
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
	if _, err := f.client().Install(context.Background(), t.TempDir(), f.release(t), nil); err != nil {
		t.Fatal(err)
	}
}

func TestInstallBadHash(t *testing.T) {
	f := newFake(t)
	r := f.release(t)
	r.ServerSHA1 = strings.Repeat("0", 40)
	dir := t.TempDir()
	_, err := f.client().Install(context.Background(), dir, r, nil)
	wantMessage(t, err, "server.jar")
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestInstallLauncherOfAnotherVersion(t *testing.T) {
	f := newFake(t)
	f.launcher = zipOf(t, "install.properties", "fabric-loader-version=0.20.1\r\ngame-version=26.2\r\n")
	dir := t.TempDir()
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
		dir := t.TempDir()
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
	dir := t.TempDir()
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
	dir := t.TempDir()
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
	dir := t.TempDir()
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
	dir := t.TempDir()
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
	dir := t.TempDir()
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
		dir := t.TempDir()
		if _, err := f.client().Install(context.Background(), dir, r, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if left := entries(t, dir); len(left) != 0 {
			t.Errorf("%s: left %v", name, left)
		}
	}
}

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantFile(t *testing.T, path, content string) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || string(data) != content {
		t.Errorf("%s: %q, %v; want %q", path, data, err, content)
	}
}

func wantGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err == nil {
		t.Errorf("%s exists", path)
	}
}

// foreignAt runs when Install reaches step, and puts files in dir that this
// install did not create.
func foreignAt(t *testing.T, step, dir string) func(string) {
	return func(s string) {
		if s == step {
			put(t, filepath.Join(dir, "world", "level.dat"), "WORLD")
			put(t, filepath.Join(dir, "mcsctl.json"), "FOREIGN")
			put(t, filepath.Join(dir, "fabric-server-launch.jar"), "FOREIGN")
			put(t, filepath.Join(dir, ".fabric", "mine"), "FOREIGN")
		}
	}
}

func TestFailureKeepsContentThatAppearedDuringTheDownload(t *testing.T) {
	for _, missing := range []bool{false, true} {
		f := newFake(t)
		bad := f.release(t)
		bad.ServerSHA1 = strings.Repeat("0", 40)
		dir := t.TempDir()
		if missing {
			dir = filepath.Join(dir, "a", "srv")
		}
		_, err := f.client().Install(context.Background(), dir, bad, foreignAt(t, "fabric.step.game", dir))
		if err == nil {
			t.Fatal("expected an error")
		}
		wantFile(t, filepath.Join(dir, "world", "level.dat"), "WORLD")
		wantFile(t, filepath.Join(dir, "mcsctl.json"), "FOREIGN")
		wantFile(t, filepath.Join(dir, "fabric-server-launch.jar"), "FOREIGN")
		wantFile(t, filepath.Join(dir, ".fabric", "mine"), "FOREIGN")
		wantGone(t, filepath.Join(dir, ".mcsctl"))
	}
}

func TestContentAppearingBeforeThePlacementIsRefused(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	_, err := f.client().Install(context.Background(), dir, f.release(t), foreignAt(t, "fabric.step.install", dir))
	if !errors.Is(err, instance.ErrNotEmpty) {
		t.Fatalf("err = %v", err)
	}
	wantFile(t, filepath.Join(dir, "world", "level.dat"), "WORLD")
	wantFile(t, filepath.Join(dir, "mcsctl.json"), "FOREIGN")
	wantFile(t, filepath.Join(dir, ".fabric", "mine"), "FOREIGN")
	wantGone(t, filepath.Join(dir, "eula.txt"))
}

// linkHook replaces os.Link for a test.
func linkHook(t *testing.T, hook func(src, dst string) error) {
	t.Helper()
	old := link
	link = hook
	t.Cleanup(func() { link = old })
}

func TestPlacementNeverReplacesAndUndoesOnlyItsOwn(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	linkHook(t, func(src, dst string) error {
		if filepath.Base(dst) == "eula.txt" { // appears after the emptiness check
			put(t, dst, "FOREIGN")
			put(t, filepath.Join(dir, ".fabric", "server", "mine"), "FOREIGN")
		}
		return os.Link(src, dst)
	})
	_, err := f.client().Install(context.Background(), dir, f.release(t), nil)
	if !errors.Is(err, instance.ErrNotEmpty) {
		t.Fatalf("err = %v", err)
	}
	wantFile(t, filepath.Join(dir, "eula.txt"), "FOREIGN")
	wantFile(t, filepath.Join(dir, ".fabric", "server", "mine"), "FOREIGN")
	wantGone(t, filepath.Join(dir, "fabric-server-launch.jar"))
	wantGone(t, filepath.Join(dir, ".fabric", "server", "26.3-server.jar"))
	wantGone(t, filepath.Join(dir, "mcsctl.json"))
	wantGone(t, filepath.Join(dir, ".mcsctl"))
}

func TestPlacementWithoutHardLinks(t *testing.T) {
	f := newFake(t)
	linkHook(t, func(src, dst string) error {
		return &os.LinkError{Op: "link", Old: src, New: dst, Err: syscall.EPERM}
	})
	dir := t.TempDir()
	if _, err := f.client().Install(context.Background(), dir, f.release(t), nil); err != nil {
		t.Fatal(err)
	}
	if err := instance.Check(dir); err != nil {
		t.Fatal(err)
	}
	wantFile(t, filepath.Join(dir, "eula.txt"), "eula=true\n")
}

func TestCopyFallbackNeverReplaces(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	linkHook(t, func(src, dst string) error {
		if filepath.Base(dst) == "eula.txt" {
			put(t, dst, "FOREIGN")
		}
		return &os.LinkError{Op: "link", Old: src, New: dst, Err: syscall.EPERM}
	})
	_, err := f.client().Install(context.Background(), dir, f.release(t), nil)
	if !errors.Is(err, instance.ErrNotEmpty) {
		t.Fatalf("err = %v", err)
	}
	wantFile(t, filepath.Join(dir, "eula.txt"), "FOREIGN")
	wantGone(t, filepath.Join(dir, "fabric-server-launch.jar"))
	wantGone(t, filepath.Join(dir, ".fabric"))
}

func TestInstallLockedByAnotherProcess(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	held, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	_, err = f.client().Install(context.Background(), dir, f.release(t), nil)
	wantMessage(t, err, dir)
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client().Install(context.Background(), dir, f.release(t), nil); err != nil {
		t.Fatal(err)
	}
}

func TestSecondInstallCannotDisturbTheFirst(t *testing.T) {
	for _, missing := range []bool{false, true} {
		f := newFake(t)
		dir := t.TempDir()
		if missing {
			dir = filepath.Join(dir, "srv")
		}
		r := f.release(t)
		var second error
		var duringStage bool
		_, err := f.client().Install(context.Background(), dir, r, func(s string) {
			if s != "fabric.step.game" {
				return
			}
			_, second = f.client().Install(context.Background(), dir, r, nil)
			_, e := os.Lstat(filepath.Join(dir, ".mcsctl", "stage", "fabric-server-launch.jar"))
			duringStage = e == nil
		})
		if err != nil {
			t.Fatal(err)
		}
		wantMessage(t, second, dir)
		if !duringStage {
			t.Error("the second install touched the stage of the first")
		}
		if err := instance.Check(dir); err != nil {
			t.Errorf("Check: %v", err)
		}
	}
}

func TestFirstInstallFailingDoesNotTouchWhatAnotherCreated(t *testing.T) {
	// The lock keeps a second install out, so a failure of the first cannot
	// remove a server that is not its own.
	f := newFake(t)
	dir := filepath.Join(t.TempDir(), "srv")
	bad := f.release(t)
	bad.ServerSHA1 = strings.Repeat("0", 40)
	var second error
	_, err := f.client().Install(context.Background(), dir, bad, func(s string) {
		if s == "fabric.step.game" {
			_, second = f.client().Install(context.Background(), dir, f.release(t), nil)
		}
	})
	if err == nil || second == nil {
		t.Fatalf("errors: %v, %v", err, second)
	}
	wantGone(t, dir)
}

func TestBrokenSymlinkAsServerDirectory(t *testing.T) {
	f := newFake(t)
	base := t.TempDir()
	dir := filepath.Join(base, "minecraft")
	missing := filepath.Join(base, "mnt", "minecraft")
	if err := os.Symlink(missing, dir); err != nil {
		t.Fatal(err)
	}
	_, err := f.client().Install(context.Background(), dir, f.release(t), nil)
	wantMessage(t, err, dir)
	if to, err := os.Readlink(dir); err != nil || to != missing {
		t.Errorf("link: %q, %v", to, err)
	}
	wantGone(t, filepath.Join(base, "mnt"))
}

func TestSymlinkToDirectoryAsServerDirectory(t *testing.T) {
	f := newFake(t)
	base := t.TempDir()
	real := filepath.Join(base, "disk")
	os.Mkdir(real, 0o755)
	dir := filepath.Join(base, "minecraft")
	if err := os.Symlink(real, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client().Install(context.Background(), dir, f.release(t), nil); err != nil {
		t.Fatal(err)
	}
	if err := instance.Check(real); err != nil {
		t.Error(err)
	}
	if to, _ := os.Readlink(dir); to != real {
		t.Error("link replaced")
	}
}

func TestSymlinkedStageDirectoryIsNotOurs(t *testing.T) {
	f := newFake(t)
	base := t.TempDir()
	elsewhere := filepath.Join(base, "elsewhere")
	put(t, filepath.Join(elsewhere, "precious"), "DATA")
	dir := filepath.Join(base, "srv")
	os.Mkdir(dir, 0o755)
	if err := os.Symlink(elsewhere, filepath.Join(dir, ".mcsctl")); err != nil {
		t.Fatal(err)
	}
	_, err := f.client().Install(context.Background(), dir, f.release(t), nil)
	if !errors.Is(err, instance.ErrNotEmpty) {
		t.Fatalf("err = %v", err)
	}
	wantFile(t, filepath.Join(elsewhere, "precious"), "DATA")
	if _, err := os.Readlink(filepath.Join(dir, ".mcsctl")); err != nil {
		t.Error("link removed")
	}
}

func TestFailureRemovesOnlyTheDirectoriesItCreated(t *testing.T) {
	f := newFake(t)
	base := t.TempDir()
	put(t, filepath.Join(base, "keep"), "x")
	dir := filepath.Join(base, "a", "b", "srv")
	bad := f.release(t)
	bad.ServerSHA1 = strings.Repeat("0", 40)
	_, err := f.client().Install(context.Background(), dir, bad, func(s string) {
		if s == "fabric.step.game" {
			put(t, filepath.Join(base, "a", "b", "other", "file"), "x")
		}
	})
	if err == nil {
		t.Fatal("expected an error")
	}
	wantFile(t, filepath.Join(base, "keep"), "x")
	wantFile(t, filepath.Join(base, "a", "b", "other", "file"), "x")
	wantGone(t, dir)
}

func TestInstallSucceedsWhateverTheStageCleanup(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	linkHook(t, func(src, dst string) error {
		err := os.Link(src, dst)
		if filepath.Base(dst) == "mcsctl.json" { // the last one: the install is done
			os.Chmod(filepath.Dir(src), 0o500) // as root this changes nothing
			t.Cleanup(func() { os.Chmod(filepath.Dir(src), 0o755) })
		}
		return err
	})
	if _, err := f.client().Install(context.Background(), dir, f.release(t), nil); err != nil {
		t.Fatal(err)
	}
	if err := instance.Check(dir); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupFailureIsReportedWithTheError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	f := newFake(t)
	dir := t.TempDir()
	linkHook(t, func(src, dst string) error {
		if filepath.Base(dst) == "eula.txt" {
			os.Chmod(dir, 0o500) // the undo will not be able to remove the launcher
			t.Cleanup(func() { os.Chmod(dir, 0o755) })
			return &os.LinkError{Op: "link", Old: src, New: dst, Err: os.ErrExist}
		}
		return os.Link(src, dst)
	})
	_, err := f.client().Install(context.Background(), dir, f.release(t), nil)
	if !errors.Is(err, instance.ErrNotEmpty) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "fabric-server-launch.jar") {
		t.Errorf("cleanup failure not reported: %v", err)
	}
}

func TestRedirectFromHTTPSToLoopbackHTTPIsRefused(t *testing.T) {
	var hits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write([]byte(`[{"version": "9.9", "stable": true}]`))
	}))
	defer plain.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL, http.StatusFound)
	}))
	defer srv.Close()
	c := &Client{MetaURL: srv.URL, HTTP: srv.Client()}
	_, err := c.Latest(context.Background())
	wantMessage(t, err, plain.URL)
	if hits.Load() != 0 {
		t.Error("followed the redirect")
	}
}

func setHook[T any](t *testing.T, hook *T, v T) {
	t.Helper()
	old := *hook
	*hook = v
	t.Cleanup(func() { *hook = old })
}

func TestLosingInstallLeavesTheDirectoryToTheWinner(t *testing.T) {
	f := newFake(t)
	base := t.TempDir()
	dir := filepath.Join(base, "a", "srv")
	var winner *os.File
	setHook(t, &afterMakeDirs, func() {
		var err error
		if winner, err = os.Open(dir); err != nil {
			t.Error(err)
		} else if err := syscall.Flock(int(winner.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Error(err)
		}
	})
	_, err := f.client().Install(context.Background(), dir, f.release(t), nil)
	wantMessage(t, err, dir)
	if winner == nil {
		t.Fatal("hook did not run")
	}
	defer winner.Close()
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Errorf("directory of the winner removed: %v", err)
	}
	// the winner goes on and can lock it again once the loser is gone
	afterMakeDirs = nil
	syscall.Flock(int(winner.Fd()), syscall.LOCK_UN)
	if _, err := f.client().Install(context.Background(), dir, f.release(t), nil); err != nil {
		t.Fatal(err)
	}
}

// Another install may make some of the directories at the same time, and then lose the
// lock. If this one fails, the empty ones go too, as nobody had them before; one with
// something in it stays, and so does what was there before.
func TestFailureAfterARaceLeavesNoEmptyDirectories(t *testing.T) {
	for _, full := range []bool{false, true} {
		f := newFake(t)
		base := t.TempDir()
		dir := filepath.Join(base, "a", "b", "srv")
		other := filepath.Join(base, "a", "b") // what the other install makes first
		setHook(t, &mkdir, func(path string, perm os.FileMode) error {
			if path == other {
				if err := os.Mkdir(path, perm); err != nil {
					t.Fatal(err)
				}
				if full {
					if err := os.WriteFile(filepath.Join(path, "theirs"), nil, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			return os.Mkdir(path, perm)
		})
		bad := f.release(t)
		bad.ServerSHA1 = strings.Repeat("0", 40)
		if _, err := f.client().Install(context.Background(), dir, bad, nil); err == nil {
			t.Fatal("it was installed")
		}
		if full {
			if _, err := os.Stat(filepath.Join(other, "theirs")); err != nil {
				t.Error(err)
			}
			wantGone(t, dir)
		} else {
			wantGone(t, filepath.Join(base, "a"))
		}
		if _, err := os.Stat(base); err != nil {
			t.Error(err)
		}
	}
}

func TestTrailingSlashDoesNotHideABrokenSymlink(t *testing.T) {
	f := newFake(t)
	base := t.TempDir()
	dir := filepath.Join(base, "minecraft")
	missing := filepath.Join(base, "mnt", "minecraft")
	os.Symlink(missing, dir)
	_, err := f.client().Install(context.Background(), dir+"/", f.release(t), nil)
	wantMessage(t, err, dir)
	var fe *Error
	if !errors.As(err, &fe) || fe.Msg.Key != "fabric.bad_dir" {
		t.Errorf("err = %v, want it to be recognised as a broken link", err)
	}
	if to, err := os.Readlink(dir); err != nil || to != missing {
		t.Errorf("link: %q, %v", to, err)
	}
	wantGone(t, filepath.Join(base, "mnt"))
}

// order records the destinations of link, and what exists when the manifest
// is about to be placed.
func recordPlacement(t *testing.T, dir string, fail error) (order *[]string, atManifest *[]string) {
	order, atManifest = new([]string), new([]string)
	linkHook(t, func(src, dst string) error {
		*order = append(*order, filepath.Base(dst))
		if filepath.Base(dst) == "mcsctl.json" {
			for _, rel := range []string{"fabric-server-launch.jar", "eula.txt", ".fabric/server/26.3-server.jar"} {
				if _, err := os.Lstat(filepath.Join(dir, rel)); err == nil {
					*atManifest = append(*atManifest, rel)
				}
			}
		}
		if fail != nil {
			return &os.LinkError{Op: "link", Old: src, New: dst, Err: fail}
		}
		return os.Link(src, dst)
	})
	return order, atManifest
}

func TestManifestIsPlacedLast(t *testing.T) {
	for name, fail := range map[string]error{"link": nil, "copy": syscall.EPERM} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			dir := t.TempDir()
			order, atManifest := recordPlacement(t, dir, fail)
			if _, err := f.client().Install(context.Background(), dir, f.release(t), nil); err != nil {
				t.Fatal(err)
			}
			if n := len(*order); n != 4 || (*order)[n-1] != "mcsctl.json" {
				t.Errorf("order %v", *order)
			}
			if len(*atManifest) != 3 {
				t.Errorf("when the manifest was placed, only %v were there", *atManifest)
			}
		})
	}
}

func TestRollbackKeepsAFileThatReplacedOurs(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	linkHook(t, func(src, dst string) error {
		if filepath.Base(dst) == "eula.txt" {
			launcher := filepath.Join(dir, "fabric-server-launch.jar")
			// moved, not removed: a freed inode could be reused by the new file
			os.Rename(launcher, launcher+".ours")
			put(t, launcher, "REPLACED")
			put(t, dst, "FOREIGN")
		}
		return os.Link(src, dst)
	})
	_, err := f.client().Install(context.Background(), dir, f.release(t), nil)
	if !errors.Is(err, instance.ErrNotEmpty) {
		t.Fatalf("err = %v", err)
	}
	wantFile(t, filepath.Join(dir, "fabric-server-launch.jar"), "REPLACED")
	wantFile(t, filepath.Join(dir, "eula.txt"), "FOREIGN")
}

// What took the place of a file of ours is not ours, even if the system gives it the
// number of the one that was removed: the install keeps that one, so it cannot be reused.
func TestRollbackKeepsAFileWithTheNumberOfOurs(t *testing.T) {
	for range 20 {
		f := newFake(t)
		dir := t.TempDir()
		linkHook(t, func(src, dst string) error {
			if filepath.Base(dst) == "eula.txt" {
				for _, name := range []string{"fabric-server-launch.jar", filepath.Join(".fabric", "server")} {
					path := filepath.Join(dir, name)
					before, err := os.Lstat(path)
					if err != nil {
						t.Fatal(err)
					}
					os.RemoveAll(path)
					if before.IsDir() {
						os.Mkdir(path, 0o755)
					} else {
						put(t, path, "REPLACED")
					}
					if after, err := os.Lstat(path); err == nil && os.SameFile(before, after) {
						t.Logf("%s has the number of ours", name)
					}
				}
				put(t, dst, "FOREIGN")
			}
			return os.Link(src, dst)
		})
		_, err := f.client().Install(context.Background(), dir, f.release(t), nil)
		if !errors.Is(err, instance.ErrNotEmpty) {
			t.Fatalf("err = %v", err)
		}
		wantFile(t, filepath.Join(dir, "fabric-server-launch.jar"), "REPLACED")
		if fi, err := os.Stat(filepath.Join(dir, ".fabric", "server")); err != nil || !fi.IsDir() {
			t.Fatalf("the folder that replaced ours has gone: %v", err)
		}
	}
}

func TestAWorldThatAppearsDuringTheDownloadStopsTheInstall(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	_, err := f.client().Install(context.Background(), dir, f.release(t), func(s string) {
		if s == "fabric.step.game" {
			put(t, filepath.Join(dir, "world", "level.dat"), "WORLD")
		}
	})
	if !errors.Is(err, instance.ErrNotEmpty) {
		t.Fatalf("err = %v", err)
	}
	wantFile(t, filepath.Join(dir, "world", "level.dat"), "WORLD")
	wantGone(t, filepath.Join(dir, "mcsctl.json"))
	wantGone(t, filepath.Join(dir, "fabric-server-launch.jar"))
}

// synced records the directories that were synced, and whether the manifest
// was already in place.
type syncRecord struct {
	path     string
	manifest bool
}

func recordSyncs(t *testing.T, dir string, failWhen func(syncRecord) bool) *[]syncRecord {
	calls := new([]syncRecord)
	setHook(t, &syncDir, func(path string) error {
		_, err := os.Lstat(filepath.Join(dir, "mcsctl.json"))
		rec := syncRecord{path, err == nil}
		*calls = append(*calls, rec)
		if failWhen != nil && failWhen(rec) {
			return errors.New("injected sync failure")
		}
		return nil
	})
	return calls
}

func TestDirectoriesAreSyncedBeforeAndAfterTheManifest(t *testing.T) {
	f := newFake(t)
	base := t.TempDir()
	dir := filepath.Join(base, "a", "srv")
	calls := recordSyncs(t, dir, nil)
	if _, err := f.client().Install(context.Background(), dir, f.release(t), nil); err != nil {
		t.Fatal(err)
	}
	before, after := map[string]bool{}, map[string]bool{}
	for _, c := range *calls {
		if c.manifest {
			after[c.path] = true
		} else {
			before[c.path] = true
		}
	}
	for _, p := range []string{
		filepath.Join(dir, ".fabric", "server"), filepath.Join(dir, ".fabric"), dir, filepath.Join(base, "a"), base,
	} {
		if !before[p] {
			t.Errorf("%s not synced before the manifest", p)
		}
	}
	if !after[dir] {
		t.Errorf("server directory not synced after the manifest: %v", *calls)
	}
	if n := len(*calls); n == 0 || (*calls)[n-1].path != dir || !(*calls)[n-1].manifest {
		t.Errorf("last sync of %v", *calls)
	}
}

func TestSyncFailureBeforeTheManifestUndoesTheInstall(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	recordSyncs(t, dir, func(c syncRecord) bool { return !c.manifest })
	_, err := f.client().Install(context.Background(), dir, f.release(t), nil)
	wantMessage(t, err, "injected")
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestSyncFailureAfterTheManifestIsReportedButNothingIsUndone(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	recordSyncs(t, dir, func(c syncRecord) bool { return c.manifest })
	_, err := f.client().Install(context.Background(), dir, f.release(t), nil)
	wantMessage(t, err, "injected")
	if err := instance.Check(dir); err != nil {
		t.Errorf("the finished server was undone: %v", err)
	}
}

func TestStageCleanupFailureIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	f := newFake(t)
	dir := t.TempDir()
	stage := filepath.Join(dir, ".mcsctl", "stage")
	linkHook(t, func(src, dst string) error {
		if filepath.Base(dst) == "eula.txt" {
			os.Chmod(stage, 0o500) // its contents can no longer be removed
			t.Cleanup(func() { os.Chmod(stage, 0o755) })
			return &os.LinkError{Op: "link", Old: src, New: dst, Err: os.ErrExist}
		}
		return os.Link(src, dst)
	})
	_, err := f.client().Install(context.Background(), dir, f.release(t), nil)
	if !errors.Is(err, instance.ErrNotEmpty) || !strings.Contains(err.Error(), ".mcsctl") {
		t.Errorf("err = %v", err)
	}
}

func TestInstallIgnoresLeftoversOfTheBaseline(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	for _, content := range []string{"", "white-li"} {
		leftover, err := os.CreateTemp(dir, ".server.properties.mcsctl-*")
		if err != nil {
			t.Fatal(err)
		}
		leftover.WriteString(content)
		leftover.Close()
	}
	if _, err := f.client().Install(context.Background(), dir, f.release(t), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "server.properties")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("there is a server.properties: %v", err)
	}
}
