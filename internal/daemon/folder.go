// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// folderID tells a folder from another one that has taken its place.
type folderID struct {
	Dev uint64 `json:"dev"`
	Ino uint64 `json:"ino"`
}

func identify(dir string) (*folderID, error) {
	fi, err := os.Stat(dir) // through a link, which is fine
	if err != nil {
		return nil, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, errors.ErrUnsupported
	}
	return &folderID{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}, nil
}

// folderWatch knows a folder that the service works in: the one that was there when it
// began, or the first one that appeared after.
//
// systemd gives the service its own folder to write in, /var/lib/mcsctl, at every start.
// If somebody removes it, or puts another one in its place, the service cannot write in
// the new one until it starts again: systemd leaves it read-only for the service. In it
// the server has its own folder, which the service makes again if it is gone.
type folderWatch struct {
	dir string
	// readOnly, if not nil, reports whether the folder cannot be written. One that
	// becomes so is another one too.
	readOnly func(string) bool
	mu       sync.Mutex
	seen     *folderID
	writable bool         // when it was seen first
	looks    atomic.Int64 // how many times it has looked; for the tests
	told     atomic.Bool  // the log says it
	// ran is whether Minecraft has run since the folder was last seen in its place
	// while it did not: another folder then may be what Minecraft wrote after.
	ran atomic.Bool
}

// watchFolder begins to watch dir, which was seen before if seen is not nil.
func watchFolder(dir string, seen *folderID, readOnly func(string) bool) *folderWatch {
	w := &folderWatch{dir: dir, seen: seen, readOnly: readOnly}
	w.writable = readOnly == nil || !readOnly(dir)
	w.changed()
	return w
}

// forget takes whatever folder there is next as the one of the service.
func (w *folderWatch) forget() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen = nil
}

// id is the folder of the service, or nil if there has been none yet.
func (w *folderWatch) id() *folderID {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seen
}

// changed reports whether the folder is gone or is another one. A folder that cannot
// be looked at for another reason is not, and whatever uses it says why.
func (w *folderWatch) changed() bool {
	defer w.looks.Add(1)
	now, err := identify(w.dir)
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case errors.Is(err, os.ErrNotExist):
		return w.seen != nil
	case err != nil:
		return false
	case w.seen == nil:
		w.seen = now
		w.writable = w.readOnly == nil || !w.readOnly(w.dir)
		return false
	}
	return *now != *w.seen || w.writable && w.readOnly != nil && w.readOnly(w.dir)
}

// readOnlyFolder reports whether the system refuses to write in dir for being read-only,
// as it does inside the service in a folder that took the place of its own.
func readOnlyFolder(dir string) bool {
	return errors.Is(unix.Access(dir, unix.W_OK), unix.EROFS)
}

// folderCheck is what a look at the folders found.
type folderCheck struct {
	gone   error         // the folder of the service is not the one it began with
	server *i18n.Message // the folder of the server is gone while Minecraft runs
}

// checkFolders looks at the folders and does what they need: it is the only one that
// does. The status only shows what the last look found.
func (d *daemon) checkFolders() folderCheck {
	d.folderMu.Lock()
	defer d.folderMu.Unlock()
	c := folderCheck{gone: d.folderGone()}
	if c.gone == nil {
		c.server = d.serverFolder()
	}
	d.lastCheck.Store(&c)
	return c
}

// foldersNow is what the last look at the folders found.
func (d *daemon) foldersNow() folderCheck {
	if c := d.lastCheck.Load(); c != nil {
		return *c
	}
	return folderCheck{}
}

// runChanged is told every change of Minecraft. When a run ends, the folders are
// looked at at once, so that what Minecraft wrote after its folder was removed is
// known for what it is whenever the last look was.
// Once a restored Minecraft runs, what the restore set aside goes, and a confirmed
// change is settled.
func (d *daemon) runChanged(s supervisor.Snapshot) {
	if d.server == nil { // before the service has begun to watch
		return
	}
	if s.Phase == supervisor.Running {
		if r := d.state.Get().Restore; r != nil && (r.Phase == phaseStarting || r.Phase == phaseRan) {
			d.background(opRestore, d.restored)
		}
		if c := d.state.Get().Change; c != nil && c.Phase == changeConfirmed {
			d.background("change", d.settleChange)
		}
		if f := d.state.Get().ModsFailed; f != nil && f.Down {
			d.background("change", d.noLongerDown)
		}
	}
	if s.PID != 0 {
		d.server.ran.Store(true)
		d.ranBefore.Store(true)
		return
	}
	if d.ranBefore.Swap(false) {
		d.checkFolders()
	}
}

