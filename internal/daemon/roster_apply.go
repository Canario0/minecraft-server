// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"regexp"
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
	plan     api.PlayersPlan
	lists    bool                // the whitelist is on, so an administrator goes in it too; not during maintenance
	closed   bool                // there is maintenance: see changeListed and followAdmin
	opLevel  int                 // what /op should give
	levels   map[string]newLevel // by name: those that only a restart gives
	replaced map[int]bool        // the changes of plan that gave one, until a later deop
	before   lists               // what the plan read
	offline  bool                // the changes of offline accounts wait for the restart
	stopped  bool                // there is no Minecraft, so the files are changed
	now      bool                // as ApplyPlayersRequest.Now
	emit     func(api.Progress)
}

// accountKey is who some changes are for.
type accountKey struct {
	name    string
	offline bool
}

// newLevel is a level that only a restart gives. deposed is whether the same changes took
// away the one that there was.
type newLevel struct {
	level   int
	deposed bool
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
	d.ops.restarting(op, r.Restart) // before looking at Minecraft, so that no force is missed
	phase := d.sup.Snapshot().Phase // while op goes on, nobody starts a Minecraft that is stopped
	job, err := d.planPlayers(r.Changes)
	job.now, job.stopped = r.Now, phase == supervisor.Stopped || phase == supervisor.Failed
	switch {
	case err != nil:
	case !job.stopped && phase != supervisor.Running:
		err = supervisor.ErrNotRunning
	case job.plan.Restart && !r.Restart:
		err = api.ErrNeedsRestart
	case job.stopped:
		err = cmp.Or(d.unfinishedRestore(), d.unfinishedChange())
	}
	d.ops.restarting(op, job.plan.Restart)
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
		case c.Offline && c.Action == api.Kick:
			return refuse("api.bad_request", "offline")
		case c.Reason != "" && c.Action != api.Kick && c.Action != api.Ban:
			return refuse("api.bad_request", "reason")
		}
		if err := checkReason(c.Reason); err != nil {
			return err
		}
	}
	return nil
}

// selector is what Minecraft changes for names, wherever it is in a reason.
var selector = regexp.MustCompile(`@[aeprsn]`)

// checkReason lets through a reason that can be part of a console command.
func checkReason(reason string) error {
	if utf8.RuneCountInString(reason) > maxBanReason || strings.ContainsFunc(reason, invisible) {
		return api.Fail(http.StatusBadRequest, "players.bad_reason", strconv.Itoa(maxBanReason))
	}
	if selector.MatchString(reason) {
		return api.Fail(http.StatusBadRequest, "players.reason_selector")
	}
	return nil
}

