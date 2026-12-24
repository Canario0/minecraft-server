// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"crypto/sha512"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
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
	"github.com/Canario0/minecraft-server/internal/mcout"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

// applyMods applies the changes marked with the plan that there is now, unless req has them.
func (r *running) applyMods(req api.ApplyModsRequest) ([]api.Progress, error) {
	r.t.Helper()
	if req.Changes == nil {
		req.Changes = r.asked
	}
	if req.Plan == "" {
		p, err := r.ModsPlan(r.t.Context(), req.Changes)
		must(r.t, err)
		req.Plan = p.ID
	}
	var got []api.Progress
	err := r.ApplyMods(r.t.Context(), req, func(p api.Progress) { got = append(got, p) })
	if err == nil {
		r.asked = nil
	}
	return got, err
}

func (m *machine) modsView() map[string]string {
	m.t.Helper()
	return view(m.t, filepath.Join(m.p.ServerDir, "mods"))
}

// downloads are the new jars in the folders of the changes.
func (m *machine) downloads() []string {
	m.t.Helper()
	got, err := filepath.Glob(filepath.Join(m.p.ServerDir, ".mcsctl", "change-*", "new", "*.jar"))
	must(m.t, err)
	return got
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
	r.mark(mods.ActionRemove, "gone.jar")
	r.mark(mods.ActionDisable, "own.jar")
	r.mark(mods.ActionEnable, "extra.jar.disabled")
	r.mark(mods.ActionUpdate, "lithium.jar")
	r.mark(mods.ActionUpdate, "easyauth.jar")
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
	ps, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if last := ps[len(ps)-1].Step; last.Key != "mods.backed_up.done" {
		t.Errorf("progress %s", steps(ps))
	}
	if got := m.mods(); !slices.Equal(got, afterAll) {
		t.Errorf("mods %q", got)
	}
	st := m.state().Get()
	if len(r.backups().Page.Items) != 1 || st.Change != nil || r.status().Phase != "running" || len(m.downloads()) != 0 {
		t.Errorf("state %s, left %q", jsonText(st), m.downloads())
	}
	if e := st.History[0]; e.Action != opMods || e.User != me(t) || !strings.Contains(e.Detail, "Lithium") {
		t.Errorf("history %+v", e)
	}
	if got := st.Updates.ByChange; !slices.Equal(got, []string{"other.jar"}) {
		t.Errorf("by change %q", got)
	}
	if w := m.works(); len(w) != 0 {
		t.Errorf("work left after the change: %q", w)
	}
}

func TestApplyModsBackup(t *testing.T) {
	t.Parallel()
	no := false
	for name, tt := range map[string]struct {
		content bool
		ask     *bool
		want    int
	}{
		"by default":               {false, nil, 1},
		"not asked for":            {false, &no, 0},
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
			r.mark(mods.ActionRemove, "own.jar")
			ps, err := r.applyMods(api.ApplyModsRequest{Backup: tt.ask})
			must(t, err)
			if got := r.backups().Page.Items; len(got) != tt.want || tt.want == 1 && got[0].Kind != backup.BeforeChange {
				t.Errorf("backups %+v", got)
			}
			if last := ps[len(ps)-1].Step.Key; last != map[int]string{0: "mods.done", 1: "mods.backed_up.done"}[tt.want] {
				t.Errorf("last %+v", last)
			}
		})
	}
}

// Wherever the service dies, the next one leaves the mods all as before or, once their start
// began, all as asked.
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
				kept := step == "change:starting" || step == "change:started" || step == "change:confirmed" // never moved back once it starts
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
					if got := m.mods(); !slices.Equal(got, afterAll) || len(m.works()) != 0 {
						t.Errorf("mods %q, %q", got, m.works())
					}
					return
				}
				sameView(t, m.modsView(), before)
				if len(st.Updates.Failed) != 0 || len(m.works()) != 0 {
					t.Errorf("state %s, %q", jsonText(st), m.works())
				}
				if touched := i >= 2; touched != (st.ModsFailed != nil) {
					t.Errorf("failure %+v", st.ModsFailed)
				}
			})
		}
	}
}

