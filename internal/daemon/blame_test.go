// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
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
	offers := func(list []state.Blamed) (on []bool) {
		for _, b := range list {
			on = append(on, b.Offer)
		}
		return on
	}
	if got := offers(offered(got, jars)); !slices.Equal(got, []bool{true, false, true}) {
		t.Errorf("offers %v", got)
	}
	if got := offers(offered(got, jars[1:])); !slices.Equal(got, []bool{false, false, true}) {
		t.Errorf("offers %v", got)
	}
}

// fooJar is the mod that the fake Minecraft blames in incompatible-mod and mod-crash.
var fooJar = modrinthtest.FabricJar("foo", "1")

// A change to mods that does not start names the mod that the log blames, and offers to turn it
// off while it is there; both forget it once Minecraft starts again.
func TestFailedModsNameTheMod(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "incompatible-mod", true)
	m.addMods(map[string][]byte{"foo.jar": fooJar})
	ps, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "mods.blamed_failed", "mods.backup_made")
	if strings.Contains(steps(ps), "update.log_tail") { // the culprit says enough; mcsctl logs has the rest
		t.Errorf("the end of the log: %s", steps(ps))
	}
	want := []state.Blamed{{File: "foo.jar", SHA512: r.mod("foo.jar").SHA512, Name: "foo", Reason: mcout.Needs, Other: "fabric-api", Versions: "version 0.100 or later", Offer: true}}
	if got := r.status(); !reflect.DeepEqual(got.Blamed, want) || got.BlamedNote.Key != "" {
		t.Errorf("status %+v %+v", got.Blamed, got.BlamedNote)
	}
	f := r.listed().LastFailure
	if !reflect.DeepEqual(f.Blamed, want) || len(f.Reason) == 0 || f.Reason[0].Key != "mods.blamed_failed" ||
		slices.ContainsFunc(f.Reason, func(m i18n.Message) bool { return m.Key == "update.failed" }) { // the culprit, not what the loader said
		t.Errorf("list %+v", f)
	}
	must(t, os.Remove(filepath.Join(m.p.ServerDir, "mods", "foo.jar")))
	if got := r.listed().LastFailure.Blamed; len(got) != 1 || got[0].Offer {
		t.Errorf("offered once gone: %+v", got)
	}
	must(t, os.Remove(filepath.Join(m.p.ServerDir, "fake.env")))
	must(t, r.Start(t.Context()))
	eventually(t, "both forget it", func() bool { return r.status().Blamed == nil && r.listed().LastFailure == nil })
}

// The status of a service that heard a change fail names its culprit once, in one warning.
func TestStatusNamesTheCulpritOnce(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "incompatible-mod", true)
	m.addMods(map[string][]byte{"foo.jar": fooJar})
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "mods.blamed_failed", "mods.backup_made")
	st, en := r.status(), i18n.New("en")
	said := en.M(st.BlamedNote)
	for _, w := range st.Warnings {
		said += "\n" + en.M(w)
	}
	if len(st.Blamed) != 1 || !hasWarning(st, "mods.blamed_failed") || hasWarning(st, "mods.down") || st.BlamedNote.Key != "" ||
		strings.Count(said, en.M(st.Blamed[0].Message())) != 1 {
		t.Errorf("status %+v:\n%s", st.Blamed, said)
	}
}

// A start by hand that fails again after a failed change is named in the same one warning,
// with what its own log blames.
func TestStatusNamesTheLatestCulpritOnce(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "incompatible-mod", true)
	m.addMods(map[string][]byte{"foo.jar": fooJar})
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "mods.blamed_failed", "mods.backup_made")
	must(t, r.d.state.Update(func(s *state.State) { s.ModsFailed.Blamed[0].Name = "older" }))
	if err := r.Start(t.Context()); err == nil {
		t.Fatal("it started")
	}
	eventually(t, "the note of the start", func() bool {
		b := r.d.lastBlamed.Load()
		return b != nil && b.note.Key == "mods.blamed_start"
	})
	st, en := r.status(), i18n.New("en")
	said := en.M(st.BlamedNote)
	for _, w := range st.Warnings {
		said += "\n" + en.M(w)
	}
	if !hasWarning(st, "mods.blamed_failed") || st.BlamedNote.Key != "" || strings.Count(said, "foo needs fabric-api") != 1 || strings.Contains(said, "older") {
		t.Errorf("status:\n%s", said)
	}
}

// A later change that fails blaming nobody is not said with the culprit of an earlier start: the
// status keeps the reason of the loader, the only clue, and offers nothing to disable.
func TestStatusForgetsAnOlderCulprit(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "incompatible-mod", false)
	m.addMods(map[string][]byte{"foo.jar": fooJar})
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "mods.blamed_failed", "mods.backup_made")
	r.d.o.cut = func(step string) bool {
		if step == "change:replaced" {
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte("FAKE_MODE=crash-early\nFAKE_DELAY=1h\n"), 0o644))
		}
		return false
	}
	r.asked = nil
	r.mark(mods.ActionDisable, "foo.jar")
	_, err = r.applyMods(api.ApplyModsRequest{Plan: r.modsPlan().ID})
	wantKey(t, err, "update.failed", "mods.backup_made", "mods.stays_stopped")
	st, en := r.status(), i18n.New("en")
	said := en.M(st.BlamedNote)
	for _, w := range st.Warnings {
		said += "\n" + en.M(w)
	}
	if !hasWarning(st, "mods.down") || hasWarning(st, "mods.blamed_failed") || st.BlamedNote.Key != "" || st.Blamed != nil ||
		strings.Contains(said, "foo") || !strings.Contains(said, "the change failed") {
		t.Errorf("status %+v:\n%s", st.Blamed, said)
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
	r.mark(mods.ActionDisable, "tab.jar")
	r.mark(mods.ActionEnable, "shop.jar.disabled")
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
