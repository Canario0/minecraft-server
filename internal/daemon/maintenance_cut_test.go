// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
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
		{maintained{}, "saved settled listed kicked:Eva kicked:Max reloaded on closed", "saved settled listed off reloaded held forgotten"},
		{maintained{on: true, enforced: true}, "saved settled listed kicked:Eva kicked:Max reloaded on closed", "saved settled listed reloaded on held forgotten"},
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
			asks := func(t *testing.T, cut func(step string) bool) (*machine, *running, error) {
				m, r := c.maintained.boot(t)
				if !closing {
					r.close()
				}
				m.o.cut = cut
				r.shutdown()
				r = m.boot()
				r.until(phase)
				r.free()
				_, err := r.maintenance(api.MaintenanceRequest{On: closing, Reason: "new disk"})
				return m, r, err
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var all []string
				_, _, err := asks(t, func(step string) bool {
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
					m, r, err := asks(t, func(s string) bool { return s == "maintenance:"+step })
					if err == nil {
						t.Fatal("not cut")
					}
					r.shutdown()
					m.boot().shutdown()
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
					m.maintenanceEvents()
				})
			}
		}
	}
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
	over = strings.TrimSuffix(friendsIn, "]") + `,{"uuid":"4","name":"Zoe"}]`
	r.close()
	m.wantWhitelist(true)
	m.wantListed("Ana", "Luis", "Zoe")
	over = `[{"uuid":"1","name":"Ana"},{"uuid":"2","name":"Luis"},{"uuid":"4","name":"Zoe"},{"uuid":"5","name":"Pep"}]`
	r.open()
	m.wantOpen(false, "Pep", "Zoe")
}