// Going back from moves that failed is cut too, at each move, and goes on in the next service.
func TestGoingBackCutAtEachMove(t *testing.T) {
	t.Parallel()
	for i := range 16 {
		step, ran := fmt.Sprintf("change:restoring:%d", i%8+1), i >= 8
		t.Run(fmt.Sprintf("%s ran %v", step, ran), func(t *testing.T) {
			t.Parallel()
			var cut atomic.Bool
			m := markable(t, nil)
			m.failingMoves(func(s string) bool { return s == step && !cut.Swap(true) })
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
// the new files.
func failingMods(t *testing.T, mode string, ran bool, before ...func(*machine)) (*machine, *running) {
	var m *machine
	m = markable(t, func(step string) bool {
		if step == "change:replaced" {
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "fake.env"), []byte("FAKE_MODE="+mode+"\nFAKE_DELAY=1h\n"), 0o644))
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

// failingMoves makes the last move of a change to mods fail, once the jars that go are aside;
// also is called at each step first, and cuts there if it says so.
func (m *machine) failingMoves(also func(step string) bool) {
	m.o.cut = func(step string) bool {
		cut := also != nil && also(step)
		if step == "change:replacing:3" {
			c := m.state().Get().Change
			must(m.t, os.Remove(filepath.Join(m.p.ServerDir, c.Moves[len(c.Moves)-1].From)))
		}
		return cut
	}
}

// A change whose moves fail puts the old jars back and Minecraft runs with them: its failure
// stays until the next change.
func TestPutBackFailureStaysWhileItRuns(t *testing.T) {
	t.Parallel()
	m := markable(t, nil)
	m.failingMoves(nil)
	r := m.stoppedServer()
	allMarked(t, m, r)
	must(t, r.Start(t.Context()))
	if _, err := r.applyMods(api.ApplyModsRequest{}); err == nil {
		t.Fatal("it went well")
	}
	r.until("running")
	if f := r.listed().LastFailure; f == nil {
		t.Error("the failure is gone")
	}
}

// A change to mods whose start fails leaves Minecraft stopped with the new jars, for the owner
// to fix: neither the failure nor the next service puts the old ones back.
func TestFailedModsStayStopped(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"incompatible-mod", "crash-early", "mod-crash", "slow"} {
		for _, ran := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s ran %v", mode, ran), func(t *testing.T) {
				t.Parallel()
				m, r := failingMods(t, mode, ran)
				plan := r.modsPlan()
				if mode == "slow" {
					cut := r.d.o.cut
					r.d.o.cut = func(step string) bool {
						if step == "change:replaced" {
							r.d.o.startTimeout = 300 * time.Millisecond
						}
						return cut(step)
					}
				}
				ps, err := r.applyMods(api.ApplyModsRequest{Plan: plan.ID})
				after := m.mods()
				wantKey(t, err, "update.failed", "mods.backup_made", "mods.stays_stopped")
				if !strings.Contains(steps(ps), "update.log_tail") {
					t.Errorf("progress %s", steps(ps))
				}
				if !slices.Equal(after, afterAll) {
					t.Errorf("mods %q", after)
				}
				if st := r.status(); st.Phase != "stopped" || !hasWarning(st, "mods.down") {
					t.Errorf("status %s %+v", st.Phase, st.Warnings)
				}
				st, listed := m.state().Get(), r.listed()
				if st.Change != nil || len(st.Updates.Failed) != 0 || len(m.works()) != 0 {
					t.Errorf("state %s, %q", jsonText(st), m.works())
				}
				if listed.LastFailure == nil || listed.LastFailure.Reason[0].Key != "update.failed" {
					t.Errorf("failure %+v", listed.LastFailure)
				}
				if len(st.History) == 0 || st.History[0].Action != "mods_failed" || st.History[0].User != me(t) || st.History[0].Detail == "" {
					t.Errorf("history %+v", st.History)
				}
				r.shutdown()
				r = m.boot()
				r.until("stopped")
				if got := m.mods(); !slices.Equal(got, after) {
					t.Errorf("after a new service: mods %q", got)
				}
			})
		}
	}
}

// The status, once, and the list name the mod that the log blames, also once the service starts
// again.
func TestFailedModsNameTheCulprit(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "incompatible-mod", true)
	m.addMods(map[string][]byte{"foo.jar": fooJar})
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "mods.blamed_failed", "mods.backup_made")
	want := []state.Blamed{{File: "foo.jar", SHA512: r.mod("foo.jar").SHA512, Name: "foo", Reason: mcout.Needs, Other: "fabric-api", Versions: "version 0.100 or later", Offer: true}}
	en := i18n.New("en")
	for range 2 {
		st := r.status()
		said := en.M(st.BlamedNote)
		for _, w := range st.Warnings {
			said += "\n" + en.M(w)
		}
		if !hasWarning(st, "mods.blamed_failed") || hasWarning(st, "mods.down") || strings.Count(said, en.M(want[0].Message())) != 1 || !reflect.DeepEqual(st.Blamed, want) {
			t.Errorf("status %+v %+v", st.Warnings, st.Blamed)
		}
		if got := r.listed().LastFailure; got == nil || !reflect.DeepEqual(got.Blamed, want) {
			t.Errorf("list %+v", got)
		}
		r.shutdown()
		r = m.boot()
		r.until("stopped")
		if r.d.lastBlamed.Load() != nil {
			t.Error("a new service remembers what it never heard")
		}
	}
}

// Without a mod to blame, the failure keeps the end of the log.
func TestFailedModsWithoutCulpritKeepTheLogTail(t *testing.T) {
	t.Parallel()
	_, r := failingMods(t, "crash-early", false)
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.backup_made", "mods.stays_stopped")
	if f := r.listed().LastFailure; f == nil || !slices.ContainsFunc(f.Reason, func(m i18n.Message) bool { return m.Key == "update.log_tail" }) {
		t.Errorf("failure %+v", f)
	}
	st := r.status()
	if !hasWarning(st, "mods.down") || slices.ContainsFunc(st.Warnings, func(w i18n.Message) bool { return strings.Contains(strings.Join(w.Args, " "), "update.log_tail") }) {
		t.Errorf("status %+v", st.Warnings) // the tail is too long for a warning
	}
}

