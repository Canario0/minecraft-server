package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

// applyMods applies the plan that there is now, unless req has one.
func (r *running) applyMods(req api.ApplyModsRequest) ([]api.Progress, error) {
	r.t.Helper()
	if req.Plan == "" {
		req.Plan = r.modsPlan().ID
	}
	var got []api.Progress
	err := r.ApplyMods(r.t.Context(), req, func(p api.Progress) { got = append(got, p) })
	return got, err
}

func (m *machine) modsView() map[string]string {
	m.t.Helper()
	return view(m.t, filepath.Join(m.p.ServerDir, "mods"))
}

// kept are the downloads that wait for the next try.
func (m *machine) kept() []string {
	m.t.Helper()
	entries, err := os.ReadDir(filepath.Join(m.p.ServerDir, ".mcsctl", "mods-new"))
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// works are the folders of the changes that are left.
func (m *machine) works() []string {
	m.t.Helper()
	left, err := filepath.Glob(filepath.Join(m.p.ServerDir, ".mcsctl", "change-*"))
	must(m.t, err)
	return left
}

// allMarked marks on a server a removal, a disable, an enable, and two updates, one of them
// with a new dependency. The changes give afterAll.
func allMarked(t *testing.T, m *machine, r *running) {
	t.Helper()
	m.addMods(map[string][]byte{
		"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar, "own.jar": modrinthtest.FabricJar("own", "1"),
		"gone.jar": modrinthtest.FabricJar("gone", "1"), "extra.jar.disabled": modrinthtest.FabricJar("extra", "1"), "stays.jar": modrinthtest.FabricJar("stays", "1"),
	})
	must(t, r.mark(mods.ActionRemove, "gone.jar"))
	must(t, r.mark(mods.ActionDisable, "own.jar"))
	must(t, r.mark(mods.ActionEnable, "extra.jar.disabled"))
	must(t, r.mark(mods.ActionUpdate, "lithium.jar"))
	must(t, r.mark(mods.ActionUpdate, "easyauth.jar"))
}

var afterAll = []string{"EaSy0002.jar", "LiTh0002.jar", "LuCk0001.jar", "extra.jar", "own.jar.disabled", "stays.jar"}

// markable is a machine whose Modrinth has what allMarked needs, and that cuts at cut.
func markable(t *testing.T, cut func(string) bool) *machine {
	m := newMachine(t)
	m.writeConfig("[server]\nstop_timeout = \"2s\"\n")
	m.modrinth(lithium1, lithium2, easyauth1, easyauth2, luckperms)
	m.o.cut, m.o.saveWait = cut, 2*time.Second
	return m
}

func TestApplyMods(t *testing.T) {
	t.Parallel()
	m := markable(t, nil)
	r := m.stoppedServer()
	allMarked(t, m, r)
	r.byChange("own.jar", "extra.jar", "other.jar")
	before := m.modsView()
	ps, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if last := ps[len(ps)-1].Step; last.Key != "mods.done" {
		t.Errorf("progress %s", steps(ps))
	}
	if got := m.mods(); !slices.Equal(got, afterAll) {
		t.Errorf("mods %q", got)
	}
	r.wantPending()
	st := m.state().Get()
	if len(r.backups().Page.Items) != 0 || st.Change != nil || r.status().Phase != "running" || len(m.kept()) != 0 {
		t.Errorf("state %s, kept %q", jsonText(st), m.kept())
	}
	if e := st.History[0]; e.Action != opMods || e.User != me(t) || !strings.Contains(e.Detail, "lithium") {
		t.Errorf("history %+v", e)
	}
	if got := st.Updates.ByChange; !slices.Equal(got, []string{"other.jar"}) {
		t.Errorf("by change %q", got)
	}
	if st.ModsBefore == nil || len(m.works()) != 1 || filepath.Base(m.works()[0]) != "change-"+st.ModsBefore.ID {
		t.Fatalf("way back %+v, %q", st.ModsBefore, m.works())
	}
	old := view(t, filepath.Join(m.works()[0], "old", "mods"))
	for _, name := range []string{"gone.jar", "lithium.jar", "easyauth.jar"} {
		if old[name] != before[name] {
			t.Errorf("%s is not the one of before", name)
		}
	}

	// The next ones take the place of the way back.
	first := st.ModsBefore.ID
	must(t, r.mark(mods.ActionEnable, "own.jar.disabled"))
	_, err = r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if b := m.state().Get().ModsBefore; b == nil || b.ID == first || len(m.works()) != 1 {
		t.Errorf("way back %+v, %q", b, m.works())
	}
	r.shutdown()
	r = m.boot()
	r.until("running")
	if len(m.works()) != 1 {
		t.Errorf("the next service left %q", m.works())
	}
}

func TestApplyModsBackup(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	for name, tt := range map[string]struct {
		content bool
		ask     *bool
		want    int
	}{
		"by default none":          {false, nil, 0},
		"asked for":                {false, &yes, 1},
		"by default if blocks go":  {true, nil, 1},
		"not asked for all blocks": {true, &no, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.modrinth()
			r := m.stoppedServer()
			m.world("a")
			jar := modrinthtest.FabricJar("own", "1")
			if tt.content {
				jar = contentJar("own", "1")
			}
			m.addMods(map[string][]byte{"own.jar": jar})
			must(t, r.mark(mods.ActionRemove, "own.jar"))
			ps, err := r.applyMods(api.ApplyModsRequest{Backup: tt.ask})
			must(t, err)
			if got := r.backups().Page.Items; len(got) != tt.want || tt.want == 1 && got[0].Kind != backup.BeforeChange {
				t.Errorf("backups %+v", got)
			}
			if last := ps[len(ps)-1].Step; (last.Key == "mods.backed_up.done") != (tt.want == 1) {
				t.Errorf("last %+v", last)
			}
		})
	}
}

