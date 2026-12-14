package tui

import (
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

func (m *model) summaryHints() []hint {
	if m.ask != nil {
		return m.answers()
	}
	hints := []hint{{summaryKeys.shown(openSummary) + "-" + summaryKeys.shown(openConsole), m.p.T("tui.screens"), openConsole}}
	if m.online() {
		switch m.phase() {
		case supervisor.Running:
			hints = append(hints, summaryKeys.hint(askRestart, m.p.T("tui.restart")), summaryKeys.hint(askStop, m.p.T("tui.stop")))
		case supervisor.Starting:
			hints = append(hints, summaryKeys.hint(askStop, m.p.T("tui.stop")))
		case supervisor.Stopping:
			if m.st.StopOverdue {
				hints = append(hints, summaryKeys.hint(askForce, m.p.T("tui.force")))
			}
		case supervisor.Stopped, supervisor.Failed:
			if m.st.Configured {
				hints = append(hints, summaryKeys.hint(askStart, m.p.T("tui.start")))
			}
		}
	}
	mouse := "tui.mouse_off"
	if m.mouse {
		mouse = "tui.mouse_on"
	}
	return append(hints, summaryKeys.hint(toggleMouse, m.p.T(mouse)), summaryKeys.hint(quit, m.p.T("tui.quit")))
}

// summary is the first screen: whether it works, who is there and what there is to do.
func (m *model) summary(w, h int) (title string, b block) {
	if !m.online() {
		return "mcsctl", m.problem(w)
	}
	title = "mcsctl"
	if m.st.Configured {
		title = present.Server(m.st)
	}
	m.head(&b, w)
	if m.ask != nil {
		q, _ := m.questionBlock(w, h)
		if room := h - len(q.rows) - 1; len(b.rows) > max(room, 0) {
			b.rows = b.rows[:max(room, 0)]
		}
		if len(b.rows) > 0 {
			b.add("")
		}
		b.place(q, 0)
		return title, b
	}
	if len(m.st.Warnings) > 0 {
		b.add("", m.look.bold.Render(m.p.T("tui.pending")))
		for _, warning := range m.st.Warnings {
			m.marked(&b, m.look.yellow.Render("!"), plain(m.p.M(warning)), w)
		}
	}
	if len(b.rows) > h {
		b.rows = append(b.rows[:max(h-1, 0)], m.look.dim.Render("…"))
		return title, b
	}
	if room := min(h-len(b.rows)-2, len(m.st.History)); room > 0 {
		b.add("", m.look.bold.Render(m.p.T("tui.latest")))
		b.add(m.events(m.st.History[:room])...)
	}
	return title, b
}

// marked adds a paragraph with something before its first row.
func (m *model) marked(b *block, mark, text string, w int) {
	for i, row := range paragraph(text, w-2) {
		if i > 0 {
			mark = " "
		}
		b.add(mark + " " + row)
	}
}

// head is how the server is now.
func (m *model) head(b *block, w int) {
	st := m.st
	mark, words := present.Phase(m.p, st)
	style := lipgloss.NewStyle()
	switch {
	case present.Broken(st):
		style = m.look.red
	case m.phase() == supervisor.Running:
		style = m.look.green
	case m.phase() != supervisor.Stopped:
		style = m.look.yellow
	}
	row := style.Render(mark + " " + plain(words))
	if st.Configured && !st.Since.IsZero() {
		row += "   " + m.p.T("tui.since", present.Duration(m.now().Sub(st.Since), " "))
	}
	b.add(row)
	if present.Unconfigured(st) {
		b.add("")
		b.add(wrap(m.p.T("daemon.not_configured"), w)...)
		return
	}
	if st.Reason.Key != "" {
		b.add("", m.look.bold.Render(m.p.T("cli.reason")))
		m.marked(b, " ", plain(m.p.M(st.Reason)), w)
	}
	if st.StopOverdue {
		b.add("")
		m.marked(b, m.look.yellow.Render("!"), m.p.T("tui.overdue", summaryKeys.shown(askForce)), w)
	}
	if m.phase() == supervisor.Running {
		label := func(key string) string { return pad(m.p.T(key), 12) }
		b.add("", label("cli.players")+m.playersText(w-12), label("cli.memory")+m.memoryText())
	}
}

func (m *model) memoryText() string {
	used, most := present.Gigabytes(m.p, m.st.RSSBytes), present.Gigabytes(m.p, m.st.MaxHeapBytes)
	switch {
	case m.st.RSSBytes == 0 && m.st.MaxHeapBytes == 0:
		return m.p.T("cli.no_data")
	case m.st.RSSBytes == 0:
		return m.p.T("tui.memory_unknown", most)
	case m.st.MaxHeapBytes == 0:
		return m.p.T("tui.maximum_unknown", used)
	}
	const cells = 20
	// All the memory of Java can be a bit more than the one for the game.
	full := int(min(cells, (m.st.RSSBytes*cells+m.st.MaxHeapBytes/2)/m.st.MaxHeapBytes))
	return m.look.green.Render(strings.Repeat("█", full)) + m.look.dim.Render(strings.Repeat("░", cells-full)) +
		"  " + m.p.T("tui.of", used, most) + " GB"
}

func (m *model) events(events []state.Event) []string {
	when := make([]string, len(events))
	wide := 0
	for i, e := range events {
		when[i] = m.when(e.At)
		wide = max(wide, width(when[i]))
	}
	rows := make([]string, len(events))
	for i, e := range events {
		rows[i] = m.look.dim.Render(pad(when[i], wide)) + "  " + m.event(e)
	}
	return rows
}

// when is the hour if it was today, and the day if it was not.
func (m *model) when(at time.Time) string {
	at, now := at.Local(), m.now().Local()
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 12, 0, 0, 0, time.UTC) }
	switch day(now).Sub(day(at)) {
	case 0:
		return at.Format("15:04")
	case 24 * time.Hour:
		return m.p.T("tui.yesterday")
	}
	return m.p.T("tui.date", at.Format("2"), strings.Fields(m.p.T("tui.months"))[at.Month()-1])
}

func (m *model) event(e state.Event) string {
	user, detail := plain(e.User), plain(e.Detail)
	key := "tui.did." + e.Action
	switch e.Action {
	case "command":
		return m.p.T(key, user, detail)
	case "start", "stop", "restart", "kill", "setup":
		return m.p.T(key, user)
	}
	return strings.TrimSpace(user + ": " + plain(e.Action) + " " + detail) // from a newer service
}

// problem is what is shown when the service cannot be used.
func (m *model) problem(w int) (b block) {
	if m.err == nil {
		b.add(m.look.dim.Render(m.p.T("tui.connecting")))
		return b
	}
	title := "tui.no_service"
	if m.err == api.ErrPermission {
		title = "tui.no_permission"
	}
	b.add(m.look.red.Render("✗ "+m.p.T(title)), "")
	for _, row := range paragraph(m.explain(m.err), w) {
		b.add(row)
	}
	b.add("")
	for _, row := range wrap(m.p.T("tui.waiting"), w) {
		b.add(m.look.dim.Render(row))
	}
	return b
}
