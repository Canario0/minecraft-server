// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"errors"
	"path/filepath"
	"slices"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// actionLeftOut is for administrators who could not be put in the whitelist. Detail is why.
const actionLeftOut = "whitelist_failed"

// beforeWhitelist is called before a save of white-list=value over before. If that turns it
// on with Minecraft stopped, the administrators go in the whitelist first, but not while the
// files are half replaced. If it runs, they go before the next launch, for which the change
// is noted. d.settings.edit must be held, so that nothing launches Java meanwhile.
func (d *daemon) beforeWhitelist(user string, before map[string]string, value string) {
	st, snap := d.state.Get(), d.sup.Snapshot()
	if value != "true" || nextOf(st, before, "white-list") == "true" ||
		cmp.Or(d.unfinishedRestore(), d.unfinishedChange(), d.unfinishedDeletion()) != nil {
		return
	}
	first := st.Launched == nil && snap.PID == 0 // a first launch still has to note what it launches with
	if snap.Phase == supervisor.Stopped || snap.Phase == supervisor.Failed || first {
		d.keepAdmins(user)
	}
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
	l := d.lists()
	var failed []i18n.Message
	for _, file := range []string{roster.OpsFile, roster.WhitelistFile} {
		if err := l.failed[file]; err != nil {
			failed = append(failed, api.Messages(cannotUse(filepath.Join(d.p.ServerDir, file), cmp.Or(errors.Unwrap(err), err)))...)
		}
	}
	if len(failed) == 0 {
		in := l.whitelist
		for _, op := range l.ops {
			if slices.ContainsFunc(in, op.SameAccount) {
				continue
			}
			if err := d.edit(user, api.PlayerChange{Name: op.Name, Action: api.WhitelistAdd}, op.Entry); err != nil {
				failed = append(failed, i18n.Message{Key: "players.failed", Args: []string{op.Name, i18n.Embed(api.Messages(err)...)}})
				continue
			}
			in = append(in, op.Entry)
		}
	}
	if len(failed) > 0 {
		d.log.Printf("administrators may be missing from the whitelist: %s", english(&api.Error{Msgs: failed}))
		d.record(user, actionLeftOut, i18n.Embed(failed...))
	}
}
