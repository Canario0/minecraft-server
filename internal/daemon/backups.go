package daemon

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

const (
	// saveWait is how long Minecraft has to say that it has saved the world before a backup.
	saveWait = 60 * time.Second
	// markName is the mark that a backup leaves in a folder of backups that is not the one
	// of the service: without it, that folder may be the mount point of a disk that is not
	// mounted, on the disk of the machine.
	markName = ".mcsctl-backups"
	// maxMods is how many jars a backup names.
	maxMods = 500
)

// lastBackup is the newest backup of a folder of backups: nil if it has none, or if it
// could not be looked at then.
type lastBackup struct {
	dir    string
	brief  *api.BackupBrief
	failed time.Time // when the folder could not be looked at; zero if it could
}

// lookRetry is how long a folder of backups that could not be looked at waits to be
// looked at again for the status.
const lookRetry = time.Minute

func brief(info backup.Info) *api.BackupBrief {
	return &api.BackupBrief{ID: info.ID, At: info.Created, Kind: info.Kind, Size: info.Size}
}

// backupsDir is the folder of backups of the settings, and whether it is one of the
// person's own (D6). The default one is in the folder of the service, which systemd gives
// it, so in production they are the same.
func (d *daemon) backupsDir() (dir string, own bool) {
	dir = d.settings.current().Backups.Dir
	if dir == config.Default().Backups.Dir {
		return filepath.Join(d.p.StateDir, "backups"), false
	}
	return filepath.Clean(dir), true
}

// backupFolder is the folder of backups, or why a backup cannot be written there now (D6).
// The one of the service is created if create is set and it is missing; one of the
// person's own never is, so that a backup never goes to the disk of the machine in place
// of a disk that is not mounted.
func (d *daemon) backupFolder(create bool) (string, error) {
	dir, own := d.backupsDir()
	fi, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist) && !own:
		if !create {
			return dir, nil
		}
		if err := os.Mkdir(dir, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
			return dir, cannotUse(dir, err)
		}
		if err := os.Chmod(dir, 0o750); err != nil {
			return dir, cannotUse(dir, err)
		}
	case errors.Is(err, fs.ErrNotExist):
		return dir, api.Fail(http.StatusConflict, "backup.dir_missing", dir, dir, dir)
	case err != nil:
		return dir, cannotUse(dir, err)
	case !fi.IsDir():
		return dir, api.Fail(http.StatusConflict, "backup.dir_not_folder", dir)
	}
	if own {
		_, err := os.Lstat(filepath.Join(dir, markName))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if slices.Contains(d.state.Get().BackupsMarked, dir) {
				return dir, api.Fail(http.StatusConflict, "backup.dir_unmounted", dir, markName)
			}
		case err != nil:
			return dir, cannotUse(dir, err)
		}
	}
	if d.o.readOnly != nil && d.o.readOnly(dir) {
		return dir, api.Fail(http.StatusConflict, "backup.dir_read_only", dir, dir)
	}
	return dir, nil
}

// backups returns the store, or why backups cannot be made now (D6).
func (d *daemon) backups() (backup.Store, error) {
	dir, err := d.backupFolder(true)
	return d.store(dir), err
}

func (d *daemon) store(dir string) backup.Store { return backup.Store{Dir: dir, Now: d.o.now} }

// mark leaves the mark in a folder of the person's own, and remembers it, so that from
// then on its absence says that the disk may not be mounted.
func (d *daemon) mark(dir string) error {
	if _, own := d.backupsDir(); !own {
		return nil
	}
	path := filepath.Join(dir, markName)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		text := "This folder holds the backups of mcsctl. Do not remove this file: without it, mcsctl takes the folder for a disk that is not mounted.\n"
		if err := fsutil.WriteAtomic(path, []byte(text), 0o640); err != nil {
			return backupFailed(dir, err)
		}
	} else if err != nil {
		return cannotUse(path, err)
	}
	if slices.Contains(d.state.Get().BackupsMarked, dir) {
		return nil
	}
	err := d.state.Update(func(s *state.State) {
		s.BackupsMarked = append(slices.DeleteFunc(s.BackupsMarked, func(m string) bool { return m == dir }), dir)
		if n := len(s.BackupsMarked); n > state.MaxMarked {
			s.BackupsMarked = s.BackupsMarked[n-state.MaxMarked:]
		}
	})
	if err != nil {
		return cannotUse(statePath(d.p), err)
	}
	return nil
}