// Wherever the service dies, the next one leaves the mods all as before or all as asked.
func TestApplyModsCutAtEachPhase(t *testing.T) {
	t.Parallel()
	const moves = 3 + 1 + 1 + 3 // aside, off, on and new
	var all []string
	{
		var mu sync.Mutex
		m := markable(t, func(step string) bool {
			if strings.HasPrefix(step, "change:") {
				mu.Lock()
				all = append(all, step)
				mu.Unlock()
			}
			return false
		})
		r := m.stoppedServer()
		allMarked(t, m, r)
		_, err := r.applyMods(api.ApplyModsRequest{})
		must(t, err)
		if len(all) != 2+moves+4 {
			t.Fatalf("steps %q", all)
		}
	}
	for _, ran := range []bool{true, false} {
		for i, step := range all {
			t.Run(fmt.Sprintf("%s ran %v", step, ran), func(t *testing.T) {
				t.Parallel()
				var cut atomic.Bool
				var m *machine
				m = markable(t, func(s string) bool {
					if s == "change:replaced" && step == "change:starting" { // Java is launched and never says "Done ("
						must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte("FAKE_MODE=slow\nFAKE_DELAY=1h\n"), 0o644))
					}
					return s == step && !cut.Swap(true)
				})
				r := m.stoppedServer()
				allMarked(t, m, r)
				if ran {
					must(t, r.Start(t.Context()))
				}
				before := m.modsView()
				if _, err := r.applyMods(api.ApplyModsRequest{}); err == nil || !cut.Load() {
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
				kept := step == "change:started" || step == "change:confirmed"
				eventually(t, "it is settled", func() bool {
					return m.state().Get().Change == nil && r.status().Operation == nil
				})
				if want := ran || kept; want {
					r.until("running")
				} else if st := r.status(); st.Phase != "stopped" {
					t.Errorf("phase %s", st.Phase)
				}
				if data, err := os.ReadFile(mine); err != nil || string(data) != "mine" {
					t.Errorf("the jar of another: %q, %v", data, err)
				}
				must(t, os.Remove(mine))
				st := m.state().Get()
				if kept {
					if got := m.mods(); !slices.Equal(got, afterAll) {
						t.Errorf("mods %q", got)
					}
					r.wantPending()
					return
				}
				sameView(t, m.modsView(), before)
				if len(st.Pending) != 5 || st.ModsBefore != nil || len(st.Updates.Failed) != 0 || len(m.works()) != 0 {
					t.Errorf("state %s, %q", jsonText(st), m.works())
				}
				if touched := i >= 2; touched != (st.ModsFailed != nil) {
					t.Errorf("failure %+v", st.ModsFailed)
				}
			})
		}
	}
}

// Going back is cut too, at each move, and goes on in the next service.
func TestGoingBackCutAtEachMove(t *testing.T) {
	t.Parallel()
	for i := range 16 {
		step, ran := fmt.Sprintf("change:restoring:%d", i%8+1), i >= 8
		t.Run(fmt.Sprintf("%s ran %v", step, ran), func(t *testing.T) {
			t.Parallel()
			var cut atomic.Bool
			var m *machine
			m = markable(t, func(s string) bool {
				if s == "change:replaced" {
					must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte("FAKE_MODE=incompatible-mod\n"), 0o644))
				}
				return s == step && !cut.Swap(true)
			})
			r := m.stoppedServer()
			allMarked(t, m, r)
			if ran {
				must(t, r.Start(t.Context()))
			}
			before := m.modsView()
			if _, err := r.applyMods(api.ApplyModsRequest{}); err == nil || !cut.Load() {
				t.Fatalf("not cut: %v", err)
			}
			r.shutdown()
			must(t, os.Remove(filepath.Join(m.p.ServerDir, "fake.env")))
			r = m.boot()
			eventually(t, "it is undone", func() bool { return m.state().Get().Change == nil && r.status().Operation == nil })
			sameView(t, m.modsView(), before)
			if ran {
				r.until("running")
			} else if st := r.status(); st.Phase != "stopped" {
				t.Errorf("phase %s", st.Phase)
			}
		})
	}
}

// failingMods is a server with everything of allMarked, whose Minecraft fails in mode with
// the new files, and with the old ones too if both.
func failingMods(t *testing.T, mode string, ran, both bool, before ...func(*machine)) (*machine, *running) {
	var m *machine
	m = markable(t, func(step string) bool {
		env := filepath.Join(m.p.ServerDir, "fake.env")
		switch {
		case step == "change:replaced":
			must(t, os.WriteFile(env, []byte("FAKE_MODE="+mode+"\nFAKE_DELAY=1h\n"), 0o644))
		case step == "change:restoring:1" && !both:
			os.Remove(env)
		}
		return false
	})
	for _, f := range before {
		f(m)
	}
	r := m.stoppedServer()
	allMarked(t, m, r)
	if ran {
		must(t, r.Start(t.Context()))
	}
	return m, r
}

