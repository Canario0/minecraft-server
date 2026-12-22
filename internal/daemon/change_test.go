// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

func problemKeys(msgs []i18n.Message) []string {
	var keys []string
	for _, m := range msgs {
		keys = append(keys, m.Key)
	}
	return keys
}

var own = state.Jar{File: "own.jar", Name: "own", Why: string(mods.NotOnModrinth)}

// withAllUpdates is the case of TestCheckFindsUpdates: mods, the loader 0.20.2 and the
// hotfix 26.3.1, on a machine with Java 25.
func withAllUpdates(t *testing.T) (*machine, *running, *modrinthtest.Server) {
	m, r, s := withUpdates(t, lithium1, lithium2, lithium3, easyauth1, easyauth2, luckperms)
	m.down.newLoader.Store(true)
	m.down.offer("26.3.1")
	return m, r, s
}

func TestUpdatePlan(t *testing.T) {
	t.Parallel()
	_, r, _ := withAllUpdates(t)
	p, err := r.UpdatePlan(t.Context())
	must(t, err)
	p.ID = "" // see TestAnotherPlanIsNotApplied
	want := api.ChangePlan{
		Kind: "update", From: "26.3", To: "26.3", Loader: "fabric", LoaderFrom: "0.20.1", LoaderTo: "0.20.2",
		Mods: []state.ModUpdate{
			{File: "easyauth.jar", Project: "aZj58GfX", Name: "EasyAuth", From: "1.0.0", To: "2.0.0"},
			{File: "lithium.jar", Project: "gvQqBUqZ", Name: "Lithium", From: "0.14.0", To: "0.15.0"},
			{Project: "Vebnzrzj", Name: "LuckPerms", To: "5.4.0", Dependency: true},
		},
		Unchecked: []state.Jar{own}, JavaMajor: 25, JavaFound: true,
	}
	if !reflect.DeepEqual(p, want) {
		t.Fatalf("plan %s\nwant %s", jsonText(p), jsonText(want))
	}

	// A change cut short, or a restore, that has not finished.
	must(t, r.d.state.Update(func(s *state.State) {
		s.Change = &state.Change{ID: "x", Kind: "update", From: "26.3", To: "26.3", Phase: "stuck"}
		s.Restore = &state.Restore{Backup: "y", Phase: phaseSwapping}
	}))
	p, err = r.UpdatePlan(t.Context())
	must(t, err)
	if got := problemKeys(p.Problems); !slices.Equal(got, []string{"update.unfinished", "backup.restore_unfinished"}) {
		t.Errorf("problems %q", got)
	}
}

func TestNothingToUpdate(t *testing.T) {
	t.Parallel()
	_, r, _ := withUpdates(t, lithium1, easyauth1)
	p, err := r.UpdatePlan(t.Context())
	must(t, err)
	if got := problemKeys(p.Problems); !slices.Equal(got, []string{"update.nothing"}) || p.LoaderTo != "0.20.1" {
		t.Errorf("plan %s", jsonText(p))
	}
}

func TestUpgradePlan(t *testing.T) {
	t.Parallel()
	lithium0 := modVersion("LiTh0000", "gvQqBUqZ", "Lithium", "0.13.0", -1, "26.2")
	addon1 := modVersion("AdDo0001", "aDd0nPrj", "Addon", "1.0.0", 0, "26.3")
	addon0 := modVersion("AdDo0000", "aDd0nPrj", "Addon", "0.9.0", -1, "26.2")
	for _, v := range []*modrinthtest.Version{&addon1, &addon0} {
		v.Deps = []mods.Dep{{Project: "aZj58GfX", Required: true}}
	}
	m, r, _ := withUpdates(t, lithium0, lithium1, easyauth1, addon0, addon1)
	m.addMods(map[string][]byte{"addon.jar": addon1.Jar})
	m.down.newLoader.Store(true)

	p, err := r.UpgradePlan(t.Context(), "26.2", false)
	must(t, err)
	p.ID = ""
	want := api.ChangePlan{
		Kind: "upgrade", From: "26.3", To: "26.2", Loader: "fabric", LoaderFrom: "0.20.1", LoaderTo: "0.20.1",
		Mods: []state.ModUpdate{{File: "lithium.jar", Project: "gvQqBUqZ", Name: "Lithium", From: "0.14.0", To: "0.13.0", Older: true}},
		Off: []state.Jar{
			{File: "addon.jar", Name: "Addon", Why: string(mods.MissingDependency), Needs: "EasyAuth"},
			{File: "easyauth.jar", Name: "EasyAuth", Why: string(mods.NoVersion)},
		},
		Unchecked: []state.Jar{own}, Down: true, Confirm: "26.2", JavaMajor: 25, JavaFound: true,
	}
	if !reflect.DeepEqual(p, want) {
		t.Fatalf("plan %s\nwant %s", jsonText(p), jsonText(want))
	}

	p, err = r.UpgradePlan(t.Context(), "26.3", false)
	must(t, err)
	if got := problemKeys(p.Problems); !slices.Equal(got, []string{"update.same_version"}) {
		t.Errorf("to the same version: %q", got)
	}
	_, err = r.UpgradePlan(t.Context(), "26.9", false)
	wantKey(t, err, "fabric.unknown_version")
	_, err = r.UpgradePlan(t.Context(), "../x", false)
	wantKey(t, err, "loader.bad_version")

	m.down.java = 29
	p, err = r.UpgradePlan(t.Context(), "26.2", false)
	must(t, err)
	hint := "sudo apt install openjdk-29-jre-headless"
	if p.JavaMajor != 29 || p.JavaFound || p.JavaHint != hint || len(p.Problems) != 1 || p.Problems[0].Key != "update.java" ||
		!slices.Equal(p.Problems[0].Args, []string{"29", hint}) {
		t.Errorf("without its Java: %s", jsonText(p))
	}
}

// setGame makes the manifest say that the server has game, maybe a test version.
func (m *machine) setGame(game string, unstable bool) {
	m.t.Helper()
	man, err := instance.ReadManifest(m.p.ServerDir)
	must(m.t, err)
	man.GameVersion, man.Unstable = game, unstable
	must(m.t, instance.WriteManifest(m.p.ServerDir, man))
}

// Down is told by the list that has the installed version: a test version finds
// itself among the test versions, and one that is not listed is warned as down.
func TestUpgradeDirection(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t)
	m.down.newLoader.Store(true)
	m.down.offer("26.4")
	m.down.mu.Lock()
	m.down.games = `[{"version": "26.4", "stable": true}, {"version": "26.4-rc-1", "stable": false}, {"version": "26.3", "stable": true}, {"version": "26.2", "stable": true}]`
	m.down.mu.Unlock()

	m.setGame("26.4-rc-1", true)
	p, err := r.UpgradePlan(t.Context(), "26.4", false)
	must(t, err)
	if p.Down || p.To != "26.4" || p.LoaderTo != "0.20.2" || p.Problems != nil {
		t.Errorf("from the release candidate to its release: %s", jsonText(p))
	}

	m.setGame("26.1", false)
	p, err = r.UpgradePlan(t.Context(), "26.2", false)
	must(t, err)
	if !p.Down || p.LoaderTo != "0.20.2" || p.Problems != nil {
		t.Errorf("from a version not listed: %s", jsonText(p))
	}
}

