// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

// failMods is the rest of rollback for c, a change to mods whose start failed for failed: its
// jars stay, and Minecraft stays stopped until the owner fixes them. blamed are what the end of
// the log blames, said in place of failed, tail that end; stopped is why Java could not be
// ended, if it could not. It is noted as down all the same: the status says so once Java is gone.
func (d *daemon) failMods(op *operation, c state.Change, failed i18n.Message, blamed []state.Blamed, tail []string, stopped error) (api.Progress, error) {
	if err := op.ctx.Err(); err != nil { // the service ends: the next one keeps the change as it is
		return api.Progress{}, err
	}
	if stopped == nil {
		stopped = d.sup.Stop(op.ctx) // not even the next service starts it
	}
	if stopped != nil {
		stopped = api.Fail(http.StatusConflict, "mods.start_not_stopped", i18n.Embed(api.Messages(stopped)...))
	}
	at := d.o.now()
	if len(blamed) > 0 {
		blamed = d.failedChange(blamed, "mods.blamed_failed", at)
		failed = i18n.Message{Key: "mods.blamed_failed", Args: []string{blamedText(blamed)}}
		if stopped != nil {
			failed.Key = "mods.blamed"
		}
	}
	msgs, reason := []i18n.Message{failed}, []i18n.Message{failed}
	if stopped != nil {
		d.log.Printf("cannot leave Minecraft stopped: %s", english(stopped))
		reason = append(reason, api.Messages(stopped)...)
	}
	if len(blamed) == 0 && len(tail) > 0 {
		reason = append(reason, i18n.Message{Key: "update.log_tail", Args: []string{strings.Join(tail, "\n")}})
	}
	if c.Backup != "" {
		msgs = append(msgs, backupMade(c.Backup))
	}
	e := state.Event{At: d.o.now(), User: c.User, Action: "mods_failed", Detail: i18n.Clip(namesOf(c.Applied), maxDetail)}
	err := d.forgetUpdates(func(s *state.State) { // found for the jars of before
		s.Change = nil
		s.Record(e)
		s.Updates.ByChange = slices.Clone(c.ByChange)
		s.ModsFailed = &state.ModsFailure{
			Failure: state.Failure{At: at.UTC(), Reason: reason, Blamed: blamed}, Down: true, Backup: c.Backup,
		}
	})
	if err != nil {
		d.log.Printf("cannot note that the changes to mods did not start: %v", err)
		msgs = append(msgs, api.First(cannotUse(statePath(d.p), err)))
	} else {
		d.logEvent(c.User, e.Action, e.Detail)
	}
	d.remove(d.changeWork(c.ID))
	if stopped != nil {
		msgs = append(msgs, api.Messages(stopped)...)
	} else if len(blamed) == 0 { // else the first says it
		msgs = append(msgs, i18n.Message{Key: "mods.stays_stopped"})
	}
	return api.Progress{}, &api.Error{Code: http.StatusConflict, Msgs: msgs}
}

// undoMods is the rest of rollback for c, a change to mods that failed as it moved the jars,
// once Java has ended; err is why it has not. Minecraft starts again only if it ran before, and
// once.
func (d *daemon) undoMods(op *operation, c state.Change, why i18n.Message, err error) (api.Progress, error) {
	if err == nil && !c.Ran {
		err = d.sup.Stop(op.ctx) // not even the next service starts it
	}
	var lost []string
	if err == nil {
		lost, err = d.putJarsBack(c, &why)
	}
	if errors.Is(err, errCut) || op.ctx.Err() != nil { // the service ends: it goes on at its next start
		return api.Progress{}, cmp.Or(err, op.ctx.Err())
	}
	msgs := []i18n.Message{why}
	if c.Backup != "" {
		msgs = append(msgs, backupMade(c.Backup))
	}
	switch {
	case err != nil:
		msgs = append(msgs, d.stick(c, err))
	case len(lost) > 0:
		msgs = append(msgs, d.leaveDown(op, lostJars(lost))...)
	default:
		msgs = append(msgs, i18n.Message{Key: "mods.put_back"})
		if !c.Ran {
			break
		}
		err := d.launch(op, false, failed)
		switch {
		case op.ctx.Err() != nil:
			return api.Progress{}, err
		case errors.Is(err, errStaysForced):
			msgs = append(msgs, api.First(err))
		case api.First(err).Key == "supervisor.slow_start": // it goes on by itself
			msgs = append(msgs, api.Messages(err)...)
		case err != nil:
			msgs = append(msgs, d.leaveDown(op, api.Messages(err)...)...)
		}
	}
	return api.Progress{}, &api.Error{Code: http.StatusConflict, Msgs: msgs}
}

// leaveDown leaves Minecraft stopped after changes to mods that were undone, for the reason
// why, and returns what to say of it.
func (d *daemon) leaveDown(op *operation, why ...i18n.Message) []i18n.Message {
	err := d.endRun(op, d.sup.Snapshot().Started)
	if err == nil {
		err = d.sup.Stop(op.ctx)
	}
	if err != nil {
		d.log.Printf("cannot leave Minecraft stopped: %s", english(err))
	}
	err = d.state.Update(func(s *state.State) {
		if s.ModsFailed == nil { // a stuck change that the next service puts back
			s.ModsFailed = &state.ModsFailure{Failure: state.Failure{At: d.o.now().UTC()}}
		}
		s.ModsFailed.Down, s.ModsFailed.Reason = true, append(s.ModsFailed.Reason, why...)
	})
	if err != nil {
		d.log.Printf("cannot note why Minecraft stays stopped: %v", err)
	}
	return append(why, i18n.Message{Key: "mods.stays_stopped"})
}