func TestFailedModsGoBack(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"incompatible-mod", "crash-early", "mod-crash", "slow"} {
		for _, ran := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s ran %v", mode, ran), func(t *testing.T) {
				t.Parallel()
				m, r := failingMods(t, mode, ran, false)
				before, plan := m.modsView(), r.modsPlan()
				if mode == "slow" {
					first := true
					r.d.o.startTimeout = time.Minute
					cut := r.d.o.cut
					r.d.o.cut = func(step string) bool {
						if step == "change:replaced" && first {
							first, r.d.o.startTimeout = false, 300*time.Millisecond
						}
						if step == "change:restoring:1" {
							r.d.o.startTimeout = time.Minute
						}
						return cut(step)
					}
				}
				ps, err := r.applyMods(api.ApplyModsRequest{Plan: plan.ID})
				wantKey(t, err, "update.failed", "mods.put_back")
				if !strings.Contains(steps(ps), "update.log_tail") {
					t.Errorf("progress %s", steps(ps))
				}
				sameView(t, m.modsView(), before)
				if want := map[bool]string{true: "running", false: "stopped"}[ran]; r.status().Phase != want {
					t.Errorf("phase %s, want %s", r.status().Phase, want)
				}
				st, listed := m.state().Get(), r.listed()
				if st.Change != nil || len(st.Pending) != 5 || len(st.Updates.Failed) != 0 || len(m.works()) != 0 {
					t.Errorf("state %s, %q", jsonText(st), m.works())
				}
				if listed.LastFailure == nil || listed.LastFailure.Reason[0].Key != "update.failed" || hasWarning(r.status(), "mods.down") {
					t.Errorf("failure %+v", listed.LastFailure)
				}
				if len(m.kept()) != 3 {
					t.Errorf("downloads %q", m.kept())
				}
				r.shutdown()
				r = m.boot() // it stays as it was
				r.until(map[bool]string{true: "running", false: "stopped"}[ran])
			})
		}
	}
}

// If it does not start with the old jars either, it stays stopped and the status says so.
func TestBothStartsFail(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "crash-early", true, true)
	before := m.modsView()
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.put_back", "supervisor.crashed_starting", "mods.stays_stopped")
	sameView(t, m.modsView(), before)
	for range 2 {
		if st := r.status(); st.Phase != "stopped" || !hasWarning(st, "mods.down") {
			t.Errorf("status %+v", st)
		}
		r.shutdown()
		r = m.boot()
	}
	must(t, os.Remove(filepath.Join(m.p.ServerDir, "fake.env")))
	must(t, r.Start(t.Context()))
	eventually(t, "it is no longer down", func() bool { f := m.state().Get().ModsFailed; return f != nil && !f.Down })
}

// A jar that somebody put where an old one goes is never overwritten: Minecraft waits until
// it is moved away.
func TestGoingBackOverwritesNothing(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "crash-early", true, false)
	before := m.modsView()
	taken := filepath.Join(m.p.ServerDir, "mods", "gone.jar")
	cut := r.d.o.cut
	r.d.o.cut = func(step string) bool {
		if step == "change:replaced" {
			must(t, os.WriteFile(taken, []byte("mine"), 0o644))
		}
		return cut(step)
	}
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.stuck")
	if st := r.status(); !hasWarning(st, "mods.stuck") || st.Phase != "stopped" {
		t.Errorf("status %+v", st)
	}
	wantKey(t, r.Start(t.Context()), "mods.stuck")
	if plan := r.modsPlan(); !slices.Contains(problemKeys(plan.Problems), "update.unfinished") {
		t.Errorf("problems %v", problemKeys(plan.Problems))
	}
	r.shutdown()
	r = m.boot()
	eventually(t, "the next service tries", func() bool {
		return r.status().Operation == nil && strings.Count(m.logged(), "cannot put back the mods") == 3
	})
	if data, err := os.ReadFile(taken); err != nil || string(data) != "mine" {
		t.Errorf("%q, %v", data, err)
	}
	must(t, os.Remove(taken))
	must(t, r.Start(t.Context()))
	sameView(t, m.modsView(), before)
	if st := r.status(); hasWarning(st, "mods.stuck") || len(m.works()) != 0 {
		t.Errorf("status %+v, %q", st, m.works())
	}
}

// An old jar that is nowhere is said, and Minecraft is not started without it.
func TestGoingBackWithoutAJar(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "crash-early", true, false)
	cut := r.d.o.cut
	r.d.o.cut = func(step string) bool {
		if step == "change:replaced" {
			must(t, os.Remove(filepath.Join(m.works()[0], "old", "mods", "gone.jar")))
		}
		return cut(step)
	}
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.lost", "mods.stays_stopped")
	if st := r.status(); st.Phase != "stopped" || !hasWarning(st, "mods.down") {
		t.Errorf("status %+v", st)
	}
	if got := m.mods(); !slices.Equal(got, []string{"easyauth.jar", "extra.jar.disabled", "lithium.jar", "own.jar", "stays.jar"}) {
		t.Errorf("mods %q", got)
	}
}

// Another plan is not applied, and what was downloaded serves for the one that is.
func TestPlanThatChangesOnceItIsRead(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	next := lithium2
	next.Jar = modrinthtest.FabricJar("lithium", "0.15.0", "missing")
	s := m.modrinth(lithium1, next)
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	must(t, r.mark(mods.ActionUpdate, "lithium.jar"))
	before, first := m.modsView(), r.modsPlan()
	if len(first.Problems) != 0 {
		t.Fatalf("problems %v", problemKeys(first.Problems))
	}
	_, err := r.applyMods(api.ApplyModsRequest{Plan: first.ID})
	wantKey(t, err, "update.plan_changed")
	sameView(t, m.modsView(), before)
	if len(m.kept()) != 1 || r.status().Phase != "stopped" || len(m.works()) != 0 {
		t.Fatalf("kept %q", m.kept())
	}
	second := r.modsPlan()
	if second.ID == first.ID || !slices.Contains(problemKeys(second.Problems), "mods.missing") {
		t.Fatalf("plan %+v", second)
	}
	if third := r.modsPlan(); third.ID != second.ID {
		t.Error("the plan does not stay the same")
	}
	_, err = r.applyMods(api.ApplyModsRequest{Plan: second.ID})
	wantKey(t, err, "mods.missing")
	downloads := func() (n int) {
		for _, h := range s.Hits() {
			if strings.HasSuffix(h, ".jar") {
				n++
			}
		}
		return n
	}
	if n := downloads(); n != 1 {
		t.Errorf("%d downloads: %q", n, s.Hits())
	}
	_, err = r.DiscardMods(t.Context(), api.DiscardRequest{All: true})
	must(t, err)
	if len(m.kept()) != 0 {
		t.Errorf("kept %q", m.kept())
	}
}

