// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// The files are changed only without a Java process, inside an operation, which keeps
// anybody from starting one: a running Minecraft would write over them.

// noBanReason is what Minecraft writes in a ban without a reason.
const noBanReason = "Banned by an operator."

// changeStopped is changePlayer with Minecraft stopped.
func (d *daemon) changeStopped(user string, job playersJob, c api.PlayerChange, did func(key string, args ...string)) error {
	switch c.Action {
	case api.Kick:
		return supervisor.ErrNotRunning
	case api.Op:
		return d.makeOpStopped(user, job, c, did)
	}
	is, err := d.isDone(c)()
	if err != nil {
		return err
	}
	if !is {
		if err := d.edit(user, c, d.account(c.Name)); err != nil {
			return err
		}
	}
	did("players.did_"+c.Action, c.Name)
	return nil
}

func (d *daemon) makeOpStopped(user string, job playersJob, c api.PlayerChange, did func(key string, args ...string)) error {
	if _, _, err := d.opOf(c.Name); err != nil {
		return err
	}
	if _, err := d.propertiesInUse(); err != nil { // they say the level, and if the whitelist is on
		return err
	}
	e := d.account(c.Name)
	if e.UUID == "" {
		return api.ErrStartFirst
	}
	if job.lists {
		listed, err := d.isListed(c.Name, true)()
		if err == nil && !listed {
			err = d.changeStopped(user, job, api.PlayerChange{Name: c.Name, Action: api.WhitelistAdd}, did)
		}
		if err != nil {
			return err
		}
	}
	c.Level = cmp.Or(c.Level, job.opLevel)
	if err := d.edit(user, c, e); err != nil {
		return err
	}
	did("players.did_"+api.Op, c.Name, strconv.Itoa(c.Level))
	return nil
}

// edit does c in its file, for the account e.
func (d *daemon) edit(user string, c api.PlayerChange, e roster.Entry) error {
	dir, file, detail := d.p.ServerDir, listOf(c.Action), commandOf(c)
	removes := c.Action == api.WhitelistRemove || c.Action == api.Deop || c.Action == api.Pardon
	if e.UUID == "" && !removes {
		return api.ErrStartFirst
	}
	var err error
	switch c.Action {
	case api.WhitelistAdd:
		err = roster.Add(dir, e)
	case api.Ban:
		err = roster.AddBan(dir, e, cmp.Or(c.Reason, noBanReason))
	case api.Op:
		err = roster.SetLevel(dir, e, c.Level)
		detail += " " + strconv.Itoa(c.Level)
	default:
		_, err = roster.Remove(dir, file, c.Name)
	}
	if err := d.syncedLater(err, file); err != nil {
		return cannotUse(filepath.Join(dir, file), err)
	}
	d.record(user, opPlayers, detail)
	return nil
}

// account looks for the account of name in Minecraft's files, and is zero if it is not known.
// A file that cannot be read has none.
func (d *daemon) account(name string) roster.Entry {
	dir := d.p.ServerDir
	all, _ := roster.Known(dir) // first, as Minecraft keeps it up to date
	listed, _ := roster.Whitelist(dir)
	all = append(all, listed...)
	ops, _ := roster.Ops(dir)
	for _, op := range ops {
		all = append(all, op.Entry)
	}
	return accountIn(all, name)
}

func accountIn(list []roster.Entry, name string) roster.Entry {
	i := slices.IndexFunc(list, func(e roster.Entry) bool { return e.UUID != "" && roster.Same(e.Name, name) })
	if i < 0 {
		return roster.Entry{}
	}
	return list[i]
}

// beforeLevel does what goes before a level that only a restart gives, and returns the
// account of name. It never makes them an administrator.
func (d *daemon) beforeLevel(user string, job playersJob, name string, did func(key string, args ...string)) (roster.Entry, error) {
	if err := d.canGiveLevel(job, name); err != nil {
		return roster.Entry{}, err
	}
	if err := d.listAdmin(user, job, name, did); err != nil {
		return roster.Entry{}, err
	}
	if e := d.account(name); e.UUID != "" {
		return e, nil
	}
	return d.findAccount(user, name)
}

// findAccount has Minecraft look for the account of name by adding them to the whitelist,
// and takes them out again if they were not in it.
func (d *daemon) findAccount(user, name string) (e roster.Entry, err error) {
	listed, err := d.isListed(name, true)()
	if err != nil {
		return e, err
	}
	sent, err := d.tell(user, "whitelist add "+name, func() (bool, error) {
		list, err := roster.Whitelist(d.p.ServerDir)
		e = accountIn(list, name)
		return e.UUID != "", d.unreadable(roster.WhitelistFile, err)
	})
	if listed {
		return e, err
	}
	remove := "whitelist remove " + name
	if err == nil {
		_, err = d.tell(user, remove, d.isListed(name, false))
	}
	if err != nil && sent {
		err = d.undoLate(user, remove, d.isListed(name, false), "players.may_be_listed", err)
	}
	return e, err
}

// giveLevels restarts Minecraft, and gives accounts their levels while it is stopped. It
// fails only if op ends before its time or Minecraft does not start.
func (d *daemon) giveLevels(op *operation, user string, job playersJob, accounts map[string]roster.Entry, report *playersReport) error {
	for _, c := range job.plan.Changes { // the other changes took their time
		if _, waits := accounts[c.Name]; !waits {
			continue
		}
		if err := d.canGiveLevel(job, c.Name); err != nil {
			delete(accounts, c.Name)
			report.fail(c.Name, err)
		}
	}
	if len(accounts) == 0 {
		return d.ops.commit(op)
	}
	report.tellLast()
	ran, err := d.stopFor(op, job.now, "update.stopping", report.emit)
	if err != nil {
		return err
	}
	for _, c := range job.plan.Changes {
		e, waits := accounts[c.Name]
		if !waits || c.Action != api.Op {
			continue
		}
		if err := op.ctx.Err(); err != nil { // somebody forced the stop
			return err
		}
		delete(accounts, c.Name) // once each
		c.Level = job.levels[c.Name].level
		err := d.canGiveLevel(job, c.Name) // again, as the players had time to change it
		if err == nil {
			err = d.edit(user, c, e)
		}
		if err != nil {
			report.fail(c.Name, err)
			continue
		}
		report.did("players.did_"+api.Op, c.Name, strconv.Itoa(c.Level))
	}
	if !ran { // it ended by itself before
		return nil
	}
	report.tellLast()
	report.emit(api.Progress{Step: i18n.Message{Key: "update.starting"}})
	if err := d.launch(op, false, nil); err != nil {
		return err
	}
	report.did("players.restarted")
	return nil
}

// canGiveLevel fails if ops.json cannot be read, or if name was an administrator and somebody
// has changed that.
func (d *daemon) canGiveLevel(job playersJob, name string) error {
	_, is, err := d.opOf(name)
	if err == nil && !is && job.levels[name].was {
		return api.Fail(http.StatusConflict, "players.no_longer_op")
	}
	return err
}
