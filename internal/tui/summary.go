package tui

import (
	"strconv"
	"strings"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

func (m *model) summaryHints() []hint {
	hints := append(m.escapeHint(), hint{key: summaryKeys.span(openSummary, openSettings), label: m.p.T("tui.tabs"), do: openConsole})
	o := m.offer()
	if o.start {
		hints = append(hints, summaryKeys.hint(askStart, m.p.T("tui.start")))
	}
	if o.restart {
		hints = append(hints, summaryKeys.hint(askRestart, m.p.T("tui.restart")))
	}
	if o.stop {
		hints = append(hints, summaryKeys.hint(askStop, m.p.T("tui.stop")))
	}
	return append(hints, everywhereKeys.hint(openMenu, m.p.T("tui.server")),
		summaryKeys.hint(toggleMouse, m.mouseLabel()), alwaysKeys.hint(quit, m.p.T("tui.quit")))
}

func (m *model) mouseLabel() string {
	if m.mouse {
		return m.p.T("tui.mouse_on")
	}
	return m.p.T("tui.mouse_off")
}

// summary is the first tab: whether it works, who is there and what there is to do.
func (m *model) summary(w, h int) (title string, b block) {
	if !m.online() {
		return "mcsctl", m.problem(w)
	}
	title = "mcsctl"
	if m.st.Configured {
		title = present.Server(m.st)
	}
	m.head(&b, w)
	if len(m.st.Warnings) > 0 || len(m.st.Pending) > 0 {
		b.add("", m.look.bold.Render(m.p.T("tui.pending")))
		if n := len(m.st.Pending); n > 0 {
			text := m.p.T("tui.restart_waiting.one")
			if n > 1 {
				text = m.p.T("tui.restart_waiting.many", strconv.Itoa(n))
			}
			m.marked(&b, m.look.cyan.Render("i"), text, w)
		}
		for _, warning := range m.st.Warnings {
			m.marked(&b, m.look.yellow.Render("!"), plain(m.p.M(warning)), w)
		}
	}
	if len(b.rows) > h {
		b.crop(h - 1)
		b.add(m.look.dim.Render("…"))
		return title, b
	}
	if room := min(h-len(b.rows)-2, len(m.st.History)); room > 0 {
		b.add("", m.look.bold.Render(m.p.T("tui.latest")))
		m.events(&b, m.st.History[:room], w)
	}
	return title, b
}

// marked adds a paragraph with something before its first row.
func (m *model) marked(b *block, mark, text string, w int) {
	b.write(passage{id: text, text: text}, paragraph(text, w-2), mark+" ", unstyled)
}

func unstyled(s ...string) string { return s[0] }

// head is how the server is now.
func (m *model) head(b *block, w int) {
	st := m.st
	mark, words, style := m.phaseWords()
	row := style.Render(mark + " " + words)
	if st.Configured && !st.Since.IsZero() {
		row += "   " + m.p.T("tui.since", present.Duration(m.now().Sub(st.Since), " "))
	}
	b.add(row)
	if present.Unconfigured(st) {
		b.add("")
		text := m.p.T("daemon.not_configured")
		b.write(passage{id: text, text: text}, wrapRows(text, w), "", unstyled)
		return
	}
	if st.Reason.Key != "" {
		b.add("", m.look.bold.Render(m.p.T("cli.reason")))
		m.marked(b, " ", plain(m.p.M(st.Reason)), w)
	}
	if st.StopOverdue {
		b.add("")
		m.marked(b, m.look.yellow.Render("!"), m.p.T("tui.overdue", everywhereKeys.shown(openMenu)), w)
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

// events adds the latest actions, one in each row.
func (m *model) events(b *block, events []state.Event, w int) {
	when := make([]string, len(events))
	wide := 0
	for i, e := range events {
		when[i] = m.when(e.At)
		wide = max(wide, width(when[i]))
	}
	const gap = "  "
	for i, e := range events {
		text, x, y := m.event(e), wide+len(gap), len(b.rows)
		start := len(when[i]) + len(gap)
		all := when[i] + gap + text
		seen := fit(text, w-x)
		line := len(b.texts)
		b.add(m.look.dim.Render(pad(when[i], wide)) + gap + seen)
		b.pieces = append(b.pieces, piece{0, y, when[i], line, 0, len(when[i])})
		if rest, cut := strings.CutSuffix(seen, "…"); cut && seen != text { // the dots are the rest
			b.pieces = append(b.pieces, piece{x, y, rest, line, start, start + len(rest)},
				piece{x + width(rest), y, "…", line, start + len(rest), len(all)})
		} else {
			b.pieces = append(b.pieces, piece{x, y, seen, line, start, len(all)})
		}
		b.texts = append(b.texts, passage{id: e.At.Format(time.RFC3339Nano) + text, text: all, head: start})
	}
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
	text := m.happened(e)
	if e.Count > 1 { // the same, again and again (see state.Repeat)
		text += " ×" + strconv.Itoa(e.Count)
	}
	return text
}

func (m *model) happened(e state.Event) string {
	user, detail := plain(e.User), plain(e.Detail)
	key := "tui.did." + e.Action
	switch e.Action {
	case "command":
		return m.p.T(key, user, detail)
	case "kill":
		if e.Detail == api.Unseen {
			return m.p.T(key+"_unseen", user)
		}
		return m.p.T(key, user)
	case "stop":
		if e.Detail == api.Crashed {
			return m.p.T(key+"_crashed", user)
		}
		return m.p.T(key, user)
	case "start", "restart", "setup":
		return m.p.T(key, user)
	case "setting", "setting_failed":
		return m.p.T(key, user, detail)
	case "setting_game", "settings_undone", "settings_left", "settings_kept":
		return m.p.T(key, detail)
	case "settings_file":
		if name, ok := map[string]string{api.SettingsConfig: "config.toml", api.SettingsProperties: "server.properties"}[e.Detail]; ok {
			return m.p.T(key, user, name)
		}
	case "cancel":
		if e.Detail == "stop" || e.Detail == "restart" {
			return m.p.T(key+"_"+e.Detail, user)
		}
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
	text := m.explain(m.err)
	b.write(passage{id: text, text: text}, paragraph(text, w), "", unstyled)
	b.add("")
	for _, row := range wrap(m.p.T("tui.waiting"), w) {
		b.add(m.look.dim.Render(row))
	}
	return b
}