// A new jar that says something that does not matter does not stop its own plan, and one
// that is damaged on disk is downloaded again.
func TestKeptDownloadsAreChecked(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "crash-early", false, false)
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.put_back")
	names := m.kept()
	if len(names) != 3 {
		t.Fatalf("kept %q", names)
	}
	dir := filepath.Join(m.p.ServerDir, ".mcsctl", "mods-new")
	must(t, os.WriteFile(filepath.Join(dir, names[0]), []byte("damaged"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "left.jar"), []byte("left"), 0o644))
	r.d.o.cut = nil
	_, err = r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if got := m.mods(); !slices.Equal(got, afterAll) || m.modsView()["LiTh0002.jar"] == "" {
		t.Errorf("mods %q", got)
	}
	if st := m.state().Get(); st.ModsFailed != nil || len(m.kept()) != 0 {
		t.Errorf("failure %+v, kept %q", st.ModsFailed, m.kept())
	}
}

func TestApplyModsRefusals(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth()
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"a.jar": modrinthtest.FabricJar("a", "1"), "b.jar.disabled": modrinthtest.FabricJar("b", "1", "nothing")})
	wantKey(t, r.ApplyMods(t.Context(), api.ApplyModsRequest{Plan: "x"}, nil), "mods.none")
	wantKey(t, r.ApplyMods(t.Context(), api.ApplyModsRequest{}, nil), "api.bad_request")
	must(t, r.mark(mods.ActionEnable, "b.jar.disabled"))
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "mods.missing")
	must(t, r.mark(mods.ActionDisable, "b.jar.disabled"))
	must(t, r.mark(mods.ActionDisable, "a.jar"))
	_, err = r.applyMods(api.ApplyModsRequest{Plan: "another"})
	wantKey(t, err, "update.plan_changed")
	must(t, os.Mkdir(filepath.Join(m.p.ServerDir, "mods", "a.jar.disabled"), 0o755)) // no jar, so no plan of jars sees it
	_, err = r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "mods.name_taken")
	must(t, os.Remove(filepath.Join(m.p.ServerDir, "mods", "a.jar.disabled")))
	plan := r.modsPlan()
	m.addMods(map[string][]byte{"a.jar": modrinthtest.FabricJar("a", "2")})
	_, err = r.applyMods(api.ApplyModsRequest{Plan: plan.ID})
	wantKey(t, err, "mods.stale")
	if st := m.state().Get(); st.Change != nil || len(st.History) != 0 || len(m.works()) != 0 {
		t.Errorf("state %s", jsonText(st))
	}
}

// What somebody does to the folder while Minecraft stops is seen before anything moves.
func TestFolderThatChangesWhileItStops(t *testing.T) {
	t.Parallel()
	var m *machine
	m = markable(t, func(step string) bool {
		if step == "change:prepared" {
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mods", "late.jar"), []byte("late"), 0o644))
		}
		return false
	})
	r := m.stoppedServer()
	allMarked(t, m, r)
	must(t, r.Start(t.Context()))
	before := m.modsView()
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.plan_changed")
	before["late.jar"] = m.modsView()["late.jar"]
	sameView(t, m.modsView(), before)
	if st := r.status(); st.Phase != "running" {
		t.Errorf("phase %s", st.Phase)
	}
	m.changed()
}

func TestApplyModsWithoutModrinth(t *testing.T) {
	t.Parallel()
	m, r, s := withUpdates(t, lithium1, easyauth1)
	must(t, r.mark(mods.ActionDisable, "lithium.jar"))
	must(t, r.mark(mods.ActionRemove, "own.jar"))
	s.Fail(500)
	if plan := r.modsPlan(); !plan.Offline {
		t.Errorf("plan %+v", plan)
	}
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if got := m.mods(); !slices.Equal(got, []string{"easyauth.jar", "lithium.jar.disabled"}) {
		t.Errorf("mods %q", got)
	}
}

// A jar that only its owner can read is moved, and put back, all the same.
func TestApplyModsToAnUnreadableJar(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprint(fails), func(t *testing.T) {
			t.Parallel()
			testutil.NotAsRoot(t)
			m := newMachine(t)
			m.modrinth()
			if fails {
				m.failAfterReplacing("crash-early")
			}
			r := m.stoppedServer()
			m.addMods(map[string][]byte{"root.jar": modrinthtest.FabricJar("root", "1"), "off.jar": modrinthtest.FabricJar("off", "1")})
			for _, name := range []string{"root.jar", "off.jar"} {
				must(t, os.Chmod(filepath.Join(m.p.ServerDir, "mods", name), 0))
			}
			must(t, r.mark(mods.ActionRemove, "root.jar"))
			must(t, r.mark(mods.ActionDisable, "off.jar"))
			_, err := r.applyMods(api.ApplyModsRequest{})
			want := []string{"off.jar.disabled"}
			if fails {
				wantKey(t, err, "update.failed", "mods.put_back")
				want = []string{"off.jar", "root.jar"}
			} else {
				must(t, err)
			}
			if got := m.mods(); !slices.Equal(got, want) {
				t.Errorf("mods %q", got)
			}
		})
	}
}

