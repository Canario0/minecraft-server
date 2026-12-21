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
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mcout"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

const (
	saveWait = 60 * time.Second
	// markName tells an own folder from the empty mount point of a disk that is not mounted.
	markName = ".mcsctl-backups"
	maxMods  = 500
)

// backupsSeen is what the last look at a folder of backups found; Status only reads it,
// so that a stalled disk never holds it.
type backupsSeen struct {
	dir     string
	problem error
	last    *api.BackupBrief
}

func brief(info backup.Info) *api.BackupBrief {
	return &api.BackupBrief{ID: info.ID, At: info.Created, Kind: info.Kind, Size: info.Size}
}

// backupsDir maps the default folder into the state folder: the same path in production.
func (d *daemon) backupsDir() (dir string, own bool) {
	dir = filepath.Clean(d.settings.current().Backups.Dir)
	if dir == filepath.Clean(config.Default().Backups.Dir) {
		return filepath.Join(d.p.StateDir, "backups"), false
	}
	return dir, true
}

// backupFolder is the folder of backups, or why none can be written there (D6). An own
// folder is never created: it may be the mount point of a disk that is not mounted.
func (d *daemon) backupFolder(create bool) (string, error) {
	dir, own := d.backupsDir()
	_, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist) && !own:
		if !create {
			return dir, nil
		}
		if err := os.Mkdir(dir, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
			return dir, cannotUse(dir, err)
		}
		if err := os.Chmod(dir, 0o750); err != nil { // whatever the umask
			return dir, cannotUse(dir, err)
		}
	case errors.Is(err, fs.ErrNotExist):
		return dir, api.Fail(http.StatusConflict, "backup.dir_missing", dir, dir, dir)
	case err != nil:
		return dir, cannotUse(dir, err)
	}
	if err := d.trustedFolder(dir); err != nil {
		return dir, err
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
	if !own {
		return dir, nil
	}
	switch err := unix.Access(dir, unix.W_OK); {
	case errors.Is(err, unix.EROFS):
		return dir, api.Fail(http.StatusConflict, "backup.dir_read_only", dir, dir)
	case err != nil:
		return dir, api.Fail(http.StatusConflict, "backup.dir_not_writable", dir, dir)
	}
	return dir, nil
}

// trustedFolder refuses a folder of backups that is not the service's alone, or that
// others could replace: what is restored from it runs as the service. The folder is the
// service's; its parent is the service's or root's, and writable by others only if sticky.
func (d *daemon) trustedFolder(dir string) error {
	uid := d.o.account.uid
	trusted := func(path string, parent bool) (bool, error) {
		fi, err := os.Lstat(path)
		if err != nil {
			return false, cannotUse(path, err)
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		owned := ok && (int(st.Uid) == uid || parent && st.Uid == 0)
		return owned && (fi.Mode().Perm()&0o022 == 0 || parent && fi.Mode()&fs.ModeSticky != 0), nil
	}
	fi, err := os.Lstat(dir)
	switch {
	case err != nil:
		return cannotUse(dir, err)
	case !fi.IsDir():
		return api.Fail(http.StatusConflict, "backup.dir_not_folder", dir)
	}
	ok, err := trusted(dir, false)
	if err == nil && ok {
		ok, err = trusted(filepath.Dir(dir), true)
	}
	switch {
	case err != nil:
		return err
	case !ok:
		return api.Fail(http.StatusConflict, "backup.dir_unsafe", dir, dir, filepath.Dir(dir))
	}
	return nil
}

// backups returns the store, or why backups cannot be made now (D6).
func (d *daemon) backups() (backup.Store, error) {
	dir, err := d.backupFolder(false)
	d.noteFolder(dir, err)
	return d.store(dir), err
}

func (d *daemon) store(dir string) backup.Store { return backup.Store{Dir: dir} }

// noteFolder keeps what a look at dir found, with the last backup if it is still of dir.
func (d *daemon) noteFolder(dir string, problem error) {
	d.seenMu.Lock()
	defer d.seenMu.Unlock()
	next := &backupsSeen{dir: dir, problem: problem}
	if old := d.seen.Load(); old != nil && old.dir == dir {
		next.last = old.last
	}
	d.seen.Store(next)
}

func (d *daemon) noteLast(dir string, last *api.BackupBrief) {
	d.seenMu.Lock()
	defer d.seenMu.Unlock()
	d.seen.Store(&backupsSeen{dir: dir, last: last})
}

func (d *daemon) mark(dir string) error {
	if _, own := d.backupsDir(); !own {
		return nil
	}
	path := filepath.Join(dir, markName)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		if err := fsutil.WriteAtomic(path, []byte("mcsctl backups\n"), 0o640); err != nil {
			return backupFailed(dir, err)
		}
	} else if err != nil {
		return cannotUse(path, err)
	}
	if slices.Contains(d.state.Get().BackupsMarked, dir) {
		return nil
	}
	err := d.syncedLater(d.state.Update(func(s *state.State) {
		s.BackupsMarked = append(slices.DeleteFunc(s.BackupsMarked, func(m string) bool { return m == dir }), dir)
		if n := len(s.BackupsMarked); n > state.MaxMarked {
			s.BackupsMarked = s.BackupsMarked[n-state.MaxMarked:]
		}
	}), "the mark of the backups folder")
	if err != nil {
		return cannotUse(statePath(d.p), err)
	}
	return nil
}

