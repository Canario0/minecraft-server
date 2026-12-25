// SPDX-License-Identifier: GPL-3.0-only

// Package daemon is the service behind "mcsctl serve": it owns the Minecraft
// server and does what the clients of package api ask for.
package daemon

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/fetch"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/handoff"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/loader"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/paths"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

const (
	// grace is how long shutdown gives, once Minecraft has stopped, first to the
	// log and then to the operation in progress and the clients; and before it stops,
	// to some changes of players.
	grace = 5 * time.Second
	// drain is how long the followers of the log have, after that, to get the end.
	drain = 2 * time.Second
	// margin is what we ask systemd for on top of everything we may wait.
	margin = 10 * time.Second
	// leastToSave is how long Minecraft has to save, at least, when there will be nobody
	// to take care of it. At the end of that there is a SIGKILL, so it has nothing to do
	// with how long a person waits.
	leastToSave = 5 * time.Minute
)

// loaders is what setup and the updates need from a loader.Client.
type loaders interface {
	Names() []string
	Get(name string) (loader.Loader, error)
	Install(ctx context.Context, dir string, l loader.Loader, r loader.Release, progress func(string)) (instance.Manifest, error)
	LoaderUpdate(ctx context.Context, l loader.Loader, m instance.Manifest) (loader.Release, bool, error)
	ResolveChange(ctx context.Context, l loader.Loader, m instance.Manifest, game string, ch loader.Channel, down bool) (loader.Release, error)
}

// options are what Run chooses and the tests change.
type options struct {
	uid          int
	loaders      loaders
	modrinth     modrinth
	stderr       *os.File // for the log and for what the JVM says
	now          func() time.Time
	poll         time.Duration // between looks at the server while waiting for it
	quiet        time.Duration // a silence this long ends the reply to a command
	maxReply     time.Duration
	restartDelay time.Duration // see supervisor.Options
	account      account
	scanEvery    time.Duration    // between searches for the files of others
	recheck      time.Duration    // between looks at whether those that were found still are
	binary       string           // the program to hand over to, an absolute path
	signals      *handoff.Signals // may be nil
	notice       time.Duration    // how long a handoff waits before the status says it
	leastToSave  time.Duration    // when the service ends
	recount      time.Duration    // between looks at whether somebody is still playing, during a warning
	killSeen     time.Duration    // how long a force waits to see how Java ended
	testHooks
	// restartable is whether systemd starts the service again if it ends with an error,
	// as when its folder is gone.
	restartable bool
	folderEvery time.Duration     // between looks at the folder of the server; never if zero
	readOnly    func(string) bool // whether a folder is read-only
	saveWait    time.Duration     // 60 s if zero
	// backupsEvery is between looks at the folder of backups; never if zero.
	backupsEvery time.Duration
	freeSpace    func(dir string) (free, total uint64, err error) // backup.FreeSpace if nil
	tick         time.Duration                                    // between looks of the schedule; never if zero
	// backupWarnings are when the players hear that an automatic backup stops the server.
	backupWarnings []time.Duration
}

// testHooks are the options that only tests set; the zero value is the real behaviour.
type testHooks struct {
	setProperty  func(dir string, base instance.Revision, changes map[string]string) error // applies a setting again before a launch; instance.SetProperties
	writeState   func(path string, data []byte, mode os.FileMode) error                    // writes the state file; fsutil.WriteAtomic
	rename       func(from, to string) error                                               // puts the files of a restore and of a settings change in place; os.Rename
	exited       func(bool)                                                                // see supervisor.Options
	killing      func()                                                                    // a force has found Minecraft, and waits to see it end
	proc         string                                                                    // replaces /proc
	findJava     func(major int) (string, error)                                           // supervisor.FindJava
	freeMemory   func() (uint64, bool)                                                     // memory that can still be used; that of the machine
	rosterWait   time.Duration                                                             // replaces that of roster_apply.go
	playersLimit time.Duration                                                             // replaces that of find
	waiting      func()                                                                    // somebody begins to wait for the players
	drain        time.Duration                                                             // replaces drain
	cleaning     func()                                                                    // the leftovers of backups are looked for
	backupWrap   func(io.Writer) io.Writer                                                 // wraps the writer of a backup
	backupCopied func(rel string)                                                          // called after each file a backup copies
	extractWrap  func(io.Writer) io.Writer                                                 // each file a restore extracts
	syncTree     func(*os.File) error                                                      // makes what a restore extracted or a change downloaded durable; fsutil.SyncTree
	cut          func(step string) bool                                                    // true at a step of a restore, a deletion or a change of maintenance ends it there, as if the service had died
	startTimeout time.Duration                                                             // replaces the supervisor's
	looked       func()                                                                    // after each look of the schedule
	idleWait     time.Duration                                                             // replaces idleWait
	launching    func()                                                                    // before each launch of Java
}

