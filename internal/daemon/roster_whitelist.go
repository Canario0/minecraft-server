// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/roster"
)

// actionLeftOut is for administrators who could not be put in the whitelist. Detail is why.
const actionLeftOut = "whitelist_failed"

// beforeWhitelist is called before a save of white-list=value over before. If that turns it
// on, the administrators go in the whitelist, once: before the next launch, for which the
// change is noted (see request), or now, if nothing was launched yet and so nothing is noted;
// but not while the files are half replaced. d.settings.edit must be held, so that nothing
// launches Java meanwhile.
func (d *daemon) beforeWhitelist(user string, before map[string]string, value string) {
	st := d.state.Get()
	if value != "true" || st.Launched != nil || nextOf(st, before, "white-list") == "true" || d.sup.Snapshot().PID != 0 ||
		cmp.Or(d.unfinishedRestore(), d.unfinishedChange(), d.unfinishedDeletion()) != nil {
		return
	}
	d.keepAdmins(user)
}

// whitelistAtLaunch puts the administrators in a whitelist that was turned on since the last
// launch, unless that Minecraft had it on already.
func (d *daemon) whitelistAtLaunch() {
	st := d.state.Get()
	asked := st.Requested["white-list"]
	if asked.Value != "true" || st.Launched == nil {
		return
	}
	if held, _ := st.Launched.Holds("white-list"); held != "true" {
		d.keepAdmins(asked.User)
	}
}

// keepAdmins puts in the whitelist the administrators who are not in it, for user, who turned
// it on. It says who cannot be, and why. There has to be no Java.
func (d *daemon) keepAdmins(user string) {
	d.rosterMu.Lock()
	defer d.rosterMu.Unlock()
	l := d.lists()
	var failed []i18n.Message
	cannot := func(file string, err error) {
		failed = append(failed, api.Messages(cannotUse(filepath.Join(d.p.ServerDir, file), err))...)
	}
	for _, file := range []string{roster.OpsFile, roster.WhitelistFile} {
		if err := l.failed[file]; err != nil {
			cannot(file, cmp.Or(errors.Unwrap(err), err))
		}
	}
	if len(failed) == 0 {
		var missing []roster.Entry
		for _, op := range l.ops {
			switch {
			case slices.ContainsFunc(l.whitelist, op.SameAccount) || slices.ContainsFunc(missing, op.SameAccount):
			case op.UUID == "":
				failed = append(failed, i18n.Message{Key: "players.failed", Args: []string{op.Name, i18n.Embed(api.Messages(api.ErrStartFirst)...)}})
			default:
				missing = append(missing, op.Entry)
			}
		}
		if len(missing) > 0 {
			if err := d.syncedLater(roster.Add(d.p.ServerDir, missing...), roster.WhitelistFile); err != nil {
				cannot(roster.WhitelistFile, err)
			} else {
				d.record(user, opPlayers, addedNames(missing))
			}
		}
	}
	if len(failed) > 0 {
		d.log.Printf("administrators may be missing from the whitelist: %s", english(&api.Error{Msgs: failed}))
		d.record(user, actionLeftOut, i18n.Embed(failed...))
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
