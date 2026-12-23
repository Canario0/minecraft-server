// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"crypto/sha512"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
)

// setupMod is a version of a project for Fabric and 26.3, known by its slug.
func setupMod(id, project, slug, title string, deps ...string) modrinthtest.Version {
	v := modVersion(id, project, title, "1.0", 0, "26.3")
	v.Slug = slug
	for _, d := range deps {
		v.Deps = append(v.Deps, mods.Dep{Project: d, Required: true})
	}
	return v
}

var (
	setupFabricAPI = setupMod("FaPi0001", "P7dR8mSH", "fabric-api", "Fabric API")
	setupLithium   = setupMod("LiTh0001", "gvQqBUqZ", "lithium", "Lithium", "P7dR8mSH")
	setupFerrite   = func() modrinthtest.Version {
		v := setupMod("FeRr0001", "uXXizFIs", "ferrite-core", "FerriteCore")
		v.Type = "beta"
		return v
	}()
)

func TestSetupModsOffer(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.modrinth(setupLithium, setupFerrite, setupFabricAPI)
	r := m.boot()
	got, err := r.SetupMods(t.Context(), "fabric", "26.3", false)
	must(t, err)
	if len(got.Offered) != 1 || got.Offered[0].Title != "Lithium" || !got.Offered[0].Ticked || got.Offered[0].Version.ID != "LiTh0001" ||
		!slices.Equal(got.Missing, []string{"FerriteCore"}) {
		t.Errorf("got %s", jsonText(got))
	}
	asked := len(s.Hits())
	got, err = r.SetupMods(t.Context(), "paper", "26.3", false)
	if err != nil || len(got.Offered) != 0 || len(got.Missing) != 0 || len(s.Hits()) != asked {
		t.Errorf("paper: %s, %v, %q", jsonText(got), err, s.Hits()[asked:])
	}
}

// setupWith is a setup of Fabric that installs picks.
func setupWith(picks ...string) api.SetupRequest {
	r := request()
	for _, p := range picks {
		r.Mods = append(r.Mods, api.ModPick{Project: p})
	}
	return r
}

func TestSetupInstallsModsBeforeStart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(setupLithium, setupFabricAPI, setupFerrite)
	r := m.boot()
	got, err := r.setup(setupWith("lithium"))
	must(t, err)
	if !strings.Contains(steps(got), "loader.step.install mod mod memory start") {
		t.Errorf("steps %s", steps(got))
	}
	want := []string{"FaPi0001.jar", "LiTh0001.jar"}
	if got := m.mods(); !slices.Equal(got, want) {
		t.Errorf("mods %q", got)
	}
	at, err := os.ReadFile(filepath.Join(m.p.ServerDir, "mods-at-start.txt"))
	must(t, err)
	if got := strings.Fields(string(at)); !slices.Equal(got, want) {
		t.Errorf("at the start %q", got)
	}
	if st := r.status(); st.Phase != "running" {
		t.Errorf("phase %s", st.Phase)
	}
}

func TestSetupModsOffline(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.modrinth(setupLithium, setupFabricAPI)
	s.Fail(http.StatusServiceUnavailable)
	r := m.boot()
	got, err := r.setup(setupWith("lithium"))
	must(t, err)
	i := slices.IndexFunc(got, func(p api.Progress) bool { return p.Warning.Key == "setup.mods_missing" })
	if i < 0 || !strings.Contains(strings.Join(got[i].Warning.Args, " "), "lithium") {
		t.Errorf("progress %+v", got)
	}
	jars, _ := os.ReadDir(filepath.Join(m.p.ServerDir, "mods"))
	if len(jars) != 0 {
		t.Errorf("mods %v", jars)
	}
	if st := r.status(); st.Phase != "running" || !st.Configured {
		t.Errorf("status %+v", st)
	}
}

