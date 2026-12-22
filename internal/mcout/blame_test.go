// SPDX-License-Identifier: GPL-3.0-only

package mcout

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The logs in testdata are what Java wrote to its output, a pipe, as the service starts it, in
// the end to end test: Fabric Loader 0.20.1 and Paper 26.3-277, by default and with
// -Dpaper.useLegacyPluginLoading=true. Their INFO lines, and Paper's stack frames, are left out.
func recorded(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func TestBlame(t *testing.T) {
	paper := []Culprit{
		{Name: "E2ENeeds", Reason: Needs, Other: "E2EAbsent"},
		{Name: "E2EFails", Reason: Crashed},
	}
	modern := append(slices.Clone(paper), Culprit{File: "E2ENeeds.jar", Reason: NotLoaded},
		Culprit{File: "E2ENoClass.jar", Reason: NotLoaded}, Culprit{File: "E2EModern.jar", Reason: NotLoaded})
	legacy := append(slices.Clone(paper), Culprit{File: "E2ENoClass.jar", Reason: NotLoaded},
		Culprit{File: "E2ENeeds.jar", Reason: NotLoaded}, Culprit{File: "E2EModern.jar", Reason: NotLoaded})
	crash := recorded(t, "fabric-crash.txt")
	for _, tt := range []struct {
		name  string
		lines []string
		want  []Culprit
	}{
		{"Fabric resolution", recorded(t, "fabric-resolution.txt"), []Culprit{
			{ID: "e2ebreaks", Reason: Breaks, Other: "E2E Lib"},
			{ID: "e2eloader", Reason: Version, Other: "Fabric Loader", Versions: "version 99 or later"},
			{ID: "e2emissing", Reason: Needs, Other: "e2eabsent", Versions: "version 1.0.0 or later"},
			{ID: "e2ewrong", Reason: Version, Other: "E2E Lib", Versions: "version 2.0.0 or later"},
			{ID: "e2ejava", Reason: Java, Other: "version 99 or later"},
		}},
		{"Fabric crash", crash, []Culprit{{ID: "e2ecrash", Reason: Crashed}}},
		{"Paper", recorded(t, "paper-modern.txt"), modern},
		{"Paper legacy", recorded(t, "paper-legacy.txt"), legacy},
		{"any version, made as those recorded", []string{"\t - Mod 'Bar' (bar) 2.1 requires any version of mod 'Fabric API' (fabric-api), but only the wrong version is present: 0.90.0!"},
			[]Culprit{{ID: "bar", Reason: Needs, Other: "Fabric API"}}},
		{"a line twice", append(crash, crash...), []Culprit{{ID: "e2ecrash", Reason: Crashed}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Blame(tt.lines); !slices.Equal(got, tt.want) {
				t.Errorf("got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

// What no rule knows says nothing: other phrases, the same ones where they do not go, and
// lines cut short.
func TestBlameNothing(t *testing.T) {
	for _, line := range []string{
		"",
		"[12:00:01] [main/INFO]: Loading Minecraft 26.3 with Fabric Loader 0.20.1",
		"\t - Install fabric-api, version 0.100 or later.",
		"\t - Mod 'Foo Mod' (foo) 1.0.0 recommends any version of bar, which is missing!",
		"\t - Mod 'Foo Mod' (foo) 1.0.0 conflicts with any version of mod 'Bar' (bar), which is present with the following version: 1!",
		"\t - Mod 'Foo Mod' (foo) 1.0.0 requires any version of mod 'Bar' (bar), which can't be loaded due to other constraints!",
		"\t - Mod 'Foo Mod' (foo) 1.0.0 requires version 0.100 or later of fabric-api, which is mis",
		"\t - Mod 'Foo Mod' (Foo) 1.0.0 requires any version of bar, which is missing!",
		"\t - Mod 'Foo Mod' (foo) 1.0.0 requiere cualquier versión de bar, ¡que falta!",
		"[12:00:01] [main/ERROR]: \t - Mod 'Foo Mod' (foo) 1.0.0 requires any version of bar, which is missing!",
		"[12:00:02 WARN]: Could not load 'plugins/Shop.jar' in folder 'plugins'",
		"[12:00:02 ERROR]: <Bob> Could not load 'plugins/Shop.jar' in folder 'plugins'",
		"Could not load 'plugins/Shop.jar' in folder 'plugins'",
		"[12:00:02 ERROR]: Could not load 'plugins/Shop.jar': Restricted Name",
		"[12:00:02 ERROR]: Could not load 'plugins/Shop.jar' in folder 'plugins'",
		"[12:00:02 ERROR]: [Shop] Could not load 'plugins/Maps.jar' in folder 'plugins'",
		"[12:00:02 ERROR]: [Shop] Error occurred while enabling Maps v1 (Is it up to date?)",
		"[12:00:03 ERROR]: Error occurred (in the plugin loader) while enabling Chat v2 (Is it up to date?)",
		"[12:00:01] [Server thread/INFO]: <Bob> Could not execute entrypoint stage 'main' due to errors, provided by 'foo' at 'x'!",
	} {
		if got := Blame([]string{line}); got != nil {
			t.Errorf("%q: %+v", line, got)
		}
	}
}

// Only the last MaxLines and MaxKept lines are read, and at most maxCulprits come out.
func TestBlameBounded(t *testing.T) {
	crash := recorded(t, "fabric-crash.txt")
	i := slices.IndexFunc(crash, func(l string) bool {
		return strings.HasPrefix(l, "java.lang.RuntimeException: Could not execute entrypoint")
	})
	lines := append([]string{crash[i]}, make([]string, MaxLines+MaxKept)...)
	if got := Blame(lines); got != nil {
		t.Errorf("an old line: %+v", got)
	}
	lines = nil
	for i := range maxCulprits + 5 {
		lines = append(lines, fmt.Sprintf("java.lang.RuntimeException: Could not execute entrypoint stage 'main' due to errors, provided by 'mod%d' at 'x'!", i))
	}
	if got := Blame(lines); len(got) != maxCulprits || got[0].ID != "mod5" {
		t.Errorf("got %+v", got)
	}
}

// Blames tells the lines that a rule knows, to keep them from a long start.
func TestBlames(t *testing.T) {
	var known []string
	for _, name := range []string{"fabric-resolution.txt", "fabric-crash.txt", "paper-modern.txt", "paper-legacy.txt"} {
		for _, l := range recorded(t, name) {
			if Blames(l) {
				known = append(known, l)
			}
		}
	}
	if len(known) != 16 || !slices.Contains(known, "[02:47:05 ERROR]: [LegacyPluginLoadingStrategy] Could not load 'plugins/E2EModern.jar' in folder 'plugins'") ||
		slices.Contains(known, "[02:44:07] [main/ERROR]: Failed to start the minecraft server") {
		t.Errorf("known %q", known)
	}
}
