package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/state"
)

func (r *running) revertPlan() api.ModsPlan {
	r.t.Helper()
	p, err := r.RevertPlan(r.t.Context())
	must(r.t, err)
	return p
}

// revert undoes the last changes applied with the plan that there is now, unless req has one.
func (r *running) revert(req api.ApplyModsRequest) ([]api.Progress, error) {
	r.t.Helper()
	if req.Plan == "" {
		req.Plan = r.revertPlan().ID
	}
	var got []api.Progress
	err := r.RevertMods(r.t.Context(), req, func(p api.Progress) { got = append(got, p) })
	return got, err
}

// applied is a server with the changes of allMarked in place, and its mods before them.
func applied(t *testing.T, m *machine, r *running) (before map[string]string) {
	t.Helper()
	allMarked(t, m, r)
	before = m.modsView()
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	return before
}

func TestRevertMods(t *testing.T) {
	t.Parallel()
	m := markable(t, nil)
	r := m.stoppedServer()
	before := applied(t, m, r)
	if l := r.listed(); !l.Undo || len(l.NoUndo) != 0 {
		t.Errorf("undo %v %+v", l.Undo, l.NoUndo)
	}
	// Pending changes stay as they are; the plan says which make no sense afterwards.
	must(t, r.mark(mods.ActionDisable, "stays.jar"))
	must(t, r.mark(mods.ActionDisable, "LuCk0001.jar"))
	must(t, r.mark(mods.ActionEnable, "own.jar.disabled"))
	r.byChange("extra.jar", "own.jar", "other.jar")

	p := r.revertPlan()
	if p.Undoes == nil || p.Undoes.User != me(t) || !strings.Contains(strings.ToLower(p.Undoes.Names), "lithium") {
		t.Errorf("undoes %+v", p.Undoes)
	}
	if got := problemKeys(p.Notes); !slices.Equal(got, []string{"mods.revert_keeps"}) || len(p.Problems) != 0 || p.Backup {
		t.Errorf("notes %q, problems %+v, backup %v", got, p.Problems, p.Backup)
	}
	var updates []string
	for _, u := range p.Updates {
		updates = append(updates, u.File+" "+u.From+">"+u.To)
	}
	if want := []string{"EaSy0002.jar 2.0.0>1.0.0", "LiTh0002.jar 0.15.0>0.14.0", "gone.jar >1"}; !slices.Equal(updates, want) {
		t.Errorf("updates %q, want %q", updates, want)
	}
	files := func(jars []state.Jar) (out []string) {
		for _, j := range jars {
			out = append(out, j.File)
		}
		return out
	}
	if got := files(p.Removed); !slices.Equal(got, []string{"LuCk0001.jar"}) {
		t.Errorf("removed %q", got)
	}
	if got := files(p.Off); !slices.Equal(got, []string{"extra.jar"}) {
		t.Errorf("off %q", got)
	}
	if len(p.Enabled) != 1 || p.Enabled[0].File != "own.jar.disabled" {
		t.Errorf("enabled %+v", p.Enabled)
	}
	if len(p.Stale) != 1 || p.Stale[0].File != "LuCk0001.jar" || p.Stale[0].Why != string(mods.Gone) {
		t.Errorf("stale %+v", p.Stale)
	}
	if len(p.Done) != 1 || p.Done[0].File != "own.jar.disabled" {
		t.Errorf("done %+v", p.Done)
	}

	ps, err := r.revert(api.ApplyModsRequest{Plan: p.ID})
	must(t, err)
	if last := ps[len(ps)-1].Step; last.Key != "mods.reverted" {
		t.Errorf("progress %s", steps(ps))
	}
	sameView(t, m.modsView(), before)
	r.wantPending("disable stays.jar", "disable LuCk0001.jar", "enable own.jar.disabled")
	st := m.state().Get()
	if st.ModsBefore != nil || st.NoUndo != opRevert || len(m.works()) != 0 || st.Change != nil && st.Change.Phase != changeConfirmed {
		t.Errorf("state %s, %q", jsonText(st), m.works())
	}
	if r.status().Phase != "running" {
		t.Errorf("phase %s", r.status().Phase)
	}
	if e := st.History[0]; e.Action != opRevert || e.User != me(t) || !strings.Contains(strings.ToLower(e.Detail), "lithium") {
		t.Errorf("history %+v", e)
	}
	if got := st.Updates.ByChange; !slices.Equal(got, []string{"other.jar"}) {
		t.Errorf("by change %q", got)
	}
	// Undoing is not undone.
	if l := r.listed(); l.Undo || !slices.Equal(problemKeys(l.NoUndo), []string{"mods.no_undo_" + opRevert}) {
		t.Errorf("undo %v %+v", l.Undo, l.NoUndo)
	}
	if p := r.revertPlan(); !slices.Equal(problemKeys(p.Problems), []string{"mods.no_undo_" + opRevert}) {
		t.Errorf("problems %+v", p.Problems)
	}
	_, err = r.revert(api.ApplyModsRequest{Plan: "x"})
	wantKey(t, err, "mods.no_undo_"+opRevert)
}

