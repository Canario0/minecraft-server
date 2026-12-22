// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"crypto/sha512"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/state"
)

func shaOf(jar []byte) string {
	s := sha512.Sum512(jar)
	return hex.EncodeToString(s[:])
}

// A check of one mod before any look is said as such, whatever it found.
func TestOneCheckedIsListed(t *testing.T) {
	t.Parallel()
	_, r, _ := withUpdates(t, lithium1, easyauth1)
	if r.listed().SomeChecked {
		t.Error("before any check")
	}
	r.checkMod("lithium.jar")
	if l := r.listed(); !l.SomeChecked || !l.Checked.IsZero() {
		t.Errorf("%+v", l)
	}
}

func (r *running) checkMod(file string) api.ModCheck {
	r.t.Helper()
	c, err := r.CheckMod(r.t.Context(), file)
	must(r.t, err)
	return c
}

// The check of one mod saves what it finds of that mod only, and names what its update needs.
func TestCheckModSavesOnlyItsOwn(t *testing.T) {
	t.Parallel()
	m, r, s := withUpdates(t, lithium1, easyauth1)
	r.looked()
	sentinel := state.KnownMod{Project: "aZj58GfX", Name: "Sentinel", Number: "1.0.0"}
	must(t, r.d.state.Update(func(s *state.State) {
		s.Updates.Known[shaOf(easyauth1.Jar)] = sentinel
		s.Updates.Known[shaOf(lithium1.Jar)] = state.KnownMod{Name: "old"}
	}))
	before := m.state().Get().Updates
	needy := lithium2
	needy.Deps = []mods.Dep{{Project: "aZj58GfX", Version: "EaSy0002", Required: true}}
	s.Set(lithium1, needy, easyauth1, easyauth2, luckperms)

	update := state.ModUpdate{File: "lithium.jar", Project: "gvQqBUqZ", Name: "Lithium", From: "0.14.0", To: "0.15.0"}
	want := api.ModCheck{File: "lithium.jar", Name: "Lithium", Update: &update, With: []state.ModUpdate{
		{File: "easyauth.jar", Project: "aZj58GfX", Name: "EasyAuth", From: "1.0.0", To: "2.0.0"},
		{Project: "Vebnzrzj", Name: "LuckPerms", To: "5.4.0", Dependency: true},
	}}
	if got := r.checkMod("lithium.jar"); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %s\nwant %s", jsonText(got), jsonText(want))
	}
	after := m.state().Get().Updates
	// What it names is saved as the look would save it, in its order.
	if !after.Checked.Equal(before.Checked) || !reflect.DeepEqual(after.Found.Mods, []state.ModUpdate{want.With[0], update, want.With[1]}) ||
		!reflect.DeepEqual(after.Found.Unchecked, before.Found.Unchecked) {
		t.Errorf("before %s\nafter  %s", jsonText(before), jsonText(after))
	}
	if k := after.Known; !reflect.DeepEqual(k[shaOf(easyauth1.Jar)], sentinel) || !reflect.DeepEqual(k[shaOf(lithium1.Jar)], state.KnownMod{Project: "gvQqBUqZ", Name: "Lithium", Number: "0.14.0", Games: []string{"26.3"}}) {
		t.Errorf("known %s", jsonText(k))
	}
	if got := r.mod("lithium.jar").Update; !reflect.DeepEqual(got, &update) || r.mod("easyauth.jar").Update == nil {
		t.Errorf("the list says %s", jsonText(got))
	}

	s.Set(lithium1, easyauth1) // the new version is withdrawn
	if got := r.checkMod("lithium.jar"); got.Update != nil || got.With != nil || got.Why != "" {
		t.Errorf("withdrawn: %s", jsonText(got))
	}
	if after := m.state().Get().Updates; !reflect.DeepEqual(after.Found.Mods, want.With) || r.mod("lithium.jar").Update != nil {
		t.Errorf("what was found stays: %s", jsonText(after.Found))
	}
}