// An upgrade looks for mods on the channel asked for; an update keeps the server's.
func TestModsChannel(t *testing.T) {
	t.Parallel()
	lithium0 := modVersion("LiTh0000", "gvQqBUqZ", "Lithium", "0.13.0", -1, "26.2")
	beta262 := modVersion("LiTh000B", "gvQqBUqZ", "Lithium", "0.13.1-beta", 0, "26.2")
	beta263 := modVersion("LiTh002B", "gvQqBUqZ", "Lithium", "0.15.1-beta", 3, "26.3")
	beta262.Type, beta263.Type = "beta", "beta"
	m, r, _ := withUpdates(t, lithium0, beta262, lithium1, lithium2, beta263, easyauth1)
	to := func(p api.ChangePlan) string {
		for _, u := range p.Mods {
			if u.File == "lithium.jar" {
				return u.To
			}
		}
		return ""
	}
	for _, row := range []struct {
		unstable bool
		want     string
	}{{false, "0.13.0"}, {true, "0.13.1-beta"}} {
		p, err := r.UpgradePlan(t.Context(), "26.2", row.unstable)
		must(t, err)
		if to(p) != row.want {
			t.Errorf("upgrade, unstable %v: lithium to %q, want %q", row.unstable, to(p), row.want)
		}
	}
	for _, row := range []struct {
		unstable bool
		want     string
	}{{false, "0.15.0"}, {true, "0.15.1-beta"}} {
		m.setGame("26.3", row.unstable)
		p, err := r.UpdatePlan(t.Context())
		must(t, err)
		if to(p) != row.want {
			t.Errorf("update of a server with unstable %v: lithium to %q, want %q", row.unstable, to(p), row.want)
		}
	}
}

// The rollback of a change needs the backup, its extraction and the downloads on one
// disk.
func TestChangeNeedsRoomForTheRollback(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	var free atomic.Uint64
	free.Store(1 << 50)
	const total = 1 << 51
	m.o.freeSpace = func(string) (uint64, uint64, error) { return free.Load(), total, nil }
	m.o.findJava = onlyJava25
	m.modrinth(lithium1, lithium2, easyauth1, easyauth2, luckperms)
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar})
	var temps []string
	for range 3 {
		c.tick()
		temps = append(temps, r.made(api.BackupRequest{Temp: true}))
	}
	copied, err := backup.Measure(t.Context(), backup.Source{Dir: m.p.ServerDir})
	must(t, err)
	downloads := len(lithium2.Jar) + len(easyauth2.Jar) + len(luckperms.Jar)
	enough := uint64(2*copied+int64(downloads)) + 2*backup.Margin + backup.Reserve(total)
	if enough-1 < uint64(copied)+backup.Margin+backup.Reserve(total) {
		t.Fatal("no room for the backup itself")
	}

	free.Store(enough - 1)
	p, err := r.UpdatePlan(t.Context())
	must(t, err)
	if len(p.Problems) != 1 || p.Problems[0].Key != "update.no_space" || p.Problems[0].Args[0] != m.backupsDir() {
		t.Fatalf("problems %+v", p.Problems)
	}
	if p.Free == nil || !slices.Equal(p.Free.IDs, temps[:1]) {
		t.Errorf("offer %+v", p.Free)
	}

	free.Store(enough)
	if p, err := r.UpdatePlan(t.Context()); err != nil || p.Problems != nil || p.Free != nil {
		t.Errorf("%+v, %v", p, err)
	}
}

// A plan downloads nothing and writes nothing.
func TestPlanChangesNothing(t *testing.T) {
	t.Parallel()
	m, r, s := withAllUpdates(t)
	r.made(api.BackupRequest{})
	server, backups := tree(t, m.p.ServerDir), tree(t, m.backupsDir())
	hits := m.down.requests()

	_, err := r.UpdatePlan(t.Context())
	must(t, err)
	_, err = r.UpgradePlan(t.Context(), "26.2", false)
	must(t, err)
	if !reflect.DeepEqual(tree(t, m.p.ServerDir), server) || !reflect.DeepEqual(tree(t, m.backupsDir()), backups) {
		t.Error("a plan changed files")
	}
	m.down.mu.Lock()
	asked := slices.Clone(m.down.hits[hits:])
	m.down.mu.Unlock()
	for _, path := range slices.Concat(asked, s.Hits()) {
		if strings.HasPrefix(path, "/jar/") || strings.HasSuffix(path, "/server/jar") || strings.HasPrefix(path, "/files/") {
			t.Errorf("it downloaded %s", path)
		}
	}
	if len(asked) == 0 || len(s.Hits()) == 0 {
		t.Errorf("asked the loaders %q and Modrinth %q", asked, s.Hits())
	}
}

// No plan is made while the files of the server change.
func TestNoPlanDuringAChange(t *testing.T) {
	t.Parallel()
	_, r, _ := withAllUpdates(t)
	for _, name := range []string{opSetup, opRestore, opDelete, opUpdate, opUpgrade} {
		op, err := r.d.ops.begin(name, asker{})
		must(t, err)
		_, err = r.UpdatePlan(t.Context())
		wantKey(t, err, busyKeys(name)...)
		_, err = r.UpgradePlan(t.Context(), "26.2", false)
		wantKey(t, err, busyKeys(name)...)
		r.d.ops.end(op)
	}
}

func TestFailedBefore(t *testing.T) {
	t.Parallel()
	_, r, _ := withAllUpdates(t)
	job, p, _, err := r.d.planChange(t.Context(), "update", "", false)
	must(t, err)
	if p.FailedBefore || len(job.combination) != 64 {
		t.Fatalf("combination %q, failed before %v", job.combination, p.FailedBefore)
	}
	must(t, r.d.state.Update(func(s *state.State) { s.Updates.NoteFailed(job.combination) }))
	if p, err := r.UpdatePlan(t.Context()); err != nil || !p.FailedBefore {
		t.Errorf("%+v, %v", p, err)
	}
}

func TestCombination(t *testing.T) {
	t.Parallel()
	a := mods.Update{Project: "a", Version: "a1"}
	b := mods.Update{Project: "b", Version: "b1"}
	off := mods.Update{Project: "c", Version: "c1", Disabled: true}
	jar := mods.Jar{File: "own.jar", SHA512: "00"}
	base := combination("26.3", "0.20.1", []mods.Update{a, b}, []mods.Jar{jar})
	if combination("26.3", "0.20.1", []mods.Update{b, a, off}, []mods.Jar{jar}) != base {
		t.Error("the order or a disabled jar changes it")
	}
	for name, other := range map[string]string{
		"game":    combination("26.3.1", "0.20.1", []mods.Update{a, b}, []mods.Jar{jar}),
		"build":   combination("26.3", "0.20.2", []mods.Update{a, b}, []mods.Jar{jar}),
		"version": combination("26.3", "0.20.1", []mods.Update{a, {Project: "b", Version: "b2"}}, []mods.Jar{jar}),
		"jar":     combination("26.3", "0.20.1", []mods.Update{a, b}, []mods.Jar{{File: "own.jar", SHA512: "01"}}),
		"fewer":   combination("26.3", "0.20.1", []mods.Update{a}, []mods.Jar{jar}),
	} {
		if other == base {
			t.Errorf("another %s has the same combination", name)
		}
	}
}

func (r *running) apply(req api.ApplyRequest) ([]api.Progress, error) {
	var got []api.Progress
	err := r.ApplyUpdates(r.t.Context(), req, func(p api.Progress) { got = append(got, p) })
	return got, err
}