// folderGone says that the folder of the service is not the one it began with any
// more, or is nil. If nothing runs and systemd starts the service again, it ends so
// that it begins with the new folder.
func (d *daemon) folderGone() error {
	if d.folder == nil || !d.folder.changed() {
		return nil
	}
	if !d.folder.told.Swap(true) {
		d.log.Printf("the folder %s was removed or replaced, and the service must start again to use it", d.p.StateDir)
	}
	if d.o.restartable && d.idle() {
		select {
		case d.restart <- struct{}{}:
			d.log.Printf("nothing runs, so the service ends so that systemd starts it again with the new %s", d.p.StateDir)
		default:
		}
		return api.Fail(http.StatusServiceUnavailable, "daemon.folder_restarting", d.p.StateDir)
	}
	return api.Fail(http.StatusConflict, "daemon.folder_gone", d.p.StateDir)
}

// serverFolder makes the folder of the server again if it is gone and Minecraft does
// not run. While it runs, it says that what it saves is lost.
func (d *daemon) serverFolder() *i18n.Message {
	running := d.sup.Snapshot().PID != 0
	if !d.server.changed() {
		_, err := os.Stat(d.p.ServerDir)
		if errors.Is(err, os.ErrNotExist) {
			d.makeServerFolder() // gone before there was one
		}
		if !running {
			d.server.ran.Store(false)
		}
		return nil
	}
	if running {
		if !d.server.told.Swap(true) {
			d.log.Printf("the server folder %s was removed or replaced while Minecraft was running", d.p.ServerDir)
		}
		return &i18n.Message{Key: "daemon.server_folder_gone", Args: []string{d.p.ServerDir}}
	}
	// Minecraft makes no manifest: a folder without one that came while it ran is
	// what it wrote after its own was removed.
	if d.server.ran.Swap(false) && !hasManifest(d.p.ServerDir) {
		d.setAside()
	}
	d.server.forget()
	d.server.told.Store(false)
	d.makeServerFolder()
	return nil
}

// hasManifest reports whether there is a manifest in dir, or anything that cannot be
// looked at, which is never set aside.
func hasManifest(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "mcsctl.json"))
	return !errors.Is(err, os.ErrNotExist)
}

// setAside moves away what Minecraft wrote in the folder of the server after somebody
// removed it: Minecraft finds its files from the path of the folder, so its last save
// makes the folder again, with part of the world. Nothing is deleted.
func (d *daemon) setAside() {
	if entries, err := os.ReadDir(d.p.ServerDir); err != nil || len(entries) == 0 {
		return // nothing was written
	}
	to := d.p.ServerDir + ".written-after-removal-" + d.o.now().Format("20060102-150405")
	if err := os.Rename(d.p.ServerDir, to); err != nil {
		d.log.Printf("cannot set aside what Minecraft wrote after its folder was removed: %s", english(cannotUse(d.p.ServerDir, err)))
		return
	}
	d.log.Printf("what Minecraft wrote in %s after it was removed is now in %s", d.p.ServerDir, to)
}

// makeServerFolder makes the folder of the server if it is not there, as the owner of
// the folder of the service. Whatever cannot be done is said by what uses it.
func (d *daemon) makeServerFolder() {
	_, err := os.Stat(d.p.ServerDir)
	if !errors.Is(err, os.ErrNotExist) {
		return
	}
	if err := os.MkdirAll(d.p.ServerDir, 0o750); err != nil {
		d.log.Printf("cannot make the server folder: %s", english(cannotUse(d.p.ServerDir, err)))
		return
	}
	d.server.changed() // the first one
}

// idle reports whether no operation is in progress and Minecraft does not run.
func (d *daemon) idle() bool {
	return d.ops.current() == "" && d.sup.Snapshot().PID == 0
}

// folderRestart is why the service ends when its folder is gone.
func (d *daemon) folderRestart() error {
	err := api.Fail(0, "daemon.folder_restart", d.p.StateDir)
	d.log.Printf("the service has stopped to start again: %s", i18n.New("en").M(err.Msgs[0]))
	return err
}
