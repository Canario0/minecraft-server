// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/handoff"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/paths"
	"github.com/Canario0/minecraft-server/internal/supervisor"
	"github.com/Canario0/minecraft-server/internal/trylock"
)

const (
	// handoverFormat is what handover means. Adding a field does not change it if it can
	// be missing or ignored; anything else does, and readHandover must go on reading
	// the formats of the versions that can be updated from.
	handoverFormat = 1

	// quietLimit is how long to wait for the commands in progress to get their answer.
	quietLimit = 10 * time.Second
	// leaveLimit is how long the clients have to leave. Meanwhile nobody is answered.
	leaveLimit  = time.Second
	maxAttempts = 5
)

// The files that go with a handover. The last two only if Minecraft runs.
const (
	fileLock     = "lock"
	fileListener = "listener"
	fileStdin    = "stdin"
	fileStdout   = "stdout"
)

// handover is what a service tells the one that takes its place, as the Data of a
// handoff.Payload. The other can be of a newer or an older version of mcsctl.
type handover struct {
	Format  int    `json:"format"`
	Version string `json:"version"` // of mcsctl

	Phase    supervisor.Phase `json:"phase"`
	Since    time.Time        `json:"since"`
	Started  time.Time        `json:"started,omitzero"`
	Reason   i18n.Message     `json:"reason,omitzero"`
	Cut      bool             `json:"cut,omitempty"` // see supervisor.Parts for these
	Crashed  bool             `json:"crashed,omitempty"`
	Report   string           `json:"report,omitempty"`
	GaveUp   bool             `json:"gave_up,omitempty"`
	TermedAt time.Time        `json:"termed_at,omitzero"`
	// Login is always there, also when it is zero: without it, the other one is of a
	// version that did not say it.
	Login *time.Time `json:"login"`

	Heap      uint64 `json:"heap"` // see daemon for these
	GameAddr  string `json:"game_addr"`
	OwesList  bool   `json:"owes_list,omitempty"`
	Recovered bool   `json:"recovered,omitempty"`
	// The folder of the service that it began with, which may be gone.
	Folder *folderID `json:"folder,omitempty"`
}

// payload describes this service. parts can have only its Snapshot and PID, to ask
// another version what it thinks.
func (d *daemon) payload(parts supervisor.Parts) (handoff.Payload, error) {
	s := parts.Snapshot
	addr, _ := d.gameAddr.Load().(string)
	data, err := json.Marshal(handover{
		Format: handoverFormat, Version: d.version,
		Phase: s.Phase, Since: s.Since, Started: s.Started, Reason: s.Reason, Cut: parts.Cut, Crashed: parts.Crashed, Report: parts.Report,
		GaveUp: parts.GaveUp, TermedAt: parts.TermedAt, Login: &parts.Login,
		Heap: d.heap.Load(), GameAddr: addr, OwesList: d.owesList(runOf(s)), Recovered: d.recovered,
		Folder: d.folder.id(),
	})
	return handoff.Payload{ChildPID: parts.PID, Pending: parts.Pending, Data: data}, err
}

// readHandover returns what another service said, if this version can go on from it. If
// not, the error says why, with the version of the other one if it is known, and has the
// details for the log.
func readHandover[F any](p *handoff.Payload, files map[string]F) (handover, error) {
	var h handover
	bad := func(key, format string, args ...any) (handover, error) {
		why := i18n.Message{Key: key}
		if h.Version != "" {
			why = i18n.Message{Key: key + "_of", Args: []string{h.Version}}
		}
		e := &api.Error{Code: http.StatusConflict, Msgs: []i18n.Message{why}}
		return h, &detailed{err: e, detail: fmt.Sprintf(format, args...)}
	}
	if err := json.Unmarshal(p.Data, &h); err != nil {
		h.Version = "" // it may be anything
		return bad("daemon.handover_unreadable", "%v", err)
	}
	if h.Format != handoverFormat {
		return bad("daemon.handover_format", "format %d", h.Format)
	}
	needed := []string{fileLock, fileListener}
	switch h.Phase {
	case supervisor.Running:
		needed = append(needed, fileStdin, fileStdout)
	case supervisor.Stopped, supervisor.Failed:
	default:
		return bad("daemon.handover_incomplete", "phase %q", h.Phase)
	}
	if (p.ChildPID > 0) != (h.Phase == supervisor.Running) {
		return bad("daemon.handover_incomplete", "phase %q with PID %d", h.Phase, p.ChildPID)
	}
	for _, name := range needed {
		if _, ok := files[name]; !ok {
			return bad("daemon.handover_incomplete", "no %s", name)
		}
	}
	return h, nil
}

