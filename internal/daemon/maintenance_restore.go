// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/roster"
)

// A backup made during maintenance has the server as it would be if that ended. To restore one,
// its whitelist goes to nextMaintenance, and the backup that is put in place has the temporary
// one. That file takes the place of maintenance.json once all the backup is in place, and that of
// before stays with the server set aside: so each server always has its own, wherever it is cut.

const nextMaintenance = "maintenance.next.json"

func (d *daemon) nextMaintenancePath() string {
	return filepath.Join(d.restoreWork(), nextMaintenance)
}

func (d *daemon) maintenanceAside(id string) string {
	return filepath.Join(d.setAsideDir(id), ".mcsctl", roster.MaintenanceFile)
}

// trueFiles is what a backup has in place of the files that maintenance changed, or nil without
// it, and what to say of those that it has as they are now, or not whole.
func (d *daemon) trueFiles() (files map[string][]byte, warnings []i18n.Message) {
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	asNow := func(path string, err error) {
		warnings = append(warnings, i18n.Message{Key: "backup.whitelist_of_now", Args: []string{path, i18n.Reason(cmp.Or(errors.Unwrap(err), err))}})
	}
	m, err := d.maintenance()
	if err != nil {
		asNow(d.maintenancePath(), err)
	}
	if m == nil {
		return nil, warnings
	}
	files = map[string][]byte{}
	list := filepath.Join(d.p.ServerDir, roster.WhitelistFile)
	if err := notRegular(list); err != nil {
		asNow(list, err)
	} else {
		list, err := d.rawMerged(m)
		if err != nil {
			list, warnings = m.Whitelist, append(warnings, d.unreadableList(roster.WhitelistFile, err))
		}
		files[roster.WhitelistFile] = list
	}
	if data, _, err := instance.PropertiesFile(d.p.ServerDir); err == nil { // else the copy fails too
		path, then := instance.PropertiesPath(d.p.ServerDir), withWhitelist(data, strconv.FormatBool(m.On))
		if err := notRegular(path); err == nil {
			files[propertiesFile] = then
		} else if !bytes.Equal(then, data) {
			asNow(path, err)
		}
	}
	return files, warnings
}

// rawMerged is m.merged with the whitelist of now.
func (d *daemon) rawMerged(m *maintenance) (json.RawMessage, error) {
	now, err := roster.Raw(d.p.ServerDir, roster.WhitelistFile)
	if err != nil {
		return nil, err
	}
	return m.merged(now)
}

// notRegular is why nothing can take the place of path in a backup, which is only for a regular
// file.
func notRegular(path string) error {
	info, err := os.Lstat(path)
	switch {
	case err != nil:
		return err
	case info.Mode()&fs.ModeSymlink != 0:
		return fsutil.ErrSymlink
	case !info.Mode().IsRegular():
		return fsutil.ErrNotRegular
	}
	return nil
}

