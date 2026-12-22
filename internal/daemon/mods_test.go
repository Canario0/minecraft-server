// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/state"
)

func (r *running) listed() api.Mods {
	r.t.Helper()
	l, err := r.Mods(r.t.Context())
	must(r.t, err)
	return l
}

// mod is the installed one in file.
func (r *running) mod(file string) api.Mod {
	r.t.Helper()
	for _, m := range r.listed().Installed {
		if m.File == file {
			return m
		}
	}
	r.t.Fatalf("%s is not listed", file)
	return api.Mod{}
}

// mark adds a change to those the test sends.
func (r *running) mark(action mods.Action, file string) {
	r.t.Helper()
	r.asked = append(r.asked, state.ModChange{Action: string(action), File: file, SHA512: r.mod(file).SHA512})
}

func (r *running) modsPlan() api.ModsPlan {
	r.t.Helper()
	p, err := r.ModsPlan(r.t.Context(), r.asked)
	must(r.t, err)
	return p
}

func (r *running) looked() {
	r.t.Helper()
	_, err := r.CheckUpdates(r.t.Context())
	must(r.t, err)
}

func (r *running) byChange(jars ...string) {
	r.t.Helper()
	must(r.t, r.d.state.Update(func(s *state.State) { s.Updates.ByChange = jars }))
}

// contentJar is a mod that adds blocks.
func contentJar(id, version string) []byte {
	return modrinthtest.Zip(map[string][]byte{
		"fabric.mod.json":                      []byte(fmt.Sprintf(`{"schemaVersion":1,"id":%q,"name":%q,"version":%q}`, id, id, version)),
		"assets/" + id + "/blockstates/a.json": []byte("{}"),
	})
}

func TestModsAreListed(t *testing.T) {
	t.Parallel()
	addon := modVersion("AdDo0001", "aDd0nPrj", "Addon", "1.0.0", 0, "26.3")
	addon.Deps = []mods.Dep{{Project: "aZj58GfX", Required: true}, {Project: "n0tThere", Required: true}}
	m, r, s := withUpdates(t, lithium1, lithium2, easyauth1, addon)
	m.addMods(map[string][]byte{
		"addon.jar": addon.Jar, "lithium-old.jar.disabled": modrinthtest.FabricJar("lithium", "0.1"),
		"needy.jar": modrinthtest.FabricJar("needy", "3", "lithium", "minecraft", "nothere"), "broken.jar": []byte("no zip"),
	})
	r.byChange("lithium-old.jar")

	before := r.mod("lithium.jar")
	if before.Name != "lithium" || before.Version != "0.14.0" || before.Project != "" || before.Own || before.Update != nil || !before.Copy ||
		!slices.Equal(before.NeededBy, []api.ModRef{{Name: "needy", File: "needy.jar"}}) {
		t.Errorf("before a look: %s", jsonText(before))
	}
	r.looked()
	s.Fail(500) // from here on nothing is asked
	hits := len(s.Hits())
	l := r.listed()
	if l.Loader != "fabric" || l.Game != "26.3" || l.Checked.IsZero() {
		t.Errorf("%s", jsonText(l))
	}
	for i := range l.Installed {
		if l.Installed[i].SHA512 == "" {
			t.Errorf("%s has no hash", l.Installed[i].File)
		}
		l.Installed[i].SHA512 = ""
	}
	update := state.ModUpdate{File: "lithium.jar", Project: "gvQqBUqZ", Name: "Lithium", From: "0.14.0", To: "0.15.0"}
	want := []api.Mod{
		{File: "addon.jar", Name: "Addon", ID: "addon", Version: "1.0.0", Project: "aDd0nPrj", Games: []string{"26.3"}, Needs: []api.ModRef{{Name: "EasyAuth", File: "easyauth.jar"}}},
		{File: "broken.jar", Name: "broken.jar", Own: true, Unreadable: true},
		{File: "easyauth.jar", Name: "EasyAuth", ID: "easyauth", Version: "1.0.0", Project: "aZj58GfX", Games: []string{"26.3"}, NeededBy: []api.ModRef{{Name: "Addon", File: "addon.jar"}}},
		{File: "lithium-old.jar.disabled", Name: "lithium", ID: "lithium", Version: "0.1", Own: true, Disabled: true, ByChange: true, Copy: true},
		{File: "lithium.jar", Name: "Lithium", ID: "lithium", Version: "0.14.0", Project: "gvQqBUqZ", Copy: true, Games: []string{"26.3"}, Update: &update,
			NeededBy: []api.ModRef{{Name: "needy", File: "needy.jar"}}},
		{File: "needy.jar", Name: "needy", ID: "needy", Version: "3", Own: true, Needs: []api.ModRef{{Name: "Lithium", File: "lithium.jar"}, {Name: "nothere"}}},
		{File: "own.jar", Name: "own", ID: "own", Version: "1", Own: true},
	}
	if !reflect.DeepEqual(l.Installed, want) {
		t.Errorf("mods %s\nwant %s", jsonText(l.Installed), jsonText(want))
	}
	if got := len(s.Hits()); got != hits {
		t.Errorf("Modrinth was asked %d times", got-hits)
	}
	// The update was found for a jar that is no longer that one.
	m.addMods(map[string][]byte{"lithium.jar": modrinthtest.FabricJar("lithium", "9")})
	if got := r.mod("lithium.jar"); got.Update != nil || got.Project != "" || got.Own || got.Version != "9" {
		t.Errorf("another jar: %s", jsonText(got))
	}
}

