// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Canario0/minecraft-server/internal/roster"
)

// resumeMaintenance is finishMaintenance as the service begins. If a change that is being
// undone has the server, the launch at its end does it.
func (d *daemon) resumeMaintenance() {
	op, err := d.ops.begin(opMaintenance, asker{})
	if err != nil {
		return
	}
	defer d.ops.end(op)
	if d.ops.commit(op) != nil || d.sup.Snapshot().PID != 0 {
		return
	}
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	d.finishMaintenance()
}

// finishMaintenance ends in the files the closing or the opening that began, or, if the server
// is closed, puts in the whitelist the administrators who are not in it. It never turns on a
// whitelist that somebody turned off in the game. There has to be no Java, and
// d.settings.edit must be held.
func (d *daemon) finishMaintenance() {
	if cmp.Or(d.unfinishedRestore(), d.unfinishedChange(), d.unfinishedDeletion()) != nil {
		return // half of the folder is of another server
	}
	m, err := d.maintenance()
	if err == nil && m != nil {
		switch m.Phase {
		case phaseClosing:
			err = d.finishClosing()
		case phaseOpening:
			err = d.finishOpening()
		default:
			err = d.letAdminsIn(m)
		}
	}
	if err != nil {
		d.log.Printf("maintenance mode is not as it should: %s", english(err))
	}
}

func (d *daemon) finishClosing() error {
	m, admins, err := d.startClosing("", "")
	if err == nil {
		err = d.closeFiles(m, admins)
	}
	if errors.Is(err, errCut) {
		return err
	}
	if err != nil {
		return errors.Join(err, d.turnInFile(true)) // at least that, for who is not in any list
	}
	d.recordClosed(cmp.Or(m.By, m.User), m)
	return nil
}

func (d *daemon) finishOpening() error {
	m, err := d.startOpening("")
	if err == nil {
		err = d.openFiles(m)
	}
	if err == nil {
		d.record(cmp.Or(m.By, m.User), opMaintenance, "off")
	}
	return err
}

func (d *daemon) letAdminsIn(m *maintenance) error {
	admins, err := d.administrators()
	if err != nil {
		return err
	}
	now, err := d.rawList(roster.WhitelistFile)
	if err != nil {
		return err
	}
	in, err := roster.Entries(now)
	if err != nil {
		return err
	}
	missing := slices.DeleteFunc(admins, func(a roster.Entry) bool { return slices.ContainsFunc(in, a.SameAccount) })
	if len(missing) == 0 {
		return nil
	}
	for _, a := range missing {
		if !slices.ContainsFunc(m.Temporary, a.SameAccount) {
			m.Temporary = append(m.Temporary, a)
		}
	}
	if err := d.saveMaintenance(m); err != nil {
		return unusable(d.maintenancePath(), err)
	}
	return d.writeList(func(now json.RawMessage) (json.RawMessage, error) {
		more, err := json.Marshal(missing)
		if err != nil {
			return nil, err
		}
		return roster.Merge(now, more, func(roster.Entry) bool { return false })
	})
}
