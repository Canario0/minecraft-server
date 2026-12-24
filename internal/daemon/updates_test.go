// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/state"
)

var published = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// modVersion is a version of a Fabric mod on the fake Modrinth, published days after published.
func modVersion(id, project, title, number string, days int, games ...string) modrinthtest.Version {
	return modrinthtest.Version{
		ID: id, Project: project, Title: title, Number: number, Published: published.AddDate(0, 0, days),
		Games: games, Loaders: []string{"fabric"}, Jar: modrinthtest.FabricJar(strings.ToLower(title), number),
	}
}

var (
	lithium1  = modVersion("LiTh0001", "gvQqBUqZ", "Lithium", "0.14.0", 0, "26.3")
	lithium2  = modVersion("LiTh0002", "gvQqBUqZ", "Lithium", "0.15.0", 1, "26.3")
	lithium3  = modVersion("LiTh0003", "gvQqBUqZ", "Lithium", "0.15.1", 2, "26.3.1")
	easyauth1 = modVersion("EaSy0001", "aZj58GfX", "EasyAuth", "1.0.0", 0, "26.3")
	easyauth2 = func() modrinthtest.Version {
		v := modVersion("EaSy0002", "aZj58GfX", "EasyAuth", "2.0.0", 1, "26.3")
		v.Deps = []mods.Dep{{Project: "Vebnzrzj", Required: true}}
		return v
	}()
	luckperms = modVersion("LuCk0001", "Vebnzrzj", "LuckPerms", "5.4.0", 1, "26.3", "26.3.1")
)

// addMods puts the jars of versions in the mods folder, as file names.
func (m *machine) addMods(jars map[string][]byte) {
	m.t.Helper()
	dir := filepath.Join(m.p.ServerDir, "mods")
	must(m.t, os.MkdirAll(dir, 0o755))
	for name, data := range jars {
		must(m.t, os.WriteFile(filepath.Join(dir, name), data, 0o644))
	}
}

// withUpdates is a stopped Fabric 26.3 server with loader 0.20.1 and the mods
// lithium, easyauth and own.jar, for which Modrinth has versions, on a machine with Java 25.
func withUpdates(t *testing.T, versions ...modrinthtest.Version) (*machine, *running, *modrinthtest.Server) {
	m := newMachine(t)
	s := m.modrinth(versions...)
	m.o.findJava = onlyJava25
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar, "own.jar": modrinthtest.FabricJar("own", "1")})
	return m, r, s
}

func TestCheckFindsUpdates(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, lithium3, easyauth1, easyauth2, luckperms)
	m.down.newLoader.Store(true)
	m.down.offer("26.3.1")

	u, err := r.CheckUpdates(t.Context())
	must(t, err)
	own := state.Jar{File: "own.jar", Name: "own", Why: string(mods.NotOnModrinth)}
	want := state.Found{
		Game: "26.3",
		Mods: []state.ModUpdate{
			{File: "easyauth.jar", Project: "aZj58GfX", Name: "EasyAuth", From: "1.0.0", To: "2.0.0"},
			{File: "lithium.jar", Project: "gvQqBUqZ", Name: "Lithium", From: "0.14.0", To: "0.15.0"},
			{Project: "Vebnzrzj", Name: "LuckPerms", To: "5.4.0", Dependency: true},
		},
		Loader: &state.Step{From: "0.20.1", To: "0.20.2"},
		Hotfix: &state.Hotfix{
			Version:   "26.3.1",
			Missing:   []state.Jar{{File: "easyauth.jar", Name: "EasyAuth", Why: string(mods.NoVersion)}},
			Unchecked: []state.Jar{own},
		},
		Unchecked: []state.Jar{own},
	}
	if u.Found == nil || !reflect.DeepEqual(*u.Found, want) {
		t.Fatalf("found %s\nwant  %s", jsonText(u.Found), jsonText(want))
	}
	if u.Checked.IsZero() || u.Problem != nil || u.Window != "04:00-06:00" || u.AutoMods {
		t.Errorf("updates %+v", u)
	}
	if saved := m.state().Get().Updates; saved.Found == nil || !reflect.DeepEqual(*saved.Found, want) || !saved.Checked.Equal(u.Checked) {
		t.Errorf("saved %s", jsonText(saved))
	}
	brief := r.status().Updates
	if brief == nil || brief.Mods != 3 || brief.Loader != "0.20.2" || brief.Hotfix != "26.3.1" || !brief.Checked.Equal(u.Checked) {
		t.Errorf("status says %+v", brief)
	}
	if again, err := r.Updates(t.Context()); err != nil || !reflect.DeepEqual(again.Found, u.Found) {
		t.Errorf("Updates gives %+v, %v", again, err)
	}
}