// mods are the files of the mods folder.
func (m *machine) mods() []string {
	m.t.Helper()
	entries, err := os.ReadDir(filepath.Join(m.p.ServerDir, "mods"))
	must(m.t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// changed checks that a change has ended and left nothing behind.
func (m *machine) changed() {
	m.t.Helper()
	if c := m.state().Get().Change; c != nil {
		m.t.Errorf("change %+v", c)
	}
	left, err := filepath.Glob(filepath.Join(m.p.ServerDir, ".mcsctl", "change-*"))
	must(m.t, err)
	if len(left) != 0 {
		m.t.Errorf("left %q", left)
	}
}

func TestApplyUpdatesMods(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1, easyauth2, luckperms)
	ps, err := r.apply(api.ApplyRequest{})
	must(t, err)
	if last := ps[len(ps)-1].Step; last.Key != "update.done" {
		t.Errorf("progress %+v", ps)
	}
	if got, want := m.mods(), []string{"EaSy0002.jar", "LiTh0002.jar", "LuCk0001.jar", "own.jar"}; !slices.Equal(got, want) {
		t.Errorf("mods %q, want %q", got, want)
	}
	if own, err := os.ReadFile(filepath.Join(m.p.ServerDir, "mods", "own.jar")); err != nil || !bytes.Equal(own, modrinthtest.FabricJar("own", "1")) {
		t.Errorf("own.jar changed: %v", err)
	}
	var before []backup.Info
	for _, b := range r.backups().Page.Items {
		if b.Kind == backup.BeforeChange {
			before = append(before, b)
		}
	}
	if len(before) != 1 {
		t.Fatalf("backups before the change: %+v", before)
	}
	valid(t, m.backupsDir(), before[0].ID)
	if got := inArchive(t, m.backupsDir(), before[0].ID); got["mods/lithium.jar"] != string(lithium1.Jar) {
		t.Error("the backup is not of the mods before")
	}
	if st := r.status(); st.Phase != "running" {
		t.Errorf("phase %s", st.Phase)
	}
	h := m.state().Get().History
	if len(h) == 0 || !slices.ContainsFunc(h, func(e state.Event) bool { return e.Action == opUpdate && e.Detail == before[0].ID }) {
		t.Errorf("history %+v", h)
	}
	m.changed()
	must(t, instance.Check(m.p.ServerDir))
}

func TestApplyUpdatesLoader(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, easyauth1)
	m.down.newLoader.Store(true)
	old, err := instance.ReadManifest(m.p.ServerDir)
	must(t, err)
	_, err = r.apply(api.ApplyRequest{})
	must(t, err)
	man, err := instance.ReadManifest(m.p.ServerDir)
	must(t, err)
	if man.LoaderVersion != "0.20.2" || man.GameVersion != "26.3" || man.LauncherSHA256 == old.LauncherSHA256 ||
		man.GameJarSHA1 != old.GameJarSHA1 || man.Install != old.Install {
		t.Errorf("manifest %+v, was %+v", man, old)
	}
	z, err := zip.OpenReader(filepath.Join(m.p.ServerDir, instance.LaunchJar(man)))
	must(t, err)
	defer z.Close()
	f, err := z.Open("install.properties")
	must(t, err)
	props, err := io.ReadAll(f)
	must(t, err)
	if !strings.Contains(string(props), "fabric-loader-version=0.20.2") {
		t.Errorf("the launcher is %q", props)
	}
	must(t, instance.Check(m.p.ServerDir))
	if st := r.status(); st.Phase != "running" {
		t.Errorf("phase %s", st.Phase)
	}
	m.changed()
}

// Each point where a change can be cut is reached, in order.
func TestChangeCutPointsAreCalled(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	var mu sync.Mutex
	var seen []string
	m.o.cut = func(step string) bool {
		if strings.HasPrefix(step, "change:") {
			mu.Lock()
			seen = append(seen, step)
			mu.Unlock()
		}
		return false
	}
	m.modrinth(lithium1, lithium2, easyauth1)
	m.o.findJava = onlyJava25
	r := m.stoppedServer()
	m.down.newLoader.Store(true)
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar})
	_, err := r.apply(api.ApplyRequest{})
	must(t, err)
	mu.Lock()
	defer mu.Unlock()
	want := []string{"change:prepared", "change:backed-up"}
	for i := range len(seen) - 6 {
		want = append(want, "change:replacing:"+strconv.Itoa(i+1))
	}
	want = append(want, "change:replaced", "change:starting", "change:started", "change:confirmed")
	// Lithium and the launcher, each set aside and placed.
	if !slices.Equal(seen, want) || len(seen) != 6+4 {
		t.Errorf("cut points %q", seen)
	}
}

// A jar that its owner turned off is updated, and stays off.
func TestDisabledStaysDisabled(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	must(t, os.Rename(filepath.Join(m.p.ServerDir, "mods", "lithium.jar"), filepath.Join(m.p.ServerDir, "mods", "x.jar.disabled")))
	_, err := r.apply(api.ApplyRequest{})
	must(t, err)
	if got, want := m.mods(), []string{"LiTh0002.jar.disabled", "easyauth.jar", "own.jar"}; !slices.Equal(got, want) {
		t.Errorf("mods %q, want %q", got, want)
	}
	m.changed()
}

// A backup that cannot be made leaves the server as it was, and running.
func TestBackupFailsChangesNothing(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1, easyauth2, luckperms)
	var full atomic.Bool
	m.o.backupWrap = func(w io.Writer) io.Writer {
		if full.Load() {
			return fullDisk{}
		}
		return w
	}
	r.shutdown()
	r = m.boot()
	must(t, r.Start(t.Context()))
	r.until("running")
	r.free()
	m.learnt()
	before, started := view(t, m.p.ServerDir), r.status().Started
	full.Store(true)
	_, err := r.apply(api.ApplyRequest{})
	wantKey(t, err, "backup.disk_full")
	sameView(t, view(t, m.p.ServerDir), before)
	if st := r.until("running"); st.Started.Equal(started) {
		t.Errorf("it was not stopped: %+v", st)
	}
	m.changed()
}

// updating boots a server with Ana playing and a long warning, and begins to apply the
// updates of its mods, which waits for the warning to end.
func updating(t *testing.T) (*machine, *running, <-chan error) {
	m := newMachine(t)
	m.modrinth(lithium1, lithium2, easyauth1)
	m.o.findJava = onlyJava25
	newGame(t, m, "Ana")
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar})
	m.writeConfig(fmt.Sprintf("[server]\nwarn_players = %q\n[ui]\nlanguage = \"en\"\n", forEver))
	r := m.boot()
	r.until("running")
	r.free()
	done := make(chan error, 1)
	go func() { _, err := r.apply(api.ApplyRequest{ID: "u-1"}); done <- err }()
	if op := warning(t, r); op.Name != opUpdate || !op.Cancellable || op.ID != "u-1" {
		t.Errorf("%+v", op)
	}
	return m, r, done
}

func TestApplyCancelledDuringTheWarning(t *testing.T) {
	t.Parallel()
	m, r, done := updating(t)
	must(t, r.Cancel(t.Context(), "u-1"))
	wantKey(t, <-done, "daemon.cancelled")
	m.wantTold("[Server] The server will stop in 1000 seconds to update it", "[Server] Cancelled: the server will not be updated now")
	if got, want := m.mods(), []string{"easyauth.jar", "lithium.jar"}; !slices.Equal(got, want) {
		t.Errorf("mods %q", got)
	}
	if n := len(r.backups().Page.Items); n != 0 {
		t.Errorf("%d backups", n)
	}
	if st := r.status(); st.Phase != "running" {
		t.Errorf("phase %s", st.Phase)
	}
	m.changed()
}

func TestRestoreWaitsForAnUpdate(t *testing.T) {
	t.Parallel()
	_, r, done := updating(t)
	err := r.d.Restore(t.Context(), "ana", api.RestoreRequest{Backup: "x", NoBackup: true}, func(api.Progress) {})
	wantKey(t, err, busyKeys(opUpdate)...)
	must(t, r.Cancel(t.Context(), "u-1"))
	<-done
}

// An older client may still ask the updates for another game: nothing is done, and it is
// told how.
func TestUpdateNeverTakesAGame(t *testing.T) {
	t.Parallel()
	m, r, _ := withAllUpdates(t)
	server := tree(t, m.p.ServerDir)
	for _, tt := range []struct {
		req     api.ApplyRequest
		version string
	}{
		{api.ApplyRequest{Game: "26.3.1"}, "26.3.1"},
		{api.ApplyRequest{Game: "26.3.1", DisableMissing: true}, "26.3.1"},
		{api.ApplyRequest{Game: "26.3"}, "26.3"},
		{api.ApplyRequest{DisableMissing: true}, "VERSION"},
	} {
		_, err := r.apply(tt.req)
		wantKey(t, err, "update.not_the_game")
		for _, lang := range []string{"en", "es"} {
			if got := i18n.New(lang).M(api.Messages(err)[0]); !strings.Contains(got, "mcsctl upgrade "+tt.version) {
				t.Errorf("%+v: %s", tt.req, got)
			}
		}
	}
	if !reflect.DeepEqual(tree(t, m.p.ServerDir), server) {
		t.Error("the server changed")
	}
	m.changed()
}

