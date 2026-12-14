package tui

import (
	"context"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// operation is a change that was asked for and has not finished. The service does it:
// leaving does not stop it.
type operation struct {
	id    int
	name  string // as in its messages
	since time.Time
}

type doneMsg struct {
	id  int
	err error
}

var (
	doing = map[string]string{"start": "cli.starting", "stop": "cli.stopping", "restart": "cli.restarting", "kill": "cli.forcing"}
	did   = map[string]string{"start": "cli.running", "stop": "cli.stopped", "restart": "cli.running", "kill": "tui.forced"}
)

func (m *model) operate(name string) tea.Cmd {
	do := map[string]func(context.Context) error{"start": m.b.Start, "stop": m.b.Stop, "restart": m.b.Restart, "kill": m.b.Kill}[name]
	m.opCount++
	op := operation{m.opCount, name, m.now()}
	m.ops = append(m.ops, op)
	m.note.text = ""
	ctx := m.ctx
	return tea.Batch(func() tea.Msg { return doneMsg{op.id, do(ctx)} }, m.poll())
}

func (m *model) done(msg doneMsg) tea.Cmd {
	i := slices.IndexFunc(m.ops, func(op operation) bool { return op.id == msg.id })
	if i < 0 {
		return nil
	}
	op := m.ops[i]
	m.ops = slices.Delete(m.ops, i, i+1)
	var say tea.Cmd
	if msg.err != nil {
		m.fail(msg.err)
	} else {
		say = m.good(m.p.T(did[op.name]))
	}
	return tea.Batch(say, m.poll())
}

// note is the result of the last thing that was done. The bad ones stay until something
// else is done, or Esc.
type note struct {
	id   int // only the timer of the last one counts
	text string
	bad  bool
}

type noteMsg int

func (m *model) good(text string) tea.Cmd {
	m.note = note{id: m.note.id + 1, text: text}
	id := m.note.id
	return tea.Tick(m.t.note, func(time.Time) tea.Msg { return noteMsg(id) })
}

func (m *model) fail(err error) {
	m.note = note{id: m.note.id + 1, text: m.explain(err), bad: true}
}

// explain says the same as the command line, except where there is a key for it here.
func (m *model) explain(err error) string {
	var parts []string
	for _, msg := range api.Messages(err) {
		text := m.p.M(msg)
		if msg.Key == "supervisor.stop_timeout" {
			text = m.p.T("tui.stop_timeout")
		}
		parts = append(parts, plain(text))
	}
	return strings.Join(parts, "; ")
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
	// The status has been given up, but there is something else to look at.
	if m.screen == console && m.failures > 1 && len(m.console.log.lines) > 0 {
		add(m.look.red.Render("✗"), m.explain(m.err))
	}
	if m.note.text != "" && m.note.bad {
		add(m.look.red.Render("✗"), m.note.text)
	} else if m.note.text != "" {
		add(m.look.green.Render("✓"), m.note.text)
	}
	if len(m.ops) > 0 {
		op := m.ops[0]
		add(m.look.yellow.Render("…"), m.p.T(doing[op.name])+" · "+present.Duration(m.now().Sub(op.since), " "))
	}
	if len(rows) > most {
		rows = rows[:most]
		rows[most-1] = fit(rows[most-1], w-2) + " …"
	}
	return rows
}

// question is a confirmation that is being asked.
type question struct {
	kind action
	at   time.Time // when it was asked
}

// questionNames are those of their texts.
var questionNames = map[action]string{askStop: "stop", askRestart: "restart", askForce: "force"}

// applies reports whether it makes sense to ask it, or to go on asking it.
func (q *question) applies(m *model) bool {
	switch {
	case !m.online():
		return false
	case q.kind == askForce:
		return m.st.StopOverdue
	}
	return m.alive()
}

// alive reports whether there is a Minecraft to stop, or there may be.
func (m *model) alive() bool {
	return m.phase() != supervisor.Stopped && m.phase() != supervisor.Failed
}

func (m *model) confirm() tea.Cmd {
	if m.ask == nil {
		return nil
	}
	name := map[action]string{askStop: "stop", askRestart: "restart", askForce: "kill"}[m.ask.kind]
	m.ask = nil
	return m.operate(name)
}

// questionBlock draws the question in w columns.
func (m *model) questionBlock(w int) block {
	var b block
	b.add(m.look.dim.Render(strings.Repeat("─", w)))
	name := questionNames[m.ask.kind]
	b.add(m.look.bold.Render(m.p.T("tui." + name + ".title")))
	say := func(text string, style func(...string) string) {
		for _, row := range wrap(text, w-2) {
			b.add("  " + style(row))
		}
	}
	none := func(s ...string) string { return s[0] }
	if m.ask.kind == askForce {
		say(m.p.T("tui.force.info"), m.look.red.Render)
	} else {
		say(m.connected(), none)
		say(m.p.T("tui."+name+".info"), none)
	}
	b.add("")
	keys := m.look.bar(m.answers(), w-2, 1)
	for i, row := range keys.rows {
		keys.rows[i] = "  " + row
	}
	b.place(keys, 2)
	return b
}

func (m *model) answers() []hint {
	return []hint{
		questionKeys.hint(yes, m.p.T("tui."+questionNames[m.ask.kind]+".yes")),
		questionKeys.hint(no, m.p.T("tui.no")),
	}
}