func jsonText(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

// A mod whose newest version is only for a newer game, which the loaders offer, has
// no update: the game never changes by itself.
func TestNewerGameIsNotAnUpdate(t *testing.T) {
	t.Parallel()
	lithium4 := modVersion("LiTh0004", "gvQqBUqZ", "Lithium", "0.16.0", 3, "26.4")
	m := newMachine(t)
	m.down.offer("26.4")
	m.modrinth(lithium1, lithium4)
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})

	u, err := r.CheckUpdates(t.Context())
	must(t, err)
	if u.Found == nil || u.Found.Game != "26.3" || u.Found.Mods != nil || u.Found.Hotfix != nil || u.Found.Loader != nil || u.Found.Unchecked != nil {
		t.Errorf("found %s", jsonText(u.Found))
	}

	// Modrinth itself answers the question for 26.3 with the version for 26.4.
	m2 := newMachine(t)
	var fake http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/version_files/update" {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(strings.NewReader(strings.ReplaceAll(string(body), `"26.3"`, `"26.4"`)))
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	fake = modrinthtest.Handler(func() []modrinthtest.Version { return []modrinthtest.Version{lithium1, lithium4} }, srv.URL)
	c := mods.NewClient("test")
	c.API = srv.URL + "/v2"
	m2.o.modrinth = c
	r2 := m2.stoppedServer()
	m2.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	u, err = r2.CheckUpdates(t.Context())
	must(t, err)
	if u.Found == nil || u.Found.Mods != nil || u.Found.Unchecked != nil {
		t.Errorf("a version for 26.4 is offered for 26.3: %s", jsonText(u.Found))
	}
}

func TestCheckFailureIsShown(t *testing.T) {
	t.Parallel()
	_, r, s := withUpdates(t, lithium1, lithium2)
	before, err := r.CheckUpdates(t.Context())
	must(t, err)

	s.Fail(http.StatusServiceUnavailable)
	_, err = r.CheckUpdates(t.Context())
	wantKey(t, err, "fetch.http_status")
	u, err := r.Updates(t.Context())
	must(t, err)
	if len(u.Problem) == 0 || u.Problem[0].Key != "fetch.http_status" {
		t.Errorf("problem %v", u.Problem)
	}
	if !reflect.DeepEqual(u.Found, before.Found) || !u.Checked.Equal(before.Checked) {
		t.Errorf("found %s, want what was found before: %s", jsonText(u.Found), jsonText(before.Found))
	}

	s.Fail(0)
	u, err = r.CheckUpdates(t.Context())
	must(t, err)
	if u.Problem != nil {
		t.Errorf("the problem stays: %v", u.Problem)
	}
}

// A required dependency that cannot be had is named, and the mod that needs it waits.
func TestMissingDependencyIsNamed(t *testing.T) {
	t.Parallel()
	_, r, _ := withUpdates(t, lithium1, easyauth1, easyauth2, modVersion("LuCk0002", "Vebnzrzj", "LuckPerms", "5.5.0", 1, "26.4"))
	u, err := r.CheckUpdates(t.Context())
	must(t, err)
	want := []state.Jar{
		{File: "easyauth.jar", Name: "EasyAuth", Why: string(mods.MissingDependency), Needs: "LuckPerms"},
		{File: "own.jar", Name: "own", Why: string(mods.NotOnModrinth)},
	}
	if u.Found == nil || u.Found.Mods != nil || !reflect.DeepEqual(u.Found.Unchecked, want) {
		t.Errorf("found %s", jsonText(u.Found))
	}
}

