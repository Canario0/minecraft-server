// Package daemon is the service behind "mcsctl serve": it owns the Minecraft
// server and does what the clients of package api ask for.
package daemon

import (
	"context"
	"errors"
	"io/fs"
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
	"github.com/Canario0/minecraft-server/internal/fabric"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/paths"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

const (
	// grace is how long shutdown gives, once Minecraft has stopped, first to the
	// log and then to the operation in progress and the clients.
	grace = 5 * time.Second
	// drain is how long the followers of the log have, after that, to get the end.
	drain = 2 * time.Second
	// margin is what we ask systemd for on top of everything we may wait.
	margin = 10 * time.Second
)

// downloader is what setup needs from a fabric.Client.
type downloader interface {
	Latest(ctx context.Context) (string, error)
	Resolve(ctx context.Context, game string) (fabric.Release, error)
	Install(ctx context.Context, dir string, r fabric.Release, progress func(string)) (instance.Manifest, error)
}

// options are what Run chooses and the tests change.
type options struct {
	uid          int
	fabric       downloader
	stderr       *os.File // for the log and for what the JVM says
	now          func() time.Time
	poll         time.Duration // between looks at the server while waiting for it
	quiet        time.Duration // a silence this long ends the reply to a command
	maxReply     time.Duration
	restartDelay time.Duration // see supervisor.Options
	account      account
	scanEvery    time.Duration // between searches for the files of others
	recheck      time.Duration // between looks at whether those that were found still are
	players      playerTimes
}

// Run is the service. It returns when ctx ends, after stopping Minecraft, or
// with an error if it cannot work.
func Run(ctx context.Context, p paths.Paths, version string) error {
	client := fabric.NewClient()
	client.Version = version
	return run(ctx, p, version, options{
		uid: os.Getuid(), fabric: client, stderr: os.Stderr, now: time.Now,
		poll: 100 * time.Millisecond, quiet: 300 * time.Millisecond, maxReply: 3 * time.Second,
		account:   serviceAccount(os.Getuid(), os.Getpid(), os.Getenv("SYSTEMD_EXEC_PID"), lookupUID),
		scanEvery: time.Hour, recheck: 10 * time.Second, players: usualPlayerTimes(),
	})
}

func run(ctx context.Context, p paths.Paths, version string, o options) error {
	d, err := open(p, version, o)
	if err != nil {
		return err
	}
	return d.serve(ctx)
}

type daemon struct {
	o       options
	p       paths.Paths
	version string
	log     *log.Logger

	lock     *os.File // held until the end
	listener *net.UnixListener
	http     *http.Server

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
	// console is held by our own list until it is answered, and shared by the
	// commands that have an answer to collect.
	console sync.RWMutex
	stopped chan struct{} // closed when a shutdown has stopped Minecraft

	adminMu sync.Mutex // held while the pending administrator is being added
}

func statePath(p paths.Paths) string { return filepath.Join(p.StateDir, "state.json") }

// cannotUse says that path gave an error, without repeating the path.
func cannotUse(path string, err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	return api.Fail(http.StatusInternalServerError, "daemon.cannot_use", path, err.Error())
}

// open prepares everything. From then on the clients can connect, and serve
// answers them.
func open(p paths.Paths, version string, o options) (_ *daemon, err error) {
	if o.uid == 0 {
		return nil, api.Fail(http.StatusForbidden, "daemon.root")
	}
	d := &daemon{o: o, p: p, version: version, log: newLog(o.stderr), ops: newOperations(), stopped: make(chan struct{})}
	if err := os.MkdirAll(p.StateDir, 0o750); err != nil {
		return nil, cannotUse(p.StateDir, err)
	}
	if d.lock, err = lock(filepath.Join(p.StateDir, "lock")); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			d.ops.close()
			d.tasks.Wait()
			d.lock.Close()
		}
	}()
	if d.state, d.recovered, err = state.Open(statePath(p)); err != nil {
		return nil, cannotUse(statePath(p), err)
	}
	if d.recovered {
		d.log.Print(i18n.New("en").M(d.recoveredMessage()))
	}
	if err := d.openSettings(p); err != nil {
		return nil, err
	}
	d.sup = supervisor.New(supervisor.Options{
		Dir: p.ServerDir, Command: d.javaCommand, State: d.state, Now: o.now,
		StopTimeout:  func() time.Duration { return d.settings.current().Server.StopTimeout },
		RestartDelay: o.restartDelay, JVMErrors: o.stderr, OnChange: d.logChange,
	})
	if d.listener, err = listen(p.Socket); err != nil {
		return nil, err
	}
	d.http = api.NewServer(d, d.log)
	d.autoStart()
	d.watchAdmin()
	d.watchPlayers()
	d.watchOwners()
	return d, nil
}

// javaCommand runs before every launch, also after a crash, so it is what
// guarantees that Minecraft never makes up its own server.properties.
func (d *daemon) javaCommand() (string, []string, error) {
	m, err := instance.ReadManifest(d.p.ServerDir)
	if err != nil {
		return "", nil, err
	}
	if err := ensureProperties(d.p.ServerDir); err != nil {
		return "", nil, err
	}
	memory := d.memory()
	d.heap.Store(memoryBytes(memory))
	d.gameAddr.Store(gameAddress(d.p.ServerDir))
	return supervisor.JavaCommand(d.p.ServerDir, m.JavaMajor, memory)
}

func ensureProperties(dir string) error {
	path := filepath.Join(dir, "server.properties")
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return instance.ApplyBaseline(dir)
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
	op, err := d.ops.begin(opStart)
	if err != nil {
		return
	}
	d.background("start", func() {
		defer d.ops.end(op)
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

func english(err error) string { return api.Text(i18n.New("en"), err) }

// serve answers the clients until ctx ends and then shuts everything down.
func (d *daemon) serve(ctx context.Context) error {
	d.background("API", d.accept)
	d.notify("READY=1")
	<-ctx.Done()
	d.shutdown()
	return nil
}

// accept serves the API until the service shuts down. If that ends before, it
// tries again: it is not a reason to stop Minecraft.
func (d *daemon) accept() {
	for {
		err := errors.New("panic")
		func() {
			defer d.logPanic("API")
			err = d.http.Serve(keepOpen{d.listener})
		}()
		if d.ops.base.Err() != nil {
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
type keepOpen struct{ net.Listener }

func (keepOpen) Close() error { return nil }

func (d *daemon) notify(state string) {
	if err := notify(state); err != nil {
		d.log.Printf("cannot notify systemd: %v", err)
	}
}

func (d *daemon) shutdown() {
	timeout := d.settings.current().Server.StopTimeout
	// The world may need longer to be saved than what the unit allows.
	extend := uint64(timeout/time.Microsecond) + uint64((2*grace+drain+margin)/time.Microsecond)
	d.notify("STOPPING=1\nEXTEND_TIMEOUT_USEC=" + strconv.FormatUint(extend, 10))
	d.log.Print("shutting down")
	opDone := d.ops.close() // before the listener, so that accept knows why it ends
	d.listener.Close()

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