// prepareMaintenance makes the backup id, which is extracted, one of a server in maintenance, if
// this one is. Nothing of the server changes.
func (d *daemon) prepareMaintenance(id string, emit func(api.Progress)) error {
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	if err := d.dropNextMaintenance(); err != nil { // of another restore
		return err
	}
	now, err := d.maintenance()
	if err != nil {
		d.log.Printf("the backup %s is restored as without maintenance: %v", id, err)
		return nil
	}
	if now == nil {
		return nil
	}
	dir := d.extracted(id)
	unreadable := func(file string, err error) error {
		return api.Fail(http.StatusConflict, "backup.unreadable_file", file, id, i18n.Reason(cmp.Or(errors.Unwrap(err), err)))
	}
	var warnings []i18n.Message
	next := *now
	if next.Whitelist, err = roster.Raw(dir, roster.WhitelistFile); err != nil {
		return unreadable(roster.WhitelistFile, err)
	}
	ops, err := roster.Raw(dir, roster.OpsFile)
	if err == nil {
		next.Temporary, err = roster.Entries(ops)
	}
	if err != nil { // there is nobody in it for Minecraft either
		next.Temporary, warnings = []roster.Entry{}, api.Messages(unreadable(roster.OpsFile, err))
	}
	props, rev, err := instance.Properties(dir)
	if err != nil {
		return unreadable(propertiesFile, err)
	}
	next.On = valueOf(props, whiteList) == "true"
	path := d.nextMaintenancePath()
	if err := writeMaintenance(path, &next); err != nil {
		return unusable(path, err)
	}
	if d.cut("next:saved") {
		return errCut
	}

	admins, err := json.MarshalIndent(next.Temporary, "", "  ")
	if err != nil {
		return err
	}
	if err := roster.Replace(dir, roster.WhitelistFile, admins); err != nil {
		return cannotUse(filepath.Join(dir, roster.WhitelistFile), err)
	}
	closed := next.Phase == phaseClosing || !d.openedInTheGame() // if it was closing, it ends closed
	if value := strconv.FormatBool(closed); valueOf(props, whiteList) != value {
		if err := instance.SetProperties(dir, rev, map[string]string{whiteList: value}); err != nil {
			return err
		}
	}
	if err := fsutil.SyncDir(dir); err != nil {
		return cannotUse(dir, err)
	}
	if d.cut("next:emptied") {
		return errCut
	}
	if closed && len(next.Temporary) == 0 && next.Phase != phaseOpening {
		warnings = append(warnings, i18n.Message{Key: "maintenance.no_admins"})
	}
	warn(emit, warnings...)
	return nil
}

// openedInTheGame is whether server.properties says that the whitelist is off. Without the file, or
// if it cannot be read, nobody has said so.
func (d *daemon) openedInTheGame() bool {
	props, rev, err := instance.Properties(d.p.ServerDir)
	return err == nil && rev != "" && valueOf(props, whiteList) != "true"
}

// placeMaintenance puts in place what prepareMaintenance left for the backup id, once. That of
// before is kept first with the server set aside.
func (d *daemon) placeMaintenance(id string) error {
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	next := d.nextMaintenancePath()
	if notALink(d.restoreWork()) != nil || missing(next) {
		return nil
	}
	m, err := d.maintenance()
	if err != nil { // an undo would need it: the next start tries again
		return unusable(d.maintenancePath(), err)
	}
	if m != nil {
		if err := writeMaintenance(d.maintenanceAside(id), m); err != nil {
			return unusable(d.maintenanceAside(id), err)
		}
	}
	if d.cut("next:kept") {
		return errCut
	}
	if _, err := d.moveIfThere(next, d.maintenancePath()); err != nil {
		return err
	}
	if d.cut("next:placed") {
		return errCut
	}
	return nil
}

// returnMaintenance undoes placeMaintenance. The one of the backup id is kept, as the restore may
// still go on.
func (d *daemon) returnMaintenance(id string) error {
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	aside := d.maintenanceAside(id)
	if missing(aside) {
		return nil
	}
	if next := d.nextMaintenancePath(); missing(next) {
		if _, err := d.moveIfThere(d.maintenancePath(), next); err != nil {
			return err
		}
	}
	if d.cut("next:returned") {
		return errCut
	}
	if _, err := d.moveIfThere(aside, d.maintenancePath()); err != nil {
		return err
	}
	os.Remove(filepath.Dir(aside)) // only if nothing else is there
	if d.cut("next:back") {
		return errCut
	}
	return nil
}

// dropNextMaintenance is for a restore that will not go on.
func (d *daemon) dropNextMaintenance() error {
	if notALink(d.restoreWork()) != nil { // it has nothing of ours
		return nil
	}
	path := d.nextMaintenancePath()
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = fsutil.SyncDir(filepath.Dir(path))
	}
	if err != nil {
		return cannotUse(path, err)
	}
	return nil
}
