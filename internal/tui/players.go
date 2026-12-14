package tui

import (
	"context"
	"strconv"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// players is who was playing the last time that the service was asked.
type players struct {
	asking bool
	asked  time.Time // the last time, for any run of Minecraft
	// Of this run of Minecraft.
	answered bool
	last     *api.Players // nil if the last answer was that it is not known
	at       time.Time    // of the last answer
	names    []string     // the last ones known, maybe older than last
}

type playersMsg struct {
	since time.Time // of the run that was asked about
	st    api.Status
	err   error
}

// forget is for when Minecraft is not the same.
func (p *players) forget() { p.answered, p.last, p.names = false, nil, nil }

// askPlayers asks who is playing if it is time, or now. Each time Minecraft writes a
// line in its log, so only while somebody is looking.
func (m *model) askPlayers(now bool) tea.Cmd {
	if m.screen != summary || m.players.asking || !m.online() || m.phase() != supervisor.Running {
		return nil
	}
	if !now && m.now().Sub(m.players.asked) < m.t.players {
		return nil
	}
	m.players.asking, m.players.asked = true, m.now()
	ctx, b, limit, since := m.ctx, m.b, m.t.call, m.st.Since
	return func() tea.Msg {
		call, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		st, err := b.StatusWithPlayers(call)
		return playersMsg{since, st, err}
	}
}

func (m *model) gotPlayers(msg playersMsg) {
	p := &m.players
	p.asking = false
	if m.phase() != supervisor.Running || !m.st.Since.Equal(msg.since) {
		return
	}
	if msg.err != nil || !msg.st.PlayersAsked || !msg.st.Since.Equal(msg.since) {
		p.answered, p.last = true, nil
		return
	}
	p.answered, p.last, p.at = true, msg.st.Players, m.now()
	if p.last != nil && (p.last.Names != nil || p.last.Online == 0) {
		p.names = p.last.Names
	}
}

// online is who is playing now, or nil if it is not known. An answer is for now until
// the next one should have come.
func (p *players) online(m *model) *api.Players {
	if m.now().Sub(p.at) > m.t.players+2*m.t.call {
		return nil
	}
	return p.last
}

func (m *model) playersText(w int) string {
	p := m.players
	if !p.answered {
		return m.look.dim.Render(m.p.T("tui.asking"))
	}
	text, now := m.p.T("cli.no_data"), p.online(m)
	if now != nil {
		text = m.p.T("tui.of", strconv.Itoa(now.Online), strconv.Itoa(now.Max))
	}
	room := w - width(text) - 4
	text = m.look.bold.Render(text)
	if len(p.names) == 0 {
		return text
	}
	if now != nil && now.Names != nil {
		return text + "    " + m.list(p.names, room)
	}
	seen := m.p.T("tui.last_seen") + " "
	return text + "    " + m.look.dim.Render(seen+m.list(p.names, room-width(seen)))
}

// list joins the names that fit in w, and says how many more there are.
func (m *model) list(names []string, w int) string {
	text := ""
	for i, n := range names {
		next := plain(n)
		if i > 0 {
			next = text + ", " + next
		}
		more := ""
		if left := len(names) - i - 1; left > 0 {
			more = " " + m.p.T("tui.and_more", strconv.Itoa(left))
		}
		if i > 0 && width(next+more) > w {
			return text + " " + m.p.T("tui.and_more", strconv.Itoa(len(names)-i))
		}
		text = next
	}
	return text
}

// connected says who a stop would disconnect.
func (m *model) connected() string {
	p := m.players.online(m)
	switch {
	case p == nil:
		return m.p.T("tui.online.unknown")
	case p.Online == 0:
		return m.p.T("tui.online.none")
	case p.Online == 1:
		return m.p.T("tui.online.one")
	}
	return m.p.T("tui.online.many", strconv.Itoa(p.Online))
}
