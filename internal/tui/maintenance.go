// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// closure is who the maintenance lets in, as the service says it.
type closure int

const (
	notClosed closure = iota // there is no maintenance
	closed
	reopened // with /whitelist off
	halfClosed
	halfOpen
)

func (m *model) closure() closure {
	switch {
	case m.st.Maintenance == nil:
		return notClosed
	case present.LeftHalfWay(m.st):
		if slices.ContainsFunc(m.st.Warnings, func(w i18n.Message) bool { return w.Key == "maintenance.left_opening" }) {
			return halfOpen
		}
		return halfClosed
	case m.st.Maintenance.Open:
		return reopened
	}
	return closed
}

// closes and opens are what can be done.
func (c closure) closes() bool { return c == notClosed || c == reopened || c == halfClosed }
func (c closure) opens() bool  { return c != notClosed }

// about is what the answers of the service are for.
type about struct {
	closure
	since int64 // which maintenance; 0 if there is none
}

func (m *model) about() (a about) {
	if a.closure = m.closure(); m.st.Maintenance != nil {
		a.since = m.st.Maintenance.Since.UnixNano()
	}
	return a
}

// inMaintenance is whether its row is shown.
func (m *model) inMaintenance() bool { return m.online() && m.st.Maintenance != nil }

// sinceWhen is when the maintenance began, alone and in words: only the hour if it was today.
func (m *model) sinceWhen() (at, words string) {
	since, now := m.st.Maintenance.Since.Local(), m.now().Local()
	at, key := since.Format("15:04"), "tui.maintenance.since"
	if since.Format(time.DateOnly) != now.Format(time.DateOnly) {
		at, key = since.Format("2006-01-02 15:04"), "tui.maintenance.since_day"
	}
	return at, m.p.T(key, at)
}

// closedFor is the reason of the maintenance, in one row.
func (m *model) closedFor() string { return strings.TrimSpace(plain(oneLine(m.st.Maintenance.Reason))) }

// maintenanceRow is the row under the tabs, w wide at most.
func (m *model) maintenanceRow(w int) (b block) {
	name, key := m.p.T("tui.maintenance"), everywhereKeys.shown(openMenu)
	half := func(state string) (lipgloss.Style, []string) {
		return m.look.yellow, []string{"! " + name + ": " + state + " · " + m.p.T("tui.maintenance.to_go_on", key), "! " + name + ": " + state, "! " + present.Capital(state)}
	}
	var style lipgloss.Style
	var tries []string // from all of it to the least
	switch m.closure() {
	case reopened:
		open, by := m.p.T("tui.maintenance.open"), m.p.T("tui.maintenance.open_by")
		style, tries = m.look.red, []string{"! " + name + ": " + by + " · " + m.p.T("tui.maintenance.to_close", key), "! " + name + ": " + by, "! " + name + ": " + open, "! " + open}
	case halfClosed:
		style, tries = half(m.p.T("tui.maintenance.half_closed"))
	case halfOpen:
		style, tries = half(m.p.T("tui.maintenance.half_open"))
	default:
		at, words := m.sinceWhen()
		since := "◆ " + name + " " + words
		all := since
		if op := m.st.Operation; op == nil || op.Name != "maintenance" { // else the others may still be in
			all += " · " + m.p.T("cli.maintenance_admins")
		}
		style, tries = m.look.yellow, []string{all, since, "◆ " + name + " · " + at, "◆ " + name}
		if why, room := m.closedFor(), w-width(all+" · "); why != "" && room > 1 {
			tries[0] = all + " · " + fit(why, room)
		}
	}
	text := fit(tries[len(tries)-1], w)
	if i := slices.IndexFunc(tries, func(s string) bool { return width(s) <= w }); i >= 0 {
		text = tries[i]
	}
	b.zones = []zone{{text: text, do: seeMaintenance}}
	b.add(style.Render(text))
	return b
}

// maintenanceDialog begins the maintenance, or says how it is and ends it. What it shows is
// what the status says, whoever changes it.
type maintenanceDialog struct {
	now     bool   // the players are not given time
	changed bool   // there is something to agree to that was not shown before
	note    string // what became of what was asked for, if there was nothing to do

	of          about
	seen        string    // likewise: see seenNow; empty to ask again with the next status
	again       time.Time // when to ask again after a failure; zero if there was none
	gen         int       // only the answers to the last questions count
	known       bool      // there are answers
	close, open verdict
	warn        string // the setting: how long before the players are told; empty if not known
	admins      []string
	adminsKnown bool
}

