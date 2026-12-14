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
	"runtime/debug"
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

// grace is how long the clients have to read their answers, and the operation in
// progress to clean up, once Minecraft has stopped.
const grace = 5 * time.Second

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
}

// Run is the service. It returns when ctx ends, after stopping Minecraft, or
// with an error if it cannot work.
func Run(ctx context.Context, p paths.Paths, version string) error {
	client := fabric.NewClient()
	client.Version = version
	return run(ctx, p, version, options{
		uid: os.Getuid(), fabric: client, stderr: os.Stderr, now: time.Now,
		poll: 100 * time.Millisecond, quiet: 300 * time.Millisecond, maxReply: 3 * time.Second,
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

	restarting atomic.Bool // a restart is in progress, or was when shutdown began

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
	d := &daemon{o: o, p: p, version: version, log: log.New(o.stderr, "", 0), ops: newOperations()}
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
	if _, err := d.manifest(); err != nil || !d.sup.AutoStart() {
		return
	}
	op, err := d.ops.begin(opStart)
	if err != nil {
		return
	}
	d.background("start", func() {
		defer d.ops.end(op)
		if err := d.sup.Start(op.ctx); err != nil {
			d.log.Printf("cannot start Minecraft: %s", english(err))
		}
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
		d.log.Printf("panic in %s: %v\n%s", name, v, debug.Stack())
	}
}

func english(err error) string { return api.Text(i18n.New("en"), err) }

// serve answers the clients until ctx ends and then shuts everything down.
func (d *daemon) serve(ctx context.Context) error {
	served := make(chan error, 1)
	go func() {
		err := errors.New("the API stopped")
		defer func() { served <- err }()
		defer d.logPanic("API")
		err = d.http.Serve(d.listener)
	}()
	d.notify("READY=1")
	var err error
	select {
	case <-ctx.Done():
	case err = <-served:
		d.log.Printf("the API failed: %v", err)
	}
	d.notify("STOPPING=1")
	d.shutdown()
	return err
}

func (d *daemon) notify(state string) {
	if err := notify(state); err != nil {
		d.log.Printf("cannot notify systemd: %v", err)
	}
}

func (d *daemon) shutdown() {
	d.log.Print("shutting down")
	d.listener.Close()
	opDone := d.ops.close()

	ctx, cancel := context.WithTimeout(context.Background(), d.settings.current().Server.StopTimeout)
	defer cancel()
	switch err := d.sup.Shutdown(ctx); {
	case err != nil && ctx.Err() != nil:
		d.log.Print("Minecraft is still saving or does not respond; leaving it")
	case err != nil:
		d.log.Print(english(err))
	}
	logged, cancelLogged := context.WithTimeout(context.Background(), grace)
	defer cancelLogged()
	d.sup.WaitForHook(logged) // the last changes must get to the log
	if d.restarting.Load() {
		// The first half of the restart looks like a stop on purpose, and the next
		// service would not start the server.
		if err := d.state.Update(func(s *state.State) { s.StoppedOnPurpose = false }); err != nil {
			d.log.Printf("cannot save that the server must start: %v", err)
		}
	}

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