// Without room nothing stops, and what was downloaded until then does not stay.
func TestApplyModsWithoutRoom(t *testing.T) {
	t.Parallel()
	m := markable(t, nil)
	disk := m.onDisk(100 << 30)
	r := m.stoppedServer()
	allMarked(t, m, r)
	must(t, r.Start(t.Context()))
	before, plan := m.modsView(), r.modsPlan()
	disk.fill(1)
	_, err := r.applyMods(api.ApplyModsRequest{Plan: plan.ID})
	wantKey(t, err, "mods.no_space")
	disk.fill(0)
	var looks atomic.Int64
	space := r.d.o.freeSpace
	r.d.o.freeSpace = func(dir string) (uint64, uint64, error) { // it fills once the first is downloaded
		if len(m.kept()) > 0 {
			looks.Add(1)
			return 0, 100 << 30, nil
		}
		return space(dir)
	}
	_, err = r.applyMods(api.ApplyModsRequest{Plan: plan.ID})
	wantKey(t, err, "mods.no_space")
	if looks.Load() == 0 || len(m.kept()) != 0 || r.status().Phase != "running" {
		t.Errorf("looks %d, kept %q", looks.Load(), m.kept())
	}
	sameView(t, m.modsView(), before)
	m.changed()
}

// A state.json that cannot be written at each of its saves never leaves a mixture that runs.
func TestApplyModsWithoutState(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		from  string // the step from which nothing can be written
		mode  string
		phase string
		taken bool // another service has taken the place of the one that knows
	}{
		"before it is noted":           {"change:prepared", "", "running", false},
		"before the start":             {"change:replaced", "", "stopped", false},
		"before the start, taken over": {"change:replaced", "", "stopped", true},
		"when it has failed":           {"change:starting", "crash-early", "stopped", false},
		"when it failed, taken over":   {"change:starting", "crash-early", "stopped", true},
		"when it has started":          {"change:started", "", "running", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var full atomic.Bool
			var m *machine
			m = markable(t, func(step string) bool {
				if step == "change:replaced" && tt.mode != "" {
					must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte("FAKE_MODE="+tt.mode+"\n"), 0o644))
				}
				if step == tt.from {
					full.Store(true)
				}
				return false
			})
			m.o.writeState = func(path string, data []byte, mode os.FileMode) error {
				if full.Load() {
					return syscall.ENOSPC
				}
				return fsutil.WriteAtomic(path, data, mode)
			}
			r := m.stoppedServer()
			allMarked(t, m, r)
			must(t, r.Start(t.Context()))
			before := m.modsView()
			if _, err := r.applyMods(api.ApplyModsRequest{}); err == nil {
				t.Fatal("it went well")
			}
			st := r.status()
			if st.Phase != tt.phase {
				t.Errorf("phase %s, want %s", st.Phase, tt.phase)
			}
			if tt.phase == "stopped" {
				if !hasWarning(st, "mods.stuck") {
					t.Errorf("warnings %+v", st.Warnings)
				}
				wantKey(t, r.Start(t.Context()), "mods.stuck") // it does not launch a mixture
			}
			full.Store(false)
			os.Remove(filepath.Join(m.p.ServerDir, "fake.env"))
			if name == "when it has started" {
				r.d.noteStarted()
				eventually(t, "it is noted", func() bool { return m.state().Get().Change == nil })
				if got := m.mods(); !slices.Equal(got, afterAll) {
					t.Errorf("mods %q", got)
				}
				r.wantPending()
				return
			}
			if tt.taken {
				r.d.owed.Store(nil)
			}
			if tt.phase == "stopped" {
				must(t, r.Start(t.Context()))
			}
			sameView(t, m.modsView(), before)
			if st := r.status(); st.Phase != "running" || hasWarning(st, "mods.stuck") {
				t.Errorf("status %+v", st)
			}
			r.d.settleChange()
			m.changed()
		})
	}
}

// Of two at once only one is done, and nobody marks or discards a mod meanwhile.
func TestApplyModsAlone(t *testing.T) {
	t.Parallel()
	var r *running
	var m *machine
	tried := make(chan struct{})
	m = markable(t, func(step string) bool {
		if step == "change:replacing:1" {
			defer close(tried)
			wantKey(t, r.ApplyMods(t.Context(), api.ApplyModsRequest{Plan: "x"}, nil), "daemon.busy_mods", "daemon.busy_until")
			_, err := r.MarkMod(t.Context(), api.MarkRequest{Action: "disable", File: "stays.jar"})
			wantKey(t, err, "daemon.busy_mods", "daemon.busy_until")
			_, err = r.DiscardMods(t.Context(), api.DiscardRequest{All: true})
			wantKey(t, err, "daemon.busy_mods", "daemon.busy_until")
			_, err = r.ModsPlan(t.Context())
			wantKey(t, err, "daemon.busy_mods", "daemon.busy_until")
			wantKey(t, r.Stop(t.Context(), api.StopOptions{}), "daemon.busy_mods", "daemon.busy_until")
			if op := r.status().Operation; op == nil || op.Name != opMods || op.Cancellable {
				t.Errorf("operation %+v", op)
			}
		}
		return false
	})
	r = m.stoppedServer()
	allMarked(t, m, r)
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	select {
	case <-tried:
	case <-time.After(patience):
		t.Fatal("no jar was moved")
	}
	if _, ok := m.state().Get().Took[opMods]; !ok {
		t.Error("how long it took is not noted")
	}
}

