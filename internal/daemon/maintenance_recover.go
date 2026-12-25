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
// is closed, leaves the temporary list as it has to be. It never turns on a whitelist that
// somebody turned off in the game. There has to be no Java, and d.settings.edit must be held.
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
			err = d.tidyFile(m)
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

// tidyFile is for a Minecraft that is stopped. d.settings.edit must be held.
func (d *daemon) tidyFile(m *maintenance) error {
	list, err := d.temporaryList(m, func(roster.Entry) bool { return true })
	if err == nil && list != nil {
		err = d.writeList(list)
	}
	noted := len(m.Temporary)
	if err == nil {
		err = d.pruneTemporary(m)
	}
	if err != nil || len(m.Temporary) == noted {
		return err
	}
	if err := d.saveMaintenance(m); err != nil {
		return unusable(d.maintenancePath(), err)
	}
	return nil
}

// temporaryList has the rule of the list that Minecraft has while the server is closed: it is
// the administrators, and those added in the game. It puts in the administrators who are
// missing, noted in Temporary, and takes out those that mcsctl put there and are not
// administrators, if leaves says so. It is nil if there is nothing to do. d.settings.edit must be
// held.
func (d *daemon) temporaryList(m *maintenance, leaves func(roster.Entry) bool) (listing, error) {
	admins, err := d.administrators()
	if err != nil {
		return nil, err
	}
	now, err := d.rawList(roster.WhitelistFile)
	if err != nil {
		return nil, err
	}
	in, err := roster.Entries(now)
	if err != nil {
		return nil, err
	}
	missing := slices.DeleteFunc(slices.Clone(admins), func(a roster.Entry) bool { return slices.ContainsFunc(in, a.SameAccount) })
	out := func(e roster.Entry) bool { return leaves(e) && m.leftBehind(e, admins) }
	if len(missing) == 0 && !slices.ContainsFunc(in, out) {
		return nil, nil
	}
	if len(missing) > 0 {
		for _, a := range missing {
			if !slices.ContainsFunc(m.Temporary, a.SameAccount) {
				m.Temporary = append(m.Temporary, a)
			}
		}
		if err := d.saveMaintenance(m); err != nil {
			return nil, unusable(d.maintenancePath(), err)
		}
	}
	more, err := json.Marshal(missing)
	if err != nil {
		return nil, err
	}
	return func(now json.RawMessage) (json.RawMessage, error) {
		next, _, err := roster.RemoveFrom(now, out)
		if err != nil {
			return nil, err
		}
		return roster.Merge(next, more, nobody)
	}, nil
}

// leftBehind is whether e, of the temporary list, was put there by mcsctl and is not one of
// admins.
func (m *maintenance) leftBehind(e roster.Entry, admins []roster.Entry) bool {
	return slices.ContainsFunc(m.Temporary, e.SameAccount) && !slices.ContainsFunc(admins, e.SameAccount)
}
