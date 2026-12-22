// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/state"
)

// failAfterReplacing makes the fake Minecraft fail in mode once a change has replaced the
// files, after its backup; more are other lines of fake.env.
func (m *machine) failAfterReplacing(mode string, more ...string) {
	env := strings.Join(append([]string{"FAKE_MODE=" + mode}, more...), "\n") + "\n"
	m.o.cut = func(step string) bool {
		if step == "change:replaced" {
			must(m.t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte(env), 0o644))
		}
		return false
	}
}

// failingUpgrade is upgradable(t, "26.2") whose new version fails in mode.
func failingUpgrade(t *testing.T, mode string) (*machine, *running) {
	return failingUpgradeOf(newMachine(t), mode)
}

func failingUpgradeOf(m *machine, mode string, more ...string) (*machine, *running) {
	m.modrinth()
	m.o.findJava = onlyJava25
	m.failAfterReplacing(mode, more...)
	r := m.stoppedServer()
	m.world("a")
	m.fakeGame("26.2")
	return m, r
}

// beforeChange is the backup made before a change.
func (r *running) beforeChange() string {
	r.t.Helper()
	var found []string
	for _, b := range r.backups().Page.Items {
		if b.Kind == backup.BeforeChange {
			found = append(found, b.ID)
		}
	}
	if len(found) != 1 {
		r.t.Fatalf("backups before a change %q", found)
	}
	return found[0]
}

// restoredAfter checks that a change that failed with the reason key, which names
// detail, left the server as it was, running, and what was tried as failed.
func restoredAfter(t *testing.T, m *machine, r *running, ps []api.Progress, err error, key, detail string) {
	t.Helper()
	wantKey(t, err, "update.failed", "update.put_back")
	if why := api.First(err).Args; len(why) != 1 || !strings.Contains(why[0], key) || !strings.Contains(why[0], detail) {
		t.Errorf("why %q", why)
	}
	if !slices.ContainsFunc(ps, func(p api.Progress) bool { return p.Warning.Key == "update.log_tail" && p.Warning.Args[0] != "" }) {
		t.Errorf("progress %+v", ps)
	}
	if msgs := api.Messages(err); len(msgs) > 1 && msgs[1].Args[0] != r.beforeChange() {
		t.Errorf("put back %+v", msgs[1])
	}
	if st := r.status(); st.Phase != "running" {
		t.Errorf("phase %s", st.Phase)
	}
	if got := m.state().Get().Updates.Failed; len(got) != 1 {
		t.Errorf("failed %q", got)
	}
	if left := m.restoring(); len(left) != 0 {
		t.Errorf("left %q", left)
	}
	m.changed()
}

// A new version that does not start puts back the backup, and says why.
func TestFailedUpgradeRestores(t *testing.T) {
	t.Parallel()
	m, r := failingUpgrade(t, "incompatible-mod")
	world, man := view(t, filepath.Join(m.p.ServerDir, "world")), m.manifest()
	launcher, err := os.ReadFile(filepath.Join(m.p.ServerDir, instance.LaunchJar(man)))
	must(t, err)
	ps, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
	restoredAfter(t, m, r, ps, err, "supervisor.mods", "fabric-api")
	sameView(t, view(t, filepath.Join(m.p.ServerDir, "world")), world)
	if got := m.manifest(); !reflect.DeepEqual(got, man) {
		t.Errorf("manifest %+v, was %+v", got, man)
	}
	if now, err := os.ReadFile(filepath.Join(m.p.ServerDir, instance.LaunchJar(man))); err != nil || !bytes.Equal(now, launcher) {
		t.Errorf("another launcher: %v", err)
	}
	plan, err := r.UpgradePlan(t.Context(), "26.2", false)
	must(t, err)
	if !plan.FailedBefore {
		t.Errorf("plan %+v", plan)
	}
}

func TestJavaExitsBeforeDone(t *testing.T) {
	t.Parallel()
	m, r := failingUpgrade(t, "crash-early")
	ps, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
	restoredAfter(t, m, r, ps, err, "supervisor.crashed_starting", "1")
	if man := m.manifest(); man.GameVersion != "26.3" {
		t.Errorf("manifest %+v", man)
	}
}