func TestModsListTheirGames(t *testing.T) {
	t.Parallel()
	lithium := lithium1
	lithium.Games = []string{"1.21.4", "26.3", "24w14a", "1.21.10", "bad\x1b"}
	_, r, s := withUpdates(t, lithium)
	if got := r.mod("lithium.jar").Games; got != nil {
		t.Errorf("before a look: %q", got)
	}
	r.looked()
	s.Fail(500)
	hits := len(s.Hits())
	if got, want := r.mod("lithium.jar").Games, []string{"26.3", "1.21.10", "1.21.4"}; !slices.Equal(got, want) {
		t.Errorf("Games = %q, want %q", got, want)
	}
	if got := r.mod("own.jar").Games; got != nil {
		t.Errorf("own jar: %q", got)
	}
	sha := r.mod("lithium.jar").SHA512
	must(t, r.d.state.Update(func(st *state.State) { // as an older service saved it
		st.Updates.Known[sha] = state.KnownMod{Project: lithium.Project, Name: "Lithium", Number: lithium.Number}
	}))
	if got := r.mod("lithium.jar"); got.Games != nil || got.Project != lithium.Project {
		t.Errorf("saved without games: %s", jsonText(got))
	}
	if got := len(s.Hits()); got != hits {
		t.Errorf("Modrinth was asked %d times", got-hits)
	}
}

func TestModsSayAJarNotReadWhole(t *testing.T) {
	t.Parallel()
	nesting := func(id string, jars ...[]byte) []byte {
		files := map[string][]byte{}
		var list []string
		for i, data := range jars {
			name := fmt.Sprintf("META-INF/jars/%d.jar", i)
			files[name], list = data, append(list, `{"file":"`+name+`"}`)
		}
		files["fabric.mod.json"] = []byte(`{"schemaVersion":1,"id":"` + id + `","version":"1","jars":[` + strings.Join(list, ",") + `]}`)
		return modrinthtest.Zip(files)
	}
	var big bytes.Buffer // 40 MiB that takes little inside another jar
	w := zip.NewWriter(&big)
	f, err := w.CreateHeader(&zip.FileHeader{Name: "zeros", Method: zip.Store})
	must(t, err)
	_, err = f.Write(make([]byte, 40<<20))
	must(t, err)
	must(t, w.Close())

	m, r, _ := withUpdates(t)
	m.addMods(map[string][]byte{
		"heavy.jar":      nesting("heavy", big.Bytes(), big.Bytes()),
		"fabric-api.jar": nesting("fabric-api", modrinthtest.FabricJar("fabric-api-base", "1"), modrinthtest.FabricJar("fabric-networking-api-v1", "1")),
	})
	if !r.mod("heavy.jar").Partial {
		t.Errorf("heavy.jar is not partial")
	}
	if r.mod("fabric-api.jar").Partial || r.mod("own.jar").Partial {
		t.Errorf("a jar read whole is partial")
	}
}