// planPlayers follows changes in their order: each one counts on those before it.
func (d *daemon) planPlayers(changes []api.PlayerChange) (playersJob, error) {
	if err := checkPlayerChanges(changes); err != nil {
		return playersJob{}, err
	}
	list, l, err := d.readPlayers()
	if err != nil {
		return playersJob{}, err
	}
	written := map[string]string{} // how each name is, by the name in lower case
	write := func(name string) { written[strings.ToLower(name)] = cmp.Or(written[strings.ToLower(name)], name) }
	for _, p := range list.Players {
		write(p.Name)
	}
	known, _ := roster.Known(d.p.ServerDir)
	for _, e := range known {
		write(e.Name)
	}
	now := map[accountKey]*person{}

	job := playersJob{before: l, lists: list.Whitelist && l.closed == nil, closed: l.closed != nil, opLevel: list.OpLevel, levels: map[string]newLevel{}, replaced: map[int]bool{}}
	plan := &job.plan
	plan.Changes, plan.Warnings = []api.PlayerChange{}, list.Problems
	running := d.sup.Snapshot().PID != 0
	last := map[accountKey]api.PlayerChange{}
	deposed := map[string]bool{}     // by these changes
	replaced := map[[2]string]bool{} // files and names where these changes put the offline account instead
	var removed []*person
	aboutList := false
	for _, c := range changes {
		if c.Offline && !list.Offline && gives(c.Action) { // those of before can be taken out
			return playersJob{}, api.Fail(http.StatusConflict, "players.not_offline")
		}
		if !c.Offline { // there each spelling is an account
			switch others := l.offlineIn(c.Name, c.Action); {
			case slices.Contains(others, c.Name):
			case len(others) > 0: // it is not guessed who
				return playersJob{}, api.Fail(http.StatusConflict, "players.other_capitals", c.Name, strings.Join(others, ", "))
			default:
				write(c.Name)
				c.Name = written[strings.ToLower(c.Name)]
			}
		}
		if !c.Offline && !gives(c.Action) && replaced[[2]string{listOf(c.Action), c.Name}] {
			continue // the other one has gone already
		}
		c.Reason = strings.TrimSpace(c.Reason)
		who := accountKey{c.Name, c.Offline}
		if last[who] == c {
			continue
		}
		last[who] = c
		was := l.personOf(c)
		p := now[who]
		if p == nil {
			copied := was
			p, now[who] = &copied, &copied
		}
		aboutList = aboutList || c.Action == api.WhitelistAdd || c.Action == api.WhitelistRemove
		if c.Action == api.WhitelistRemove && !slices.Contains(removed, p) {
			removed = append(removed, p)
		}
		sure := was.known || !running && was.found // of who it is
		if c.Offline && running && listOf(c.Action) == roster.WhitelistFile && !job.saves(c) {
			sure = false // Minecraft may not have read the file
		}
		leaves := c.Action == api.WhitelistRemove || c.Action == api.Deop
		if sure && l.failed[listOf(c.Action)] == nil && alreadySo(*p, c) && !(leaves && l.leftBehind(c)) { // else applying it says how it is
			if alreadySo(was, c) && !slices.Contains(plan.Same, c.Name) {
				plan.Same = append(plan.Same, c.Name)
			}
			continue
		}
		byCommand := false
		switch {
		case c.Offline:
			level := c.Action == api.Op && (was.op || c.Level != 0 && c.Level != list.OpLevel)
			byCommand = running && listOf(c.Action) != roster.WhitelistFile && !level && l.joined(c.Name)
			job.offline = job.offline || running && listOf(c.Action) != roster.WhitelistFile && !byCommand
		case c.Action == api.Deop:
			if _, waits := job.levels[c.Name]; waits {
				delete(job.levels, c.Name)
				for i, before := range plan.Changes {
					if before.Action == api.Op && before.Name == c.Name {
						job.replaced[i] = true
					}
				}
			}
			deposed[c.Name] = true
		case running && c.Action == api.Op && c.Level != 0 && (p.op || c.Level != job.opLevel):
			job.levels[c.Name] = newLevel{c.Level, deposed[c.Name]}
		}
		if running && !c.Offline && !job.saves(c) && has(was, c.Action) && l.othersKeep(c.Name, c.Action) {
			plan.Warnings = append(plan.Warnings, i18n.Message{Key: "players.other_stays", Args: []string{c.Name}})
		}
		if c.Action == api.WhitelistAdd || c.Action == api.Op { // a ban leaves the other one
			inPlace := c.Offline && !byCommand
			if c.Action == api.Op {
				replaced[[2]string{roster.OpsFile, c.Name}] = inPlace
			}
			if !p.Listed && (c.Action == api.WhitelistAdd || job.lists) || !c.Offline {
				replaced[[2]string{roster.WhitelistFile, c.Name}] = inPlace
			}
		}
		plan.Changes = append(plan.Changes, c)
		job.follow(p, c)
	}
	plan.Restart = len(job.levels) > 0 || job.offline
	if aboutList && job.closed {
		plan.Warnings = append(plan.Warnings, i18n.Message{Key: "players.after_maintenance"})
	}
	if aboutList && !list.Whitelist && l.failed[propertiesFile] == nil {
		plan.Warnings = append(plan.Warnings, i18n.Message{Key: "players.whitelist_off"})
	}
	for _, p := range removed {
		if p.op && !p.Listed {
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
func alreadySo(p person, c api.PlayerChange) bool {
	switch c.Action {
	case api.WhitelistAdd:
		return p.Listed
	case api.WhitelistRemove:
		return !p.inWhitelist
	case api.Op:
		return p.op && (c.Level == 0 || c.Level == p.Level)
	case api.Deop:
		return !p.inOps
	case api.Ban:
		return p.Banned && !p.ends
	case api.Pardon:
		return !p.inBans
	}
	return false
}

// gives is whether action gives something, or a ban, and does not take it away.
func gives(action string) bool {
	return action == api.WhitelistAdd || action == api.Op || action == api.Ban
}

// has reports whether the account of p has what action takes away, whatever others with their
// name have.
func has(p person, action string) bool {
	switch action {
	case api.WhitelistRemove:
		return p.Listed
	case api.Deop:
		return p.op
	case api.Pardon:
		return p.Banned
	}
	return false
}

// follow leaves p as it is after c.
func (job playersJob) follow(p *person, c api.PlayerChange) {
	switch c.Action {
	case api.WhitelistAdd, api.WhitelistRemove:
		p.Listed = c.Action == api.WhitelistAdd
		p.inWhitelist = p.Listed
	case api.Op:
		p.op, p.inOps, p.Level = true, true, cmp.Or(c.Level, job.opLevel)
		p.Listed, p.inWhitelist = p.Listed || job.lists, p.inWhitelist || job.lists
	case api.Deop:
		p.op, p.inOps, p.Level = false, false, 0
	case api.Ban, api.Pardon:
		p.Banned = c.Action == api.Ban
		p.inBans, p.ends = p.Banned, false
	}
}

// playersReport tells how some changes go.
type playersReport struct {
	emit   func(api.Progress)
	last   api.Progress // not told yet: it ends the operation if nobody fails
	failed []i18n.Message
}

func (r *playersReport) did(key string, args ...string) {
	r.tellLast()
	r.last.Step = i18n.Message{Key: key, Args: args}
}

func (r *playersReport) tellLast() {
	if r.last.Step.Key != "" {
		r.emit(r.last)
	}
	r.last = api.Progress{}
}

func (r *playersReport) fail(name string, err error) {
	r.failed = append(r.failed, i18n.Message{Key: "players.failed", Args: []string{name, i18n.Embed(api.Messages(err)...)}})
}

// changePlayers does the changes of job, and returns the last thing done. Who fails does
// not prevent the others. It can be cancelled between two changes, and while the players
// are warned of a restart.
func (d *daemon) changePlayers(op *operation, user string, job playersJob, emit func(api.Progress)) (api.Progress, error) {
	report := &playersReport{emit: emit}
	job.emit = emit
	if len(job.plan.Same) > 0 {
		report.did("players.same", strings.Join(job.plan.Same, ", "))
	}
	if err := d.changeEach(op, user, job, report); err != nil {
		report.tellLast()
		if len(report.failed) > 0 { // err does not say it
			lost := i18n.Message{Key: "players.not_done", Args: []string{i18n.Embed(report.failed...)}}
			d.log.Print(i18n.New("en").M(lost))
			emit(api.Progress{Warning: lost})
		}
		return api.Progress{}, err
	}
	if len(report.failed) > 0 {
		report.tellLast()
		return api.Progress{}, &api.Error{Code: http.StatusConflict, Msgs: report.failed}
	}
	return report.last, nil
}

// changeEach does the changes of job and, if they need it, the restart. It fails only if op
// ends before its time or Minecraft does not start again: who fails is in report.
func (d *daemon) changeEach(op *operation, user string, job playersJob, report *playersReport) error {
	change := d.changePlayer
	if job.stopped {
		change = d.changeStopped
	}
	accounts := map[string]roster.Entry{} // of those whose level waits for the restart
	for i, c := range job.plan.Changes {
		err := op.ctx.Err()
		if i == len(job.plan.Changes)-1 && !job.plan.Restart {
			err = d.ops.commit(op)
		}
		if err != nil {
			return err
		}
		_, waits := job.levels[c.Name]
		later := c.Offline && job.offline || !c.Offline && (job.replaced[i] || waits && c.Action == api.Op)
		switch {
		case job.saves(c):
			err = d.changeListed(user, job, c, report.did)
		case c.Offline && job.offline: // all of them, in their order
		case c.Offline && !job.stopped && listOf(c.Action) != roster.WhitelistFile && !d.lists().joined(c.Name): // not since the plan
			err = api.ErrNeedsRestart
		case c.Offline && !job.stopped && listOf(c.Action) != roster.WhitelistFile: // they have joined
			c.Offline = false
			err = change(user, job, c, report.did)
		case c.Offline:
			err = d.changeOffline(user, job, c, report.did)
		case job.replaced[i]:
			err = d.listAdmin(user, job, c.Name, report.did) // the later changes count on it
		case waits && c.Action == api.Op:
			var e roster.Entry
			if e, err = d.beforeLevel(user, job, c.Name, report.did); err == nil {
				accounts[c.Name] = e
			}
		default:
			err = change(user, job, c, report.did)
		}
		if err == nil && !later {
			err = d.followAdmin(user, job, c)
		}
		if err != nil {
			report.fail(c.Name, err)
		}
	}
	if !job.plan.Restart {
		return nil
	}
	return d.giveLevels(op, user, job, accounts, report)
}

// changePlayer does c, whose name and reason have been checked, and tells did.
func (d *daemon) changePlayer(user string, job playersJob, c api.PlayerChange, did func(key string, args ...string)) error {
	if job.closed && listOf(c.Action) == roster.OpsFile {
		if err := d.admit(user); err != nil { // see findAccount: a /deop does the same
			return err
		}
	}
	var err error
	switch c.Action {
	case api.Op:
		return d.makeOp(user, job, c, did)
	case api.Kick:
		err = d.kick(user, c.Name, commandOf(c))
	case api.Ban:
		err = d.ban(user, c)
	default:
		_, err = d.tell(user, c, done(c))
	}
	if err == nil {
		did("players.did_"+c.Action, c.Name)
	}
	return err
}

// ban bans for ever. Minecraft leaves a ban with an end as it is, so that one goes first.
func (d *daemon) ban(user string, c api.PlayerChange) error {
	was, err := d.personIn(roster.BansFile, c.Name)
	if err == nil && !was.known { // this may be enough, and says who it is
		if _, err = d.tell(user, c, func(p person) bool { return p.Banned || p.ends }); err == nil {
			was, err = d.personIn(roster.BansFile, c.Name)
		}
		if err == nil && alreadySo(was, c) {
			return nil
		}
	}
	if err != nil {
		return err
	}
	pardoned := false
	if was.ends {
		_, err = d.say(user, "pardon "+c.Name)
		pardoned = was.Banned && mayBeRead(err)
	}
	if err == nil {
		_, err = d.tell(user, c, done(c))
	}
	if err != nil && pardoned {
		return api.Fail(http.StatusBadGateway, "players.may_be_pardoned", i18n.Embed(api.Messages(err)...))
	}
	return err
}

// commandOf is the console command that does c, without the level.
func commandOf(c api.PlayerChange) string {
	verb := strings.ReplaceAll(c.Action, "_", " ")
	return strings.TrimSpace(verb + " " + c.Name + " " + c.Reason)
}

// done is alreadySo of c.
func done(c api.PlayerChange) func(person) bool {
	return func(p person) bool { return alreadySo(p, c) }
}

// makeOp never leaves anybody with a level higher than the one asked for: Minecraft may
// hold another op-permission-level than the one that is known here.
func (d *daemon) makeOp(user string, job playersJob, c api.PlayerChange, did func(key string, args ...string)) error {
	level := 0
	isOp := func(p person) bool {
		level = p.Level
		return p.op
	}
	switch p, err := d.personIn(roster.OpsFile, c.Name); {
	case err != nil:
		return err
	case p.op && c.Level != 0 && c.Level != p.Level, // made one meanwhile
		!p.op && c.Level != 0 && c.Level != job.opLevel: // Minecraft was not there for the plan
		return api.ErrNeedsRestart
	}
	if err := d.listAdmin(user, job, c.Name, did); err != nil {
		return err
	}
	before := d.lists()
	if err := d.unreadable(roster.OpsFile, before.failed[roster.OpsFile]); err != nil {
		return err
	}
	sent, err := d.tell(user, c, isOp)
	if err != nil && sent && !before.without(before.opEntries(), c.Name) { // a /deop could take away what they had
		return api.Fail(http.StatusBadGateway, "players.may_be_op", i18n.Embed(api.Messages(err)...))
	}
	if err != nil && sent {
		return d.undoLate(user, "deop "+c.Name, d.isNoOp(c.Name), "players.may_be_op", err)
	}
	if err != nil {
		return err
	}
	already := !sent || before.isOp(d.lists().account(c.Name)) // which /op leaves as it is
	if already && c.Level != 0 && level != c.Level {
		return api.ErrNeedsRestart
	}
	if !already && (level > job.opLevel || c.Level != 0 && level != c.Level) {
		return d.takeBack(user, c.Name, level, job.opLevel)
	}
	did("players.did_"+api.Op, c.Name, strconv.Itoa(level))
	return nil
}

// listAdmin puts who is going to be an administrator in the whitelist, if it is on: before,
// or an enforced one would kick them.
func (d *daemon) listAdmin(user string, job playersJob, name string, did func(key string, args ...string)) error {
	if !job.lists {
		return nil
	}
	sent, err := d.tell(user, api.PlayerChange{Name: name, Action: api.WhitelistAdd}, listed)
	if sent && err == nil {
		did("players.did_"+api.WhitelistAdd, name)
	}
	return err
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

// undoLate sends line, which undoes a command that was not seen, because of err: Minecraft
// may still do it, and it does what it is told in order. If the service stops, it has to be
// undone before Minecraft is told to stop, or it may end between the two. key is the error
// when it may not be undone.
func (d *daemon) undoLate(user, line string, undone func() (bool, error), key string, err error) error {
	output, leave := d.sup.Subscribe()
	defer leave()
	_, unsent := d.send(user, line)
	now := d.sup.Snapshot()
	if unsent != nil || now.Closing || d.ops.base.Err() != nil && !d.sawUndone(output, undone) {
		return api.Fail(http.StatusBadGateway, key, i18n.Embed(api.Messages(err)...))
	}
	return err
}

// sawUndone waits until Minecraft has answered and undone says so, for less than shutdown
// waits.
func (d *daemon) sawUndone(output <-chan string, undone func() (bool, error)) bool {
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
			if is, _ := undone(); is {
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
	names, _ := d.whoPlays()
	switch {
	case names != nil:
		return slices.ContainsFunc(names, func(n string) bool { return roster.Same(n, name) }), nil
	case d.sup.Snapshot().Phase != supervisor.Running:
		return false, supervisor.ErrNotRunning
	}
	return false, api.Fail(http.StatusConflict, "players.online_unknown")
}

func (d *daemon) onlineNow(name string) (is, known bool) {
	names, _ := d.namesNow()
	return slices.ContainsFunc(names, func(n string) bool { return roster.Same(n, name) }), names != nil
}

// whoPlays is namesNow, once Minecraft answers, for a limited time.
func (d *daemon) whoPlays() (names []string, answered bool) {
	for end := time.Now().Add(d.rosterWait()); ; time.Sleep(10 * d.o.poll) { // each try is in Minecraft's log
		names, answered = d.namesNow()
		if answered || d.sup.Snapshot().Phase != supervisor.Running || time.Now().After(end) || d.ops.base.Err() != nil {
			return names, answered
		}
	}
}

// namesNow is list for the Minecraft of now.
func (d *daemon) namesNow() (names []string, answered bool) {
	run := runOf(d.sup.Snapshot())
	if run == (javaRun{}) {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(d.ops.base, cmp.Or(d.o.playersLimit, playersLimit))
	defer cancel()
	return d.list(ctx, run)
}

// tell sends c unless it is so already, and waits until it is. sent is whether Minecraft may
// have read it, or may still do so. What was so of who the lists have with that name only
// counts once Minecraft, which looks for the account, has said that it is them.
func (d *daemon) tell(user string, c api.PlayerChange, so func(person) bool) (sent bool, err error) {
	file := listOf(c.Action)
	l := d.lists().inGame()
	was, err := l.person(c.Name), d.unreadable(file, l.failed[file])
	if err != nil {
		return false, err
	}
	before, had := so(was), was.known && has(was, c.Action)
	if before && was.known {
		return false, nil
	}
	if was.known && !before && !had && !gives(c.Action) {
		if has(l.personOf(api.PlayerChange{Name: c.Name, Offline: true}), c.Action) {
			return false, api.Fail(http.StatusConflict, "players.offline_has")
		}
		return false, api.Fail(http.StatusConflict, "players.other_has")
	}
	answer, err := d.say(user, commandOf(c))
	if err != nil {
		return mayBeRead(err), err
	}
	return true, d.await(answer, func() (bool, error) {
		p, err := d.personIn(file, c.Name)
		return err == nil && (so(p) && (p.known || !before) || had && !has(p, c.Action)), err
	})
}

// mayBeRead reports whether Minecraft may have read a line, or still do so, from the error
// of sending it.
func mayBeRead(err error) bool {
	return err == nil || errors.Is(err, supervisor.ErrNotReading) && !errors.Is(err, supervisor.ErrNotSent)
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

// The next ones are of the account alone, not of others that are in the file with its name.

func listed(p person) bool   { return p.Listed }
func unlisted(p person) bool { return !p.Listed }

func (d *daemon) isUnlisted(name string) func() (bool, error) {
	return func() (bool, error) {
		p, err := d.personIn(roster.WhitelistFile, name)
		return err == nil && unlisted(p), err
	}
}

func (d *daemon) isNoOp(name string) func() (bool, error) {
	return func() (bool, error) {
		p, err := d.personIn(roster.OpsFile, name)
		return err == nil && !p.op, err
	}
}

// unreadable is err, of reading the list in file, for a person.
func (d *daemon) unreadable(file string, err error) error {
	if err == nil {
		return nil
	}
	return &api.Error{Code: http.StatusConflict, Msgs: []i18n.Message{d.unreadableList(file, err)}}
}