func TestFailedUpdateRestoresMods(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2, easyauth1, easyauth2)
	m.o.findJava = onlyJava25
	m.failAfterReplacing("incompatible-mod")
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar, "own.jar": modrinthtest.FabricJar("own", "1")})
	mods := view(t, filepath.Join(m.p.ServerDir, "mods"))
	ps, err := r.apply(api.ApplyRequest{})
	restoredAfter(t, m, r, ps, err, "supervisor.mods", "fabric-api")
	sameView(t, view(t, filepath.Join(m.p.ServerDir, "mods")), mods)
}

// A change whose start passes its limit is put back.
func TestSlowStartRestores(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth()
	m.o.findJava = onlyJava25
	m.o.startTimeout = time.Millisecond
	r := m.stoppedServer()
	m.fake("slow", "1s")
	ps, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
	restoredAfter(t, m, r, ps, err, "supervisor.slow_start", "")
	if man := m.manifest(); man.GameVersion != "26.3" {
		t.Errorf("manifest %+v", man)
	}
}

// A backup that cannot be put back leaves the change stuck, with the steps to take by
// hand, and nothing launches Java; a restore by hand ends it.
// stuckUpdate is a stopped server whose update failed and whose backup could not be put
// back, while broken is set.
func stuckUpdate(t *testing.T) (*machine, *running, *atomic.Bool) {
	var broken atomic.Bool
	broken.Store(true)
	m := newMachine(t)
	m.o.extractWrap = func(w io.Writer) io.Writer {
		if broken.Load() {
			return fullDisk{}
		}
		return w
	}
	m.modrinth(lithium1, lithium2, easyauth1)
	m.o.findJava = onlyJava25
	m.failAfterReplacing("incompatible-mod")
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar})
	_, err := r.apply(api.ApplyRequest{})
	wantKey(t, err, "update.failed", "update.stuck")
	return m, r, &broken
}

func TestRollbackFailsLeavesClearSteps(t *testing.T) {
	t.Parallel()
	m, r, broken := stuckUpdate(t)
	var err error
	id := r.beforeChange()
	c := m.state().Get().Change
	if c == nil || c.Phase != "stuck" || c.Backup != id || len(c.Reason) == 0 {
		t.Fatalf("change %+v", c)
	}
	stuck := func() *i18n.Message {
		for _, w := range r.status().Warnings {
			if w.Key == "update.stuck" {
				return &w
			}
		}
		return nil
	}
	w := stuck()
	if w == nil {
		t.Fatalf("warnings %+v", r.status().Warnings)
	}
	text := i18n.New("en").M(*w)
	archive := backup.Store{Dir: m.backupsDir()}.Path(id)
	fresh := m.p.ServerDir + "-" + id
	server := m.p.ServerDir
	for _, want := range []string{
		"mcsctl backup restore " + id,
		"sudo -u minecraft mkdir " + fresh + " && sudo -u minecraft tar -xzf " + archive + " -C " + fresh,
		"sudo -u minecraft mv -T " + server + " " + server + "-failed-" + id + " && sudo -u minecraft mv -T " + fresh + " " + server,
		"mcsctl-backup.json",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%q lacks %q", text, want)
		}
	}
	if _, err := os.Stat(archive); err != nil {
		t.Error(err)
	}
	// minecraft owns the folder of the server, and could leave a link there for root.
	for _, lang := range []string{"en", "es"} {
		for _, part := range strings.Split(i18n.New(lang).M(*w), "sudo ")[1:] {
			if !strings.HasPrefix(part, "-u minecraft ") && !strings.HasPrefix(part, "systemctl ") {
				t.Errorf("%s: as root: %s", lang, part)
			}
		}
	}

	// Nothing launches Java: not a person, nor the service when it starts.
	wantKey(t, r.Start(t.Context()), "update.unfinished")
	r.shutdown()
	r = m.boot()
	eventually(t, "the start of the service is over", func() bool { return r.status().Operation == nil })
	if st := r.status(); st.Phase == "running" || st.Phase == "starting" {
		t.Errorf("phase %s", st.Phase)
	}
	_, err = r.apply(api.ApplyRequest{})
	wantKey(t, err, "update.unfinished")
	_, err = r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
	wantKey(t, err, "update.unfinished")

	broken.Store(false)
	_, err = r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	if c := m.state().Get().Change; c != nil {
		t.Errorf("change %+v", c)
	}
	if w := stuck(); w != nil {
		t.Errorf("warning %+v", w)
	}
	p, err := r.UpdatePlan(t.Context())
	must(t, err)
	if slices.Contains(problemKeys(p.Problems), "update.unfinished") {
		t.Errorf("problems %+v", p.Problems)
	}
	m.changed()
}