// binaryPath returns where the program to hand over to will be: the path of this one
// as it was called, because the package may have replaced the file already.
func binaryPath() string {
	if name := os.Args[0]; filepath.IsAbs(name) {
		if _, err := os.Stat(name); err == nil {
			return filepath.Clean(name)
		}
	}
	path, err := os.Executable()
	if err != nil {
		return "" // handoff refuses it
	}
	return path
}

// reload replaces this process with the installed mcsctl, while Minecraft goes on. It
// only returns if that was not possible, and then everything is as before, with a
// warning in the status, or if ctx ended.
func (d *daemon) reload(ctx context.Context) {
	d.log.Print("changing to the installed mcsctl")
	err := d.tryToHandOver(ctx)
	if ctx.Err() != nil {
		d.log.Print("the change was cancelled: mcsctl has been told to exit")
		return
	}
	msgs := append([]i18n.Message{{Key: "daemon.not_replaced", Args: []string{d.version}}}, api.Messages(err)...)
	d.notReplaced.Store(&msgs) // before the log, so that whoever reads it there finds it in the status
	d.log.Printf("mcsctl %s goes on: %s", d.version, english(err))
}

var errBinaryChanged error = api.Fail(http.StatusConflict, "daemon.binary_changes")

func (d *daemon) tryToHandOver(ctx context.Context) error {
	begin := time.Now()
	for attempt := 1; ; attempt++ {
		op, err := d.steady(ctx, begin)
		if err != nil {
			return err
		}
		err = d.handOver(ctx)
		d.ops.end(op)
		again := errors.Is(err, supervisor.ErrUnsteady) || errors.Is(err, errBinaryChanged) && attempt < maxAttempts
		if !again {
			return err
		}
		select { // not one check after another while Java's end is not yet known
		case <-ctx.Done():
			return err
		case <-time.After(d.o.poll):
		}
	}
}

// steady waits until there is no operation in progress and Minecraft is neither
// starting nor stopping, and takes the slot of the operations. If that takes long since
// begin, the status says it.
func (d *daemon) steady(ctx context.Context, begin time.Time) (*operation, error) {
	defer d.reloadWaits.Store(false)
	ready := func() bool {
		switch snap := d.sup.Snapshot(); snap.Phase {
		case supervisor.Running:
			return !snap.Closing // it can close without anybody asking
		case supervisor.Stopped, supervisor.Failed:
			return true
		}
		return false
	}
	for first := true; ; first = false {
		if ready() { // before taking it, not to be in the way of others for nothing
			if op, err := d.ops.begin(opReload, asker{}); err == nil {
				if ready() {
					return op, nil
				}
				d.ops.end(op)
			}
		}
		if first {
			d.log.Print("waiting for what is in progress")
		}
		if time.Since(begin) >= d.o.notice {
			d.reloadWaits.Store(true)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(d.o.poll):
		}
	}
}

// handOver does one attempt. Each step is undone if a later one fails.
func (d *daemon) handOver(ctx context.Context) error {
	checked, err := os.Stat(d.o.binary)
	if err != nil {
		return notUsable(d.o.binary, err)
	}
	snap := d.sup.Snapshot()
	offer, err := d.payload(supervisor.Parts{PID: snap.PID, Snapshot: snap})
	if err != nil {
		return cannotPrepare(err)
	}
	offer.Files = map[string]uintptr{fileLock: 0, fileListener: 0}
	if snap.PID != 0 {
		offer.Files[fileStdin], offer.Files[fileStdout] = 0, 0
	}
	if err := handoff.Check(ctx, d.o.binary, offer); err != nil {
		return notUsable(d.o.binary, err)
	}

	d.handing.Store(true)
	defer d.handing.Store(false)
	// The Java of the report generator would go on in the new process, with nobody to
	// wait for it.
	d.stopLearning()
	defer d.learnAgain()
	resume, err := d.quiet(ctx)
	if err != nil {
		return err
	}
	defer resume()
	if now := d.sup.Snapshot(); now.Phase != snap.Phase || now.PID != snap.PID {
		return supervisor.ErrUnsteady // before bothering the clients
	}
	d.pauseAPI()
	defer d.resumeAPI()
	parts, err := d.sup.Detach(ctx)
	if errors.Is(err, supervisor.ErrNotReading) {
		return errStuckConsole
	}
	if err != nil {
		return err
	}
	defer d.sup.Resume()
	if err := d.waitForLog(ctx); err != nil {
		return err
	}
	defer d.state.Hold()()

	payload, err := d.payload(parts)
	if err != nil {
		return cannotPrepare(err)
	}
	listener, err := d.listener.File()
	if err != nil {
		return cannotPrepare(err)
	}
	defer listener.Close()
	files := map[string]*os.File{fileLock: d.lock, fileListener: listener}
	if parts.PID != 0 {
		files[fileStdin], files[fileStdout] = parts.Stdin, parts.Stdout
	}
	// If it is not there any more, exec will say it.
	if now, err := os.Stat(d.o.binary); err == nil && !sameBinary(checked, now) {
		return errBinaryChanged
	}
	if err := handoff.Exec(d.o.binary, []string{"serve"}, files, payload, d.o.signals); ctx.Err() == nil {
		return notUsable(d.o.binary, err)
	}
	return ctx.Err()
}

