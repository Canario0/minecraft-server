package instance

import (
	"archive/zip"
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

type entry struct{ name, body string }

func zipOf(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, e := range entries {
		f, err := w.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(e.body))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func versionJSON(v string) entry {
	return entry{"version.json", fmt.Sprintf(`{"id": %q, "name": %q, "java_version": 25}`, v, v)}
}

func launcherZip(t *testing.T, game string) []byte {
	return zipOf(t, entry{"install.properties", "fabric-loader-version=0.20.1\r\ngame-version=" + game + "\r\n"})
}

func launcherPath(dir string) string { return filepath.Join(dir, "fabric-server-launch.jar") }

var loaders = []string{"fabric", "paper", "vanilla"}

func paperPath(dir string) string { return filepath.Join(dir, "paper.jar") }

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// patchedPaper is the jar that Paper makes for itself on its first run, which
// says its build.
func patchedPaper(t *testing.T, build string) []byte {
	return zipOf(t, entry{"META-INF/MANIFEST.MF", "Manifest-Version: 1.0\r\nImplementation-Title: Paper\r\nBuild-Number: " + build + "\r\n\r\n"})
}

// paperZip is a paper.jar of game version game, as its real one is laid out:
// version.json, and the list of the jars it makes with their SHA-256.
func paperZip(t *testing.T, game string, patched []byte) []byte {
	return zipOf(t, versionJSON(game),
		entry{"META-INF/versions.list", sha256Hex(patched) + "\t" + game + "\t" + game + "/paper-" + game + ".jar\n"})
}

// patchedPath is where Paper leaves the jar it makes for game.
func patchedPath(dir, game string) string {
	return filepath.Join(dir, "versions", game, "paper-"+game+".jar")
}

// newServer builds a Fabric server whose files match its manifest's hashes,
// whatever versions they claim: the launcher, or paper.jar, says the manifest's
// and Mojang's jar says jar. An empty world means there is none.
func newServer(t *testing.T, manifest, jar, world string) (string, Manifest) {
	t.Helper()
	return newServerOf(t, "fabric", manifest, jar, world)
}

// newServerOf is newServer for any loader.
func newServerOf(t *testing.T, loader, manifest, jar, world string) (string, Manifest) {
	t.Helper()
	dir := t.TempDir()
	game := zipOf(t, versionJSON(jar))
	s1 := sha1.Sum(game)
	m := Manifest{Loader: loader, GameVersion: manifest, JavaMajor: 25, GameJarSHA1: hex.EncodeToString(s1[:])}
	if loader == "fabric" {
		launcher := launcherZip(t, manifest)
		s256 := sha256.Sum256(launcher)
		m.LoaderVersion, m.LauncherSHA256 = "0.20.1", hex.EncodeToString(s256[:])
		write(t, launcherPath(dir), launcher)
	}
	if loader == "paper" {
		// As after its first run.
		patched := patchedPaper(t, "277")
		paper := paperZip(t, manifest, patched)
		m.LoaderVersion, m.LauncherSHA256 = "277", sha256Hex(paper)
		write(t, paperPath(dir), paper)
		write(t, patchedPath(dir, manifest), patched)
	}
	write(t, GameJar(dir, m), game)
	if err := WriteManifest(dir, m); err != nil {
		t.Fatal(err)
	}
	if world != "" {
		writeWorld(t, dir, "world", world)
	}
	return dir, m
}

// wantRefusal checks that err is translatable and mentions what is wrong.
func wantRefusal(t *testing.T, err error, mentions string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	var m interface{ Message() i18n.Message }
	if !errors.As(err, &m) {
		t.Fatalf("not translatable: %T %v", err, err)
	}
	for _, lang := range []string{"en", "es"} {
		if text := i18n.New(lang).M(m.Message()); !strings.Contains(text, mentions) || strings.Contains(text, "%!") {
			t.Errorf("%s: %q does not mention %q", lang, text, mentions)
		}
	}
}

func TestCheck(t *testing.T) {
	for _, tt := range []struct {
		manifest, jar, world string
		ok                   bool
	}{
		{"26.3", "26.3", "26.3", true},
		{"26.3", "26.3", "", true},
		{"26.3", "26.4", "26.3", false},
		{"26.3", "26.4", "", false},
		{"26.3", "26.3", "26.4", false},
		{"26.3", "26.3", "26.2", false},
		{"26.4", "26.4", "26.3", false},
		{"26.3", "26.3.1", "26.3", false},
	} {
		for _, loader := range loaders {
			t.Run(loader+"/"+tt.manifest+"/"+tt.jar+"/"+tt.world, func(t *testing.T) {
				dir, _ := newServerOf(t, loader, tt.manifest, tt.jar, tt.world)
				err := Check(dir)
				if tt.ok {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				var mm *MismatchError
				if !errors.As(err, &mm) {
					t.Fatalf("got %v, want a MismatchError", err)
				}
				if want := (MismatchError{tt.manifest, tt.jar, tt.world}); *mm != want {
					t.Fatalf("got %+v, want %+v", *mm, want)
				}
				wantRefusal(t, err, tt.manifest)
				wantRefusal(t, err, tt.jar)
				wantRefusal(t, err, tt.world)
			})
		}
	}
}

func TestCheckReplacedJar(t *testing.T) {
	for _, loader := range loaders {
		t.Run(loader, func(t *testing.T) {
			dir, m := newServerOf(t, loader, "26.3", "26.3", "26.3")
			write(t, GameJar(dir, m), zipOf(t, versionJSON("26.3"), entry{"extra", "x"}))
			wantRefusal(t, Check(dir), GameJar(dir, m))

			// A download cut short is reported as such, not as a broken zip.
			write(t, GameJar(dir, m), []byte("PK"))
			wantRefusal(t, Check(dir), GameJar(dir, m))
		})
	}
}

// A Vanilla server runs server.jar, whatever else is in the folder.
func TestCheckVanillaIgnoresFabricFiles(t *testing.T) {
	dir, _ := newServerOf(t, "vanilla", "26.3", "26.3", "26.3")
	write(t, launcherPath(dir), launcherZip(t, "26.4"))
	write(t, filepath.Join(dir, ".fabric", "server", "26.4-server.jar"), zipOf(t, versionJSON("26.4")))
	if err := Check(dir); err != nil {
		t.Fatal(err)
	}
}

func TestCheckReplacedLauncher(t *testing.T) {
	dir, _ := newServer(t, "26.3", "26.3", "26.3")
	write(t, launcherPath(dir), append(launcherZip(t, "26.3"), 0))
	wantRefusal(t, Check(dir), launcherPath(dir))
}

// The launcher picks the game jar from its own install.properties, so one built
// for another version would run that one whatever the 26.3 jar says.
func TestCheckLauncherForAnotherVersion(t *testing.T) {
	dir, m := newServer(t, "26.3", "26.3", "26.3")
	launcher := launcherZip(t, "26.4")
	sum := sha256.Sum256(launcher)
	m.LauncherSHA256 = hex.EncodeToString(sum[:])
	write(t, launcherPath(dir), launcher)
	if err := WriteManifest(dir, m); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		var mm *MismatchError
		if err := Check(dir); !errors.As(err, &mm) || *mm != (MismatchError{"26.3", "26.4", "26.3"}) {
			t.Fatalf("got %v", err)
		}
		os.Remove(GameJar(dir, m)) // it would not be used anyway
	}
}

// Paper patches Mojang's jar of its own version, so a paper.jar of another
// version would run that one whatever the 26.3 jar says.
func TestCheckPaperJarOfAnotherVersion(t *testing.T) {
	dir, m := newServerOf(t, "paper", "26.3", "26.3", "26.3")
	paper := paperZip(t, "26.4", patchedPaper(t, "277"))
	m.LauncherSHA256 = sha256Hex(paper)
	write(t, paperPath(dir), paper)
	if err := WriteManifest(dir, m); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		var mm *MismatchError
		if err := Check(dir); !errors.As(err, &mm) || *mm != (MismatchError{"26.3", "26.4", "26.3"}) {
			t.Fatalf("got %v", err)
		}
		os.Remove(GameJar(dir, m)) // it would not be used anyway
	}
}

func TestCheckReplacedPaperJar(t *testing.T) {
	dir, _ := newServerOf(t, "paper", "26.3", "26.3", "26.3")
	write(t, paperPath(dir), append(paperZip(t, "26.3", patchedPaper(t, "277")), 0))
	wantRefusal(t, Check(dir), paperPath(dir))

	// Without Mojang's jar, Paper would download it.
	dir, m := newServerOf(t, "paper", "26.3", "26.3", "26.3")
	os.Remove(GameJar(dir, m))
	wantRefusal(t, Check(dir), GameJar(dir, m))
}

// What Paper makes on its first run is not checked: it makes it again when it
// does not match paper.jar.
func TestCheckPaperIgnoresWhatItMakes(t *testing.T) {
	dir, _ := newServerOf(t, "paper", "26.3", "26.3", "26.3")
	write(t, patchedPath(dir, "26.3"), []byte("x"))
	write(t, filepath.Join(dir, "cache", "mojang_26.4.jar"), zipOf(t, versionJSON("26.4")))
	if err := Check(dir); err != nil {
		t.Fatal(err)
	}
}

func TestCheckLoaderVersion(t *testing.T) {
	dir, m := newServer(t, "26.3", "26.3", "26.3")
	m.LoaderVersion = "0.19.0"
	if err := WriteManifest(dir, m); err != nil {
		t.Fatal(err)
	}
	err := Check(dir)
	wantRefusal(t, err, "0.19.0")
	wantRefusal(t, err, "0.20.1")
}

func TestCheckFailsClosed(t *testing.T) {
	setJar := func(t *testing.T, dir string, m Manifest, data []byte) {
		sum := sha1.Sum(data)
		m.GameJarSHA1 = hex.EncodeToString(sum[:])
		write(t, GameJar(dir, m), data)
		if err := WriteManifest(dir, m); err != nil {
			t.Fatal(err)
		}
	}
	for name, breakIt := range map[string]func(t *testing.T, dir string, m Manifest){
		"no manifest":      func(t *testing.T, dir string, m Manifest) { os.Remove(filepath.Join(dir, "mcsctl.json")) },
		"corrupt manifest": func(t *testing.T, dir string, m Manifest) { write(t, filepath.Join(dir, "mcsctl.json"), []byte("{")) },
		"null manifest": func(t *testing.T, dir string, m Manifest) {
			write(t, filepath.Join(dir, "mcsctl.json"), []byte("null"))
		},
		"no jar":      func(t *testing.T, dir string, m Manifest) { os.Remove(GameJar(dir, m)) },
		"no launcher": func(t *testing.T, dir string, m Manifest) { os.Remove(filepath.Join(dir, LaunchJar(m))) },
		"corrupt world": func(t *testing.T, dir string, m Manifest) {
			write(t, filepath.Join(dir, "world", "level.dat"), []byte("x"))
		},
		"world without level.dat": func(t *testing.T, dir string, m Manifest) {
			os.Rename(filepath.Join(dir, "world", "level.dat"), filepath.Join(dir, "world", "level.dat_old"))
		},
		"jar is not a zip":     func(t *testing.T, dir string, m Manifest) { setJar(t, dir, m, []byte("x")) },
		"jar has no version":   func(t *testing.T, dir string, m Manifest) { setJar(t, dir, m, zipOf(t, entry{"a", "b"})) },
		"version.json is junk": func(t *testing.T, dir string, m Manifest) { setJar(t, dir, m, zipOf(t, entry{"version.json", "{"})) },
		"version.json has no id": func(t *testing.T, dir string, m Manifest) {
			setJar(t, dir, m, zipOf(t, entry{"version.json", "{}"}))
		},
		"two version.json": func(t *testing.T, dir string, m Manifest) {
			setJar(t, dir, m, zipOf(t, versionJSON("26.3"), versionJSON("26.4")))
		},
	} {
		for _, loader := range loaders {
			if loader == "vanilla" && name == "no launcher" {
				continue
			}
			t.Run(loader+"/"+name, func(t *testing.T) {
				dir, m := newServerOf(t, loader, "26.3", "26.3", "26.3")
				breakIt(t, dir, m)
				wantRefusal(t, Check(dir), dir)
			})
		}
	}
}

func TestManifestRoundTrip(t *testing.T) {
	for _, loader := range loaders {
		dir, want := newServerOf(t, loader, "26.3", "26.3", "")
		if got, err := ReadManifest(dir); err != nil || got != want {
			t.Fatalf("%s: got %+v, %v", loader, got, err)
		}
	}
	if _, err := ReadManifest(t.TempDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing manifest: %v", err)
	}
}

func TestManifestRejectsBadValues(t *testing.T) {
	dir, good := newServer(t, "26.3", "26.3", "")
	path := filepath.Join(dir, "mcsctl.json")
	valid, _ := os.ReadFile(path)

	for _, v := range []string{"", ".", "..", "../26.3", "a/b", `a\b`, "26..3", "26.3\n", " 26.3", "26.3\x00"} {
		m := good
		m.GameVersion = v
		if WriteManifest(dir, m) == nil {
			t.Errorf("wrote game version %q", v)
		}
	}
	for name, change := range map[string]func(*Manifest){
		"loader":         func(m *Manifest) { m.Loader = "forge" }, // would run another jar
		"other loader":   func(m *Manifest) { m.Loader = "paper" }, // a build is a number
		"loader version": func(m *Manifest) { m.LoaderVersion = "" },
		"java":           func(m *Manifest) { m.JavaMajor = 0 },
		"launcher hash":  func(m *Manifest) { m.LauncherSHA256 = "" },
		"jar hash":       func(m *Manifest) { m.GameJarSHA1 = "abc" },
	} {
		m := good
		change(&m)
		if WriteManifest(dir, m) == nil {
			t.Errorf("wrote a bad %s", name)
		}
	}
	if now, _ := os.ReadFile(path); !bytes.Equal(now, valid) {
		t.Fatal("a rejected manifest changed the file")
	}

	write(t, path, bytes.Replace(valid, []byte(`"26.3"`), []byte(`"../26.3"`), 1))
	if _, err := ReadManifest(dir); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read a game version with a path: %v", err)
	}
}