// backupFailed is a failure to write in the folder of backups, in the words of the person.
func backupFailed(dir string, err error) error {
	return &detailed{err: api.Fail(http.StatusInternalServerError, "backup.cannot_write", i18n.Known(err)), detail: dir + ": " + err.Error()}
}

func (d *daemon) freeSpace(dir string) (free, total uint64, err error) {
	if d.o.freeSpace != nil {
		return d.o.freeSpace(dir)
	}
	return backup.FreeSpace(dir)
}

// lowSpace is a disk of backups without room for one, and what removing old backups
// would free, if that is enough.
type lowSpace struct {
	dir                  string
	need, have, reserved uint64
}

func (e *lowSpace) Error() string { return english(e) }
func (e *lowSpace) Message() i18n.Message {
	size := func(n uint64) string { return i18n.Size(int64(min(n, 1<<62))) }
	return i18n.Message{Key: "backup.no_space", Args: []string{e.dir, size(e.need), size(e.have), size(e.reserved)}}
}

// room checks that a backup of size bytes fits in the folder of store and leaves the
// reserve of its disk free. It returns what it needs, the reserve and a check of the
// reserve for while it is written. Without room the error is an *api.Error with the
// old backups that would make it, if there are.
func (d *daemon) room(store backup.Store, size int64) (check func() error, err error) {
	free, total, err := d.freeSpace(store.Dir)
	if err != nil {
		return nil, cannotUse(store.Dir, err)
	}
	reserve := backup.Reserve(total)
	need := uint64(max(size, 0)) + backup.Margin + reserve
	if free < need {
		low := &lowSpace{dir: store.Dir, need: need, have: free, reserved: reserve}
		e := &api.Error{Code: http.StatusConflict, Msgs: []i18n.Message{low.Message()}}
		d.storeMu.Lock()
		ids, freed := store.Freeable(need - free)
		d.storeMu.Unlock()
		if len(ids) > 0 && freed >= need-free {
			e.Free = &api.FreeOffer{IDs: ids, Bytes: freed}
		}
		return nil, e
	}
	return func() error {
		free, _, err := d.freeSpace(store.Dir)
		if err != nil {
			return cannotUse(store.Dir, err)
		}
		if free < reserve {
			return &lowSpace{dir: store.Dir, need: need, have: free, reserved: reserve}
		}
		return nil
	}, nil
}

// roomGuard looks at the free space again each time backup.Margin more bytes are
// written, and stops the backup if it has gone below the reserve.
type roomGuard struct {
	w     io.Writer
	check func() error
	n     int64
}

func (g *roomGuard) Write(p []byte) (int, error) {
	n, err := g.w.Write(p)
	before := g.n
	g.n += int64(n)
	if err == nil && g.n/backup.Margin != before/backup.Margin {
		err = g.check()
	}
	return n, err
}

// steadyForBackup says whether Minecraft runs, which needs save-off, or is stopped, and
// fails if it is starting or stopping.
func (d *daemon) steadyForBackup() (running bool, err error) {
	switch snap := d.sup.Snapshot(); {
	case snap.Phase == supervisor.Running && !snap.Closing:
		return true, nil
	case snap.Phase == supervisor.Stopped, snap.Phase == supervisor.Failed:
		return false, nil
	}
	return false, api.Fail(http.StatusConflict, "backup.not_steady")
}