// The rules of the look: no test version on a server without them, never a lower
// number, never another game; a jar that Modrinth does not know has no update.
func TestCheckModRules(t *testing.T) {
	t.Parallel()
	beta := modVersion("LiTh0009", "gvQqBUqZ", "Lithium", "0.16.0-beta.1", 5, "26.3")
	beta.Type = "beta"
	m, r, _ := withUpdates(t, lithium1, beta, modVersion("LiTh0010", "gvQqBUqZ", "Lithium", "0.17.0", 6, "26.4"),
		easyauth1, modVersion("EaSy0000", "aZj58GfX", "EasyAuth", "0.9.0", 3, "26.3"))
	m.addMods(map[string][]byte{"off.jar.disabled": modrinthtest.FabricJar("off", "1")})
	for _, tt := range []api.ModCheck{
		{File: "lithium.jar", Name: "Lithium"},
		{File: "easyauth.jar", Name: "EasyAuth", Why: string(mods.OlderVersion)},
		{File: "own.jar", Name: "own", Why: string(mods.NotOnModrinth)},
	} {
		if got := r.checkMod(tt.File); !reflect.DeepEqual(got, tt) {
			t.Errorf("got %s, want %s", jsonText(got), jsonText(tt))
		}
	}
	u := m.state().Get().Updates
	if got := r.checkMod("off.jar.disabled"); got.Why != string(mods.NotOnModrinth) {
		t.Errorf("off: %s", jsonText(got))
	}
	// Saved as the look would: it offers the lower number, and says nothing of a disabled jar.
	want := state.Found{Game: "26.3", Mods: []state.ModUpdate{
		{File: "easyauth.jar", Project: "aZj58GfX", Name: "EasyAuth", From: "1.0.0", To: "0.9.0", Older: true},
	}, Unchecked: []state.Jar{{File: "own.jar", Name: "own", Why: string(mods.NotOnModrinth)}}}
	if !u.Checked.IsZero() || u.Found == nil || !reflect.DeepEqual(*u.Found, want) || u.Known[shaOf(lithium1.Jar)].Project != "gvQqBUqZ" {
		t.Errorf("saved %s", jsonText(u))
	}
	if _, err := r.Updates(t.Context()); err != nil {
		t.Error(err)
	}
}

// The check says what the plan of that update finds wrong.
func TestCheckModConflict(t *testing.T) {
	t.Parallel()
	breaking := lithium2
	breaking.Deps = []mods.Dep{{Project: "aZj58GfX", Incompatible: true}}
	_, r, _ := withUpdates(t, lithium1, breaking, easyauth1)
	got := r.checkMod("lithium.jar")
	if got.Update == nil || len(got.Broken) != 1 || got.Broken[0].Name != "Lithium" || got.Broken[0].With != "EasyAuth" {
		t.Errorf("got %s", jsonText(got))
	}
}

// A look asked for after a change while a check runs is done once the check ends.
func TestLookAfterAChangeWaitsForTheCheck(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	m.o.modrinth = hooked{m.o.modrinth.(*mods.Client), func() {
		once.Do(func() {
			close(started)
			<-release
		})
	}}
	var free sync.Once
	let := func() { free.Do(func() { close(release) }) }
	t.Cleanup(let)
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	checked := make(chan error, 1)
	go func() {
		_, err := r.CheckMod(t.Context(), "lithium.jar")
		checked <- err
	}()
	<-started
	op, err := r.d.ops.begin(opMods, asker{})
	must(t, err)
	r.d.recheck(op)
	r.d.ops.end(op)
	eventually(t, "the look is asked for", r.d.lookAfter.Load)
	let()
	must(t, <-checked)
	eventually(t, "the look is done", func() bool { return !m.state().Get().Updates.Checked.IsZero() })
}