// noLongerDown forgets the failure of leaveDown once Minecraft runs; its event stays.
func (d *daemon) noLongerDown() {
	err := d.state.Update(func(s *state.State) {
		if s.ModsFailed != nil && s.ModsFailed.Down {
			s.ModsFailed = nil
		}
	})
	if err != nil {
		d.log.Printf("cannot note that Minecraft runs again: %v", err)
	}
}

// putJarsBack undoes the moves of c, which failed for why, and forgets it. That it goes back
// is noted first: the next service would take a change that starts for one to keep. lost are
// the jars of before that are nowhere.
func (d *daemon) putJarsBack(c state.Change, why *i18n.Message) (lost []string, err error) {
	work, before := d.changeWork(c.ID), c.Phase
	if before != changeRestoring {
		c.Phase, c.Reason = changeRestoring, nil
		err := d.state.Update(func(s *state.State) {
			s.Change = &c
			if before != changeStuck && why != nil { // else it is noted already
				s.ModsFailed = &state.ModsFailure{Failure: state.Failure{At: d.o.now().UTC(), Reason: []i18n.Message{*why}}, Backup: c.Backup}
			}
		})
		if err != nil {
			return nil, cannotUse(statePath(d.p), err)
		}
	}
	switch {
	case before == changeStuck && missing(work): // somebody did it by hand
		d.log.Printf("the stuck change %s was undone by hand", c.ID)
	case len(c.Moves) == 0: // an older service does not keep them
		return nil, api.Fail(http.StatusConflict, "mods.no_journal")
	default:
		if lost, err = d.unmove(c.Moves); err != nil {
			return nil, err
		}
	}
	if err := d.syncedLater(d.state.Update(func(s *state.State) { s.Change = nil }), "that the mods of before are back"); err != nil {
		return nil, cannotUse(statePath(d.p), err)
	}
	d.owed.Store(nil)
	d.remove(work)
	return lost, nil
}

// unmove undoes moves, the last first. What was done is told by what is on the disk, so it
// can be cut and begun again, and a file that is not of moves is neither moved nor replaced.
func (d *daemon) unmove(moves []state.Move) (lost []string, err error) {
	var taken []string
	for i, m := range slices.Backward(moves) {
		from, to := filepath.Join(d.p.ServerDir, m.From), filepath.Join(d.p.ServerDir, m.To)
		back, err := isJar(from, m)
		if err != nil {
			return nil, cannotUse(from, err)
		}
		moved, err := isJar(to, m)
		if err != nil {
			return nil, cannotUse(to, err)
		}
		switch {
		case back && moved && sameFile(from, to): // a cut in the middle of a RenameNew that links
			err = os.Remove(to)
		case back, !moved && strings.HasPrefix(m.From, ".mcsctl"+string(filepath.Separator)): // a new jar may go
		case !moved:
			lost = append(lost, filepath.Base(m.From))
		case !missing(from):
			taken = append(taken, filepath.Base(m.From))
		default:
			err = moveNew(to, from)
		}
		if err != nil {
			return nil, err
		}
		if d.cut("change:restoring:" + strconv.Itoa(len(moves)-i)) {
			return nil, errCut
		}
	}
	if len(taken) > 0 {
		return nil, api.Fail(http.StatusConflict, "mods.in_the_way", strings.Join(taken, ", "))
	}
	return lost, nil
}

// isJar reports whether the file at path is the one that m moves.
func isJar(path string, m state.Move) (bool, error) {
	if m.SHA512 == "" {
		return m.Mark != (state.LogMark{}) && markOf(path) == m.Mark, nil
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !fi.Mode().IsRegular() {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	h := sha512.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return hex.EncodeToString(h.Sum(nil)) == m.SHA512, nil
}

func sameFile(a, b string) bool {
	x, err := os.Lstat(a)
	y, err2 := os.Lstat(b)
	return err == nil && err2 == nil && os.SameFile(x, y)
}

// stick notes that c, a change to mods, could not be undone because of err, and returns what
// to say of it. If not even that can be noted, this service remembers it.
func (d *daemon) stick(c state.Change, err error) i18n.Message {
	d.log.Printf("cannot put back the mods of before: %s", english(err))
	c.Phase, c.Reason = changeStuck, api.Messages(err)
	d.owed.Store(nil)
	if e := d.saveChange(&c); e != nil {
		d.owed.Store(&c)
		d.log.Printf("cannot note that the changes to mods are stuck: %s", english(e))
	}
	return d.stuckMods(c)
}

func (d *daemon) stuckMods(c state.Change) i18n.Message {
	return i18n.Message{Key: "mods.stuck", Args: []string{i18n.Embed(c.Reason...), d.changeWork(c.ID), filepath.Clean(d.p.ServerDir)}}
}

// changeNow is the change in saved, as this service knows it.
func (d *daemon) changeNow(saved state.State) *state.Change {
	if c := d.owed.Load(); c != nil && saved.Change != nil && saved.Change.ID == c.ID {
		return c
	}
	return saved.Change
}

// backupMade says how to put back the world of before a change to mods, with the backup id.
func backupMade(id string) i18n.Message {
	return i18n.Message{Key: "mods.backup_made", Args: []string{id}}
}

// failureReason is why f, saved, failed, with its backup while it is there: the world is
// not put back by itself.
func (d *daemon) failureReason(f state.ModsFailure) []i18n.Message {
	if f.Backup == "" || len(f.Reason) == 0 {
		return f.Reason
	}
	dir, _ := d.backupsDir()
	if _, err := d.store(dir).Get(f.Backup); err != nil {
		return f.Reason
	}
	return slices.Insert(slices.Clone(f.Reason), 1, backupMade(f.Backup))
}

func lostJars(lost []string) i18n.Message {
	return i18n.Message{Key: "mods.lost", Args: []string{strings.Join(lost, ", ")}}
}
