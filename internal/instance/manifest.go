// Package instance knows the files of a Minecraft server: its manifest, its
// settings and its world, and checks that their game versions agree.
package instance

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

// Manifest records what mcsctl installed. GameVersion is the pinned version.
type Manifest struct {
	Loader         string `json:"loader"`
	GameVersion    string `json:"game_version"`
	LoaderVersion  string `json:"loader_version"`
	JavaMajor      int    `json:"java_major"`
	LauncherSHA256 string `json:"launcher_sha256"`
	GameJarSHA1    string `json:"game_jar_sha1"`
	// Unstable is for a test version of the game, or a test build of the loader,
	// which was installed only because somebody asked for those.
	Unstable bool `json:"unstable,omitempty"`
	// Install names the setup that placed the server, so that what it still has to
	// write is never written to another one.
	Install string `json:"install,omitempty"`
}

var (
	versionRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]*$`)
	sha256Re  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sha1Re    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// A Paper build is a number that Paper's API counts up.
	buildRe = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)
)

// validVersion reports whether v is a plain version, safe in a file name.
func validVersion(v string) bool {
	return versionRe.MatchString(v) && !strings.Contains(v, "..")
}

func manifestPath(dir string) string { return filepath.Join(dir, "mcsctl.json") }

// ReadManifest reads and validates the manifest of the server in dir. The error
// wraps os.ErrNotExist when there is none.
func ReadManifest(dir string) (Manifest, error) {
	path := manifestPath(dir)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Manifest{}, &ProblemError{Msg: i18n.Message{Key: "instance.no_manifest", Args: []string{path}}, Err: err}
	}
	if err != nil {
		return Manifest{}, unreadable(path, err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, unreadable(path, err)
	}
	if err := m.validate(path); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// WriteManifest saves m in dir. It writes nothing if m is not valid.
func WriteManifest(dir string, m Manifest) error {
	path := manifestPath(dir)
	if err := m.validate(path); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, append(data, '\n'), 0o644)
}

func (m Manifest) validate(path string) error {
	// Fabric has a launcher of its own, which runs Mojang's jar; Paper has
	// paper.jar, which patches Mojang's jar, and its build; Vanilla is Mojang's
	// jar alone. Any other loader would run files this package does not know, so
	// it is refused.
	fabric, paper, vanilla := m.Loader == "fabric", m.Loader == "paper", m.Loader == "vanilla"
	for _, f := range []struct {
		name string
		ok   bool
	}{
		{"loader", fabric || paper || vanilla},
		{"game_version", validVersion(m.GameVersion)},
		{"loader_version", fabric && m.LoaderVersion != "" || paper && buildRe.MatchString(m.LoaderVersion) ||
			vanilla && m.LoaderVersion == ""},
		{"java_major", m.JavaMajor > 0},
		{"launcher_sha256", (fabric || paper) && sha256Re.MatchString(m.LauncherSHA256) || vanilla && m.LauncherSHA256 == ""},
		{"game_jar_sha1", sha1Re.MatchString(m.GameJarSHA1)},
	} {
		if !f.ok {
			return problem("instance.bad_manifest", path, f.name)
		}
	}
	return nil
}

// vanillaJar is Mojang's jar, which a Vanilla server runs directly, and paperJar
// is Paper's, which Java runs to start a Paper server.
const (
	vanillaJar = "server.jar"
	paperJar   = "paper.jar"
)

func launcherJar(dir string) string { return filepath.Join(dir, LaunchJar(Manifest{Loader: "fabric"})) }

// LaunchJar returns the jar that Java runs to start the server of m, relative to
// its folder. It is empty for a loader that this package does not know.
func LaunchJar(m Manifest) string {
	switch m.Loader {
	case "fabric":
		return "fabric-server-launch.jar"
	case "paper":
		return paperJar
	case "vanilla":
		return vanillaJar
	}
	return ""
}

// GameJar returns the path of Mojang's jar in the server in dir, the one that
// the loader of m runs. It is empty for a loader that this package does not know.
// The game version of m goes into it as is: m must come from ReadManifest, or its
// version from a trusted source.
func GameJar(dir string, m Manifest) string {
	switch m.Loader {
	case "fabric":
		return filepath.Join(dir, ".fabric", "server", m.GameVersion+"-server.jar")
	case "paper":
		// Where paper.jar looks for it before it downloads it.
		return filepath.Join(dir, "cache", "mojang_"+m.GameVersion+".jar")
	case "vanilla":
		return filepath.Join(dir, vanillaJar)
	}
	return ""
}

// ValidVersion reports whether v is a plain version, safe in a file name or a
// URL: the rule that manifests follow.
func ValidVersion(v string) bool { return validVersion(v) }
