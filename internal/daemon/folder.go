package daemon

import (
	"errors"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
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
// the new one until it starts again. In it the server has its own folder, which the
// service makes again if it is gone.
type folderWatch struct {
	dir   string
	mu    sync.Mutex
	seen  *folderID
	looks atomic.Int64 // how many times it has looked; for the tests
	told  atomic.Bool  // the log says it
	// removed is whether it was gone while Minecraft ran: what is there before Minecraft
	// ends is what Minecraft wrote after.
	removed atomic.Bool
}

// watchFolder begins to watch dir, which was seen before if seen is not nil.
func watchFolder(dir string, seen *folderID) *folderWatch {
	w := &folderWatch{dir: dir, seen: seen}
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
		return false
	}
	return *now != *w.seen
}

// folderGone says that the folder of the service is not the one it began with any
// more, or is nil. If nothing runs and systemd starts the service again, it ends so
// that it begins with the new folder.
func (d *daemon) folderGone() error {
	if d.folder == nil || !d.folder.changed() {
		return nil
	}
	if !d.folder.told.Swap(true) {
		d.log.Printf("the folder %s was removed or replaced; the service cannot write in the new one until it starts again", d.p.StateDir)
	}
	if d.o.restartable && d.idle() {
		select {
		case d.restart <- struct{}{}:
		default:
		}
		return api.Fail(http.StatusServiceUnavailable, "daemon.folder_restarting", d.p.StateDir)
	}
	return api.Fail(http.StatusConflict, "daemon.folder_gone", d.p.StateDir)
}

// serverFolder makes the folder of the server again if it is gone and Minecraft does
// not run. While it runs, it says that what it saves is lost.
func (d *daemon) serverFolder() *i18n.Message {
	if d.server == nil || !d.server.changed() {
		_, err := os.Stat(d.p.ServerDir)
		if errors.Is(err, os.ErrNotExist) {
			d.makeServerFolder() // gone before there was one
		}
		return nil
	}
	if d.sup.Snapshot().PID != 0 {
		if !d.server.told.Swap(true) {
			d.log.Printf("the server folder %s was removed or replaced while Minecraft was running", d.p.ServerDir)
			_, err := os.Stat(d.p.ServerDir)
			d.server.removed.Store(errors.Is(err, os.ErrNotExist))
		}
		return &i18n.Message{Key: "daemon.server_folder_gone", Args: []string{d.p.ServerDir}}
	}
	if d.server.removed.Swap(false) {
		d.setAside()
	}
	d.server.forget()
	d.server.told.Store(false)
	d.makeServerFolder()
	return nil
}

// setAside moves away what Minecraft wrote in the folder of the server after somebody
// removed it: Minecraft finds its files from the path of the folder, so its last save
// makes the folder again, with part of the world. Nothing is deleted.
func (d *daemon) setAside() {
	if _, err := os.Stat(d.p.ServerDir); err != nil {
		return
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
	err := api.Fail(0, "daemon.folder_restart", d.p.ServerDir)
	d.log.Print(i18n.New("en").M(err.Msgs[0]))
	return err
}