// A failed start whose Java could not be ended, or then stopped, says so, and never that
// Minecraft stays stopped. Once Java is gone, the status says why it is down.
func TestFailedModsThatDoNotStopSaySo(t *testing.T) {
	t.Parallel()
	for _, ended := range []bool{false, true} {
		t.Run(fmt.Sprint(ended), func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			r := m.stoppedServer()
			c := state.Change{ID: "x", Kind: opMods, Phase: changeStarting}
			must(t, r.d.saveChange(&c))
			op, err := r.d.ops.begin(opMods, asker{user: "x"})
			must(t, err)
			must(t, r.d.ops.commit(op))
			defer r.d.ops.end(op)
			stopped := errors.New("still there")
			if ended { // Java ended, and the stop after it is refused
				stopped = nil
				_, err := r.d.sup.Detach(t.Context())
				must(t, err)
			}
			_, err = r.d.failMods(op, c, i18n.Message{Key: "update.failed"}, nil, nil, stopped)
			r.d.sup.Resume()
			wantKey(t, err, "update.failed", "mods.start_not_stopped")
			f := m.state().Get().ModsFailed
			if f == nil || !f.Down || !slices.ContainsFunc(f.Reason, func(m i18n.Message) bool { return m.Key == "mods.start_not_stopped" }) {
				t.Errorf("failure %+v", f)
			}
			if !hasWarning(r.status(), "mods.down") {
				t.Errorf("status %+v", r.status().Warnings)
			}
		})
	}
}

// No text names a backup that is not there: none was made, or it was removed by hand.
func TestFailedModsWithoutBackupNameNone(t *testing.T) {
	t.Parallel()
	for _, made := range []bool{false, true} {
		t.Run(fmt.Sprint(made), func(t *testing.T) {
			t.Parallel()
			m, r := failingMods(t, "crash-early", true)
			_, err := r.applyMods(api.ApplyModsRequest{Backup: &made})
			if made {
				wantKey(t, err, "update.failed", "mods.backup_made", "mods.stays_stopped")
				id := r.backups().Page.Items[0].ID
				must(t, os.RemoveAll(backup.Store{Dir: m.backupsDir()}.Path(id)))
			} else {
				wantKey(t, err, "update.failed", "mods.stays_stopped")
			}
			named := func(msgs []i18n.Message) bool {
				return slices.ContainsFunc(msgs, func(m i18n.Message) bool {
					return m.Key == "mods.backup_made" || strings.Contains(strings.Join(m.Args, " "), "mods.backup_made")
				})
			}
			st := r.status()
			if f := r.listed().LastFailure; f == nil || named(f.Reason) || named(st.Warnings) || !hasWarning(st, "mods.down") {
				t.Errorf("failure %+v, status %+v", f, st.Warnings)
			}
		})
	}
}

// A start after the failure starts the jars that are there, moving none, and once Minecraft
// runs the failure is forgotten but for its event.
func TestStartAfterAFailedModsChangeUsesTheFolder(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "crash-early", false, func(m *machine) { m.o.restartDelay = time.Millisecond })
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.backup_made", "mods.stays_stopped")
	if err := r.Start(t.Context()); err == nil {
		t.Fatal("it started")
	}
	if got := m.mods(); !slices.Equal(got, afterAll) {
		t.Errorf("mods %q", got)
	}
	if st := r.status(); st.Phase == "running" || !hasWarning(st, "mods.down") {
		t.Errorf("status %s %+v", st.Phase, st.Warnings)
	}
	must(t, os.Remove(filepath.Join(m.p.ServerDir, "fake.env")))
	must(t, r.Start(t.Context()))
	if got := m.mods(); !slices.Equal(got, afterAll) {
		t.Errorf("mods %q", got)
	}
	eventually(t, "the failure is forgotten", func() bool { return m.state().Get().ModsFailed == nil })
	if st := r.status(); hasWarning(st, "mods.down") || st.Blamed != nil {
		t.Errorf("status %+v", st)
	}
	if f := r.listed().LastFailure; f != nil {
		t.Errorf("failure %+v", f)
	}
	if h := m.state().Get().History; !slices.ContainsFunc(h, func(e state.Event) bool { return e.Action == "mods_failed" }) {
		t.Errorf("history %+v", h)
	}
}

// Disabling the mod that the log blames is not held back by the change that failed, and once
// Minecraft runs with it the failure is forgotten.
func TestRemedyAfterAFailedModsChange(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "incompatible-mod", false)
	m.addMods(map[string][]byte{"foo.jar": fooJar})
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "mods.blamed_failed", "mods.backup_made")
	r.d.o.cut = func(string) bool { return false }
	must(t, os.Remove(filepath.Join(m.p.ServerDir, "fake.env"))) // as the fix would
	r.asked = nil
	r.mark(mods.ActionDisable, "foo.jar")
	plan := r.modsPlan()
	if slices.Contains(problemKeys(plan.Problems), "update.unfinished") {
		t.Fatalf("problems %v", problemKeys(plan.Problems))
	}
	_, err = r.applyMods(api.ApplyModsRequest{Plan: plan.ID})
	must(t, err)
	if st := r.status(); st.Phase != "running" || hasWarning(st, "mods.down") || st.Blamed != nil || m.state().Get().ModsFailed != nil {
		t.Errorf("status %+v", st)
	}
	if !slices.Contains(m.mods(), "foo.jar.disabled") {
		t.Errorf("mods %q", m.mods())
	}
}