func TestVanillaManifestRejectsBadValues(t *testing.T) {
	dir, good := newServerOf(t, "vanilla", "26.3", "26.3", "")
	path := filepath.Join(dir, "mcsctl.json")
	valid, _ := os.ReadFile(path)
	for name, change := range map[string]func(*Manifest){
		// Vanilla has no loader of its own, nor a launcher.
		"loader version": func(m *Manifest) { m.LoaderVersion = "0.20.1" },
		"launcher hash":  func(m *Manifest) { m.LauncherSHA256 = strings.Repeat("a", 64) },
		"game version":   func(m *Manifest) { m.GameVersion = "../26.3" },
		"java":           func(m *Manifest) { m.JavaMajor = 0 },
		"jar hash":       func(m *Manifest) { m.GameJarSHA1 = "" },
		"loader":         func(m *Manifest) { m.Loader = "Vanilla" },
	} {
		m := good
		change(&m)
		if err := WriteManifest(dir, m); err == nil {
			t.Errorf("wrote a bad %s", name)
		} else {
			wantRefusal(t, err, path)
		}
	}
	if now, _ := os.ReadFile(path); !bytes.Equal(now, valid) {
		t.Fatal("a rejected manifest changed the file")
	}
	write(t, path, bytes.Replace(valid, []byte(`"loader_version": ""`), []byte(`"loader_version": "0.20.1"`), 1))
	if _, err := ReadManifest(dir); err == nil {
		t.Fatal("read a Vanilla manifest with a loader version")
	}
}

