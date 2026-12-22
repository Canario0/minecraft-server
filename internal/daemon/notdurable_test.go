// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/fsutil"
)

// unsynced makes the state of the daemon be written in place but never synced, once
// the returned flag is set.
func unsynced(m *machine) *atomic.Bool {
	var on atomic.Bool
	m.o.writeState = func(path string, data []byte, mode os.FileMode) error {
		err := fsutil.WriteAtomic(path, data, mode)
		if on.Load() && err == nil {
			return fmt.Errorf("%w: disk gone", fsutil.ErrNotDurable)
		}
		return err
	}
	return &on
}

func TestPendingAdminIsSavedWhenTheSyncFails(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	on := unsynced(m)
	r := m.boot()
	on.Store(true)
	if err := r.d.savePendingAdmin("Steve", "bob"); err != nil {
		t.Fatal(err)
	}
	if got := m.state().Get().PendingAdmin; got != "Steve" {
		t.Errorf("PendingAdmin = %q, want Steve", got)
	}
	if !strings.Contains(m.logged(), "the pending administrator is saved, but not durable") {
		t.Errorf("the log does not say it:\n%s", m.logged())
	}
}

func TestBackupsFolderIsMarkedWhenTheSyncFails(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	dir := t.TempDir()
	m.writeConfig(fmt.Sprintf("[backups]\ndir = %q\n", dir))
	on := unsynced(m)
	r := m.boot()
	on.Store(true)
	if err := r.d.mark(dir); err != nil {
		t.Fatal(err)
	}
	if got := m.state().Get().BackupsMarked; !slices.Equal(got, []string{dir}) {
		t.Errorf("BackupsMarked = %v, want [%s]", got, dir)
	}
	if !strings.Contains(m.logged(), "the mark of the backups folder is saved, but not durable") {
		t.Errorf("the log does not say it:\n%s", m.logged())
	}
	if _, err := os.Stat(filepath.Join(dir, markName)); err != nil {
		t.Error(err)
	}
}

// The record that lets a restore finish or undo after a crash must be durable, or the
// restore does not start.
func TestRestoreRefusesWhenItsRecordCannotBeSynced(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	on := unsynced(m)
	r, id, _, now := m.restorable()
	on.Store(true)
	_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	wantKey(t, err, "daemon.cannot_use")
	sameView(t, view(t, m.p.ServerDir), now)
}

// A deletion that is done is not a failed one because the last record was not synced.
func TestDeleteSucceedsWhenTheFinalSyncFails(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m, "Ana")
	var closing atomic.Bool
	m.o.writeState = func(path string, data []byte, mode os.FileMode) error {
		err := fsutil.WriteAtomic(path, data, mode)
		if closing.Load() && err == nil && !strings.Contains(string(data), `"deletion"`) {
			return fmt.Errorf("%w: disk gone", fsutil.ErrNotDurable)
		}
		return err
	}
	r := m.settled()
	closing.Store(true)
	if _, err := r.deleteServer(api.DeleteRequest{Confirm: "confirmar", Now: true}); err != nil {
		t.Fatal(err)
	}
	if h := r.status().History; len(h) == 0 || h[0].Action != opDelete {
		t.Errorf("history %+v", h)
	}
	empty(t, m.p.ServerDir)
}