// The jars that a change turns off are remembered once, and those it enables again forgotten.
func TestByChange(t *testing.T) {
	t.Parallel()
	p := mods.Plan{
		Updates: []mods.Update{{Jar: "a.jar.disabled", Reenable: true}, {Jar: "b.jar"}},
		Off:     []mods.Off{{File: "c.jar"}, {File: "d.jar"}},
	}
	if got, want := byChange([]string{"a.jar", "c.jar", "e.jar"}, p), []string{"c.jar", "e.jar", "d.jar"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// A change does not yield: a stop during its start is refused, and the change confirms.
func TestStopDuringAChangeIsRefused(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2, easyauth1)
	m.o.findJava = onlyJava25
	var r *running
	refused := make(chan error, 2)
	m.o.cut = func(step string) bool {
		if step == "change:starting" {
			refused <- r.d.Stop("ana", api.StopOptions{})
			refused <- r.d.Restart("ana", api.StopOptions{})
		}
		return false
	}
	r = m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar})
	_, err := r.apply(api.ApplyRequest{})
	must(t, err)
	wantKey(t, <-refused, busyKeys(opUpdate)...)
	wantKey(t, <-refused, busyKeys(opUpdate)...)
	if st := r.status(); st.Phase != "running" {
		t.Errorf("phase %s", st.Phase)
	}
	m.changed()
}

// An upgrade to a hotfix that some mods lack turns them off, and remembers them. Minecraft
// starts on the world of before, and the save after confirming makes it the new one.
func TestUpgradeToAHotfix(t *testing.T) {
	t.Parallel()
	m, r, _ := withAllUpdates(t)
	m.world("a")
	m.fakeGame("26.3.1")
	_, err := r.upgrade(api.UpgradeRequest{Version: "26.3.1", Confirm: "26.3.1"})
	must(t, err)
	if got, want := m.mods(), []string{"LiTh0003.jar", "easyauth.jar.disabled", "own.jar"}; !slices.Equal(got, want) {
		t.Errorf("mods %q, want %q", got, want)
	}
	if got := m.state().Get().Updates.ByChange; !slices.Equal(got, []string{"easyauth.jar"}) {
		t.Errorf("by change %q", got)
	}
	man, err := instance.ReadManifest(m.p.ServerDir)
	must(t, err)
	if man.GameVersion != "26.3.1" {
		t.Errorf("manifest %+v", man)
	}
	if _, err := os.Stat(instance.GameJar(m.p.ServerDir, man)); err != nil {
		t.Error(err)
	}
	must(t, instance.Check(m.p.ServerDir))
	if st := r.status(); st.Phase != "running" {
		t.Errorf("phase %s", st.Phase)
	}
	m.changed()
}

// A jar to turn off whose .disabled is there already is refused before anything stops.
func TestNameToTurnOffIsTaken(t *testing.T) {
	t.Parallel()
	m, r, _ := withAllUpdates(t)
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mods", "easyauth.jar.disabled"), []byte("mine"), 0o644))
	before := m.mods()
	_, err := r.upgrade(api.UpgradeRequest{Version: "26.3.1", Confirm: "26.3.1"})
	wantKey(t, err, "update.name_taken")
	if got := m.mods(); !slices.Equal(got, before) || r.d.state.Get().Change != nil {
		t.Errorf("mods %q", got)
	}
	if b := ids(r.backups()); len(b) != 0 {
		t.Errorf("backups %q", b)
	}
}

// Without its state file, a change that started is not noted: the status says it, and the
// next start of the service keeps the change.
func TestStartedChangeThatCannotBeNoted(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2)
	m.o.findJava = onlyJava25
	var full atomic.Bool
	full.Store(true)
	m.o.writeState = func(path string, data []byte, mode os.FileMode) error {
		if full.Load() && bytes.Contains(data, []byte(`"confirmed"`)) {
			return syscall.ENOSPC
		}
		return fsutil.WriteAtomic(path, data, mode)
	}
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	if _, err := r.apply(api.ApplyRequest{}); err == nil {
		t.Fatal("noted")
	}
	if st := r.status(); st.Phase != "running" || !slices.Contains(problemKeys(st.Warnings), "update.not_noted") {
		t.Errorf("phase %s, warnings %+v", st.Phase, st.Warnings)
	}
	r.shutdown()
	full.Store(false)
	r = m.boot()
	r.until("running")
	eventually(t, "the change ends", func() bool { return r.d.state.Get().Change == nil })
	if got := m.mods(); !slices.Equal(got, []string{"LiTh0002.jar"}) {
		t.Errorf("mods %q", got)
	}
	if st := r.status(); slices.Contains(problemKeys(st.Warnings), "update.not_noted") {
		t.Errorf("warnings %+v", st.Warnings)
	}
}

// A change that started and could not be noted is noted by a later look of the schedule.
// From then on, no other latest.log makes the service undo it and lose what was played.
func TestStartedChangeIsNotedLater(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2)
	m.o.findJava = onlyJava25
	m.scheduled()
	var full atomic.Bool
	var tries atomic.Int64
	m.o.writeState = func(path string, data []byte, mode os.FileMode) error {
		if full.Load() && bytes.Contains(data, []byte(`"confirmed"`)) {
			tries.Add(1)
			return syscall.ENOSPC
		}
		return fsutil.WriteAtomic(path, data, mode)
	}
	r := m.stoppedServer()
	m.world("a")
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	full.Store(true)
	if _, err := r.apply(api.ApplyRequest{}); err == nil {
		t.Fatal("noted")
	}
	run := r.status().Started
	eventually(t, "more tries", func() bool { return tries.Load() > 5 })
	if logged := m.logged(); strings.Count(logged, "update by ") != 0 || strings.Count(logged, "no space is left") != 1 {
		t.Errorf("the tries are in the log:\n%s", logged)
	}
	full.Store(false)
	eventually(t, "the change ends", func() bool { return r.d.state.Get().Change == nil })
	if st := r.status(); st.Phase != "running" || !st.Started.Equal(run) || slices.Contains(problemKeys(st.Warnings), "update.not_noted") {
		t.Errorf("phase %s, warnings %+v", st.Phase, st.Warnings)
	}
	if h := m.state().Get().History; !slices.ContainsFunc(h, func(e state.Event) bool { return e.Action == opUpdate }) {
		t.Errorf("history %+v", h)
	}

	played := filepath.Join(m.p.ServerDir, "world", "played")
	must(t, os.WriteFile(played, nil, 0o644))
	r.shutdown()
	latest := filepath.Join(m.p.ServerDir, "logs", "latest.log")
	must(t, os.Rename(latest, filepath.Join(filepath.Dir(latest), "2026-12-17-9.log")))
	must(t, os.WriteFile(latest, []byte("[00:00:01] [Server thread/INFO]: Ana joined the game\n"), 0o644))
	r = m.boot()
	r.until("running")
	if _, err := os.Stat(played); err != nil {
		t.Errorf("what was played is gone: %v", err)
	}
	if got := m.mods(); !slices.Equal(got, []string{"LiTh0002.jar"}) {
		t.Errorf("mods %q", got)
	}
}

// A backup restored by hand ends a change that could not be noted: it is of other files.
func TestRestoreEndsAChangeNotNoted(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r, id, _, _ := m.restorable()
	must(t, r.d.state.Update(func(s *state.State) {
		s.Change = &state.Change{ID: "x", Kind: opUpdate, Phase: changeStarting, From: "26.3", To: "26.3", Backup: id}
	}))
	_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	if c := r.d.state.Get().Change; c != nil {
		t.Errorf("change %+v", c)
	}
}