func TestReconstruct(t *testing.T) {
	remove := func(dir string) { os.Remove(filepath.Join(dir, "mcsctl.json")) }

	dir, want := newServer(t, "26.3", "26.3", "26.3")
	// Left over from an earlier version: not what the launcher runs.
	write(t, filepath.Join(dir, ".fabric", "server", "26.2-server.jar"), zipOf(t, versionJSON("26.2")))
	if _, err := Reconstruct(dir); !errors.Is(err, os.ErrExist) {
		t.Fatalf("with a manifest in place: %v", err)
	}
	remove(dir)
	got, err := Reconstruct(dir)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "mcsctl.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Reconstruct wrote the manifest")
	}

	for _, v := range [][3]string{{"26.3", "26.3", "26.4"}, {"26.3", "26.4", "26.3"}, {"26.4", "26.3", "26.3"}, {"26.4", "26.4", "26.3"}} {
		dir, _ := newServer(t, v[0], v[1], v[2])
		remove(dir)
		var mm *MismatchError
		if _, err := Reconstruct(dir); !errors.As(err, &mm) {
			t.Errorf("%v: got %v, want a MismatchError", v, err)
		} else {
			wantRefusal(t, err, v[2])
		}
	}

	// With no world there is nothing to confirm the jar against.
	dir, _ = newServer(t, "26.3", "26.3", "")
	remove(dir)
	_, err = Reconstruct(dir)
	wantRefusal(t, err, dir)
}