// A discard that began before the changes are applied does not empty their list.
func TestDiscardWhileItApplies(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1)
	must(t, r.mark(mods.ActionDisable, "own.jar"))
	op, err := r.d.ops.begin(opMods, asker{})
	must(t, err)
	_, err = r.d.discard("ana", api.DiscardRequest{All: true})
	wantKey(t, err, "daemon.busy_mods")
	r.d.ops.end(op)
	if len(m.state().Get().Pending) != 1 {
		t.Error("it was emptied")
	}
}

// Changes marked once Minecraft started and before that could be noted stay.
func TestMarkBeforeItIsNoted(t *testing.T) {
	t.Parallel()
	var full atomic.Bool
	m := markable(t, func(step string) bool {
		if step == "change:started" {
			full.Store(true)
		}
		return false
	})
	m.o.writeState = func(path string, data []byte, mode os.FileMode) error {
		if full.Load() {
			return syscall.ENOSPC
		}
		return fsutil.WriteAtomic(path, data, mode)
	}
	r := m.stoppedServer()
	allMarked(t, m, r)
	if _, err := r.applyMods(api.ApplyModsRequest{}); err == nil {
		t.Fatal("it was noted")
	}
	full.Store(false)
	must(t, r.mark(mods.ActionDisable, "stays.jar"))
	r.d.noteStarted()
	eventually(t, "it is noted", func() bool { return m.state().Get().Change == nil })
	r.wantPending("disable stays.jar")
}

// The service that ends in the middle leaves it for the next one, and a stop that a person
// asks for during the warning takes nothing away.
func TestStopsWhileModsAreApplied(t *testing.T) {
	t.Parallel()
	var r *running
	m := markable(t, nil)
	r = m.stoppedServer()
	allMarked(t, m, r)
	must(t, r.Start(t.Context()))
	before := m.modsView()
	ended := make(chan struct{})
	r.d.o.cut = func(step string) bool {
		if step == "change:starting" { // Java starts
			r.stop()
			close(ended)
		}
		return false
	}
	m.fake("slow", "1s")
	if _, err := r.applyMods(api.ApplyModsRequest{}); err == nil {
		t.Fatal("it went on")
	}
	select {
	case <-ended:
	case <-time.After(patience):
		t.Fatal("Java did not start")
	}
	r.shutdown()
	m.fake("normal", "")
	r = m.boot()
	r.until("running")
	eventually(t, "it is settled", func() bool { return m.state().Get().Change == nil })
	sameView(t, m.modsView(), before)
}

func TestCancelMods(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2)
	newGame(t, m, "Ana")
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	m.writeConfig(fmt.Sprintf("[server]\nwarn_players = %q\n[ui]\nlanguage = \"en\"\n", forEver))
	r := m.boot()
	r.until("running")
	r.free()
	must(t, r.mark(mods.ActionUpdate, "lithium.jar"))
	before, plan := m.modsView(), r.modsPlan()
	done := make(chan error, 1)
	go func() {
		done <- r.ApplyMods(t.Context(), api.ApplyModsRequest{ID: "m-1", Plan: plan.ID}, func(api.Progress) {})
	}()
	if op := warning(t, r); op.Name != opMods || !op.Cancellable || op.ID != "m-1" {
		t.Errorf("%+v", op)
	}
	must(t, r.Cancel(t.Context(), "m-1"))
	select {
	case err := <-done:
		wantKey(t, err, keyCancelled)
	case <-time.After(patience):
		t.Fatal("it did not end")
	}
	sameView(t, m.modsView(), before)
	if st := r.status(); st.Phase != "running" || len(m.kept()) != 1 || st.History[0].Detail != opMods {
		t.Errorf("status %+v, kept %q", st, m.kept())
	}
	m.changed()
}

// A journal that an older service lost is not taken for one that is done.
func TestStuckWithoutAJournal(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth()
	r := m.stoppedServer()
	r.shutdown()
	m.saveState(func(s *state.State) {
		s.Change = &state.Change{ID: "x", Kind: opMods, Phase: changeStuck, Reason: api.Messages(fs.ErrNotExist)}
	})
	work := filepath.Join(m.p.ServerDir, ".mcsctl", "change-x")
	must(t, os.MkdirAll(filepath.Join(work, "old", "mods"), 0o755))
	r = m.boot()
	eventually(t, "the service tries", func() bool { return r.status().Operation == nil })
	wantKey(t, r.Start(t.Context()), "mods.stuck")
	must(t, os.RemoveAll(work)) // as the message says, once the jars are back
	must(t, r.Start(t.Context()))
}

// The way back and the list go with the server.
func TestDeleteForgetsTheWayBack(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1)
	must(t, r.mark(mods.ActionDisable, "own.jar"))
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	must(t, r.d.state.Update(func(s *state.State) { s.ModsFailed = &state.ModsFailure{Down: true} }))
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	_, err = r.d.deleted(state.Deletion{Aside: filepath.Join(t.TempDir(), "none")})
	must(t, err)
	if st := m.state().Get(); st.ModsBefore != nil || st.ModsFailed != nil {
		t.Errorf("state %s", jsonText(st))
	}
}