// A jar that a change turned off comes back as it is once it works again.
func TestReenabledAsItIs(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, easyauth1)
	dir := filepath.Join(m.p.ServerDir, "mods")
	must(t, os.Rename(filepath.Join(dir, "easyauth.jar"), filepath.Join(dir, "easyauth.jar.disabled")))
	must(t, r.d.state.Update(func(s *state.State) { s.Updates.ByChange = []string{"easyauth.jar", "other.jar"} }))
	_, err := r.apply(api.ApplyRequest{})
	must(t, err)
	if got, want := m.mods(), []string{"easyauth.jar", "lithium.jar", "own.jar"}; !slices.Equal(got, want) {
		t.Errorf("mods %q, want %q", got, want)
	}
	if got := m.state().Get().Updates.ByChange; !slices.Equal(got, []string{"other.jar"}) {
		t.Errorf("by change %q", got)
	}
	m.changed()
}

// The downloads keep the disk's reserve, as a backup does.
func TestDownloadsKeepTheReserve(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	var s *modrinthtest.Server
	m.o.freeSpace = func(string) (uint64, uint64, error) {
		if slices.ContainsFunc(s.Hits(), func(h string) bool { return strings.Contains(h, "/files/") }) {
			return 0, 1 << 40, nil
		}
		return 1 << 39, 1 << 40, nil
	}
	m.o.findJava = onlyJava25
	s = m.modrinth(lithium1, lithium2, easyauth1, easyauth2, luckperms)
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar})
	_, err := r.apply(api.ApplyRequest{})
	wantKey(t, err, "update.no_space")
	if got := m.mods(); !slices.Equal(got, []string{"easyauth.jar", "lithium.jar"}) {
		t.Errorf("mods %q", got)
	}
	if n := len(r.backups().Page.Items); n != 0 {
		t.Errorf("%d backups", n)
	}
	m.changed()
}

// A mods folder that cannot be changed is refused before anything stops.
func TestUnwritableModsRefused(t *testing.T) {
	t.Parallel()
	testutil.NotAsRoot(t)
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	dir := filepath.Join(m.p.ServerDir, "mods")
	must(t, os.Chmod(dir, 0o555))
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	p, err := r.UpdatePlan(t.Context())
	must(t, err)
	if got := problemKeys(p.Problems); !slices.Equal(got, []string{"daemon.cannot_use"}) || p.Problems[0].Args[0] != dir {
		t.Errorf("problems %+v", p.Problems)
	}
	_, err = r.apply(api.ApplyRequest{})
	wantKey(t, err, "daemon.cannot_use")
	if n := len(r.backups().Page.Items); n != 0 {
		t.Errorf("%d backups", n)
	}
	m.changed()
}

// The save after a change has the console to itself, as a backup's does.
func TestSettleHoldsTheConsole(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2, easyauth1)
	m.o.findJava = onlyJava25
	m.o.saveWait = 50 * time.Millisecond
	var r *running
	m.o.cut = func(step string) bool {
		if step == "change:started" {
			r.d.console.RLock() // a command of somebody that does not end
		}
		return false
	}
	r = m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar})
	_, err := r.apply(api.ApplyRequest{})
	r.d.console.RUnlock()
	must(t, err)
	if c := m.state().Get().Change; c == nil || c.Phase != "confirmed" {
		t.Errorf("change %+v", c)
	}
	if !strings.Contains(m.logged(), "did not save after it") {
		t.Error("not logged")
	}
}

// A jar that its owner removes meanwhile is not put back by its update.
func TestRemovedJarIsNotReplaced(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2, easyauth1, easyauth2, luckperms)
	m.o.findJava = onlyJava25
	m.o.cut = func(step string) bool {
		if step == "change:backed-up" {
			os.Remove(filepath.Join(m.p.ServerDir, "mods", "lithium.jar"))
		}
		return false
	}
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar})
	_, err := r.apply(api.ApplyRequest{})
	must(t, err)
	if got, want := m.mods(), []string{"EaSy0002.jar", "LuCk0001.jar"}; !slices.Equal(got, want) {
		t.Errorf("mods %q, want %q", got, want)
	}
	if !strings.Contains(m.logged(), "lithium.jar is gone") {
		t.Error("not logged")
	}
	m.changed()
}

// A cancel during the downloads is in the history, like one during the warning.
func TestCancelDuringTheDownloads(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	downloading, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var fake http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/files/") {
			once.Do(func() { close(downloading) })
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	fake = modrinthtest.Handler(func() []modrinthtest.Version { return []modrinthtest.Version{lithium1, lithium2, easyauth1} }, srv.URL)
	c := mods.NewClient("test")
	c.API = srv.URL + "/v2"
	m.o.modrinth = c
	m.o.findJava = onlyJava25
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar})
	must(t, r.Start(t.Context())) // what is cancelled is the stop
	r.until("running")
	r.free()
	done := make(chan error, 1)
	go func() { _, err := r.apply(api.ApplyRequest{ID: "u-1"}); done <- err }()
	<-downloading
	must(t, r.Cancel(t.Context(), "u-1"))
	wantKey(t, <-done, "daemon.cancelled")
	h := m.state().Get().History
	if !slices.ContainsFunc(h, func(e state.Event) bool { return e.Action == "cancel" && e.Detail == opUpdate }) {
		t.Errorf("history %+v", h)
	}
	if got := m.mods(); !slices.Equal(got, []string{"easyauth.jar", "lithium.jar"}) {
		t.Errorf("mods %q", got)
	}
	m.changed()
}

// A server on a test version of the game stays marked so after a stable loader build.
func TestUnstableIsKept(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, easyauth1)
	m.setGame("26.3", true)
	m.down.newLoader.Store(true)
	_, err := r.apply(api.ApplyRequest{})
	must(t, err)
	if man, err := instance.ReadManifest(m.p.ServerDir); err != nil || !man.Unstable || man.LoaderVersion != "0.20.2" {
		t.Errorf("manifest %+v, %v", man, err)
	}
}

// A dependency that only a left-out update brought is left out with it, and the
// combination noted is the one tried.
func TestDroppedUpdateTakesItsDependency(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2, easyauth1, easyauth2, luckperms)
	m.o.findJava = onlyJava25
	var noted string
	m.o.cut = func(step string) bool {
		switch step {
		case "change:backed-up":
			os.Remove(filepath.Join(m.p.ServerDir, "mods", "easyauth.jar"))
		case "change:replaced":
			if c := m.state().Get().Change; c != nil {
				noted = c.Combination
			}
		}
		return false
	}
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar})
	_, err := r.apply(api.ApplyRequest{})
	must(t, err)
	if got, want := m.mods(), []string{"LiTh0002.jar"}; !slices.Equal(got, want) {
		t.Errorf("mods %q, want %q", got, want)
	}
	if want := combination("26.3", "0.20.1", []mods.Update{{Project: lithium2.Project, Version: lithium2.ID}}, nil); noted != want {
		t.Errorf("combination %q, want %q", noted, want)
	}
	m.changed()
}

func TestOrphans(t *testing.T) {
	t.Parallel()
	a := mods.Update{Jar: "a.jar", Project: "a", Needs: []string{"x", "y"}}
	b := mods.Update{Jar: "b.jar", Project: "b", Needs: []string{"y"}}
	x := mods.Update{Project: "x", Dependency: true}
	y := mods.Update{Project: "y", Dependency: true}
	if got := withoutOrphans([]mods.Update{b, x, y}); !reflect.DeepEqual(got, []mods.Update{b, y}) {
		t.Errorf("%+v", got)
	}
	if got := withoutOrphans([]mods.Update{a, b, x, y}); !reflect.DeepEqual(got, []mods.Update{a, b, x, y}) {
		t.Errorf("%+v", got)
	}
}

