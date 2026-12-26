// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/state"
)

func TestMaintenanceThatCannotBeSaved(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Ana", "Eva"}}.boot(t)
	work := filepath.Join(m.p.ServerDir, ".mcsctl")
	must(t, os.RemoveAll(work))
	must(t, os.WriteFile(work, nil, 0o600))
	if _, err := r.maintenance(api.MaintenanceRequest{On: true}); err == nil {
		t.Error("it began")
	}
	m.wantInside("Ana", "Eva")
	if m.wantWhitelist(false); m.list(roster.WhitelistFile) != friendsIn {
		t.Error("the whitelist was touched")
	}
}

// A copy that is in place, but maybe not on disk, does not count.
func TestMaintenanceThatCannotBeSynced(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can read any folder")
	}
	m, r := maintained{playing: []string{"Ana", "Eva"}}.boot(t)
	work := filepath.Dir(m.maintenancePath())
	must(t, os.MkdirAll(work, 0o750))
	unreadable := func(f func() error) {
		t.Helper()
		must(t, os.Chmod(work, 0o300)) // files can be written in it, and it cannot be synced
		defer os.Chmod(work, 0o750)
		if err := f(); err == nil {
			t.Error("it began")
		}
	}
	unreadable(func() error { _, err := r.maintenance(api.MaintenanceRequest{On: true}); return err })
	m.wantOpen(false)
	m.wantInside("Ana", "Eva")
	r.close()
	unreadable(func() error { _, err := r.maintenance(api.MaintenanceRequest{}); return err })
	m.wantClosed()
}

func TestMaintenanceWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	for _, then := range []bool{true, false} {
		t.Run(fmt.Sprint("then on ", then), func(t *testing.T) {
			t.Parallel()
			m, r := maintained{playing: []string{"Ana", "Eva"}, prepare: func(m *machine) {
				m.o.rosterWait, m.o.maxReply = 200*time.Millisecond, 100*time.Millisecond
				m.fake("silent-admin", "0s")
			}}.boot(t)
			_, err := r.maintenance(api.MaintenanceRequest{On: true, Reason: "new disk"})
			wantKey(t, err, "maintenance.not_closed")
			if s := r.status().Maintenance; s == nil || !s.Open {
				t.Errorf("status %+v", s)
			}
			if then {
				m.fake("normal", "0s")
				must(t, r.Restart(t.Context(), api.StopOptions{}))
				m.wantClosed()
				return
			}
			_, err = r.maintenance(api.MaintenanceRequest{})
			wantKey(t, err, "maintenance.not_opened")
			must(t, r.Stop(t.Context(), api.StopOptions{}))
			r.open()
			m.wantOpen(false)
		})
	}
}

// What was left half way is said, also if the whitelist is on, as Minecraft may hold another list.
func TestMaintenanceLeftHalfWayIsSaid(t *testing.T) {
	t.Parallel()
	left := func(t *testing.T, r *running, key string) {
		t.Helper()
		st := r.status()
		if st.Maintenance == nil || st.Maintenance.Open || !slices.Contains(warningKeys(st), key) {
			t.Errorf("status %+v, warnings %q", st.Maintenance, warningKeys(st))
		}
	}
	keys := []string{"maintenance.left_closing", "maintenance.left_opening"}
	t.Run("no answer", func(t *testing.T) {
		t.Parallel()
		_, r := maintained{on: true, playing: []string{"Ana"}, prepare: func(m *machine) {
			m.o.rosterWait, m.o.maxReply = 200*time.Millisecond, 100*time.Millisecond
			m.fake("silent-admin", "0s")
		}}.boot(t)
		for i, key := range keys {
			if _, err := r.maintenance(api.MaintenanceRequest{On: i == 0}); err == nil {
				t.Fatal("it ended")
			}
			left(t, r, key)
		}
	})
	t.Run("a broken file", func(t *testing.T) {
		t.Parallel()
		m, r := maintained{stopped: true, prepare: func(m *machine) {
			m.o.cut = func(step string) bool { return step == "maintenance:settled" }
		}}.boot(t)
		if _, err := r.maintenance(api.MaintenanceRequest{On: true}); err == nil {
			t.Fatal("not cut")
		}
		r.shutdown()
		m.o.cut = nil
		m.writeList(roster.OpsFile, "[{")
		r = m.boot()
		left(t, r, keys[0])
		m.writeList(roster.OpsFile, twoOps)
		r.close()
		m.wantClosed()
		if got := warningKeys(r.status()); slices.Contains(got, keys[0]) {
			t.Errorf("it ended: %q", got)
		}
	})
	t.Run("in progress", func(t *testing.T) {
		t.Parallel()
		var r *running
		_, r = maintained{playing: []string{"Ana"}, prepare: func(m *machine) {
			m.o.cut = func(step string) bool {
				if step == "maintenance:listed" {
					if got := warningKeys(r.status()); slices.Contains(got, keys[0]) || slices.Contains(got, keys[1]) {
						t.Errorf("at %s: %q", step, got)
					}
				}
				return false
			}
		}}.boot(t)
		r.close()
		r.open()
	})
}