// A new boot of the machine starts Minecraft with the jars that are there; if it fails again,
// it stays stopped and the status still says why.
func TestNewBootStartsWithTheFolderAsItIs(t *testing.T) {
	t.Parallel()
	m, r := failingMods(t, "crash-early", true, func(m *machine) { m.o.restartDelay = time.Millisecond })
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.backup_made", "mods.stays_stopped")
	r.shutdown()
	m.saveState(func(s *state.State) { s.BootID = "another" })
	r = m.boot()
	r.until("failed")
	if got := m.mods(); !slices.Equal(got, afterAll) {
		t.Errorf("mods %q", got)
	}
	if st := r.status(); st.Phase != "failed" || !hasWarning(st, "mods.down") || len(m.works()) != 0 {
		t.Errorf("status %s %+v, %q", st.Phase, st.Warnings, m.works())
	}
}

// A jar that somebody put where an old one goes is never overwritten: Minecraft waits until
// it is moved away and the service tries again.
func TestGoingBackOverwritesNothing(t *testing.T) {
	t.Parallel()
	m, r := stuckMods(t)
	taken := filepath.Join(m.p.ServerDir, "mods", "gone.jar")
	must(t, r.Start(t.Context()))
	before := m.modsView()
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.backup_made", "mods.stuck")
	if st := r.status(); !hasWarning(st, "mods.stuck") || st.Phase != "stopped" {
		t.Errorf("status %+v", st)
	}
	wantKey(t, r.Start(t.Context()), "update.unfinished")
	if plan := r.modsPlan(); !slices.Contains(problemKeys(plan.Problems), "update.unfinished") {
		t.Errorf("problems %v", problemKeys(plan.Problems))
	}
	r.shutdown()
	r = m.boot()
	eventually(t, "the next service tries", func() bool {
		return r.status().Operation == nil && strings.Count(m.logged(), "cannot put back the mods") == 2
	})
	if data, err := os.ReadFile(taken); err != nil || string(data) != "mine" {
		t.Errorf("%q, %v", data, err)
	}
	must(t, os.Remove(taken))
	r.shutdown()
	r = m.boot()
	r.until("running")
	sameView(t, m.modsView(), before)
	if st := r.status(); hasWarning(st, "mods.stuck") || len(m.works()) != 0 {
		t.Errorf("status %+v, %q", st, m.works())
	}
}

// Another plan is not applied, and what was downloaded serves for the next plans.
func TestPlanThatChangesOnceItIsRead(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	next := lithium2
	next.Jar = modrinthtest.FabricJar("lithium", "0.15.0", "missing")
	s := m.modrinth(lithium1, next)
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	r.mark(mods.ActionUpdate, "lithium.jar")
	before, first := m.modsView(), r.modsPlan()
	if len(first.Problems) != 0 {
		t.Fatalf("problems %v", problemKeys(first.Problems))
	}
	_, err := r.applyMods(api.ApplyModsRequest{Plan: first.ID})
	wantKey(t, err, "update.plan_changed")
	sameView(t, m.modsView(), before)
	if r.status().Phase != "stopped" || len(m.works()) != 0 {
		t.Fatalf("left %q", m.works())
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
}

func TestApplyModsRefusals(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth()
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"a.jar": modrinthtest.FabricJar("a", "1"), "b.jar.disabled": modrinthtest.FabricJar("b", "1", "nothing")})
	wantKey(t, r.ApplyMods(t.Context(), api.ApplyModsRequest{Plan: "x"}, nil), "mods.none")
	wantKey(t, r.ApplyMods(t.Context(), api.ApplyModsRequest{}, nil), "api.bad_request")
	r.mark(mods.ActionEnable, "b.jar.disabled")
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "mods.missing")
	r.asked = nil
	r.mark(mods.ActionDisable, "b.jar.disabled")
	r.mark(mods.ActionDisable, "a.jar")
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
	r.mark(mods.ActionDisable, "lithium.jar")
	r.mark(mods.ActionRemove, "own.jar")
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
			if fails { // the second move: a file is in its way
				m.o.cut = func(step string) bool {
					if step == "change:replacing:1" {
						must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mods", "off.jar.disabled"), []byte("mine"), 0o644))
					}
					return false
				}
			}
			r := m.stoppedServer()
			m.addMods(map[string][]byte{"root.jar": modrinthtest.FabricJar("root", "1"), "off.jar": modrinthtest.FabricJar("off", "1")})
			for _, name := range []string{"root.jar", "off.jar"} {
				must(t, os.Chmod(filepath.Join(m.p.ServerDir, "mods", name), 0))
			}
			r.mark(mods.ActionRemove, "root.jar")
			r.mark(mods.ActionDisable, "off.jar")
			no := false // the backup cannot read them either
			_, err := r.applyMods(api.ApplyModsRequest{Backup: &no})
			want := []string{"off.jar.disabled"}
			if fails {
				wantKey(t, err, "update.failed", "mods.put_back")
				want = []string{"off.jar", "off.jar.disabled", "root.jar"}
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
	no := false
	_, err := r.applyMods(api.ApplyModsRequest{Plan: plan.ID, Backup: &no})
	wantKey(t, err, "mods.no_space")
	disk.fill(0)
	var looks atomic.Int64
	space := r.d.o.freeSpace
	r.d.o.freeSpace = func(dir string) (uint64, uint64, error) { // it fills once the first is downloaded
		if len(m.downloads()) > 0 {
			looks.Add(1)
			return 0, 100 << 30, nil
		}
		return space(dir)
	}
	_, err = r.applyMods(api.ApplyModsRequest{Plan: plan.ID})
	wantKey(t, err, "mods.no_space")
	if looks.Load() == 0 || len(m.works()) != 0 || r.status().Phase != "running" {
		t.Errorf("looks %d, left %q", looks.Load(), m.works())
	}
	sameView(t, m.modsView(), before)
	m.changed()
}