func (r *running) upgrade(req api.UpgradeRequest) ([]api.Progress, error) {
	var got []api.Progress
	err := r.Upgrade(r.t.Context(), req, func(p api.Progress) { got = append(got, p) })
	return got, err
}

// upgradable is a stopped Fabric 26.3 server with loader 0.20.1, a world and no mods,
// whose Minecraft saves its world as game.
func upgradable(t *testing.T, game string) (*machine, *running) {
	m := newMachine(t)
	m.modrinth()
	m.o.findJava = onlyJava25
	r := m.stoppedServer()
	m.world("a")
	m.fakeGame(game)
	return m, r
}

func (m *machine) manifest() instance.Manifest {
	m.t.Helper()
	man, err := instance.ReadManifest(m.p.ServerDir)
	must(m.t, err)
	return man
}

// The game changes only to the version typed again, as it is.
func TestUpgradeNeedsTheTypedVersion(t *testing.T) {
	t.Parallel()
	m, r := upgradable(t, "26.2")
	server := tree(t, m.p.ServerDir)
	for _, typed := range []string{"", "yes", "26.2 "} {
		_, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: typed})
		wantKey(t, err, "update.confirm_version")
		if e, ok := errors.AsType[*api.Error](err); !ok || e.Code != http.StatusBadRequest {
			t.Errorf("%#v", err)
		}
	}
	if !reflect.DeepEqual(tree(t, m.p.ServerDir), server) {
		t.Error("the server changed")
	}
	_, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
	must(t, err)
	if man := m.manifest(); man.GameVersion != "26.2" {
		t.Errorf("manifest %+v", man)
	}
	if st := r.status(); st.Phase != "running" {
		t.Errorf("phase %s", st.Phase)
	}
	h := m.state().Get().History
	if !slices.ContainsFunc(h, func(e state.Event) bool { return e.Action == opUpgrade }) {
		t.Errorf("history %+v", h)
	}
	m.changed()
}

func inode(t *testing.T, path string) uint64 {
	t.Helper()
	fi, err := os.Stat(path)
	must(t, err)
	return fi.Sys().(*syscall.Stat_t).Ino
}

// Going down keeps the world and the loader that serves the version.
func TestDowngradeKeepsTheWorld(t *testing.T) {
	t.Parallel()
	m, r := upgradable(t, "26.2")
	m.down.newLoader.Store(true)
	world := filepath.Join(m.p.ServerDir, "world")
	before := inode(t, world)
	ps, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
	must(t, err)
	if !slices.ContainsFunc(ps, func(p api.Progress) bool {
		return p.Warning.Key == "update.down" && slices.Equal(p.Warning.Args, []string{"26.3", "26.2"})
	}) {
		t.Errorf("progress %+v", ps)
	}
	if inode(t, world) != before {
		t.Error("another world")
	}
	if man := m.manifest(); man.GameVersion != "26.2" || man.LoaderVersion != "0.20.1" {
		t.Errorf("manifest %+v", man)
	}
	must(t, instance.Check(m.p.ServerDir))
	m.changed()
}

// Going up takes the newest loader.
func TestUpgradeTakesTheNewestLoader(t *testing.T) {
	t.Parallel()
	m, r := upgradable(t, "26.4")
	m.down.offer("26.4")
	m.down.newLoader.Store(true)
	ps, err := r.upgrade(api.UpgradeRequest{Version: "26.4", Confirm: "26.4"})
	must(t, err)
	if slices.ContainsFunc(ps, func(p api.Progress) bool { return p.Warning.Key != "" }) {
		t.Errorf("progress %+v", ps)
	}
	if man := m.manifest(); man.GameVersion != "26.4" || man.LoaderVersion != "0.20.2" {
		t.Errorf("manifest %+v", man)
	}
	must(t, instance.Check(m.p.ServerDir))
	m.changed()
}

// A change of version without mods says how far the download of the game is, in bytes.
func TestUpgradeSaysHowFarTheDownloadIs(t *testing.T) {
	t.Parallel()
	m, r := upgradable(t, "26.4")
	m.down.offer("26.4")
	game := zipOf(t, "version.json", `{"id": "26.4", "java_version": 25}`)
	half := make(chan struct{})
	m.down.jar = func(w http.ResponseWriter, req *http.Request) {
		w.Write(game[:len(game)/2])
		w.(http.Flusher).Flush()
		select {
		case <-half:
			w.Write(game[len(game)/2:])
		case <-req.Context().Done():
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.upgrade(api.UpgradeRequest{Version: "26.4", Confirm: "26.4"})
		done <- err
	}()
	want, last := [2]int64{int64(len(game) / 2), int64(len(game))}, api.Operation{}
	for deadline := time.Now().Add(20 * time.Second); [2]int64{last.Done, last.Total} != want; time.Sleep(time.Millisecond) {
		if op := r.d.ops.show(); op != nil {
			last = *op
		}
		if time.Now().After(deadline) {
			t.Fatalf("with half of the game: %+v, want %v", last, want)
		}
	}
	if last.Step != api.StepDownloading {
		t.Errorf("step %q", last.Step)
	}
	close(half)
	must(t, <-done)
}

func TestUnstableNeedsTheSwitch(t *testing.T) {
	t.Parallel()
	m, r := upgradable(t, "26.4-rc-1")
	server := tree(t, m.p.ServerDir)
	_, err := r.upgrade(api.UpgradeRequest{Version: "26.4-rc-1", Confirm: "26.4-rc-1"})
	wantKey(t, err, "loader.unstable")
	if !reflect.DeepEqual(tree(t, m.p.ServerDir), server) {
		t.Error("the server changed")
	}
	m.changed()
}

// The jar of the old game goes once the change is confirmed; the libraries of the loader stay.
func TestOldGameFilesGoAway(t *testing.T) {
	t.Parallel()
	m, r := upgradable(t, "26.4")
	m.down.offer("26.4")
	lib := filepath.Join(m.p.ServerDir, ".fabric", "remappedJars", "minecraft-26.3", "lib.jar")
	must(t, os.MkdirAll(filepath.Dir(lib), 0o755))
	must(t, os.WriteFile(lib, []byte("lib"), 0o644))
	old := filepath.Join(m.p.ServerDir, ".fabric", "server", "26.3-server.jar")
	if _, err := os.Stat(old); err != nil {
		t.Fatal(err)
	}
	_, err := r.upgrade(api.UpgradeRequest{Version: "26.4", Confirm: "26.4"})
	must(t, err)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("the jar of 26.3: %v", err)
	}
	if _, err := os.Stat(lib); err != nil {
		t.Error(err)
	}
	m.changed()
}

// While a change starts, a start may take the owner's updates.start_timeout.
func TestStartTimeoutOfAChange(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.writeConfig("[updates]\nstart_timeout = \"45m\"\n")
	r := m.boot()
	if got := r.d.startTimeout(false); got != 300*time.Second {
		t.Errorf("without a change: %s", got)
	}
	if got := r.d.startTimeout(true); got != 600*time.Second {
		t.Errorf("a first start without a change: %s", got)
	}
	for phase, want := range map[string]time.Duration{"starting": 45 * time.Minute, "confirmed": 300 * time.Second} {
		must(t, r.d.state.Update(func(s *state.State) { s.Change = &state.Change{ID: "x", Phase: phase, From: "26.3", To: "26.4"} }))
		if got := r.d.startTimeout(false); got != want {
			t.Errorf("%s: %s, want %s", phase, got, want)
		}
	}
}

// Two settles at once save the world once.
func TestSettleChangeOnce(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	r.free()
	must(t, r.d.sup.WaitForHook(t.Context()))
	must(t, os.MkdirAll(r.d.changeWork("x"), 0o700))
	must(t, r.d.state.Update(func(s *state.State) {
		s.Change = &state.Change{ID: "x", Kind: opUpdate, Phase: "confirmed", From: "26.3", To: "26.3"}
	}))
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(r.d.settleChange)
	}
	wg.Wait()
	m.wantTold("save-all flush")
	m.changed()
}