// verdict is what the service says of closing the server, or of opening it.
type verdict struct {
	asks []i18n.Message
	err  error
}

type maintenanceMsg struct {
	d           *maintenanceDialog
	gen         int
	close, open verdict
	warn        string
	admins      []string
	adminsKnown bool
}

func (m *model) openMaintenance() tea.Cmd {
	if m.run != nil && m.run.kind == "maintenance" && !m.run.over {
		return m.open(m.run)
	}
	return m.openMaintenanceWith(&maintenanceDialog{}, "")
}

func (m *model) openMaintenanceWith(d *maintenanceDialog, reason string) tea.Cmd {
	cmd := m.openText(d, reason) // for any text also while there is no field, as it may come
	return tea.Batch(cmd, m.followMaintenance())
}

// followMaintenance asks the service again if the open dialog is about something that is not so
// any more.
func (m *model) followMaintenance() tea.Cmd {
	if m.popup == nil || m.looked < m.settled { // the status is from before what was done
		return nil
	}
	d, ok := m.popup.dialog.(*maintenanceDialog)
	if !ok {
		return nil
	}
	if !m.offer().maintenance {
		d.seen = ""
		return nil
	}
	if seen := m.seenNow(); d.seen != seen || !d.again.IsZero() && !m.now().Before(d.again) {
		d.seen = seen
		return d.ask(m)
	}
	return nil
}

// seenNow changes when the answers of the service may.
func (m *model) seenNow() string {
	playing := ""
	if now := m.players.online(m); now != nil {
		playing = strings.Join(now.Names, " ")
	}
	return strings.Join([]string{fmt.Sprint(m.about()), string(m.phase()), markOf(m.st), playing}, "\x00")
}

func (d *maintenanceDialog) ask(m *model) tea.Cmd {
	now := m.about()
	if d.of != now {
		if d.gen > 0 {
			d.note = "" // it was of what there was
		}
		d.of, d.known = now, false
	}
	d.gen++
	d.again = time.Time{}
	msg, of := maintenanceMsg{d: d, gen: d.gen}, d.of
	b, settings, players := m.maintenance, m.settings.service, m.roster.service
	return m.inService(func(ctx context.Context) tea.Msg {
		plan := func(on bool) verdict {
			p, err := b.MaintenancePlan(ctx, on)
			return verdict{p.Asks, err}
		}
		if of.opens() {
			msg.open = plan(false)
		}
		if !of.closes() {
			return msg
		}
		if msg.close = plan(true); msg.close.err != nil {
			return msg
		}
		if all, err := settings.Settings(ctx); err == nil {
			if i := slices.IndexFunc(all.Items, func(s api.Setting) bool { return s.Key == "server.warn_players" }); i >= 0 {
				msg.warn = all.Items[i].Value
			}
		}
		list, err := players.Players(ctx)
		msg.adminsKnown = err == nil
		for _, p := range list.Players {
			if p.Level > 0 && (p.Online || !list.OnlineKnown) { // else who plays with that name is another account
				msg.admins = append(msg.admins, p.Name)
			}
		}
		return msg
	})
}

func (d *maintenanceDialog) got(m *model, msg maintenanceMsg) {
	if msg.gen != d.gen {
		return
	}
	for _, err := range []error{msg.close.err, msg.open.err} {
		if errors.Is(err, api.ErrMaintenanceAlready) || errors.Is(err, api.ErrMaintenanceNone) {
			d.seen, d.known = "", false // the status is late
			return
		}
	}
	d.known, d.close, d.open = true, msg.close, msg.open
	d.warn, d.admins, d.adminsKnown = msg.warn, msg.admins, msg.adminsKnown
	if msg.close.err != nil || msg.open.err != nil {
		d.again = m.now().Add(m.t.players) // it may not last; not at once, as asking can write in the log of Minecraft
	}
}

func (d *maintenanceDialog) next(*model) dialog { return d }

