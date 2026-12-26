// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// maxKicks is how many times the others are kicked once the server is closed.
const maxKicks = 3

func (d *daemon) closeLive(user string, m *maintenance, admins []roster.Entry, emit func(api.Progress)) error {
	list := func(now json.RawMessage) (json.RawMessage, error) { return m.closedList(admins, now) }
	if err := d.relist(user, list, d.kickFirst(user, m)); err != nil {
		return err
	}
	if err := d.turn(user, true); err != nil {
		return err
	}
	// Before the rest, which may fail: a later /whitelist off is of a person, and stands.
	d.settings.edit.Lock()
	err := d.closed(m)
	d.settings.edit.Unlock()
	if err == nil {
		d.kickWhoCameBack(user, m, emit)
	}
	return err
}

func (d *daemon) openLive(user string, m *maintenance) error {
	off := func() error { return nil }
	if !m.On { // first, so that the list disconnects nobody
		off = func() error { return d.turn(user, false) }
	}
	if err := d.relist(user, m.merged, off); err != nil {
		return err
	}
	if m.On {
		if err := d.turn(user, true); err != nil {
			return err
		}
	}
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	return d.endMaintenance(m)
}

// listing makes the whitelist from the one of now.
type listing func(now json.RawMessage) (json.RawMessage, error)

// relist is writeList for a Minecraft that runs, which reads it after between. If somebody uses
// /whitelist add meanwhile, Minecraft writes over it what it holds: then it is done again.
func (d *daemon) relist(user string, list listing, between func() error) error {
	for range 3 {
		if err := d.writeList(list); err != nil {
			return err
		}
		if err := between(); err != nil {
			return err
		}
		if _, err := d.order(user, "whitelist reload"); err != nil {
			return err
		}
		// Any line would do for order. This gives a slow server time to read the list, and it may
		// have no answer that can be recognised.
		if _, answered := d.whoPlays(); !answered && d.sup.Snapshot().Phase != supervisor.Running {
			return supervisor.ErrNotRunning
		}
		if d.cut("maintenance:reloaded") {
			return errCut
		}
		now, err := d.rawList(roster.WhitelistFile)
		if err != nil {
			return err
		}
		if want, err := list(now); err != nil || sameAccounts(want, now) {
			return err
		}
	}
	return api.Fail(http.StatusConflict, "maintenance.keeps_changing", filepath.Join(d.p.ServerDir, roster.WhitelistFile))
}

func sameAccounts(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	some, err := roster.Entries(a)
	others, otherErr := roster.Entries(b)
	return cmp.Or(err, otherErr) == nil && len(some) == len(others) &&
		!slices.ContainsFunc(some, func(e roster.Entry) bool { return !slices.ContainsFunc(others, e.SameAccount) })
}

// turn is /whitelist on or off, seen in server.properties. Minecraft does not write there what
// it already holds, and the file may have something else: then it goes through the opposite.
func (d *daemon) turn(user string, on bool) error {
	for _, to := range []bool{on, !on, on} {
		if _, err := d.order(user, "whitelist "+onOff(to)); err != nil {
			return err
		}
		if is, err := d.whitelistOn(); err == nil && is == on && to == on {
			break
		}
	}
	err := d.await(nil, func() (bool, error) {
		is, err := d.whitelistOn()
		return err == nil && is == on, err
	})
	if err == nil && d.cut("maintenance:"+onOff(on)) {
		return errCut
	}
	return err
}

// order sends line and fails without an answer. The history has the maintenance, and not each
// of its commands.
func (d *daemon) order(user, line string) ([]string, error) {
	if d.sup.Snapshot().Phase != supervisor.Running {
		return nil, supervisor.ErrNotRunning
	}
	ctx, cancel := context.WithTimeout(context.Background(), d.rosterWait())
	defer cancel()
	d.logEvent(user, "command", line)
	answer, err := d.ask(ctx, user, line)
	if err == nil && len(answer) == 0 {
		return nil, notSeen(nil)
	}
	return answer, err
}

// kickFirst is kickOthers before Minecraft reads the list, as it may disconnect them without
// the reason. If it fails, they are kicked later.
func (d *daemon) kickFirst(user string, m *maintenance) func() error {
	return func() error {
		d.kickOthers(user, m)
		return nil
	}
}

// kickOthers has Minecraft disconnect everybody but the administrators and those in the
// whitelist, as they are now. Minecraft chooses who: the names in list may have the prefix of a
// team. some is whether there was anybody.
func (d *daemon) kickOthers(user string, m *maintenance) (some bool, err error) {
	stay, err := d.administrators()
	if err != nil {
		return false, err
	}
	now, err := d.rawList(roster.WhitelistFile)
	if err != nil {
		return false, err
	}
	in, err := roster.Entries(now)
	if err != nil {
		return false, err
	}
	kick, err := d.kickCommand()
	if err != nil {
		return false, err
	}
	reason := cmp.Or(m.Reason, d.newMegaphone().text.T("game.maintenance_kick"))
	answer, err := d.order(user, kick+" "+d.lists().everybodyBut(append(stay, in...))+" "+reason)
	if err != nil {
		return false, err
	}
	some, ok := kickAnswer(answer)
	if !ok {
		return false, notSeen(answer)
	}
	return some, nil
}

// kickCommand is the kick of Minecraft, which a plugin of Paper may replace. The others do not
// know its long name.
func (d *daemon) kickCommand() (string, error) {
	m, err := d.manifest()
	if m.Loader == "paper" {
		return "minecraft:kick", err
	}
	return "kick", err
}

// everybodyBut is the selector of who is playing and is not one of stay. It minds capitals. A
// name that is not safe in the console is left out.
func (l lists) everybodyBut(stay []roster.Entry) string {
	var not []string
	escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	for _, e := range stay {
		name := l.present(e)
		who := l.account(name)
		if who.UUID != "" && who.Name == name && !slices.ContainsFunc(stay, who.SameAccount) { // it is of somebody else now
			continue
		}
		if name != "" && logs.Sanitize(name) == name {
			not = append(not, `name=!"`+escape.Replace(name)+`"`)
		}
	}
	if len(not) == 0 {
		return "@a"
	}
	slices.Sort(not)
	return "@a[" + strings.Join(slices.Compact(not), ",") + "]"
}

// kickWhoCameBack kicks until nobody is left, now that the whitelist is on: somebody may have
// joined again just before. The server is closed already, so what it cannot do is only said. If
// it is opened meanwhile, anybody may stay.
func (d *daemon) kickWhoCameBack(user string, m *maintenance, emit func(api.Progress)) {
	for n := range maxKicks {
		if n > 0 { // who was kicked takes a moment to leave
			time.Sleep(10 * d.o.poll)
		}
		on, err := d.whitelistOn()
		if err != nil {
			break
		}
		if !on {
			return
		}
		some, err := d.kickOthers(user, m)
		if err == nil && !some || d.sup.Snapshot().Phase != supervisor.Running {
			return
		}
	}
	warn(emit, i18n.Message{Key: "maintenance.still_in"})
}