// backupSource is what a backup copies, and the info that describes it.
func (d *daemon) backupSource(m instance.Manifest) (backup.Source, backup.Info) {
	world, err := instance.Property(d.p.ServerDir, "level-name")
	if err != nil || world == "" {
		world = "world"
	}
	_, err = os.Lstat(filepath.Join(d.p.ServerDir, world, "level.dat"))
	info := backup.Info{
		Loader: m.Loader, GameVersion: m.GameVersion, LoaderVersion: m.LoaderVersion, World: world,
		NoWorld: errors.Is(err, fs.ErrNotExist), Mods: jars(d.p.ServerDir), Version: d.version,
	}
	return backup.Source{Dir: d.p.ServerDir, World: world}, info
}

// jars are those in mods/ and plugins/, at most maxMods.
func jars(dir string) []string {
	var all []string
	for _, sub := range []string{"mods", "plugins"} {
		f, err := os.Open(filepath.Join(dir, sub))
		if err != nil {
			continue
		}
		for len(all) < maxMods {
			es, err := f.ReadDir(256)
			for _, e := range es {
				if strings.HasSuffix(e.Name(), ".jar") && e.Type().IsRegular() && len(all) < maxMods {
					all = append(all, sub+"/"+e.Name())
				}
			}
			if err != nil {
				break
			}
		}
		f.Close()
	}
	slices.Sort(all)
	return all
}

// mayBackUp fails with why a backup cannot begin now, before anybody is warned.
func (d *daemon) mayBackUp() error {
	m, err := d.manifest()
	if err != nil {
		return err
	}
	if _, err := d.steadyForBackup(); err != nil {
		return err
	}
	store, err := d.backups()
	if err != nil {
		return err
	}
	src, _ := d.backupSource(m)
	size, err := backup.Measure(d.ops.base, src)
	if err != nil {
		return err
	}
	_, err = d.room(store, size)
	return err
}

// makeBackup does the part that restore, delete and the schedule share: the folder and
// space checks, save-off and save-on if Minecraft runs, Store.Create with op's progress,
// and the cached newest. It does not warn the players: its caller does. Nor does it
// remove old backups, which is done once the whole operation has gone well.
func (d *daemon) makeBackup(op *operation, kind backup.Kind, user string, emit func(api.Progress)) (backup.Info, error) {
	step := func(key string) { emit(api.Progress{Step: i18n.Message{Key: key}}) }
	m, err := d.manifest()
	if err != nil {
		return backup.Info{}, err
	}
	running, err := d.steadyForBackup()
	if err != nil {
		return backup.Info{}, err
	}
	store, err := d.backups()
	if err != nil {
		return backup.Info{}, err
	}
	src, info := d.backupSource(m)
	size, err := backup.Measure(op.ctx, src)
	if err != nil {
		return backup.Info{}, err
	}
	check, err := d.room(store, size)
	if err != nil {
		return backup.Info{}, err
	}
	if err := d.mark(store.Dir); err != nil {
		return backup.Info{}, err
	}
	saveOn := func() {}
	if running {
		d.ops.progress(op, api.StepSaving, 0, 0)
		step("daemon.backup.saving")
		on, err := d.saveOff(op)
		saveOn = on
		defer on() // always, also if the copy fails or the service shuts down
		if err != nil {
			return backup.Info{}, err
		}
	}
	d.ops.progress(op, api.StepCopying, 0, size)
	step("daemon.backup.copying")
	now := d.o.now()
	info.ID, info.Created, info.Kind, info.User = backup.NewID(now), now.UTC(), kind, user
	made, err := store.Create(op.ctx, src, info, backup.CreateOptions{
		Progress: func(done, total int64) { d.ops.progress(op, api.StepCopying, done, total) },
		Copied:   d.o.backupCopied,
		Wrap: func(w io.Writer) io.Writer {
			if d.o.backupWrap != nil {
				w = d.o.backupWrap(w)
			}
			return &roomGuard{w: w, check: check}
		},
		Checking: func() {
			saveOn() // the server folder is not read any more
			d.ops.progress(op, api.StepChecking, 0, 0)
			step("daemon.backup.checking")
		},
	})
	if low, ok := errors.AsType[*lowSpace](err); ok {
		err = low // it is not a failure to write
	}
	if err != nil {
		return backup.Info{}, err
	}
	d.storeMu.Lock() // after any look at the folder that began before
	d.last.Store(&lastBackup{dir: store.Dir, brief: brief(made)})
	d.storeMu.Unlock()
	if n := len(made.Unsteady); n > 0 {
		d.log.Printf("backup %s: files that kept changing while they were copied: %q", made.ID, made.Unsteady)
		emit(api.Progress{Warning: i18n.Message{Key: "backup.unsteady", Args: []string{strconv.Itoa(n)}}})
	}
	return made, nil
}

