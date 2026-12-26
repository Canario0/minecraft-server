// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// operation is a change that was asked for and has not finished. The service does it:
// leaving does not stop it.
type operation struct {
	id      int
	name    string // as in its messages
	service string // its ID there, if it has one
	since   time.Time
}

type doneMsg struct {
	id     int
	killed api.Killed // if it is a kill
	err    error
}

// operate asks the service for something. id is the one that it has there, if it has.
func (m *model) operate(name, id string, do func(context.Context) (api.Killed, error)) tea.Cmd {
	m.opCount++
	op := operation{m.opCount, name, id, m.now()}
	m.ops = append(m.ops, op)
	m.note.text = ""
	ctx := m.ctx
	ask := func() tea.Msg {
		k, err := do(ctx)
		return doneMsg{op.id, k, err}
	}
	return tea.Batch(ask, m.poll())
}

// waiting reports whether there is no answer yet to what was asked with that ID.
func (m *model) waiting(id string) bool {
	return id != "" && slices.ContainsFunc(m.ops, func(op operation) bool { return op.service == id })
}

func (m *model) done(msg doneMsg) tea.Cmd {
	i := slices.IndexFunc(m.ops, func(op operation) bool { return op.id == msg.id })
	if i < 0 {
		return nil
	}
	op := m.ops[i]
	m.ops = slices.Delete(m.ops, i, i+1)
	// A kill, or a stop that takes too long, does not end what goes on.
	if op.name != "kill" && (msg.err == nil || op.name != "stop" && op.name != "restart") {
		m.settled = m.polls + 1
	}
	var say tea.Cmd
	switch f := m.following; {
	case op.name == "start" && msg.err == nil:
		say = m.good(m.p.T("cli.running"))
	case op.name == "start":
		m.fail(msg.err)
	case op.name == "backup", op.name == "restore", op.name == "delete":
		m.deleted = m.deleted || op.name == "delete" && msg.err == nil
		say = m.backups.finish(m, msg.err)
	case op.name == "update", op.name == "upgrade":
		say = m.updates.finish(m, msg.err)
	case op.name == "mods":
		say = m.mods.finish(m, msg.err)
	case op.name == "players":
		say = m.roster.finish(m, msg.err)
	case op.name == "maintenance":
		say = m.maintained(msg.err)
	case op.name == "kill" && f != nil:
		f.killed(m, msg.killed, msg.err)
	case f != nil && f.id == op.service:
		f.answered(m, msg.err)
	} // and if it is not followed, what took its place is
	return tea.Batch(say, m.poll())
}

// note is the result of the last thing that was done. The bad ones stay until something
// else is done, or Esc.
type note struct {
	id        int // only the timer of the last one counts
	text      string
	bad, warn bool
	copied    bool // it is about the clipboard
}

type noteMsg int

func (m *model) good(text string) tea.Cmd { return m.tell(note{text: text}, m.t.note) }

// goodNamed is good for what say says with a name, which is cut so that the rest is seen.
func (m *model) goodNamed(name string, say func(name string) string) tea.Cmd {
	const wrapped = 8 // what a row can lose at its end
	name = plain(name)
	room := max(1, m.height/6) * (m.full() - 2 - wrapped)
	if over := width(say(name)) - room; over > 0 {
		name = fit(name, max(nameShown, width(name)-over))
	}
	return m.good(say(name))
}

// tell shows a note for some time.
func (m *model) tell(n note, d time.Duration) tea.Cmd {
	n.id = m.note.id + 1
	m.note = n
	return tea.Tick(d, func(time.Time) tea.Msg { return noteMsg(n.id) })
}

func (m *model) fail(err error) {
	m.note = note{id: m.note.id + 1, text: m.explain(err), bad: true}
}

// explain says the same as the command line.
func (m *model) explain(err error) string {
	var parts []string
	for _, msg := range api.Messages(err) {
		if msg.Key != "" {
			parts = append(parts, plain(m.p.M(panel(msg))))
		}
	}
	return strings.Join(parts, "; ")
}

