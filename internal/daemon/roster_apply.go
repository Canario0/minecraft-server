// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mcout"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

const (
	maxPlayerChanges = 100
	rosterWait       = 5 * time.Second // for the file to show what a command did
)

// playersJob is what some changes of players do.
type playersJob struct {
	plan    api.PlayersPlan
	lists   bool // the whitelist is on, so an administrator goes in it too
	opLevel int  // what /op should give
}

func (d *daemon) PlayersPlan(_ context.Context, changes []api.PlayerChange) (api.PlayersPlan, error) {
	job, err := d.planPlayers(changes)
	return job.plan, err
}

// ApplyPlayers goes on if the client leaves.
func (d *daemon) ApplyPlayers(ctx context.Context, user string, r api.ApplyPlayersRequest, on func(api.Progress)) error {
	op, err := d.ops.begin(opPlayers, asker{user: user, id: r.ID})
	if err != nil {
		return err
	}
	d.ops.progress(op, "", 0, 0)
	job, err := d.planPlayers(r.Changes)
	switch {
	case err != nil:
	case d.sup.Snapshot().Phase != supervisor.Running:
		err = supervisor.ErrNotRunning
	case job.plan.Restart:
		err = api.ErrNeedsRestart
	}
	if err = d.checked(op, nil, err); err != nil {
		return err
	}
	return d.stream(ctx, op, func(emit func(api.Progress)) (api.Progress, error) {
		return d.changePlayers(op, user, job, emit)
	}, on)
}

// checkPlayerChanges lets through only what can be part of a console command.
func checkPlayerChanges(changes []api.PlayerChange) error {
	refuse := func(key string, args ...string) error { return api.Fail(http.StatusBadRequest, key, args...) }
	if len(changes) == 0 {
		return refuse("api.bad_request", "changes")
	}
	if len(changes) > maxPlayerChanges {
		return refuse("players.too_many", strconv.Itoa(maxPlayerChanges))
	}
	for _, c := range changes {
		if !instance.ValidPlayerName(c.Name) {
			return refuse("setup.admin", mods.Clean(c.Name, maxDetail))
		}
		switch c.Action {
		case api.WhitelistAdd, api.WhitelistRemove, api.Op, api.Deop, api.Kick, api.Ban, api.Pardon:
		default:
			return refuse("players.bad_action", mods.Clean(c.Action, maxDetail))
		}
		switch {
		case c.Level != 0 && c.Action != api.Op:
			return refuse("api.bad_request", "level")
		case c.Level < 0 || c.Level > 4:
			return refuse("players.bad_level")
		case c.Reason != "" && c.Action != api.Kick && c.Action != api.Ban:
			return refuse("api.bad_request", "reason")
		case utf8.RuneCountInString(c.Reason) > maxBanReason || strings.ContainsFunc(c.Reason, invisible):
			return refuse("players.bad_reason", strconv.Itoa(maxBanReason))
		}
	}
	return nil
}

// planPlayers follows changes in their order: each one counts on those before it.
func (d *daemon) planPlayers(changes []api.PlayerChange) (playersJob, error) {
	if err := checkPlayerChanges(changes); err != nil {
		return playersJob{}, err
	}
	list, unread, err := d.readPlayers()
	if err != nil {
		return playersJob{}, err
	}
	was, now := people{}, people{}
	for _, p := range list.Players {
		*was.named(p.Name), *now.named(p.Name) = p, p
	}
	known, _ := roster.Known(d.p.ServerDir) // only for how a name is written
	for _, e := range known {
		now.named(e.Name)
	}

	job := playersJob{lists: list.Whitelist, opLevel: list.OpLevel}
	plan := &job.plan
	plan.Changes, plan.Warnings = []api.PlayerChange{}, list.Problems
	running := d.sup.Snapshot().PID != 0
	last := map[*api.Player]api.PlayerChange{}
	var unlisted []*api.Player
	aboutList := false
	for _, c := range changes {
		p := now.named(c.Name)
		c.Name, c.Reason = p.Name, strings.TrimSpace(c.Reason)
		if last[p] == c {
			continue
		}
		last[p] = c
		aboutList = aboutList || c.Action == api.WhitelistAdd || c.Action == api.WhitelistRemove
		if c.Action == api.WhitelistRemove && !slices.Contains(unlisted, p) {
			unlisted = append(unlisted, p)
		}
		if !slices.Contains(unread, listOf(c.Action)) && alreadySo(*p, c) { // else applying it says why not
			if alreadySo(*was.named(c.Name), c) && !slices.Contains(plan.Same, c.Name) {
				plan.Same = append(plan.Same, c.Name)
			}
			continue
		}
		if c.Action == api.Op && (p.Level > 0 || c.Level != 0 && c.Level != job.opLevel) {
			plan.Restart = plan.Restart || running
		}
		plan.Changes = append(plan.Changes, c)
		job.follow(p, c)
	}
	if aboutList && !job.lists {
		plan.Warnings = append(plan.Warnings, i18n.Message{Key: "players.whitelist_off"})
	}
	for _, p := range unlisted {
		if p.Level > 0 && !p.Listed {
			plan.Warnings = append(plan.Warnings, i18n.Message{Key: "players.admin_still_joins", Args: []string{p.Name, p.Name}})
		}
	}
	return job, nil
}

