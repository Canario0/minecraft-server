package supervisor

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// MissingJavaError means that no installed Java is of version Major or newer.
type MissingJavaError struct{ Major int }

func (e *MissingJavaError) Error() string { return i18n.New("en").M(e.Message()) }

func (e *MissingJavaError) Message() i18n.Message {
	major := strconv.Itoa(e.Major)
	return msg("supervisor.java_missing", major, major)
}

// JavaCommand returns the command that runs the Fabric server in dir, which must
// be its working directory, on Java major or newer. memory is like 512M or 6G.
func JavaCommand(dir string, major int, memory string) (name string, args []string, err error) {
	name, err = FindJava(major)
	if err != nil {
		return "", nil, err
	}
	return name, []string{
		"-Xms" + memory, "-Xmx" + memory, "-XX:+UseG1GC", "-XX:MaxGCPauseMillis=200",
		"-jar", "fabric-server-launch.jar", "nogui",
	}, nil
}

// FindJava returns the java executable to use for a game that needs version
// major. The first place with one that is new enough wins: JAVA_HOME,
// /usr/lib/jvm, PATH and the macOS folder. There it takes the oldest that will
// do, so the exact version if it is installed. The error is a *MissingJavaError.
func FindJava(major int) (string, error) {
	return findJava(major, "/usr/lib/jvm", "/Library/Java/JavaVirtualMachines")
}

func findJava(major int, linuxDir, macDir string) (string, error) {
	var home, path []string
	if h := os.Getenv("JAVA_HOME"); filepath.IsAbs(h) {
		home = []string{h}
	}
	if bin, err := exec.LookPath("java"); err == nil {
		path = []string{homeOf(bin)}
	}
	linux, _ := filepath.Glob(filepath.Join(linuxDir, "*"))
	mac, _ := filepath.Glob(filepath.Join(macDir, "*", "Contents", "Home"))
	for _, homes := range [][]string{home, linux, path, mac} {
		best, bestMajor := "", 0
		for _, h := range homes {
			bin, err := exec.LookPath(filepath.Join(h, "bin", "java"))
			if err != nil {
				continue
			}
			if v := releaseMajor(h); v >= major && (best == "" || v < bestMajor) {
				best, bestMajor = bin, v
			}
		}
		if best != "" {
			return best, nil
		}
	}
	return "", &MissingJavaError{Major: major}
}

// homeOf returns the installation folder of a java executable, which is usually
// reached through links.
func homeOf(bin string) string {
	if real, err := filepath.EvalSymlinks(bin); err == nil {
		bin = real
	}
	return filepath.Dir(filepath.Dir(bin))
}

var javaVersion = regexp.MustCompile(`(?m)^JAVA_VERSION="?(?:1\.)?(\d+)`) // Java 8 says 1.8

// releaseMajor returns the version of the Java installed in home, 0 if it is not
// known.
func releaseMajor(home string) int {
	data, err := os.ReadFile(filepath.Join(home, "release"))
	if err != nil {
		return 0
	}
	m := javaVersion.FindSubmatch(data)
	if m == nil {
		return 0
	}
	v, _ := strconv.Atoi(string(m[1]))
	return v
}
