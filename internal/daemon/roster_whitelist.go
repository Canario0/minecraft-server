// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/state"
)

// actionLeftOut is for administrators who could not be put in the whitelist. Who, and why, is in the log.
const actionLeftOut = "whitelist_failed"

// launchKeepsAdmins is whether the next launch adds the administrators if the whitelist is
// turned on now: if not, the save does it. It does if the last Minecraft did not hold it on.
func launchKeepsAdmins(st state.State) bool {
	if st.Launched == nil { // nothing is noted for the launch: see request
		return false
	}
	held, _ := st.Launched.Holds("white-list")
	return held != "true"
}

// beforeWhitelist is called before a save of white-list=value over before. If that turns it
// on, and the launch will not do it, the administrators go in the whitelist now; but not
// while the files are half replaced. d.settings.edit must be held, so that nothing launches
// Java meanwhile.
func (d *daemon) beforeWhitelist(user string, before map[string]string, value string) {
	st := d.state.Get()
	if value != "true" || nextOf(st, before, "white-list") == "true" || launchKeepsAdmins(st) || d.sup.Snapshot().PID != 0 ||
		cmp.Or(d.unfinishedRestore(), d.unfinishedChange(), d.unfinishedDeletion()) != nil {
		return
	}
	d.keepAdmins(user)
}

// whitelistAtLaunch puts the administrators in a whitelist that was turned on since the last
// launch.
func (d *daemon) whitelistAtLaunch() {
	st := d.state.Get()
	if asked := st.Requested["white-list"]; asked.Value == "true" && launchKeepsAdmins(st) {
		d.keepAdmins(asked.User)
	}
}

// keepAdmins puts in the whitelist the administrators who are not in it, for user, who turned
// it on. It says who cannot be, and why. There has to be no Java.
func (d *daemon) keepAdmins(user string) {
	d.rosterMu.Lock()
	defer d.rosterMu.Unlock()
	missing, failed := d.missingAdmins(d.lists())
	if len(missing) > 0 {
		if err := d.syncedLater(roster.Add(d.p.ServerDir, missing...), roster.WhitelistFile); err != nil {
			path := filepath.Join(d.p.ServerDir, roster.WhitelistFile)
			missing, failed = nil, append(failed, api.Messages(cannotUse(path, err))...)
		}
	}
	d.recordAdmins(user, missing, failed)
}

// missingAdmins are the administrators who have to be put in the whitelist of l, and why others
// cannot be.
func (d *daemon) missingAdmins(l lists) (missing []roster.Entry, failed []i18n.Message) {
	for _, file := range []string{roster.OpsFile, roster.WhitelistFile} {
		if err := l.failed[file]; err != nil {
			failed = append(failed, api.Messages(cannotUse(d.whichFailed(file, err)))...)
		}
	}
	if len(failed) > 0 {
		return nil, failed
	}
	for _, op := range l.ops {
		switch {
		case slices.ContainsFunc(l.whitelist, op.SameAccount) || slices.ContainsFunc(missing, op.SameAccount):
		case op.UUID == "":
			failed = append(failed, i18n.Message{Key: "players.failed", Args: []string{op.Name, i18n.Embed(api.Messages(api.ErrStartFirst)...)}})
		default:
			missing = append(missing, op.Entry)
		}
	}
	return missing, failed
}

// recordAdmins says who was added to the whitelist, and that others could not be.
func (d *daemon) recordAdmins(user string, added []roster.Entry, failed []i18n.Message) {
	if len(added) > 0 {
		d.record(user, opPlayers, addedNames(added))
	}
	if len(failed) > 0 {
		d.log.Printf("administrators may be missing from the whitelist: %s", english(&api.Error{Msgs: failed}))
		d.record(user, actionLeftOut, "")
	}
}

// addedNames is what the history says of adding all: some names, and how many more.
func addedNames(all []roster.Entry) string {
	const most = 5
	var names []string
	for _, e := range all[:min(most, len(all))] {
		names = append(names, e.Name)
	}
	text := "whitelist add " + strings.Join(names, ", ")
	if more := len(all) - most; more > 0 {
		text += fmt.Sprintf(" (+%d)", more)
	}
	return text
}