func TestCheckModRefused(t *testing.T) {
	t.Parallel()
	m, r, s := withUpdates(t, lithium1, lithium2)
	ctx := t.Context()
	saved := func() string { return jsonText(m.state().Get().Updates) }
	before := saved()
	for _, file := range []string{"gone.jar", "../mods/lithium.jar", "mods/lithium.jar", ""} {
		_, err := r.CheckMod(ctx, file)
		_, list := r.ModVersions(ctx, file)
		if file == "" {
			wantKey(t, err, "api.bad_request")
			wantKey(t, list, "api.bad_request")
			continue
		}
		wantKey(t, err, "mods.gone")
		wantKey(t, list, "mods.gone")
	}
	for name, keys := range map[string][]string{opRestore: {"daemon.busy_restore"}, opMods: {"daemon.busy_mods", "daemon.busy_until"}, opBackup: nil} {
		op, err := r.d.ops.begin(name, asker{})
		must(t, err)
		_, check := r.CheckMod(ctx, "lithium.jar")
		_, list := r.ModVersions(ctx, "lithium.jar")
		must(t, list)
		wantKey(t, check, keys...)
		if check == nil {
			must(t, r.d.state.Update(func(s *state.State) { s.Updates.Found, s.Updates.Known = nil, nil }))
		}
		r.d.ops.end(op)
	}
	r.d.checkMu.Lock()
	_, err := r.CheckMod(ctx, "lithium.jar")
	r.d.checkMu.Unlock()
	wantKey(t, err, "update.checking")

	s.Fail(503)
	_, err = r.CheckMod(ctx, "lithium.jar")
	wantKey(t, err, "fetch.http_status")
	_, err = r.ModVersions(ctx, "lithium.jar")
	wantKey(t, err, "fetch.http_status")
	s.Fail(0)
	if after := saved(); after != before {
		t.Errorf("saved %s\nwas   %s", after, before)
	}
}

// What a check finds is not saved if a change of the server's files began during it.
func TestChangeDuringTheCheckOfAMod(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2)
	var d atomic.Pointer[daemon]
	var op atomic.Pointer[operation]
	m.o.modrinth = hooked{m.o.modrinth.(*mods.Client), func() {
		o, err := d.Load().ops.begin(opRestore, asker{})
		must(t, err)
		op.Store(o)
	}}
	r := m.stoppedServer()
	d.Store(r.d)
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	_, err := r.CheckMod(t.Context(), "lithium.jar")
	wantKey(t, err, "daemon.busy_restore")
	if o := op.Load(); o != nil {
		r.d.ops.end(o)
	}
	if u := m.state().Get().Updates; u.Found != nil || u.Known != nil {
		t.Errorf("saved %s", jsonText(u))
	}
}

