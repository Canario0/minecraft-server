// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// offer is what can be done with the server now.
type offer struct {
	start, restart, stop bool
	maintenance          bool   // begin it, or see and end it
	remove               bool   // delete the server
	follow               bool   // it is being stopped or restarted: see how it goes
	why                  string // why there is nothing
}

func (m *model) offer() offer {
	nothing := m.p.T("tui.menu.nothing")
	switch {
	case !m.online() && m.err == nil:
		return offer{why: m.p.T("tui.connecting")}
	case !m.online():
		return offer{why: sentence(m.explain(m.err))}
	}
	if op := m.st.Operation; op != nil {
		switch op.Name {
		case "stop":
			return offer{follow: true}
		case "restart":
			return offer{follow: true, stop: true}
		case "start":
			return offer{stop: true}
		}
		return offer{why: m.busyWith(op)}
	}
	switch m.phase() {
	case supervisor.Stopping:
		return offer{follow: true}
	case supervisor.Running, supervisor.Starting:
		return offer{restart: true, stop: true, maintenance: m.st.Configured && m.phase() == supervisor.Running, remove: m.st.Configured}
	case supervisor.Stopped, supervisor.Failed:
		if m.st.Configured {
			return offer{start: true, maintenance: true, remove: true}
		}
		if m.st.Reason.Key != "" {
			return offer{why: sentence(plain(m.p.M(m.st.Reason)))}
		}
		return offer{why: sentence(m.p.T("daemon.not_configured"))}
	}
	return offer{why: nothing}
}

// sentence puts a capital letter at the beginning, if that is not the name of a command.
// busyWith says that op is in progress, and when it should end if the service can say.
func (m *model) busyWith(op *api.Operation) string {
	text := m.p.T("daemon.busy_" + op.Name)
	if now := m.now(); op.Ends.After(now) {
		text += "; " + m.p.M(api.EndsAround(op.Ends, now))
	}
	return sentence(text)
}

func sentence(s string) string {
	if strings.HasPrefix(s, "mcsctl") {
		return s
	}
	return present.Capital(s)
}

// stopping is the operation in progress if it stops Minecraft, or nil.
func (m *model) stopping() *api.Operation {
	if op := m.st.Operation; op != nil && (op.Name == "stop" || op.Name == "restart") {
		return op
	}
	return nil
}

// phaseWords is how Minecraft is, whatever is being done.
func (m *model) phaseWords() (mark, words string, style lipgloss.Style) {
	mark, words = present.Phase(m.p, m.st)
	switch {
	case present.Broken(m.st):
		style = m.look.red
	case m.phase() == supervisor.Running:
		style = m.look.green
	case m.phase() != supervisor.Stopped:
		mark, style = "◐", m.look.yellow
	}
	return mark, plain(words), style
}

// longOperations are those, besides a stop and a restart, that the panel says while they go on.
var longOperations = []string{"backup", "restore", "delete", "update", "upgrade", "mods", "players", "maintenance"}

// state is what is always seen: what is being done, or how Minecraft is.
func (m *model) state() (mark, words string, style lipgloss.Style) {
	switch {
	case !m.online() && m.err == nil:
		return "○", m.p.T("tui.connecting"), m.look.dim
	case !m.online():
		return "✗", m.p.T("tui.state.offline"), m.look.red
	case m.st.StopOverdue:
		return "!", m.p.T("tui.state.overdue"), m.look.red
	}
	op := m.stopping()
	if b := m.st.Operation; op == nil && b != nil && slices.Contains(longOperations, b.Name) {
		op = b
	}
	if op == nil || op.Step == api.StepStarting {
		return m.phaseWords()
	}
	key := "tui.state." + op.Name
	if left, ok := present.Countdown(m.st, m.now()); ok {
		return "◐", m.p.T(key+"_in", left), m.look.yellow
	}
	return "◐", m.p.T(key), m.look.yellow
}

// menu is what can be done with the server, from any tab.
type menu struct{}

func (menu) next(*model) dialog { return menu{} }

func (menu) sheet(m *model) sheet {
	mark, words, style := m.state()
	text := words
	if m.phase() == supervisor.Running {
		if now := m.players.online(m); now != nil {
			text += "   " + m.count("tui.players", now.Online)
		}
	}
	s := sheet{id: "menu", title: m.p.T("tui.menu"), menu: true, players: true, text: []para{{mark: style.Render(mark), text: text}, {}}}
	o := m.offer()
	add := func(ok bool, key string, press func(*model) tea.Cmd) {
		if ok {
			s.buttons = append(s.buttons, button{label: m.p.T(key), press: press})
		}
	}
	s.buttons = []button{closing(m)} // the harmless one first, where the focus begins
	add(o.follow, "tui.menu.follow", (*model).openFollow)
	add(o.start, "tui.menu.start", func(m *model) tea.Cmd { m.close(); return m.do(askStart) })
	add(o.restart, "tui.menu.restart", func(m *model) tea.Cmd { return m.open(newConfirm(m, "restart")) })
	add(o.stop, "tui.menu.stop", func(m *model) tea.Cmd { return m.open(newConfirm(m, "stop")) })
	add(o.maintenance, "tui.menu.maintenance", (*model).openMaintenance)
	if o.remove {
		s.buttons = append(s.buttons, button{label: m.p.T("tui.delete.menu"), danger: true, press: (*model).planDelete})
	}
	if len(s.buttons) == 1 {
		s.menu = false
		s.text = append(s.text, para{text: o.why})
	}
	return s
}

