package mcout

import (
	"fmt"
	"slices"
	"testing"
)

// The lines below are made from the sources, not recorded: Fabric Loader 0.20.1
// (Messages.properties, ResultAnalyzer.addErrorToList and getName, FabricLoaderImpl.invokeEntrypoints)
// and Paper at 28342c2 (Legacy- and ModernPluginLoadingStrategy, PaperPluginInstanceManager,
// UnknownDependencyException). The prefixes are those of Minecraft's log and Paper's console.
var (
	fabricIncompatibleLog = []string{
		"[12:00:01] [main/WARN]: Mod resolution failed",
		"[12:00:01] [main/ERROR]: Incompatible mods found!",
		"net.fabricmc.loader.impl.FormattedException: Some of your mods are incompatible with the game or each other!",
		"A potential solution has been determined, this may resolve your problem:",
		"\t - Install fabric-api, version 0.100 or later.",
		"More details:",
		"\t - Mod 'Foo Mod' (foo) 1.0.0 requires version 0.100 or later of fabric-api, which is missing!",
		"\t - Mod 'Bar' (bar) 2.1 requires any version of mod 'Fabric API' (fabric-api), but only the wrong version is present: 0.90.0!",
		"\t - Mod 'Old 'n' Slow' (old) 1.0 requires version 26.4 or later of 'Minecraft' (minecraft), but only the wrong version is present: 26.3!",
		"\t - Mod 'Shiny' (shiny) 3.0 requires version 25 or later of 'OpenJDK 64-Bit Server VM' (java), but only the wrong version is present: 21!",
		"\tat net.fabricmc.loader.impl.FormattedException.ofLocalized(FormattedException.java:51)",
	}
	fabricBreaksLog = []string{
		"[12:00:01] [main/ERROR]: Incompatible mods found!",
		"net.fabricmc.loader.impl.FormattedException: Some of your mods are incompatible with the game or each other!",
		" - Mod 'Sodium' (sodium) 0.6.0 is incompatible with any version of mod 'Optifabric' (optifabric), yet a conflicting version is present: 1.14!",
		"\t - The developer(s) of Mod 'Sodium' (sodium) have found that this combination doesn't work. You need to remove one of the mods or check for updates that resolve the issue.",
	}
	fabricCrashLog = []string{
		"[12:00:01] [main/ERROR]: Failed to start the minecraft server",
		"java.lang.RuntimeException: Could not execute entrypoint stage 'main' due to errors, provided by 'foo' at 'no.such.Class'!",
		"\tat net.fabricmc.loader.impl.FabricLoaderImpl.invokeEntrypoints(FabricLoaderImpl.java:418)",
	}
	paperLegacyLog = []string{
		"[12:00:01 INFO]: [bootstrap] Loading Paper 26.4.1",
		"[12:00:02 ERROR]: [LegacyPluginLoadingStrategy] Could not load 'plugins/Shop.jar' in folder 'plugins'",
		"org.bukkit.plugin.UnknownDependencyException: Unknown/missing dependency plugins: [Vault]. Please download and install these plugins to run 'Shop'.",
		"[12:00:02 ERROR]: [LegacyPluginLoadingStrategy] Could not load 'plugins/.paper-remapped/Maps.jar' in folder 'plugins/.paper-remapped'",
		"[12:00:03 ERROR]: Error occurred while enabling Chat Plus v2.0.1 (Is it up to date?)",
		"java.lang.NullPointerException: null",
		`[12:00:04 INFO]: Done (3.2s)! For help, type "help"`,
	}
	paperModernLog = []string{
		"[12:00:02 ERROR]: [io.papermc.paper.plugin.entrypoint.strategy.modern.ModernPluginLoadingStrategy] Could not load 'plugins/Shop.jar' in 'plugins'",
		"[12:00:02 ERROR]: [io.papermc.paper.plugin.entrypoint.strategy.modern.ModernPluginLoadingStrategy] Could not load plugin 'Maps.jar' in folder 'plugins'",
	}
)

func TestBlame(t *testing.T) {
	for _, tt := range []struct {
		name  string
		lines []string
		want  []Culprit
	}{
		{"Fabric incompatible", fabricIncompatibleLog, []Culprit{
			{ID: "foo", Reason: Needs, Other: "fabric-api (version 0.100 or later)"},
			{ID: "bar", Reason: Needs, Other: "Fabric API"},
			{ID: "old", Reason: Needs, Other: "Minecraft (version 26.4 or later)"},
			{ID: "shiny", Reason: Java, Other: "version 25 or later"},
		}},
		{"Fabric breaks", fabricBreaksLog, []Culprit{{ID: "sodium", Reason: Breaks, Other: "Optifabric"}}},
		{"Fabric crash", fabricCrashLog, []Culprit{{ID: "foo", Reason: Crashed}}},
		{"Paper legacy", paperLegacyLog, []Culprit{
			{Name: "Shop", Reason: Needs, Other: "Vault"},
			{Name: "Chat Plus", Reason: Crashed},
			{File: "Shop.jar", Reason: NotLoaded},
			{File: "Maps.jar", Reason: NotLoaded},
		}},
		{"Paper modern", paperModernLog, []Culprit{{File: "Shop.jar", Reason: NotLoaded}, {File: "Maps.jar", Reason: NotLoaded}}},
		{"a line twice", append(fabricCrashLog, fabricCrashLog...), []Culprit{{ID: "foo", Reason: Crashed}}},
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
	lines := append([]string{fabricCrashLog[1]}, make([]string, MaxLines+MaxKept)...)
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
	for _, l := range slices.Concat(fabricIncompatibleLog, fabricBreaksLog, fabricCrashLog, paperLegacyLog, paperModernLog) {
		if Blames(l) {
			known = append(known, l)
		}
	}
	if len(known) != 12 || !slices.Contains(known, paperModernLog[1]) || slices.Contains(known, fabricCrashLog[0]) {
		t.Errorf("known %q", known)
	}
}
