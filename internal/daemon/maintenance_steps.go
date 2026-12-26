// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/state"
)

// The phases of maintenance mode. Each one is saved before what it begins, and doing it again
// gives the same: so whoever finds it half done, a person or the next launch, does it again.
const (
	phaseClosing = "closing"
	phaseClosed  = "closed"
	phaseOpening = "opening"
)

const whiteList = "white-list"

// halfDone is the error of a change of maintenance mode that began and did not end.
func halfDone(key string, err error) error {
	return api.Fail(http.StatusConflict, key, i18n.Embed(api.Messages(err)...))
}

// closeServer leaves in only the administrators. If it did not begin, nothing has changed.
func (d *daemon) closeServer(user, reason string, running bool, emit func(api.Progress)) (began bool, err error) {
	d.settings.edit.Lock()
	m, admins, err := d.startClosing(user, reason)
	if err == nil && !running {
		err = d.closeFiles(m, admins)
	}
	d.settings.edit.Unlock()
	if m == nil {
		return false, err
	}
	if err == nil && running {
		err = d.closeLive(user, m, admins, emit)
	}
	if err != nil {
		return true, halfDone("maintenance.not_closed", err)
	}
	d.recordClosed(user, m)
	return true, nil
}

// openServer is the end of the maintenance.
func (d *daemon) openServer(user string, running bool) error {
	d.settings.edit.Lock()
	m, err := d.startOpening(user)
	if err == nil && !running {
		err = d.openFiles(m)
	}
	d.settings.edit.Unlock()
	if m == nil {
		return err
	}
	if err == nil && running {
		err = d.openLive(user, m)
	}
	if err != nil {
		return halfDone("maintenance.not_opened", err)
	}
	d.record(user, opMaintenance, "off")
	return nil
}

func (d *daemon) recordClosed(user string, m *maintenance) {
	detail := "on"
	if m.Reason != "" {
		detail += ": " + m.Reason
	}
	d.record(user, opMaintenance, detail)
}

// startClosing saves what has to come back, or goes on with what is saved, and returns the
// administrators of now. m is nil if it could not begin. No user is the service, which goes on
// for who asked. d.settings.edit must be held.
func (d *daemon) startClosing(user, reason string) (m *maintenance, admins []roster.Entry, err error) {
	props, _, err := d.observe()
	if err != nil {
		return nil, nil, err
	}
	before, err := d.maintenance()
	if err != nil {
		return nil, nil, unusable(d.maintenancePath(), err)
	}
	if admins, err = d.administrators(); err != nil {
		return nil, nil, err
	}
	now, err := d.rawList(roster.WhitelistFile)
	if err != nil {
		return nil, nil, err
	}
	in, err := roster.Entries(now)
	if err != nil {
		return nil, nil, err
	}
	st := d.state.Get()
	next := maintenance{Whitelist: now, User: user, At: d.o.now(), On: nextOf(st, props, whiteList) == "true"}
	said := func() {}
	if asked := st.Requested[whiteList]; before != nil {
		next = *before
		next.again = before.Phase == phaseClosed
	} else if asked.Value == "true" && launchKeepsAdmins(st) { // the restart that it waited for would do it
		if said, err = d.saveAdmins(asked.User, &next); err != nil {
			return nil, nil, err
		}
	}
	next.Phase, next.By, next.Reason = phaseClosing, cmp.Or(user, next.By), cmp.Or(reason, next.Reason)
	next.Temporary = slices.Clone(next.Temporary) // those of before may still be in the list
	for _, a := range admins {
		inTheGame := before != nil && slices.ContainsFunc(in, a.SameAccount) // added there, if not in Temporary
		if !inTheGame && !slices.ContainsFunc(next.Temporary, a.SameAccount) {
			next.Temporary = append(next.Temporary, a)
		}
	}
	if err := d.enter(&next, before); err != nil {
		return nil, nil, err
	}
	said()
	return &next, admins, d.settle()
}

// startOpening is startClosing for the end: it adds to what is saved who was added in the game.
func (d *daemon) startOpening(user string) (*maintenance, error) {
	if _, _, err := d.observe(); err != nil {
		return nil, err
	}
	before, err := d.maintenance()
	if err != nil {
		return nil, unusable(d.maintenancePath(), err)
	}
	if before == nil {
		return nil, api.ErrMaintenanceNone
	}
	now, err := d.rawList(roster.WhitelistFile)
	if err != nil {
		return nil, err
	}
	next := *before
	if next.Whitelist, err = before.merged(now); err != nil {
		return nil, err
	}
	next.Phase, next.By = phaseOpening, cmp.Or(user, next.By)
	if err := d.enter(&next, before); err != nil {
		return nil, err
	}
	return &next, d.settle()
}

// enter saves next, or else leaves before, which may be nil: a file that is in place and is not
// surely on disk does not count, as nothing else has been touched.
func (d *daemon) enter(next, before *maintenance) error {
	err := d.saveMaintenance(next)
	if err == nil {
		return nil
	}
	undo := d.forgetMaintenance
	if before != nil {
		undo = func() error { return d.saveMaintenance(before) }
	}
	if err := undo(); err != nil {
		d.log.Printf("cannot leave %s as it was: %v", d.maintenancePath(), err)
	}
	return unusable(d.maintenancePath(), err)
}