func (d *maintenanceDialog) sheet(m *model) sheet {
	now, o := m.about(), m.offer()
	c := now.closure
	s := sheet{id: "maintenance", title: m.p.T("tui.maintenance"), buttons: []button{closing(m)}}
	switch {
	case m.looked < m.settled, o.maintenance && (!d.known || d.of != now):
		s.id += " asking"
		s.players = c.closes()
		s.text = []para{{text: m.p.T("tui.word.checking"), style: m.look.dim.Render}, {}}
		return s
	case !o.maintenance:
		_, words, _ := m.state()
		s.text = []para{{text: cmp.Or(o.why, words)}, {}}
		return s
	}
	s.buttons[0].label = m.p.T("tui.button.cancel")
	if d.note != "" {
		s.text = append(s.text, para{mark: m.look.yellow.Render("!"), text: d.note, style: m.look.yellow.Render})
	}
	if c.opens() {
		s.text = append(s.text, m.maintenanceFacts()...)
	}
	ids := []string{s.id, fmt.Sprint(now)}
	if d.changed && len(d.close.asks)+len(d.open.asks) > 0 {
		s.text = append(s.text, para{mark: m.look.yellow.Render("!"), text: sentence(m.p.T("update.plan_changed")), style: m.look.yellow.Render, spare: true})
	}
	if c.closes() {
		ids = append(ids, d.toClose(m, &s, c)...)
	}
	if c.opens() {
		ids = append(ids, d.toOpen(m, &s, c)...)
	}
	s.id = strings.Join(ids, "\x00")
	s.danger = slices.ContainsFunc(s.buttons, func(b button) bool { return b.danger })
	if len(s.buttons) == 1 {
		s.buttons[0].label = m.p.T("tui.button.close")
	}
	return s
}

// maintenanceFacts are how the server is, since when, who closed it and why.
func (m *model) maintenanceFacts() (text []para) {
	red, yellow := m.look.red.Render, m.look.yellow.Render
	switch m.closure() {
	case reopened:
		text = []para{{mark: red("!"), text: m.p.T("tui.maintenance.is_open"), style: red}}
	case halfClosed:
		text = []para{{mark: yellow("!"), text: m.p.T("tui.maintenance.was_half_closed"), style: yellow}}
	case halfOpen:
		text = []para{{mark: yellow("!"), text: m.p.T("tui.maintenance.was_half_open"), style: yellow}}
	}
	_, since := m.sinceWhen()
	since = sentence(since)
	if user := plain(m.st.Maintenance.User); user != "" {
		since = m.p.T("tui.maintenance.by", since, user)
	}
	text = append(text, para{text: since + ".", short: true, last: true})
	if why := m.closedFor(); why != "" {
		text = append(text, para{text: m.p.T("tui.maintenance.reason", why), short: true, last: true})
	}
	return append(text, para{})
}

// toClose adds to s what closing the server does, and its button. It returns what is asked.
func (d *maintenanceDialog) toClose(m *model, s *sheet, c closure) []string {
	if c != notClosed {
		s.text = append(s.text, para{text: m.p.T("tui.maintenance.if_closed")})
	}
	if d.close.err != nil {
		s.refused(m, api.Messages(d.close.err))
		s.text = append(s.text, para{})
		return nil
	}
	if c == notClosed {
		s.text = append(s.text, para{text: m.p.T("tui.maintenance.info"), spare: true})
	}
	s.players = true
	who, known := d.whoLeaves(m)
	s.text = append(append(s.text, spared(who)...), para{})
	s.agree(m, d.close.asks)
	if c == notClosed {
		if box := d.warnBox(m); box != nil {
			s.text = append(s.text, para{box: box}, para{})
		}
		s.field = m.textFieldOf(1)
		s.field.stops, s.field.cleaned = true, "tui.players.reason_cleaned"
		s.text = append(append(s.text, para{text: m.p.T("tui.players.reason")}), m.refusal()...)
	}
	label := map[closure]string{notClosed: "tui.maintenance.close", reopened: "tui.maintenance.close_again", halfClosed: "tui.maintenance.go_on_closing"}[c]
	if len(d.close.asks) > 0 {
		label = "tui.maintenance.close_all"
	}
	s.buttons = append(s.buttons, button{label: m.p.T(label), danger: true, press: func(m *model) tea.Cmd {
		r := api.MaintenanceRequest{On: true, Agreed: len(d.close.asks) > 0}
		if s.field != nil {
			r.Reason, r.Now = strings.TrimSpace(s.field.typed), d.now
		}
		if err := api.CheckReason(r.Reason); err != nil {
			m.popup.refused = sentence(m.explain(err)) + "."
			return nil
		}
		return m.maintain(r)
	}})
	return []string{known, askedFor(d.close.asks)}
}