// A setup whose first start fails with its mods leaves Minecraft stopped and names the
// culprit, as a change to mods does; nothing starts it by itself.
func TestSetupModsFailedStart(t *testing.T) {
	m := newMachine(t)
	t.Setenv("FAKE_MODE", "incompatible-mod")
	m.modrinth(setupMod("FoOo0001", "fOoPrj01", "foo", "Foo"))
	r := m.boot()
	_, err := r.setup(setupWith("foo"))
	wantKey(t, err, "setup.mods_first_start", "mods.stays_stopped")
	if args := api.First(err).Args; len(args) != 1 || !strings.Contains(args[0], "foo") {
		t.Errorf("culprit %q", args)
	}
	f := m.state().Get().ModsFailed
	if f == nil || !f.Down || len(f.Blamed) != 1 || f.Blamed[0].Name != "foo" {
		t.Fatalf("failure %s", jsonText(f))
	}
	for range 2 {
		st := r.status()
		if st.Phase == "running" || !hasWarning(st, "mods.blamed_failed") || len(st.Blamed) != 1 || st.Blamed[0].Name != "foo" {
			t.Errorf("status %s %+v %+v", st.Phase, st.Warnings, st.Blamed)
		}
		r.shutdown()
		r = m.boot()
		r.until("stopped")
	}
}

// A first start that fails with mods for something that the log does not blame on them also
// leaves Minecraft stopped, and says it was the first start, not a change.
func TestSetupModsFailedStartNoCulprit(t *testing.T) {
	m := newMachine(t)
	t.Setenv("FAKE_MODE", "port-in-use")
	m.modrinth(setupLithium, setupFabricAPI)
	r := m.boot()
	_, err := r.setup(setupWith("lithium"))
	wantKey(t, err, "setup.mods_first_start", "mods.stays_stopped")
	if f := m.state().Get().ModsFailed; f == nil || !f.Down || len(f.Blamed) != 0 {
		t.Fatalf("failure %s", jsonText(f))
	}
	for range 2 {
		st := r.status()
		if st.Phase == "running" || !hasWarning(st, "setup.mods_first_start") || hasWarning(st, "mods.down") {
			t.Errorf("status %s %+v", st.Phase, st.Warnings)
		}
		r.shutdown()
		r = m.boot()
		r.until("stopped")
	}
}

// A pick and a dependency without a version for the game are named, and the rest is installed.
func TestSetupModsNoVersion(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	oldAPI := setupFabricAPI
	oldAPI.Games = []string{"26.2"}
	m.modrinth(setupLithium, oldAPI, setupFerrite)
	r := m.boot()
	got, err := r.setup(setupWith("lithium", "ferrite-core"))
	must(t, err)
	i := slices.IndexFunc(got, func(p api.Progress) bool { return p.Warning.Key == "setup.mods_missing" })
	if i < 0 || got[i].Warning.Args[0] != "FerriteCore, Fabric API" {
		t.Errorf("progress %s", jsonText(got))
	}
	if got := m.mods(); !slices.Equal(got, []string{"LiTh0001.jar"}) {
		t.Errorf("mods %q", got)
	}
}

// A jar that cannot be read whole, or at all, is not installed, as in a change to mods, and
// the rest is.
func TestSetupModsPartial(t *testing.T) {
	t.Parallel()
	for name, jar := range map[string][]byte{"half": partialJar(), "unreadable": []byte("not a jar")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			bad := setupLithium
			bad.Jar = jar
			m.modrinth(bad, setupFabricAPI)
			r := m.boot()
			got, err := r.setup(setupWith("lithium"))
			must(t, err)
			i := slices.IndexFunc(got, func(p api.Progress) bool { return p.Warning.Key == "setup.mod_unreadable" })
			if i < 0 || !slices.Equal(got[i].Warning.Args, []string{"Lithium"}) {
				t.Errorf("progress %s", jsonText(got))
			}
			if got := m.mods(); !slices.Equal(got, []string{"FaPi0001.jar"}) {
				t.Errorf("mods %q", got)
			}
			if st := r.status(); st.Phase != "running" {
				t.Errorf("phase %s", st.Phase)
			}
		})
	}
}