// settle forgets a change of the whitelist that waits for a restart, which would open the
// server: it is in what was saved.
func (d *daemon) settle() error {
	if d.cut("maintenance:saved") {
		return errCut
	}
	if _, waits := d.state.Get().Requested[whiteList]; waits {
		if err := d.state.Update(func(s *state.State) { delete(s.Requested, whiteList) }); err != nil {
			return err
		}
	}
	if d.cut("maintenance:settled") {
		return errCut
	}
	return nil
}

// closedList is the whitelist while it is closed: admins, and those that were added in the
// game to now, the one that there is. That one may still be the true one, unless it was closed
// already.
func (m *maintenance) closedList(admins []roster.Entry, now json.RawMessage) (json.RawMessage, error) {
	saved, err := roster.Entries(m.Whitelist)
	if err != nil {
		return nil, err
	}
	first, err := json.MarshalIndent(admins, "", "  ")
	if err != nil {
		return nil, err
	}
	return roster.Merge(first, now, func(e roster.Entry) bool {
		return !m.again && slices.ContainsFunc(saved, e.SameAccount) || slices.ContainsFunc(m.Temporary, e.SameAccount)
	})
}

// closeFiles is for a Minecraft that is stopped, with d.settings.edit held, so that it stays so.
func (d *daemon) closeFiles(m *maintenance, admins []roster.Entry) error {
	list := func(now json.RawMessage) (json.RawMessage, error) { return m.closedList(admins, now) }
	if err := d.writeList(list); err != nil {
		return err
	}
	if err := d.turnInFile(true); err != nil {
		return err
	}
	return d.closed(m)
}

func (d *daemon) openFiles(m *maintenance) error {
	if err := d.writeList(m.merged); err != nil {
		return err
	}
	if err := d.turnInFile(m.On); err != nil {
		return err
	}
	return d.endMaintenance(m)
}

// pruneTemporary takes out of Temporary who is no longer in the list: if they come back, it was
// not mcsctl that put them there.
func (d *daemon) pruneTemporary(m *maintenance) error {
	now, err := d.rawList(roster.WhitelistFile)
	if err != nil {
		return err
	}
	in, err := roster.Entries(now)
	if err != nil {
		return err
	}
	m.Temporary = slices.DeleteFunc(m.Temporary, func(e roster.Entry) bool { return !slices.ContainsFunc(in, e.SameAccount) })
	return nil
}

// closed ends closing. d.settings.edit must be held.
func (d *daemon) closed(m *maintenance) error {
	if err := d.pruneTemporary(m); err != nil {
		return err
	}
	m.Phase = phaseClosed
	if err := d.saveMaintenance(m); err != nil {
		return unusable(d.maintenancePath(), err)
	}
	if d.cut("maintenance:closed") {
		return errCut
	}
	return nil
}

// endMaintenance forgets what was saved, which is in place. d.settings.edit must be held.
func (d *daemon) endMaintenance(m *maintenance) error {
	if d.state.Get().Launched != nil { // or observe would take it for a change from the game
		err := d.state.Update(func(s *state.State) {
			if s.Launched.Game == nil {
				s.Launched.Game = map[string]string{}
			}
			s.Launched.Game[whiteList] = strconv.FormatBool(m.On)
		})
		if err != nil {
			return err
		}
	}
	if d.cut("maintenance:held") {
		return errCut
	}
	if err := d.forgetMaintenance(); err != nil {
		return unusable(d.maintenancePath(), err)
	}
	if d.cut("maintenance:forgotten") {
		return errCut
	}
	return nil
}

// writeList puts what list makes of the whitelist of now in its place, also if it is the same:
// without a file, Minecraft would keep the one that it holds. It has to be on disk, as what was
// saved is forgotten later.
func (d *daemon) writeList(list listing) error {
	d.rosterMu.Lock()
	defer d.rosterMu.Unlock()
	now, err := d.rawList(roster.WhitelistFile)
	if err != nil {
		return err
	}
	next, err := list(now)
	if err != nil {
		return err
	}
	if err := roster.Replace(d.p.ServerDir, roster.WhitelistFile, next); err != nil {
		return cannotUse(filepath.Join(d.p.ServerDir, roster.WhitelistFile), err)
	}
	if d.cut("maintenance:listed") {
		return errCut
	}
	return nil
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// turnInFile is turn without Java. d.settings.edit must be held.
func (d *daemon) turnInFile(on bool) error {
	props, rev, err := instance.Properties(d.p.ServerDir)
	if err != nil {
		return err
	}
	if value := strconv.FormatBool(on); valueOf(props, whiteList) != value {
		if err := d.setProperty(rev, map[string]string{whiteList: value}); err != nil {
			return cannotUse(instance.PropertiesPath(d.p.ServerDir), err)
		}
	}
	if d.cut("maintenance:" + onOff(on)) {
		return errCut
	}
	return nil
}