// Once the whitelist is on, a later /whitelist off is of a person, however the closing ended.
func TestOpenedAfterAClosingThatFailedStaysOpen(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Ana", "Eva"}, prepare: func(m *machine) {
		m.o.cut = func(step string) bool {
			if step == "maintenance:on" {
				m.writeList(roster.OpsFile, "[{")
			}
			return false
		}
	}}.boot(t)
	ps, err := r.maintenance(api.MaintenanceRequest{On: true})
	if err != nil || len(ps) != 2 || ps[0].Warning.Key != "maintenance.still_in" {
		t.Errorf("said %+v, %v", ps, err)
	}
	m.writeList(roster.OpsFile, twoOps)
	_, err = r.Command(t.Context(), "whitelist off")
	must(t, err)
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	m.wantWhitelist(false)
	if s := r.status().Maintenance; s == nil || !s.Open {
		t.Errorf("status %+v", s)
	}
}

// Another line of the server, while it is busy, is not the answer to the reload.
func TestOpeningWaitsForTheReload(t *testing.T) {
	t.Parallel()
	var r *running
	m, r := maintained{playing: []string{"Ana"}, prepare: func(m *machine) {
		m.o.quiet = 50 * time.Millisecond
		m.o.cut = func(step string) bool {
			switch log := m.logsOfMinecraft(); {
			case step == "maintenance:off":
				must(t, r.d.sup.Send("slow 100ms Something else"))
				must(t, r.d.sup.Send("slow 1s And another thing"))
			case step == "maintenance:held" && strings.Count(log, "Reloaded the whitelist") != 2:
				t.Errorf("the copy is forgotten before the reload:\n%s", log)
			}
			return false
		}
	}}.boot(t)
	r.close()
	r.open()
	m.wantOpen(false)
}

// Half of the folder is of a backup, so nothing in it is true.
func TestMaintenanceWaitsForARestore(t *testing.T) {
	t.Parallel()
	m, r := maintained{stopped: true, prepare: func(m *machine) {
		m.o.cut = func(step string) bool { return step == "maintenance:saved" }
	}}.boot(t)
	_, err := r.maintenance(api.MaintenanceRequest{On: true})
	if err == nil {
		t.Fatal("not cut")
	}
	r.d.o.cut = nil
	must(t, r.d.state.Update(func(s *state.State) { s.Restore = &state.Restore{Phase: phaseSwapping} }))
	r.d.resumeMaintenance()
	if got := m.list(roster.WhitelistFile); got != friendsIn {
		t.Errorf("the whitelist was touched: %s", got)
	}
	_, err = r.maintenance(api.MaintenanceRequest{On: true})
	wantKey(t, err, "backup.restore_unfinished")
	must(t, r.d.state.Update(func(s *state.State) { s.Restore = nil }))
	r.d.resumeMaintenance()
	m.wantClosed()
}