func TestReconstructLauncherWithPath(t *testing.T) {
	dir, _ := newServer(t, "26.3", "26.3", "26.3")
	os.Remove(filepath.Join(dir, "mcsctl.json"))
	write(t, launcherPath(dir), launcherZip(t, "../../26.3"))
	_, err := Reconstruct(dir)
	wantRefusal(t, err, launcherPath(dir))
}

func TestReconstructVanilla(t *testing.T) {
	remove := func(dir string) { os.Remove(filepath.Join(dir, "mcsctl.json")) }

	dir, want := newServerOf(t, "vanilla", "26.3", "26.3", "26.3")
	remove(dir)
	got, err := Reconstruct(dir)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "mcsctl.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Reconstruct wrote the manifest")
	}

	for _, v := range [][2]string{{"26.4", "26.3"}, {"26.3", "26.4"}} {
		dir, _ := newServerOf(t, "vanilla", v[0], v[0], v[1])
		remove(dir)
		var mm *MismatchError
		if _, err := Reconstruct(dir); !errors.As(err, &mm) || *mm != (MismatchError{Jar: v[0], World: v[1]}) {
			t.Errorf("%v: got %v, want a MismatchError", v, err)
		}
	}

	// With no world there is nothing to confirm the jar against.
	dir, _ = newServerOf(t, "vanilla", "26.3", "26.3", "")
	remove(dir)
	_, err = Reconstruct(dir)
	wantRefusal(t, err, dir)

	// A corrupt server.jar is named.
	dir, _ = newServerOf(t, "vanilla", "26.3", "26.3", "26.3")
	remove(dir)
	write(t, filepath.Join(dir, "server.jar"), []byte("PK"))
	_, err = Reconstruct(dir)
	wantRefusal(t, err, filepath.Join(dir, "server.jar"))
}