// Its backup is ticked when it takes away a mod that adds blocks.
func TestRevertBackup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth()
	r := m.stoppedServer()
	m.world("a")
	m.addMods(map[string][]byte{"blocks.jar.disabled": contentJar("blocks", "1")})
	must(t, r.mark(mods.ActionEnable, "blocks.jar.disabled"))
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	p := r.revertPlan()
	if !p.Backup || !slices.Equal(p.Lost, []string{"blocks"}) {
		t.Errorf("backup %v, lost %q", p.Backup, p.Lost)
	}
	ps, err := r.revert(api.ApplyModsRequest{})
	must(t, err)
	if got := r.backups().Page.Items; len(got) != 1 || got[0].Kind != backup.BeforeChange || ps[len(ps)-1].Step.Key != "mods.backed_up.reverted" {
		t.Errorf("backups %+v, progress %s", got, steps(ps))
	}
	if got := m.mods(); !slices.Equal(got, []string{"blocks.jar.disabled"}) {
		t.Errorf("mods %q", got)
	}
}

// Wherever the service dies, the next one leaves the mods all as the apply left them, with
// the way back, or all as before it.
func TestRevertCutAtEachPhase(t *testing.T) {
	t.Parallel()
	var all []string
	{
		var mu sync.Mutex
		var on atomic.Bool
		m := markable(t, func(step string) bool {
			if on.Load() && strings.HasPrefix(step, "change:") {
				mu.Lock()
				all = append(all, step)
				mu.Unlock()
			}
			return false
		})
		r := m.stoppedServer()
		applied(t, m, r)
		on.Store(true)
		_, err := r.revert(api.ApplyModsRequest{})
		must(t, err)
		if len(all) != 2+8+4 {
			t.Fatalf("steps %q", all)
		}
	}
	for _, ran := range []bool{true, false} {
		for _, step := range all {
			t.Run(fmt.Sprintf("%s ran %v", step, ran), func(t *testing.T) {
				t.Parallel()
				var cut, armed atomic.Bool
				var m *machine
				m = markable(t, func(s string) bool {
					if !armed.Load() {
						return false
					}
					if s == "change:replaced" && step == "change:starting" && !cut.Load() { // Java is launched and never says "Done ("
						must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte("FAKE_MODE=slow\nFAKE_DELAY=1h\n"), 0o644))
					}
					return s == step && !cut.Swap(true)
				})
				r := m.stoppedServer()
				before := applied(t, m, r)
				if !ran {
					must(t, r.Stop(t.Context(), api.StopOptions{}))
				}
				after := m.modsView()
				armed.Store(true)
				if _, err := r.revert(api.ApplyModsRequest{}); err == nil || !cut.Load() {
					t.Fatalf("not cut: %v", err)
				}
				r.shutdown()
				os.Remove(filepath.Join(m.p.ServerDir, "fake.env"))
				mine := filepath.Join(m.p.ServerDir, "mods", "copied.jar")
				must(t, os.WriteFile(mine, []byte("mine"), 0o644))
				r = m.boot()
				t.Cleanup(func() {
					if t.Failed() {
						t.Log(m.logged())
					}
				})
				eventually(t, "it is settled", func() bool {
					return m.state().Get().Change == nil && r.status().Operation == nil
				})
				kept := step == "change:started" || step == "change:confirmed"
				if ran || kept {
					r.until("running")
				} else if st := r.status(); st.Phase != "stopped" {
					t.Errorf("phase %s", st.Phase)
				}
				if data, err := os.ReadFile(mine); err != nil || string(data) != "mine" {
					t.Errorf("the jar of another: %q, %v", data, err)
				}
				if kept {
					must(t, os.Remove(mine))
					sameView(t, m.modsView(), before)
					if st := m.state().Get(); st.ModsBefore != nil || len(m.works()) != 0 {
						t.Errorf("state %s, %q", jsonText(st), m.works())
					}
					return
				}
				view := m.modsView()
				delete(view, "copied.jar")
				sameView(t, view, after)
				if l := r.listed(); !l.Undo || len(m.works()) != 1 {
					t.Fatalf("undo %v %+v, %q", l.Undo, l.NoUndo, m.works())
				}
				// It can be tried again, and the jar copied meanwhile stays.
				_, err := r.revert(api.ApplyModsRequest{})
				must(t, err)
				must(t, os.Remove(mine))
				sameView(t, m.modsView(), before)
			})
		}
	}
}

