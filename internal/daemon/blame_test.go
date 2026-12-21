package daemon

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mcout"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// A culprit is a jar by its id, its name or its file, the active copies first; each jar once.
func TestBlameJars(t *testing.T) {
	jars := []mods.Jar{
		{File: "a.jar", SHA512: "1", Meta: mods.Meta{ID: "a", Name: "Alpha"}},
		{File: "a-old.jar.disabled", Disabled: true, SHA512: "2", Meta: mods.Meta{ID: "a", Name: "Alpha"}},
		{File: "b.jar.disabled", Disabled: true, SHA512: "3", Meta: mods.Meta{ID: "b", Name: "Beta"}},
		{File: "Shop.jar", SHA512: "4", Meta: mods.Meta{ID: "Shop", Name: "Shop"}},
	}
	known := map[string]state.KnownMod{"1": {Name: "Alpha on Modrinth"}}
	got := blame([]mcout.Culprit{
		{ID: "a", Reason: mcout.Needs, Other: "x\x1b[31m"},
		{ID: "b", Reason: mcout.Crashed},
		{Name: "Shop", Reason: mcout.Needs, Other: "Vault"},
		{File: "Shop.jar", Reason: mcout.NotLoaded},
		{ID: "c", Reason: mcout.Crashed},
		{Name: "a", Reason: mcout.Crashed},
	}, jars, known)
	want := []state.Blamed{
		{File: "a.jar", SHA512: "1", Name: "Alpha on Modrinth", Reason: mcout.Needs, Other: "x"},
		{File: "b.jar.disabled", SHA512: "3", Name: "Beta", Reason: mcout.Crashed},
		{File: "Shop.jar", SHA512: "4", Name: "Shop", Reason: mcout.Needs, Other: "Vault"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	st := state.State{Pending: []state.PendingChange{{Action: "update", File: "Shop.jar", SHA512: "4"}}}
	offers := func(list []state.Blamed) (on []bool) {
		for _, b := range list {
			on = append(on, b.Offer)
		}
		return on
	}
	if got := offers(offered(got, jars, st)); !slices.Equal(got, []bool{true, false, false}) {
		t.Errorf("offers %v", got)
	}
	st.Pending[0].File = "a.jar"
	st.Pending[0].SHA512 = "1"
	if got := offers(stillOffered(offered(got, jars[1:], state.State{}), st.Pending)); !slices.Equal(got, []bool{false, false, true}) {
		t.Errorf("offers %v", got)
	}
}

// fooJar is the mod that the fake Minecraft blames in incompatible-mod and mod-crash.
var fooJar = modrinthtest.FabricJar("foo", "1")

// A change to mods that does not start names the mod that the log blames, and offers to turn it
// off until it is marked; the status forgets it once Minecraft starts again, the list once a
// change works.
func TestFailedModsNameTheMod(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "incompatible-mod", true, false)
	m.addMods(map[string][]byte{"foo.jar": fooJar})
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.put_back", "mods.blamed")
	want := []state.Blamed{{File: "foo.jar", SHA512: r.mod("foo.jar").SHA512, Name: "foo", Reason: mcout.Needs, Other: "fabric-api (version 0.100 or later)", Offer: true}}
	if got := r.status(); !reflect.DeepEqual(got.Blamed, want) || got.BlamedNote.Key != "mods.blamed_undone" {
		t.Errorf("status %+v %+v", got.Blamed, got.BlamedNote)
	}
	if got := r.listed().LastFailure.Blamed; !reflect.DeepEqual(got, want) {
		t.Errorf("list %+v", got)
	}
	must(t, r.mark(mods.ActionDisable, "foo.jar"))
	want[0].Offer = false
	if got, listed := r.status().Blamed, r.listed().LastFailure.Blamed; !reflect.DeepEqual(got, want) || !reflect.DeepEqual(listed, want) {
		t.Errorf("after the mark %+v, %+v", got, listed)
	}
	must(t, r.Restart(t.Context(), api.StopOptions{Now: true}))
	r.until("running")
	eventually(t, "the status forgets it", func() bool { return r.status().Blamed == nil })
	_, err = r.DiscardMods(t.Context(), api.DiscardRequest{File: "foo.jar", SHA512: want[0].SHA512})
	must(t, err)
	if got := r.listed().LastFailure.Blamed; len(got) != 1 || !got[0].Offer {
		t.Errorf("the list forgot it, or does not offer it again: %+v", got)
	}
	must(t, os.Remove(filepath.Join(m.p.ServerDir, "mods", "foo.jar")))
	if got := r.listed().LastFailure.Blamed; len(got) != 1 || got[0].Offer {
		t.Errorf("offered once gone: %+v", got)
	}
}

// When the jars of before do not start either, the status names those that were tried,
// whenever the failure of the others is heard; an undo that is stuck names none.
func TestBothSetsFail(t *testing.T) {
	t.Parallel()
	var m *machine
	m = markable(t, func(step string) bool {
		env := filepath.Join(m.p.ServerDir, "fake.env")
		switch step {
		case "change:replaced":
			must(t, os.WriteFile(env, []byte("FAKE_MODE=mod-crash\n"), 0o644))
		case "change:restoring:1":
			must(t, os.WriteFile(env, []byte("FAKE_MODE=incompatible-mod\n"), 0o644))
		}
		return false
	})
	r := m.stoppedServer()
	allMarked(t, m, r)
	m.addMods(map[string][]byte{"foo.jar": fooJar})
	must(t, r.Start(t.Context()))
	before := time.Now()
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.put_back", "supervisor.mods", "mods.stays_stopped", "mods.blamed")
	must(t, r.d.sup.WaitForHook(t.Context()))
	r.d.noteStart(supervisor.Snapshot{Phase: supervisor.Failed, Since: before}) // heard late
	if got := r.status(); len(got.Blamed) != 1 || got.Blamed[0].Reason != mcout.Crashed || got.BlamedNote.Key != "mods.blamed_back" {
		t.Errorf("status %+v %+v", got.Blamed, got.BlamedNote)
	}
}

func TestStuckUndoNamesNone(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "incompatible-mod", true, false)
	m.addMods(map[string][]byte{"foo.jar": fooJar})
	cut := r.d.o.cut
	r.d.o.cut = func(step string) bool {
		if step == "change:replaced" {
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mods", "gone.jar"), []byte("mine"), 0o644))
		}
		return cut(step)
	}
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.stuck")
	if got := r.status().Blamed; got != nil {
		t.Errorf("status %+v", got)
	}
}

