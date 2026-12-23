// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// fakeJava creates a Java installation and returns its executable.
func fakeJava(t *testing.T, home, version string) string {
	t.Helper()
	bin := filepath.Join(home, "bin", "java")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	release := fmt.Sprintf("IMPLEMENTOR=\"x\"\nJAVA_RUNTIME_VERSION=\"9\"\nJAVA_VERSION=%q\n", version)
	if err := os.WriteFile(filepath.Join(home, "release"), []byte(release), 0o644); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestFindJava(t *testing.T) {
	root := t.TempDir()
	linux, mac := filepath.Join(root, "jvm"), filepath.Join(root, "mac")
	fakeJava(t, filepath.Join(linux, "a-30"), "30")
	fakeJava(t, filepath.Join(root, "only30", "a"), "30")
	java21 := fakeJava(t, filepath.Join(linux, "java-21-openjdk-amd64"), "21.0.5")
	java25 := fakeJava(t, filepath.Join(linux, "java-25-openjdk-amd64"), "25.0.5.1")
	java27 := fakeJava(t, filepath.Join(linux, "temurin-27"), "27-ea")
	java8 := fakeJava(t, filepath.Join(root, "home8"), "1.8.0_402")
	home26 := fakeJava(t, filepath.Join(root, "home26"), "26.0.1")
	path28 := fakeJava(t, filepath.Join(root, "path28"), "28")
	mac32 := fakeJava(t, filepath.Join(mac, "x.jdk", "Contents", "Home"), "32")
	// Leftovers that are not a usable Java.
	fakeJava(t, filepath.Join(linux, "no-release"), "25")
	os.Remove(filepath.Join(linux, "no-release", "release"))
	os.Remove(fakeJava(t, filepath.Join(linux, "aa-no-binary"), "25"))

	pathDir := filepath.Join(root, "usr-bin")
	os.MkdirAll(pathDir, 0o755)
	if err := os.Symlink(path28, filepath.Join(pathDir, "java")); err != nil {
		t.Fatal(err)
	}
	none := filepath.Join(root, "none")
	// What openjdk-25-jre-headless installs in Debian 13 and Ubuntu 24.04.
	debian := filepath.Join(root, "debian")
	debian25 := fakeJava(t, filepath.Join(debian, "java-25-openjdk-amd64"), "25.0.5.1")
	must(t, os.Symlink("java-25-openjdk-amd64", filepath.Join(debian, "java-1.25.0-openjdk-amd64")))
	must(t, os.WriteFile(filepath.Join(debian, ".java-1.25.0-openjdk-amd64.jinfo"), nil, 0o644))
	mac25 := filepath.Join(root, "mac25")
	macExact := fakeJava(t, filepath.Join(mac25, "y.jdk", "Contents", "Home"), "25.0.1")

	for _, tt := range []struct {
		name                   string
		home, jvm, path, macos string
		major                  int
		want                   string // empty means MissingJavaError
	}{
		{"exact major", "", linux, none, none, 25, java25},
		{"older one when asked", "", linux, none, none, 21, java21},
		{"lowest above", "", linux, none, none, 26, java27},
		{"none is new enough", "", linux, none, none, 31, ""},
		{"nothing installed", "", none, none, none, 25, ""},
		{"JAVA_HOME wins", filepath.Join(root, "home26"), linux, none, none, 25, home26},
		{"JAVA_HOME too old", filepath.Join(root, "home8"), linux, none, none, 25, java25},
		{"old version scheme", filepath.Join(root, "home8"), none, none, none, 8, java8},
		{"old scheme is not Java 1", filepath.Join(root, "home8"), none, none, none, 9, ""},
		{"Debian and Ubuntu", "", debian, none, none, 25, debian25},
		{"Debian and Ubuntu, too old", "", debian, none, none, 26, ""},
		{"exact in PATH beats a newer one", "", linux, pathDir, none, 28, path28},
		{"exact in macOS beats a newer one", "", none, pathDir, mac25, 25, macExact},
		{"lowest above, wherever it is", "", filepath.Join(root, "only30"), pathDir, mac, 26, path28},
		{"a tie goes to the linux folder", "", debian, none, mac25, 25, debian25},
		{"JAVA_HOME beats an exact one", filepath.Join(root, "home26"), debian, none, none, 25, home26},
		{"PATH through a symlink", "", none, pathDir, none, 25, path28},
		{"macOS folder last", "", linux, pathDir, mac, 31, mac32},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("JAVA_HOME", tt.home)
			t.Setenv("PATH", tt.path)
			got, err := findJava(tt.major, tt.jvm, tt.macos)
			if tt.want == "" {
				var missing *MissingJavaError
				if !errors.As(err, &missing) || missing.Major != tt.major {
					t.Fatalf("got %q, %v", got, err)
				}
				if text := i18n.New("es").M(missing.Message()); !strings.Contains(text, fmt.Sprint(tt.major)) || strings.Contains(text, "%!") {
					t.Errorf("message: %s", text)
				}
				return
			}
			// The PATH entry may be returned as found or resolved.
			if real, _ := filepath.EvalSymlinks(got); err != nil || real != resolved(t, tt.want) {
				t.Fatalf("got %q, %v, want %q", got, err, tt.want)
			}
		})
	}
}

