package daemon

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

func (r *running) mark(action mods.Action, file string) error {
	r.t.Helper()
	_, err := r.MarkMod(r.t.Context(), api.MarkRequest{Action: string(action), File: file, SHA512: r.mod(file).SHA512})
	return err
}

// pending are the changes that wait, as "action file".
func (r *running) pending() []string {
	r.t.Helper()
	all := []string{}
	for _, p := range r.listed().Pending {
		all = append(all, p.Action+" "+p.File)
	}
	return all
}

func (r *running) wantPending(want ...string) {
	r.t.Helper()
	if got := r.pending(); !slices.Equal(got, append([]string{}, want...)) {
		r.t.Errorf("pending %q, want %q", got, want)
	}
}

func (r *running) modsPlan() api.ModsPlan {
	r.t.Helper()
	p, err := r.ModsPlan(r.t.Context())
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
	if l.Loader != "fabric" || l.Game != "26.3" || l.Checked.IsZero() || l.Undo || l.Pending == nil {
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
		{File: "addon.jar", Name: "Addon", ID: "addon", Version: "1.0.0", Project: "aDd0nPrj", Needs: []api.ModRef{{Name: "EasyAuth", File: "easyauth.jar"}}},
		{File: "broken.jar", Name: "broken.jar", Own: true, Unreadable: true},
		{File: "easyauth.jar", Name: "EasyAuth", ID: "easyauth", Version: "1.0.0", Project: "aZj58GfX", NeededBy: []api.ModRef{{Name: "Addon", File: "addon.jar"}}},
		{File: "lithium-old.jar.disabled", Name: "lithium", ID: "lithium", Version: "0.1", Own: true, Disabled: true, ByChange: true, Copy: true},
		{File: "lithium.jar", Name: "Lithium", ID: "lithium", Version: "0.14.0", Project: "gvQqBUqZ", Copy: true, Update: &update,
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

func TestMark(t *testing.T) {
	t.Parallel()
	m, r, s := withUpdates(t, lithium1, lithium2, easyauth1)
	m.addMods(map[string][]byte{"off.jar.disabled": modrinthtest.FabricJar("off", "1")})
	r.looked()
	hits := len(s.Hits())
	files := m.mods()

	must(t, r.mark(mods.ActionDisable, "lithium.jar"))
	p := r.listed().Pending[0]
	if p.Action != "disable" || p.Project != "gvQqBUqZ" || p.File != "lithium.jar" || p.SHA512 != r.mod("lithium.jar").SHA512 || p.Name != "Lithium" || p.User != me(t) || p.At.IsZero() {
		t.Errorf("%+v", p)
	}
	must(t, r.mark(mods.ActionDisable, "lithium.jar"))
	if again := r.listed().Pending; len(again) != 1 || again[0] != p {
		t.Errorf("marked again: %+v", again)
	}
	must(t, r.mark(mods.ActionRemove, "lithium.jar"))
	r.wantPending("remove lithium.jar")
	must(t, r.mark(mods.ActionEnable, "lithium.jar")) // as it is
	r.wantPending()
	must(t, r.mark(mods.ActionEnable, "off.jar.disabled"))
	must(t, r.mark(mods.ActionUpdate, "lithium.jar"))
	r.wantPending("enable off.jar.disabled", "update lithium.jar")
	must(t, r.mark(mods.ActionDisable, "off.jar.disabled"))
	r.wantPending("update lithium.jar")

	wantKey(t, r.mark(mods.ActionDisable, "off.jar.disabled"), "mods.already_off")
	wantKey(t, r.mark(mods.ActionEnable, "own.jar"), "mods.already_on")
	wantKey(t, r.mark(mods.ActionEnable, "lithium.jar"), "mods.already_on")
	_, err := r.MarkMod(t.Context(), api.MarkRequest{Action: "disable", File: "gone.jar"})
	wantKey(t, err, "mods.gone")
	_, err = r.MarkMod(t.Context(), api.MarkRequest{Action: "disable", File: "own.jar", SHA512: "x"})
	wantKey(t, err, "mods.changed")
	wantKey(t, r.mark("install", "own.jar"), "mods.unknown_action")
	r.wantPending("update lithium.jar")

	if got := len(s.Hits()); got != hits {
		t.Errorf("Modrinth was asked %d times", got-hits)
	}
	if got := m.mods(); !slices.Equal(got, files) {
		t.Errorf("the folder has %q, want %q", got, files)
	}
	for _, e := range r.status().History { // the list and the log say it
		if strings.HasPrefix(e.Action, "mod_") {
			t.Errorf("in the history: %+v", e)
		}
	}
}

// With two jars of a mod, a change on one never takes silently the place of that on the other.
func TestMarkCopies(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	m.addMods(map[string][]byte{"lithium-new.jar.disabled": lithium2.Jar, "own-2.jar": modrinthtest.FabricJar("own", "2")})
	r.looked()
	wantKey(t, r.mark(mods.ActionEnable, "lithium-new.jar.disabled"), "mods.copy_on")
	must(t, r.mark(mods.ActionRemove, "lithium-new.jar.disabled"))
	wantKey(t, r.mark(mods.ActionRemove, "lithium.jar"), "mods.other_copy")
	r.wantPending("remove lithium-new.jar.disabled")
	// Its jar is not there any more, so the other takes its place.
	must(t, os.Remove(filepath.Join(m.p.ServerDir, "mods", "lithium-new.jar.disabled")))
	must(t, r.mark(mods.ActionRemove, "lithium.jar"))
	must(t, r.mark(mods.ActionRemove, "own.jar"))
	must(t, r.mark(mods.ActionRemove, "own-2.jar")) // not on Modrinth: each is its own
	r.wantPending("remove lithium.jar", "remove own.jar", "remove own-2.jar")
}

// Two changes marked before Modrinth said that they are of one mod: the plan would only do one.
func TestPlanOfTwoCopiesMarkedBeforeALook(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	m.addMods(map[string][]byte{"lithium-new.jar": lithium2.Jar})
	must(t, r.mark(mods.ActionRemove, "lithium-new.jar"))
	must(t, r.mark(mods.ActionRemove, "lithium.jar"))
	p := r.modsPlan()
	if got := problemKeys(p.Problems); !slices.Equal(got, []string{"mods.two_changes"}) || !slices.Equal(p.Problems[0].Args, []string{"Lithium", "lithium-new.jar, lithium.jar"}) {
		t.Errorf("problems %s", jsonText(p.Problems))
	}
}

func TestDiscard(t *testing.T) {
	t.Parallel()
	_, r, _ := withUpdates(t, lithium1, easyauth1)
	for _, f := range []string{"lithium.jar", "easyauth.jar", "own.jar"} {
		must(t, r.mark(mods.ActionDisable, f))
	}
	l, err := r.DiscardMods(t.Context(), api.DiscardRequest{File: "easyauth.jar", SHA512: r.mod("easyauth.jar").SHA512})
	must(t, err)
	if len(l.Pending) != 2 || len(l.Installed) != 3 {
		t.Errorf("%s", jsonText(l))
	}
	r.wantPending("disable lithium.jar", "disable own.jar")
	_, err = r.DiscardMods(t.Context(), api.DiscardRequest{File: "easyauth.jar", SHA512: r.mod("easyauth.jar").SHA512})
	wantKey(t, err, "mods.not_pending")
	_, err = r.DiscardMods(t.Context(), api.DiscardRequest{}) // never all by a mistake
	wantKey(t, err, "mods.not_pending")
	_, err = r.DiscardMods(t.Context(), api.DiscardRequest{All: true})
	must(t, err)
	r.wantPending()
}

func TestPendingLimit(t *testing.T) {
	t.Parallel()
	_, r, _ := withUpdates(t)
	must(t, r.d.state.Update(func(s *state.State) {
		for i := range state.MaxPending {
			s.Pending = append(s.Pending, state.PendingChange{Action: "disable", File: strconv.Itoa(i) + ".jar", SHA512: strconv.Itoa(i)})
		}
	}))
	wantKey(t, r.mark(mods.ActionDisable, "own.jar"), "mods.too_many")
	if n := len(r.pending()); n != state.MaxPending {
		t.Errorf("%d pending", n)
	}
}

// What a change of the game turned off may come back until its owner says that it stays off.
func TestMarkingAndByChange(t *testing.T) {
	t.Parallel()
	for _, action := range []mods.Action{mods.ActionDisable, mods.ActionEnable, mods.ActionRemove, mods.ActionUpdate} {
		t.Run(string(action), func(t *testing.T) {
			t.Parallel()
			m, r, _ := withUpdates(t, lithium1)
			m.addMods(map[string][]byte{"off.jar.disabled": modrinthtest.FabricJar("off", "1")})
			r.byChange("off.jar", "other.jar")
			must(t, r.d.state.Update(func(s *state.State) {
				s.Change = &state.Change{ID: "x", Phase: changeStarting, ByChange: []string{"off.jar", "other.jar"}}
			}))
			must(t, r.mark(action, "off.jar.disabled"))
			want := []string{"off.jar", "other.jar"}
			if action == mods.ActionDisable {
				want = want[1:]
				r.wantPending()
				wantKey(t, r.mark(action, "off.jar.disabled"), "mods.already_off")
			} else {
				r.wantPending(string(action) + " off.jar.disabled")
			}
			st := r.d.state.Get()
			for _, got := range [][]string{st.Updates.ByChange, st.Change.ByChange} {
				if !slices.Equal(got, want) {
					t.Errorf("by change %q", got)
				}
			}
			must(t, r.d.state.Update(func(s *state.State) { s.Change = nil }))
		})
	}
}

// Whatever its owner has marked on a mod that a change turned off, it does not come back
// until they discard it.
func TestPendingChangeHidesFromByChange(t *testing.T) {
	t.Parallel()
	for _, action := range []mods.Action{mods.ActionDisable, mods.ActionRemove, mods.ActionEnable, mods.ActionUpdate} {
		t.Run(string(action), func(t *testing.T) {
			t.Parallel()
			m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1, easyauth2, luckperms)
			if action == mods.ActionDisable { // marked before the change turned it off
				must(t, r.mark(action, "lithium.jar"))
			}
			m.renameMod("lithium.jar", "lithium.jar.disabled")
			r.byChange("lithium.jar")
			if action != mods.ActionDisable {
				must(t, r.mark(action, "lithium.jar.disabled"))
			}
			back := func(want bool) {
				t.Helper()
				p, err := r.UpdatePlan(t.Context())
				must(t, err)
				if got := slices.ContainsFunc(p.Mods, func(u state.ModUpdate) bool { return u.Reenable }); got != want {
					t.Errorf("comes back %v: %+v", got, p.Mods)
				}
			}
			back(false)
			_, err := r.apply(api.ApplyRequest{}) // of easyauth, and lithium stays off
			must(t, err)
			if slices.ContainsFunc(r.listed().Installed, func(i api.Mod) bool { return i.ID == "lithium" && !i.Disabled }) {
				t.Errorf("turned on: %q", m.mods())
			}
			_, err = r.DiscardMods(t.Context(), api.DiscardRequest{All: true})
			must(t, err)
			back(true)
		})
	}
}

// Marking the opposite of a pending change only takes that change off. The next disable, with
// nothing pending, keeps the mod off.
func TestMarkingTheOppositeKeepsByChange(t *testing.T) {
	t.Parallel()
	for _, action := range []mods.Action{mods.ActionEnable, mods.ActionRemove, mods.ActionDisable} {
		t.Run(string(action), func(t *testing.T) {
			t.Parallel()
			m, r, _ := withUpdates(t, lithium1)
			if action == mods.ActionDisable {
				must(t, r.mark(action, "lithium.jar"))
			}
			m.renameMod("lithium.jar", "lithium.jar.disabled")
			r.byChange("lithium.jar")
			wantOff := func(want ...string) {
				t.Helper()
				if got := r.d.state.Get().Updates.ByChange; !slices.Equal(got, want) {
					t.Errorf("by change %q, want %q", got, want)
				}
			}
			if action == mods.ActionDisable { // the same again changes nothing
				must(t, r.mark(mods.ActionDisable, "lithium.jar.disabled"))
				r.wantPending("disable lithium.jar")
				_, err := r.DiscardMods(t.Context(), api.DiscardRequest{All: true})
				must(t, err)
			} else {
				must(t, r.mark(action, "lithium.jar.disabled"))
				must(t, r.mark(mods.ActionDisable, "lithium.jar.disabled"))
			}
			r.wantPending()
			wantOff("lithium.jar")
			must(t, r.mark(mods.ActionDisable, "lithium.jar.disabled"))
			r.wantPending()
			wantOff()
		})
	}
}

func TestMayComeBack(t *testing.T) {
	t.Parallel()
	jars := []mods.Jar{{File: "a.jar", SHA512: "a1"}, {File: "a-old.jar.disabled", Disabled: true, SHA512: "a0"}, {File: "b.jar.disabled", Disabled: true, SHA512: "b"}}
	known := map[string]state.KnownMod{"a1": {Project: "A"}, "a0": {Project: "A"}}
	list := []string{"a-old.jar", "b.jar"}
	for want, pending := range map[string]state.PendingChange{
		"b.jar":           {Action: "disable", File: "a.jar", SHA512: "a1"}, // every copy
		"a-old.jar":       {Action: "disable", File: "b.jar.disabled", SHA512: "b"},
		"a-old.jar b.jar": {Action: "disable", File: "c.jar", SHA512: "c"},
	} {
		if got := strings.Join(mayComeBack(list, []state.PendingChange{pending}, jars, known), " "); got != want {
			t.Errorf("%+v: %q, want %q", pending, got, want)
		}
	}
}

// Marking again on a jar that the last look did not see loses nothing of the mod.
func TestMarkingAgainKeepsTheProject(t *testing.T) {
	t.Parallel()
	_, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	r.looked()
	must(t, r.mark(mods.ActionDisable, "lithium.jar"))
	_, err := r.apply(api.ApplyRequest{})
	must(t, err)
	must(t, r.d.state.Update(func(s *state.State) { s.Updates.Known = nil })) // as before the next look
	must(t, r.mark(mods.ActionRemove, "LiTh0002.jar"))
	if p := r.listed().Pending; len(p) != 1 || p[0].Action != "remove" || p[0].Project != "gvQqBUqZ" || p[0].Name != "Lithium" {
		t.Errorf("%+v", p)
	}
}

// The name of a jar that is not UTF-8 changes on its way through JSON.
func TestMarkOfANameThatIsNotText(t *testing.T) {
	t.Parallel()
	jars := []mods.Jar{{File: "caf\xe9\xff.jar", SHA512: "x"}, {File: "good\ufffd.jar", SHA512: "y"}}
	data, err := json.Marshal(installedMods(jars, state.Updates{}))
	must(t, err)
	var listed []api.Mod
	must(t, json.Unmarshal(data, &listed))
	_, err = jarToMark(jars, api.MarkRequest{File: listed[0].File, SHA512: "x"})
	wantKey(t, err, "mods.bad_name")
	_, err = jarToMark(jars, api.MarkRequest{File: jars[0].File, SHA512: "x"})
	wantKey(t, err, "mods.bad_name")
	if j, err := jarToMark(jars, api.MarkRequest{File: listed[1].File, SHA512: "y"}); err != nil || j.SHA512 != "y" {
		t.Errorf("%+v, %v", j, err)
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
	must(t, r.mark(mods.ActionDisable, "lithium.jar"))
	must(t, r.mark(mods.ActionRemove, "own.jar"))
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
	must(t, r.mark(mods.ActionUpdate, "easyauth.jar"))
	_, err := r.ModsPlan(t.Context())
	msgs := api.Messages(err)
	if last := msgs[len(msgs)-1]; len(msgs) < 2 || last.Key != "mods.need_modrinth" || !slices.Equal(last.Args, []string{"EasyAuth"}) {
		t.Errorf("%+v", msgs)
	}
}

// What is marked while a change waits to be noted is of the files that it put in place.
func TestMarksWhileAChangeIsNotNoted(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t)
	m.addMods(map[string][]byte{"new.jar": modrinthtest.FabricJar("lithium", "2"), "off.jar.disabled": modrinthtest.FabricJar("off", "1")})
	sha := r.mod("new.jar").SHA512
	must(t, r.d.state.Update(func(s *state.State) {
		s.Pending = []state.PendingChange{{Action: "remove", File: "old.jar", SHA512: "old", Name: "Lithium", Project: "gvQqBUqZ", At: published}}
		s.Change = &state.Change{ID: "x", Phase: changeStarting, ByChange: []string{"off.jar", "other.jar"},
			Moved: []state.Moved{{File: "old.jar", SHA512: "old", ToFile: "new.jar", ToSHA512: sha}}}
	}))
	read := r.d.state.Get().Change
	must(t, r.mark(mods.ActionDisable, "new.jar"))
	must(t, r.mark(mods.ActionDisable, "off.jar.disabled")) // the change turned it off
	must(t, r.d.confirmChange(read, nil))
	r.wantPending("disable new.jar")
	if got := r.d.state.Get().Updates.ByChange; !slices.Equal(got, []string{"other.jar"}) {
		t.Errorf("by change %q", got)
	}
	must(t, r.d.state.Update(func(s *state.State) { s.Change = nil }))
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
			must(t, r.mark(mods.ActionDisable, "lithium.jar.disabled"))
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
	discard := func() error {
		_, err := r.DiscardMods(t.Context(), api.DiscardRequest{All: true})
		return err
	}
	plan := func() error { _, err := r.ModsPlan(t.Context()); return err }
	for _, name := range []string{opBackup, opStart, opUpdate, opUpgrade, opRestore, opDelete, opSetup} {
		op, err := r.d.ops.begin(name, asker{})
		must(t, err)
		r.listed()
		if name == opBackup || name == opStart {
			must(t, r.mark(mods.ActionDisable, "own.jar"))
			must(t, plan())
			must(t, discard())
		} else {
			wantKey(t, r.mark(mods.ActionDisable, "own.jar"), busyKeys(name)...)
			wantKey(t, discard(), busyKeys(name)...)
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
	_, mark := r.MarkMod(ctx, api.MarkRequest{Action: "disable", File: "a.jar"})
	_, discard := r.DiscardMods(ctx, api.DiscardRequest{All: true})
	_, plan := r.ModsPlan(ctx)
	_, check := r.CheckMod(ctx, "a.jar")
	_, versions := r.ModVersions(ctx, "a.jar")
	for _, err := range []error{list, mark, discard, plan, check, versions} {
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

	must(t, r.mark(mods.ActionUpdate, "easyauth.jar"))
	p = r.modsPlan()
	if p.Backup || len(p.Problems) != 0 {
		t.Errorf("an update: %s", jsonText(p))
	}
	must(t, r.mark(mods.ActionDisable, "lithium.jar"))
	must(t, r.mark(mods.ActionRemove, "blocks.jar"))
	must(t, r.mark(mods.ActionEnable, "off.jar.disabled"))
	p = r.modsPlan()
	if len(p.ID) != 64 || len(p.Pending) != 4 {
		t.Errorf("ID %q, pending %+v", p.ID, p.Pending)
	}
	p.ID, p.Pending = "", nil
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
		Lost:      []string{"blocks"}, Backup: true,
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
	must(t, r.mark(mods.ActionDisable, "own.jar"))
	must(t, r.mark(mods.ActionDisable, "lithium.jar"))
	m.renameMod("lithium.jar", "lithium.jar.disabled")
	p := r.modsPlan()
	if len(p.Done) != 1 || p.Done[0].Name != "lithium" || len(p.Problems) != 0 {
		t.Errorf("one is done: %s", jsonText(p))
	}
	must(t, os.Remove(filepath.Join(m.p.ServerDir, "mods", "own.jar")))
	p = r.modsPlan()
	if len(p.Stale) != 1 || p.Stale[0].File != "own.jar" || p.Stale[0].User != me(t) || p.Stale[0].Why != "gone" ||
		!slices.Equal(problemKeys(p.Problems), []string{"mods.stale"}) {
		t.Errorf("one is gone: %s", jsonText(p))
	}
	_, err := r.DiscardMods(t.Context(), api.DiscardRequest{File: "own.jar", SHA512: p.Stale[0].SHA512})
	must(t, err)
	if p = r.modsPlan(); !slices.Equal(problemKeys(p.Problems), []string{"mods.nothing"}) {
		t.Errorf("all is done: %s", jsonText(p))
	}
}

func TestModsPlanOfAConflict(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t)
	m.addMods(map[string][]byte{"foe.jar.disabled": modrinthtest.Zip(map[string][]byte{
		"fabric.mod.json": []byte(`{"schemaVersion":1,"id":"foe","name":"Foe","version":"1.0.0","breaks":{"own":"*"}}`)})})
	must(t, r.mark(mods.ActionEnable, "foe.jar.disabled"))
	p := r.modsPlan()
	if !reflect.DeepEqual(p.Broken, []api.ModConflict{{Name: "Foe", With: "own", Certain: true}}) || !slices.Equal(problemKeys(p.Problems), []string{"mods.conflict"}) {
		t.Errorf("%s", jsonText(p))
	}
}

func TestModsPlanID(t *testing.T) {
	t.Parallel()
	m, r, s := withUpdates(t, lithium1, lithium2, easyauth1)
	m.world("a")
	must(t, r.mark(mods.ActionUpdate, "lithium.jar"))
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
	must(t, r.d.state.Update(func(s *state.State) { s.Pending[0].User, s.Pending[0].At = "luis", published }))
	same("another person marked it, later", true)
	must(t, r.mark(mods.ActionDisable, "own.jar"))
	same("another change marked", false)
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
	must(t, r.mark(mods.ActionUpdate, "lithium.jar"))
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
	_, err := r.DiscardMods(t.Context(), api.DiscardRequest{All: true})
	must(t, err)
	must(t, r.mark(mods.ActionDisable, "own.jar"))
	if p = r.modsPlan(); len(p.Problems) != 1 || len(p.NoBackup.Problems) != 0 {
		t.Errorf("a jar to turn off needs no room: %s", jsonText(p))
	}
}

// The service itself moves a pending change to the jar that takes the place of its own.
func TestPendingFollowsAnUpdate(t *testing.T) {
	t.Parallel()
	_, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	r.looked()
	must(t, r.mark(mods.ActionRemove, "lithium.jar"))
	must(t, r.mark(mods.ActionDisable, "own.jar"))
	_, err := r.apply(api.ApplyRequest{})
	must(t, err)
	r.wantPending("remove LiTh0002.jar", "disable own.jar")
	if p := r.listed().Pending[0]; p.SHA512 != r.mod("LiTh0002.jar").SHA512 || p.Name != "Lithium" || p.User != me(t) {
		t.Errorf("%+v", p)
	}
	if p := r.modsPlan(); len(p.Removed) != 1 || p.Removed[0].File != "LiTh0002.jar" {
		t.Errorf("%s", jsonText(p))
	}
}

// With two copies of a mod, a removal is only of the file that was marked: when an update
// replaces that one, there is nothing left to delete.
func TestRemovalOfACopyDoesNotFollowAnUpdate(t *testing.T) {
	t.Parallel()
	for name, look := range map[string]bool{"after a look": true, "before any look": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
			m.addMods(map[string][]byte{"lithium-copy.jar": lithium2.Jar})
			if look {
				r.looked()
			}
			must(t, r.mark(mods.ActionRemove, "lithium.jar"))
			_, err := r.apply(api.ApplyRequest{})
			must(t, err)
			r.wantPending("remove lithium.jar")
			if p := r.modsPlan(); len(p.Removed) != 0 || len(p.Done) != 1 && len(p.Stale) != 1 {
				t.Errorf("%s", jsonText(p))
			}
		})
	}
}

// A service that dies once Minecraft has started with a change moves them when it is back.
func TestPendingFollowsAChangeCutShort(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2)
	m.o.findJava = onlyJava25
	m.o.cut = func(step string) bool { return step == "change:started" }
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	must(t, r.mark(mods.ActionRemove, "lithium.jar"))
	r.apply(api.ApplyRequest{})
	r.shutdown()
	m.o.cut = nil
	r = m.boot()
	r.until("running")
	r.wantPending("remove LiTh0002.jar")
}

func TestPendingAfterAnUpgradeAndItsRestore(t *testing.T) {
	t.Parallel()
	m, r, _ := withAllUpdates(t)
	m.world("a")
	m.fakeGame("26.3.1")
	r.looked()
	must(t, r.mark(mods.ActionDisable, "easyauth.jar"))
	must(t, r.mark(mods.ActionRemove, "lithium.jar"))
	must(t, r.mark(mods.ActionRemove, "own.jar"))
	_, err := r.upgrade(api.UpgradeRequest{Version: "26.3.1", Confirm: "26.3.1"})
	must(t, err)
	r.wantPending("disable easyauth.jar.disabled", "remove LiTh0003.jar", "remove own.jar")
	if got := m.state().Get().Updates.ByChange; !slices.Equal(got, []string{"easyauth.jar"}) { // if the mark is discarded, it may come back
		t.Errorf("by change %q", got)
	}
	_, err = r.restore(api.RestoreRequest{Backup: r.beforeChange(), Confirm: "26.3", NoBackup: true})
	must(t, err)
	r.wantPending("disable easyauth.jar", "remove lithium.jar", "remove own.jar")
	for _, p := range r.listed().Pending {
		if p.SHA512 != r.mod(p.File).SHA512 {
			t.Errorf("%+v is not that jar", p)
		}
	}
}

func TestPendingAfterARollback(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2)
	m.o.findJava = onlyJava25
	m.failAfterReplacing("incompatible-mod")
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	must(t, r.mark(mods.ActionRemove, "lithium.jar"))
	before := r.listed().Pending
	_, err := r.apply(api.ApplyRequest{})
	wantKey(t, err, "update.failed", "update.put_back")
	if got := r.listed().Pending; !reflect.DeepEqual(got, before) {
		t.Errorf("%+v, want %+v", got, before)
	}
}

