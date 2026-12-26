// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// playersAsk is the changes to apply, as they are asked for.
type playersAsk struct{ changes []api.PlayerChange }

// free is whether the service could do something now: it does one thing at a time.
func (s *playersScreen) free(m *model) bool {
	return m.st.Operation == nil && (m.run == nil || m.run.over)
}

// planMarks asks what applying the changes marked would do. shown is whether something else was
// shown before.
func (s *playersScreen) planMarks(m *model, shown bool) tea.Cmd {
	return m.plan(&planning{players: &playersAsk{slices.Clone(s.changes)}, changed: shown})
}

// gotPlayers becomes the window that asks for the changes, or the one that says why they cannot
// be asked for.
func (p *planning) gotPlayers(m *model, msg plannedMsg) {
	if msg.err != nil {
		p.then = &blocked{title: m.p.T("tui.players.apply_title"), problems: api.Messages(msg.err), again: p}
		return
	}
	p.then = &playersDialog{ask: p.players, plan: msg.players, changed: p.changed}
}

// playersDialog asks before the changes are applied: what is agreed to is its plan.
type playersDialog struct {
	ask     *playersAsk
	plan    api.PlayersPlan
	changed bool // it is not the plan that was shown before
}

func (d *playersDialog) next(m *model) dialog { return whileKnown(m, d) }

func (d *playersDialog) sheet(m *model) sheet {
	s, yellow := sheet{title: m.p.T("tui.players.apply_title")}, m.look.yellow.Render
	if d.changed {
		s.text = append(s.text, para{mark: yellow("!"), text: sentence(m.p.T("update.plan_changed")), style: yellow, short: true})
	}
	ban, changes, after := false, make([]string, len(d.plan.Changes)), &s.text
	for i, c := range d.plan.Changes {
		changes[i] = m.roster.inPlan(m, d.plan, c)
		ban = ban || c.Action == api.Ban
	}
	listed := len(d.plan.Warnings) > fewWarnings
	if listed || len(changes) > fewRows { // Enter on one never acts: it only goes to the harmless button
		rows := changes
		if listed {
			for _, w := range d.plan.Warnings {
				rows = append(rows, "! "+m.aboutPlayer(w))
			}
			s.text = append(s.text, para{mark: yellow("!"), text: m.p.T("tui.players.more_warnings", strconv.Itoa(len(d.plan.Warnings))), style: yellow, short: true})
		}
		s.listOf(m, rows, m.p.T("tui.popup.to_cancel"), func(m *model, _ int) tea.Cmd { m.popup.focus = 0; return nil })
		after = &s.under
	} else {
		for _, c := range changes {
			s.text = append(s.text, para{mark: "·", text: c, short: true})
		}
	}
	add := func(p ...para) { *after = append(*after, p...) }
	if len(d.plan.Same) > 0 {
		add(para{text: m.p.T("tui.players.dropped", plain(strings.Join(d.plan.Same, ", "))), style: m.look.dim.Render, short: true})
	}
	if !listed {
		for _, w := range d.plan.Warnings {
			add(para{mark: yellow("!"), text: m.aboutPlayer(w), style: yellow, short: true})
		}
	}
	others := d.throwsOthers(m)
	if others {
		add(para{mark: yellow("!"), text: m.p.T("tui.players.enforced"), style: yellow})
	}
	known := ""
	if d.plan.Restart {
		var who []para
		who, known = m.whoLeaves()
		s.players = true
		add(para{text: m.p.T("tui.players.restarts"), short: true})
		add(spared(who)...)
	}
	s.id, s.danger = "players\x00"+strconv.FormatBool(others)+known, d.plan.Restart || ban || others
	add(para{})
	s.buttons = []button{{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }}}
	if len(d.plan.Changes) == 0 {
		s.buttons = []button{closing(m)}
		return s
	}
	s.buttons = append(s.buttons, button{label: m.p.T("tui.update.yes"), danger: s.danger, press: func(m *model) tea.Cmd { return m.roster.apply(m, d.plan) }})
	return s
}

// throwsOthers is whether Minecraft may disconnect somebody that the changes do not name: with
// the whitelist enforced, it looks at who plays after these ones.
func (d *playersDialog) throwsOthers(m *model) bool {
	l := &m.roster.list
	return l.Whitelist && l.Enforced && m.phase() == supervisor.Running &&
		slices.ContainsFunc(d.plan.Changes, func(c api.PlayerChange) bool { return c.Action == api.WhitelistRemove || c.Action == api.Deop })
}