func resolved(t *testing.T, path string) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestJavaCommand(t *testing.T) {
	home := t.TempDir()
	bin := fakeJava(t, home, "99")
	t.Setenv("JAVA_HOME", home)
	t.Setenv("JDK_JAVA_OPTIONS", "")
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	name, args, err := JavaCommand("/srv/minecraft", 99, "6G", "fabric-server-launch.jar")
	want := strings.Fields("-Xms6G -Xmx6G -XX:+UseG1GC -XX:MaxGCPauseMillis=200 -Duser.language=en -Duser.country=US -jar fabric-server-launch.jar nogui")
	if err != nil || name != bin || !slices.Equal(args, want) {
		t.Fatalf("got %q %q %v", name, args, err)
	}
	var missing *MissingJavaError
	if _, _, err := JavaCommand("/srv/minecraft", 1000, "6G", "fabric-server-launch.jar"); !errors.As(err, &missing) || missing.Major != 1000 {
		t.Fatalf("got %v", err)
	}
}

func TestJavaCommandLeavesTheOwnersLocale(t *testing.T) {
	for _, tt := range []struct {
		name, variable, value string
		want                  []string
	}{
		{"language", "JDK_JAVA_OPTIONS", "-Duser.language=es", []string{"-Duser.country=US"}},
		{"country", "JAVA_TOOL_OPTIONS", "-Xss1m -Duser.country=ES", []string{"-Duser.language=en"}},
		{"both", "JDK_JAVA_OPTIONS", "-Duser.country=ES -Duser.language=es", nil},
		{"a longer property", "JAVA_TOOL_OPTIONS", "-Duser.language.format=es -Duser.countryX=ES", []string{"-Duser.language=en", "-Duser.country=US"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			getenv := func(k string) string {
				if k == tt.variable {
					return tt.value
				}
				return ""
			}
			if got := localeFlags(getenv); !slices.Equal(got, tt.want) {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestJavaCommandRunsTheLoadersJar(t *testing.T) {
	home := t.TempDir()
	fakeJava(t, home, "25")
	t.Setenv("JAVA_HOME", home)
	_, args, err := JavaCommand(t.TempDir(), 25, "2G", "server.jar")
	if err != nil || !slices.Equal(args[len(args)-3:], []string{"-jar", "server.jar", "nogui"}) {
		t.Fatalf("got %q %v", args, err)
	}
}

func TestReleaseWithoutAVersion(t *testing.T) {
	home := t.TempDir()
	must(t, os.WriteFile(filepath.Join(home, "release"), []byte("IMPLEMENTOR=\"x\"\n"), 0o644))
	if v := releaseMajor(home); v != 0 {
		t.Errorf("version %d", v)
	}
}

// Only a Java that is known to be older than what the game needs is refused.
func TestCheckJava(t *testing.T) {
	h := newHarness(t, "normal") // needs 25
	for version, ok := range map[string]bool{"21.0.5": false, "24": false, "25": true, "26.0.1": true, "x": true} {
		if err := h.checkJava(fakeJava(t, t.TempDir(), version)); (err == nil) != ok {
			t.Errorf("%s: %v", version, err)
		}
	}
}