func backupFailed(dir string, err error) error {
	return &detailed{err: api.Fail(http.StatusInternalServerError, "backup.cannot_write", i18n.Known(err)), detail: dir + ": " + err.Error()}
}

// freeSpace is that of the disk of dir, which the first backup may still have to make.
func (d *daemon) freeSpace(dir string) (free, total uint64, err error) {
	look := backup.FreeSpace
	if d.o.freeSpace != nil {
		look = d.o.freeSpace
	}
	free, total, err = look(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return look(filepath.Dir(dir))
	}
	return free, total, err
}

type lowSpace struct {
	key                  string
	dir                  string
	need, have, reserved uint64
}

func (e *lowSpace) Error() string { return english(e) }
func (e *lowSpace) Message() i18n.Message {
	size := func(n uint64) string { return i18n.Size(int64(min(n, 1<<62))) }
	return i18n.Message{Key: e.key, Args: []string{e.dir, size(e.need), size(e.have), size(e.reserved)}}
}

// room fails with key if size bytes and the margin do not fit in dir and leave its disk's
// reserve free. If store is on that disk, it offers its old backups, never protect, that
// would make room. The guard looks at the reserve again while writing.
func (d *daemon) room(key, dir string, size int64, store *backup.Store, protect ...string) (*roomGuard, error) {
	return d.roomDownTo(backup.Reserve, key, dir, size, store, protect...)
}

// roomDownTo is room that leaves only floor free. Its messages still count the reserve,
// which whoever tries by hand needs.
func (d *daemon) roomDownTo(floor func(total uint64) uint64, key, dir string, size int64, store *backup.Store, protect ...string) (*roomGuard, error) {
	free, total, err := d.freeSpace(dir)
	if err != nil {
		return nil, cannotUse(dir, err)
	}
	reserve := backup.Reserve(total)
	fits := uint64(max(size, 0)) + backup.Margin
	kept := int64(0)
	if sameDisk(dir, d.p.ServerDir) {
		kept = d.keptSize()
	}
	if need := fits + reserve; free < fits+floor(total) {
		low := &lowSpace{key: key, dir: dir, need: need, have: free, reserved: reserve}
		e := &api.Error{Code: http.StatusConflict, Msgs: []i18n.Message{low.Message()}}
		if kept > 0 {
			e.Msgs = append(e.Msgs, i18n.Message{Key: "mods.kept_space", Args: []string{i18n.Size(kept)}})
		}
		if undo := d.undoSize(); undo > 0 && sameDisk(dir, d.p.ServerDir) {
			e.Msgs = append(e.Msgs, i18n.Message{Key: "mods.undo_space", Args: []string{i18n.Size(undo)}})
		}
		if store != nil { // only read: FreeBackups checks the offer again under storeMu
			ids, freed := store.Freeable(need-free, append(protect, d.changeBackup()...)...)
			if len(ids) > 0 && freed >= need-free {
				e.Free = &api.FreeOffer{IDs: ids, Bytes: freed, Names: names(*store, ids)}
			}
		}
		return nil, e
	}
	return &roomGuard{space: d.freeSpace, key: key, dir: dir, reserve: reserve, floor: floor(total), size: size, most: size}, nil
}

