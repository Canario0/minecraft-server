// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/state"
)

// lithiumCard is Lithium with three releases and a beta over them; file is its installed jar,
// and has the second release in it if it is not empty.
func lithiumCard(file string) api.ModCard {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	card := api.ModCard{
		ModHit: api.ModHit{Project: "gvQqBUqZ", Slug: "lithium", Title: "Lithium", Author: "jellysquid3", Downloads: 1_234_567, Description: "A server mod\x1b[2J"},
		File:   file,
		Versions: []api.ModVersion{
			{ID: "v4", Number: "0.7.0-beta", Beta: true, Published: at.Add(3 * time.Hour)},
			{ID: "v3", Number: "0.6.5", Published: at.Add(2 * time.Hour)},
			{ID: "v2", Number: "0.6.0", Published: at.Add(time.Hour)},
			{ID: "v1", Number: "0.5.0", Published: at},
		},
	}
	if file != "" {
		card.Versions[2].Installed = true
	}
	return card
}

// finding is a service with the mods of modding, and the cards of Lithium, a jar of your own
// and a name that is nothing.
func finding(file string) *fakeBackend {
	b := modding()
	b.modsPlan = planned
	b.cards = func(q api.ModQuery) api.ModCard {
		switch q.Name {
		case "lithium", "lithium.jar":
			return lithiumCard(file)
		case "own.jar":
			return api.ModCard{ModHit: api.ModHit{Title: "Own"}, File: "own.jar", Own: true, Declared: ">=1.21"}
		}
		return api.ModCard{Similar: []api.ModHit{{Project: "p1", Slug: "lithium", Title: "Lithium"}, {Project: "p2", Slug: "lithium-extra", Title: "Lithium Extra"}}}
	}
	return b
}

func changed(t *testing.T, b *fakeBackend) []state.ModChange {
	t.Helper()
	if len(b.planned) != 1 {
		t.Fatalf("plans asked: %+v", b.planned)
	}
	return b.planned[0]
}

func TestModsSearchPrints(t *testing.T) {
	b := modding()
	b.finds = func(q api.ModQuery) api.ModResults {
		r := api.ModResults{Total: 45, Offset: q.Offset}
		for i := range 20 {
			r.Hits = append(r.Hits, api.ModHit{Project: fmt.Sprint("p", i), Slug: fmt.Sprint("mod-", i), Title: fmt.Sprint("Mod ", i), Author: "someone", Downloads: 1_200_000, Description: "does\x1b[2J things"})
		}
		return r
	}
	serve(t, place(t), b)
	code, out, errOut := call("mods", "search", "fast", "mods")
	if code != 0 || b.asked[0].Text != "fast mods" || b.asked[0].Offset != 0 {
		t.Fatalf("%d %q %+v", code, errOut, b.asked)
	}
	if strings.Count(out, "mod-") != 20 || !strings.Contains(out, "mod-3 ") || !strings.Contains(out, "1.2M") || !strings.Contains(out, "\n    does things\n") ||
		!strings.Contains(out, "25 more: mcsctl mods search fast mods --page 2") || strings.Contains(out, "\x1b") {
		t.Errorf("%q", out)
	}
	code, out, _ = call("mods", "search", "fast", "--page", "3")
	if code != 0 || b.asked[1].Offset != 40 || strings.Contains(out, "more") {
		t.Errorf("page 3: %d %+v %q", code, b.asked[1], out)
	}
	code, out, _ = call("mods", "search", "fast", "--json")
	if code != 0 || !strings.Contains(out, `"total": 45`) || strings.Contains(out, "more:") {
		t.Errorf("json: %d %q", code, out)
	}
}

func TestModsSearchBounds(t *testing.T) {
	b := modding()
	serve(t, place(t), b)
	for _, args := range [][]string{{"mods", "search"}, {"mods", "search", "x", "--page", "0"}, {"mods", "search", "x", "--page", "52"}} {
		if code, _, errOut := call(args...); code != 1 || len(b.asked) != 0 || errOut == "" {
			t.Errorf("%v: %d %q %+v", args, code, errOut, b.asked)
		}
	}
	if code, out, _ := call("mods", "search", "nothing"); code != 0 || !strings.Contains(out, "Nothing found for nothing") {
		t.Errorf("empty: %d %q", code, out)
	}
	if code, _, _ := call("mods", "search", "x", "--page", "51"); code != 0 || b.asked[len(b.asked)-1].Offset != 1000 {
		t.Errorf("last page: %d %+v", code, b.asked)
	}
}