// A restore never moves a change to a jar that may be another copy.
func TestRestoreDoesNotGuessACopy(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t)
	m.world("a")
	id := r.made(api.BackupRequest{}) // own.jar 1
	m.addMods(map[string][]byte{"own.jar": modrinthtest.FabricJar("own", "2"), "own-old.jar": modrinthtest.FabricJar("own", "0")})
	must(t, r.mark(mods.ActionRemove, "own-old.jar"))
	must(t, r.mark(mods.ActionDisable, "own.jar"))
	_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	r.wantPending("remove own-old.jar", "disable own.jar")
	if p := r.listed().Pending[1]; p.SHA512 != r.mod("own.jar").SHA512 {
		t.Error("own.jar has another content now, and its change did not follow")
	}
	if p := r.modsPlan(); len(p.Removed) != 0 || len(p.Off) != 1 {
		t.Errorf("%s", jsonText(p))
	}
}

// Nor does it move a removal between a mod with one copy and the same with two.
func TestRestoreDoesNotMoveARemovalAmongCopies(t *testing.T) {
	t.Parallel()
	one := map[string][]byte{"own.jar": modrinthtest.FabricJar("own", "2")}
	two := map[string][]byte{"own.jar": modrinthtest.FabricJar("own", "3"), "own-old.jar": modrinthtest.FabricJar("own", "0")}
	for name, tt := range map[string]struct{ backup, later map[string][]byte }{"two, then one": {one, two}, "one, then two": {two, one}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, r, _ := withUpdates(t)
			m.world("a")
			m.addMods(tt.backup)
			id := r.made(api.BackupRequest{})
			must(t, os.RemoveAll(filepath.Join(m.p.ServerDir, "mods")))
			m.addMods(tt.later)
			must(t, r.mark(mods.ActionRemove, "own.jar"))
			before := r.listed().Pending
			_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
			must(t, err)
			if got := r.listed().Pending; !reflect.DeepEqual(got, before) {
				t.Errorf("%+v, want %+v", got, before)
			}
			if p := r.modsPlan(); len(p.Removed) != 0 || len(p.Stale) != 1 {
				t.Errorf("%s", jsonText(p))
			}
		})
	}
}