func TestModVersions(t *testing.T) {
	t.Parallel()
	v := func(id, number, kind string, days int, games ...string) modrinthtest.Version {
		out := modVersion(id, "gvQqBUqZ", "Lithium", number, days, games...)
		out.Type = kind
		return out
	}
	quilt := v("LiTh0041", "0.16.1", "release", 5, "26.4")
	quilt.Loaders = []string{"quilt"}
	m, r, s := withUpdates(t, lithium1, easyauth1, v("LiTh0040", "0.16.0-beta.1", "beta", 4, "26.4"), quilt,
		v("LiTh0030", "0.15.0-beta.1", "beta", 3, "26.3"), v("LiTh0020", "0.13.0", "release", -1, "26.2", "1.20.1"))
	m.down.offer("26.4")
	ranged := modrinthtest.Zip(map[string][]byte{"fabric.mod.json": []byte(`{"schemaVersion":1,"id":"ranged","name":"ranged","version":"1","depends":{"minecraft":">=26.3"}}`)})
	odd := modrinthtest.Zip(map[string][]byte{"fabric.mod.json": []byte(`{"schemaVersion":1,"id":"odd","name":"odd","version":"1","depends":{"minecraft":">=26.3\u001b[2J"}}`)})
	m.addMods(map[string][]byte{"ranged.jar": ranged, "odd.jar": odd})
	ctx := t.Context()

	got, err := r.ModVersions(ctx, "lithium.jar")
	must(t, err)
	want := api.ModVersions{File: "lithium.jar", Name: "lithium", Games: []api.GameSupport{
		{Game: "26.4", Version: "0.16.0-beta.1", Beta: true}, {Game: "26.3", Version: "0.14.0", Installed: true},
		{Game: "26.2", Version: "0.13.0"}, {Game: "1.20.1", Version: "0.13.0"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %s\nwant %s", jsonText(got), jsonText(want))
	}
	if !slices.ContainsFunc(s.Hits(), func(h string) bool {
		return h == "GET /v2/project/gvQqBUqZ/version?include_changelog=false&loaders=%5B%22fabric%22%5D"
	}) {
		t.Errorf("hits %q", s.Hits())
	}

	// Before a look, Modrinth is asked whether it knows the jar; after it, nobody is.
	for _, looked := range []bool{false, true} {
		if looked {
			r.looked()
		}
		hits := len(s.Hits())
		for _, tt := range []api.ModVersions{{File: "ranged.jar", Name: "ranged", Own: true, Declared: ">=26.3"}, {File: "own.jar", Name: "own", Own: true}, {File: "odd.jar", Name: "odd", Own: true}} {
			if got, err := r.ModVersions(ctx, tt.File); err != nil || !reflect.DeepEqual(got, tt) {
				t.Errorf("looked %v: got %s, %v; want %s", looked, jsonText(got), err, jsonText(tt))
			}
		}
		if asked := len(s.Hits()) - hits; asked != map[bool]int{false: 3, true: 0}[looked] {
			t.Errorf("looked %v: %d requests: %q", looked, asked, s.Hits()[hits:])
		}
	}
	if u := m.state().Get().Updates; !reflect.DeepEqual(u.Known[shaOf(ranged)], state.KnownMod{}) {
		t.Errorf("known %s", jsonText(u.Known))
	}
}

// Without the loader's list, the games go by their own numbers, and it is said.
func TestModVersionsWithoutTheLoadersList(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, modVersion("LiTh0020", "gvQqBUqZ", "Lithium", "0.13.0", -1, "1.20.1", "26.2"))
	m.down.broken.Store(true)
	got, err := r.ModVersions(t.Context(), "lithium.jar")
	want := api.ModVersions{File: "lithium.jar", Name: "lithium", OwnOrder: true, Games: []api.GameSupport{
		{Game: "26.3", Version: "0.14.0", Installed: true}, {Game: "26.2", Version: "0.13.0"}, {Game: "1.20.1", Version: "0.13.0"},
	}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %s, %v\nwant %s", jsonText(got), err, jsonText(want))
	}
}

// A plugin's api-version is that version or later.
func TestPluginVersions(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth()
	m.installPaper()
	m.saveState(stoppedNow(t))
	r := m.boot()
	dir := filepath.Join(m.p.ServerDir, "plugins")
	must(t, os.MkdirAll(dir, 0o755))
	yml := strings.Join([]string{"name: Tab", "version: 1", "main: x.Tab", "api-version: '26.3'"}, "\n")
	must(t, os.WriteFile(filepath.Join(dir, "tab.jar"), modrinthtest.Zip(map[string][]byte{"plugin.yml": []byte(yml)}), 0o644))
	got, err := r.ModVersions(t.Context(), "tab.jar")
	if want := (api.ModVersions{File: "tab.jar", Name: "Tab", Own: true, Declared: "26.3", OrLater: true}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %s, %v; want %s", jsonText(got), err, jsonText(want))
	}
}

// A look refused by an operation in progress still owes the look after a change.
func TestRefusedLookKeepsTheLookAfter(t *testing.T) {
	t.Parallel()
	_, r, _ := withUpdates(t, lithium1)
	r.d.lookAfter.Store(true)
	op, err := r.d.ops.begin(opMods, asker{})
	must(t, err)
	wantKey(t, r.d.checkUpdates(t.Context()), "daemon.busy_mods", "daemon.busy_until")
	r.d.ops.end(op)
	if !r.d.lookAfter.Load() {
		t.Error("the look after the change is forgotten")
	}
}

// A disabled mod is checked as any other; one that a change turned off is enabled by Updates.
func TestCheckDisabledModOnModrinth(t *testing.T) {
	t.Parallel()
	for _, byChange := range []bool{false, true} {
		m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
		m.renameMod("lithium.jar", "lithium.jar.disabled")
		if byChange {
			r.byChange("lithium.jar")
		}
		if got := r.checkMod("lithium.jar.disabled"); got.Update == nil || !got.Update.Disabled || got.Update.To != "0.15.0" {
			t.Errorf("by change %v: check %s", byChange, jsonText(got))
		}
		saved := r.mod("lithium.jar.disabled").Update
		if saved == nil || saved.Reenable != byChange {
			t.Errorf("by change %v: saved %s", byChange, jsonText(saved))
		}
		if !byChange {
			continue
		}
		p, err := r.UpdatePlan(t.Context())
		must(t, err)
		if !slices.ContainsFunc(p.Mods, func(u state.ModUpdate) bool { return u.File == "lithium.jar.disabled" && u.Reenable }) {
			t.Errorf("update plan %s", jsonText(p.Mods))
		}
	}
}