// The plan takes the changes sent, and names them as the list does; nothing is saved or touched.
func TestModsPlanTakesTheList(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	m.addMods(map[string][]byte{"off.jar.disabled": modrinthtest.FabricJar("off", "1")})
	r.looked()
	files := m.mods()
	r.mark(mods.ActionDisable, "lithium.jar")
	r.mark(mods.ActionEnable, "own.jar") // as it is
	p := r.modsPlan()
	want := []state.ModChange{
		{Action: "disable", Project: "gvQqBUqZ", File: "lithium.jar", SHA512: r.mod("lithium.jar").SHA512, Name: "Lithium"},
		{Action: "enable", File: "own.jar", SHA512: r.mod("own.jar").SHA512, Name: "own"},
	}
	if !reflect.DeepEqual(p.Changes, want) || !reflect.DeepEqual(p.Done, want[1:]) || len(p.Off) != 1 || p.Off[0].File != "lithium.jar" || len(p.Problems) != 0 {
		t.Errorf("%s", jsonText(p))
	}
	plan := func(changes ...state.ModChange) error { _, err := r.ModsPlan(t.Context(), changes); return err }
	wantKey(t, plan(state.ModChange{Action: "install", File: "own.jar"}), "mods.unknown_action")
	many := make([]state.ModChange, state.MaxChanges+1)
	for i := range many {
		many[i] = state.ModChange{Action: "disable", File: "own.jar", SHA512: r.mod("own.jar").SHA512}
	}
	wantKey(t, plan(many...), "mods.too_many")
	if p, err := r.ModsPlan(t.Context(), many[:state.MaxChanges]); err != nil || len(p.Problems) != 1 || !slices.Equal(p.Problems[0].Args, []string{"own", "own.jar"}) {
		t.Errorf("the same change again: %s %v", jsonText(p), err) // the file once
	}
	for _, file := range []string{"0.jar", "/etc/passwd", "../../server.properties", ""} {
		wantKey(t, plan(state.ModChange{Action: "remove", File: file, SHA512: "x"}), "mods.gone")
	}
	// The project of a change is what the service knows of its jar, never what is sent.
	own := state.ModChange{Action: "remove", Project: "gvQqBUqZ", File: "own.jar", SHA512: r.mod("own.jar").SHA512}
	if p, err := r.ModsPlan(t.Context(), []state.ModChange{own}); err != nil || p.Changes[0].Project != "" || len(p.Removed) != 1 || p.Removed[0].File != "own.jar" {
		t.Errorf("another project: %s %v", jsonText(p), err)
	}
	if got := m.mods(); !slices.Equal(got, files) {
		t.Errorf("the folder has %q, want %q", got, files)
	}
	for _, e := range r.status().History {
		if strings.HasPrefix(e.Action, "mod_") {
			t.Errorf("in the history: %+v", e)
		}
	}
}

// Two changes sent before Modrinth said that they are of one mod: the plan would only do one.
func TestPlanOfTwoCopiesMarkedBeforeALook(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	m.addMods(map[string][]byte{"lithium-new.jar": lithium2.Jar})
	r.mark(mods.ActionRemove, "lithium-new.jar")
	r.mark(mods.ActionRemove, "lithium.jar")
	p := r.modsPlan()
	if got := problemKeys(p.Problems); !slices.Equal(got, []string{"mods.two_changes"}) || !slices.Equal(p.Problems[0].Args, []string{"Lithium", "lithium-new.jar, lithium.jar"}) {
		t.Errorf("problems %s", jsonText(p.Problems))
	}
}

// Turning off what a change of the game turned off keeps it off, with no restart; any other
// change of it is applied as usual.
func TestKeepOffWithoutARestart(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1)
	m.addMods(map[string][]byte{"off.jar.disabled": modrinthtest.FabricJar("off", "1")})
	r.byChange("off.jar", "other.jar")
	r.mark(mods.ActionDisable, "off.jar.disabled")
	p := r.modsPlan()
	if len(p.Problems) != 0 || len(p.Done) != 1 || len(p.Notes) != 1 || p.Notes[0].Key != "mods.kept_off" || !slices.Equal(p.Notes[0].Args, []string{"off.jar"}) {
		t.Fatalf("%s", jsonText(p))
	}
	files, yes := m.mods(), true
	r.d.o.freeSpace = func(string) (uint64, uint64, error) { return 0, 100 << 30, nil } // nor a backup, nor its room
	ps, err := r.applyMods(api.ApplyModsRequest{Backup: &yes})
	must(t, err)
	if got := r.d.state.Get().Updates.ByChange; !slices.Equal(got, []string{"other.jar"}) {
		t.Errorf("by change %q", got)
	}
	if len(ps) != 1 || ps[0].Step.Key != "mods.kept_off" || r.status().Phase != "stopped" || !slices.Equal(m.mods(), files) || len(r.backups().Page.Items) != 0 {
		t.Errorf("progress %s, files %q", steps(ps), m.mods())
	}
	r.mark(mods.ActionDisable, "off.jar.disabled")
	if got := problemKeys(r.modsPlan().Problems); !slices.Equal(got, []string{"mods.nothing"}) {
		t.Errorf("again: %q", got)
	}
}