func TestPaperManifestRejectsBadValues(t *testing.T) {
	dir, good := newServerOf(t, "paper", "26.3", "26.3", "")
	path := filepath.Join(dir, "mcsctl.json")
	valid, _ := os.ReadFile(path)
	for name, change := range map[string]func(*Manifest){
		"no build":        func(m *Manifest) { m.LoaderVersion = "" },
		"build of Fabric": func(m *Manifest) { m.LoaderVersion = "0.20.1" },
		"build with path": func(m *Manifest) { m.LoaderVersion = "../277" },
		"build zero":      func(m *Manifest) { m.LoaderVersion = "0" },
		"paper.jar hash":  func(m *Manifest) { m.LauncherSHA256 = "" },
		"jar hash":        func(m *Manifest) { m.GameJarSHA1 = strings.Repeat("a", 64) },
		"game version":    func(m *Manifest) { m.GameVersion = "../26.3" },
		"java":            func(m *Manifest) { m.JavaMajor = 0 },
	} {
		m := good
		change(&m)
		if err := WriteManifest(dir, m); err == nil {
			t.Errorf("wrote a bad %s", name)
		} else {
			wantRefusal(t, err, path)
		}
	}
	if now, _ := os.ReadFile(path); !bytes.Equal(now, valid) {
		t.Fatal("a rejected manifest changed the file")
	}
}

func TestReconstructPaper(t *testing.T) {
	remove := func(dir string) { os.Remove(filepath.Join(dir, "mcsctl.json")) }

	dir, want := newServerOf(t, "paper", "26.3", "26.3", "26.3")
	// Left over from an earlier version: not what paper.jar runs.
	write(t, filepath.Join(dir, "cache", "mojang_26.2.jar"), zipOf(t, versionJSON("26.2")))
	remove(dir)
	got, err := Reconstruct(dir)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "mcsctl.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Reconstruct wrote the manifest")
	}

	for _, v := range [][3]string{{"26.3", "26.3", "26.4"}, {"26.3", "26.4", "26.3"}, {"26.4", "26.4", "26.3"}} {
		dir, _ := newServerOf(t, "paper", v[0], v[1], v[2])
		remove(dir)
		var mm *MismatchError
		if _, err := Reconstruct(dir); !errors.As(err, &mm) {
			t.Errorf("%v: got %v, want a MismatchError", v, err)
		} else {
			wantRefusal(t, err, v[2])
		}
	}

	// With no world there is nothing to confirm the jar against.
	dir, _ = newServerOf(t, "paper", "26.3", "26.3", "")
	remove(dir)
	_, err = Reconstruct(dir)
	wantRefusal(t, err, dir)

	// The build is only in the jar that Paper makes: without it, or with one
	// that paper.jar did not make, it is unknown.
	for name, breakIt := range map[string]func(dir string){
		"none":       func(dir string) { os.Remove(patchedPath(dir, "26.3")) },
		"another":    func(dir string) { write(t, patchedPath(dir, "26.3"), patchedPaper(t, "276")) },
		"no build":   func(dir string) { write(t, patchedPath(dir, "26.3"), zipOf(t, entry{"a", "b"})) },
		"bad number": func(dir string) { writeListed(t, dir, patchedPaper(t, "../2")) },
		"no number": func(dir string) {
			writeListed(t, dir, zipOf(t, entry{"META-INF/MANIFEST.MF", "Manifest-Version: 1.0\r\n"}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir, _ := newServerOf(t, "paper", "26.3", "26.3", "26.3")
			remove(dir)
			breakIt(dir)
			_, err := Reconstruct(dir)
			wantRefusal(t, err, patchedPath(dir, "26.3"))
		})
	}

	// A list that points out of the folder is not followed.
	dir, _ = newServerOf(t, "paper", "26.3", "26.3", "26.3")
	remove(dir)
	patched := patchedPaper(t, "277")
	write(t, filepath.Join(dir, "elsewhere.jar"), patched)
	write(t, paperPath(dir), zipOf(t, versionJSON("26.3"),
		entry{"META-INF/versions.list", sha256Hex(patched) + "\t26.3\t../../elsewhere.jar\n"}))
	os.Remove(patchedPath(dir, "26.3"))
	if _, err := Reconstruct(dir); err == nil {
		t.Fatal("followed the list out of the folder")
	}
}

