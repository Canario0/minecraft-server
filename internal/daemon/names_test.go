// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
)

func TestBackupNames(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	r := m.stoppedServer()
	first := r.made(api.BackupRequest{Temp: true, Name: " Antes  de la boda "})
	if info, err := r.BackupInfo(t.Context(), first); err != nil || info.Name != "Antes de la boda" || info.Permanent {
		t.Errorf("made: %+v %v", info, err)
	}
	c.tick()
	before := len(r.backups().Page.Items)
	_, err := r.backup(api.BackupRequest{Name: "a\nb"})
	wantKey(t, err, "backup.bad_name")
	if e, ok := err.(*api.Error); !ok || e.Code != 400 {
		t.Errorf("%v", err)
	}
	if n := len(r.backups().Page.Items); n != before {
		t.Errorf("%d backups, there were %d", n, before)
	}
	info, err := r.RenameBackup(t.Context(), first, "Después")
	if err != nil || info.Name != "Después" || info.Permanent {
		t.Errorf("%+v %v", info, err)
	}
	if h := r.status().History[0]; h.Action != "backup_renamed" || h.Detail != first || h.User != me(t) {
		t.Errorf("history %+v", h)
	}
	said := len(r.status().History)
	if info, err := r.RenameBackup(t.Context(), first, " Después "); err != nil || info.Name != "Después" || len(r.status().History) != said {
		t.Errorf("the same name: %+v %v, and %d in the history, there were %d", info, err, len(r.status().History), said)
	}
	if info, err = r.RenameBackup(t.Context(), first, ""); err != nil || info.Name != "" {
		t.Errorf("%+v %v", info, err)
	}
	history := len(r.status().History)
	ficha := filepath.Join(m.backupsDir(), first+".json")
	was, err := os.ReadFile(ficha)
	if err != nil {
		t.Fatal(err)
	}
	odd := strings.Replace(string(was), `"loader"`, `"LOADER": "paper", "loader"`, 1)
	odd = strings.Replace(odd, `"world"`, `"World": "other", "world"`, 1)
	odd = strings.Replace(odd, `"permanent": false`, `"permanent": false, "Permanent": true`, 1)
	if err := os.WriteFile(ficha, []byte(odd), 0o640); err != nil {
		t.Fatal(err)
	}
	_, err = r.RenameBackup(t.Context(), first, "x")
	wantKey(t, err, "backup.corrupt")
	if e, ok := err.(*api.Error); !ok || e.Code != 409 {
		t.Errorf("%v", err)
	}
	if now, _ := os.ReadFile(ficha); string(now) != odd {
		t.Errorf("the record changed: %s", now)
	}
	if err := os.WriteFile(ficha, was, 0o640); err != nil {
		t.Fatal(err)
	}
	for _, tt := range [][3]string{{"20261216-120000-ABCDE", "x", "backup.not_found"}, {first, strings.Repeat("x", 61), "backup.bad_name"}} {
		_, err := r.RenameBackup(t.Context(), tt[0], tt[1])
		wantKey(t, err, tt[2])
	}
	if n := len(r.status().History); n != history {
		t.Errorf("what was refused is in the history")
	}
}

func TestRenameDuringABackup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	var hold atomic.Bool
	copying, goOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	m.o.backupCopied = func(string) {
		if hold.Load() {
			once.Do(func() { close(copying); <-goOn })
		}
	}
	r := m.stoppedServer()
	first := r.made(api.BackupRequest{})
	c.tick()
	hold.Store(true)
	done := make(chan error, 1)
	go func() { _, err := r.backup(api.BackupRequest{Name: "second"}); done <- err }()
	<-copying
	info, err := r.RenameBackup(t.Context(), first, "first")
	close(goOn)
	if err != nil || info.Name != "first" {
		t.Errorf("%+v %v", info, err)
	}
	must(t, <-done)
	items := r.backups().Page.Items
	if len(items) != 2 || items[0].Name != "second" || items[1].Name != "first" {
		t.Errorf("%+v", items)
	}
}

// Whatever comes first, a backup that is deleted never comes back because of its name.
func TestRenameAgainstPruneAndDelete(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.writeConfig("[backups]\nkeep = 1\n")
	c := m.clock()
	r := m.stoppedServer()
	for round := range 8 {
		old := r.made(api.BackupRequest{Temp: true})
		c.tick()
		kept := r.made(api.BackupRequest{})
		c.tick()
		var all sync.WaitGroup
		stop := make(chan struct{})
		for _, id := range []string{old, kept} {
			all.Go(func() {
				for n := 0; ; n++ {
					select {
					case <-stop:
						return
					default:
						if _, err := r.RenameBackup(context.Background(), id, fmt.Sprint("n", n)); err != nil && api.First(err).Key != "backup.not_found" {
							t.Errorf("%s: %v", id, err)
							return
						}
					}
				}
			})
		}
		newer := r.made(api.BackupRequest{Temp: true}) // which prunes old
		must(t, r.DeleteBackup(t.Context(), kept))
		close(stop)
		all.Wait()
		c.tick()
		l := r.backups().Page
		if len(l.Items) != 1 || l.Items[0].ID != newer || l.Items[0].Name != "" {
			t.Fatalf("round %d: %+v", round, l.Items)
		}
		if files, _ := filepath.Glob(filepath.Join(m.backupsDir(), "*")); len(files) != 2 {
			t.Fatalf("round %d: %q", round, files)
		}
	}
}

func TestOfferSaysTheNames(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	var free atomic.Uint64
	free.Store(1 << 50)
	m.o.freeSpace = func(string) (uint64, uint64, error) { return free.Load(), 1 << 51, nil }
	r := m.stoppedServer()
	named := r.made(api.BackupRequest{Temp: true, Name: "Antes de la boda"})
	c.tick()
	r.made(api.BackupRequest{Temp: true})
	c.tick()
	size, err := backup.Measure(t.Context(), backup.Source{Dir: m.p.ServerDir})
	must(t, err)
	free.Store(uint64(size) + backup.Margin + backup.Reserve(1<<51) - 1)
	_, err = r.backup(api.BackupRequest{})
	var offer api.FreeOffer
	if e, ok := err.(*api.Error); ok && e.Free != nil {
		offer = *e.Free
	}
	if len(offer.IDs) == 0 || offer.IDs[0] != named || len(offer.Names) != 1 || offer.Names[named] != "Antes de la boda" {
		t.Errorf("%+v %v", offer, err)
	}
}