// A plan that moves files says it restarts, and one that only keeps a mod off says it does
// not and makes no backup.
func TestModsPlanSaysItRestarts(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1)
	m.addMods(map[string][]byte{"off.jar.disabled": modrinthtest.FabricJar("off", "1")})
	r.mark(mods.ActionDisable, "lithium.jar")
	if p := r.modsPlan(); !p.Restart {
		t.Errorf("a disable: %s", jsonText(p))
	}
	r.asked = nil
	r.byChange("off.jar")
	r.mark(mods.ActionDisable, "off.jar.disabled")
	if p := r.modsPlan(); p.Restart || len(p.Problems) != 0 {
		t.Fatalf("keeping off: %s", jsonText(p))
	}
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if got := r.backups().Page.Items; len(got) != 0 {
		t.Errorf("backups %+v", got)
	}
}

func TestMayComeBack(t *testing.T) {
	t.Parallel()
	jars := []mods.Jar{{File: "a.jar", SHA512: "a1"}, {File: "a-old.jar.disabled", Disabled: true, SHA512: "a0"}, {File: "b.jar.disabled", Disabled: true, SHA512: "b"}}
	known := map[string]state.KnownMod{"a1": {Project: "A"}, "a0": {Project: "A"}}
	list := []string{"a-old.jar", "b.jar"}
	for want, pending := range map[string]state.ModChange{
		"b.jar":           {Action: "disable", File: "a.jar", SHA512: "a1"}, // every copy
		"a-old.jar":       {Action: "disable", File: "b.jar.disabled", SHA512: "b"},
		"a-old.jar b.jar": {Action: "disable", File: "c.jar", SHA512: "c"},
	} {
		if got := strings.Join(mayComeBack(list, []state.ModChange{pending}, jars, known), " "); got != want {
			t.Errorf("%+v: %q, want %q", pending, got, want)
		}
	}
}

// A change for a jar that the last look did not see takes its mod from Modrinth.
func TestPlanKeepsTheProject(t *testing.T) {
	t.Parallel()
	_, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	r.looked()
	r.mark(mods.ActionDisable, "lithium.jar")
	_, err := r.apply(api.ApplyRequest{})
	must(t, err)
	r.asked = nil
	must(t, r.d.state.Update(func(s *state.State) { s.Updates.Known = nil })) // as before the next look
	r.mark(mods.ActionRemove, "LiTh0002.jar")
	if p := r.modsPlan().Changes; len(p) != 1 || p[0].Project != "gvQqBUqZ" || p[0].Name != "Lithium" {
		t.Errorf("%+v", p)
	}
}

// The name of a jar that is not UTF-8 changes on its way through JSON.
func TestChangeOfANameThatIsNotText(t *testing.T) {
	t.Parallel()
	jars := []mods.Jar{{File: "caf\xe9\xff.jar", SHA512: "x"}, {File: "good\ufffd.jar", SHA512: "y"}}
	data, err := json.Marshal(installedMods(jars, state.Updates{}))
	must(t, err)
	var listed []api.Mod
	must(t, json.Unmarshal(data, &listed))
	_, err = asked([]state.ModChange{{Action: "disable", File: listed[0].File, SHA512: "x"}}, jars, nil, nil)
	wantKey(t, err, "mods.bad_name")
	if got, err := asked([]state.ModChange{{Action: "disable", File: listed[1].File, SHA512: "y"}}, jars, nil, nil); err != nil || len(got) != 1 {
		t.Errorf("%+v, %v", got, err)
	}
}

// Without Modrinth a mod can still be turned off or deleted, with what the last look found.
func TestModsPlanWithoutModrinth(t *testing.T) {
	t.Parallel()
	needy := modVersion("NeEd0001", "nEeDyPrj", "Needy", "1.0.0", 0, "26.3")
	needy.Deps = []mods.Dep{{Project: "gvQqBUqZ", Required: true}}
	m, r, s := withUpdates(t, lithium1, lithium2, easyauth1, needy)
	m.addMods(map[string][]byte{"needy.jar": needy.Jar, "needs-own.jar": modrinthtest.FabricJar("needs-own", "1", "own")})
	r.looked()
	r.mark(mods.ActionDisable, "lithium.jar")
	r.mark(mods.ActionRemove, "own.jar")
	with := r.modsPlan()
	s.Fail(500)
	p := r.modsPlan()
	if with.Offline || !p.Offline || p.ID == with.ID || len(p.ID) != 64 || p.ID != r.modsPlan().ID {
		t.Errorf("offline %v and %v, IDs %q and %q", with.Offline, p.Offline, with.ID, p.ID)
	}
	if len(p.Off) != 3 || p.Off[0].Name != "Lithium" || len(p.Problems) != 0 {
		t.Errorf("%s", jsonText(p))
	}
	p.Offline, p.ID, with.ID = false, "", ""
	if !reflect.DeepEqual(p, with) {
		t.Errorf("without Modrinth %s\nwith it %s", jsonText(p), jsonText(with))
	}
	r.mark(mods.ActionUpdate, "easyauth.jar")
	_, err := r.ModsPlan(t.Context(), r.asked)
	msgs := api.Messages(err)
	if last := msgs[len(msgs)-1]; len(msgs) < 2 || last.Key != "mods.need_modrinth" || !slices.Equal(last.Args, []string{"EasyAuth"}) {
		t.Errorf("%+v", msgs)
	}
}