// names are those that ids have, by ID.
func names(store backup.Store, ids []string) map[string]string {
	all := map[string]string{}
	for _, id := range ids {
		if info, err := store.Get(id); err == nil && info.Name != "" {
			all[id] = info.Name
		}
	}
	return all
}

// plainLow is err, or the lowSpace in it: that is no failure to write.
func plainLow(err error) error {
	if low, ok := errors.AsType[*lowSpace](err); ok {
		return low
	}
	return err
}

// roomGuard stops what is written through its writers before less than floor is free.
type roomGuard struct {
	space     func(dir string) (free, total uint64, err error)
	key, dir  string
	reserve   uint64 // for the message
	floor     uint64
	size      int64 // counted on, maybe an estimate
	most      int64 // what it may need at most, said if size was too low
	written   int64
	unchecked int64 // written since the last check
}

// guardEvery is how much is written between two looks at the free space.
const guardEvery = 4 << 20

// outgrown reports whether more was written than counted on.
func (g *roomGuard) outgrown() bool { return g.written > g.size }

// check fails unless guardEvery more bytes leave floor free. What was written counts
// as free in the message: it is removed. A nil guard has nothing to look after.
func (g *roomGuard) check() error {
	if g == nil {
		return nil
	}
	free, _, err := g.space(g.dir)
	if err != nil {
		return cannotUse(g.dir, err)
	}
	if free >= g.floor+guardEvery {
		return nil
	}
	size := g.size
	if g.outgrown() {
		size = max(g.most, g.written)
	}
	return &lowSpace{key: g.key, dir: g.dir, need: uint64(size) + backup.Margin + g.reserve, have: free + uint64(g.written), reserved: g.reserve}
}

func (g *roomGuard) wrap(w io.Writer) io.Writer { return guarded{w, g} }

type guarded struct {
	w io.Writer
	g *roomGuard
}

func (w guarded) Write(p []byte) (int, error) {
	if w.g.unchecked += int64(len(p)); w.g.unchecked > guardEvery {
		if err := w.g.check(); err != nil {
			return 0, err
		}
		w.g.unchecked = int64(len(p))
	}
	n, err := w.w.Write(p)
	w.g.written += int64(n)
	return n, err
}

func (d *daemon) steadyForBackup() (running bool, err error) {
	switch snap := d.sup.Snapshot(); {
	case snap.Phase == supervisor.Running && !snap.Closing:
		return true, nil
	case snap.Phase == supervisor.Stopped, snap.Phase == supervisor.Failed:
		return false, nil
	}
	return false, api.Fail(http.StatusConflict, "backup.not_steady")
}

// backupPlan is a backup that fits, ready to be copied.
type backupPlan struct {
	store backup.Store
	src   backup.Source
	info  backup.Info
	guard *roomGuard

	content int64  // what it copies, and what extracting it writes
	archive int64  // the estimate of its file
	from    string // the backup that the estimate comes from
}