// toOpen is toClose for the end of the maintenance.
func (d *maintenanceDialog) toOpen(m *model, s *sheet, c closure) []string {
	if c.closes() && (d.open.err != nil || len(d.open.asks) > 0) {
		s.text = append(s.text, para{text: m.p.T("tui.maintenance.if_opened")})
	}
	if d.open.err != nil {
		s.refused(m, api.Messages(d.open.err))
		s.text = append(s.text, para{})
		return nil
	}
	s.agree(m, d.open.asks)
	label := map[closure]string{halfClosed: "tui.maintenance.open_it", halfOpen: "tui.maintenance.go_on_opening"}[c]
	asks := len(d.open.asks) > 0
	if asks {
		s.players, label = true, "tui.maintenance.end_out"
	}
	s.buttons = append(s.buttons, button{label: m.p.T(cmp.Or(label, "tui.maintenance.end")), danger: asks, loses: true, press: func(m *model) tea.Cmd {
		return m.maintain(api.MaintenanceRequest{Agreed: asks})
	}})
	return []string{askedFor(d.open.asks)}
}

// agree adds what has to be agreed to.
func (s *sheet) agree(m *model, asks []i18n.Message) {
	red := m.look.red.Render
	for _, a := range asks {
		s.text = append(s.text, para{mark: red("!"), text: sentence(plain(m.p.M(panel(a)))) + ".", style: red})
	}
	if len(asks) > 0 {
		s.text = append(s.text, para{})
	}
}

func askedFor(asks []i18n.Message) string {
	all := ""
	for _, a := range asks {
		all += a.Key + " " + strings.Join(a.Args, " ") + "\n"
	}
	return all
}

// warnBox chooses between the warning of the setting and none. It is nil if nobody is told.
func (d *maintenanceDialog) warnBox(m *model) *boxField {
	off := m.p.T("tui.maintenance.warn_some")
	before, err := time.ParseDuration(d.warn)
	switch {
	case m.phase() != supervisor.Running, err == nil && before == 0:
		return nil
	case err == nil && before%time.Minute != 0: // inWords leaves the seconds out
		off = m.p.T("tui.maintenance.warn", strconv.Itoa(int(before.Seconds()))+" s")
	case err == nil:
		off = m.p.T("tui.maintenance.warn", m.inWords(before))
	}
	return &boxField{off: off, label: m.p.T("tui.maintenance.now"), marked: d.now, toggle: func() { d.now = !d.now }}
}

// whoLeaves is that of a stop, without the administrators, who stay.
func (d *maintenanceDialog) whoLeaves(m *model) (rows []para, known string) {
	now := m.players.online(m)
	if m.phase() != supervisor.Running || now == nil || now.Online == 0 {
		return m.whoLeaves()
	}
	if now.Names == nil || !d.adminsKnown {
		text := m.p.T("tui.maintenance.others_leave")
		return []para{{text: text}, {text: " ", spare: true}}, text
	}
	names := slices.DeleteFunc(slices.Clone(now.Names), func(name string) bool {
		return slices.ContainsFunc(d.admins, func(admin string) bool { return strings.EqualFold(admin, name) })
	})
	if len(names) == 0 { // as when nobody plays: the focus stays
		return []para{{text: m.p.T("tui.maintenance.nobody_leaves")}, {text: " ", spare: true}}, m.p.T("tui.leaves.unknown")
	}
	return m.leavers(len(names), names)
}

// maintain asks for r, and follows it.
func (m *model) maintain(r api.MaintenanceRequest) tea.Cmd {
	r.ID = api.NewID()
	run, b := &opRun{kind: "maintenance", id: r.ID, closing: r}, m.maintenance
	return m.runOp(run, func(ctx context.Context) error { return b.SetMaintenance(ctx, r, run.on) })
}

// maintained is for the end of what maintain asked for. If there is something new to agree to, or
// there was nothing to do, the dialog comes back with how it is now.
func (m *model) maintained(err error) tea.Cmd {
	run := m.run
	if run == nil || run.kind != "maintenance" {
		return nil
	}
	asks := errors.Is(err, api.ErrMaintenanceAsks)
	nothing := errors.Is(err, api.ErrMaintenanceAlready) || errors.Is(err, api.ErrMaintenanceNone)
	back := m.popupIs(run) || m.popup == nil && asks && !m.writing() && !m.leaving
	switch {
	case (asks || nothing) && back:
		run.over, run.err = true, err
		d := &maintenanceDialog{now: run.closing.Now, changed: asks}
		switch {
		case nothing && run.closing.On:
			d.note = m.p.T("tui.maintenance.was_closed")
		case nothing:
			d.note = m.p.T("tui.maintenance.was_over")
		}
		return m.openMaintenanceWith(d, run.closing.Reason)
	case nothing:
		run.over, run.err = true, err
		return m.good(sentence(m.explain(err)))
	}
	return m.ended(run, err)
}