// Run is the service. It returns when the process is told to exit, after stopping
// Minecraft, or with an error if it cannot work. With SIGHUP another program takes its
// place in the same process and, through Run, goes on from there.
func Run(p paths.Paths, version string) error {
	signals := handoff.Watch() // before anything else
	in, files, err := handoff.Inherited()
	logger := newLog(os.Stderr)
	loaders := loader.NewClient(version)
	loaders.Logf = logger.Printf
	o := options{
		uid: os.Getuid(), loaders: loaders, modrinth: modrinthClient(version, logger), stderr: os.Stderr, now: time.Now,
		poll: 100 * time.Millisecond, quiet: 300 * time.Millisecond, maxReply: 3 * time.Second,
		account:   serviceAccount(os.Getuid(), os.Getpid(), os.Getenv("SYSTEMD_EXEC_PID"), lookupUID),
		scanEvery: time.Hour, recheck: 10 * time.Second,
		binary: binaryPath(), signals: signals, notice: time.Minute, leastToSave: leastToSave, recount: time.Second,
		killSeen:    10 * time.Second,
		restartable: os.Getenv("NOTIFY_SOCKET") != "", folderEvery: 5 * time.Second, readOnly: readOnlyFolder,
		saveWait: saveWait, backupsEvery: 30 * time.Second,
		tick: time.Minute, backupWarnings: []time.Duration{5 * time.Minute, time.Minute, 10 * time.Second},
	}
	if n, err := strconv.ParseUint(fixedFreeMemory, 10, 64); err == nil {
		o.freeMemory = func() (uint64, bool) { return n, true }
	}
	if in != nil {
		return takeOver(signals.Context(), p, version, o, in, files, err)
	}
	return run(signals.Context(), p, version, o)
}

// modrinthClient asks the Modrinth of MCSCTL_MODRINTH, if it is set and can be used,
// or else the real one.
func modrinthClient(version string, logger *log.Logger) *mods.Client {
	c := mods.NewClient(version)
	if other := os.Getenv("MCSCTL_MODRINTH"); other != "" {
		if err := fetch.CheckURL(other); err != nil {
			logger.Printf("MCSCTL_MODRINTH is not used: %s", logs.Sanitize(english(err)))
		} else {
			c.API = other
			logger.Printf("Modrinth is asked at %s", logs.Sanitize(other))
		}
	}
	return c
}

func run(ctx context.Context, p paths.Paths, version string, o options) error {
	d, err := open(p, version, o, nil)
	if err != nil {
		return err
	}
	return d.serve(ctx)
}