// A state.json that cannot be written at each of its saves never leaves a mixture that runs,
// and once the start of the new jars began they stay.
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
			if tt.taken {
				r.d.owed.Store(nil)
			}
			if tt.from == "change:replaced" {
				if !tt.taken && !hasWarning(st, "mods.stuck") {
					t.Errorf("warnings %+v", st.Warnings)
				}
				wantKey(t, r.Start(t.Context()), "update.unfinished") // it does not launch a mixture
			}
			full.Store(false)
			os.Remove(filepath.Join(m.p.ServerDir, "fake.env"))
			if tt.mode != "" { // the new jars stay, and start as they are
				must(t, r.Start(t.Context()))
			}
			if tt.mode != "" || tt.from == "change:started" {
				r.d.noteStarted()
				eventually(t, "it is noted", func() bool { return m.state().Get().Change == nil })
				if got := m.mods(); !slices.Equal(got, afterAll) {
					t.Errorf("mods %q", got)
				}
				return
			}
			if tt.phase == "stopped" { // the next service puts them back
				r.shutdown()
				r = m.boot()
				r.until("running")
				eventually(t, "it is undone", func() bool { return r.status().Operation == nil })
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

// Of two at once only one is done, and nobody plans a change of mods meanwhile.
func TestApplyModsAlone(t *testing.T) {
	t.Parallel()
	var r *running
	var m *machine
	tried := make(chan struct{})
	m = markable(t, func(step string) bool {
		if step == "change:replacing:1" {
			defer close(tried)
			wantKey(t, r.ApplyMods(t.Context(), api.ApplyModsRequest{Plan: "x"}, nil), "daemon.busy_mods", "daemon.busy_until")
			_, err := r.ModsPlan(t.Context(), []state.ModChange{{Action: "disable", File: "stays.jar"}})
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

// The service that ends in the middle leaves it for the next one, and a stop that a person
// asks for during the warning takes nothing away.
func TestStopsWhileModsAreApplied(t *testing.T) {
	t.Parallel()
	var r *running
	m := markable(t, nil)
	r = m.stoppedServer()
	allMarked(t, m, r)
	must(t, r.Start(t.Context()))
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
	if got := m.mods(); !slices.Equal(got, afterAll) || len(m.works()) != 0 {
		t.Errorf("mods %q, %q", got, m.works())
	}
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
	r.mark(mods.ActionUpdate, "lithium.jar")
	before, plan := m.modsView(), r.modsPlan()
	done := make(chan error, 1)
	go func() {
		done <- r.ApplyMods(t.Context(), api.ApplyModsRequest{ID: "m-1", Plan: plan.ID, Changes: r.asked}, func(api.Progress) {})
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
	if st := r.status(); st.Phase != "running" || len(m.works()) != 0 || st.History[0].Detail != opMods {
		t.Errorf("status %+v, left %q", st, m.works())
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
	wantKey(t, r.Start(t.Context()), "update.unfinished")
	if !hasWarning(r.status(), "mods.stuck") {
		t.Errorf("status %+v", r.status().Warnings)
	}
	must(t, os.RemoveAll(work)) // as the message says, once the jars are back
	r.shutdown()
	r = m.boot()
	eventually(t, "the service forgets it", func() bool { return m.state().Get().Change == nil && r.status().Operation == nil })
	must(t, r.Start(t.Context()))
}

// The last failure goes with the server, and no work is left.
func TestDeleteForgetsTheFailure(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1)
	r.mark(mods.ActionDisable, "own.jar")
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	must(t, r.d.state.Update(func(s *state.State) { s.ModsFailed = &state.ModsFailure{Down: true} }))
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	_, err = r.d.deleted(state.Deletion{Aside: filepath.Join(t.TempDir(), "none")})
	must(t, err)
	if st := m.state().Get(); st.ModsFailed != nil || len(m.works()) != 0 {
		t.Errorf("state %s, %q", jsonText(st), m.works())
	}
}

// The note that the jars go back is on disk before the first one moves.
func TestGoingBackIsNotedFirst(t *testing.T) {
	t.Parallel()
	var flaky atomic.Bool
	m := markable(t, nil)
	m.failingMoves(nil)
	m.o.writeState = func(path string, data []byte, mode os.FileMode) error {
		if err := fsutil.WriteAtomic(path, data, mode); err != nil || !flaky.Load() || !strings.Contains(string(data), `"phase": "restoring"`) {
			return err
		}
		return fsutil.ErrNotDurable
	}
	r := m.stoppedServer()
	allMarked(t, m, r)
	must(t, r.Start(t.Context()))
	before := m.modsView()
	flaky.Store(true)
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.backup_made", "mods.stuck")
	if got := m.mods(); slices.Contains(got, "gone.jar") {
		t.Errorf("mods %q", got)
	}
	flaky.Store(false)
	r.shutdown()
	r = m.boot()
	r.until("running")
	sameView(t, m.modsView(), before)
}

// stuckMods is a stopped server with everything of allMarked, whose change fails in its moves
// and is stuck: a jar is put where gone.jar goes back.
func stuckMods(t *testing.T) (*machine, *running) {
	m := markable(t, nil)
	m.failingMoves(func(step string) bool {
		if step == "change:replacing:3" {
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mods", "gone.jar"), []byte("mine"), 0o644))
		}
		return false
	})
	r := m.stoppedServer()
	allMarked(t, m, r)
	return m, r
}

// A restore of a backup ends a stuck change, and keeps its old jars with the rest of the old
// server until Minecraft runs.
func TestRestoreKeepsTheOldJars(t *testing.T) {
	t.Parallel()
	m, r := stuckMods(t)
	m.world("a")
	id := r.made(api.BackupRequest{})
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.backup_made", "mods.stuck")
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
	if len(m.works()) != 0 {
		t.Errorf("left %q", m.works())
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
	r.mark(mods.ActionUpdate, "lithium.jar")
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
	m, r := stuckMods(t)
	m.world("a")
	id := r.made(api.BackupRequest{})
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.backup_made", "mods.stuck")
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

// A failed start that had a backup first names it, and how to put it back, wherever the
// failure is told, while that backup is there.
func TestFailedModsNameTheirBackup(t *testing.T) {
	t.Parallel()
	_, r := failingMods(t, "crash-early", true)
	yes := true
	_, err := r.applyMods(api.ApplyModsRequest{Backup: &yes})
	wantKey(t, err, "update.failed", "mods.backup_made", "mods.stays_stopped")
	var id string
	if items := r.backups().Page.Items; len(items) == 1 {
		id = items[0].ID
	}
	named := func(msgs []i18n.Message) bool {
		return slices.ContainsFunc(msgs, func(m i18n.Message) bool { return m.Key == "mods.backup_made" && slices.Equal(m.Args, []string{id}) })
	}
	if id == "" || !named(api.Messages(err)) || !named(r.listed().LastFailure.Reason) {
		t.Errorf("backup %q, answer %v, failure %+v", id, err, r.listed().LastFailure)
	}
	inStatus := func() bool {
		return slices.ContainsFunc(r.status().Warnings, func(w i18n.Message) bool {
			return w.Key == "mods.down" && strings.Contains(w.Args[0], "mods.backup_made") && strings.Contains(w.Args[0], id)
		})
	}
	if !inStatus() {
		t.Errorf("status %+v", r.status().Warnings)
	}
	must(t, r.DeleteBackup(t.Context(), id))
	if f := r.listed().LastFailure; f == nil || named(f.Reason) || inStatus() || !hasWarning(r.status(), "mods.down") {
		t.Errorf("once deleted: failure %+v, status %+v", f, r.status().Warnings)
	}
}

// A mod that is enabled never runs without the new dependency it needs, even when another
// jar of the change is gone before the jars are moved: the change goes back as a whole.
func TestEnabledModKeepsItsDependency(t *testing.T) {
	t.Parallel()
	m := markable(t, nil)
	m.o.cut = func(step string) bool {
		if step == "change:backed-up" {
			must(t, os.Remove(filepath.Join(m.p.ServerDir, "mods", "lithium.jar")))
		}
		return false
	}
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar, "easyauth.jar.disabled": easyauth2.Jar})
	r.mark(mods.ActionEnable, "easyauth.jar.disabled")
	r.mark(mods.ActionUpdate, "lithium.jar")
	if p := r.modsPlan(); len(p.Enabled) != 1 || !slices.ContainsFunc(p.Updates, func(u state.ModUpdate) bool { return u.Dependency && u.Project == luckperms.Project }) {
		t.Fatalf("plan %s", jsonText(p))
	}
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "update.failed", "mods.backup_made", "mods.lost", "mods.stays_stopped")
	if got := m.mods(); !slices.Equal(got, []string{"easyauth.jar.disabled"}) {
		t.Errorf("mods %q", got)
	}
}

func TestApplyDisableAndUpdate(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	r.mark(mods.ActionDisable, "lithium.jar")
	r.mark(mods.ActionUpdate, "lithium.jar")
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if got := m.mods(); !slices.Equal(got, []string{"LiTh0002.jar.disabled", "easyauth.jar", "own.jar"}) {
		t.Errorf("mods %q", got)
	}
	if w := m.works(); len(w) != 0 {
		t.Errorf("left %q", w)
	}
}

func TestApplyEnableAndUpdate(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	m.renameMod("lithium.jar", "lithium.jar.disabled")
	r.mark(mods.ActionUpdate, "lithium.jar.disabled")
	r.mark(mods.ActionEnable, "lithium.jar.disabled")
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if got := m.mods(); !slices.Equal(got, []string{"LiTh0002.jar", "easyauth.jar", "own.jar"}) {
		t.Errorf("mods %q", got)
	}
}

// Two marks on a jar that somebody replaced since: they are named, and nothing is applied, not
// even the mark of another mod, until they are left out.
func TestTwoMarksOnAJarThatChanged(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	r.mark(mods.ActionDisable, "lithium.jar")
	r.mark(mods.ActionUpdate, "lithium.jar")
	r.mark(mods.ActionDisable, "easyauth.jar")
	m.addMods(map[string][]byte{"lithium.jar": lithium2.Jar})
	before := m.modsView()
	p := r.modsPlan()
	var stale []string
	for _, s := range p.Stale {
		stale = append(stale, s.Action+" "+s.Name+" "+s.Why)
	}
	if !slices.Equal(stale, []string{"disable lithium.jar changed", "update lithium.jar changed"}) ||
		!slices.Equal(problemKeys(p.Problems), []string{"mods.stale"}) || !slices.Equal(p.Problems[0].Args, []string{"lithium.jar"}) {
		t.Fatalf("plan %s", jsonText(p))
	}
	_, err := r.applyMods(api.ApplyModsRequest{Plan: p.ID})
	wantKey(t, err, "mods.stale")
	sameView(t, m.modsView(), before)
	if st := m.state().Get(); st.Change != nil || len(st.History) != 0 || len(m.works()) != 0 {
		t.Errorf("state %s, left %q", jsonText(st), m.works())
	}
	r.asked = r.asked[2:]
	_, err = r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if got := m.mods(); !slices.Equal(got, []string{"easyauth.jar.disabled", "lithium.jar", "own.jar"}) {
		t.Errorf("mods %q", got)
	}
}

// Two marks on a jar that the automatic update replaced, under another name: the request
// names the marked jar as gone, and nothing moves.
func TestTwoMarksOnAJarThatWasUpdated(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
	r.mark(mods.ActionDisable, "lithium.jar")
	r.mark(mods.ActionUpdate, "lithium.jar")
	p := r.modsPlan()
	must(t, os.Remove(filepath.Join(m.p.ServerDir, "mods", "lithium.jar")))
	m.addMods(map[string][]byte{"LiTh0002.jar": lithium2.Jar})
	before, st := m.modsView(), m.state().Get()
	_, err := r.ModsPlan(t.Context(), r.asked)
	wantKey(t, err, "mods.gone")
	if msgs := api.Messages(err); len(msgs) != 1 || !slices.Equal(msgs[0].Args, []string{"lithium.jar"}) {
		t.Errorf("error %v", msgs)
	}
	err = r.ApplyMods(t.Context(), api.ApplyModsRequest{Plan: p.ID, Changes: r.asked}, nil)
	wantKey(t, err, "mods.gone")
	sameView(t, m.modsView(), before)
	if after := m.state().Get(); !reflect.DeepEqual(after, st) || len(m.works()) != 0 {
		t.Errorf("state %s, left %q", jsonText(after), m.works())
	}
}

// A disabled mod updated from the list stays disabled, as its owner's.
func TestUpdateDisabledModFromTheList(t *testing.T) {
	t.Parallel()
	for _, byChange := range []bool{false, true} {
		m, r, _ := withUpdates(t, lithium1, lithium2, easyauth1)
		m.renameMod("lithium.jar", "lithium.jar.disabled")
		if byChange {
			r.byChange("lithium.jar")
		}
		r.mark(mods.ActionUpdate, "lithium.jar.disabled")
		if p := r.modsPlan(); len(p.Updates) != 1 || !p.Updates[0].Disabled || p.Updates[0].Reenable || p.Enabled != nil {
			t.Errorf("by change %v: plan %s", byChange, jsonText(p))
		}
		_, err := r.applyMods(api.ApplyModsRequest{})
		must(t, err)
		if got := m.mods(); !slices.Equal(got, []string{"LiTh0002.jar.disabled", "easyauth.jar", "own.jar"}) {
			t.Errorf("by change %v: mods %q", byChange, got)
		}
		if got := m.state().Get().Updates.ByChange; len(got) != 0 {
			t.Errorf("by change %v: by change %q", byChange, got)
		}
	}
}

// count is how many of ps are the step key.
func count(ps []api.Progress, key string) (n int) {
	for _, p := range ps {
		if p.Step.Key == key {
			n++
		}
	}
	return n
}

func TestApplyAddWithDependency(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, alpha1, alpha3, betty1)
	m.o.findJava = onlyJava25
	r := m.runningServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	r.asked = []state.ModChange{addOf(alpha3)}
	plan := r.modsPlan()
	if len(plan.Updates) != 2 || !plan.Updates[0].Added || plan.Updates[0].Name != "Alpha" || !plan.Updates[1].Dependency || plan.Downgrade {
		t.Fatalf("plan %s", jsonText(plan))
	}
	ps, err := r.applyMods(api.ApplyModsRequest{Now: true})
	must(t, err)
	view := m.modsView()
	for _, v := range []modrinthtest.Version{alpha3, betty1} {
		if got, want := sha512.Sum512([]byte(view[v.ID+".jar"])), sha512.Sum512(v.Jar); got != want {
			t.Errorf("%s is not there: %q", v.ID, slices.Sorted(maps.Keys(view)))
		}
	}
	if count(ps, "update.stopping") != 1 || count(ps, "update.starting") != 1 || r.status().Phase != "running" {
		t.Errorf("progress %s", steps(ps))
	}
	if got := r.backups().Page.Items; len(got) != 1 || got[0].Kind != backup.BeforeChange {
		t.Errorf("backups %+v", got)
	}
}

func TestApplyUpdateToOlder(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth(lithium1, lithium2)
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium2.Jar})
	r.mark(mods.ActionUpdate, "lithium.jar")
	r.asked[0].Project, r.asked[0].Version = lithium1.Project, lithium1.ID
	if plan := r.modsPlan(); !plan.Downgrade || len(plan.Updates) != 1 || !plan.Updates[0].Older || len(plan.Problems) != 0 {
		t.Fatalf("plan %s", jsonText(plan))
	}
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if got := m.mods(); !slices.Equal(got, []string{"LiTh0001.jar"}) {
		t.Errorf("mods %q", got)
	}
	if got, want := sha512.Sum512([]byte(m.modsView()["LiTh0001.jar"])), sha512.Sum512(lithium1.Jar); got != want {
		t.Error("the jar is not that of the version chosen")
	}
	if got := r.backups().Page.Items; len(got) != 1 || got[0].Kind != backup.BeforeChange {
		t.Errorf("backups %+v", got)
	}
}

// partialJar is a mod with more jars inside than are read.
func partialJar() []byte {
	files, list := map[string][]byte{}, []map[string]string{}
	for i := range 400 {
		name := fmt.Sprintf("META-INF/jars/in%d.jar", i)
		files[name] = modrinthtest.FabricJar(fmt.Sprintf("in%d", i), "1")
		list = append(list, map[string]string{"file": name})
	}
	data, err := json.Marshal(map[string]any{"schemaVersion": 1, "id": "huge", "version": "1", "jars": list})
	if err != nil {
		panic(err)
	}
	files["fabric.mod.json"] = data
	return modrinthtest.Zip(files)
}

func TestAddRefusesPartialJar(t *testing.T) {
	t.Parallel()
	huge := modVersion("HuGe0001", "HuGeProj", "Huge", "1.0.0", 0, "26.3")
	huge.Jar = partialJar()
	m := newMachine(t)
	m.modrinth(lithium1, huge)
	m.o.findJava = onlyJava25
	r := m.runningServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	before := m.modsView()
	r.asked = []state.ModChange{addOf(huge)}
	ps, err := r.applyMods(api.ApplyModsRequest{Now: true})
	wantKey(t, err, "mods.unreadable_new")
	if msgs := api.Messages(err); len(msgs) == 0 || !slices.Contains(msgs[0].Args, "Huge") {
		t.Errorf("%+v", msgs)
	}
	if count(ps, "update.stopping") != 0 || r.status().Phase != "running" {
		t.Errorf("progress %s, phase %s", steps(ps), r.status().Phase)
	}
	sameView(t, m.modsView(), before)
}

func TestAddRefusesPartialDependency(t *testing.T) {
	t.Parallel()
	huge := betty1
	huge.Jar = partialJar()
	m := newMachine(t)
	m.modrinth(lithium1, alpha3, huge)
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	before := m.modsView()
	r.asked = []state.ModChange{addOf(alpha3)}
	_, err := r.applyMods(api.ApplyModsRequest{})
	wantKey(t, err, "mods.unreadable_new")
	if msgs := api.Messages(err); len(msgs) == 0 || !slices.Contains(msgs[0].Args, "Betty") {
		t.Errorf("%+v", msgs)
	}
	sameView(t, m.modsView(), before)
}

// An installed mod is only warned of when its new version cannot be read whole.
func TestUpdateToPartialJarGoesOn(t *testing.T) {
	t.Parallel()
	next := lithium2
	next.Jar = partialJar()
	m := newMachine(t)
	m.modrinth(lithium1, next)
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	r.mark(mods.ActionUpdate, "lithium.jar")
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if got, want := sha512.Sum512([]byte(m.modsView()["LiTh0002.jar"])), sha512.Sum512(next.Jar); got != want {
		t.Errorf("mods %q", m.mods())
	}
}
