// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/roster"
)

// While maintenance lasts there are two whitelists: the saved one, which comes back at the end
// and is what a person sees and changes, and the temporary one, which Minecraft has.

// savedError is of reading the saved whitelist, and not whitelist.json.
type savedError struct{ error }

// whitelists returns the whitelist that comes back at the end of m, and the one that Minecraft
// has. Without maintenance m is nil and they are the same.
func (d *daemon) whitelists() (kept, now []roster.Entry, m *maintenance, err error) {
	if m, err = d.maintenance(); err != nil {
		return nil, nil, nil, savedError{err}
	}
	list, err := roster.Raw(d.p.ServerDir, roster.WhitelistFile)
	if err != nil {
		return nil, nil, m, err
	}
	if m == nil { // or it has just begun, and list is the temporary one
		if m, err = d.maintenance(); err != nil {
			return nil, nil, nil, savedError{err}
		}
	}
	if now, err = roster.Players(list); err != nil || m == nil {
		return now, now, m, err
	}
	if list, err = m.merged(list); err != nil {
		return nil, now, m, err
	}
	kept, err = roster.Players(list)
	return kept, now, m, err
}

// inGame is l with the whitelist that Minecraft has.
func (l lists) inGame() lists {
	l.whitelist = l.temporary
	return l
}

// saves is whether c changes the saved whitelist.
func (job playersJob) saves(c api.PlayerChange) bool {
	return job.closed && listOf(c.Action) == roster.WhitelistFile
}

// changeListed does c, of the whitelist, during maintenance.
func (d *daemon) changeListed(user string, job playersJob, c api.PlayerChange, did func(key string, args ...string)) error {
	if err := d.changeSaved(user, c); err != nil {
		return err
	}
	did("players.did_"+c.Action, c.Name)
	if c.Action == api.WhitelistRemove {
		return d.dismiss(user, job, c)
	}
	return nil
}

// changeSaved does c in the saved whitelist. Who is taken out of it and was added in the game
// is noted as put there by mcsctl, so that they do not come back at the end.
func (d *daemon) changeSaved(user string, c api.PlayerChange) error {
	l := d.lists()
	if err := d.unreadable(roster.WhitelistFile, l.failed[roster.WhitelistFile]); err != nil {
		return err
	}
	p := l.personOf(c)
	if !p.known && (gives(c.Action) || !p.inWhitelist) {
		if d.sup.Snapshot().PID != 0 {
			if _, err := d.findAccount(user, c.Name); err != nil {
				return err
			}
			l = d.lists()
			p = l.personOf(c)
		}
		if !p.found {
			return api.ErrStartFirst
		}
	}
	if alreadySo(p, c) {
		return nil
	}

	d.settings.edit.Lock() // whoever launches Minecraft may change the file too
	defer d.settings.edit.Unlock()
	d.rosterMu.Lock()
	defer d.rosterMu.Unlock()
	m, err := d.maintenance()
	if err != nil {
		return unusable(d.maintenancePath(), err)
	}
	if m == nil {
		return api.ErrMaintenanceNone
	}
	detail, out := commandOf(c), l.theirsOf(c)
	if gives(c.Action) {
		who := l.account(c.Name)
		out = func(roster.Entry) bool { return false }
		if c.Offline {
			who, out = offlineEntry(c.Name), l.replacedBy(c)
		}
		if m.Whitelist, err = roster.AddTo(m.Whitelist, who); err != nil {
			return err
		}
	}
	if m.Whitelist, _, err = roster.RemoveFrom(m.Whitelist, out); err != nil {
		return err
	}
	for _, e := range l.temporary {
		if out(e) && !slices.ContainsFunc(m.Temporary, e.SameAccount) {
			m.Temporary = append(m.Temporary, e)
		}
	}
	if err := d.syncedLater(d.saveMaintenance(m), "the whitelist that comes back"); err != nil {
		return unusable(d.maintenancePath(), err)
	}
	if c.Offline {
		detail += " (offline)"
	}
	d.record(user, opPlayers, detail)
	return nil
}

// followAdmin keeps the temporary list with the administrators, once c is done.
func (d *daemon) followAdmin(user string, job playersJob, c api.PlayerChange) error {
	switch {
	case job.closed && c.Action == api.Op:
		return d.admit(user)
	case job.closed && c.Action == api.Deop:
		return d.dismiss(user, job, c)
	}
	return nil
}

// admit is letAdminsIn, also with a Minecraft that runs.
func (d *daemon) admit(user string) error {
	d.settings.edit.Lock()
	m, err := d.maintenance()
	var list listing
	switch {
	case err != nil:
		err = unusable(d.maintenancePath(), err)
	case m != nil:
		list, err = d.noteAdmins(m)
	}
	d.settings.edit.Unlock()
	if err != nil || list == nil {
		return err
	}
	if d.sup.Snapshot().PID == 0 {
		return d.writeList(list)
	}
	return d.relist(user, list, func() error { return nil }, d.looks())
}

// dismiss takes out of the temporary list, and kicks, whom c left without a place in it: who
// is neither an administrator nor was added in the game.
func (d *daemon) dismiss(user string, job playersJob, c api.PlayerChange) error {
	l := d.lists()
	if err := d.unreadable(roster.WhitelistFile, l.failed[roster.WhitelistFile]); err != nil || l.closed == nil {
		return err
	}
	admins, err := d.administrators()
	if err != nil {
		return err
	}
	theirs := l.theirsOf(c)
	out := func(e roster.Entry) bool {
		return theirs(e) && slices.ContainsFunc(l.closed.Temporary, e.SameAccount) && !slices.ContainsFunc(admins, e.SameAccount)
	}
	if c.Action != api.Deop && !slices.ContainsFunc(l.temporary, out) {
		return nil
	}
	list := func(now json.RawMessage) (json.RawMessage, error) {
		next, _, err := roster.RemoveFrom(now, out)
		return next, err
	}
	if d.sup.Snapshot().PID == 0 {
		return cmp.Or(d.writeList(list), d.forgetGone())
	}
	all := d.looks()
	look := func() ([]string, bool) {
		names, answered := all()
		return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return !theirs(l.account(name)) }), answered
	}
	kick := func() error { // before Minecraft does it, without the reason
		names, _ := look()
		_, err := d.kickOthers(user, l.closed, names)
		return err
	}
	err = d.relist(user, list, kick, look)
	if err := cmp.Or(err, d.forgetGone()); err != nil {
		return err
	}
	d.kickWhoCameBack(user, l.closed, look, job.emit)
	return nil
}

// forgetGone is pruneTemporary for the file.
func (d *daemon) forgetGone() error {
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	m, err := d.maintenance()
	if err == nil && m == nil {
		return nil
	}
	if err == nil {
		if err := d.pruneTemporary(m); err != nil {
			return err
		}
		err = d.syncedLater(d.saveMaintenance(m), "who is in the temporary whitelist")
	}
	if err != nil {
		return unusable(d.maintenancePath(), err)
	}
	return nil
}

// whichFailed is the path of what could not be read for the list in file, and err without it.
func (d *daemon) whichFailed(file string, err error) (string, error) {
	path := filepath.Join(d.p.ServerDir, file)
	if saved, ok := errors.AsType[savedError](err); ok {
		path, err = d.maintenancePath(), saved.error
	}
	return path, cmp.Or(errors.Unwrap(err), err)
}

// unreadableList says that the list in file could not be read, without repeating the path.
func (d *daemon) unreadableList(file string, err error) i18n.Message {
	path, err := d.whichFailed(file, err)
	return i18n.Message{Key: "players.unreadable", Args: []string{path, i18n.Reason(err)}}
}
