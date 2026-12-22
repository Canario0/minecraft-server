// SPDX-License-Identifier: GPL-3.0-only

package logs

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/fsnotify/fsnotify"
)

func TestAStuckCloseBlocksNobody(t *testing.T) {
	dir1, dir2 := t.TempDir(), t.TempDir()
	for _, dir := range []string{dir1, dir2} {
		must(t, os.Mkdir(filepath.Join(dir, folderName), 0o755))
	}

	a := newWaker(dir1)
	if a.hub == nil {
		t.Fatal("the folder cannot be watched")
	}
	stuck, release := make(chan struct{}), make(chan struct{})
	var closed atomic.Bool
	closeWatcher = func(w *fsnotify.Watcher) error {
		if !closed.Swap(true) {
			close(stuck)
			<-release
		}
		return w.Close()
	}
	var running sync.WaitGroup
	t.Cleanup(func() {
		close(release)
		running.Wait()
		closeWatcher = (*fsnotify.Watcher).Close
	})
	running.Go(a.close)
	select {
	case <-stuck:
	case <-time.After(patience):
		t.Fatal("the watcher was never closed")
	}

	done := make(chan struct{})
	running.Go(func() {
		newWaker(dir2).close()
		newWaker(dir1).close()
		close(done)
	})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a stuck close blocks the other followers")
	}
}

func TestRacingWakersCloseEveryWatcher(t *testing.T) {
	var made, closed atomic.Int32
	newWatcher = func() (*fsnotify.Watcher, error) {
		made.Add(1)
		return fsutil.NewWatcher()
	}
	closeWatcher = func(w *fsnotify.Watcher) error {
		closed.Add(1)
		return w.Close()
	}
	t.Cleanup(func() {
		newWatcher = fsutil.NewWatcher
		closeWatcher = (*fsnotify.Watcher).Close
	})
	dir := t.TempDir()
	must(t, os.Mkdir(filepath.Join(dir, folderName), 0o755))

	var racing sync.WaitGroup
	for range 8 {
		racing.Go(func() {
			for range 50 {
				newWaker(dir).close()
			}
		})
	}
	racing.Wait()
	if len(hubs.byDir) != 0 || made.Load() != closed.Load() {
		t.Errorf("%d hubs left, %d watchers made, %d closed", len(hubs.byDir), made.Load(), closed.Load())
	}
}

func TestASecondCloseKeepsTheNewHub(t *testing.T) {
	dir := t.TempDir()
	must(t, os.Mkdir(filepath.Join(dir, folderName), 0o755))
	a := newWaker(dir)
	a.close()
	b := newWaker(dir)
	defer b.close()
	a.close()
	hubs.Lock()
	defer hubs.Unlock()
	if hubs.byDir[b.dir] != b.hub {
		t.Error("a second close removed a newer hub")
	}
}