type daemon struct {
	// namesSaid is why each file of names gave none, the last time that the log said
	// it, so that it says it once, and again only if it changes.
	namesSaid sync.Map
	o         options
	p         paths.Paths
	version   string
	log       *log.Logger

	lock     *os.File // held until the end
	listener *net.UnixListener
	http     *http.Server
	paused   atomic.Bool   // nobody is accepted
	accepted chan struct{} // closed when accept ends

	state     *state.Store
	recovered bool // the saved state was damaged
	settings  settings
	sup       *supervisor.Supervisor
	ops       *operations
	tasks     sync.WaitGroup // they end when ops closes
	heap      atomic.Uint64  // of the last Java that was launched
	sent      sentLines
	players   players
	gameAddr  atomic.Value // a string: where the last Java that was launched listens
	foreign   atomic.Int64 // files of others in the server folder
	// console is held by our own list while it is waited for, and shared by the
	// commands that have an answer to collect.
	console sync.RWMutex
	stopped chan struct{} // closed when a shutdown has stopped Minecraft

	handing     atomic.Bool                    // a handoff is about to happen, so no command begins
	backingUp   atomic.Bool                    // a backup has or wants the console, so a person's command is refused
	reloadWaits atomic.Bool                    // one has been waiting for long
	restoreErr  atomic.Pointer[error]          // why the last finishRestore failed
	overdue     atomic.Pointer[time.Time]      // since when Minecraft is stopping, if somebody waited for it in vain
	notReplaced atomic.Pointer[[]i18n.Message] // why the last handoff failed, or nil

	rosterMu sync.Mutex // held while a list of players is edited: a save of the settings does it too
	adminMu  sync.Mutex // held while the pending administrator is being added

	learning learning // the commands of the game

	versions versionLists // for the setup
	creating atomic.Bool  // a setup that found a new folder is in progress

	folder    *folderWatch  // the one of the service, which systemd gives it
	server    *folderWatch  // of the server, inside it
	restart   chan struct{} // the folder is gone and nothing runs: the service ends
	folderMu  sync.Mutex    // one look at the folders at a time, and none before there is a supervisor
	lastCheck atomic.Pointer[folderCheck]
	ranBefore atomic.Bool // Minecraft has run since its end was last seen

	storeMu   sync.Mutex             // changes to the backups; not held while one is made
	restoreMu sync.Mutex             // what a restore leaves, and its removal once Minecraft runs
	changeMu  sync.Mutex             // the end of a confirmed change
	changing  atomic.Pointer[string] // the ID of the change that an operation makes now
	seenMu    sync.Mutex
	seen      atomic.Pointer[backupsSeen]
	lookAgain chan struct{}
	// keptBackups is what lookForKept found last; keptMu is for one look at a time.
	keptMu      sync.Mutex
	keptBackups atomic.Pointer[map[string]bool]
	cleaned     chan struct{} // closed once no leftover of a backup can be taken for one being written
	// backupWait is when an automatic backup may be tried again, when the state could not be saved.
	backupWait atomic.Pointer[time.Time]
	// logsCleaned is when the old logs were last removed, when the state could not be saved.
	logsCleaned atomic.Pointer[time.Time]
	// lowEstimate is the backup whose ratio was too low for the next one: until there is a
	// newer one, the whole size counts.
	lowEstimate atomic.Pointer[string]

	uploadMu sync.Mutex   // the zone of the jars sent, and unknownUploads
	sending  atomic.Int32 // the jars being sent now
	// unknownUploads are the jars sent, by SHA-512, that Modrinth said it does not know.
	unknownUploads map[string]bool

	addonsRead mods.Folder // the jars of mods or plugins, as the list of them shows them
	// said is what the new jars that applies downloaded say, by SHA-512, for the next plans.
	said atomic.Pointer[map[string]mods.Meta]
	// owed is a change to mods that is stuck and could not even be noted so.
	owed atomic.Pointer[state.Change]

	checkMu   sync.Mutex    // one look for updates at a time
	lookAfter atomic.Bool   // a look after a change was asked for while a check of a mod ran
	forgotten atomic.Uint64 // how many times what was found has been forgotten

	lastBlamed atomic.Pointer[blamedStart]
}

func statePath(p paths.Paths) string { return filepath.Join(p.StateDir, "state.json") }

// syncedLater is err, unless the new state is in place and only its sync failed: the record is
// then kept, and the log says so. Only for records whose loss in a crash costs no data.
func (d *daemon) syncedLater(err error, what string) error {
	if errors.Is(err, fsutil.ErrNotDurable) {
		d.log.Printf("%s is saved, but %v", what, err)
		return nil
	}
	return err
}

// cannotUse says that path gave an error, without repeating the path.
func cannotUse(path string, err error) error {
	return api.Fail(http.StatusInternalServerError, "daemon.cannot_use", path, i18n.Reason(err))
}

// open prepares everything. From then on the clients can connect, and serve
// answers them. in is nil unless another service was replaced by this one, and then
// there should be little that can fail. Its files are still of the caller if this fails.
func open(p paths.Paths, version string, o options, in *inherited) (*daemon, error) {
	if o.uid == 0 {
		return nil, api.Fail(http.StatusForbidden, "daemon.root")
	}
	d := &daemon{o: o, p: p, version: version, log: newLog(o.stderr), ops: newOperations(), stopped: make(chan struct{}), restart: make(chan struct{}, 1),
		lookAgain: make(chan struct{}, 1), cleaned: make(chan struct{})}
	d.ops.busy = d.busy
	if in != nil {
		return d.openInherited(in)
	}
	return d.openFresh()
}