// Only the first mods.MaxJars jars are looked at, and that is said.
func TestManyJarsAreSaid(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth()
	r := m.stoppedServer()
	jars := map[string][]byte{}
	for i := range mods.MaxJars {
		jars[fmt.Sprintf("j%03d.jar", i)] = []byte{byte(i), byte(i >> 8)}
	}
	m.addMods(jars)
	u, err := r.CheckUpdates(t.Context())
	must(t, err)
	if u.Found == nil || u.Found.Cut || len(u.Found.Unchecked) != mods.MaxJars {
		t.Errorf("with %d jars: found %d unchecked, cut %v", mods.MaxJars, len(u.Found.Unchecked), u.Found.Cut)
	}
	m.addMods(map[string][]byte{"j500.jar": []byte("one more")})
	u, err = r.CheckUpdates(t.Context())
	must(t, err)
	if u.Found == nil || !u.Found.Cut || len(u.Found.Unchecked) != mods.MaxJars {
		t.Errorf("found %d unchecked, cut %v", len(u.Found.Unchecked), u.Found.Cut)
	}
	if !strings.Contains(m.logged(), "only the first 500 jars of") {
		t.Error("the log does not say it")
	}
}

// No look begins while the server's mods, loader or game change.
func TestNoCheckDuringAChange(t *testing.T) {
	t.Parallel()
	_, r, s := withUpdates(t, lithium1)
	for _, name := range []string{opSetup, opRestore, opDelete, opUpdate, opUpgrade} {
		op, err := r.d.ops.begin(name, asker{})
		must(t, err)
		_, err = r.CheckUpdates(t.Context())
		wantKey(t, err, busyKeys(name)...)
		r.d.ops.end(op)
	}
	if hits := s.Hits(); len(hits) != 0 {
		t.Errorf("Modrinth was asked: %q", hits)
	}
}

// hooked is a Modrinth that calls during at each Identify.
type hooked struct {
	*mods.Client
	during func()
}

func (h hooked) Identify(ctx context.Context, hashes []string) (map[string]mods.Version, error) {
	h.during()
	return h.Client.Identify(ctx, hashes)
}

// What a look finds is not saved if a change of the server tree began during it.
func TestChangeDuringTheCheck(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2)
	var d atomic.Pointer[daemon]
	type began struct {
		op  *operation
		err error
	}
	ops := make(chan began, 1)
	m.o.modrinth = hooked{m.o.modrinth.(*mods.Client), func() {
		op, err := d.Load().ops.begin(opRestore, asker{})
		ops <- began{op, err}
	}}
	r := m.stoppedServer()
	d.Store(r.d)
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	_, err := r.CheckUpdates(t.Context())
	wantKey(t, err, "daemon.busy_restore")
	b := <-ops
	must(t, b.err)
	r.d.ops.end(b.op)
	if u := m.state().Get().Updates; u.Found != nil || u.CheckFailed != nil {
		t.Errorf("saved %s", jsonText(u))
	}
}

// A restore never waits for a look in progress, which then saves nothing.
func TestRestoreDoesNotWaitForTheCheck(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2)
	var rp atomic.Pointer[running]
	var id atomic.Value
	restored := make(chan error, 1)
	m.o.modrinth = hooked{m.o.modrinth.(*mods.Client), func() {
		done := make(chan error, 1)
		go func() {
			_, err := rp.Load().restore(api.RestoreRequest{Backup: id.Load().(string), Now: true, NoBackup: true})
			done <- err
		}()
		select {
		case err := <-done:
			restored <- err
		case <-time.After(patience):
			restored <- errors.New("the restore waits for the look")
		}
	}}
	r, backup, _, _ := m.restorable()
	rp.Store(r)
	id.Store(backup)
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	_, err := r.CheckUpdates(t.Context())
	must(t, <-restored)
	wantKey(t, err, "update.changed")
	forgotten(t, m)
}

// what was found before, to be forgotten.
var foundBefore = state.Found{Game: "26.3", Mods: []state.ModUpdate{{File: "a.jar", Name: "A", From: "1", To: "2"}}}