// The note that the jars go back is on disk before the first one moves.
func TestGoingBackIsNotedFirst(t *testing.T) {
	t.Parallel()
	var flaky atomic.Bool
	m, r := failingMods(t, "crash-early", true, false, func(m *machine) {
		m.o.writeState = func(path string, data []byte, mode os.FileMode) error {
			if err := fsutil.WriteAtomic(path, data, mode); err != nil || !flaky.Load() || !strings.Contains(string(data), `"phase": "restoring"`) {
				return err
			}
			return fsutil.ErrNotDurable
		}
	})
	before := m.modsView()
	flaky.Store(true)
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.stuck")
	if got := m.mods(); !slices.Equal(got, afterAll) {
		t.Errorf("mods %q", got)
	}
	flaky.Store(false)
	os.Remove(filepath.Join(m.p.ServerDir, "fake.env"))
	must(t, r.Start(t.Context()))
	sameView(t, m.modsView(), before)
}

// A restore of a backup ends a stuck change, and keeps its old jars with the rest of the old
// server until Minecraft runs.
func TestRestoreKeepsTheOldJars(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "crash-early", false, false)
	m.world("a")
	id := r.made(api.BackupRequest{})
	taken := filepath.Join(m.p.ServerDir, "mods", "gone.jar")
	cut := r.d.o.cut
	r.d.o.cut = func(step string) bool {
		if step == "change:replaced" {
			must(t, os.WriteFile(taken, []byte("mine"), 0o644))
		}
		return cut(step)
	}
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.stuck")
	c := m.state().Get().Change
	old := filepath.Join(m.p.ServerDir, ".mcsctl", "restore-"+id+"-old", ".mcsctl", "change-"+c.ID, "old", "mods", "gone.jar")
	seen := false
	r.d.o.cut = func(step string) bool {
		if step == "starting" {
			_, err := os.Stat(old)
			seen = err == nil
		}
		return false
	}
	_, err = r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	if !seen {
		t.Error("the old jars were not kept")
	}
	if _, err := os.Stat(old); err == nil || m.state().Get().Change != nil {
		t.Errorf("left: %v", err)
	}
}

// Two moves to one place are refused before anything stops.
func TestOnePlaceForTwoMoves(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth()
	r := m.stoppedServer()
	job := changeJob{kind: opMods, addons: "mods", mods: mods.Plan{
		Enabled: []mods.On{{File: "a.jar.disabled"}},
		Updates: []mods.Update{{To: mods.File{Name: "a.jar", SHA512: "f0"}, Dependency: true}},
	}}
	wantKey(t, r.d.placesFree(job), "mods.name_taken")
}

// The downloads that are kept are never removed under an apply that uses them.
func TestDownloadsStayWhileTheyAreUsed(t *testing.T) {
	t.Parallel()
	var m *machine
	var r *running
	m = markable(t, func(step string) bool {
		if step == "change:prepared" {
			done := make(chan struct{})
			go func() { r.d.dropUnusedNews(); close(done) }()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Error("it waits for the apply")
			}
		}
		return false
	})
	r = m.stoppedServer()
	allMarked(t, m, r)
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if got := m.mods(); !slices.Equal(got, afterAll) {
		t.Errorf("mods %q", got)
	}
}

// failingDownloads is a Modrinth whose downloads fail with err after the first.
type failingDownloads struct {
	modrinth
	n   atomic.Int64
	err error
}

func (f *failingDownloads) Download(ctx context.Context, file mods.File, path string) error {
	if f.n.Add(1) > 1 {
		return f.err
	}
	return f.modrinth.Download(ctx, file, path)
}

// A disk that fills in the middle of a download does not keep what was downloaded.
func TestFullDiskWhileDownloading(t *testing.T) {
	t.Parallel()
	m := markable(t, nil)
	r := m.stoppedServer()
	allMarked(t, m, r)
	r.d.o.modrinth = &failingDownloads{modrinth: r.d.o.modrinth, err: i18n.NewError(&fs.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}, "fetch.io", "x", "full")}
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "fetch.io")
	if len(m.kept()) != 0 {
		t.Errorf("kept %q", m.kept())
	}
}

// The downloads that are kept give way to an operation that needs room, never to a plan, nor
// to an operation that is not agreed or that something else blocks.
func TestKeptDownloadsGiveWay(t *testing.T) {
	t.Parallel()
	testutil.NotAsRoot(t)
	m, r := failingMods(t, "crash-early", false, false)
	m.world("a")
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.put_back")
	names := m.kept()
	if len(names) == 0 {
		t.Fatal("nothing kept")
	}
	dir := filepath.Join(m.p.ServerDir, ".mcsctl", "mods-new")
	saved := t.TempDir()
	for _, name := range names {
		must(t, os.Link(filepath.Join(dir, name), filepath.Join(saved, name)))
	}
	again := func() {
		must(t, os.MkdirAll(dir, 0o700))
		for _, name := range names {
			os.Link(filepath.Join(saved, name), filepath.Join(dir, name))
		}
	}
	plan, yes := r.modsPlan(), true
	r.d.o.freeSpace = func(string) (uint64, uint64, error) { return 0, 100 << 30, nil }
	for _, look := range []func() error{
		func() error { _, err := r.ModsPlan(t.Context()); return err },
		func() error { _, err := r.BackupPlan(t.Context()); return err },
		func() error { _, err := r.UpdatePlan(t.Context()); return err },
		func() error { _, err := r.DeletePlan(t.Context()); return err },
	} {
		must(t, look())
		if len(m.kept()) != len(names) {
			t.Fatal("a plan removed them")
		}
	}
	if p := r.modsPlan(); !slices.Contains(problemKeys(p.Problems), "mods.kept_space") {
		t.Errorf("problems %v", problemKeys(p.Problems))
	}
	_, err = r.applyMods(api.ApplyModsRequest{Plan: plan.ID, Backup: &yes}) // they are there already
	if keys := problemKeys(api.Messages(err)); !slices.Contains(keys, "mods.kept_space") || len(m.kept()) != len(names) {
		t.Errorf("%v, kept %q", keys, m.kept())
	}
	_, err = r.apply(api.ApplyRequest{Plan: "another"})
	if len(m.kept()) != len(names) {
		t.Errorf("an update not agreed: %v, kept %q", err, m.kept())
	}
	again()
	parent := filepath.Dir(m.p.ServerDir)
	fi, err := os.Stat(parent)
	must(t, err)
	must(t, os.Chmod(parent, 0o555)) // the server folder cannot be renamed
	_, err = r.deleteServer(api.DeleteRequest{Confirm: i18n.New("en").T("delete.word")})
	must(t, os.Chmod(parent, fi.Mode().Perm()))
	if len(m.kept()) != len(names) {
		t.Errorf("a delete blocked by another problem: %v, kept %q", err, m.kept())
	}
	r.d.o.freeSpace = func(string) (uint64, uint64, error) { // room only without them
		if len(m.kept()) > 0 {
			return 0, 100 << 30, nil
		}
		return 100 << 30, 100 << 30, nil
	}
	again()
	r.made(api.BackupRequest{})
	if len(m.kept()) != 0 {
		t.Errorf("kept %q", m.kept())
	}
	again()
	err = r.Restore(t.Context(), api.RestoreRequest{Backup: r.backups().Page.Items[0].ID}, func(api.Progress) {})
	must(t, err)
	if len(m.kept()) != 0 {
		t.Errorf("kept after a restore %q", m.kept())
	}
}