// start is what differs between a service that begins and one that goes on from another.
type start struct {
	seen       *folderID // of the service folder, if it was seen before
	prepare    func()    // before the settings are read; may be nil
	beforeSup  func()    // the folders are watched, the supervisor is not there yet; may be nil
	supervisor func(supervisor.Options) (*supervisor.Supervisor, error)
	listener   func() (*net.UnixListener, error)
	begin      func() // the API is ready; Minecraft is launched, or taken on
	backups    func() // watches the backups
}

func (d *daemon) openFresh() (*daemon, error) {
	if err := os.MkdirAll(d.p.StateDir, 0o750); err != nil {
		return nil, cannotUse(d.p.StateDir, err)
	}
	var err error
	if d.lock, err = lock(filepath.Join(d.p.StateDir, "lock")); err != nil {
		return nil, err
	}
	if err := d.assemble(start{
		prepare:    d.undoHalfSaves, // before the settings are read
		supervisor: func(o supervisor.Options) (*supervisor.Supervisor, error) { return supervisor.New(o), nil },
		listener:   func() (*net.UnixListener, error) { return listen(d.p.Socket) },
		begin: func() {
			d.finishRestore() // before anything launches Java
			d.forgetUndoneByHand()
			d.finishDelete()
			d.finishSetup() // before anything looks at the server
			d.finishChange()
			d.resumeMaintenance()
			d.autoStart()
		},
		backups: func() { d.watchBackups(true) },
	}); err != nil {
		d.lock.Close()
		return nil, err
	}
	return d, nil
}

func (d *daemon) openInherited(in *inherited) (*daemon, error) {
	d.lock = in.files[fileLock] // it has never been free
	if err := d.assemble(start{
		seen: in.Folder,
		beforeSup: func() {
			if in.payload.ChildPID != 0 {
				d.runChanged(supervisor.Snapshot{PID: in.payload.ChildPID}) // it has run, so its end is looked at
			}
		},
		supervisor: func(o supervisor.Options) (*supervisor.Supervisor, error) {
			return supervisor.Adopt(o, in.parts(d.o.now()))
		},
		listener: in.listener,
		backups:  func() { d.watchBackups(false) },
		begin: func() {
			d.heap.Store(in.Heap)
			d.gameAddr.Store(in.GameAddr)
			d.recovered = d.recovered || in.Recovered
			if in.OwesList {
				d.expectLateList()
			}
			d.log.Printf("mcsctl %s goes on from %s; minecraft: %s", d.version, in.Version, describe(d.sup.Snapshot()))
			d.sup.Resume()
			d.finishRemoval() // whatever Minecraft does
			if d.sup.Snapshot().Phase == supervisor.Running {
				d.learnCommands()                   // the one before stopped its generator, if it had one
				d.background(opRestore, d.restored) // the one before may have been replaced while it removed them
				d.background("change", d.settleChange)
			}
		},
	}); err != nil {
		return nil, err
	}
	return d, nil
}

// assemble is the part of both ways to begin. If it fails, it undoes what it started.
func (d *daemon) assemble(s start) (err error) {
	defer func() {
		if err != nil {
			d.ops.close()
			d.tasks.Wait()
		}
	}()
	p, o := d.p, d.o
	write := o.writeState
	if write == nil {
		write = fsutil.WriteAtomic
	}
	if d.state, d.recovered, err = state.OpenWith(statePath(p), write); err != nil {
		return cannotUse(statePath(p), err)
	}
	if d.recovered {
		d.log.Print(i18n.New("en").M(d.recoveredMessage()))
	}
	d.forgetReports()
	if s.prepare != nil {
		s.prepare()
	}
	d.openSettings(p)
	options := supervisor.Options{
		Dir: p.ServerDir, Command: d.javaCommand, State: d.state, Now: o.now,
		StopTimeout:  func() time.Duration { return d.settings.current().Server.StopTimeout },
		RestartDelay: o.restartDelay, JVMErrors: o.stderr, OnChange: d.logChange, Log: d.log, Exited: o.exited,
		StartTimeout: d.startTimeout, WorldFrom: d.worldFrom,
	}
	// The folders are watched before there is a supervisor, whose changes go to
	// runChanged: Java can end as soon as it is taken over. A look at the folders that
	// such an end asks for waits for the supervisor.
	d.folder = watchFolder(p.StateDir, s.seen, o.readOnly)
	d.server = watchFolder(p.ServerDir, nil, nil)
	if s.beforeSup != nil {
		s.beforeSup()
	}
	d.folderMu.Lock()
	d.sup, err = s.supervisor(options)
	d.folderMu.Unlock()
	if err == nil {
		d.listener, err = s.listener()
	}
	if err != nil {
		return err
	}
	d.checkFolders()
	d.ops.settled = func() bool { return d.sup.Snapshot().Phase != supervisor.Starting }
	d.http = api.NewServer(d, d.log)
	s.begin()
	d.watchAdmin()
	d.watchOwners()
	s.backups()
	if o.tick > 0 {
		d.background("schedule", func() { d.schedule(d.ops.base, []task{d.backupTask(), d.checkTask(), d.applyTask(), d.logsTask()}) })
	}
	return nil
}