// What it would touch is checked by content: a jar changed by hand, or a file where one goes,
// stops it before anything stops; a jar copied meanwhile does not.
func TestRevertRefused(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		touch func(m *machine)
		keys  []string
	}{
		"changed by hand": {func(m *machine) {
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mods", "LiTh0002.jar"), modrinthtest.FabricJar("lithium", "9"), 0o644))
		}, []string{"mods.revert_changed"}},
		"a disabled one changed": {func(m *machine) {
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mods", "own.jar.disabled"), []byte("mine"), 0o644))
		}, []string{"mods.revert_changed"}},
		"one gone": {func(m *machine) {
			must(t, os.Remove(filepath.Join(m.p.ServerDir, "mods", "extra.jar")))
		}, []string{"mods.revert_changed"}},
		"in the way": {func(m *machine) {
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mods", "gone.jar"), []byte("mine"), 0o644))
		}, []string{"mods.name_taken"}},
		"a kept one changed": {func(m *machine) {
			must(t, os.WriteFile(filepath.Join(m.works()[0], "old", "mods", "lithium.jar"), []byte("mine"), 0o644))
		}, []string{"mods.revert_changed"}},
		"a kept one gone": {func(m *machine) {
			must(t, os.Remove(filepath.Join(m.works()[0], "old", "mods", "lithium.jar")))
		}, []string{"mods.revert_lost"}},
		"a new jar": {func(m *machine) {
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mods", "new.jar"), modrinthtest.FabricJar("new", "1"), 0o644))
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := markable(t, nil)
			r := m.stoppedServer()
			before := applied(t, m, r)
			plan := r.revertPlan()
			tt.touch(m)
			touched := m.modsView()
			l := r.listed()
			if got := problemKeys(l.NoUndo); !slices.Equal(got, tt.keys) || l.Undo != (tt.keys == nil) {
				t.Errorf("undo %v %+v", l.Undo, l.NoUndo)
			}
			_, err := r.revert(api.ApplyModsRequest{Plan: plan.ID})
			if tt.keys == nil {
				must(t, err)
				view := m.modsView()
				if view["new.jar"] == "" {
					t.Error("the new jar is gone")
				}
				delete(view, "new.jar")
				sameView(t, view, before)
				return
			}
			wantKey(t, err, tt.keys...)
			if got := problemKeys(r.revertPlan().Problems); !slices.Equal(got, tt.keys) {
				t.Errorf("problems %q", got)
			}
			sameView(t, m.modsView(), touched)
			if st := m.state().Get(); st.ModsBefore == nil || st.Change != nil || r.status().Phase != "running" {
				t.Errorf("state %s", jsonText(st))
			}
		})
	}
}