func forgotten(t *testing.T, m *machine) {
	t.Helper()
	if u := m.state().Get().Updates; u.Found != nil || !u.Checked.IsZero() {
		t.Errorf("what was found stays: %s", jsonText(u))
	}
}

func TestRestoreForgetsTheUpdates(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r, id, _, _ := m.restorable()
	must(t, r.d.state.Update(func(s *state.State) { s.Updates.Found, s.Updates.Checked = &foundBefore, time.Now() }))
	_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	forgotten(t, m)
}

func TestDeleteForgetsTheUpdates(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m)
	r := m.settled()
	must(t, r.d.state.Update(func(s *state.State) { s.Updates.Found, s.Updates.Checked = &foundBefore, time.Now() }))
	_, err := r.deleteServer(api.DeleteRequest{Confirm: "confirm", Now: true})
	must(t, err)
	forgotten(t, m)
}

// A change stuck on the deleted server, and what changes noted on it, go with it: a
// new server sets up and starts.
func TestDeleteForgetsAStuckChange(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m)
	r := m.settled()
	id := r.made(api.BackupRequest{Now: true})
	must(t, r.d.state.Update(func(s *state.State) {
		s.Change = &state.Change{ID: "x", Kind: opUpgrade, Phase: "stuck", From: "26.3", To: "26.2", Backup: id}
		s.Updates.ByChange, s.Updates.Failed = []string{"a.jar"}, []string{"fabric 26.2"}
	}))
	_, err := r.deleteServer(api.DeleteRequest{Confirm: "confirm", Now: true})
	must(t, err)
	if s := m.state().Get(); s.Change != nil || s.Updates.ByChange != nil || s.Updates.Failed != nil {
		t.Errorf("change %+v, updates %s", s.Change, jsonText(s.Updates))
	}
	_, err = r.setup(request())
	must(t, err)
	r.until("running")
}

func TestSetupForgetsTheUpdates(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.saveState(func(s *state.State) { s.Updates.Found, s.Updates.Checked = &foundBefore, time.Now() })
	r := m.boot()
	_, err := r.setup(request())
	must(t, err)
	forgotten(t, m)
}

// A second look does not wait for the one in progress.
func TestOneCheckAtATime(t *testing.T) {
	t.Parallel()
	_, r, _ := withUpdates(t, lithium1)
	r.d.checkMu.Lock()
	_, err := r.CheckUpdates(t.Context())
	r.d.checkMu.Unlock()
	wantKey(t, err, "update.checking")
}

func TestUpdatesWithoutServer(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth()
	r := m.boot()
	_, err := r.Updates(t.Context())
	wantKey(t, err, "daemon.not_configured")
	_, err = r.CheckUpdates(t.Context())
	wantKey(t, err, "daemon.not_configured")
	if st := r.status(); st.Updates != nil {
		t.Errorf("status says %+v", st.Updates)
	}
}

// A mod that a change of the game turned off is offered again once a version for the
// new game is published, and is placed on, as any other.
func TestReenableWhenAVersionComes(t *testing.T) {
	t.Parallel()
	m, r, s := withAllUpdates(t)
	m.world("a")
	m.fakeGame("26.3.1")
	_, err := r.upgrade(api.UpgradeRequest{Version: "26.3.1", Confirm: "26.3.1"})
	must(t, err)
	easyauth3 := modVersion("EaSy0003", "aZj58GfX", "EasyAuth", "3.0.0", 3, "26.3.1")
	s.Set(lithium1, lithium2, lithium3, easyauth1, easyauth2, easyauth3, luckperms)

	eventually(t, "the look of the change ends", func() bool { return !r.d.state.Get().Updates.Checked.IsZero() && r.d.checkMu.TryLock() })
	r.d.checkMu.Unlock()
	u, err := r.CheckUpdates(t.Context())
	must(t, err)
	want := state.ModUpdate{File: "easyauth.jar.disabled", Project: "aZj58GfX", Name: "EasyAuth", From: "1.0.0", To: "3.0.0", Reenable: true}
	if u.Found == nil || !slices.Contains(u.Found.Mods, want) {
		t.Fatalf("found %s", jsonText(u.Found))
	}
	_, err = r.apply(api.ApplyRequest{})
	must(t, err)
	if got, want := m.mods(), []string{"EaSy0003.jar", "LiTh0003.jar", "own.jar"}; !slices.Equal(got, want) {
		t.Errorf("mods %q, want %q", got, want)
	}
	if got := m.state().Get().Updates.ByChange; len(got) != 0 {
		t.Errorf("by change %q", got)
	}
	m.changed()
}