// javaCommand runs before every launch, also after a crash, so it is what
// guarantees that Minecraft never makes up its own server.properties.
func (d *daemon) javaCommand() (string, []string, error) {
	if d.o.launching != nil {
		d.o.launching()
	}
	if err := d.checkFolders().gone; err != nil {
		return "", nil, err
	}
	if err := d.unfinishedRestore(); err != nil { // half one world, half another
		return "", nil, err
	}
	if err := d.unfinishedChange(); err != nil {
		return "", nil, err
	}
	m, err := instance.ReadManifest(d.p.ServerDir)
	if err != nil {
		return "", nil, err
	}
	// What a setup chose and could not write yet is what is written then.
	var c state.Setup
	if pending := d.pendingFor(); pending != nil {
		c = *pending
	}
	if err := ensureProperties(d.p.ServerDir, c.Open, c.Hardcore); err != nil {
		return "", nil, err
	}
	memory := d.memory()
	d.heap.Store(memoryBytes(memory))
	d.gameAddr.Store(gameAddress(d.p.ServerDir))
	d.launchWith(memory)
	return supervisor.JavaCommand(d.p.ServerDir, m.JavaMajor, memory, instance.LaunchJar(m))
}

// ensureProperties creates server.properties, with or without a whitelist, and
// hardcore or not, if it is missing.
func ensureProperties(dir string, open, hardcore bool) error {
	path := filepath.Join(dir, "server.properties")
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return instance.ApplyBaseline(dir, open, hardcore)
	}
	if err != nil {
		return cannotUse(path, err)
	}
	return nil
}

// autoStart starts the server if there is one and nobody stopped it.
func (d *daemon) autoStart() {
	if _, err := instance.ReadManifest(d.p.ServerDir); err != nil {
		if !errors.Is(err, os.ErrNotExist) { // nothing to start is not a problem
			d.log.Printf("cannot start Minecraft: %s", english(err))
		}
		return
	}
	if !d.sup.AutoStart() {
		return
	}
	op, err := d.ops.begin(opStart, asker{})
	if err != nil {
		return
	}
	d.background("start", func() {
		defer d.ops.end(op)
		d.ops.starting(op)
		d.outcome(op, d.sup.Start(op.ctx))
	})
}

// background runs f in a goroutine whose panics do not end the process, because
// Minecraft would go with it.
func (d *daemon) background(name string, f func()) {
	d.tasks.Go(func() {
		defer d.logPanic(name)
		f()
	})
}

// logPanic must be deferred.
func (d *daemon) logPanic(name string) {
	if v := recover(); v != nil {
		api.LogPanic(d.log, name, v)
	}
}

// english is err for the log, with its details if it has some.
func english(err error) string {
	text := api.Text(i18n.New("en"), err)
	if d, ok := errors.AsType[detailer](err); ok && d.Detail() != "" {
		text += " (" + d.Detail() + ")"
	}
	return text
}

// detailer is an error with details in English that only the log gets, such as what
// the system said, which the person is told in their words.
type detailer interface {
	error
	Detail() string
}

// detailed is an error for the person, and details in English that only the log gets.
type detailed struct {
	err    error
	detail string
}

func (e *detailed) Error() string  { return e.err.Error() + " (" + e.detail + ")" }
func (e *detailed) Unwrap() error  { return e.err }
func (e *detailed) Detail() string { return e.detail }

