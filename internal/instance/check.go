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

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// Check is the gate before every launch of Java: opening a world with a newer
// game converts it for good. It returns nil only if the manifest, the jars that
// Java runs and the world, if there is one, are all of the same game version,
// and the jars are the ones that were installed: for Fabric its launcher and
// Mojang's jar, for Vanilla Mojang's server.jar. Anything of that it cannot read
// is an error. It does not look at what the launcher generates or downloads by
// itself, such as .fabric/server/fabric-loader-server-*.jar.
func Check(dir string) error {
	m, err := ReadManifest(dir)
	if err != nil {
		return err
	}
	if m.Loader == "vanilla" {
		return checkVanilla(dir, m)
	}
	return checkFabric(dir, m)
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

func checkFabric(dir string, m Manifest) error {
	launcher, launcherErr := readLauncher(dir, m.LauncherSHA256)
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
	if jarErr != nil {
		return jarErr
	}
	if launcher.loader != m.LoaderVersion {
		return problem("instance.loader_mismatch", m.LoaderVersion, launcherJar(dir), launcher.loader)
	}
	return nil
}

// Reconstruct works out a missing manifest from the files in dir, without
// writing it. It refuses if there is a manifest, even a broken one, if there is
// no world to confirm the version, if jars and world do not agree, or if there
// are the jars of both Fabric and Vanilla, as either may have been the one that
// ran.
func Reconstruct(dir string) (Manifest, error) {
	path := manifestPath(dir)
	if _, err := os.Lstat(path); err == nil {
		return Manifest{}, &ProblemError{Msg: i18n.Message{Key: "instance.manifest_exists", Args: []string{path}}, Err: os.ErrExist}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Manifest{}, unreadable(path, err)
	}
	vanilla := filepath.Join(dir, vanillaJar)
	hasVanilla, err := exists(vanilla)
	if err != nil {
		return Manifest{}, err
	}
	hasLauncher, err := exists(launcherJar(dir))
	if err != nil {
		return Manifest{}, err
	}
	switch {
	case hasVanilla && hasLauncher:
		return Manifest{}, problem("instance.two_loaders", dir, vanillaJar, LaunchJar(Manifest{Loader: "fabric"}))
	case hasVanilla:
		return reconstructVanilla(dir, path)
	}
	return reconstructFabric(dir, path)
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
	sum    string
	game   string
	loader string // launcher only
	java   int    // game jar only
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
	return readJar(launcherJar(dir), wantSum, sha256.New(), "install.properties", func(data []byte, j *jarInfo) error {
		props, err := parseProperties(data)
		j.game, j.loader = props["game-version"], props["fabric-loader-version"]
		return err
	})
}

func readGameJar(path, wantSum string) (jarInfo, error) {
	return readJar(path, wantSum, sha1.New(), "version.json", func(data []byte, j *jarInfo) error {
		var v struct {
			ID   string `json:"id"`
			Java int    `json:"java_version"`
		}
		err := json.Unmarshal(data, &v)
		j.game, j.java = v.ID, v.Java
		return err
	})
}

// readJar hashes a jar and parses its entry called name. wantSum may be empty.
// When only the checksum is wrong, it returns the info along with the error.
func readJar(path, wantSum string, h hash.Hash, name string, parse func([]byte, *jarInfo) error) (jarInfo, error) {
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

	data, err := readEntry(f, size, name)
	if err == nil {
		err = parse(data, &info)
	}
	if err == nil && !validVersion(info.game) {
		err = fmt.Errorf("%s: no valid game version", name)
	}
	if err != nil {
		if sumErr != nil {
			return jarInfo{}, sumErr
		}
		return jarInfo{}, unreadable(path, err)
	}
	return info, sumErr
}

func readEntry(r io.ReaderAt, size int64, name string) ([]byte, error) {
	const maxSize = 1 << 20
	z, err := zip.NewReader(r, size)
	if err != nil {
		return nil, err
	}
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