// While a change is stuck, retention keeps its backup.
func TestStuckBackupIsKept(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	m.writeConfig("[backups]\nkeep = 2\n")
	r := m.stoppedServer()
	id := r.made(api.BackupRequest{Temp: true})
	must(t, r.d.state.Update(func(s *state.State) {
		s.Change = &state.Change{ID: "x", Kind: opUpgrade, Phase: "stuck", From: "26.3", To: "26.2", Backup: id}
	}))
	var temps []string
	for range 3 {
		c.tick()
		temps = append(temps, r.made(api.BackupRequest{Temp: true}))
	}
	if got, want := ids(r.backups()), []string{temps[2], temps[1], id}; !slices.Equal(got, want) {
		t.Errorf("backups %q, want %q", got, want)
	}
}

// The backup of a change that is stuck is neither offered to make room nor deleted.
func TestStuckBackupIsNotDeleted(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	r := m.stoppedServer()
	id := r.made(api.BackupRequest{Temp: true})
	c.tick()
	old := r.made(api.BackupRequest{Temp: true})
	c.tick()
	last := r.made(api.BackupRequest{Temp: true})
	set := func(change *state.Change) {
		must(t, r.d.state.Update(func(s *state.State) { s.Change = change }))
	}
	set(&state.Change{ID: "x", Kind: opUpgrade, Phase: "stuck", From: "26.3", To: "26.2", Backup: id})
	wantCode(t, r.DeleteBackup(t.Context(), id), http.StatusConflict, "backup.of_change")
	if err := r.FreeBackups(t.Context(), []string{id}); err != api.ErrFreeChanged {
		t.Errorf("freed: %v", err)
	}
	store := r.d.store(m.backupsDir())
	_, err := r.d.room("backup.no_space", store.Dir, 1<<62, &store)
	if e, ok := errors.AsType[*api.Error](err); !ok || e.Free != nil {
		t.Fatalf("room %v", err)
	}
	r.d.o.freeSpace = func(string) (uint64, uint64, error) { return backup.Reserve(1<<40) + backup.Margin - 1, 1 << 40, nil }
	_, err = r.d.room("backup.no_space", store.Dir, 0, &store)
	if e, ok := errors.AsType[*api.Error](err); !ok || e.Free == nil || !slices.Equal(e.Free.IDs, []string{old}) {
		t.Errorf("room %v", err)
	}
	if got, want := ids(r.backups()), []string{last, old, id}; !slices.Equal(got, want) {
		t.Errorf("backups %q, want %q", got, want)
	}
	set(nil)
	must(t, r.DeleteBackup(t.Context(), id))
}

// A start that never ends is ended by the rollback, which puts the backup back.
func TestHungStartIsEnded(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.writeConfig("[server]\nstop_timeout = \"1s\"\n")
	m.o.startTimeout = time.Millisecond
	m, r := failingUpgradeOf(m, "slow", "FAKE_DELAY=1h")
	ps, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
	restoredAfter(t, m, r, ps, err, "supervisor.slow_start", "")
	if man := m.manifest(); man.GameVersion != "26.3" {
		t.Errorf("manifest %+v", man)
	}
}

