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
	"strconv"
	"strings"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// maxLooks is how many times who is playing is looked at once the server is closed.
const maxLooks = 3

func (d *daemon) closeLive(user string, m *maintenance, admins []roster.Entry, emit func(api.Progress)) error {
	list := func(now json.RawMessage) (json.RawMessage, error) { return m.closedList(admins, now) }
	look := d.looks()
	kick := func() error { // before Minecraft does it, without the reason
		names, _ := look()
		_, err := d.kickOthers(user, m, names)
		return err
	}
	if err := d.relist(user, list, kick, look); err != nil {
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
		d.kickWhoCameBack(user, m, look, emit)
	}
	return err
}

func (d *daemon) openLive(user string, m *maintenance) error {
	off := func() error { return nil }
	if !m.On { // first, so that the list disconnects nobody
		off = func() error { return d.turn(user, false) }
	}
	if err := d.relist(user, m.merged, off, d.looks()); err != nil {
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

// looking is whoPlays or namesNow.
type looking func() (names []string, answered bool)

// looks is whoPlays until it goes unanswered, and namesNow later: a plugin that answers list in
// its own way does it always, and the limit is not waited for again.
func (d *daemon) looks() looking {
	look := d.whoPlays
	return func() ([]string, bool) {
		names, answered := look()
		if !answered {
			look = d.namesNow
		}
		return names, answered
	}
}

// listing makes the whitelist from the one of now.
type listing func(now json.RawMessage) (json.RawMessage, error)

// relist is writeList for a Minecraft that runs, which reads it after between. If somebody uses
// /whitelist add meanwhile, Minecraft writes over it what it holds: then it is done again.
func (d *daemon) relist(user string, list listing, between func() error, look looking) error {
	for range 3 {
		if err := d.writeList(list); err != nil {
			return err
		}
		if err := between(); err != nil {
			return err
		}
		if err := d.order(user, "whitelist reload"); err != nil {
			return err
		}
		// Any line would do for order. This gives a slow server time to read the list, and it may
		// have no answer that can be recognised.
		if _, answered := look(); !answered && d.sup.Snapshot().Phase != supervisor.Running {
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
		if err := d.order(user, "whitelist "+onOff(to)); err != nil {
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
// of its commands: many kicks would leave no room for anything else.
func (d *daemon) order(user, line string) error {
	if d.sup.Snapshot().Phase != supervisor.Running {
		return supervisor.ErrNotRunning
	}
	ctx, cancel := context.WithTimeout(context.Background(), d.rosterWait())
	defer cancel()
	d.logEvent(user, "command", line)
	answer, err := d.ask(ctx, user, line)
	if err == nil && len(answer) == 0 {
		return notSeen(nil)
	}
	return err
}

// kickOthers kicks those of names who are neither administrators nor in the whitelist, as they
// are now, and returns them with those that are not sendable, who stay. It does not wait for
// each one: who is still in is seen later.
func (d *daemon) kickOthers(user string, m *maintenance, names []string) ([]string, error) {
	stay, err := d.administrators()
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
	stay = append(stay, in...)
	l := d.lists()
	out := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return l.among(stay, name) })
	if !slices.ContainsFunc(out, sendable) {
		return out, nil
	}
	reason := cmp.Or(m.Reason, d.newMegaphone().text.T("game.maintenance_kick"))
	ctx, cancel := context.WithTimeout(context.Background(), d.rosterWait())
	defer cancel()
	if err := d.useConsole(ctx, false); err != nil {
		return nil, err
	}
	defer d.console.RUnlock()
	for _, name := range out {
		if !sendable(name) {
			continue
		}
		line := "kick " + kickable(name) + " " + reason
		if err := d.sup.Send(line); err != nil {
			return nil, err
		}
		d.logEvent(user, "command", line)
		d.sent.add(user, line)
		if d.cut("maintenance:kicked:" + name) {
			return nil, errCut
		}
	}
	return out, nil
}

// sendable reports whether name, which an offline server does not check, is safe in the console.
func sendable(name string) bool { return name != "" && logs.Sanitize(name) == name }

// kickable is name for a command: one like @a would be taken for something else.
func kickable(name string) string {
	if instance.ValidPlayerName(name) {
		return name
	}
	return `@a[name="` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name) + `"]`
}

// kickWhoCameBack looks at who is in now that the whitelist is on: somebody may have joined
// again just before. The server is closed already, so what it cannot do is only said.
func (d *daemon) kickWhoCameBack(user string, m *maintenance, look looking, emit func(api.Progress)) {
	var out []string
	for n := range maxLooks {
		if n > 0 { // who was kicked takes a moment to leave
			time.Sleep(10 * d.o.poll)
		}
		names, _ := look()
		var err error
		if names != nil {
			out, err = d.kickOthers(user, m, names)
		}
		if d.sup.Snapshot().Phase != supervisor.Running {
			return
		}
		if names == nil || err != nil {
			warn(emit, i18n.Message{Key: "maintenance.players_unknown"})
			return
		}
		if !slices.ContainsFunc(out, sendable) {
			break
		}
	}
	if len(out) == 0 {
		return
	}
	for i, name := range out {
		if !sendable(name) {
			out[i] = strconv.QuoteToASCII(name)
		}
	}
	warn(emit, i18n.Message{Key: "maintenance.still_in", Args: []string{strings.Join(out, ", ")}})
}