// writeListed puts patched where Paper leaves it, and a paper.jar of 26.3 that
// lists it.
func writeListed(t *testing.T, dir string, patched []byte) {
	write(t, patchedPath(dir, "26.3"), patched)
	write(t, paperPath(dir), paperZip(t, "26.3", patched))
}

// With the files of two kinds of server, which one ran is anyone's guess.
func TestReconstructRefusesTwoLoaders(t *testing.T) {
	for _, loader := range loaders {
		dir, _ := newServerOf(t, loader, "26.3", "26.3", "26.3")
		os.Remove(filepath.Join(dir, "mcsctl.json"))
		write(t, launcherPath(dir), launcherZip(t, "26.3"))
		write(t, filepath.Join(dir, "server.jar"), zipOf(t, versionJSON("26.3")))
		_, err := Reconstruct(dir)
		wantRefusal(t, err, "server.jar")
		wantRefusal(t, err, "fabric-server-launch.jar")
		if _, err := os.Stat(filepath.Join(dir, "mcsctl.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("Reconstruct wrote the manifest")
		}
	}
	for _, other := range []string{"server.jar", "fabric-server-launch.jar"} {
		dir, _ := newServerOf(t, "paper", "26.3", "26.3", "26.3")
		os.Remove(filepath.Join(dir, "mcsctl.json"))
		write(t, filepath.Join(dir, other), zipOf(t, versionJSON("26.3")))
		_, err := Reconstruct(dir)
		wantRefusal(t, err, "paper.jar")
		wantRefusal(t, err, other)
	}
}

func TestJarsOfTheLoader(t *testing.T) {
	v := Manifest{Loader: "vanilla", GameVersion: "26.3"}
	if LaunchJar(v) != "server.jar" || GameJar("/srv", v) != filepath.Join("/srv", "server.jar") {
		t.Errorf("Vanilla's jars: %q, %q", LaunchJar(v), GameJar("/srv", v))
	}
	m := Manifest{Loader: "fabric", GameVersion: "26.3"}
	if got := LaunchJar(m); got != "fabric-server-launch.jar" {
		t.Errorf("LaunchJar = %q", got)
	}
	if got := GameJar("/srv", m); got != filepath.Join("/srv", ".fabric", "server", "26.3-server.jar") {
		t.Errorf("GameJar = %q", got)
	}
	p := Manifest{Loader: "paper", GameVersion: "26.3"}
	if LaunchJar(p) != "paper.jar" || GameJar("/srv", p) != filepath.Join("/srv", "cache", "mojang_26.3.jar") {
		t.Errorf("Paper's jars: %q, %q", LaunchJar(p), GameJar("/srv", p))
	}
	other := Manifest{Loader: "forge", GameVersion: "26.3"}
	if LaunchJar(other) != "" || GameJar("/srv", other) != "" {
		t.Errorf("jars of a loader that is not known: %q, %q", LaunchJar(other), GameJar("/srv", other))
	}
}