// notUsable says why the program at binary cannot take over, in words that can be
// translated, and then what it said itself, if anything.
func notUsable(binary string, err error) error {
	var exit *exec.ExitError
	var check *handoff.CheckError
	var e *api.Error
	var details []string // for the log
	switch {
	case errors.Is(err, handoff.ErrNoAnswer):
		e = api.Fail(http.StatusInternalServerError, "daemon.reload_no_answer", handoff.CheckTimeout.String())
	case errors.Is(err, handoff.ErrRefused):
		e = api.Fail(http.StatusInternalServerError, "daemon.reload_refused")
	case errors.Is(err, handoff.ErrTooBig): // the sizes go to the log
		e = api.Fail(http.StatusInternalServerError, "daemon.reload_too_big")
		details = append(details, err.Error())
	case errors.As(err, &exit):
		e = api.Fail(http.StatusInternalServerError, "daemon.reload_exit", strconv.Itoa(exit.ExitCode()))
	case errors.Is(err, fs.ErrNotExist):
		e = api.Fail(http.StatusInternalServerError, "daemon.reload_missing", binary)
	case errors.Is(err, fs.ErrPermission):
		e = api.Fail(http.StatusInternalServerError, "daemon.reload_not_allowed", binary)
	case errors.Is(err, syscall.ENOEXEC):
		e = api.Fail(http.StatusInternalServerError, "daemon.reload_other_machine", binary)
	default: // what the system said goes to the log
		e = api.Fail(http.StatusInternalServerError, "daemon.reload_failed", i18n.Known(err))
		details = append(details, err.Error())
	}
	if !errors.As(err, &check) {
		if len(details) > 0 {
			return &detailed{err: e, detail: strings.Join(details, "; ")}
		}
		return e
	}
	// The details of a check go to the log, and the rest to the person.
	var said []string
	for line := range strings.Lines(check.Output) {
		if detail, ok := strings.CutPrefix(line, detailsMark); ok {
			details = append(details, strings.TrimSpace(detail))
		} else {
			said = append(said, line)
		}
	}
	if text := strings.TrimSpace(strings.Join(said, "")); text != "" {
		e.Msgs = append(e.Msgs, i18n.Message{Key: "daemon.reload_said", Args: []string{text}})
	}
	if len(details) > 0 {
		return &detailed{err: e, detail: strings.Join(details, "; ")}
	}
	return e
}

// cannotPrepare tells the person why in their words, and the log what the system said.
func cannotPrepare(err error) error {
	e := api.Fail(http.StatusInternalServerError, "daemon.reload_prepare", i18n.Known(err))
	return &detailed{err: e, detail: err.Error()}
}

func sameBinary(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

var errStuckConsole error = api.Fail(http.StatusConflict, "daemon.reload_console")

// quiet waits for the commands that have been sent to get their answer. Those that come
// later are refused, as handing is set.
func (d *daemon) quiet(ctx context.Context) (resume func(), err error) {
	ctx, cancel := context.WithTimeout(ctx, quietLimit)
	defer cancel()
	// In the order in which applyAdmin takes them.
	if trylock.Wait(ctx, d.adminMu.TryLock, nil) != nil {
		return nil, errStuckConsole
	}
	if trylock.Wait(ctx, d.console.TryLock, nil) != nil {
		d.adminMu.Unlock()
		return nil, errStuckConsole
	}
	return func() { d.console.Unlock(); d.adminMu.Unlock() }, nil
}

// waitForLog waits until the last changes of Minecraft are in the log.
func (d *daemon) waitForLog(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, grace)
	defer cancel()
	if d.sup.WaitForHook(ctx) != nil {
		return api.Fail(http.StatusInternalServerError, "daemon.reload_log")
	}
	return nil
}

// takeOver goes on with the service of another process that was replaced by this one. in
// is what it left, and inErr what was wrong with that.
//
// There is no way back, so if it cannot do it, it makes Minecraft save and exit. The
// error then makes systemd start everything again.
func takeOver(ctx context.Context, p paths.Paths, version string, o options, in *handoff.Payload, files map[string]*os.File, inErr error) error {
	l := newLog(o.stderr)
	got := &inherited{payload: in, files: files}
	var d *daemon
	err := func() (err error) {
		defer func() {
			if v := recover(); v != nil {
				api.LogPanic(l, "taking over", v)
				err = fmt.Errorf("panic: %v", v)
			}
		}()
		if inErr != nil {
			return inErr
		}
		if got.handover, err = readHandover(in, files); err != nil {
			return err
		}
		d, err = open(p, version, o, got)
		return err
	}()
	if err != nil {
		l.Printf("cannot take over, so Minecraft will stop: %s", english(err))
		got.closeListener() // or the clients would wait for an answer
		abandon(l, in.ChildPID, files[fileStdout], timeToSave(p))
		dismiss(l, in.Guard)
		for _, f := range files { // the lock too, now that Minecraft has ended
			f.Close()
		}
		return err
	}
	dismiss(l, in.Guard)
	return d.serve(ctx)
}