func TestDeleteAndSetupEmptyThePendingChanges(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m)
	r := m.settled()
	mark := func(s *state.State) {
		s.Pending = []state.PendingChange{{Action: "disable", File: "a.jar"}}
		s.Updates.Known = map[string]state.KnownMod{"x": {}}
	}
	must(t, r.d.state.Update(mark))
	_, err := r.deleteServer(api.DeleteRequest{Confirm: "confirm", Now: true})
	must(t, err)
	if s := m.state().Get(); s.Pending != nil || s.Updates.Known != nil {
		t.Errorf("after the deletion: %+v, %+v", s.Pending, s.Updates.Known)
	}
	must(t, r.d.state.Update(mark)) // as if its folder had been deleted by hand
	_, err = r.setup(request())
	must(t, err)
	if s := m.state().Get(); s.Pending != nil {
		t.Errorf("after a setup: %+v", s.Pending)
	}
}

// The list outlives the service, and is saved as JSON that says what it is.
func TestPendingSurvivesARestart(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1)
	must(t, r.mark(mods.ActionDisable, "own.jar"))
	before := r.listed().Pending
	r.shutdown()
	r = m.boot()
	if got := r.listed().Pending; !reflect.DeepEqual(got, before) {
		t.Errorf("%+v, want %+v", got, before)
	}
	data, err := os.ReadFile(filepath.Join(m.p.StateDir, "state.json"))
	must(t, err)
	var saved struct{ Pending []map[string]any }
	must(t, json.Unmarshal(data, &saved))
	if len(saved.Pending) != 1 || saved.Pending[0]["action"] != "disable" || saved.Pending[0]["file"] != "own.jar" {
		t.Errorf("%v", saved.Pending)
	}
}