// A backup brings back what its change had turned off, but not over what the owner says later.
func TestRestoreAndWhatTheOwnerTurnedOff(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		later func(t *testing.T, m *machine, r *running)
		want  []string
	}{
		"nothing": {func(*testing.T, *machine, *running) {}, []string{"lithium.jar"}},
		"it stays off": {func(t *testing.T, _ *machine, r *running) {
			r.mark(mods.ActionDisable, "lithium.jar.disabled")
			_, err := r.applyMods(api.ApplyModsRequest{})
			must(t, err)
		}, nil},
		"on, and off by hand with another name": {func(t *testing.T, m *machine, r *running) {
			_, err := r.apply(api.ApplyRequest{})
			must(t, err)
			_, err = r.UpdatePlan(t.Context())
			must(t, err)
			m.renameMod("LiTh0002.jar", "LiTh0002.jar.disabled")
		}, nil},
		"on": {func(t *testing.T, m *machine, r *running) {
			m.renameMod("lithium.jar.disabled", "lithium.jar")
			_, err := r.UpdatePlan(t.Context())
			must(t, err)
		}, []string{"lithium.jar"}},
		"deleted": {func(t *testing.T, m *machine, _ *running) {
			must(t, os.Remove(filepath.Join(m.p.ServerDir, "mods", "lithium.jar.disabled")))
		}, []string{"lithium.jar"}},
		"off by a change that is not noted": {func(t *testing.T, _ *machine, r *running) {
			must(t, r.d.state.Update(func(s *state.State) {
				s.Updates.ByChange, s.Change = nil, &state.Change{ID: "x", Phase: changeStuck, ByChange: []string{"lithium.jar"}}
			}))
		}, []string{"lithium.jar"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, r, _ := withUpdates(t, lithium1, lithium2)
			m.world("a")
			m.renameMod("lithium.jar", "lithium.jar.disabled")
			r.byChange("lithium.jar")
			id := r.made(api.BackupRequest{})
			tt.later(t, m, r)
			_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
			must(t, err)
			if got := r.d.state.Get().Updates.ByChange; !slices.Equal(got, tt.want) {
				t.Errorf("by change %q, want %q", got, tt.want)
			}
		})
	}
}

func TestModsWhileOtherThingsHappen(t *testing.T) {
	t.Parallel()
	_, r, _ := withUpdates(t, lithium1)
	r.mark(mods.ActionDisable, "own.jar")
	plan := func() error { _, err := r.ModsPlan(t.Context(), r.asked); return err }
	for _, name := range []string{opBackup, opStart, opUpdate, opUpgrade, opRestore, opDelete, opSetup} {
		op, err := r.d.ops.begin(name, asker{})
		must(t, err)
		r.listed()
		if name == opBackup || name == opStart {
			must(t, plan())
		} else {
			wantKey(t, plan(), busyKeys(name)...)
		}
		r.d.ops.end(op)
	}
}
func TestVanillaHasNoMods(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.installWith("vanilla")
	m.saveState(stoppedNow(t))
	r := m.boot()
	ctx := t.Context()
	_, list := r.Mods(ctx)
	_, plan := r.ModsPlan(ctx, []state.ModChange{{Action: "disable", File: "a.jar"}})
	_, check := r.CheckMod(ctx, "a.jar")
	for _, err := range []error{list, plan, check} {
		wantKey(t, err, "mods.vanilla")
	}
}

func TestModsWithoutServer(t *testing.T) {
	t.Parallel()
	r := newMachine(t).boot()
	_, err := r.Mods(t.Context())
	wantKey(t, err, "daemon.not_configured")
}