// The most changes, or reasons, and the most warnings that are said one under another.
const fewRows, fewWarnings = 4, 2

// listOf puts all in a list, and the one with the focus whole under it if a row cuts it.
func (s *sheet) listOf(m *model, all []string, accept string, enter func(*model, int) tea.Cmd) {
	s.list = &pickList{accept: accept, enter: enter}
	for _, text := range all {
		s.list.rows = append(s.list.rows, pickRow{text: text})
	}
	w := s.across(m.width)
	if text := all[min(m.popupItem(), len(all)-1)]; width(text) > w-2*popupSide(w)-4 {
		s.under = append(s.under, para{text: text})
	}
}

// inPlan is a change of plan, with the access that a level gives too if no other change says it.
func (s *playersScreen) inPlan(m *model, plan api.PlayersPlan, c api.PlayerChange) string {
	what := saidMark(m, c)
	if kindOf(c.Action) == kindAccess { // what is done, and not how it leaves them, as in the rows
		what = m.p.T("tui.players.plan_" + c.Action)
	}
	text := plain(c.Name) + ": " + what + ofAccount(c)
	access := slices.ContainsFunc(plan.Changes, func(o api.PlayerChange) bool {
		return kindOf(o.Action) == kindAccess && strings.EqualFold(o.Name, c.Name)
	})
	if c.Action == api.Op && present.OpGivesAccess(s.list) && !s.person(s.accountOf(c)).Listed && !access {
		return m.p.T("tui.players.and_access", text)
	}
	return text
}

// apply does what plan says and nothing else, and follows it.
func (s *playersScreen) apply(m *model, plan api.PlayersPlan) tea.Cmd {
	run, b := &opRun{kind: "players", id: api.NewID(), players: plan.Changes}, s.service
	s.failed, s.applying, s.button = nil, run, 0
	req := api.ApplyPlayersRequest{ID: run.id, Changes: plan.Changes, Restart: plan.Restart}
	return m.runOp(run, func(ctx context.Context) error { return b.ApplyPlayers(ctx, req, run.on) })
}

// canKick is whether p can be disconnected now.
func (s *playersScreen) canKick(m *model, p api.Player) bool {
	return p.Online && m.phase() == supervisor.Running && s.free(m)
}

// kick disconnects name now. A note says how it went.
func (s *playersScreen) kick(m *model, name, reason string) tea.Cmd {
	m.close()
	run, b := &opRun{kind: "players", kick: true, id: api.NewID(), since: m.now()}, s.service
	m.run = run
	req := api.ApplyPlayersRequest{ID: run.id, Changes: []api.PlayerChange{{Name: name, Action: api.Kick, Reason: reason}}}
	return m.operate(run.kind, run.id, func(ctx context.Context) (api.Killed, error) { return api.Killed{}, b.ApplyPlayers(ctx, req, run.on) })
}

// finish is for the end of what was asked for from here. What is still to be done is what the
// list says, so it is read again: see keepInStep.
func (s *playersScreen) finish(m *model, err error) tea.Cmd {
	run := m.run
	if run == nil || run.kind != "players" {
		return nil
	}
	seen := m.popupIs(run)
	run.over, run.err = true, err
	failed := run.notDone()
	if !run.kick {
		s.failed = failed
	}
	var open tea.Cmd
	if m.popup == nil && !m.writing() && !m.leaving && (len(failed) > 0 || err != nil && api.First(err).Key != "daemon.cancelled") {
		open = m.open(run) // a note may not have room for it, but it takes no keys
	}
	say := tea.Batch(open, m.ended(run, err))
	if seen && errors.Is(err, api.ErrNeedsRestart) { // the new plan is shown, and asked for
		say = s.planMarks(m, true)
	}
	return tea.Batch(say, s.reload(m))
}

