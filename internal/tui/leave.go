// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// leave ends the interface. The commands that were entered and have not been sent go
// first, but that takes a few seconds at most, and nothing if it is called again.
func (m *model) leave() tea.Cmd {
	if m.leaving || !m.console.sending() {
		return m.quit()
	}
	m.leaving, m.popup, m.tabbing = true, nil, false
	return tea.Tick(m.t.leave, func(time.Time) tea.Msg { return leaveMsg{} })
}

func (m *model) quit() tea.Cmd {
	m.left = true
	return tea.Quit
}

// goodbye says what happened to the commands that were left when leaving, if it was
// not that they went well, and that an installation goes on.
func (m *model) goodbye() string {
	c := &m.console
	rows := c.failed
	if c.busy {
		rows = append(rows, m.p.T("tui.maybe_sent", plain(c.current)))
	}
	if len(c.queue) > 0 {
		rows = append(rows, m.p.T("tui.not_sent", c.waiting()))
	}
	if o := m.ob; o != nil && (o.run != nil && !o.run.ended || o.run == nil && m.st.Operation != nil && m.st.Operation.Name == "setup") {
		rows = append(rows, m.p.T("tui.setup.left_running"))
	}
	if len(rows) == 0 {
		return ""
	}
	return strings.Join(rows, "\n") + "\n"
}
