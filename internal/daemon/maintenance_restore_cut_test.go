// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/roster"
)

// Wherever the service dies, also while it finishes, the server stays closed, and what comes back
// at the end is of the server that is in place.
func TestRestoreDuringMaintenanceCutAnywhere(t *testing.T) {
	t.Parallel()
	var all []string
	_, r, id := closedWithABackup(t, maintained{stopped: true}, nil)
	r.d.o.cut = func(step string) bool { all = append(all, step); return false }
	_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	r.shutdown()
	swaps := slices.IndexFunc(all, func(s string) bool { return strings.HasPrefix(s, "swapping:") || strings.HasPrefix(s, "aside:") })
	for _, step := range []string{"next:saved", "next:emptied", "next:kept", "next:placed"} {
		if i := slices.Index(all, step); i < 0 || (i < swaps) != (step == "next:saved" || step == "next:emptied") {
			t.Fatalf("no %s, or out of its place: %q", step, all)
		}
	}
	for i, step := range all {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			cuts := 0
			m, r, id := closedWithABackup(t, maintained{stopped: true}, nil)
			m.o.cut = func(s string) bool {
				if s == step {
					cuts++
				}
				return s == step
			}
			r.shutdown()
			r = m.boot()
			_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
			if err == nil || cuts != 1 {
				t.Fatalf("cut %d times: %v", cuts, err)
			}
			r.shutdown()
			m.boot().shutdown()
			m.o.cut = nil
			r = m.boot()
			m.wantOneServer(i >= swaps, false)
			if r.status().Phase == "stopped" {
				must(t, r.Start(t.Context()))
				m.wantOneServer(i >= swaps, false)
			}
			r.until("running")
			eventually(t, "nothing of the restore is left", func() bool { return len(m.restoring()) == 0 && m.state().Get().Restore == nil })
			m.wantEnded(r, i >= swaps, false)
		})
	}
}

// The same over a server that an earlier restore left, and that has not run.
func TestRestoreDuringMaintenanceCutKeepsAnother(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"next:saved", "next:kept", "next:placed"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			m, r, id := closedWithABackup(t, maintained{stopped: true}, func(m *machine) { m.fake("crash-early", "") })
			m.fake("", "")
			if _, err := r.restore(api.RestoreRequest{Backup: id}); err == nil {
				t.Fatal("the restored server started")
			}
			m.wantOneServer(true, false)
			before := r.latest(backup.BeforeRestore)
			r.shutdown()
			m.saveState(stoppedNow(t))
			m.o.cut = func(s string) bool { return s == step }
			r = m.boot()
			if _, err := r.restore(api.RestoreRequest{Backup: before, NoBackup: true}); err == nil {
				t.Fatal("not cut")
			}
			r.shutdown()
			m.boot().shutdown()
			m.o.cut = nil
			r = m.boot()
			placed := step != "next:saved"
			m.wantOneServer(!placed, false)
			got := m.state().Get().Restore
			if placed && got != nil && got.Backup == before {
				got = got.Kept
			}
			if got == nil || got.Backup != id || got.Phase != phaseStarting {
				t.Errorf("the earlier restore is %+v", got)
			}
			m.wantEnded(r, !placed, false)
		})
	}
}

// The maintenance of before is not lost because it cannot be read as the backup is placed.
func TestRestoreWaitsForTheMaintenanceOfBefore(t *testing.T) {
	t.Parallel()
	m, r, id := closedWithABackup(t, maintained{stopped: true}, nil)
	m.o.cut = func(s string) bool { return s == "swapping:3" }
	r.shutdown()
	r = m.boot()
	if _, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true}); err == nil {
		t.Fatal("not cut")
	}
	r.shutdown()
	m.o.cut = nil
	good, err := os.ReadFile(m.maintenancePath())
	must(t, err)
	must(t, os.WriteFile(m.maintenancePath(), []byte("[{"), 0o600))
	r = m.boot()
	if data, err := os.ReadFile(m.maintenancePath()); err != nil || string(data) != "[{" {
		t.Errorf("it was replaced: %s, %v", data, err)
	}
	if got := m.state().Get().Restore; got == nil || got.Phase != phaseSwapping || !hasWarning(r.status(), "backup.restore_unfinished_why") {
		t.Errorf("%+v, warnings %q", got, warningKeys(r.status()))
	}
	r.shutdown()
	must(t, os.WriteFile(m.maintenancePath(), good, 0o600))
	r = m.boot()
	m.wantOneServer(true, false)
	m.wantEnded(r, true, false)
}