// count says how many there are of something: key has an ending for none, one and many.
func (m *model) count(key string, n int) string {
	if n == 0 {
		return m.p.T(key + ".none")
	}
	return m.plural(key, n)
}

// plural says how many there are of something that cannot be none: key has an ending
// for one and many.
func (m *model) plural(key string, n int) string {
	if n == 1 {
		return m.p.T(key + ".one")
	}
	return m.p.T(key+".many", strconv.Itoa(n))
}

func closing(m *model) button {
	return button{label: m.p.T("tui.button.close"), press: func(m *model) tea.Cmd { m.close(); return nil }}
}

// told is a dialog that only says something, until it is closed.
type told struct {
	title, text string
	failed      bool // it says what went wrong: with a red mark, as red frames are for what acts on the server
}

func (t told) next(*model) dialog { return t }
func (t told) sheet(m *model) sheet {
	p := para{text: t.text}
	if t.failed {
		p.mark = m.look.red.Render("✗")
	}
	return sheet{id: t.text, title: t.title, text: []para{p, {}}, buttons: []button{closing(m)}}
}

// confirm asks before Minecraft is stopped or restarted.
type confirm struct {
	name string // stop or restart
	// What was seen when it was asked: which Minecraft there was, and what was being done
	// with it, if something was. The answer is not for any other.
	run    time.Time
	during string
}

func newConfirm(m *model, name string) *confirm {
	c := &confirm{name: name, run: m.st.Started}
	if op := m.st.Operation; op != nil {
		c.during = op.ID
	}
	return c
}

func (c *confirm) next(m *model) dialog {
	if !m.online() {
		return told{title: m.p.T("tui.not_done"), text: sentence(m.explain(m.err)), failed: true}
	}
	op := m.st.Operation
	if c.during != "" && op != nil && op.ID == c.during {
		c.run = m.st.Started // a restart changes it, and it is the same restart
		return c
	}
	switch {
	case m.stopping() != nil || m.phase() == supervisor.Stopping: // somebody else was faster
		f := newProgress(m)
		f.note = m.p.T("tui.overtaken")
		m.following = f
		return f
	case op == nil && !m.alive():
		return told{title: m.p.T("cli.stopped"), text: m.p.T("tui.not_from_here")}
	case op != nil || !m.st.Started.Equal(c.run):
		return told{title: m.p.T("tui.not_done"), text: m.p.T("tui.changed")}
	}
	return c
}

func (c *confirm) sheet(m *model) sheet {
	key := "tui." + c.name
	who, known := m.whoLeaves()
	// Who leaves is a part of what is asked: if it changes, it is a new question.
	id := []string{key, known}
	s := sheet{id: strings.Join(id, "\x00"), title: m.p.T(key + ".title"), danger: true, players: true, text: append(who, para{}, para{text: m.p.T(key + ".info")})}
	if op := m.stopping(); op != nil && op.ID == c.during {
		s.text = append(s.text, para{text: m.p.T("tui.stop.restart")})
	}
	s.text = append(s.text, para{})
	s.buttons = []button{
		{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
		{label: m.p.T(key + ".yes"), danger: true, press: func(m *model) tea.Cmd { return m.request(c.name, c.run) }},
	}
	return s
}

// whoLeaves says who a stop disconnects, and what is known of it. It always takes the same
// rows, so that the buttons do not move when the answer comes. While it is being asked
// again nothing more is known than before, so known does not change then.
func (m *model) whoLeaves() (rows []para, known string) {
	say := func(text string) ([]para, string) { return []para{{text: text}, {text: " ", spare: true}}, text }
	switch m.phase() {
	case supervisor.Running:
	case supervisor.Stopping:
		return say(m.p.T("tui.leaves.stopping"))
	default:
		return say(m.count("tui.leaves", 0) + ".")
	}
	now := m.players.online(m)
	switch {
	case now == nil && m.players.asking:
		rows, _ = say(m.p.T("tui.leaves.asking"))
		return rows, m.p.T("tui.leaves.unknown")
	case now == nil:
		return say(m.p.T("tui.leaves.unknown"))
	case now.Online == 0: // it disconnects nobody else than was agreed to, so the focus stays
		rows, _ = say(m.count("tui.leaves", 0) + ".")
		return rows, m.p.T("tui.leaves.unknown")
	case now.Names == nil:
		return say(m.count("tui.leaves", now.Online) + ".")
	}
	return m.leavers(now.Online, now.Names)
}

// leavers says that those n are disconnected, for whoLeaves.
func (m *model) leavers(n int, names []string) (rows []para, known string) {
	room := min(m.width, popupWidth) - 6
	return []para{{text: m.count("tui.leaves", n) + ":"}, {text: m.list(names, room), style: m.look.bold.Render}}, strings.Join(names, "\x00")
}