// A half jar that cannot be removed is never started with: Minecraft stays stopped, and the
// reason names it.
func TestSetupModsPartialStays(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes from a folder it cannot write")
	}
	t.Parallel()
	m := newMachine(t)
	half := setupMod("HaLf0001", "HaLfProj", "half", "Half")
	half.Jar = partialJar()
	m.modrinth(half)
	dir := filepath.Join(m.p.ServerDir, "mods")
	var once sync.Once
	m.o.freeSpace = func(at string) (uint64, uint64, error) { // the room for the mods is asked once the server is there
		once.Do(func() {
			must(t, os.MkdirAll(dir, 0o755))
			must(t, os.WriteFile(filepath.Join(dir, "HaLf0001.jar"), half.Jar, 0o644)) // found in place
			must(t, os.Chmod(dir, 0o555))
		})
		return backup.FreeSpace(at)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	r := m.boot()
	_, err := r.setup(setupWith("half"))
	wantKey(t, err, "setup.mods_first_start", "mods.stays_stopped")
	if args := api.First(err).Args; len(args) != 1 || !strings.Contains(args[0], "Half") {
		t.Errorf("reason %q", args)
	}
	if f := m.state().Get().ModsFailed; f == nil || !f.Down {
		t.Errorf("failure %s", jsonText(f))
	}
	if _, err := os.Stat(filepath.Join(m.p.ServerDir, "mods-at-start.txt")); err == nil {
		t.Error("it started")
	}
	if st := r.status(); st.Phase == "running" {
		t.Errorf("phase %s", st.Phase)
	}
}

func TestSetupModsNoRoom(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.freeSpace = func(string) (uint64, uint64, error) { return 1 << 20, tightDisk, nil }
	m.modrinth(setupLithium, setupFabricAPI)
	r := m.boot()
	got, err := r.setup(setupWith("lithium"))
	must(t, err)
	if !strings.Contains(steps(got), "loader.step.install mods.no_space setup.mods_missing memory start") {
		t.Errorf("steps %s", steps(got))
	}
	if jars, _ := os.ReadDir(filepath.Join(m.p.ServerDir, "mods")); len(jars) != 0 {
		t.Errorf("mods %v", jars)
	}
}

// The route of the suggestions checks the loader and the game, and passes on the betas.
func TestSetupModsRoute(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.modrinth(setupLithium, setupFerrite, setupFabricAPI)
	r := m.boot()
	_, err := r.SetupMods(t.Context(), "quilt", "26.3", false)
	wantCode(t, err, http.StatusBadRequest, "setup.loader")
	for _, game := range []string{"", "../x", "26.3/x"} {
		_, err = r.SetupMods(t.Context(), "fabric", game, false)
		wantCode(t, err, http.StatusBadRequest, "api.bad_request")
	}
	if len(s.Hits()) != 0 {
		t.Errorf("asked %q", s.Hits())
	}
	got, err := r.SetupMods(t.Context(), "fabric", "26.3", true)
	must(t, err)
	if len(got.Offered) != 2 || got.Offered[1].Title != "FerriteCore" || got.Offered[1].Ticked || !got.Offered[1].Version.Beta || len(got.Missing) != 0 {
		t.Errorf("with betas %s", jsonText(got))
	}
}