// serve answers the clients until ctx ends and then shuts everything down. If it is
// asked for a handoff, and that works, it does not return.
func (d *daemon) serve(ctx context.Context) error {
	d.startAPI()
	// systemd needs it once. After a handoff it changes nothing, unless the process
	// before had no time to say it.
	d.notify("READY=1")
	var requests <-chan os.Signal
	if d.o.signals != nil {
		requests = d.o.signals.Requests()
	}
	var look <-chan time.Time
	if d.o.folderEvery > 0 {
		t := time.NewTicker(d.o.folderEvery)
		defer t.Stop()
		look = t.C
	}
	for {
		select {
		case <-ctx.Done():
			d.shutdown()
			return nil
		case <-requests:
			d.reload(ctx)
		case <-look:
			d.checkFolders()
		case <-d.restart:
			d.shutdown()
			return d.folderRestart()
		}
	}
}

func (d *daemon) startAPI() {
	srv, done := d.http, make(chan struct{})
	d.accepted = done
	d.background("API", func() {
		defer close(done)
		d.accept(srv)
	})
}

// pauseAPI ends the requests in progress. Those that come later wait in the socket, for
// resumeAPI or for another process.
func (d *daemon) pauseAPI() {
	d.paused.Store(true)
	d.listener.SetDeadline(time.Unix(1, 0))
	<-d.accepted // so from here on the server knows about every connection
	ctx, cancel := context.WithTimeout(context.Background(), leaveLimit)
	defer cancel()
	api.Drain(ctx, d.http)
}

func (d *daemon) resumeAPI() {
	d.listener.SetDeadline(time.Time{})
	d.paused.Store(false)
	d.http = api.NewServer(d, d.log) // the other one cannot be used again
	d.startAPI()
}

// accept serves the API until the service shuts down or it is paused. If that ends
// before, it tries again: it is not a reason to stop Minecraft.
func (d *daemon) accept(srv *http.Server) {
	for {
		err := errors.New("panic")
		func() {
			defer d.logPanic("API")
			err = srv.Serve(keepOpen{d.listener, &d.paused})
		}()
		if d.ops.base.Err() != nil || d.paused.Load() {
			return
		}
		d.log.Printf("the API stopped and will be started again: %v", err)
		select {
		case <-d.ops.base.Done():
			return
		case <-time.After(10 * d.o.poll):
		}
	}
}

// keepOpen is a listener that survives the end of http.Server.Serve.
type keepOpen struct {
	net.Listener
	paused *atomic.Bool
}

func (keepOpen) Close() error { return nil }

func (l keepOpen) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil && l.paused.Load() {
		return nil, errors.New("paused") // the server would try again after a timeout
	}
	return c, err
}

func (d *daemon) notify(state string) {
	if err := notify(state); err != nil {
		d.log.Printf("cannot notify systemd: %v", err)
	}
}

func (d *daemon) shutdown() {
	timeout := max(d.o.leastToSave, d.settings.current().Server.StopTimeout)
	// The world may need longer to be saved than what the unit allows.
	extend := uint64(timeout/time.Microsecond) + uint64((3*grace+cmp.Or(d.o.drain, drain)+margin)/time.Microsecond)
	d.notify("STOPPING=1\nEXTEND_TIMEOUT_USEC=" + strconv.FormatUint(extend, 10))
	d.log.Print("shutting down")
	opDone := d.ops.close() // before the listener, so that accept knows why it ends
	d.listener.Close()
	if d.ops.current() == opPlayers { // it may have to take a level back before Minecraft stops
		select {
		case <-opDone:
		case <-time.After(grace):
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	switch err := d.sup.Shutdown(ctx); {
	case err != nil && ctx.Err() != nil:
		d.log.Print("Minecraft is still saving or does not respond; leaving it")
	case err != nil:
		d.log.Print(english(err))
	}
	d.drainFollowers()
	logged, cancelLogged := context.WithTimeout(context.Background(), grace)
	defer cancelLogged()
	d.sup.WaitForHook(logged) // the last changes must get to the log

	ctx, cancel = context.WithTimeout(context.Background(), grace)
	defer cancel()
	tasks := make(chan struct{})
	go func() {
		<-opDone // it can still add tasks
		d.tasks.Wait()
		close(tasks)
	}()
	select {
	case <-tasks:
	case <-ctx.Done():
		d.log.Print("an operation did not end in time")
	}
	if d.http.Shutdown(ctx) != nil {
		d.http.Close()
	}
	os.Remove(d.p.Socket)
	d.lock.Close()
}