// listOf is the file that shows what action does, or "".
func listOf(action string) string {
	switch action {
	case api.WhitelistAdd, api.WhitelistRemove:
		return roster.WhitelistFile
	case api.Op, api.Deop:
		return roster.OpsFile
	case api.Ban, api.Pardon:
		return roster.BansFile
	}
	return ""
}

// alreadySo reports whether c would change nothing of p. A kick is always done.
func alreadySo(p api.Player, c api.PlayerChange) bool {
	switch c.Action {
	case api.WhitelistAdd:
		return p.Listed
	case api.WhitelistRemove:
		return !p.Listed
	case api.Op:
		return p.Level > 0 && (c.Level == 0 || c.Level == p.Level)
	case api.Deop:
		return p.Level == 0
	case api.Ban:
		return p.Banned
	case api.Pardon:
		return !p.Banned
	}
	return false
}

// follow leaves p as it is after c.
func (job playersJob) follow(p *api.Player, c api.PlayerChange) {
	switch c.Action {
	case api.WhitelistAdd, api.WhitelistRemove:
		p.Listed = c.Action == api.WhitelistAdd
	case api.Op:
		p.Level = cmp.Or(c.Level, job.opLevel)
		p.Listed = p.Listed || job.lists
	case api.Deop:
		p.Level = 0
	case api.Ban, api.Pardon:
		p.Banned = c.Action == api.Ban
	}
}

// changePlayers does the changes of job, and returns the last thing done. Who fails does
// not prevent the others. It can be cancelled between two changes.
func (d *daemon) changePlayers(op *operation, user string, job playersJob, emit func(api.Progress)) (api.Progress, error) {
	var last api.Progress // not told yet: it ends the operation if nobody fails
	tellLast := func() {
		if last.Step.Key != "" {
			emit(last)
		}
	}
	did := func(key string, args ...string) {
		tellLast()
		last.Step = i18n.Message{Key: key, Args: args}
	}
	if len(job.plan.Same) > 0 {
		did("players.same", strings.Join(job.plan.Same, ", "))
	}
	var failed []i18n.Message
	for i, c := range job.plan.Changes {
		err := op.ctx.Err()
		if i == len(job.plan.Changes)-1 {
			err = d.ops.commit(op)
		}
		if err != nil {
			tellLast()
			if len(failed) > 0 { // the error only says who cancelled
				lost := i18n.Message{Key: "players.not_done", Args: []string{i18n.Embed(failed...)}}
				d.log.Print(i18n.New("en").M(lost))
				emit(api.Progress{Warning: lost})
			}
			return api.Progress{}, err
		}
		if err := d.changePlayer(user, job, c, did); err != nil {
			failed = append(failed, i18n.Message{Key: "players.failed", Args: []string{c.Name, i18n.Embed(api.Messages(err)...)}})
		}
	}
	if len(failed) > 0 {
		tellLast()
		return api.Progress{}, &api.Error{Code: http.StatusConflict, Msgs: failed}
	}
	return last, nil
}

// changePlayer does c, whose name and reason have been checked, and tells did.
func (d *daemon) changePlayer(user string, job playersJob, c api.PlayerChange, did func(key string, args ...string)) error {
	var err error
	switch c.Action {
	case api.WhitelistAdd:
		_, err = d.tell(user, "whitelist add "+c.Name, d.isListed(c.Name, true))
	case api.WhitelistRemove:
		_, err = d.tell(user, "whitelist remove "+c.Name, d.isListed(c.Name, false))
	case api.Op:
		return d.makeOp(user, job, c, did)
	case api.Deop:
		_, err = d.tell(user, "deop "+c.Name, d.isNoOp(c.Name))
	case api.Kick:
		err = d.kick(user, c.Name, withReason("kick "+c.Name, c.Reason))
	case api.Ban:
		_, err = d.tell(user, withReason("ban "+c.Name, c.Reason), d.isBanned(c.Name, true))
	case api.Pardon:
		_, err = d.tell(user, "pardon "+c.Name, d.isBanned(c.Name, false))
	}
	if err == nil {
		did("players.did_"+c.Action, c.Name)
	}
	return err
}

