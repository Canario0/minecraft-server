// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// MissingJavaError means that no installed Java is of version Major or newer.
type MissingJavaError struct{ Major int }

func (e *MissingJavaError) Error() string { return i18n.New("en").M(e.Message()) }

func (e *MissingJavaError) Message() i18n.Message {
	major := strconv.Itoa(e.Major)
	return msg("supervisor.java_missing", major, major)
}

// JavaCommand returns the command that runs the server in dir, which must be its
// working directory, on Java major or newer. memory is like 512M or 6G, and jar
// is the one that starts the server, relative to dir.
func JavaCommand(dir string, major int, memory, jar string) (name string, args []string, err error) {
	name, err = FindJava(major)
	if err != nil {
		return "", nil, err
	}
	args = []string{"-Xms" + memory, "-Xmx" + memory, "-XX:+UseG1GC", "-XX:MaxGCPauseMillis=200"}
	args = append(args, localeFlags(os.Getenv)...)
	return name, append(args, "-jar", jar, "nogui"), nil
}

// localeFlags makes Java write its log in English, so it reads the same
// everywhere, except for what the owner's own Java options already set.
func localeFlags(getenv func(string) string) []string {
	owner := strings.Fields(getenv("JDK_JAVA_OPTIONS") + " " + getenv("JAVA_TOOL_OPTIONS"))
	var flags []string
	for _, f := range []string{"-Duser.language=en", "-Duser.country=US"} {
		property, _, _ := strings.Cut(f, "=")
		if !slices.ContainsFunc(owner, func(o string) bool { return strings.HasPrefix(o, property+"=") }) {
			flags = append(flags, f)
		}
	}
	return flags
}

// FindJava returns the java executable to use for a game that needs version
// major. JAVA_HOME wins if it is new enough, because someone chose it. Otherwise
// it is the oldest that will do, so the exact version if it is installed, among
// /usr/lib/jvm, PATH and the macOS folder, in that order if there is a tie. The
// error is a *MissingJavaError.
func FindJava(major int) (string, error) {
	return findJava(major, "/usr/lib/jvm", "/Library/Java/JavaVirtualMachines")
}

func findJava(major int, linuxDir, macDir string) (string, error) {
	if h := os.Getenv("JAVA_HOME"); filepath.IsAbs(h) {
		if bin, v := javaIn(h); v >= major {
			return bin, nil
		}
	}
	homes, _ := filepath.Glob(filepath.Join(linuxDir, "*"))
	if bin, err := exec.LookPath("java"); err == nil {
		homes = append(homes, homeOf(bin))
	}
	mac, _ := filepath.Glob(filepath.Join(macDir, "*", "Contents", "Home"))
	best, bestMajor := "", 0
	for _, h := range append(homes, mac...) {
		if bin, v := javaIn(h); v >= major && (best == "" || v < bestMajor) {
			best, bestMajor = bin, v
		}
	}
	if best == "" {
		return "", &MissingJavaError{Major: major}
	}
	return best, nil
}

// javaIn returns the executable of the Java installed in home and its version,
// 0 if there is none.
func javaIn(home string) (bin string, major int) {
	bin, err := exec.LookPath(filepath.Join(home, "bin", "java"))
	if err != nil {
		return "", 0
	}
	return bin, releaseMajor(home)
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