func TestModsPlan(t *testing.T) {
	t.Parallel()
	needy := modVersion("NeEd0001", "nEeDyPrj", "Needy", "1.0.0", 0, "26.3")
	needy.Deps = []mods.Dep{{Project: "gvQqBUqZ", Required: true}}
	m, r, s := withUpdates(t, lithium1, lithium2, easyauth1, easyauth2, luckperms, needy)
	m.world("a")
	m.addMods(map[string][]byte{"needy.jar": needy.Jar, "blocks.jar": contentJar("blocks", "1"), "off.jar.disabled": modrinthtest.FabricJar("off", "1")})

	hits := len(s.Hits())
	p := r.modsPlan()
	if got := problemKeys(p.Problems); !slices.Equal(got, []string{"mods.none"}) || !slices.Equal(problemKeys(p.NoBackup.Problems), got) || len(p.Updates) != 0 {
		t.Errorf("without changes: %s", jsonText(p))
	}
	if len(s.Hits()) != hits {
		t.Error("Modrinth was asked for nothing")
	}

	r.mark(mods.ActionUpdate, "easyauth.jar")
	p = r.modsPlan()
	if !p.Restart || len(p.Problems) != 0 {
		t.Errorf("an update: %s", jsonText(p))
	}
	r.mark(mods.ActionDisable, "lithium.jar")
	r.mark(mods.ActionRemove, "blocks.jar")
	r.mark(mods.ActionEnable, "off.jar.disabled")
	p = r.modsPlan()
	if len(p.ID) != 64 || len(p.Changes) != 4 {
		t.Errorf("ID %q, pending %+v", p.ID, p.Changes)
	}
	p.ID, p.Changes = "", nil
	want := api.ModsPlan{
		Loader: "fabric", Game: "26.3",
		Updates: []state.ModUpdate{
			{Project: "Vebnzrzj", Name: "LuckPerms", To: "5.4.0", Dependency: true},
			{File: "easyauth.jar", Project: "aZj58GfX", Name: "EasyAuth", From: "1.0.0", To: "2.0.0"},
		},
		Off: []state.Jar{
			{File: "lithium.jar", Name: "Lithium", Why: "asked"},
			{File: "needy.jar", Name: "Needy", Why: "missing_dependency", Needs: "Lithium"},
		},
		Enabled:   []api.ModOn{{File: "off.jar.disabled", Name: "off"}},
		Removed:   []state.Jar{{File: "blocks.jar", Name: "blocks", Why: "asked"}},
		Unchecked: []state.Jar{{File: "off.jar.disabled", Name: "off", Why: "not_on_modrinth"}},
		Lost:      []string{"blocks"}, Restart: true,
	}
	slices.SortFunc(p.Updates, func(x, y state.ModUpdate) int { return cmp.Compare(x.File, y.File) })
	if !reflect.DeepEqual(p, want) {
		t.Errorf("plan %s\nwant %s", jsonText(p), jsonText(want))
	}
}

// A change that cannot be done blocks the rest until it goes; one done already does not.
func TestModsPlanStaleAndDone(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, easyauth1)
	r.mark(mods.ActionDisable, "own.jar")
	r.mark(mods.ActionDisable, "lithium.jar")
	m.renameMod("lithium.jar", "lithium.jar.disabled")
	p := r.modsPlan()
	if len(p.Done) != 1 || p.Done[0].Name != "Lithium" || len(p.Problems) != 0 {
		t.Errorf("one is done: %s", jsonText(p))
	}
	m.addMods(map[string][]byte{"own.jar": modrinthtest.FabricJar("own", "2")})
	p = r.modsPlan()
	if len(p.Stale) != 1 || p.Stale[0].File != "own.jar" || !slices.Equal(problemKeys(p.Problems), []string{"mods.stale"}) {
		t.Errorf("one changed: %s", jsonText(p))
	}
	must(t, os.Remove(filepath.Join(m.p.ServerDir, "mods", "own.jar")))
	_, err := r.ModsPlan(t.Context(), r.asked)
	wantKey(t, err, "mods.gone")
	r.asked = r.asked[1:]
	if p = r.modsPlan(); !slices.Equal(problemKeys(p.Problems), []string{"mods.nothing"}) {
		t.Errorf("all is done: %s", jsonText(p))
	}
}

