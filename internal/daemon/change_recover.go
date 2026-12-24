// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"bufio"
	"cmp"
	"errors"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// maxDoneLog is how much of latest.log is read to find "Done (".
const maxDoneLog = 64 << 20

// errChangeCut is why a change that the service did not end is undone.
var errChangeCut = api.Fail(http.StatusConflict, "update.cut_short")

// finishChange finishes or undoes a change that the service did not end, after
// finishRestore and before anything launches Java. A change to mods whose start began is
// kept as it is. A rollback to begin runs as an operation, so that autoStart finds it busy;
// it starts Minecraft at its end, unless a stop is remembered.
func (d *daemon) finishChange() {
	c := d.state.Get().Change
	d.sweepChanges()
	if c == nil {
		return
	}
	switch c.Phase {
	case changePreparing:
		if err := d.dropChange(d.changeWork(c.ID)); err != nil {
			d.log.Printf("cannot forget the %s that ended before it changed the server: %s", c.Kind, english(err))
			return
		}
		d.log.Printf("a %s ended before it changed the server, which is as it was", c.Kind)
	case changeStarting:
		done := doneSince(d.p.ServerDir, c.Log)
		if !done && c.Kind != opMods {
			d.undoChange(*c)
			return
		}
		if err := d.confirmChange(c, nil); err != nil {
			d.log.Printf("cannot note that the %s started: %s", c.Kind, english(err))
			return
		}
		if !done {
			d.log.Print("changes to mods ended while Minecraft started with them; they are kept as they are")
			return
		}
		d.log.Printf("a %s ended once Minecraft had started; it is kept, and saved once Minecraft runs", c.Kind)
	case changeReplacing:
		d.undoChange(*c)
	case changeStuck:
		if c.Kind == opMods { // what was in the way may be gone
			d.undoChange(*c)
		}
	case changeRestoring:
		if r := d.state.Get().Restore; r == nil || r.Phase != phaseSwapping { // not begun, or undone by finishRestore
			d.undoChange(*c)
		}
	}
}

// sweepChanges removes the work of changes that ended, and the old jars sent.
func (d *daemon) sweepChanges() {
	d.sweepUploads("")
	st := d.state.Get()
	left, err := filepath.Glob(filepath.Join(d.restoreWork(), "change-*"))
	if err != nil {
		return
	}
	for _, dir := range left {
		if st.Change != nil && dir == d.changeWork(st.Change.ID) {
			continue
		}
		d.remove(dir)
	}
}

// undoChange undoes c in an operation of its own.
func (d *daemon) undoChange(c state.Change) {
	op, err := d.ops.begin(c.Kind, asker{user: c.User})
	if err == nil {
		if err = cmp.Or(d.ops.commit(op), d.ops.fix(op)); err != nil {
			d.ops.end(op)
		} else if !d.sup.AutoStart() { // a stop is remembered: a force during it, or an ordinary one later
			d.ops.stayStopped(op, errStaysStopped)
		}
	}
	if err != nil {
		d.log.Printf("cannot undo the %s that the service did not end: %s", c.Kind, english(err))
		return
	}
	if c.Kind == opMods {
		d.log.Print("changes to mods ended before Minecraft started with them; the jars of before are put back")
	} else {
		d.log.Printf("a %s ended before Minecraft started with it; its backup %s is put back", c.Kind, c.Backup)
	}
	d.background(c.Kind, func() {
		defer d.ops.end(op)
		_, err := d.rollback(op, c, errChangeCut, func(api.Progress) {})
		d.outcome(op, err)
	})
}

// doneSince reports whether latest.log is another file than the one of mark and says
// that Minecraft started. It reads at most maxDoneLog of it, and only a regular file: a mod
// could leave a named pipe there, which would hold the service.
func doneSince(server string, mark state.LogMark) bool {
	if logMark(server) == mark {
		return false
	}
	f, _, err := fsutil.OpenRegular(filepath.Join(server, "logs", "latest.log"), math.MaxInt64)
	if err != nil {
		return false
	}
	defer f.Close()
	r := bufio.NewReader(io.LimitReader(f, maxDoneLog))
	for {
		line, err := r.ReadSlice('\n')
		for errors.Is(err, bufio.ErrBufferFull) { // too long to be "Done ("
			line = nil
			_, err = r.ReadSlice('\n')
		}
		if supervisor.IsDone(strings.TrimRight(string(line), "\r\n")) {
			return true
		}
		if err != nil {
			return false
		}
	}
}
