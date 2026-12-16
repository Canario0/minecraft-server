package instance

import (
	"archive/zip"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// Check is the gate before every launch of Java: opening a world with a newer
// game converts it for good. It returns nil only if the manifest, the jars that
// Java runs and the world, if there is one, are all of the same game version,
// and the jars are the ones that were installed: for Fabric its launcher and
// Mojang's jar, for Paper paper.jar and Mojang's jar, for Vanilla Mojang's
// server.jar. Anything of that it cannot read is an error. It does not look at
// what the loader generates or downloads by itself, such as
// .fabric/server/fabric-loader-server-*.jar or the jar that Paper patches.
func Check(dir string) error {
	m, err := ReadManifest(dir)
	if err != nil {
		return err
	}
	switch m.Loader {
	case "vanilla":
		return checkVanilla(dir, m)
	case "paper":
		paper, err := readPaperJar(dir, m.LauncherSHA256)
		return checkLaunched(dir, m, paper, err)
	}
	launcher, err := readLauncher(dir, m.LauncherSHA256)
	if err := checkLaunched(dir, m, launcher, err); err != nil {
		return err
	}
	if launcher.loader != m.LoaderVersion {
		return problem("instance.loader_mismatch", m.LoaderVersion, launcherJar(dir), launcher.loader)
	}
	return nil
}

func checkVanilla(dir string, m Manifest) error {
	jar, jarErr := readGameJar(GameJar(dir, m), m.GameJarSHA1)
	if jarErr != nil && jar.game == "" {
		return jarErr
	}
	world, err := WorldVersion(dir)
	if err != nil {
		return err
	}
	if jar.game != m.GameVersion || world != "" && world != m.GameVersion {
		return &MismatchError{Manifest: m.GameVersion, Jar: jar.game, World: world}
	}
	return jarErr
}

// checkLaunched checks a server whose launcher, the jar that Java runs, runs
// Mojang's jar of the game version that it carries: Fabric's launcher or
// paper.jar. launcher and launcherErr are what reading it gave.
func checkLaunched(dir string, m Manifest, launcher jarInfo, launcherErr error) error {
	if launcherErr != nil && launcher.game == "" {
		return launcherErr
	}
	jar, jarErr := readGameJar(GameJar(dir, m), m.GameJarSHA1)
	// Without the jar, the launcher would download the one for its own version.
	if jarErr != nil && jar.game == "" && launcher.game == m.GameVersion {
		return jarErr
	}
	world, err := WorldVersion(dir)
	if err != nil {
		return err
	}
	// A version mismatch says more than the checksum that comes with it.
	if runs := willRun(launcher, jar, m.GameVersion); runs != m.GameVersion || world != "" && world != m.GameVersion {
		return &MismatchError{Manifest: m.GameVersion, Jar: runs, World: world}
	}
	if launcherErr != nil {
		return launcherErr
	}
	return jarErr
}

// Reconstruct works out a missing manifest from the files in dir, without
// writing it. It refuses if there is a manifest, even a broken one, if there is
// no world to confirm the version, if jars and world do not agree, or if there
// are the jars of more than one kind of server, as any of them may have been the
// one that ran.
func Reconstruct(dir string) (Manifest, error) {
	path := manifestPath(dir)
	if _, err := os.Lstat(path); err == nil {
		return Manifest{}, &ProblemError{Msg: i18n.Message{Key: "instance.manifest_exists", Args: []string{path}}, Err: os.ErrExist}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Manifest{}, unreadable(path, err)
	}
	var found []string // loaders
	var jars []string
	for _, loader := range []string{"fabric", "paper", "vanilla"} {
		jar := LaunchJar(Manifest{Loader: loader})
		ok, err := exists(filepath.Join(dir, jar))
		if err != nil {
			return Manifest{}, err
		}
		if ok {
			found, jars = append(found, loader), append(jars, jar)
		}
	}
	switch {
	case len(found) > 1:
		return Manifest{}, problem("instance.two_loaders", dir, strings.Join(jars, ", "))
	case len(found) == 0 || found[0] == "fabric":
		return reconstructFabric(dir, path)
	case found[0] == "paper":
		return reconstructPaper(dir, path)
	}
	return reconstructVanilla(dir, path)
}

func reconstructVanilla(dir, path string) (Manifest, error) {
	m := Manifest{Loader: "vanilla"}
	jar, err := readGameJar(GameJar(dir, m), "")
	if err != nil {
		return Manifest{}, err
	}
	world, err := WorldVersion(dir)
	if err != nil {
		return Manifest{}, err
	}
	if world == "" {
		return Manifest{}, problem("instance.no_world", dir)
	}
	if jar.game != world {
		return Manifest{}, &MismatchError{Jar: jar.game, World: world}
	}
	m.GameVersion, m.JavaMajor, m.GameJarSHA1 = jar.game, jar.java, jar.sum
	if err := m.validate(path); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func reconstructFabric(dir, path string) (Manifest, error) {
	launcher, err := readLauncher(dir, "")
	if err != nil {
		return Manifest{}, err
	}
	// Jars of other versions may be around; the launcher decides which one runs.
	m := Manifest{
		Loader: "fabric", GameVersion: launcher.game, LoaderVersion: launcher.loader,
		LauncherSHA256: launcher.sum,
	}
	jar, err := readGameJar(GameJar(dir, m), "")
	if err != nil {
		return Manifest{}, err
	}
	world, err := WorldVersion(dir)
	if err != nil {
		return Manifest{}, err
	}
	if world == "" {
		return Manifest{}, problem("instance.no_world", dir)
	}
	if runs := willRun(launcher, jar, world); runs != world {
		return Manifest{}, &MismatchError{Jar: runs, World: world}
	}
	m.JavaMajor, m.GameJarSHA1 = jar.java, jar.sum
	if err := m.validate(path); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func reconstructPaper(dir, path string) (Manifest, error) {
	paper, err := readPaperJar(dir, "")
	if err != nil {
		return Manifest{}, err
	}
	m := Manifest{Loader: "paper", GameVersion: paper.game, LauncherSHA256: paper.sum}
	jar, err := readGameJar(GameJar(dir, m), "")
	if err != nil {
		return Manifest{}, err
	}
	world, err := WorldVersion(dir)
	if err != nil {
		return Manifest{}, err
	}
	if world == "" {
		return Manifest{}, problem("instance.no_world", dir)
	}
	if runs := willRun(paper, jar, world); runs != world {
		return Manifest{}, &MismatchError{Jar: runs, World: world}
	}
	if m.LoaderVersion, err = paperBuild(dir, paper); err != nil {
		return Manifest{}, err
	}
	m.JavaMajor, m.GameJarSHA1 = max(jar.java, paper.java), jar.sum
	if err := m.validate(path); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// paperBuild reads the build of paper.jar, which only the jar that it makes on
// its first run says, if that jar is the one paper.jar lists.
func paperBuild(dir string, paper jarInfo) (string, error) {
	path := filepath.Join(dir, "versions", paper.game, "paper-"+paper.game+".jar")
	if paper.patched == "" {
		return "", unreadable(path, errors.New(paperJar+" does not list it"))
	}
	info, err := readJar(path, paper.patched, sha256.New(), func(read func(string) ([]byte, error), j *jarInfo) error {
		data, err := read("META-INF/MANIFEST.MF")
		if err != nil {
			return err
		}
		for line := range strings.Lines(string(data)) {
			if v, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "Build-Number: "); ok {
				j.loader = v
			}
		}
		if !buildRe.MatchString(j.loader) {
			return errors.New("META-INF/MANIFEST.MF: no valid Build-Number")
		}
		return nil
	})
	return info.loader, err
}

// exists reports whether there is anything at path, without following a link.
func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, unreadable(path, err)
	}
	return true, nil
}

// jarInfo is what a jar says about itself.
type jarInfo struct {
	sum     string
	game    string
	loader  string // launcher only, or the build that Paper's patched jar says
	java    int    // game jar and paper.jar
	patched string // paper.jar only: the SHA-256 of the jar it makes, if it lists it
}

// willRun returns the game version that would run: want only if both the
// launcher and the game jar are of that version.
func willRun(launcher, jar jarInfo, want string) string {
	if launcher.game != want {
		return launcher.game
	}
	return jar.game
}

// readLauncher reads the Fabric launcher, which carries the version of the game
// it runs.
func readLauncher(dir, wantSum string) (jarInfo, error) {
	return readJar(launcherJar(dir), wantSum, sha256.New(), func(read func(string) ([]byte, error), j *jarInfo) error {
		data, err := read("install.properties")
		if err != nil {
			return err
		}
		props, err := parseProperties(data)
		j.game, j.loader = props["game-version"], props["fabric-loader-version"]
		if err != nil {
			return err
		}
		return checkGame("install.properties", j.game)
	})
}

func readGameJar(path, wantSum string) (jarInfo, error) {
	return readJar(path, wantSum, sha1.New(), readVersionJSON)
}

// readPaperJar reads paper.jar, which carries the version.json of the game it
// patches, and the list of the jars it makes.
func readPaperJar(dir, wantSum string) (jarInfo, error) {
	return readJar(filepath.Join(dir, paperJar), wantSum, sha256.New(), func(read func(string) ([]byte, error), j *jarInfo) error {
		if err := readVersionJSON(read, j); err != nil {
			return err
		}
		// Lines of "<sha256>\t<game version>\t<path>".
		data, err := read("META-INF/versions.list")
		if err != nil {
			return nil // only the build depends on it
		}
		for line := range strings.Lines(string(data)) {
			f := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
			if len(f) == 3 && f[1] == j.game && f[2] == j.game+"/paper-"+j.game+".jar" && sha256Re.MatchString(f[0]) {
				j.patched = f[0]
			}
		}
		return nil
	})
}

func readVersionJSON(read func(string) ([]byte, error), j *jarInfo) error {
	data, err := read("version.json")
	if err != nil {
		return err
	}
	var v struct {
		ID   string `json:"id"`
		Java int    `json:"java_version"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	j.game, j.java = v.ID, v.Java
	return checkGame("version.json", j.game)
}

func checkGame(name, game string) error {
	if !validVersion(game) {
		return fmt.Errorf("%s: no valid game version", name)
	}
	return nil
}

// readJar hashes a jar and parses it with parse, which reads its entries by
// name. wantSum may be empty. When only the checksum is wrong, it returns the
// info along with the error.
func readJar(path, wantSum string, h hash.Hash, parse func(read func(name string) ([]byte, error), j *jarInfo) error) (jarInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return jarInfo{}, unreadable(path, err)
	}
	defer f.Close()
	size, err := io.Copy(h, f)
	if err != nil {
		return jarInfo{}, unreadable(path, err)
	}
	info := jarInfo{sum: hex.EncodeToString(h.Sum(nil))}
	var sumErr error
	if wantSum != "" && info.sum != wantSum {
		sumErr = problem("instance.checksum", path)
	}

	z, err := zip.NewReader(f, size)
	if err == nil {
		err = parse(func(name string) ([]byte, error) { return readEntry(z, name) }, &info)
	}
	if err != nil {
		if sumErr != nil {
			return jarInfo{}, sumErr
		}
		return jarInfo{}, unreadable(path, err)
	}
	return info, sumErr
}

func readEntry(z *zip.Reader, name string) ([]byte, error) {
	const maxSize = 1 << 20
	var found *zip.File
	for _, f := range z.File {
		if f.Name != name {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("%s: more than one", name)
		}
		found = f
	}
	if found == nil {
		return nil, fmt.Errorf("%s: not found", name)
	}
	if found.UncompressedSize64 > maxSize {
		return nil, fmt.Errorf("%s: too big", name)
	}
	rc, err := found.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc) // never returns more than the declared size
}