func TestModsPlanOfAConflict(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t)
	m.addMods(map[string][]byte{"foe.jar.disabled": modrinthtest.Zip(map[string][]byte{
		"fabric.mod.json": []byte(`{"schemaVersion":1,"id":"foe","name":"Foe","version":"1.0.0","breaks":{"own":"*"}}`)})})
	r.mark(mods.ActionEnable, "foe.jar.disabled")
	p := r.modsPlan()
	if !reflect.DeepEqual(p.Broken, []api.ModConflict{{Name: "Foe", With: "own", Certain: true}}) || !slices.Equal(problemKeys(p.Problems), []string{"mods.conflict"}) {
		t.Errorf("%s", jsonText(p))
	}
}

func TestModsPlanID(t *testing.T) {
	t.Parallel()
	m, r, s := withUpdates(t, lithium1, lithium2, easyauth1)
	m.world("a")
	r.mark(mods.ActionUpdate, "lithium.jar")
	id := r.modsPlan().ID
	same := func(what string, want bool) {
		t.Helper()
		now := r.modsPlan().ID
		if (now == id) != want {
			t.Errorf("%s: same ID is %v", what, now == id)
		}
		id = now
	}
	same("nothing changed", true)
	r.looked()
	op, err := r.d.ops.begin(opBackup, asker{})
	must(t, err)
	same("a look, and a backup that is made", true)
	r.d.ops.end(op)
	r.asked[0].Name = "Other"
	same("another name sent", true)
	r.mark(mods.ActionDisable, "own.jar")
	same("another change sent", false)
	other := lithium2
	other.ID, other.Jar = "LiTh0009", modrinthtest.FabricJar("lithium", "0.15.0", "minecraft")
	s.Set(lithium1, other, easyauth1)
	same("another version with the same number", false)
	m.addMods(map[string][]byte{"easyauth.jar": modrinthtest.FabricJar("easyauth", "1.0.0", "minecraft")})
	same("another jar in the folder", false)
}

// The room of a plan is told with the backup and without it.
func TestModsPlanRoom(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	disk := m.onDisk(1 << 40)
	m.modrinth(lithium1, lithium2)
	r := m.stoppedServer()
	m.world("a")
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "own.jar": modrinthtest.FabricJar("own", "1")})
	r.mark(mods.ActionUpdate, "lithium.jar")
	disk.fill(1)
	p := r.modsPlan()
	if got := problemKeys(p.Problems); len(got) != 1 || !strings.HasSuffix(got[0], "no_space") || !slices.Equal(problemKeys(p.NoBackup.Problems), []string{"mods.no_space"}) {
		t.Errorf("an update: %s", jsonText(p))
	}
	disk.fill(r.planned(disk) + 1<<20) // for either, and not for both
	p = r.modsPlan()
	if !slices.Equal(problemKeys(p.Problems), []string{"mods.no_space"}) || len(p.NoBackup.Problems) != 0 {
		t.Errorf("an update and its backup: %s", jsonText(p))
	}
	disk.fill(1)
	r.asked = nil
	r.mark(mods.ActionDisable, "own.jar")
	if p = r.modsPlan(); len(p.Problems) != 1 || len(p.NoBackup.Problems) != 0 {
		t.Errorf("a jar to turn off needs no room: %s", jsonText(p))
	}
}

func TestInstalledModsWithCopies(t *testing.T) {
	t.Parallel()
	jars := []mods.Jar{
		{File: "a.jar", SHA512: "a"}, {File: "lib-old.jar.disabled", Disabled: true, SHA512: "l0"}, {File: "lib.jar", SHA512: "l1"},
	}
	u := state.Updates{
		Known: map[string]state.KnownMod{
			"a": {Project: "A", Name: "A", Number: "1", Needs: []string{"L"}}, "l0": {Project: "L", Name: "Lib", Number: "0"}, "l1": {Project: "L", Name: "Lib", Number: "1"},
		},
		Found: &state.Found{Mods: []state.ModUpdate{{File: "lib.jar", Project: "L", From: "0", To: "2"}, {File: "a.jar", Project: "A", From: "1", To: "2"}}},
	}
	got := installedMods(jars, u)
	if !slices.Equal(got[0].Needs, []api.ModRef{{Name: "Lib", File: "lib.jar"}}) || got[1].NeededBy != nil || !got[1].Copy || !got[2].Copy || got[0].Copy {
		t.Errorf("%s", jsonText(got))
	}
	if got[0].Update == nil || got[2].Update != nil { // that was found for the version of before
		t.Errorf("updates %s", jsonText(got))
	}
}

