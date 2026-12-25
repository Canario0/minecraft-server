// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"os"
	"strconv"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/roster"
)

// While maintenance lasts, the setting white-list is the saved value: server.properties has the
// one of now, which a save never changes.

// keptSetting is a change of white-list during maintenance.
type keptSetting struct {
	writes []fsutil.Write // none if it is so already
	saved  func()         // to be called once they are done
}

// keepSetting is what saves white-list=value for the end, or nil without maintenance.
// d.settings.edit must be held.
func (d *daemon) keepSetting(user, value string) (*keptSetting, error) {
	m, err := d.maintenance()
	if err != nil {
		return nil, unusable(d.maintenancePath(), err)
	}
	if m == nil {
		return nil, nil
	}
	kept, on := &keptSetting{saved: func() {}}, value == "true"
	if m.On == on {
		return kept, nil
	}
	if m.Phase != phaseClosed && d.ops.current() == opMaintenance { // which has read it already
		return nil, d.ops.refuse(opMaintenance)
	}
	path := d.maintenancePath()
	old, err := encodeMaintenance(path, m)
	if err != nil {
		return nil, unusable(path, err)
	}
	if m.On = on; on && cmp.Or(d.unfinishedRestore(), d.unfinishedChange(), d.unfinishedDeletion()) == nil {
		if kept.saved, err = d.saveAdmins(user, m); err != nil {
			return nil, err
		}
	}
	data, err := encodeMaintenance(path, m)
	if err != nil {
		return nil, unusable(path, err)
	}
	kept.writes = []fsutil.Write{{Path: path, Data: data, Old: old, Mode: 0o600}}
	return kept, nil
}

// saveAdmins is keepAdmins for the whitelist of m, which the caller has to save. Then said
// puts it in the history.
func (d *daemon) saveAdmins(user string, m *maintenance) (said func(), err error) {
	missing, failed := d.missingAdmins(d.lists())
	if m.Whitelist, err = roster.AddTo(m.Whitelist, missing...); err != nil {
		return nil, err
	}
	return func() { d.recordAdmins(user, missing, failed) }, nil
}

// shownProperties is server.properties as a person sees it, with the setting white-list as it is
// saved, and its revision: so an old page is known by what it had, whatever the file has. disk is
// the revision of the file, and the same without maintenance.
func (d *daemon) shownProperties() (data []byte, shown, disk instance.Revision, err error) {
	if data, disk, err = instance.PropertiesFile(d.p.ServerDir); err != nil || disk == "" {
		return nil, "", "", err
	}
	m, err := d.maintenance()
	if err != nil || m == nil { // the status says the error
		return data, disk, disk, nil
	}
	data = withWhitelist(data, strconv.FormatBool(m.On))
	return data, instance.RevisionOf(data), disk, nil
}

// readForChange is observe for a change of the page with the revision shown.
func (d *daemon) readForChange(shown string) (map[string]string, instance.Revision, error) {
	_, now, disk, err := d.shownProperties()
	if err != nil {
		return nil, "", err
	}
	if string(now) != shown {
		return nil, "", api.ErrSettingsChanged
	}
	props, _, err := d.observe()
	return props, disk, err
}

// withWhitelist is data, of server.properties, with that white-list. It is data itself if that
// is what Minecraft takes from it, or if it cannot be read.
func withWhitelist(data []byte, value string) []byte {
	if props, err := instance.ParseProperties(data); err != nil || valueOf(props, whiteList) == value {
		return data
	}
	return instance.WithProperty(data, whiteList, value)
}

// replaceProperties puts content in the place of server.properties, which is the one of rev
// and has before, and what it says of the whitelist where it goes now.
func (d *daemon) replaceProperties(user string, before map[string]string, rev instance.Revision, content []byte) error {
	after, err := instance.ParseProperties(content)
	if err != nil {
		return err
	}
	asked, now := valueOf(after, whiteList), valueOf(before, whiteList)
	var kept *keptSetting
	if _, err := d.maintenance(); err == nil || asked != now { // else it says nothing of the whitelist
		if kept, err = d.keepSetting(user, asked); err != nil {
			return err
		}
	}
	if kept == nil {
		d.beforeWhitelist(user, before, asked)
		if err := instance.ReplaceProperties(d.p.ServerDir, rev, content); err != nil {
			return err
		}
		d.requestChanges(user, before, content)
		return nil
	}
	content = withWhitelist(content, now)
	w, err := instance.PrepareContent(d.p.ServerDir, rev, content)
	if err != nil {
		return err
	}
	if err := d.writeAll(append(kept.writes, w)); err != nil {
		return d.notWritten(err)
	}
	kept.saved()
	d.requestChanges(user, before, content)
	return nil
}

// writeAll is fsutil.WriteAll, where to be in place is enough.
func (d *daemon) writeAll(writes []fsutil.Write) error {
	rename := d.o.rename
	if rename == nil {
		rename = os.Rename
	}
	return d.syncedLater(fsutil.WriteAll(writes, rename), "the change of the settings")
}