// confirmedServer is a running server with a change that is confirmed and not yet saved.
func confirmedServer(t *testing.T) (*machine, *running) {
	m := newMachine(t)
	m.modrinth()
	m.o.findJava = onlyJava25
	m.install()
	r := m.boot()
	r.until("running")
	r.free()
	must(t, r.d.sup.WaitForHook(t.Context())) // its start, before there was a change, is told
	must(t, r.d.state.Update(func(s *state.State) {
		s.Change = &state.Change{ID: "x", Kind: opUpdate, Phase: "confirmed", From: "26.3", To: "26.3"}
	}))
	return m, r
}

// A change whose save failed after it was confirmed does not hold up a plan, which
// changes nothing, and is settled by the next change.
func TestUnsavedChangeIsSettledLater(t *testing.T) {
	t.Parallel()
	m, r := confirmedServer(t)
	p, err := r.UpdatePlan(t.Context())
	must(t, err)
	if got := problemKeys(p.Problems); !slices.Equal(got, []string{"update.nothing"}) {
		t.Errorf("problems %q", got)
	}
	if c := m.state().Get().Change; c == nil || len(m.told()) != 0 {
		t.Errorf("the plan settled it: %+v, told %+v", c, m.told())
	}
	_, err = r.apply(api.ApplyRequest{})
	wantKey(t, err, "update.nothing")
	m.changed()
}

// A settle that cannot have the console during a backup leaves a person's commands refused.
func TestSettleKeepsTheBackupsRefusal(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.saveWait = 50 * time.Millisecond
	m.install()
	r := m.boot()
	r.until("running")
	r.free()
	must(t, r.d.sup.WaitForHook(t.Context())) // its start, before there was a change, is told
	must(t, r.d.state.Update(func(s *state.State) {
		s.Change = &state.Change{ID: "x", Kind: opUpdate, Phase: "confirmed", From: "26.3", To: "26.3"}
	}))
	must(t, r.d.holdConsole(t.Context(), time.Second)) // a backup
	r.d.settleChange()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err := r.d.Command(ctx, "ana", "list")
	r.d.letConsole()
	wantKey(t, err, "daemon.busy_backup")
	if c := m.state().Get().Change; c == nil {
		t.Error("settled without saving")
	}
}

// Only a change that has started lets Minecraft start on the world of before.
func TestWorldFrom(t *testing.T) {
	t.Parallel()
	r := newMachine(t).boot()
	for phase, want := range map[string]string{"": "", "preparing": "", "replacing": "", "starting": "26.3", "confirmed": "26.3", "stuck": ""} {
		must(t, r.d.state.Update(func(s *state.State) {
			s.Change = nil
			if phase != "" {
				s.Change = &state.Change{ID: "x", Phase: phase, From: "26.3", To: "26.4"}
			}
		}))
		if got := r.d.worldFrom(); got != want {
			t.Errorf("%q: %q, want %q", phase, got, want)
		}
	}
}

// A confirmed change is settled once Minecraft runs.
func TestConfirmedChangeSettlesOnStart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(func(s *state.State) {
		s.Change = &state.Change{ID: "x", Kind: opUpdate, Phase: "confirmed", From: "26.3", To: "26.3"}
	})
	r := m.boot()
	r.until("running")
	eventually(t, "the change is settled", func() bool { return m.state().Get().Change == nil })
	m.changed()
}

// link(2) refuses a folder with EPERM, as Linux does for a file of another user
// (fs.protected_hardlinks), and neither needs more than its folder to be renamed.
func TestMoveNeedsOnlyTheFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	from, to := filepath.Join(dir, "from"), filepath.Join(dir, "old", "mods", "to")
	must(t, os.Mkdir(from, 0o755))
	must(t, moveNew(from, to))
	if _, err := os.Stat(to); err != nil {
		t.Error(err)
	}
	must(t, os.Mkdir(from, 0o755))
	if err := moveNew(from, to); err == nil {
		t.Error("it replaced what was there")
	}
}

// A combination that fails before Minecraft is started with it counts as failed too.
func TestFailedBeforeTheStart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2, easyauth1)
	m.o.findJava = onlyJava25
	taken := filepath.Join(m.p.ServerDir, "mods", "LiTh0002.jar")
	m.o.cut = func(step string) bool {
		if step == "change:backed-up" {
			must(t, os.WriteFile(taken, []byte("mine"), 0o644))
		}
		return false
	}
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar})
	_, err := r.apply(api.ApplyRequest{})
	wantKey(t, err, "update.failed", "update.put_back")
	if got := m.mods(); !slices.Equal(got, []string{"easyauth.jar", "lithium.jar"}) {
		t.Errorf("mods %q", got)
	}
	if got := m.state().Get().Updates.Failed; len(got) != 1 {
		t.Errorf("failed %q", got)
	}
	if p, err := r.UpdatePlan(t.Context()); err != nil || !p.FailedBefore {
		t.Errorf("%+v, %v", p, err)
	}
	m.changed()
}

// withEasyauthOff is a server on 26.2 after an upgrade that turned easyauth.jar off, and the
// backup made before it.
func withEasyauthOff(t *testing.T) (*machine, *running, string) {
	lithium0 := modVersion("LiTh0000", "gvQqBUqZ", "Lithium", "0.13.0", -1, "26.2")
	m, r, _ := withUpdates(t, lithium0, lithium1, easyauth1)
	m.world("a")
	m.fakeGame("26.2")
	_, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
	must(t, err)
	if got := m.state().Get().Updates.ByChange; !slices.Equal(got, []string{"easyauth.jar"}) {
		t.Fatalf("by change %q", got)
	}
	return m, r, r.beforeChange()
}

func (m *machine) renameMod(from, to string) {
	m.t.Helper()
	dir := filepath.Join(m.p.ServerDir, "mods")
	must(m.t, os.Rename(filepath.Join(dir, from), filepath.Join(dir, to)))
}

// staysOff checks that the owner, who turns easyauth.jar off now, finds it so after an apply.
func staysOff(t *testing.T, m *machine, r *running) {
	t.Helper()
	m.renameMod("easyauth.jar", "easyauth.jar.disabled")
	p, err := r.UpdatePlan(t.Context())
	must(t, err)
	if len(p.Mods) != 0 {
		t.Errorf("the plan has %+v", p.Mods)
	}
	r.apply(api.ApplyRequest{})
	if got := m.mods(); !slices.Contains(got, "easyauth.jar.disabled") {
		t.Errorf("turned on again: %q", got)
	}
}

// A restore, or its owner, turns on again a mod that a change turned off: from then on, it
// is off only if its owner turned it off.
func TestTurnedOffByTheOwnerStaysOff(t *testing.T) {
	t.Parallel()
	for name, on := range map[string]func(*machine, *running, string){
		"a restore": func(m *machine, r *running, before string) {
			_, err := r.restore(api.RestoreRequest{Backup: before, Confirm: "26.3", NoBackup: true})
			must(t, err)
		},
		"by hand, seen by a plan": func(m *machine, r *running, _ string) {
			m.renameMod("easyauth.jar.disabled", "easyauth.jar")
			_, err := r.UpdatePlan(t.Context())
			must(t, err)
		},
		"by hand, seen by a start": func(m *machine, r *running, _ string) {
			m.renameMod("easyauth.jar.disabled", "easyauth.jar")
			must(t, r.Restart(t.Context(), api.StopOptions{}))
			r.until("running")
			r.free()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, r, before := withEasyauthOff(t)
			on(m, r, before)
			if got := m.state().Get().Updates.ByChange; len(got) != 0 {
				t.Errorf("by change %q", got)
			}
			staysOff(t, m, r)
		})
	}
}