func withReason(line, reason string) string { return strings.TrimSpace(line + " " + reason) }

// makeOp never leaves anybody with a level higher than the one asked for: Minecraft may
// hold another op-permission-level than the one that is known here.
func (d *daemon) makeOp(user string, job playersJob, c api.PlayerChange, did func(key string, args ...string)) error {
	level := 0
	isOp := func() (bool, error) {
		op, found, err := d.opOf(c.Name)
		level = op.Level
		return found, err
	}
	switch found, err := isOp(); {
	case err != nil:
		return err
	case found && c.Level != 0 && c.Level != level: // made one meanwhile
		return api.ErrNeedsRestart
	}
	if job.lists { // first, or an enforced whitelist would kick them
		sent, err := d.tell(user, "whitelist add "+c.Name, d.isListed(c.Name, true))
		if err != nil {
			return err
		}
		if sent {
			did("players.did_"+api.WhitelistAdd, c.Name)
		}
	}
	sent, err := d.tell(user, "op "+c.Name, isOp)
	if err != nil && sent {
		return d.undoLateOp(user, c.Name, err)
	}
	if err != nil {
		return err
	}
	if !sent && c.Level != 0 && level != c.Level { // while they were added to the whitelist
		return api.ErrNeedsRestart
	}
	if sent && (level > job.opLevel || c.Level != 0 && level != c.Level) {
		return d.takeBack(user, c.Name, level, job.opLevel)
	}
	did("players.did_"+api.Op, c.Name, strconv.Itoa(level))
	return nil
}

// takeBack undoes an /op that gave another level than instead, and is the error that says so.
func (d *daemon) takeBack(user, name string, gave, instead int) error {
	levels := []string{strconv.Itoa(gave), strconv.Itoa(instead)}
	answer, err := d.send(user, "deop "+name)
	if err == nil {
		err = d.await(answer, d.isNoOp(name))
	}
	if err != nil {
		return api.Fail(http.StatusConflict, "players.level_stays", append(levels, i18n.Embed(api.Messages(err)...))...)
	}
	return api.Fail(http.StatusConflict, "players.other_level", levels...)
}

// undoLateOp is for an /op that was not seen, because of err: Minecraft may still do it, and
// it does what it is told in order. If the service stops, it has to be done before Minecraft
// is told to stop, or it may end between the two.
func (d *daemon) undoLateOp(user, name string, err error) error {
	output, leave := d.sup.Subscribe()
	defer leave()
	_, unsent := d.send(user, "deop "+name)
	now := d.sup.Snapshot()
	if unsent != nil || now.Closing || d.ops.base.Err() != nil && !d.sawDeop(output, name) {
		return api.Fail(http.StatusBadGateway, "players.may_be_op", i18n.Embed(api.Messages(err)...))
	}
	return err
}

// sawDeop waits until Minecraft has answered and name is no administrator, for less than
// shutdown waits.
func (d *daemon) sawDeop(output <-chan string, name string) bool {
	end := time.After(grace - time.Second)
	answered := false
	for {
		var silence <-chan time.Time
		if answered {
			silence = time.After(d.o.quiet)
		}
		select {
		case line := <-output:
			if _, other := unrelated(line); !other {
				answered = true
			}
		case <-silence:
			if gone, _ := d.isNoOp(name)(); gone {
				return true
			}
		case <-end:
			return false
		}
	}
}

// kick is seen in who plays, as it leaves nothing in the files. line is the command for name.
func (d *daemon) kick(user, name, line string) error {
	was, err := d.isOnline(name)
	if err != nil {
		return err
	}
	answer, err := d.say(user, line)
	if err != nil {
		return err
	}
	if !was {
		return notSeen(answer)
	}
	return d.await(answer, func() (bool, error) {
		is, known := d.onlineNow(name)
		return known && !is, nil
	})
}

// isOnline reports whether name is playing, once it can be known, for a limited time.
func (d *daemon) isOnline(name string) (bool, error) {
	for end := time.Now().Add(d.rosterWait()); ; time.Sleep(10 * d.o.poll) { // each try is in Minecraft's log
		is, known := d.onlineNow(name)
		switch {
		case known:
			return is, nil
		case d.sup.Snapshot().Phase != supervisor.Running:
			return false, supervisor.ErrNotRunning
		case time.Now().After(end) || d.ops.base.Err() != nil:
			return false, api.Fail(http.StatusConflict, "players.online_unknown")
		}
	}
}