// Another apply, a restore, an update, a change of version or a new setup end the way back,
// and its jars go.
func TestNoRevertAfter(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		versions []modrinthtest.Version
		then     func(m *machine, r *running) error
		why      string
	}{
		"an update": {[]modrinthtest.Version{lithium1, lithium2, easyauth1}, func(_ *machine, r *running) error {
			_, err := r.apply(api.ApplyRequest{})
			return err
		}, opUpdate},
		"a change of version": {[]modrinthtest.Version{lithium1, lithium3, easyauth1}, func(m *machine, r *running) error {
			m.fakeGame("26.3.1")
			m.down.offer("26.3.1")
			_, err := r.upgrade(api.UpgradeRequest{Version: "26.3.1", Confirm: "26.3.1"})
			return err
		}, opUpgrade},
		"a restore": {[]modrinthtest.Version{lithium1, easyauth1}, func(m *machine, r *running) error {
			_, err := r.restore(api.RestoreRequest{Backup: r.backups().Page.Items[0].ID, NoBackup: true})
			return err
		}, opRestore},
		"other changes": {[]modrinthtest.Version{lithium1, easyauth1}, func(_ *machine, r *running) error {
			if err := r.mark(mods.ActionDisable, "easyauth.jar"); err != nil {
				return err
			}
			_, err := r.applyMods(api.ApplyModsRequest{})
			return err
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, r, _ := withUpdates(t, tt.versions...)
			m.world("a")
			r.made(api.BackupRequest{})
			must(t, r.mark(mods.ActionDisable, "own.jar"))
			_, err := r.applyMods(api.ApplyModsRequest{})
			must(t, err)
			first := m.state().Get().ModsBefore.ID
			must(t, tt.then(m, r))
			eventually(t, "it is settled", func() bool { return m.state().Get().Change == nil && r.status().Operation == nil })
			st := m.state().Get()
			for _, w := range m.works() {
				if filepath.Base(w) == "change-"+first {
					t.Errorf("left %s", w)
				}
			}
			if tt.why == "" {
				if st.ModsBefore == nil || st.ModsBefore.ID == first || !r.listed().Undo {
					t.Errorf("state %s", jsonText(st))
				}
				return
			}
			l := r.listed()
			if st.ModsBefore != nil || st.NoUndo != tt.why || l.Undo || !slices.Equal(problemKeys(l.NoUndo), []string{"mods.no_undo_" + tt.why}) {
				t.Errorf("state %s, listed %+v", jsonText(st), l.NoUndo)
			}
			_, err = r.revert(api.ApplyModsRequest{Plan: "x"})
			wantKey(t, err, "mods.no_undo_"+tt.why)
		})
	}
}

// A new setup forgets the way back of the server of before, and its jars.
func TestNoRevertAfterSetup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth()
	work := filepath.Join(m.p.ServerDir, ".mcsctl", "change-x", "old", "mods")
	must(t, os.MkdirAll(work, 0o755))
	m.saveState(func(s *state.State) {
		s.ModsBefore, s.NoUndo = &state.ModsBefore{ID: "x", Moves: []state.Move{{From: "mods/a.jar", To: ".mcsctl/change-x/old/mods/a.jar"}}}, opRestore
	})
	r := m.boot()
	_, err := r.setup(api.SetupRequest{AcceptEULA: true, Loader: "fabric"})
	must(t, err)
	if st := m.state().Get(); st.ModsBefore != nil || st.NoUndo != "" || len(m.works()) != 0 {
		t.Errorf("state %s, %q", jsonText(st), m.works())
	}
	if l := r.listed(); l.Undo || !slices.Equal(problemKeys(l.NoUndo), []string{"mods.no_undo"}) {
		t.Errorf("undo %v %+v", l.Undo, l.NoUndo)
	}
}

// If Minecraft does not start once undone, the jars that the apply left come back, and the
// way back stays.
func TestRevertThatDoesNotStart(t *testing.T) {
	t.Parallel()
	for _, both := range []bool{false, true} {
		t.Run(fmt.Sprintf("both %v", both), func(t *testing.T) {
			t.Parallel()
			var armed atomic.Bool
			var m *machine
			m = markable(t, func(step string) bool {
				env := filepath.Join(m.p.ServerDir, "fake.env")
				switch {
				case !armed.Load():
				case step == "change:replaced":
					must(t, os.WriteFile(env, []byte("FAKE_MODE=crash-early\n"), 0o644))
				case step == "change:restoring:1" && !both:
					os.Remove(env)
				}
				return false
			})
			r := m.stoppedServer()
			applied(t, m, r)
			after, first := m.modsView(), m.state().Get().ModsBefore.ID
			armed.Store(true)
			_, err := r.revert(api.ApplyModsRequest{})
			if both {
				wantKey(t, err, "update.failed", "mods.put_back", "supervisor.crashed_starting", "mods.stays_stopped")
			} else {
				wantKey(t, err, "update.failed", "mods.put_back")
			}
			sameView(t, m.modsView(), after)
			st := r.status()
			if want := map[bool]string{true: "stopped", false: "running"}[both]; st.Phase != want || hasWarning(st, "mods.down") != both {
				t.Errorf("status %+v", st)
			}
			if b := m.state().Get().ModsBefore; b == nil || b.ID != first || len(m.works()) != 1 || !r.listed().Undo {
				t.Errorf("way back %+v, %q", b, m.works())
			}
		})
	}
}