// Wherever the service dies, the server ends closed or open, as it was asked for, and nobody
// is lost from the whitelist. It dies there twice: also while it finishes.
func TestMaintenanceCutAnywhere(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		maintained
		close, open string // the steps
	}{
		{maintained{}, "saved settled listed reloaded on closed", "saved settled listed off reloaded held forgotten"},
		{maintained{on: true, enforced: true}, "saved settled listed reloaded on closed", "saved settled listed reloaded on held forgotten"},
		{maintained{stopped: true}, "saved settled listed on closed", "saved settled listed off held forgotten"},
		{maintained{on: true, stopped: true}, "saved settled listed on closed", "saved settled listed on held forgotten"},
	} {
		if !c.stopped {
			c.playing = []string{"Ana", "Eva", "Max"}
		}
		phase := map[bool]string{false: "running", true: "stopped"}[c.stopped]
		for _, closing := range []bool{true, false} {
			steps := map[bool]string{true: c.close, false: c.open}[closing]
			name := fmt.Sprintf("on %v, %s, closing %v", c.on, phase, closing)
			// asks begins what is cut, after what goes before it.
			asks := func(t *testing.T, at **machine, cut func(step string) bool) (*machine, *running, error) {
				m, r := c.maintained.boot(t)
				*at = m
				if !closing {
					r.close() // by ana
				}
				m.o.cut = cut
				r.shutdown()
				r = m.boot()
				r.until(phase)
				r.free()
				_, err := r.maintenanceBy("luis", api.MaintenanceRequest{On: closing, Reason: "new disk"})
				return m, r, err
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var all []string
				_, _, err := asks(t, new(*machine), func(step string) bool {
					if step, ok := strings.CutPrefix(step, "maintenance:"); ok {
						all = append(all, step)
					}
					return false
				})
				must(t, err)
				if got := strings.Join(all, " "); got != steps {
					t.Errorf("steps %q, want %q", got, steps)
				}
			})
			for _, step := range strings.Fields(steps) {
				t.Run(name+", "+step, func(t *testing.T) {
					t.Parallel()
					var m *machine
					var left string // the files where it was cut
					cuts := 0
					cut := func(s string) bool {
						if s != "maintenance:"+step {
							return false
						}
						cuts++
						left = m.maintenanceFiles()
						return true
					}
					m, r, err := asks(t, &m, cut)
					if err == nil || cuts != 1 {
						t.Fatalf("cut %d times: %v", cuts, err)
					}
					if now := m.maintenanceFiles(); now != left {
						t.Errorf("it went on after the cut:\n%s\nit was\n%s", now, left)
					}
					r.shutdown()
					m.boot().shutdown()
					// The way with files has not the other steps, and the last one leaves nothing to end.
					if again := slices.Contains([]string{"saved", "settled", "listed", "on", "off", "held"}, step); again != (cuts > 1) {
						t.Errorf("cut %d times, want another while it ends: %v", cuts, again)
					}
					if now := m.maintenanceFiles(); c.stopped && now != left {
						t.Errorf("it went on after the second cut:\n%s\nit was\n%s", now, left)
					}
					m.o.cut = nil
					r = m.boot()
					r.until(phase)
					if closing {
						m.wantClosed()
					} else {
						m.wantOpen(c.on)
					}
					if s := r.status(); closing != (s.Maintenance != nil) || closing && s.Maintenance.Open {
						t.Errorf("status %+v", s.Maintenance)
					}
					var want []string
					if !closing {
						want = append(want, "ana on: new disk")
					}
					if step != "closed" && step != "forgotten" { // it ended, and there was no time to note it
						want = append(want, map[bool]string{true: "luis on: new disk", false: "luis off"}[closing])
					}
					if got := m.maintenanceEvents(); !slices.Equal(got, want) {
						t.Errorf("history %q, want %q", got, want)
					}
				})
			}
		}
	}
}

// A file that does not say who asked for the phase says at least who closed.
func TestMaintenanceWithoutWhoAskedIsOfWhoClosed(t *testing.T) {
	t.Parallel()
	m, r := maintained{stopped: true}.boot(t)
	for _, step := range []struct {
		on   bool
		want []string
	}{{true, []string{"ana on"}}, {false, []string{"ana on", "ana off"}}} {
		m.o.cut = func(s string) bool { return s == "maintenance:settled" }
		r.shutdown()
		r = m.boot()
		r.until("stopped")
		r.free()
		if _, err := r.maintenance(api.MaintenanceRequest{On: step.on}); err == nil {
			t.Fatal("not cut")
		}
		r.shutdown()
		saved, err := os.ReadFile(m.maintenancePath())
		must(t, err)
		without := strings.Replace(string(saved), `"by": "ana",`, "", 1)
		if without == string(saved) {
			t.Fatalf("nobody in %s", saved)
		}
		must(t, os.WriteFile(m.maintenancePath(), []byte(without), 0o600))
		m.o.cut = nil
		r = m.boot()
		if got := m.maintenanceEvents(); !slices.Equal(got, step.want) {
			t.Errorf("history %q, want %q", got, step.want)
		}
	}
}

// maintenanceFiles is what a change of maintenance mode writes.
func (m *machine) maintenanceFiles() string {
	saved, err := os.ReadFile(m.maintenancePath())
	if err != nil {
		saved = nil
	}
	return m.list(roster.WhitelistFile) + "\n" + m.properties() + "\n" + string(saved)
}

// Somebody uses /whitelist add before Minecraft has read the new list, and it writes the one that
// it held over it.
func TestWhitelistAddMeanwhile(t *testing.T) {
	t.Parallel()
	over := ""
	m, r := maintained{playing: []string{"Ana"}, prepare: func(m *machine) {
		m.o.cut = func(step string) bool {
			if step == "maintenance:listed" && over != "" {
				m.writeList(roster.WhitelistFile, over)
				over = ""
			}
			return false
		}
	}}.boot(t)
	over = strings.TrimSuffix(friendsIn, "]") + `,{"uuid":"00000004-0000-4000-8000-000000000000","name":"Zoe"}]`
	r.close()
	m.wantWhitelist(true)
	m.wantListed("Ana", "Luis", "Zoe")
	over = `[{"uuid":"00000001-0000-4000-8000-000000000000","name":"Ana"},{"uuid":"00000002-0000-4000-8000-000000000000","name":"Luis"},{"uuid":"00000004-0000-4000-8000-000000000000","name":"Zoe"},{"uuid":"00000005-0000-4000-8000-000000000000","name":"Pep"}]`
	r.open()
	m.wantOpen(false, "Pep", "Zoe")
}