// An enable or a disable goes with an update of the same mod; any other pair does not.
func TestModsPlanOfTwoMarksOnOneMod(t *testing.T) {
	t.Parallel()
	_, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	for _, tt := range []struct {
		marks   []mods.Action
		problem bool
	}{
		{[]mods.Action{mods.ActionEnable, mods.ActionUpdate}, false},
		{[]mods.Action{mods.ActionUpdate, mods.ActionDisable}, false},
		{[]mods.Action{mods.ActionEnable, mods.ActionDisable}, true},
		{[]mods.Action{mods.ActionUpdate, mods.ActionUpdate}, true},
		{[]mods.Action{mods.ActionRemove, mods.ActionDisable}, true},
		{[]mods.Action{mods.ActionUpdate, mods.ActionRemove}, true},
	} {
		r.asked = nil
		for _, a := range tt.marks {
			r.mark(a, "lithium.jar")
		}
		p := r.modsPlan()
		if got := slices.Contains(problemKeys(p.Problems), "mods.two_changes"); got != tt.problem {
			t.Errorf("%v: problems %s", tt.marks, jsonText(p.Problems))
		}
	}
}

var (
	alpha1 = modVersion("AlPh0001", "AlPhAprj", "Alpha", "1.0.0", 0, "26.3")
	alpha3 = func() modrinthtest.Version {
		v := modVersion("AlPh0003", "AlPhAprj", "Alpha", "3.0.0", 2, "26.3")
		v.Deps = []mods.Dep{{Project: "BeTtYprj", Required: true}}
		return v
	}()
	betty1 = modVersion("BeTt0001", "BeTtYprj", "Betty", "1.0.0", 0, "26.3")
)

// addOf is the change that adds v from Modrinth.
func addOf(v modrinthtest.Version) state.ModChange {
	return state.ModChange{Action: string(mods.ActionAdd), Project: v.Project, Version: v.ID}
}

func TestPlanAddUnknownVersion(t *testing.T) {
	t.Parallel()
	_, r, s := withUpdates(t, lithium1, easyauth1, alpha1, alpha3, betty1, lithium2)
	r.asked = []state.ModChange{{Action: string(mods.ActionAdd), Project: alpha1.Project, Version: lithium2.ID}}
	p := r.modsPlan()
	if len(p.Stale) != 1 || p.Stale[0].Why != string(mods.NoVersion) || len(p.Problems) == 0 || len(p.Updates) != 0 {
		t.Errorf("plan %s", jsonText(p))
	}
	if slices.ContainsFunc(s.Hits(), func(h string) bool { return strings.HasSuffix(h, ".jar") }) {
		t.Errorf("downloaded %q", s.Hits())
	}
}

func TestPlanAddOffline(t *testing.T) {
	t.Parallel()
	_, r, s := withUpdates(t, lithium1, easyauth1, alpha3, betty1)
	r.mark(mods.ActionDisable, "lithium.jar")
	r.asked = append(r.asked, addOf(alpha3))
	s.Fail(503)
	_, err := r.ModsPlan(t.Context(), r.asked)
	var e *api.Error
	msgs := api.Messages(err)
	if !errors.As(err, &e) || e.Code != 502 || len(msgs) == 0 || msgs[len(msgs)-1].Key != "mods.need_modrinth" {
		t.Errorf("%v %+v", err, msgs)
	}
}

func TestPlanAddNeedsAProjectAndAVersion(t *testing.T) {
	t.Parallel()
	_, r, _ := withUpdates(t, lithium1, easyauth1)
	for _, c := range []state.ModChange{
		{Action: "add", Project: "../x", Version: "AlPh0003"},
		{Action: "add", Project: "AlPhAprj"},
	} {
		_, err := r.ModsPlan(t.Context(), []state.ModChange{c})
		wantKey(t, err, "mods.bad_add")
	}
	_, err := r.ModsPlan(t.Context(), []state.ModChange{{Action: "add", File: "x.jar", SHA512: strings.Repeat("a", 128)}})
	var e *api.Error
	if wantKey(t, err, "mods.upload_gone"); !errors.As(err, &e) || e.Code != 404 {
		t.Errorf("%v", err)
	}
}

// Version numbers from Modrinth are shown clean and short.
func TestAddedNumberIsClean(t *testing.T) {
	t.Parallel()
	odd := alpha1
	odd.Number = "1.0\x1b[31m" + strings.Repeat("9", 200)
	_, r, _ := withUpdates(t, lithium1, easyauth1, odd)
	r.asked = []state.ModChange{addOf(odd)}
	p := r.modsPlan()
	if len(p.Updates) != 1 || p.Updates[0].To != mods.Clean(odd.Number, mods.MaxNumber) || len(p.Updates[0].To) > mods.MaxNumber {
		t.Errorf("plan %s", jsonText(p))
	}
}
