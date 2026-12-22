// SPDX-License-Identifier: GPL-3.0-only

package logs

import (
	"context"
	"path/filepath"
	"sync"
	"time"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/fsnotify/fsnotify"
)

// lookEvery is how often to look at a log if nothing says that it changed.
const lookEvery = time.Second

// newWatcher lets the tests do without events, as when the account has too many
// watchers.
var newWatcher = fsutil.NewWatcher

// closeWatcher lets the tests make a close hang, as the kernel's sometimes does.
var closeWatcher = (*fsnotify.Watcher).Close

// hubs has one hub for each folder that someone follows. Linux limits how many
// watchers an account can have, and macOS opens every file of a watched folder.
var hubs = struct {
	sync.Mutex
	byDir map[string]*hub
}{byDir: map[string]*hub{}}

// hub tells its wakers when something changes in a folder. hubs guards it.
type hub struct {
	dir    string
	w      *fsnotify.Watcher
	wakers map[*waker]struct{}
}

// waker waits for changes in the logs of a server.
type waker struct {
	dir string
	hub *hub // nil while the folder cannot be watched
	c   chan struct{}
}

func newWaker(dir string) *waker {
	w := &waker{dir: filepath.Join(dir, folderName), c: make(chan struct{}, 1)}
	w.join()
	return w
}

// join makes a watcher outside hubs, since that can be slow. A waker that loses the
// race to make the hub joins the winner's and closes its own.
func (w *waker) join() {
	if w.joinHub(nil) != nil {
		return
	}
	fw, err := newWatcher()
	if err != nil {
		return
	}
	if fw.Add(w.dir) != nil || w.joinHub(fw).w != fw {
		closeWatcher(fw)
	}
}

// joinHub joins the folder's hub, made with fw if there is none. Without either it
// returns nil.
func (w *waker) joinHub(fw *fsnotify.Watcher) *hub {
	hubs.Lock()
	defer hubs.Unlock()
	h := hubs.byDir[w.dir]
	if h == nil {
		if fw == nil {
			return nil
		}
		h = &hub{dir: w.dir, w: fw, wakers: map[*waker]struct{}{}}
		hubs.byDir[w.dir] = h
		go h.run()
	}
	h.wakers[w] = struct{}{}
	w.hub = h
	return h
}

func (w *waker) close() {
	if w.hub == nil {
		return
	}
	if w.leave() {
		closeWatcher(w.hub.w)
	}
}

// leave reports whether w was the hub's last waker, whose watcher must be closed.
func (w *waker) leave() bool {
	hubs.Lock()
	defer hubs.Unlock()
	delete(w.hub.wakers, w)
	if len(w.hub.wakers) > 0 {
		return false
	}
	if hubs.byDir[w.hub.dir] == w.hub {
		delete(hubs.byDir, w.hub.dir)
	}
	return true
}

// run ends when the watcher is closed.
func (h *hub) run() {
	for {
		var ok bool
		select {
		case _, ok = <-h.w.Events:
		case _, ok = <-h.w.Errors:
		}
		if !ok {
			return
		}
		hubs.Lock()
		for w := range h.wakers {
			select {
			case w.c <- struct{}{}:
			default:
			}
		}
		hubs.Unlock()
	}
}

// wait returns when something may have changed or stop is closed, with an error if
// ctx ends.
func (w *waker) wait(ctx context.Context, stop <-chan struct{}) error {
	timer := time.NewTimer(lookEvery)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-w.c:
	case <-stop:
	case <-timer.C:
		if w.hub == nil {
			w.join()
		}
	}
	return nil
}