// saveOff tells Minecraft to stop saving and to save everything now, and waits until it
// says that it has. saveOn tells it to save again, once, whatever happened: call it.
func (d *daemon) saveOff(op *operation) (saveOn func(), err error) {
	saveOn = sync.OnceFunc(func() {
		if err := d.sup.Send("save-on"); err != nil {
			d.log.Printf("cannot tell Minecraft to save again: %s", english(err))
		}
	})
	if err := d.useConsole(); err != nil {
		return saveOn, err
	}
	defer d.console.RUnlock()
	lines, leave := d.sup.Subscribe()
	defer leave()
	for _, line := range []string{"save-off", "save-all flush"} {
		if err := d.sup.Send(line); err != nil {
			return saveOn, err
		}
	}
	wait := cmp.Or(d.o.saveWait, saveWait)
	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	for {
		select {
		case line, ok := <-lines:
			if ok && saved(line) {
				return saveOn, nil
			}
			if !ok {
				lines = nil
			}
		case <-timeout.C:
			return saveOn, api.Fail(http.StatusConflict, "backup.save_timeout", strconv.Itoa(int(wait/time.Second)))
		case <-op.ctx.Done():
			return saveOn, op.ctx.Err()
		}
	}
}

// saved reports whether a line of the console is Minecraft saying that the world is saved,
// with its prefix or Paper's: never a player who writes it.
func saved(line string) bool {
	if m := threadLine.FindStringSubmatch(line); m != nil {
		return m[1] == "Server thread" && m[2] == "Saved the game"
	}
	if m := paperLine.FindStringSubmatch(line); m != nil {
		return m[1] == "Saved the game"
	}
	return false
}