// It needs no room but that of its backup, and the room that its jars take is said.
func TestRevertOnAFullDisk(t *testing.T) {
	t.Parallel()
	m := markable(t, nil)
	disk := m.onDisk(100 << 30)
	r := m.stoppedServer()
	m.world("a")
	before := applied(t, m, r)
	disk.fill(1)
	p := r.revertPlan()
	if got := problemKeys(p.Problems); !slices.Equal(got, []string{"backup.no_space", "mods.undo_space"}) || len(p.NoBackup.Problems) != 0 {
		t.Errorf("problems %q, without a backup %+v", got, p.NoBackup.Problems)
	}
	yes, no := true, false
	_, err := r.revert(api.ApplyModsRequest{Plan: p.ID, Backup: &yes})
	wantKey(t, err, "backup.no_space", "mods.undo_space")
	_, err = r.revert(api.ApplyModsRequest{Plan: p.ID, Backup: &no})
	must(t, err)
	sameView(t, m.modsView(), before)
}

// A stuck undo says which jars are the kept ones of before, and how to keep them.
func TestStuckRevert(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	var m *machine
	m = markable(t, func(step string) bool {
		if armed.Load() && step == "change:replaced" {
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte("FAKE_MODE=crash-early\n"), 0o644))
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mods", "LiTh0002.jar"), []byte("mine"), 0o644))
		}
		return false
	})
	r := m.stoppedServer()
	applied(t, m, r)
	kept := m.works()[0]
	armed.Store(true)
	_, err := r.revert(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.stuck_revert")
	st := r.status()
	i := slices.IndexFunc(st.Warnings, func(w i18n.Message) bool { return w.Key == "mods.stuck_revert" })
	if i < 0 || !slices.Contains(st.Warnings[i].Args, kept) {
		t.Errorf("warnings %+v, kept %s", st.Warnings, kept)
	}
}

// While an apply runs, the list says so, not that one was cut short.
func TestNoRevertWhileItApplies(t *testing.T) {
	t.Parallel()
	var r *running
	var seen []string
	var armed atomic.Bool
	m := markable(t, func(step string) bool {
		if armed.Load() && step == "change:replacing:1" {
			l, err := r.Mods(t.Context())
			must(t, err)
			seen = problemKeys(l.NoUndo)
		}
		return false
	})
	r = m.stoppedServer()
	applied(t, m, r)
	must(t, r.mark(mods.ActionDisable, "stays.jar"))
	armed.Store(true)
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if !slices.Equal(seen, []string{"daemon.busy_mods"}) {
		t.Errorf("no undo %q", seen)
	}
}

// An update that fails and is put back by its own backup ends the undo with its own reason.
func TestNoRevertAfterAFailedUpdate(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	m.world("a")
	must(t, r.mark(mods.ActionDisable, "own.jar"))
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	env := filepath.Join(m.p.ServerDir, "fake.env")
	r.d.o.cut = func(step string) bool {
		switch step {
		case "change:replaced":
			must(t, os.WriteFile(env, []byte("FAKE_MODE=crash-early\n"), 0o644))
		case "starting":
			os.Remove(env)
		}
		return false
	}
	if _, err := r.apply(api.ApplyRequest{}); err == nil {
		t.Fatal("it went well")
	}
	eventually(t, "it is settled", func() bool { return r.status().Operation == nil })
	if st := m.state().Get(); st.ModsBefore != nil || st.NoUndo != "failed_"+opUpdate {
		t.Errorf("state %s", jsonText(st))
	}
	if l := r.listed(); !slices.Equal(problemKeys(l.NoUndo), []string{"mods.no_undo_failed_update"}) {
		t.Errorf("no undo %+v", l.NoUndo)
	}
}