// An old copy that the owner turned off stays as it is: the mod in use takes the new file.
func TestOldCopyDoesNotStopTheUpdate(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	m.addMods(map[string][]byte{"lithium-old.jar.disabled": lithium1.Jar})
	want := []string{"LiTh0002.jar", "easyauth.jar", "lithium-old.jar.disabled", "own.jar"}
	_, err := r.apply(api.ApplyRequest{})
	must(t, err)
	if got := m.mods(); !slices.Equal(got, want) {
		t.Errorf("mods %q, want %q", got, want)
	}
	_, err = r.apply(api.ApplyRequest{}) // nor is it an update from then on
	wantKey(t, err, "update.nothing")
	m.changed()
}

// A jar that its owner turned off is not offered as turned off by a change.
func TestOwnerDisabledIsNotReenabled(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	dir := filepath.Join(m.p.ServerDir, "mods")
	must(t, os.Rename(filepath.Join(dir, "lithium.jar"), filepath.Join(dir, "foo.jar.disabled")))
	u, err := r.CheckUpdates(t.Context())
	must(t, err)
	if u.Found == nil || !slices.ContainsFunc(u.Found.Mods, func(v state.ModUpdate) bool {
		return v.File == "foo.jar.disabled" && v.To == "0.15.0" && !v.Reenable && v.Disabled
	}) {
		t.Fatalf("found %s", jsonText(u.Found))
	}
	_, err = r.apply(api.ApplyRequest{})
	must(t, err)
	if got, want := m.mods(), []string{"LiTh0002.jar.disabled", "easyauth.jar", "own.jar"}; !slices.Equal(got, want) {
		t.Errorf("mods %q, want %q", got, want)
	}
	m.changed()
}

// The status says that the last look failed, also before any look has worked.
func TestBriefSaysTheLookFailed(t *testing.T) {
	t.Parallel()
	failed := &state.Failure{At: time.Now(), Reason: []i18n.Message{{Key: "fetch.no_host", Args: []string{"x"}}}}
	for _, u := range []state.Updates{{CheckFailed: failed}, {Checked: time.Now(), CheckFailed: failed}} {
		if b := updatesBrief(u); b == nil || !b.Failed {
			t.Errorf("%+v says %+v", u, b)
		}
	}
	if b := updatesBrief(state.Updates{Checked: time.Now()}); b == nil || b.Failed {
		t.Errorf("a look that worked says %+v", b)
	}
}

func TestKnownModsClipsWhatModrinthSays(t *testing.T) {
	long := strings.Repeat("x", 10<<10)
	in := mods.Input{
		Jars:      []mods.Jar{{SHA512: "a"}},
		Installed: map[string]mods.Version{"a": {Project: "p", Number: long}},
		Names:     map[string]string{"p": long},
	}
	k := knownMods(in)["a"]
	if len(k.Name) > mods.MaxText || len(k.Number) > mods.MaxText {
		t.Errorf("saved %d and %d bytes", len(k.Name), len(k.Number))
	}
}

// A version that needs thousands of projects has the names of at most mods.MaxDeps of them asked for.
func TestCheckAsksBoundedNames(t *testing.T) {
	t.Parallel()
	greedy := lithium2
	for _, id := range manyDeps(3 * mods.MaxDeps) {
		greedy.Deps = append(greedy.Deps, mods.Dep{Project: id, Required: true})
	}
	_, r, s := withUpdates(t, lithium1, greedy, easyauth1)
	_, err := r.CheckUpdates(t.Context())
	must(t, err)
	if asked := projectsAsked(t, s); len(asked) == 0 || len(asked) > 2+mods.MaxDeps {
		t.Errorf("%d names asked for", len(asked))
	}
}
