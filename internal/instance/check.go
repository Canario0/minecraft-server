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

	"github.com/Canario0/minecraft-server/internal/checksum"
)

// Check reports whether the manifest, the installed jars and the world agree on the
// game version and the jars match their recorded checksums. Files the loader generates
// itself are not checked.
func Check(dir string) error { return CheckChange(dir, "") }

// CheckChange is Check for a change of game version from from, whose world the new
// version converts: a world of from is also accepted.
func CheckChange(dir, from string) error {
	m, err := ReadManifest(dir)
	if err != nil {
		return err
	}
	switch m.Loader {
	case "vanilla":
		return checkVanilla(dir, m, from)
	case "paper":
		paper, err := readPaperJar(dir, m.LauncherSHA256)
		return checkLaunched(dir, m, from, paper, err)
	}
	launcher, err := readLauncher(dir, m.LauncherSHA256)
	if err := checkLaunched(dir, m, from, launcher, err); err != nil {
		return err
	}
	if launcher.loader != m.LoaderVersion {
		return problem("instance.loader_mismatch", m.LoaderVersion, launcherJar(dir), launcher.loader)
	}
	return nil
}

func checkVanilla(dir string, m Manifest, from string) error {
	jar, jarErr := readGameJar(GameJar(dir, m), m.GameJarSHA1)
	if jarErr != nil && jar.game == "" {
		return jarErr
	}
	world, err := WorldVersion(dir)
	if err != nil {
		return err
	}
	if jar.game != m.GameVersion || !worldFits(world, m.GameVersion, from) {
		return &MismatchError{Manifest: m.GameVersion, Jar: jar.game, World: world}
	}
	return jarErr
}

// checkLaunched checks a server whose launcher, the jar that Java runs, runs
// Mojang's jar of the game version that it carries: Fabric's launcher or
// paper.jar. launcher and launcherErr are what reading it gave.
func checkLaunched(dir string, m Manifest, from string, launcher jarInfo, launcherErr error) error {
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
	if runs := willRun(launcher, jar, m.GameVersion); runs != m.GameVersion || !worldFits(world, m.GameVersion, from) {
		return &MismatchError{Manifest: m.GameVersion, Jar: runs, World: world}
	}
	if launcherErr != nil {
		return launcherErr
	}
	return jarErr
}

// worldFits reports whether a world of version world can run on game: there is
// none, it is of game, or it is of from, the version of a change.
func worldFits(world, game, from string) bool {
	return world == "" || world == game || world == from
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
			if len(f) == 3 && f[1] == j.game && f[2] == j.game+"/paper-"+j.game+".jar" && checksum.Valid("sha256", f[0]) {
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
	if !ValidVersion(game) {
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