// A text that is not there is left out, and the format still has its arguments.
func TestBlamedText(t *testing.T) {
	got := i18n.New("en").M(i18n.Message{Key: "mods.blamed", Args: []string{blamedText([]state.Blamed{
		{Name: "a", Reason: mcout.Needs}, {Name: "b", Reason: mcout.Breaks, Other: "c"}, {Name: "d", Reason: mcout.Crashed},
	})}})
	if want := "the end of the log of Minecraft says: a needs another mod; b does not work with c; d failed as it started"; got != want {
		t.Errorf("got %q", got)
	}
	if got := blame([]mcout.Culprit{{ID: "a", Reason: mcout.Java, Other: "\x1b[2J"}}, []mods.Jar{{File: "a.jar", Meta: mods.Meta{ID: "a"}}}, nil); got[0].Other != "" {
		t.Errorf("other %q", got[0].Other)
	}
}

// An ordinary start that fails names the mod too, after the crashes of its tries.
func TestFailedStartNamesTheMod(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.restartDelay = time.Millisecond
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"foo.jar": fooJar, "other.jar": modrinthtest.FabricJar("other", "1")})
	env := filepath.Join(m.p.ServerDir, "fake.env")
	must(t, os.WriteFile(env, []byte("FAKE_MODE=mod-crash\n"), 0o644))
	if err := r.Start(t.Context()); err == nil {
		t.Fatal("it started")
	}
	want := []state.Blamed{{File: "foo.jar", SHA512: r.mod("foo.jar").SHA512, Name: "foo", Reason: mcout.Crashed, Offer: true}}
	eventually(t, "the status names it", func() bool {
		st := r.status()
		return reflect.DeepEqual(st.Blamed, want) && st.BlamedNote.Key == "mods.blamed_start"
	})
	must(t, os.Remove(env))
	must(t, r.Start(t.Context()))
	eventually(t, "the status forgets it", func() bool { return r.status().Blamed == nil })
}