func TestMovedBy(t *testing.T) {
	t.Parallel()
	jars := []mods.Jar{
		{File: "a.jar", SHA512: "a1"}, {File: "b.jar.disabled", Disabled: true, SHA512: "b1"}, {File: "c.jar.disabled", Disabled: true, SHA512: "c1"},
		{File: "d.jar", SHA512: "d1"}, {File: "e.jar", SHA512: "e1"}, {File: "f.jar.disabled", Disabled: true, SHA512: "f1"},
	}
	plan := mods.Plan{
		Updates: []mods.Update{
			{Jar: "a.jar", To: mods.File{Name: "a2.jar", SHA512: "a2"}},
			{Jar: "b.jar.disabled", To: mods.File{Name: "b2.jar", SHA512: "b2"}, Disabled: true},
			{Jar: "c.jar.disabled", Reenable: true},
			{To: mods.File{Name: "new.jar", SHA512: "n"}, Dependency: true},
		},
		Off: []mods.Off{{File: "d.jar"}},
	}
	var pending []state.PendingChange
	for _, p := range [][2]string{{"a.jar", "a1"}, {"b.jar.disabled", "b1"}, {"c.jar.disabled", "c1"}, {"d.jar", "d1"}, {"e.jar", "e1"}, {"f.jar", "f1"}, {"a.jar", "other"}} {
		pending = append(pending, state.PendingChange{File: p[0], SHA512: p[1]})
	}
	want := []state.Moved{
		{File: "a.jar", SHA512: "a1", ToFile: "a2.jar", ToSHA512: "a2"},
		{File: "b.jar.disabled", SHA512: "b1", ToFile: "b2.jar.disabled", ToSHA512: "b2"},
		{File: "c.jar.disabled", SHA512: "c1", ToFile: "c.jar", ToSHA512: "c1"},
		{File: "d.jar", SHA512: "d1", ToFile: "d.jar.disabled", ToSHA512: "d1"},
		{File: "f.jar", SHA512: "f1", ToFile: "f.jar.disabled", ToSHA512: "f1"}, // renamed by hand before
	}
	if got := movedBy(plan, jars, nil, pending); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v\nwant %+v", got, want)
	}
	// With another copy, by its project, a removal follows a new name and not a new version.
	known := map[string]state.KnownMod{"a1": {Project: "A"}, "e1": {Project: "A"}, "d1": {Project: "D"}, "f1": {Project: "D"}}
	for action, want := range map[mods.Action][]state.Moved{mods.ActionRemove: want[3:4], mods.ActionDisable: {want[0], want[3]}} {
		pending := []state.PendingChange{{Action: string(action), File: "a.jar", SHA512: "a1"}, {Action: string(action), File: "d.jar", SHA512: "d1"}}
		if got := movedBy(plan, jars, known, pending); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v\nwant %+v", action, got, want)
		}
	}
}

// An operation that begins once the folder was read replaces what was read.
func TestMarkWhileAnUpdateBegins(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	var begin atomic.Pointer[func()]
	m.o.now = func() time.Time {
		if f := begin.Swap(nil); f != nil {
			(*f)()
		}
		return time.Now()
	}
	m.modrinth()
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"own.jar": modrinthtest.FabricJar("own", "1")})
	sha, ended := r.mod("own.jar").SHA512, func() {}
	for what, f := range map[string]func(){
		"it goes on": func() {
			op, err := r.d.ops.begin(opUpdate, asker{})
			must(t, err)
			ended = func() { r.d.ops.end(op) }
		},
		"it has ended": func() { r.d.forgotten.Add(1); ended = func() {} },
	} {
		begin.Store(&f)
		_, err := r.MarkMod(t.Context(), api.MarkRequest{Action: "disable", File: "own.jar", SHA512: sha})
		if r.wantPending(); api.First(err).Key != "mods.changed" {
			t.Errorf("%s: %v", what, err)
		}
		ended()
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