// planBackup checks that a backup can be made now; the room it offers to free never has protect.
func (d *daemon) planBackup(ctx context.Context, protect ...string) (backupPlan, error) {
	m, err := d.manifest()
	if err != nil {
		return backupPlan{}, err
	}
	store, err := d.backups()
	if err != nil {
		return backupPlan{}, err
	}
	world, err := instance.Property(d.p.ServerDir, "level-name")
	if err != nil || world == "" {
		world = "world"
	}
	_, err = os.Lstat(filepath.Join(d.p.ServerDir, world, "level.dat"))
	p := backupPlan{store: store, src: backup.Source{Dir: d.p.ServerDir, World: world}, info: backup.Info{
		Loader: m.Loader, GameVersion: m.GameVersion, LoaderVersion: m.LoaderVersion, World: world,
		NoWorld: errors.Is(err, fs.ErrNotExist), Mods: jars(d.p.ServerDir), Version: d.version,
		ByChange: turnedOff(d.state.Get().Updates.ByChange, d.active()),
	}}
	if p.content, err = backup.Measure(ctx, p.src); err != nil {
		return backupPlan{}, err
	}
	p.archive, p.from = store.ArchiveSize(p.content)
	if low := d.lowEstimate.Load(); low != nil && *low == p.from {
		p.archive = p.content
	}
	if p.guard, err = d.room("backup.no_space", store.Dir, p.archive, &store, protect...); err == nil {
		p.guard.most = p.content
	}
	return p, err
}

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

// backupNow is planBackup for an operation that makes the backup.
func (d *daemon) backupNow(ctx context.Context) (p backupPlan, err error) {
	d.roomFirst(func() error { p, err = d.planBackup(ctx); return err })
	return p, err
}

// roomFirst calls check, for an operation that is agreed and about to write, and again if it
// failed only for want of the room that the downloads for the pending changes take: they go
// first, unless an apply uses them. The caller keeps what the last call found.
func (d *daemon) roomFirst(check func() error) {
	if !keptInTheWay(check()) || !d.newsMu.TryLock() {
		return
	}
	d.log.Print("the mods downloaded for the pending changes are removed to make room")
	d.dropNews()
	d.newsMu.Unlock()
	check()
}

// makeBackup is shared by restore, delete and the schedule. It neither warns the players
// nor prunes: its caller does.
func (d *daemon) makeBackup(op *operation, kind backup.Kind, user string, emit func(api.Progress)) (backup.Info, error) {
	p, err := d.backupNow(op.ctx)
	if err != nil {
		return backup.Info{}, err
	}
	return d.copyBackup(op, p, kind, user, emit)
}

func (d *daemon) copyBackup(op *operation, p backupPlan, kind backup.Kind, user string, emit func(api.Progress)) (backup.Info, error) {
	step := func(key string) { emit(api.Progress{Step: i18n.Message{Key: key}}) }
	running, err := d.steadyForBackup()
	if err != nil {
		return backup.Info{}, err
	}
	select {
	case <-d.cleaned:
	case <-op.ctx.Done():
		return backup.Info{}, op.ctx.Err()
	}
	if dir, err := d.backupFolder(true); err != nil { // the plan never makes it
		d.noteFolder(dir, err)
		return backup.Info{}, err
	}
	if err := d.mark(p.store.Dir); err != nil {
		return backup.Info{}, err
	}
	saveOn := func() {}
	if running {
		d.ops.progress(op, api.StepSaving, 0, 0)
		step("daemon.backup.saving")
		on, err := d.saveOff(op)
		saveOn = on
		defer on()
		if err != nil {
			return backup.Info{}, err
		}
	}
	d.ops.progress(op, api.StepCopying, 0, p.content)
	step("daemon.backup.copying")
	now := d.o.now()
	info := p.info
	info.ID, info.Created, info.Kind, info.User = backup.NewID(now), now.UTC(), kind, user
	made, err := p.store.Create(op.ctx, p.src, info, backup.CreateOptions{
		Progress: func(done, total int64) { d.ops.progress(op, api.StepCopying, done, total) },
		Copied:   d.o.backupCopied,
		Wrap: func(w io.Writer) io.Writer {
			if d.o.backupWrap != nil {
				w = d.o.backupWrap(w)
			}
			return p.guard.wrap(w)
		},
		Syncing: func() { d.ops.progress(op, api.StepSyncing, 0, 0) },
		Checked: d.checking(op),
		Checking: func() {
			saveOn() // as soon as the server folder is no longer read
			d.ops.progress(op, api.StepChecking, 0, 0)
			step("daemon.backup.checking")
		},
	})
	if err != nil {
		err = plainLow(err)
		if _, low := errors.AsType[*lowSpace](err); low && p.guard.outgrown() {
			d.lowEstimate.Store(&p.from)
		}
		return backup.Info{}, err
	}
	d.storeMu.Lock() // so that a look that began before does not overwrite it
	d.noteLast(p.store.Dir, brief(made))
	d.storeMu.Unlock()
	if n := len(made.Unsteady); n > 0 {
		d.log.Printf("backup %s: files that kept changing while copied: %q", made.ID, made.Unsteady)
		warn(emit, i18n.Message{Key: "backup.unsteady", Args: []string{strconv.Itoa(n)}})
	}
	return made, nil
}