// The tail of the log is only of a latest.log that the change's start wrote.
func TestLogTailIsOfTheNewLog(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.boot()
	dir := filepath.Join(m.p.ServerDir, "logs")
	must(t, os.MkdirAll(dir, 0o755))
	line := func(s string) string { return "[12:00:00] [Server thread/INFO]: " + s + "\n" }
	must(t, os.WriteFile(filepath.Join(dir, "2026-12-16-1.log"), []byte(line("older")), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "latest.log"), []byte(line("before")), 0o644))
	tail := func(phase string, mark state.LogMark) []string {
		return r.d.logTail(t.Context(), state.Change{Phase: phase, Log: mark}, 10)
	}
	mark := logMark(m.p.ServerDir)
	if got := tail("starting", mark); got != nil {
		t.Errorf("the same log: %q", got)
	}
	if got := tail("replacing", state.LogMark{}); got != nil {
		t.Errorf("Java did not run: %q", got)
	}
	if got := tail("starting", state.LogMark{}); len(got) != 1 || !strings.Contains(got[0], "before") {
		t.Errorf("no log before the start: %q", got)
	}
	must(t, os.Rename(filepath.Join(dir, "latest.log"), filepath.Join(dir, "2026-12-17-1.log")))
	must(t, os.WriteFile(filepath.Join(dir, "latest.log"), []byte(line("new")), 0o644))
	if got := tail("starting", mark); len(got) != 1 || !strings.Contains(got[0], "new") {
		t.Errorf("a new log: %q", got)
	}
}

// A backup folder that others could change is not restored from: the change is stuck.
func TestRollbackTrustsTheFolderLikeARestore(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth()
	m.o.findJava = onlyJava25
	m.o.cut = func(step string) bool {
		if step == "change:replaced" {
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte("FAKE_MODE=crash-early\n"), 0o644))
			must(t, os.Chmod(m.backupsDir(), 0o777))
		}
		return false
	}
	r := m.stoppedServer()
	m.world("a")
	_, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
	wantKey(t, err, "update.failed", "update.stuck_folder")
	if c := m.state().Get().Change; c == nil || c.Phase != "stuck" || !slices.ContainsFunc(c.Reason, func(m i18n.Message) bool { return m.Key == "backup.dir_unsafe" }) {
		t.Errorf("change %+v", c)
	}
	must(t, os.Chmod(m.backupsDir(), 0o750))
}

// The manual steps leave the server of the backup and no work of the change: the next
// start of the service forgets the stuck change, and only then (N1).
func TestStuckUndoneByHand(t *testing.T) {
	t.Parallel()
	for name, other := range map[string]bool{"the backup": false, "something else": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, r, _ := stuckUpdate(t)
			id := r.beforeChange()
			r.shutdown()
			server := m.p.ServerDir
			fresh := server + "-" + id
			must(t, os.Mkdir(fresh, 0o755))
			must(t, backup.ExtractWith(t.Context(), backup.Store{Dir: m.backupsDir()}.Path(id), fresh, -1, nil, backup.Disk{}))
			if other {
				man, err := instance.ReadManifest(fresh)
				must(t, err)
				man.LoaderVersion = "0.20.2"
				must(t, instance.WriteManifest(fresh, man))
			}
			must(t, os.Rename(server, server+"-failed-"+id))
			must(t, os.Rename(fresh, server))
			r = m.boot()
			if other {
				eventually(t, "the start of the service is over", func() bool { return r.status().Operation == nil })
				st := r.status()
				if c := m.state().Get().Change; c == nil || c.Phase != "stuck" || st.Phase == "running" || st.Phase == "starting" ||
					!slices.ContainsFunc(st.Warnings, func(w i18n.Message) bool { return w.Key == "update.stuck" }) {
					t.Errorf("change %+v, status %+v", c, st)
				}
				return
			}
			st := r.until("running")
			if c := m.state().Get().Change; c != nil || slices.ContainsFunc(st.Warnings, func(w i18n.Message) bool { return w.Key == "update.stuck" }) {
				t.Errorf("change %+v, warnings %+v", c, st.Warnings)
			}
			if !strings.Contains(m.logged(), "the stuck change") {
				t.Error("not logged")
			}
		})
	}
}