// askAgain is for a list that has changed since was: if the open pop-up asks for changes that
// are not the same any more, it asks for those that there are.
func (s *playersScreen) askAgain(m *model, was api.PlayerList) tea.Cmd {
	if m.popup == nil {
		return nil
	}
	var ask *playersAsk
	shown := true
	switch d := m.popup.dialog.(type) {
	case *playersDialog:
		ask = d.ask
	case *planning:
		ask, shown = d.players, d.changed
	}
	if ask == nil || !s.differs(was, ask.changes) {
		return nil
	}
	if len(s.changes) == 0 {
		m.close()
		return nil
	}
	return s.planMarks(m, shown)
}

// differs is whether changes are not the ones marked, or are about people who were not so in was.
func (s *playersScreen) differs(was api.PlayerList, changes []api.PlayerChange) bool {
	before := playersScreen{list: was, offlines: s.offlines}
	return was.Whitelist != s.list.Whitelist || was.Enforced != s.list.Enforced || !slices.Equal(changes, s.changes) ||
		slices.ContainsFunc(changes, func(c api.PlayerChange) bool {
			old, now := before.person(s.accountOf(c)), s.person(s.accountOf(c))
			old.Online = now.Online // who plays does not matter
			return old != now
		})
}

// aboutPlayer is msg as a sentence, but if it begins with a name, which is as it is.
func (m *model) aboutPlayer(msg i18n.Message) string {
	text := plain(m.p.M(panel(msg)))
	if len(msg.Args) > 0 && strings.HasPrefix(text, plain(msg.Args[0])) {
		return text
	}
	return sentence(text)
}

// notDone are the changes that failed, each with why, however it ended.
func (r *opRun) notDone() (all []i18n.Message) {
	for _, msg := range api.Messages(r.err) {
		if msg.Key == "players.failed" {
			all = append(all, msg)
		}
	}
	for _, w := range r.warnings {
		if w.Key == "players.not_done" && len(w.Args) == 1 {
			failed, _ := i18n.Embedded(w.Args[0])
			all = append(all, failed...)
		}
	}
	return all
}

// failedSheet says how it ended when much failed: each reason can be seen whole.
func (r *opRun) failedSheet(m *model, failed []i18n.Message) sheet {
	e := r.ending(m)
	s := sheet{id: "failed", title: e.title, buttons: []button{closing(m)}}
	if !e.danger {
		s.text = []para{{text: m.p.T("tui.players.cancelled")}}
	}
	for _, msg := range api.Messages(r.err) {
		if msg.Key != "players.failed" && msg.Key != "daemon.cancelled" {
			s.text = append(s.text, para{mark: m.look.red.Render("✗"), text: m.aboutPlayer(msg), short: true})
		}
	}
	for _, w := range r.warnings {
		if w.Key != "players.not_done" {
			s.text = append(s.text, para{mark: m.look.yellow.Render("!"), text: m.aboutPlayer(w), short: true})
		}
	}
	s.reasons(m, failed)
	return s
}

// reasons says how many changes failed, and why in a list.
func (s *sheet) reasons(m *model, failed []i18n.Message) {
	s.text = append(s.text, para{mark: m.look.red.Render("✗"), text: m.p.T("tui.players.failed", strconv.Itoa(len(failed)))})
	said := make([]string, len(failed))
	for i, f := range failed {
		said[i] = m.aboutPlayer(f)
	}
	s.listOf(m, said, m.p.T("tui.button.close"), func(m *model, _ int) tea.Cmd { m.close(); return nil })
	s.under = append(s.under, para{})
}

// whyNot are the reasons that the tab has no room for.
type whyNot struct{}

func (d whyNot) next(m *model) dialog {
	if len(m.roster.failed) == 0 {
		return nil
	}
	return d
}

func (whyNot) sheet(m *model) sheet {
	s := sheet{id: "why not", title: m.p.T("tui.players.not_done"), buttons: []button{closing(m)}}
	s.reasons(m, m.roster.failed)
	return s
}

// didText is what was done, or how many of the changes asked for if it is much.
func (r *opRun) didText(m *model) string {
	if len(r.did) > fewRows {
		if slices.ContainsFunc(r.did, func(step i18n.Message) bool { return step.Key == "players.same" }) { // it does not say which
			return m.p.T("tui.players.did_all")
		}
		return m.p.T("tui.players.did", strconv.Itoa(len(r.players)))
	}
	said := make([]string, len(r.did))
	for i, step := range r.did {
		said[i] = m.aboutPlayer(step)
	}
	return strings.Join(said, ". ")
}