// Whatever rename fails, alone or with the next ones, the server that is left is one, once the
// service has begun again.
func TestRestoreDuringMaintenanceRenameFails(t *testing.T) {
	t.Parallel()
	_, r, id := closedWithABackup(t, maintained{stopped: true}, nil)
	var all atomic.Int64
	r.d.o.rename = func(from, to string) error { all.Add(1); return os.Rename(from, to) }
	_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	for n := int64(1); n <= all.Load(); n++ {
		for _, more := range []int64{0, 1, 1000} { // to put it back, too
			t.Run(fmt.Sprintf("%d and %d more", n, more), func(t *testing.T) {
				t.Parallel()
				m, r, id := closedWithABackup(t, maintained{stopped: true}, nil)
				var count atomic.Int64
				fail := func(from, to string) error {
					if c := count.Add(1); c >= n && c <= n+more {
						return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EIO}
					}
					return os.Rename(from, to)
				}
				r.shutdown()
				m.o.rename = fail
				r = m.boot()
				r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
				r.shutdown()
				if count.Load() < n {
					t.Fatal("none failed")
				}
				m.o.rename = nil
				r = m.boot()
				if got := m.state().Get().Restore; got != nil && got.Phase == phaseSwapping {
					t.Fatalf("not finished: %+v", got)
				}
				restored := strings.Contains(m.list(roster.OpsFile), "Zoe")
				m.wantOneServer(restored, false)
				m.wantEnded(r, restored, false)
			})
		}
	}
}

// The backup is all in place, and yet it cannot be finished and is put back: the maintenance too.
func TestRestoreUndoneAfterItsMaintenanceIsInPlace(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"next:kept", "next:placed"} {
		for _, stuck := range []string{"", "next:returned", "next:back", "a rename"} {
			t.Run(step+", "+stuck, func(t *testing.T) {
				t.Parallel()
				m, r, id := closedWithABackup(t, maintained{stopped: true}, nil)
				m.o.cut = func(s string) bool { return s == step }
				r.shutdown()
				r = m.boot()
				if _, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true}); err == nil {
					t.Fatal("not cut")
				}
				r.shutdown()
				again := filepath.Join(m.p.ServerDir, "only-now.txt") // which the swap has to set aside again
				must(t, os.WriteFile(again, nil, 0o644))
				failed := 0
				m.o.rename = func(from, to string) error {
					if from == again || stuck == "a rename" && filepath.Base(from) == roster.OpsFile {
						failed++
						return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EIO}
					}
					return os.Rename(from, to)
				}
				cut := false
				m.o.cut = func(s string) bool { cut = cut || s == stuck; return s == stuck }
				r = m.boot()
				if failed == 0 || strings.HasPrefix(stuck, "next:") && !cut && step == "next:placed" {
					t.Fatalf("failed %d times, cut %v", failed, cut)
				}
				if stuck == "" {
					m.wantOneServer(false, false)
					m.wantEnded(r, false, false)
					return
				}
				r.shutdown()
				m.o.rename, m.o.cut = nil, nil
				r = m.boot()
				restored := strings.Contains(m.list(roster.OpsFile), "Zoe")
				m.wantOneServer(restored, false)
				m.wantEnded(r, restored, false)
			})
		}
	}
}

// What a restore that is forgotten left goes at the next start.
func TestNextMaintenanceOfNoRestoreGoes(t *testing.T) {
	t.Parallel()
	m, r, _ := closedWithABackup(t, maintained{stopped: true}, nil)
	r.shutdown()
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, ".mcsctl", "maintenance.next.json"), []byte("{}"), 0o600))
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, ".mcsctl", ".maintenance.next.json.tmp-1"), []byte("{}"), 0o600))
	m.boot()
	m.wantOneServer(false, false)
}