// A jar that a setup begun again finds in place is kept; another one in its place is not replaced.
func TestSetupModsAgain(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.modrinth(setupLithium)
	r := m.boot()
	sum := sha512.Sum512(setupLithium.Jar)
	f := mods.File{
		URL: s.URL + "/files/LiTh0001/LiTh0001.jar", Name: "LiTh0001.jar", Primary: true,
		SHA512: hex.EncodeToString(sum[:]), Size: int64(len(setupLithium.Jar)),
	}
	dir := t.TempDir()
	path := filepath.Join(dir, f.Name)
	must(t, os.WriteFile(path, setupLithium.Jar, 0o644))
	asked := len(s.Hits())
	if err := r.d.placeMod(t.Context(), f, path); err != nil || len(s.Hits()) != asked {
		t.Errorf("the same jar: %v, %q", err, s.Hits()[asked:])
	}
	must(t, os.WriteFile(path, []byte("another"), 0o644))
	if err := r.d.placeMod(t.Context(), f, path); err == nil {
		t.Error("another jar is replaced")
	}
	if data, _ := os.ReadFile(path); string(data) != "another" {
		t.Errorf("it has %q", data)
	}
}

func TestSetupModsVanilla(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.modrinth(setupLithium)
	r := m.boot()
	vanilla := setupWith("lithium")
	vanilla.Loader = "vanilla"
	_, err := r.setup(vanilla)
	wantCode(t, err, http.StatusBadRequest, "mods.vanilla")
	many := setupWith()
	for range api.MaxSetupMods + 1 {
		many.Mods = append(many.Mods, api.ModPick{Project: "lithium"})
	}
	for _, bad := range []api.SetupRequest{many, setupWith("../x"), setupWith("")} {
		_, err = r.setup(bad)
		wantCode(t, err, http.StatusBadRequest, "api.bad_request")
	}
	if len(s.Hits()) != 0 {
		t.Errorf("asked %q", s.Hits())
	}
	if st := r.status(); st.Setup != api.SetupNew {
		t.Errorf("setup %q", st.Setup)
	}
}

// A version picked by its id is installed even if it is a beta and the game is stable;
// a pick without a version still keeps to the stable ones.
func TestSetupModsExactBeta(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(setupFerrite, setupLithium, setupFabricAPI)
	r := m.boot()
	req := setupWith("lithium")
	req.Mods = append(req.Mods, api.ModPick{Project: "ferrite-core", Version: "FeRr0001"})
	got, err := r.setup(req)
	must(t, err)
	if i := slices.IndexFunc(got, func(p api.Progress) bool { return p.Warning.Key == "setup.mods_missing" }); i >= 0 {
		t.Errorf("missing %q", got[i].Warning.Args)
	}
	if got := m.mods(); !slices.Equal(got, []string{"FaPi0001.jar", "FeRr0001.jar", "LiTh0001.jar"}) {
		t.Errorf("mods %q", got)
	}
}

// A pick without a version of a project that only has a beta is not installed.
func TestSetupModsNoBetaWithoutVersion(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(setupFerrite)
	r := m.boot()
	got, err := r.setup(setupWith("ferrite-core"))
	must(t, err)
	if i := slices.IndexFunc(got, func(p api.Progress) bool { return p.Warning.Key == "setup.mods_missing" }); i < 0 {
		t.Errorf("progress %+v", got)
	}
	if jars, _ := os.ReadDir(filepath.Join(m.p.ServerDir, "mods")); len(jars) != 0 {
		t.Errorf("mods %v", jars)
	}
}

// A pick that needs thousands of projects has at most mods.MaxDeps of them named, and says there are more.
func TestSetupModsBoundedLost(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.modrinth(setupMod("LiTh0001", "gvQqBUqZ", "lithium", "Lithium", manyDeps(3*mods.MaxDeps)...))
	r := m.boot()
	got, err := r.setup(setupWith("lithium"))
	must(t, err)
	if asked := projectsAsked(t, s); len(asked) > mods.MaxDeps {
		t.Errorf("%d names asked for", len(asked))
	}
	i := slices.IndexFunc(got, func(p api.Progress) bool { return p.Warning.Key == "setup.mods_missing" })
	if i < 0 || strings.Count(got[i].Warning.Args[0], ", ") != mods.MaxDeps || !strings.HasSuffix(got[i].Warning.Args[0], "…") {
		t.Errorf("progress %s", jsonText(got))
	}
}