// dismiss ends the guard of a change, if there is one, and leaves in the log that it has
// ended: it lives too short a time to be seen otherwise. Not as ", PID", which says
// what Minecraft is in the log.
func dismiss(l *log.Logger, g *handoff.Guard) {
	if g == nil {
		return
	}
	if err := g.Dismiss(); err != nil {
		l.Printf("cannot collect the guard of the change (PID %d): %v", g.PID(), err)
		return
	}
	l.Printf("the guard of the change has ended (PID %d)", g.PID())
}

// abandon makes Minecraft save and exit, and waits for it.
func abandon(l *log.Logger, pid int, stdout *os.File, limit time.Duration) {
	if pid <= 0 {
		return
	}
	if err := notify("STOPPING=1\nEXTEND_TIMEOUT_USEC=" + strconv.FormatInt((limit+margin).Microseconds(), 10)); err != nil {
		l.Printf("cannot notify systemd: %v", err)
	}
	// It has not been collected, so the PID is still its own.
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		l.Printf("cannot stop Minecraft, PID %d: %v", pid, err)
		return
	}
	if stdout != nil {
		go io.Copy(io.Discard, stdout) // it cannot end if it cannot write
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for {
			if _, err := syscall.Wait4(pid, nil, 0, nil); err != syscall.EINTR {
				return
			}
		}
	}()
	select {
	case <-ended:
		l.Printf("Minecraft has stopped")
	case <-time.After(limit):
		l.Printf("Minecraft is still saving or does not respond; leaving it")
	}
}

// timeToSave is how long to wait for Minecraft when there are no settings in use yet.
func timeToSave(p paths.Paths) time.Duration {
	return savingTime(func() (config.Config, config.Revision, error) { return config.Load(p.Config) })
}

// savingTime is timeToSave with the settings that load reads. Reading them may be
// what made the takeover fail, even with a panic, and this runs outside its recover:
// Minecraft has to save all the same.
func savingTime(load func() (config.Config, config.Revision, error)) (d time.Duration) {
	defer func() {
		if recover() != nil {
			d = leastToSave
		}
	}()
	c, _, err := load()
	if err != nil {
		return leastToSave
	}
	return max(leastToSave, c.Server.StopTimeout)
}

// inherited is what a service got from the one before.
type inherited struct {
	handover
	payload *handoff.Payload
	files   map[string]*os.File
	socket  *net.UnixListener // from listener
}

// parts is what the supervisor goes on from. now is when: if the other one did not say
// when a player last logged in, it may have been a moment ago, and a stop warns them as
// if it had been now. That costs at most a warning when nobody plays.
func (in *inherited) parts(now time.Time) supervisor.Parts {
	login := now
	if in.Login != nil {
		login = *in.Login
	}
	return supervisor.Parts{
		PID: in.payload.ChildPID, Stdin: in.files[fileStdin], Stdout: in.files[fileStdout], Pending: in.payload.Pending,
		Cut: in.Cut, Crashed: in.Crashed, Report: in.Report, GaveUp: in.GaveUp, TermedAt: in.TermedAt, Login: login,
		Snapshot: supervisor.Snapshot{Phase: in.Phase, Since: in.Since, Started: in.Started, Reason: in.Reason, PID: in.payload.ChildPID},
	}
}

func (in *inherited) listener() (*net.UnixListener, error) {
	f := in.files[fileListener]
	l, err := net.FileListener(f)
	if err != nil {
		return nil, err
	}
	f.Close() // l has its own copy
	ul, ok := l.(*net.UnixListener)
	if !ok {
		l.Close()
		return nil, errors.New("the listener is not of a Unix socket")
	}
	in.socket = ul
	return ul, nil
}

// closeListener makes the system refuse the clients, also those that were waiting.
func (in *inherited) closeListener() {
	if f := in.files[fileListener]; f != nil {
		f.Close() // again, maybe
	}
	if in.socket != nil {
		in.socket.Close()
	}
}

// expectLateList goes on ignoring the answer to a list that the service before sent.
func (d *daemon) expectLateList() {
	of := runOf(d.sup.Snapshot())
	if of == (javaRun{}) {
		return
	}
	d.setLate(of)
	lines, leave := d.sup.Subscribe()
	go func() {
		defer leave()
		d.discardLate(of, lines, nil)
	}()
}