// The downloads that are kept stay through a backup that is cancelled while the players are warned.
func TestKeptThroughACancelledBackup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m, "Ana")
	m.writeConfig(fmt.Sprintf("[backups]\nwarn_players = %q\n[ui]\nlanguage = \"en\"\n", forEver))
	m.o.freeSpace = func(string) (uint64, uint64, error) { // room only without them
		if len(m.kept()) > 0 {
			return 0, 100 << 30, nil
		}
		return 100 << 30, 100 << 30, nil
	}
	r := m.boot()
	r.until("running")
	r.free()
	dir := filepath.Join(m.p.ServerDir, ".mcsctl", "mods-new")
	must(t, os.MkdirAll(dir, 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "a.jar"), []byte("jar"), 0o600))
	done := make(chan error, 1)
	go func() { _, err := r.backup(api.BackupRequest{ID: "b-1"}); done <- err }()
	warning(t, r)
	must(t, r.Cancel(t.Context(), "b-1"))
	wantKey(t, <-done, "daemon.cancelled")
	if len(m.kept()) == 0 {
		t.Error("removed for a backup that was cancelled")
	}
}

// On a disk with room for the downloads but not for a backup, a plan that changes once its
// jars are read is applied at the second try.
func TestTightDiskWithoutBackup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	next, easyauth := lithium2, modVersion("EaSy0002", "aZj58GfX", "EasyAuth", "2.0.0", 1, "26.3")
	next.Jar = modrinthtest.Zip(map[string][]byte{ // it needs a newer EasyAuth, which only its file says
		"fabric.mod.json": []byte(`{"schemaVersion":1,"id":"lithium","version":"0.15.0","depends":{"easyauth":">=2.0.0"}}`),
	})
	m.modrinth(lithium1, next, easyauth1, easyauth)
	r := m.stoppedServer()
	m.world("a")
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar": easyauth1.Jar})
	must(t, r.mark(mods.ActionUpdate, "lithium.jar"))
	const total = 100 << 30
	free := backup.Reserve(total) + backup.Margin + backup.Margin/2
	r.d.o.freeSpace = func(string) (uint64, uint64, error) { return free, total, nil }
	no := false
	var ids []string
	var err error
	for range 3 {
		plan := r.modsPlan()
		ids = append(ids, plan.ID)
		if _, err = r.applyMods(api.ApplyModsRequest{Plan: plan.ID, Backup: &no}); api.First(err).Key != "update.plan_changed" {
			break
		}
	}
	if err != nil {
		t.Fatalf("%v\n%s", err, m.logged())
	}
	if len(ids) != 2 || m.modsView()["LiTh0002.jar"] == "" {
		t.Errorf("plans %q, mods %q", ids, m.mods())
	}
}

// A restore that ends a stuck change to mods fails if it cannot keep its old jars.
func TestRestoreThatCannotKeepTheOldJars(t *testing.T) {
	t.Parallel()
	testutil.NotAsRoot(t)
	m, r := failingMods(t, "crash-early", false, false)
	m.world("a")
	id := r.made(api.BackupRequest{})
	taken := filepath.Join(m.p.ServerDir, "mods", "gone.jar")
	cut := r.d.o.cut
	r.d.o.cut = func(step string) bool {
		if step == "change:replaced" {
			must(t, os.WriteFile(taken, []byte("mine"), 0o644))
		}
		return cut(step)
	}
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.stuck")
	work := m.works()[0]
	must(t, os.Chmod(work, 0o555)) // a folder that cannot be moved to another
	t.Cleanup(func() { os.Chmod(work, 0o755) })
	if _, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true}); err == nil {
		t.Error("it went well")
	}
	if _, err := os.Stat(filepath.Join(m.works()[0], "old", "mods", "gone.jar")); err != nil || m.state().Get().Change == nil {
		t.Errorf("the old jars or the change are gone: %v", err)
	}
}

func TestNotStoppedForMods(t *testing.T) {
	for kind, want := range map[string]string{opMods: "mods.not_stopped", opUpdate: "update.not_stopped"} {
		wantKey(t, notStopped(kind, errors.New("x")), want)
	}
}