// saveOff returns saveOn, which must always be called, also on error. The console is
// ours alone until save-on: no command can turn saving on, nor answer for the save.
func (d *daemon) saveOff(op *operation) (saveOn func(), err error) {
	wait := cmp.Or(d.o.saveWait, saveWait)
	if err := d.holdConsole(op.ctx, wait); err != nil {
		return func() {}, err
	}
	saveOn = sync.OnceFunc(func() {
		defer d.letConsole()
		if err := d.sup.Send("save-on"); err != nil {
			d.log.Printf("cannot tell Minecraft to save again: %s", english(err))
		}
	})
	if err := d.sup.Send("save-off"); err != nil {
		return saveOn, err
	}
	return saveOn, d.flush(op.ctx)
}

// flush has Minecraft write the world to disk, and waits until it says so.
func (d *daemon) flush(ctx context.Context) error {
	wait := cmp.Or(d.o.saveWait, saveWait)
	lines, leave := d.sup.Subscribe()
	defer leave()
	if err := d.sup.Send("save-all flush"); err != nil {
		return err
	}
	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	for {
		select {
		case line, ok := <-lines:
			if ok && saved(line) {
				return nil
			}
			if !ok {
				lines = nil
			}
		case <-timeout.C:
			seconds := int((wait + time.Second - 1) / time.Second)
			return api.Fail(http.StatusConflict, "backup.save_timeout", strconv.Itoa(seconds))
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// saved is Minecraft's or Paper's line, never a player writing the same words. Since
// Minecraft 26 the answer to a command comes as system chat.
func saved(line string) bool {
	l, ok := mcout.Parse(line)
	return ok && l.Server() && l.Text == "Saved the game"
}

// Backup goes on if the client leaves, as Setup does.
func (d *daemon) Backup(ctx context.Context, user string, r api.BackupRequest, on func(api.Progress)) error {
	kind := backup.Manual
	if r.Temp {
		kind = backup.Automatic
	}
	name, err := backup.CleanName(r.Name)
	if err != nil {
		return backupError(err)
	}
	if _, err := d.manifest(); err != nil {
		return err
	}
	// Before the slot: a starting server holds it with its own start.
	if _, err := d.steadyForBackup(); err != nil {
		return err
	}
	op, err := d.ops.begin(opBackup, asker{user: user, id: r.ID})
	if err != nil {
		return err
	}
	return d.stream(ctx, op, func(emit func(api.Progress)) (api.Progress, error) {
		info, err := d.backUp(op, kind, name, user, r.Now, emit)
		return api.Progress{Step: i18n.Message{Key: "daemon.backup.done", Args: []string{
			info.ID, info.Created.UTC().Format(time.RFC3339), i18n.Size(info.Size)}}}, err
	}, on)
}

// BackupPlan says whether a backup could be made now. It measures the server folder.
func (d *daemon) BackupPlan(ctx context.Context) (api.BackupPlan, error) {
	var plan api.BackupPlan
	if _, err := d.planBackup(ctx); err != nil {
		plan.Problems, plan.Free = blocking([]error{err})
	}
	return plan, nil
}

// stream runs f as op, which it ends, and passes on what f emits and, if it goes well, the
// last step it returns. f goes on if ctx ends, and never waits for the client.
func (d *daemon) stream(ctx context.Context, op *operation, f func(emit func(api.Progress)) (api.Progress, error), on func(api.Progress)) error {
	progress := make(chan api.Progress, 64)
	type ending struct {
		last api.Progress
		err  error
	}
	result := make(chan ending, 1)
	d.background(op.name, func() {
		end := ending{err: api.Fail(http.StatusInternalServerError, "api.internal")}
		defer func() {
			if v := recover(); v != nil {
				api.LogPanic(d.log, op.name, v)
			}
			end.err = d.outcome(op, end.err)
			d.ops.end(op)
			result <- end
		}()
		end.last, end.err = f(func(p api.Progress) {
			select {
			case progress <- p:
			default:
			}
		})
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
				on(end.last)
			}
			return end.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (d *daemon) backUp(op *operation, kind backup.Kind, name, user string, now bool, emit func(api.Progress)) (backup.Info, error) {
	// Checked before anybody is warned, and again if the warning took time or the downloads
	// for the pending changes are in the way: they go only once nobody can cancel it.
	p, err := d.planBackup(op.ctx)
	if err != nil && !keptInTheWay(err) {
		return backup.Info{}, err
	}
	if d.sup.Snapshot().Phase == supervisor.Running {
		if err := d.warnFor(op, d.settings.current().Backups.WarnPlayers, reminders, now, "game.backup"); err != nil {
			return backup.Info{}, err
		}
	} else if err := d.ops.commit(op); err != nil {
		return backup.Info{}, err
	}
	if err != nil || op.told && !now {
		p, err = d.backupNow(op.ctx)
	}
	var info backup.Info
	if err == nil {
		p.info.Name = name
		info, err = d.copyBackup(op, p, kind, user, emit)
	}
	switch {
	case err != nil && op.told:
		d.newMegaphone().tell("game.backup_failed")
	case op.told:
		d.newMegaphone().tell("game.backup_done")
	}
	if err != nil {
		return info, err
	}
	d.madeBackup(op, user, info.ID)
	return info, nil
}

func (d *daemon) madeBackup(op *operation, user, id string) {
	e, took := d.event(d.o.now(), user, opBackup, id), d.ops.took(op)
	if err := d.state.Update(func(s *state.State) { s.Record(e); timed(s, op, took) }); err != nil {
		d.log.Printf("cannot save the history: %v", err)
	}
	d.prune(id)
}

// changeBackup is the backup of an unfinished change, if any, which is never removed: it
// may be the only good one.
func (d *daemon) changeBackup() []string {
	if c := d.state.Get().Change; c != nil && c.Backup != "" {
		return []string{c.Backup}
	}
	return nil
}

// prune is not anybody's action, so it goes only to the log. It removes nothing for a
// backups.keep that is not the owner's.
func (d *daemon) prune(protect ...string) {
	if d.settings.get().Defaulted() {
		d.log.Print("no old backup is removed until the settings can be read")
		return
	}
	dir, err := d.backupFolder(false)
	if err != nil {
		return
	}
	protect = append(protect, d.changeBackup()...)
	c := d.settings.current().Backups
	d.storeMu.Lock()
	removed, err := d.store(dir).Prune(c.Keep, protect...)
	d.storeMu.Unlock()
	if len(removed) > 0 {
		d.log.Printf("old backups removed: %s", strings.Join(removed, ", "))
		d.lookForKept()
	}
	if err != nil {
		d.log.Printf("cannot remove old backups: %s", english(err))
	}
}

func backupError(err error) error {
	e, ok := errors.AsType[*backup.Error](err)
	if !ok {
		return err
	}
	switch e.Msg.Key {
	case "backup.not_found":
		return &api.Error{Code: http.StatusNotFound, Msgs: []i18n.Message{e.Msg}}
	case "backup.bad_id", "backup.bad_name", "backup.two_cursors":
		return &api.Error{Code: http.StatusBadRequest, Msgs: []i18n.Message{e.Msg}}
	case "backup.cannot_read", "backup.cannot_extract":
		return &api.Error{Code: http.StatusInternalServerError, Msgs: []i18n.Message{e.Msg}}
	}
	return err
}

func (d *daemon) Backups(q backup.Query) (api.BackupList, error) {
	dir, problem := d.backupFolder(false)
	d.noteFolder(dir, problem)
	page, err := d.store(dir).Page(q)
	if err != nil {
		return api.BackupList{}, backupError(err)
	}
	_, noServer := d.manifest()
	problem = errors.Join(noServer, problem)
	c := d.settings.current().Backups
	l := api.BackupList{Dir: dir, Page: page, Every: c.Every, Keep: c.Keep, Problem: api.Messages(problem)}
	if next, on := d.nextBackup(d.o.now()); on && noServer == nil {
		l.Next = next
	}
	// The first page offers to make room for the automatic backup that had none.
	if f := d.state.Get().AutomaticFailed; f != nil && len(f.Reason) > 0 && f.Reason[0].Key == "backup.no_space" && q.Before == "" && q.After == "" {
		l.Problem = append(l.Problem, f.Reason...)
		l.Free = d.noSpaceOffer(d.store(dir), f.Reason[0])
	}
	return l, nil
}

// changeStore runs f with the store of a usable folder, locked.
func (d *daemon) changeStore(f func(backup.Store) error) error {
	dir, err := d.backupFolder(false)
	d.noteFolder(dir, err)
	if err != nil {
		return err
	}
	d.storeMu.Lock()
	defer d.storeMu.Unlock()
	return f(d.store(dir))
}

// BackupInfo reads the ficha of a backup and nothing else.
func (d *daemon) BackupInfo(id string) (backup.Info, error) {
	dir, problem := d.backupFolder(false)
	d.noteFolder(dir, problem)
	info, err := d.store(dir).Get(id)
	return info, backupError(err)
}

func (d *daemon) KeepBackup(user, id string) (backup.Info, error) {
	var info backup.Info
	err := d.changeStore(func(s backup.Store) (err error) {
		info, err = s.Keep(id)
		return backupError(err)
	})
	if err != nil {
		return backup.Info{}, err
	}
	d.record(user, "backup_kept", id)
	return info, nil
}

func (d *daemon) RenameBackup(user, id, name string) (backup.Info, error) {
	var was, info backup.Info
	err := d.changeStore(func(s backup.Store) (err error) {
		if was, err = s.Get(id); err == nil {
			info, err = s.Rename(id, name)
		}
		return backupError(err)
	})
	if err != nil {
		return backup.Info{}, err
	}
	if info.Name != was.Name {
		d.record(user, "backup_renamed", id)
	}
	return info, nil
}

func (d *daemon) DeleteBackup(user, id string) error {
	err := d.changeStore(func(s backup.Store) error {
		if slices.Contains(d.changeBackup(), id) {
			return api.Fail(http.StatusConflict, "backup.of_change", id)
		}
		return backupError(s.Delete(id))
	})
	if err != nil {
		return err
	}
	d.record(user, "backup_deleted", id)
	d.lookForKept()
	if seen := d.seen.Load(); seen != nil && seen.last != nil && seen.last.ID == id {
		d.lookAtBackups()
	}
	return nil
}

// FreeBackups removes ids only if they are exactly what Freeable offers for their bytes.
func (d *daemon) FreeBackups(ctx context.Context, user string, ids []string, protect ...string) error {
	var removed []string
	err := d.changeStore(func(s backup.Store) error {
		var bytes uint64
		for i, id := range ids {
			info, err := s.Get(id)
			if e, ok := errors.AsType[*backup.Error](err); ok && e.Msg.Key == "backup.not_found" || slices.Contains(ids[:i], id) {
				return api.ErrFreeChanged
			}
			if err != nil {
				return backupError(err)
			}
			bytes += uint64(max(info.Size, 0))
		}
		offered, _ := s.Freeable(bytes, append(protect, d.changeBackup()...)...)
		if !slices.Equal(slices.Sorted(slices.Values(offered)), slices.Sorted(slices.Values(ids))) {
			return api.ErrFreeChanged
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.Delete(id); err != nil {
				return backupError(err)
			}
			removed = append(removed, id)
		}
		return nil
	})
	if len(removed) > 0 {
		d.recordAll(user, "backup_deleted", removed)
		d.lookForKept()
		d.forgetAutomaticFailure()
		d.lookAtBackups()
	}
	return err
}

// cleanBackups removes what an interrupted backup left. No backup is written until it
// is done (cleaned): it would take that one's files from under it.
func (d *daemon) cleanBackups() {
	if d.o.cleaning != nil {
		d.o.cleaning()
	}
	dir, err := d.backupFolder(false)
	if err != nil {
		return
	}
	err = d.store(dir).Clean(func(archive string) {
		d.log.Printf("an archive without a ficha is no backup, and stays as it is: %s", archive)
	})
	if err != nil {
		d.log.Printf("cannot remove what an interrupted backup left in %s: %s", dir, english(err))
	}
}

// watchBackups keeps backupsSeen up to date, after it cleans the leftovers of backups on a
// fresh start: after a handoff the process before cleaned them. The timer only looks at
// the folder; the newest backup is read again when something changed.
func (d *daemon) watchBackups(fresh bool) {
	d.background("backups", func() {
		if fresh {
			d.cleanBackups()
		}
		close(d.cleaned)
		d.readBackups(true)
		var tick <-chan time.Time
		if d.o.backupsEvery > 0 {
			t := time.NewTicker(d.o.backupsEvery)
			defer t.Stop()
			tick = t.C
		}
		for {
			changed := false
			select {
			case <-d.ops.base.Done():
				return
			case <-d.lookAgain:
				changed = true
			case <-tick:
			}
			d.readBackups(changed)
		}
	})
}

func (d *daemon) lookAtBackups() {
	select {
	case d.lookAgain <- struct{}{}:
	default: // already asked
	}
}

func (d *daemon) readBackups(changed bool) {
	d.lookForKept()
	dir, err := d.backupFolder(false)
	if err != nil {
		d.noteFolder(dir, err)
		return
	}
	if seen := d.seen.Load(); !changed && seen != nil && seen.dir == dir && seen.problem == nil {
		return
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		d.noteLast(dir, nil) // the first backup makes it
		return
	}
	store := d.store(dir)
	d.storeMu.Lock()
	defer d.storeMu.Unlock()
	newest, ok, err := store.Newest()
	switch {
	case err != nil:
		d.noteFolder(dir, err)
	case ok:
		d.noteLast(dir, brief(newest))
	default:
		d.noteLast(dir, nil)
	}
}

// backupsNow is the last look at the folder of the settings, never the disk itself.
func (d *daemon) backupsNow() (problem []i18n.Message, last *api.BackupBrief) {
	dir, _ := d.backupsDir()
	seen := d.seen.Load()
	if seen == nil || seen.dir != dir {
		d.lookAtBackups()
		return nil, nil
	}
	return api.Messages(seen.problem), seen.last
}