func (d *daemon) onlineNow(name string) (is, known bool) {
	run := runOf(d.sup.Snapshot())
	if run == (javaRun{}) {
		return false, false
	}
	ctx, cancel := context.WithTimeout(d.ops.base, cmp.Or(d.o.playersLimit, playersLimit))
	defer cancel()
	names := d.list(ctx, run)
	return slices.ContainsFunc(names, func(n string) bool { return roster.Same(n, name) }), names != nil
}

// tell sends line unless done already, and waits until it is. sent is whether Minecraft may
// have read it, or may still do so.
func (d *daemon) tell(user, line string, done func() (bool, error)) (sent bool, err error) {
	if is, err := done(); is || err != nil {
		return false, err
	}
	answer, err := d.say(user, line)
	if err != nil {
		return errors.Is(err, supervisor.ErrNotReading) && !errors.Is(err, supervisor.ErrNotSent), err
	}
	return true, d.await(answer, done)
}

// say is send to a Minecraft that runs: one that is starting would do it later, once it has
// been said that it failed.
func (d *daemon) say(user, line string) ([]string, error) {
	if d.sup.Snapshot().Phase != supervisor.Running {
		return nil, supervisor.ErrNotRunning
	}
	return d.send(user, line)
}

// send sends line for user, who is in the history as with any other command, and returns
// what Minecraft answered. Cancelling does not reach it: what it did has to be looked at.
func (d *daemon) send(user, line string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d.rosterWait())
	defer cancel()
	if err := d.useConsole(ctx, false); err != nil {
		return nil, err
	}
	defer d.console.RUnlock()
	d.record(user, "command", line)
	return d.askLocked(user, line)
}

// await looks until done, for a limited time or until the service stops. Minecraft may be
// halfway through writing a file, so an error only counts at the end.
func (d *daemon) await(answer []string, done func() (bool, error)) error {
	for end := time.Now().Add(d.rosterWait()); ; time.Sleep(d.o.poll) {
		is, err := done()
		if is {
			return nil
		}
		if time.Now().After(end) || d.ops.base.Err() != nil {
			return cmp.Or(err, notSeen(answer))
		}
	}
}

func (d *daemon) rosterWait() time.Duration { return cmp.Or(d.o.rosterWait, rosterWait) }

// notSeen is the error of a command that did nothing, with what Minecraft answered.
func notSeen(answer []string) error {
	var said []string
	for _, line := range answer {
		if l, ok := mcout.Parse(line); ok {
			line = l.Text
		}
		said = append(said, line)
	}
	text := mods.Clean(strings.Join(said, " "), maxDetail)
	if text == "" {
		return api.Fail(http.StatusBadGateway, "players.no_answer")
	}
	return api.Fail(http.StatusBadGateway, "players.not_seen", text)
}

// The next ones look in the files of Minecraft.

func (d *daemon) isListed(name string, want bool) func() (bool, error) {
	return func() (bool, error) {
		list, err := roster.Whitelist(d.p.ServerDir)
		is := slices.ContainsFunc(list, func(e roster.Entry) bool { return roster.Same(e.Name, name) })
		return is == want && err == nil, d.unreadable(roster.WhitelistFile, err)
	}
}

func (d *daemon) isBanned(name string, want bool) func() (bool, error) {
	return func() (bool, error) {
		list, err := roster.Bans(d.p.ServerDir)
		is := slices.ContainsFunc(list, func(b roster.Ban) bool { return roster.Same(b.Name, name) })
		return is == want && err == nil, d.unreadable(roster.BansFile, err)
	}
}

func (d *daemon) isNoOp(name string) func() (bool, error) {
	return func() (bool, error) {
		_, found, err := d.opOf(name)
		return !found && err == nil, err
	}
}

func (d *daemon) opOf(name string) (op roster.Op, found bool, err error) {
	list, err := roster.Ops(d.p.ServerDir)
	i := slices.IndexFunc(list, func(o roster.Op) bool { return roster.Same(o.Name, name) })
	if i < 0 {
		return roster.Op{}, false, d.unreadable(roster.OpsFile, err)
	}
	return list[i], true, nil
}

// unreadable is err, of reading the list in file, for a person.
func (d *daemon) unreadable(file string, err error) error {
	if err == nil {
		return nil
	}
	return &api.Error{Code: http.StatusConflict, Msgs: []i18n.Message{unreadableList(filepath.Join(d.p.ServerDir, file), err)}}
}