// The backup says what a change had turned off when it was made, and its restore brings
// that back, whatever was done since.
func TestRestoreBringsWhatAChangeTurnedOff(t *testing.T) {
	t.Parallel()
	m, r, before := withEasyauthOff(t)
	after := r.made(api.BackupRequest{})
	_, err := r.restore(api.RestoreRequest{Backup: before, Confirm: "26.3", NoBackup: true})
	must(t, err)
	_, err = r.restore(api.RestoreRequest{Backup: after, Confirm: "26.2", NoBackup: true})
	must(t, err)
	if got := m.state().Get().Updates.ByChange; !slices.Equal(got, []string{"easyauth.jar"}) {
		t.Errorf("by change %q", got)
	}
}

// A change undone leaves the list as it was, also with what it had turned on again.
func TestUndoneChangeKeepsWhatWasTurnedOff(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, easyauth1)
	m.o.findJava = onlyJava25
	m.failAfterReplacing("incompatible-mod")
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar.disabled": easyauth1.Jar})
	must(t, r.d.state.Update(func(s *state.State) { s.Updates.ByChange = []string{"easyauth.jar"} }))
	_, err := r.apply(api.ApplyRequest{})
	wantKey(t, err, "update.failed", "update.put_back")
	if got := m.state().Get().Updates.ByChange; !slices.Equal(got, []string{"easyauth.jar"}) {
		t.Errorf("by change %q", got)
	}
}

// A disk that fills during the backup of a change does not let its end be noted either.
// Room made later is enough: no restart of the service is needed.
func TestChangeAfterAFullDisk(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	r.shutdown()
	var full, arm atomic.Bool
	m.o.writeState = func(path string, data []byte, mode os.FileMode) error {
		if full.Load() {
			return syscall.ENOSPC
		}
		return fsutil.WriteAtomic(path, data, mode)
	}
	m.o.backupWrap = func(w io.Writer) io.Writer {
		if arm.Load() {
			full.Store(true)
			return fullDisk{}
		}
		return w
	}
	r = m.boot()
	arm.Store(true)
	_, err := r.apply(api.ApplyRequest{})
	wantKey(t, err, "backup.disk_full")
	if left, _ := filepath.Glob(filepath.Join(m.p.ServerDir, ".mcsctl", "change-*")); len(left) != 0 {
		t.Errorf("the downloads stay in the full disk: %q", left)
	}
	full.Store(false)
	arm.Store(false)
	p, err := r.UpdatePlan(t.Context())
	must(t, err)
	if len(p.Problems) != 0 {
		t.Errorf("problems %q", problemKeys(p.Problems))
	}
	_, err = r.apply(api.ApplyRequest{})
	must(t, err)
	m.changed()
}

// A change in "preparing" is of the operation that makes it: no settle forgets it.
func TestSettleLeavesTheChangeInProgress(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2)
	m.o.findJava = onlyJava25
	var r *running
	var kept bool
	m.o.cut = func(step string) bool {
		if step == "change:prepared" {
			r.d.settleChange()
			kept = m.state().Get().Change != nil
		}
		return false
	}
	r = m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	_, err := r.apply(api.ApplyRequest{})
	must(t, err)
	if !kept {
		t.Error("forgotten")
	}
}

// What was downloaded is on disk, all with one sync, before the change is noted as replacing.
func TestDownloadsAreSyncedFirst(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1, easyauth2, luckperms)
	var synced [][]string
	fail := error(syscall.EIO)
	r.d.o.syncTree = func(dir *os.File) error {
		if c := m.state().Get().Change; c != nil {
			t.Errorf("noted before: %+v", c)
		}
		jars, err := filepath.Glob(filepath.Join(dir.Name(), "new", "*.jar"))
		must(t, err)
		synced = append(synced, jars)
		return fail
	}
	before := m.mods()
	_, err := r.apply(api.ApplyRequest{})
	wantKey(t, err, "daemon.cannot_use")
	if got := m.mods(); !slices.Equal(got, before) || len(r.backups().Page.Items) != 0 {
		t.Errorf("it went on: %q", got)
	}
	m.changed()
	fail = nil
	_, err = r.apply(api.ApplyRequest{})
	must(t, err)
	if len(synced) != 2 || len(synced[1]) != 3 {
		t.Errorf("synced %q", synced)
	}
}

// What is applied is what was shown: if Modrinth has something else by then, nothing is
// touched, and the plan made next can be agreed to. A client that says nothing goes on.
func TestAnotherPlanIsNotApplied(t *testing.T) {
	t.Parallel()
	lithium0 := modVersion("LiTh0000", "gvQqBUqZ", "Lithium", "0.13.0", -1, "26.2")
	for name, tt := range map[string]struct {
		plan func(*running) (api.ChangePlan, error)
		do   func(r *running, plan string) error
		mods []string
	}{
		"upgrade": {
			func(r *running) (api.ChangePlan, error) { return r.UpgradePlan(t.Context(), "26.2", false) },
			func(r *running, plan string) error {
				_, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2", Plan: plan})
				return err
			},
			[]string{"easyauth.jar.disabled", "lithium.jar.disabled", "own.jar"},
		},
		"update": {
			func(r *running) (api.ChangePlan, error) { return r.UpdatePlan(t.Context()) },
			func(r *running, plan string) error { _, err := r.apply(api.ApplyRequest{Plan: plan}); return err },
			[]string{"EaSy0002.jar", "LuCk0001.jar", "lithium.jar", "own.jar"},
		},
	} {
		for _, says := range []bool{true, false} {
			t.Run(fmt.Sprint(name, " ", says), func(t *testing.T) {
				t.Parallel()
				m, r, s := withUpdates(t, lithium0, lithium1, lithium2, easyauth1, easyauth2, luckperms)
				m.world("a")
				if name == "upgrade" {
					m.fakeGame("26.2")
				}
				shown, err := tt.plan(r)
				must(t, err)
				if again, err := tt.plan(r); err != nil || again.ID != shown.ID || shown.ID == "" {
					t.Fatalf("the same plan is %q and %q, %v", shown.ID, again.ID, err)
				}
				s.Set(lithium1, easyauth1, easyauth2, luckperms) // those of Lithium are withdrawn
				server := tree(t, m.p.ServerDir)
				id := ""
				if says {
					wantKey(t, tt.do(r, shown.ID), "update.plan_changed")
					if !reflect.DeepEqual(tree(t, m.p.ServerDir), server) || len(r.backups().Page.Items) != 0 {
						t.Error("something was touched")
					}
					now, err := tt.plan(r)
					must(t, err)
					id = now.ID
				}
				must(t, tt.do(r, id))
				if got := m.mods(); !slices.Equal(got, tt.mods) {
					t.Errorf("mods %q, want %q", got, tt.mods)
				}
				m.changed()
			})
		}
	}
}

// Whatever a person reads in the plan is in its ID, and what changes by itself is not.
func TestPlanID(t *testing.T) {
	t.Parallel()
	plan := api.ChangePlan{Kind: "upgrade", From: "26.3", To: "26.2"}
	id := planID(plan, "a")
	for name, other := range map[string]string{
		"combination": planID(plan, "b"),
		"off":         planID(api.ChangePlan{Kind: "upgrade", From: "26.3", To: "26.2", Off: []state.Jar{own}}, "a"),
		"unsaved":     planID(api.ChangePlan{Kind: "upgrade", From: "26.3", To: "26.2", Unsaved: []api.SetAside{{Dir: "x"}}}, "a"),
	} {
		if other == id {
			t.Errorf("another %s has the same ID", name)
		}
	}
	plan.Players, plan.Problems, plan.Free, plan.ID = &api.Players{Online: 1}, []i18n.Message{{Key: "x"}}, &api.FreeOffer{Bytes: 1}, "x"
	if planID(plan, "a") != id {
		t.Error("the players or the room change it")
	}
}