// An ordinary start that fails while a change downloads, or waits to be settled, is named; one
// of a change that blames its own start is left to it.
func TestFailedStartDuringAChange(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.restartDelay = time.Millisecond
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"foo.jar": fooJar})
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte("FAKE_MODE=mod-crash\n"), 0o644))
	if err := r.Start(t.Context()); err == nil {
		t.Fatal("it started")
	}
	must(t, r.d.sup.WaitForHook(t.Context()))
	for phase, named := range map[string]bool{
		changePreparing: true, changeConfirmed: true, changeReplacing: false, changeStarting: false, changeRestoring: false, changeStuck: false,
	} {
		r.d.lastBlamed.Store(nil)
		must(t, r.d.state.Update(func(s *state.State) { s.Change = &state.Change{ID: "x", Kind: opMods, Phase: phase} }))
		r.d.noteStart(supervisor.Snapshot{Phase: supervisor.Failed, Since: time.Now()})
		if got := r.status().Blamed != nil; got != named {
			t.Errorf("%s: named %v", phase, got)
		}
	}
	must(t, r.d.state.Update(func(s *state.State) { s.Change = nil }))
}

// A change of version that does not start names the mod as well.
func TestFailedUpgradeNamesTheMod(t *testing.T) {
	t.Parallel()
	m, r := failingUpgrade(t, "incompatible-mod")
	m.addMods(map[string][]byte{"foo.jar": fooJar})
	_, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
	wantKey(t, err, "update.failed", "update.put_back", "mods.blamed")
	if got := r.status(); len(got.Blamed) != 1 || got.Blamed[0].File != "foo.jar" || got.Blamed[0].Reason != mcout.Needs || !got.Blamed[0].Offer ||
		got.BlamedNote.Key != "update.blamed_undone" {
		t.Errorf("status %+v %+v", got.Blamed, got.BlamedNote)
	}
}

// Paper starts without a plugin, turned on by the change, that it cannot load: the change stays,
// and the answer and the status name it, and offer to turn it off.
func TestPluginNotLoaded(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth()
	m.installPaper()
	m.saveState(stoppedNow(t))
	dir := filepath.Join(m.p.ServerDir, "plugins")
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "shop.jar.disabled"), modrinthtest.PluginJar("Shop", "1"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "tab.jar"), modrinthtest.PluginJar("Tab", "1"), 0o644))
	m.o.cut = func(step string) bool {
		if step == "change:replaced" {
			f, err := os.OpenFile(filepath.Join(m.p.ServerDir, "fake.env"), os.O_APPEND|os.O_WRONLY, 0)
			must(t, err)
			defer f.Close()
			_, err = f.WriteString("FAKE_MODE=plugin-not-loaded\n")
			must(t, err)
		}
		return false
	}
	r := m.boot()
	r.until("stopped")
	must(t, r.mark(mods.ActionDisable, "tab.jar"))
	must(t, r.mark(mods.ActionEnable, "shop.jar.disabled"))
	ps, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if !slices.ContainsFunc(ps, func(p api.Progress) bool { return p.Warning.Key == "mods.started_blamed" }) {
		t.Errorf("progress %s", steps(ps))
	}
	want := []state.Blamed{{File: "shop.jar", SHA512: r.mod("shop.jar").SHA512, Name: "Shop", Reason: mcout.Needs, Other: "Vault", Offer: true}}
	if got := r.status(); !reflect.DeepEqual(got.Blamed, want) || got.BlamedNote.Key != "mods.started_blamed" {
		t.Errorf("status %+v %+v", got.Blamed, got.BlamedNote)
	}
	if _, err := os.Stat(filepath.Join(dir, "tab.jar.disabled")); err != nil {
		t.Errorf("the change did not stay: %v", err)
	}
}