func TestModsShowInstalled(t *testing.T) {
	b := finding("lithium.jar")
	serve(t, place(t), b)
	code, out, errOut := call("mods", "show", "lithium")
	if code != 0 || b.asked[0].Name != "lithium" {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	for _, want := range []string{"Lithium (lithium)", "jellysquid3", "1.2M", "A server mod", "lithium.jar", "0.6.5", "0.6.0  (installed)"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
	if strings.Contains(out, "0.7.0-beta") || strings.Contains(out, "\x1b") || len(b.planned) != 0 {
		t.Errorf("%q", out)
	}
	_, out, _ = call("mods", "show", "lithium", "--json")
	if !strings.Contains(out, `"file": "lithium.jar"`) {
		t.Errorf("json: %q", out)
	}
}

func TestModsShowBetaOnlyWithUnstable(t *testing.T) {
	serve(t, place(t), finding(""))
	_, out, _ := call("mods", "show", "lithium")
	if strings.Contains(out, "0.7.0-beta") {
		t.Errorf("without: %q", out)
	}
	_, out, _ = call("mods", "show", "lithium", "--unstable")
	if !strings.Contains(out, "0.7.0-beta  (beta)") {
		t.Errorf("with: %q", out)
	}
}

func TestModsShowNotFoundSimilar(t *testing.T) {
	b := finding("")
	serve(t, place(t), b)
	code, out, errOut := call("mods", "show", "litium")
	if code != 1 || !strings.Contains(out, "lithium-extra") || !strings.Contains(errOut, "litium") || len(b.planned) != 0 {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	// A jar that is installed whose project is gone says the same, and its file.
	b.cards = func(api.ModQuery) api.ModCard { return api.ModCard{File: "lithium.jar"} }
	code, out, errOut = call("mods", "show", "lithium")
	if code != 1 || !strings.Contains(out, "lithium.jar") || !strings.Contains(errOut, "lithium") {
		t.Errorf("installed: %d %q %q", code, out, errOut)
	}
}

func TestModsShowOwn(t *testing.T) {
	b := finding("")
	serve(t, place(t), b)
	if _, out, _ := call("mods", "show", "own.jar"); !strings.Contains(out, "own") || !strings.Contains(out, "Own is not on Modrinth; it says that it is for: >=1.21") {
		t.Errorf("fabric: %q", out)
	}
	b.modList.Loader = "paper"
	b.cards = func(api.ModQuery) api.ModCard {
		return api.ModCard{ModHit: api.ModHit{Title: "Own"}, File: "own.jar", Own: true, Declared: "1.21"}
	}
	if _, out, _ := call("mods", "show", "own.jar"); !strings.Contains(out, "Own is not on Modrinth; it says that it is for 1.21 or later") {
		t.Errorf("paper: %q", out)
	}
}

func TestModsAddResolvesNewestStable(t *testing.T) {
	b := finding("")
	serve(t, place(t), b)
	if code, out, errOut := call("mods", "add", "lithium", "--yes"); code != 0 {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if got := changed(t, b); !slices.Equal(got, []state.ModChange{{Action: "add", Project: "gvQqBUqZ", Version: "v3"}}) {
		t.Errorf("%+v", got)
	}
	b.planned = nil
	call("mods", "add", "lithium", "--unstable", "--yes")
	if got := changed(t, b); got[0].Version != "v4" {
		t.Errorf("unstable: %+v", got)
	}
	if len(b.modsApplying) != 2 || !*b.modsApplying[0].Backup {
		t.Errorf("%+v", b.modsApplying)
	}
}

func TestModsAddVersionByNumberOrID(t *testing.T) {
	b := finding("")
	serve(t, place(t), b)
	call("mods", "add", "lithium", "--version", "0.5.0", "--yes")
	call("mods", "add", "lithium", "--version", "v2", "--yes")
	if len(b.planned) != 2 || b.planned[0][0].Version != "v1" || b.planned[1][0].Version != "v2" {
		t.Errorf("%+v", b.planned)
	}
	b.planned = nil
	if code, _, errOut := call("mods", "add", "lithium", "--version", "9.9", "--yes"); code != 1 || len(b.planned) != 0 || !strings.Contains(errOut, "has no version 9.9") {
		t.Errorf("%d %q", code, errOut)
	}
}

func TestModsAddBetaNeedsUnstable(t *testing.T) {
	b := finding("")
	serve(t, place(t), b)
	code, _, errOut := call("mods", "add", "lithium", "--version", "v4", "--yes")
	if code != 1 || len(b.planned) != 0 || !strings.Contains(errOut, "Lithium v4 is a beta: add --unstable") {
		t.Errorf("%d %q", code, errOut)
	}
	if code, _, _ = call("mods", "add", "lithium", "--version", "v4", "--unstable", "--yes"); code != 0 || changed(t, b)[0].Version != "v4" {
		t.Errorf("%d %+v", code, b.planned)
	}
}

func TestModsAddOnlyBetas(t *testing.T) {
	b := finding("")
	b.cards = func(api.ModQuery) api.ModCard {
		card := lithiumCard("")
		card.Versions = card.Versions[:1]
		return card
	}
	serve(t, place(t), b)
	if code, _, errOut := call("mods", "add", "lithium", "--yes"); code != 1 || len(b.planned) != 0 || !strings.Contains(errOut, "Lithium has only betas for this game: add --unstable") {
		t.Errorf("%d %q", code, errOut)
	}
}

func TestModsAddInstalled(t *testing.T) {
	b := finding("lithium.jar")
	serve(t, place(t), b)
	code, out, _ := call("mods", "add", "lithium", "--version", "v2", "--yes")
	if code != 0 || len(b.planned) != 0 || !strings.Contains(out, "Lithium is already there") {
		t.Errorf("%d %q %+v", code, out, b.planned)
	}
	// Another version is a change of version, which the service plans.
	if code, _, _ = call("mods", "add", "lithium", "--version", "v3", "--yes"); code != 0 || changed(t, b)[0].Version != "v3" {
		t.Errorf("%d %+v", code, b.planned)
	}
	// Disabled, it says how to enable it.
	b.planned = nil
	b.modList.Installed[0].Disabled = true
	code, out, _ = call("mods", "add", "lithium", "--version", "v2", "--yes")
	if code != 0 || len(b.planned) != 0 || !strings.Contains(out, "already there, disabled: enable it with mcsctl mods enable lithium.jar") {
		t.Errorf("disabled: %d %q", code, out)
	}
}

func TestModsAddStaleAlreadyOffSaysHowToEnable(t *testing.T) {
	b := finding("lithium.jar")
	b.modsPlan = func() api.ModsPlan {
		p := planned()
		p.Stale = []api.StaleChange{{ModChange: state.ModChange{Action: "add", Project: "gvQqBUqZ", Version: "v3", Name: "Lithium"}, Why: "already_off"}}
		return p
	}
	serve(t, place(t), b)
	_, out, _ := call("mods", "add", "lithium", "--version", "v3")
	if !strings.Contains(out, "enable it with mcsctl mods enable lithium.jar") {
		t.Errorf("%q", out)
	}
}

func TestModsAddNotFound(t *testing.T) {
	b := finding("")
	serve(t, place(t), b)
	code, out, errOut := call("mods", "add", "litium", "lithium", "--yes")
	if code != 1 || len(b.planned) != 0 || !strings.Contains(out, "lithium-extra") || !strings.Contains(errOut, "litium") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	if code, _, errOut = call("mods", "add", "own.jar", "--yes"); code != 1 || len(b.planned) != 0 {
		t.Errorf("own: %d %q", code, errOut)
	}
}

func TestModsAddFileAndNames(t *testing.T) {
	b := finding("")
	dir := t.TempDir()
	jar := filepath.Join(dir, "x.jar")
	must(t, os.WriteFile(jar, []byte("jar"), 0o600))
	b.uploads = map[string]api.ModUpload{"x.jar": {File: "x-1.jar", SHA512: "abc", Name: "X", OtherGame: ">=1.20 <1.21", Replaces: "x-0.jar", Offline: true}}
	serve(t, place(t), b)
	code, out, errOut := call("mods", "add", jar, "lithium", "--yes")
	if code != 0 || !slices.Equal(b.uploaded, []string{"x.jar"}) {
		t.Fatalf("%d %q %q %v", code, out, errOut, b.uploaded)
	}
	want := []state.ModChange{{Action: "add", File: "x-1.jar", SHA512: "abc"}, {Action: "add", Project: "gvQqBUqZ", Version: "v3"}}
	if got := changed(t, b); !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
	plan := strings.Index(out, "What it does")
	for _, say := range []string{"says it is for >=1.20 <1.21", "Modrinth could not be asked"} {
		if i := strings.Index(out, say); i < 0 || i > plan {
			t.Errorf("%q not said before the plan: %q", say, out)
		}
	}
	if strings.Contains(out, "replaces x-0.jar") { // the plan says it
		t.Errorf("said twice: %q", out)
	}
	if len(b.modsApplying) != 1 {
		t.Errorf("one restart: %+v", b.modsApplying)
	}
}

func TestModsAddJarModrinthKnows(t *testing.T) {
	b := finding("")
	jar := filepath.Join(t.TempDir(), "known.jar")
	must(t, os.WriteFile(jar, []byte("jar"), 0o600))
	b.uploads = map[string]api.ModUpload{"known.jar": {File: "known.jar", SHA512: "abc", Project: "gvQqBUqZ", Version: "v2"}}
	serve(t, place(t), b)
	if code, _, errOut := call("mods", "add", jar, "--yes"); code != 0 || !slices.Equal(changed(t, b), []state.ModChange{{Action: "add", Project: "gvQqBUqZ", Version: "v2"}}) {
		t.Errorf("%d %q %+v", code, errOut, b.planned)
	}
}

// The command that status gives for a jar of root, run where the jar was moved to, sends it.
func TestModsAddJarInThisFolder(t *testing.T) {
	b := finding("")
	t.Chdir(t.TempDir())
	must(t, os.WriteFile("FILE.jar", []byte("jar"), 0o600))
	b.uploads = map[string]api.ModUpload{"FILE.jar": {File: "FILE.jar", SHA512: "abc"}}
	serve(t, place(t), b)
	if code, _, errOut := call("mods", "add", "./FILE.jar", "--yes"); code != 0 || !slices.Equal(changed(t, b), []state.ModChange{{Action: "add", File: "FILE.jar", SHA512: "abc"}}) {
		t.Errorf("%d %q %+v", code, errOut, b.planned)
	}
}

func TestModsAddJarThatIsNotThere(t *testing.T) {
	b := finding("")
	serve(t, place(t), b)
	// Not a file: it is a name, which is asked about.
	call("mods", "add", filepath.Join(t.TempDir(), "gone.jar"), "--yes")
	if len(b.uploaded) != 0 || len(b.asked) != 1 {
		t.Errorf("%v %+v", b.uploaded, b.asked)
	}
}

func TestModsAddVersionWithTwoNames(t *testing.T) {
	b := finding("")
	serve(t, place(t), b)
	code, _, errOut := call("mods", "add", "lithium", "sodium", "--version", "v2", "--yes")
	if code != 1 || len(b.calls) > 1 || len(b.asked) != 0 || !strings.Contains(errOut, "--version") {
		t.Errorf("%d %q %v %+v", code, errOut, b.calls, b.asked)
	}
}

func TestModsUpdateVersion(t *testing.T) {
	b := finding("lithium.jar")
	serve(t, place(t), b)
	if code, out, errOut := call("mods", "update", "lithium", "--version", "0.6.5", "--yes"); code != 0 {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	want := []state.ModChange{{Action: "update", File: "lithium.jar", SHA512: "l1", Project: "gvQqBUqZ", Version: "v3"}}
	if got := changed(t, b); !slices.Equal(got, want) || b.asked[0].Name != "lithium.jar" {
		t.Errorf("%+v %+v", got, b.asked)
	}
	b.planned = nil
	if code, _, errOut := call("mods", "update", "lithium", "--version", "v4", "--yes"); code != 1 || len(b.planned) != 0 || !strings.Contains(errOut, "is a beta: add --unstable") {
		t.Errorf("beta: %d %q", code, errOut)
	}
	if code, _, errOut := call("mods", "update", "lithium", "easyauth", "--version", "v3", "--yes"); code != 1 || !strings.Contains(errOut, "--version") {
		t.Errorf("two: %d %q", code, errOut)
	}
	if code, _, errOut := call("mods", "update", "own", "--version", "v3", "--yes"); code != 1 || len(b.planned) != 0 {
		t.Errorf("own: %d %q", code, errOut)
	}
}

func TestModsUpdateWithoutVersionAsBefore(t *testing.T) {
	b := finding("lithium.jar")
	serve(t, place(t), b)
	call("mods", "update", "lithium", "--yes")
	if got := changed(t, b); !slices.Equal(got, []state.ModChange{{Action: "update", File: "lithium.jar", SHA512: "l1"}}) || len(b.asked) != 0 {
		t.Errorf("%+v %+v", got, b.asked)
	}
}

func TestModsVersionsGone(t *testing.T) {
	b := finding("")
	serve(t, place(t), b)
	code, _, errOut := call("mods", "versions", "lithium")
	if code != 1 || !strings.Contains(errOut, "versions is not a command") || len(b.calls) > 1 {
		t.Errorf("%d %q %v", code, errOut, b.calls)
	}
}

func TestModsAddInstalledWithoutVersionChangesNothing(t *testing.T) {
	b := finding("lithium.jar")
	b.cards = func(api.ModQuery) api.ModCard {
		c := lithiumCard("lithium.jar")
		c.Versions[2].Installed, c.Versions[0].Installed = false, true // the beta is installed
		return c
	}
	serve(t, place(t), b)
	code, out, _ := call("mods", "add", "lithium", "--yes")
	if code != 0 || len(b.planned) != 0 || len(b.modsApplying) != 0 || !strings.Contains(out, "Lithium is already there") {
		t.Errorf("%d %q %+v", code, out, b.planned)
	}
}

func TestModsAddChecksEverythingBeforeUploading(t *testing.T) {
	b := finding("")
	dir := t.TempDir()
	var jars []string
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		jar := filepath.Join(dir, n+".jar")
		must(t, os.WriteFile(jar, []byte("jar"), 0o600))
		jars = append(jars, jar)
	}
	serve(t, place(t), b)
	if code, _, errOut := call(append([]string{"mods", "add", "--yes"}, jars...)...); code != 1 || len(b.uploaded) != 0 || !strings.Contains(errOut, "at most 4 jars") {
		t.Errorf("five: %d %q %v", code, errOut, b.uploaded)
	}
	if code, _, _ := call("mods", "add", jars[0], "litium", "--yes"); code != 1 || len(b.uploaded) != 0 || len(b.planned) != 0 {
		t.Errorf("typo: %d %v", code, b.uploaded)
	}
}

func TestModsShowJSONNotFound(t *testing.T) {
	serve(t, place(t), finding(""))
	if code, _, errOut := call("mods", "show", "litium", "--json"); code != 1 || errOut == "" {
		t.Errorf("%d %q", code, errOut)
	}
}

func TestModsShowWithoutAuthor(t *testing.T) {
	b := finding("")
	b.cards = func(api.ModQuery) api.ModCard {
		c := lithiumCard("")
		c.Author = ""
		return c
	}
	serve(t, place(t), b)
	if _, out, _ := call("mods", "show", "lithium"); strings.Contains(out, "by ,") || !strings.Contains(out, "  1.2M downloads") {
		t.Errorf("%q", out)
	}
}

func TestModsJarSuffixIsExact(t *testing.T) {
	jar := filepath.Join(t.TempDir(), "Mod.JAR")
	must(t, os.WriteFile(jar, []byte("jar"), 0o600))
	if isJar(jar) {
		t.Error("the client only sends .jar")
	}
}
