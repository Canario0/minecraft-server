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
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// actionLeftOut is for administrators who could not be put in the whitelist. Detail is why.
const actionLeftOut = "whitelist_failed"

// beforeWhitelist is called before a save of white-list=value over before. If that turns it
// on, the administrators go in the whitelist first: now, or before the next launch if there
// may be a Minecraft, or an operation that changes the files. d.settings.edit must be held.
func (d *daemon) beforeWhitelist(user string, before map[string]string, value string) {
	if value != "true" || nextOf(d.state.Get(), before, "white-list") == "true" {
		return
	}
	d.noteKeepAdmins(&state.KeepAdmins{User: user}) // first, in case the service ends before it is done
	if phase := d.sup.Snapshot().Phase; (phase == supervisor.Stopped || phase == supervisor.Failed) && d.ops.show() == nil {
		d.keepAdmins(user)
	}
}

func (d *daemon) noteKeepAdmins(k *state.KeepAdmins) {
	if err := d.state.Update(func(s *state.State) { s.KeepAdmins = k }); err != nil {
		d.log.Printf("cannot note that the administrators go in the whitelist: %v", err)
	}
}

// keepAdmins puts in the whitelist the administrators who are not in it, for user, who turned
// it on. If some cannot be, it says why, and it is tried again before the next launch. There
// has to be no Java.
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
	if len(failed) == 0 {
		d.noteKeepAdmins(nil)
		return
	}
	d.log.Printf("the whitelist was turned on: %s", i18n.New("en").M(adminsLeftOut(failed)))
	d.noteKeepAdmins(&state.KeepAdmins{User: user, Failed: failed})
	err := d.state.Update(func(s *state.State) {
		s.Repeat(state.Event{At: d.o.now(), User: user, Action: actionLeftOut, Detail: i18n.Embed(failed...)}, overFailure(""))
	})
	if err != nil {
		d.log.Printf("cannot save the history: %v", err)
	}
}

// adminsLeftOut says that some administrators may not be in the whitelist, and why.
func adminsLeftOut(why []i18n.Message) i18n.Message {
	return i18n.Message{Key: "settings.admins_left_out", Args: []string{i18n.Embed(why...)}}
}