// inPanel are the messages that name a command of the CLI, as the panel says them.
var inPanel = map[string]string{
	"mods.backup_made":          "tui.mods.backup_made",
	"maintenance.asks":          "tui.maintenance.asks",
	"maintenance.left_closing":  "tui.maintenance.left_closing",
	"maintenance.left_opening":  "tui.maintenance.left_opening",
	"maintenance.not_closed":    "tui.maintenance.not_closed",
	"maintenance.not_opened":    "tui.maintenance.not_opened",
	"players.admin_still_joins": "tui.players.admin_still_joins",
	"players.may_be_op":         "tui.players.may_be_op",
	"players.may_be_listed":     "tui.players.may_be_listed",
	"players.may_be_pardoned":   "tui.players.may_be_pardoned",
	"players.start_first":       "tui.players.start_first",
	"daemon.not_configured":     "tui.not_configured",
	"daemon.stays_forced":       "tui.stays_forced",
	"daemon.stays_stopped":      "tui.stays_stopped",
	"update.unfinished":         "tui.change_unfinished",
}

// panel is msg as the panel says it, also in the messages it embeds.
func panel(msg i18n.Message) i18n.Message {
	msg.Key = cmp.Or(inPanel[msg.Key], msg.Key)
	msg.Args = slices.Clone(msg.Args)
	for i, a := range msg.Args {
		if inner, ok := i18n.Embedded(a); ok {
			for j := range inner {
				inner[j] = panel(inner[j])
			}
			msg.Args[i] = i18n.Embed(inner...)
		}
	}
	return msg
}

// notices are the rows between the frame and the keys, most at the most.
func (m *model) notices(w, most int) []string {
	var rows []string
	add := func(mark, text string) {
		for i, row := range wrap(text, w-2) {
			if i > 0 {
				mark = " "
			}
			rows = append(rows, mark+" "+row)
		}
	}
	if m.leaving {
		add(m.look.yellow.Render("…"), m.p.T("tui.leaving", alwaysKeys.shown(quit)))
	}
	if len(m.console.queue) > 0 && (m.leaving || m.screen == console) {
		add(m.look.yellow.Render("…"), fit(m.p.T("tui.queue", m.console.waiting()), w-2))
	}
	// The status has been given up, but there is something else to look at.
	if m.screen == console && m.failures > 1 && len(m.console.log.lines) > 0 {
		add(m.look.red.Render("✗"), m.explain(m.err))
	}
	if text := m.note.text; text != "" {
		mark := m.look.green.Render("✓")
		if m.note.bad {
			mark = m.look.red.Render("✗")
		} else if m.note.warn {
			mark = m.look.yellow.Render("!")
		}
		if m.note.copied {
			text += " " + m.notPasted()
		}
		add(mark, text)
	}
	if m.screen == settingsTab {
		if text := m.settings.waiting(m); text != "" {
			add(m.look.yellow.Render("↻"), text)
		}
	}
	going := m.going(w)
	if len(rows) > 0 && most == 1 { // the top says it too
		going = nil
	}
	if most -= len(going); len(rows) > most {
		rows = rows[:most]
		rows[most-1] = fit(rows[most-1], w-2) + " …"
	}
	return append(rows, going...) // the last, so that it is always in the same place
}

// going is the row of what is in progress, if something is.
func (m *model) going(w int) []string {
	a, ok := m.activity()
	switch {
	case !ok:
		return nil
	case m.st.StopOverdue: // it may not move any more; the time is that of the pop-up that forces it
		return []string{m.look.red.Render("!") + " " + fit(m.p.T("tui.state.overdue")+" · "+elapsed(m.now().Sub(m.st.Since)), w-2)}
	}
	return []string{m.spinner() + " " + a.line(w-2)}
}

// lateRestart returns the ID of the restart that waits for Minecraft to stop, if there is
// one.
func (m *model) lateRestart() string {
	if op := m.st.Operation; op != nil && op.Name == "restart" && op.Step == api.StepStopping {
		return op.ID
	}
	return ""
}

// alive reports whether there is a Minecraft to stop, or there may be.
func (m *model) alive() bool {
	return m.phase() != supervisor.Stopped && m.phase() != supervisor.Failed
}
