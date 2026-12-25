// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// marker is a tab whose changes are marked first, and are only in this panel until they are
// applied.
type marker interface {
	// unapplied is the key that says how many there are, and what each one is.
	unapplied(m *model) (key string, said []string)
	discard()
}

func (m *model) markers() []marker { return []marker{&m.roster, &m.mods} }

// withMarks are those of all that have something marked.
func (m *model) withMarks(all ...marker) (some []marker) {
	for _, t := range all {
		if _, said := t.unapplied(m); len(said) > 0 {
			some = append(some, t)
		}
	}
	return some
}

// markParas say the changes marked in all, and that only this panel has them.
func (m *model) markParas(all []marker) (text []para) {
	for _, t := range all {
		key, said := t.unapplied(m)
		text = append(text, para{text: m.plural(key, len(said))})
		for _, c := range said {
			text = append(text, para{mark: "·", text: c, spare: len(text) > 4 || len(all) > 1})
		}
	}
	return append(text, para{})
}

// discardAsk asks before the changes marked in a tab are thrown away.
type discardAsk struct{ of marker }

func (d discardAsk) next(m *model) dialog {
	if len(m.withMarks(d.of)) == 0 {
		return nil
	}
	return d
}

func (d discardAsk) sheet(m *model) sheet {
	return sheet{id: "discard", title: m.p.T("tui.mods.discard_title"), text: m.markParas([]marker{d.of}), buttons: []button{
		{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
		{label: m.p.T("tui.button.discard"), loses: true, press: func(m *model) tea.Cmd {
			m.close()
			d.of.discard()
			return nil
		}},
	}}
}

// unapplied asks before leaving the panel with changes marked and not applied, in any tab.
type unapplied struct{ then func(*model) tea.Cmd }

func (u unapplied) next(m *model) dialog {
	if len(m.withMarks(m.markers()...)) == 0 {
		return nil
	}
	return u
}

func (u unapplied) sheet(m *model) sheet {
	return sheet{id: "unapplied", title: m.p.T("tui.mods.unapplied_title"), text: m.markParas(m.withMarks(m.markers()...)), buttons: []button{
		{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
		{label: m.p.T("tui.mods.leave"), loses: true, press: func(m *model) tea.Cmd {
			m.close()
			for _, t := range m.markers() {
				t.discard()
			}
			return u.then(m)
		}},
	}}
}

// leavingMarks does then, after asking whether to leave the changes that are not applied, if
// there are any.
func (m *model) leavingMarks(then func(*model) tea.Cmd) tea.Cmd {
	if len(m.withMarks(m.markers()...)) == 0 {
		return then(m)
	}
	if p := m.popup; p != nil {
		if _, asking := p.dialog.(unapplied); asking {
			return nil
		}
	}
	return m.open(unapplied{then})
}

// markRow is the row of the changes marked, of those taken out, or else of hint. Those taken
// out go first, so that they are seen however many are marked.
func (m *model) markRow(said []string, dropped, hint string, w int) string {
	if dropped != "" {
		dropped = m.look.yellow.Render("!") + " " + dropped
	}
	switch n := len(said); {
	case n > 0:
		if dropped != "" {
			dropped += " | "
		}
		return fit(m.look.yellow.Render(m.plural("tui.marks.marked", n))+" "+dropped+strings.Join(said, " · "), w)
	case dropped != "":
		return fit(dropped, w)
	}
	return m.look.dim.Render(fit(hint, w))
}