// Backup follows the pattern of Setup: it goes on if the client leaves.
func (d *daemon) Backup(ctx context.Context, user string, r api.BackupRequest, on func(api.Progress)) error {
	kind := backup.Manual
	if r.Temp {
		kind = backup.Automatic
	}
	// Neither while Minecraft starts nor while it stops, whatever operation does it.
	if _, err := d.manifest(); err != nil {
		return err
	}
	if _, err := d.steadyForBackup(); err != nil {
		return err
	}
	op, err := d.ops.begin(opBackup, asker{user: user, id: r.ID})
	if err != nil {
		return err
	}
	// What can be told before anybody is warned has its own answer.
	if err := d.mayBackUp(); err != nil {
		defer d.ops.end(op)
		return d.outcome(op, err)
	}
	progress := make(chan api.Progress, 64)
	type ending struct {
		info backup.Info
		err  error
	}
	result := make(chan ending, 1)
	d.background(opBackup, func() {
		end := ending{err: api.Fail(http.StatusInternalServerError, "api.internal")} // if it panics
		defer func() {
			if v := recover(); v != nil {
				api.LogPanic(d.log, opBackup, v)
			}
			d.ops.end(op)
			result <- end
		}()
		end.info, end.err = d.backUp(op, kind, user, r.Now, func(p api.Progress) {
			select {
			case progress <- p:
			default: // nobody reads, and the backup does not wait for anybody
			}
		})
		end.err = d.outcome(op, end.err)
	})
	for {
		select {
		case p := <-progress:
			on(p)
		case end := <-result:
			for len(progress) > 0 {
				on(<-progress)
			}
			if end.err == nil {
				info := end.info
				on(api.Progress{Step: i18n.Message{Key: "daemon.backup.done", Args: []string{
					info.ID, info.Created.UTC().Format(time.RFC3339), i18n.Size(info.Size)}}})
			}
			return end.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// backUp is a backup that a person asked for: warned, made, noted and followed by the
// removal of what retention says.
func (d *daemon) backUp(op *operation, kind backup.Kind, user string, now bool, emit func(api.Progress)) (backup.Info, error) {
	if d.sup.Snapshot().Phase == supervisor.Running {
		if err := d.warnFor(op, d.settings.current().Backups.WarnPlayers, reminders, now, "game.backup"); err != nil {
			return backup.Info{}, err
		}
	} else if err := d.ops.commit(op); err != nil {
		return backup.Info{}, err
	}
	info, err := d.makeBackup(op, kind, user, emit)
	if err != nil {
		return info, err
	}
	if op.told {
		d.newMegaphone().tell("game.backup_done")
	}
	d.record(user, opBackup, info.ID)
	d.prune(info.ID)
	return info, nil
}

// prune removes the temporary backups that retention does not keep. It is not anybody's
// action, so it only goes to the log.
func (d *daemon) prune(protect ...string) {
	dir, err := d.backupFolder(false)
	if err != nil {
		return
	}
	c := d.settings.current().Backups
	d.storeMu.Lock()
	removed, err := d.store(dir).Prune(c.KeepAutomatic, c.KeepBeforeChange, protect...)
	d.storeMu.Unlock()
	if len(removed) > 0 {
		d.log.Printf("old backups removed: %s", strings.Join(removed, ", "))
	}
	if err != nil {
		d.log.Printf("cannot remove old backups: %s", english(err))
	}
}

// backupError gives the errors of the store the status that they deserve.
func backupError(err error) error {
	e, ok := errors.AsType[*backup.Error](err)
	if !ok {
		return err
	}
	switch e.Msg.Key {
	case "backup.not_found":
		return &api.Error{Code: http.StatusNotFound, Msgs: []i18n.Message{e.Msg}}
	case "backup.bad_id", "backup.two_cursors":
		return &api.Error{Code: http.StatusBadRequest, Msgs: []i18n.Message{e.Msg}}
	}
	return err
}

func (d *daemon) Backups(q backup.Query) (api.BackupList, error) {
	dir, problem := d.backupFolder(false)
	page, err := d.store(dir).Page(q)
	if err != nil {
		return api.BackupList{}, backupError(err)
	}
	if _, err := d.manifest(); err != nil {
		problem = errors.Join(err, problem)
	}
	c := d.settings.current().Backups
	return api.BackupList{Dir: dir, Page: page, Every: c.Every, KeepAutomatic: c.KeepAutomatic, Problem: api.Messages(problem)}, nil
}

func (d *daemon) KeepBackup(user, id string) (backup.Info, error) {
	dir, _ := d.backupsDir()
	d.storeMu.Lock()
	info, err := d.store(dir).Keep(id)
	d.storeMu.Unlock()
	if err != nil {
		return backup.Info{}, backupError(err)
	}
	d.record(user, "backup_kept", id)
	return info, nil
}

func (d *daemon) DeleteBackup(user, id string) error {
	dir, _ := d.backupsDir()
	d.storeMu.Lock()
	err := d.store(dir).Delete(id)
	d.storeMu.Unlock()
	if err != nil {
		return backupError(err)
	}
	d.record(user, "backup_deleted", id)
	if last := d.last.Load(); last != nil && last.brief != nil && last.brief.ID == id {
		d.lookAtBackups()
	}
	return nil
}

// FreeBackups removes those backups if they are exactly what Freeable gives for the
// bytes that they take: the oldest temporary ones, without a permanent one or the newest
// of all.
func (d *daemon) FreeBackups(ctx context.Context, user string, ids []string) error {
	dir, _ := d.backupsDir()
	store := d.store(dir)
	d.storeMu.Lock()
	defer d.storeMu.Unlock()
	var bytes uint64
	for i, id := range ids {
		info, err := store.Get(id)
		if e, ok := errors.AsType[*backup.Error](err); ok && e.Msg.Key == "backup.not_found" || slices.Contains(ids[:i], id) {
			return api.ErrFreeChanged
		}
		if err != nil {
			return backupError(err)
		}
		bytes += uint64(max(info.Size, 0))
	}
	offered, _ := store.Freeable(bytes)
	if !slices.Equal(slices.Sorted(slices.Values(offered)), slices.Sorted(slices.Values(ids))) {
		return api.ErrFreeChanged
	}
	var removed []string
	var first error
	for _, id := range ids {
		if ctx.Err() != nil && first == nil {
			first = ctx.Err()
		}
		if first != nil {
			break
		}
		if err := store.Delete(id); err != nil {
			first = backupError(err)
			break
		}
		removed = append(removed, id)
	}
	if len(removed) > 0 {
		d.recordAll(user, "backup_deleted", removed)
	}
	return first
}

// watchBackups looks at the folder of backups when the service begins, and again each
// time lookAtBackups asks: it finds the newest backup. The first time it also removes
// what an interrupted backup left, which Clean only takes if it is old: a backup that
// begins meanwhile is not. Later a backup that takes long could lose its archive to it.
func (d *daemon) watchBackups() {
	d.background("backups", func() {
		d.readBackups(true)
		for {
			select {
			case <-d.ops.base.Done():
				return
			case <-d.lookAgain:
			}
			d.readBackups(false)
		}
	})
}

// lookAtBackups asks for the folder of backups to be looked at again. It does not wait.
func (d *daemon) lookAtBackups() {
	select {
	case d.lookAgain <- struct{}{}:
	default: // it is asked already
	}
}

// readBackups finds the newest backup and, if clean is set, removes what an interrupted
// backup left.
func (d *daemon) readBackups(clean bool) {
	dir, err := d.backupFolder(false) // the one of the service is made by the first backup
	if err != nil {
		d.last.Store(&lastBackup{dir: dir, failed: time.Now()})
		return
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		d.last.Store(&lastBackup{dir: dir})
		return
	}
	store := d.store(dir)
	if clean {
		if err := store.Clean(); err != nil {
			d.log.Printf("cannot remove what an interrupted backup left in %s: %s", dir, english(err))
		}
	}
	d.storeMu.Lock()
	defer d.storeMu.Unlock()
	newest, ok, err := store.Newest()
	switch {
	case err != nil:
		d.log.Printf("cannot look for the last backup: %s", english(err))
		d.last.Store(&lastBackup{dir: dir, failed: time.Now()})
	case ok:
		d.last.Store(&lastBackup{dir: dir, brief: brief(newest)})
	default:
		d.last.Store(&lastBackup{dir: dir})
	}
}

// lastBackupNow is the newest backup of the folder of the settings, if it is known. It
// asks for the folder to be looked at if it is another one, or if it could not be looked
// at a while ago: a disk may have been mounted since.
func (d *daemon) lastBackupNow(dir string) *api.BackupBrief {
	last := d.last.Load()
	if last == nil || last.dir != dir || !last.failed.IsZero() && time.Since(last.failed) > lookRetry {
		d.lookAtBackups()
	}
	if last == nil || last.dir != dir {
		return nil
	}
	return last.brief
}
