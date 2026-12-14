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

// operate asks the service for something. restart is the restart that has to go on after a
// kill, or empty.
func (m *model) operate(name, restart string) tea.Cmd {
	b, started := m.b, m.st.Started
	// Between the last status and now Minecraft may have become another one.
	kill := func(ctx context.Context) error {
		_, err := b.Kill(ctx, api.KillOptions{Started: started, Restart: restart})
		return err
	}
	stop := func(ctx context.Context) error { return b.Stop(ctx, api.StopOptions{}) }
	again := func(ctx context.Context) error { return b.Restart(ctx, api.StopOptions{}) }
	do := map[string]func(context.Context) error{"start": b.Start, "stop": stop, "restart": again, "kill": kill}[name]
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
	id        int // only the timer of the last one counts
	text      string
	bad, warn bool
	copied    bool // it is about the clipboard
}

type noteMsg int

func (m *model) good(text string) tea.Cmd { return m.tell(note{text: text}, m.t.note) }

// tell shows a note for some time.
func (m *model) tell(n note, d time.Duration) tea.Cmd {
	n.id = m.note.id + 1
	m.note = n
	return tea.Tick(d, func(time.Time) tea.Msg { return noteMsg(n.id) })
}

func (m *model) fail(err error) {
	m.note = note{id: m.note.id + 1, text: m.explain(err), bad: true}
}

// explain says the same as the command line, except where there is a key for it here.
func (m *model) explain(err error) string {
	var parts []string
	for _, msg := range api.Messages(err) {
		text := m.p.M(msg)
		switch msg.Key {
		case "supervisor.stop_timeout":
			text = m.p.T("tui.stop_timeout")
		case "daemon.restart_late":
			text = m.p.T("tui.restart_late")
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
	if m.leaving {
		add(m.look.yellow.Render("…"), m.p.T("tui.leaving", everywhereKeys.shown(quit)))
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
	if left, ok := present.Countdown(m.st, m.now()); ok && m.online() { // whoever asked for it
		add(m.look.yellow.Render("…"), m.p.T("tui.warning", left))
	} else if len(m.ops) > 0 {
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
	at   time.Time // when it was asked, or when its key or an early yes was last pressed
	// since tells which Minecraft it is about, and how it was.
	since time.Time
	// restart is the one that waits for Minecraft to stop, if it is about forcing that.
	restart string
}

// lateRestart returns the ID of the restart that waits for Minecraft to stop, if there is
// one.
func (m *model) lateRestart() string {
	if op := m.st.Operation; op != nil && op.Name == "restart" && op.Step == api.StepStopping {
		return op.ID
	}
	return ""
}

// questionNames are those of their texts.
var questionNames = map[action]string{askStop: "stop", askRestart: "restart", askForce: "force"}

// applies reports whether it makes sense to ask it, or to go on asking it.
func (q *question) applies(m *model) bool {
	switch {
	case !m.online(), !q.since.Equal(m.st.Since):
		return false
	case q.kind == askForce:
		return m.st.StopOverdue && q.restart == m.lateRestart()
	}
	return m.alive()
}

// alive reports whether there is a Minecraft to stop, or there may be.
func (m *model) alive() bool {
	return m.phase() != supervisor.Stopped && m.phase() != supervisor.Failed
}

// early reports whether it is too soon for a yes: it can be the second letter of a word, or
// the second click of a double one. Then the wait starts again, because it can also be a
// key that is held down.
func (m *model) early() bool {
	if m.now().Sub(m.ask.at) >= m.t.answer {
		return false
	}
	m.ask.at = m.now()
	return true
}

// confirm is for yes. It does not count if it is early, nor if the question does not fit.
func (m *model) confirm() tea.Cmd {
	if m.ask == nil {
		return nil
	}
	if m.early() {
		return nil
	}
	if page := m.page(); !page.has(yes) {
		return nil
	}
	name := map[action]string{askStop: "stop", askRestart: "restart", askForce: "kill"}[m.ask.kind]
	restart := m.ask.restart
	m.ask = nil
	return m.operate(name, restart)
}

// questionBlock draws the question in w columns and h rows. It is not ok if what matters
// does not fit; the keys are also in the bar.
func (m *model) questionBlock(w, h int) (b block, ok bool) {
	name := questionNames[m.ask.kind]
	for _, row := range wrap(m.p.T("tui."+name+".title"), w) {
		b.add(m.look.bold.Render(row))
	}
	say := func(text string, style func(...string) string) {
		for _, row := range wrap(text, w-2) {
			b.add("  " + style(row))
		}
	}
	if m.ask.kind == askForce {
		say(m.p.T("tui.force.info"), m.look.red.Render)
		if m.ask.restart != "" {
			say(m.p.T("tui.force.restart"), unstyled)
		}
	} else {
		say(m.connected(), unstyled)
		say(m.p.T("tui."+name+".info"), unstyled)
	}
	if len(b.rows) > h || w < 10 {
		return b, false
	}
	if len(b.rows)+2 <= h {
		keys := m.look.bar(m.answers(), w-2, 1)
		for i, row := range keys.rows {
			keys.rows[i] = "  " + row
		}
		b.add("")
		b.place(keys, 2)
	}
	if len(b.rows) < h {
		var all block
		all.add(m.look.dim.Render(strings.Repeat("─", w)))
		all.place(b, 0)
		b = all
	}
	return b, true
}

func (m *model) answers() []hint {
	return []hint{
		questionKeys.hint(yes, m.p.T("tui."+questionNames[m.ask.kind]+".yes")),
		questionKeys.hint(no, m.p.T("tui.no")),
	}
}
