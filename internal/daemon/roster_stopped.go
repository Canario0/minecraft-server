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
// anybody from starting one: a running Minecraft would write over them. The whitelist is the
// exception, as Minecraft can read it again: see changeOffline.

// noBanReason is what Minecraft writes in a ban without a reason.
const noBanReason = "Banned by an operator."

// changeStopped is changePlayer with Minecraft stopped.
func (d *daemon) changeStopped(user string, job playersJob, c api.PlayerChange, did func(key string, args ...string)) error {
	switch {
	case c.Offline:
		return d.changeOffline(user, job, c, did)
	case c.Action == api.Kick:
		return supervisor.ErrNotRunning
	case c.Action == api.Op:
		return d.makeOpStopped(user, job, c, did)
	}
	p, err := d.personIn(listOf(c.Action), c.Name)
	switch {
	case err != nil:
		return err
	case alreadySo(p, c) && !p.found: // the lists may have them with another name
		return api.ErrStartFirst
	case !alreadySo(p, c):
		if err := d.edit(user, c, d.lists().account(c.Name)); err != nil {
			return err
		}
	}
	did("players.did_"+c.Action, c.Name)
	return nil
}

func (d *daemon) makeOpStopped(user string, job playersJob, c api.PlayerChange, did func(key string, args ...string)) error {
	if _, err := d.personIn(roster.OpsFile, c.Name); err != nil {
		return err
	}
	if _, err := d.propertiesInUse(); err != nil { // they say the level, and if the whitelist is on
		return err
	}
	e := d.lists().account(c.Name)
	if e.UUID == "" {
		return api.ErrStartFirst
	}
	if job.lists {
		p, err := d.personIn(roster.WhitelistFile, c.Name)
		if err == nil && !p.Listed {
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

// changeOffline does c, for an offline account, in the files. A running Minecraft reads the
// whitelist again; the other lists it does not, so for them it has to be stopped.
func (d *daemon) changeOffline(user string, job playersJob, c api.PlayerChange, did func(key string, args ...string)) error {
	p, file := d.lists().personOf(c), listOf(c.Action)
	if err := d.unreadable(file, d.lists().failed[file]); err != nil {
		return err
	}
	args := []string{c.Name}
	if c.Action == api.Op {
		if job.lists && !p.Listed {
			if err := d.changeOffline(user, job, api.PlayerChange{Name: c.Name, Action: api.WhitelistAdd, Offline: true}, did); err != nil {
				return err
			}
		}
		c.Level = cmp.Or(c.Level, p.Level, job.opLevel)
		args = append(args, strconv.Itoa(c.Level))
	}
	if !alreadySo(p, c) {
		if err := d.edit(user, c, offlineEntry(c.Name)); err != nil {
			return err
		}
	}
	if file == roster.WhitelistFile && d.sup.Snapshot().PID != 0 {
		if _, err := d.say(user, "whitelist reload"); err != nil {
			return err
		}
	}
	did("players.did_"+c.Action, args...)
	return nil
}

// edit does c in its file, for the account e.
func (d *daemon) edit(user string, c api.PlayerChange, e roster.Entry) error {
	dir, file, detail := d.p.ServerDir, listOf(c.Action), commandOf(c)
	removes := c.Action == api.WhitelistRemove || c.Action == api.Deop || c.Action == api.Pardon
	if e.UUID == "" && !removes {
		return api.ErrStartFirst
	}
	d.rosterMu.Lock()
	defer d.rosterMu.Unlock()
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
		_, err = roster.Remove(dir, file, c.Name, d.lists().theirsOf(c))
	}
	if err == nil && c.Offline && !removes && file != roster.BansFile { // in the place of the one that Minecraft took for them; a ban does no harm
		_, err = roster.Remove(dir, file, c.Name, d.lists().replacedBy(c))
	}
	if c.Offline {
		detail += " (offline)"
	}
	if err := d.syncedLater(err, file); err != nil {
		return cannotUse(filepath.Join(dir, file), err)
	}
	d.record(user, opPlayers, detail)
	return nil
}

// beforeLevel does what goes before a level that only a restart gives, and returns the
// account of name. It never makes them an administrator.
func (d *daemon) beforeLevel(user string, job playersJob, name string, did func(key string, args ...string)) (roster.Entry, error) {
	l := d.lists()
	if err := d.canGiveLevel(l, job, name, l.account(name)); err != nil {
		return roster.Entry{}, err
	}
	if err := d.listAdmin(user, job, name, did); err != nil {
		return roster.Entry{}, err
	}
	if l = d.lists(); l.person(name).known {
		return l.account(name), nil
	}
	return d.findAccount(user, job, name)
}

// findAccount has Minecraft look for the account of name by adding them to the whitelist,
// and takes them out again if they were not in it. During maintenance they may have joined
// meanwhile, and then they are kicked.
func (d *daemon) findAccount(user string, job playersJob, name string) (roster.Entry, error) {
	if job.closed { // an enforced whitelist disconnects at a removal the administrators who are not in it
		if err := d.admit(user); err != nil {
			return roster.Entry{}, err
		}
	}
	before := d.lists().inGame()
	add, remove := api.PlayerChange{Name: name, Action: api.WhitelistAdd}, api.PlayerChange{Name: name, Action: api.WhitelistRemove}
	if err := d.unreadable(roster.WhitelistFile, before.failed[roster.WhitelistFile]); err != nil {
		return roster.Entry{}, err
	}
	sent, err := d.tell(user, add, listed)
	had := !before.without(before.whitelist, name)
	if before.closed != nil { // nobody else may stay in the temporary list
		had = before.person(name).inWhitelist
	}
	if err != nil && sent && had { // removing them could take away what they had
		return roster.Entry{}, api.Fail(http.StatusBadGateway, "players.may_be_listed", i18n.Embed(api.Messages(err)...))
	}
	if d.cut("maintenance:found") {
		return roster.Entry{}, errCut
	}
	e := d.lists().account(name)
	if err == nil {
		if slices.ContainsFunc(before.whitelist, e.SameAccount) {
			return e, nil
		}
		_, err = d.tell(user, remove, unlisted)
	}
	if err != nil && sent {
		err = d.undoLate(user, commandOf(remove), d.isUnlisted(name), "players.may_be_listed", err)
	}
	if job.closed && sent {
		_, again := d.kicker(user, job, remove)
		again()
	}
	return e, err
}

// giveLevels restarts Minecraft, and gives accounts their levels while it is stopped. It
// fails only if op ends before its time or Minecraft does not start.
func (d *daemon) giveLevels(op *operation, user string, job playersJob, accounts map[string]roster.Entry, report *playersReport) error {
	for _, c := range job.plan.Changes { // the other changes took their time
		e, waits := accounts[c.Name]
		if !waits || c.Offline {
			continue
		}
		l, level := d.lists(), job.levels[c.Name].level
		if err := d.canGiveLevel(l, job, c.Name, e); err != nil {
			delete(accounts, c.Name)
			report.fail(c.Name, err)
		} else if p := l.person(c.Name); p.known && p.op && p.Level == level { // the plan could not know who it was
			delete(accounts, c.Name)
			report.did("players.did_"+api.Op, c.Name, strconv.Itoa(level))
		}
	}
	if len(accounts) == 0 && !job.offline {
		return d.ops.commit(op)
	}
	report.tellLast()
	ran, err := d.stopFor(op, job.now, "update.stopping", report.emit)
	if err != nil {
		return err
	}
	for _, c := range job.plan.Changes {
		if c.Offline && job.offline && !job.saves(c) {
			if err := op.ctx.Err(); err != nil { // somebody forced the stop
				return err
			}
			err := d.stillOp(job, c)
			if err == nil {
				err = d.changeOffline(user, job, c, report.did)
			}
			if err == nil {
				err = d.followAdmin(user, job, c)
			}
			if err != nil {
				report.fail(c.Name, err)
			}
			continue
		}
		e, waits := accounts[c.Name]
		if !waits || c.Action != api.Op {
			continue
		}
		if err := op.ctx.Err(); err != nil { // somebody forced the stop
			return err
		}
		delete(accounts, c.Name) // once each
		c.Level = job.levels[c.Name].level
		err := d.canGiveLevel(d.lists(), job, c.Name, e) // again, as the players had time to change it
		if err == nil {
			err = d.edit(user, c, e)
		}
		if err == nil {
			err = d.followAdmin(user, job, c)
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

// stillOp fails if c gives a level to an offline account that was an administrator for the
// plan, and somebody has changed that during the wait.
func (d *daemon) stillOp(job playersJob, c api.PlayerChange) error {
	deposed := slices.ContainsFunc(job.plan.Changes, func(o api.PlayerChange) bool { return o.Offline && o.Name == c.Name && o.Action == api.Deop })
	if c.Action == api.Op && !deposed && job.before.personOf(c).op && !d.lists().personOf(c).op {
		return api.Fail(http.StatusConflict, "players.no_longer_op")
	}
	return nil
}

// canGiveLevel fails if ops.json could not be read in l, or if e, who has name, was an
// administrator for the plan and somebody has changed that.
func (d *daemon) canGiveLevel(l lists, job playersJob, name string, e roster.Entry) error {
	was := job.before.isOp(e) || job.before.failed[roster.OpsFile] != nil // or it may be so
	err := d.unreadable(roster.OpsFile, l.failed[roster.OpsFile])
	if err == nil && was && !job.levels[name].deposed && !l.isOp(e) {
		return api.Fail(http.StatusConflict, "players.no_longer_op")
	}
	return err
}
