// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"cmp"
	"context"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/present"
)

const cardTitle = 30 // the most columns of the name of a mod in the frame of its card

// modCard is a mod of Modrinth with its versions for the server, the newest first, of
// which one is marked to be added, or to be the one installed.
type modCard struct {
	catalog Catalog
	hit     api.ModHit // what the search found of it
	q       api.ModQuery
	add     func(*model, api.ModCard, api.ModVersion) tea.Cmd
	back    *modSearch // where it goes back to; nil: it closes
	beta    bool
	asking  bool
	card    api.ModCard
	err     error
}

type cardMsg struct {
	d    *modCard
	card api.ModCard
	err  error
}

func (d *modCard) ask(m *model) tea.Cmd {
	b, q := d.catalog, api.ModQuery{Name: d.hit.Project, Loader: d.q.Loader, Game: d.q.Game}
	return m.inServiceFor(modsCall, func(ctx context.Context) tea.Msg {
		c, err := b.ModCard(ctx, q)
		return cardMsg{d: d, card: c, err: err}
	})
}

func (d *modCard) got(_ *model, msg cardMsg) {
	d.asking, d.err = false, msg.err
	if msg.err != nil {
		return
	}
	c := msg.card // its slices are the service's: they are copied before they are cleaned
	c.Title, c.Description, c.Declared = clean(c.Title, mods.MaxTitle), clean(c.Description, aboutMost), clean(c.Declared, aboutMost)
	c.Versions = slices.Clone(c.Versions[:min(len(c.Versions), mods.MaxShown)])
	for i, v := range c.Versions {
		v.Number = clean(v.Number, mods.MaxNumber)
		v.Needs = slices.Clone(v.Needs[:min(len(v.Needs), mods.MaxDeps)])
		for j, n := range v.Needs {
			v.Needs[j] = clean(n, mods.MaxTitle)
		}
		c.Versions[i] = v
	}
	d.card = c
}

// shown are the versions that the selector lets through, and the one installed.
func (d *modCard) shown() (all []api.ModVersion) {
	for _, v := range d.card.Versions {
		if !v.Beta || d.beta || v.Installed {
			all = append(all, v)
		}
	}
	return all
}

// toggle shows the betas, or hides them, with the focus on the version that had it.
func (d *modCard) toggle(m *model) {
	shown, p := d.shown(), m.popup
	id := ""
	if p.item < len(shown) {
		id = shown[p.item].ID
	}
	d.beta = !d.beta
	p.item = 0
	for i, v := range d.shown() {
		if v.ID == id {
			p.item = i
		}
	}
}

// choose marks version i, and goes back.
func (d *modCard) choose(m *model, i int) tea.Cmd {
	shown := d.shown()
	if i < 0 || i >= len(shown) {
		return nil
	}
	back := d.leave(m)
	return tea.Batch(back, d.add(m, d.card, shown[i]))
}

// leave goes back to the search, with the selector as it is here, or closes.
func (d *modCard) leave(m *model) tea.Cmd {
	if d.back == nil {
		m.close()
		return nil
	}
	d.back.beta = d.beta
	return m.openSearch(d.back, d.back.typed)
}

// key turns the betas on and off, and Esc goes back.
func (d *modCard) key(m *model, key string) (tea.Cmd, bool) {
	switch key {
	case "b":
		d.toggle(m)
		return nil, true
	case escKey:
		return d.leave(m), true
	}
	return nil, false
}

func (d *modCard) next(*model) dialog { return d }

func (d *modCard) sheet(m *model) sheet {
	c, hit, dim := d.card, d.hit, m.look.dim.Render
	title := clean(cmp.Or(c.Title, hit.Title), mods.MaxTitle)
	s := sheet{id: "mod card " + hit.Project, title: fit(title, cardTitle), wide: true}
	back := closing(m)
	if d.back != nil {
		back = button{label: m.p.T("tui.mods.back"), press: func(m *model) tea.Cmd { return d.leave(m) }}
	}
	s.buttons = []button{back}
	if width(title) > cardTitle {
		s.text = append(s.text, para{text: title})
	}
	var facts []string // what is not known is not shown: a card opened from its jar has no hit
	if author := clean(cmp.Or(c.Author, hit.Author), mods.MaxTitle); author != "" {
		facts = append(facts, m.p.T("cli.mods_by", author))
	}
	if n := max(c.Downloads, hit.Downloads); n > 0 {
		facts = append(facts, m.p.T("cli.mods_downloads", present.Downloads(m.p, n)))
	}
	if len(facts) > 0 {
		s.text = append(s.text, para{text: strings.Join(facts, " · "), style: dim, short: true})
	}
	if about := cmp.Or(c.Description, clean(hit.Description, aboutMost)); about != "" {
		s.text = append(s.text, para{text: about, short: true})
	}
	s.text = append(s.text, para{})
	switch {
	case d.asking:
		s.text = append(s.text, para{text: m.p.T("tui.loading"), style: dim})
		return s
	case d.err != nil:
		s.text = append(s.text, para{mark: m.look.red.Render("✗"), text: sentence(m.explain(d.err))}, para{})
		return s
	case c.Own:
		s.text = append(s.text, para{text: present.Declares(m.p, c.Title, c.Declared, m.st.Loader)}, para{})
		return s
	case c.Project == "":
		s.text = append(s.text, para{text: m.p.T("cli.mods_not_found", title)}, para{})
		return s
	}
	if c.File != "" {
		there := m.p.T("tui.mods.there")
		if j, ok := m.mods.find(c.File); ok && j.Disabled {
			there = m.p.T("tui.mods.there_off")
		}
		s.text = append(s.text, para{text: there, spare: true})
	}
	box := betaBox(m, &d.beta)
	box.toggle = func() { d.toggle(m) }
	s.text = append(s.text, para{box: box})
	s.keys = []hint{{key: "b", label: m.p.T("tui.mods.betas"), do: toggleBox}}
	shown := d.shown()
	if len(shown) == 0 {
		server := present.Server(api.Status{Loader: cmp.Or(d.q.Loader, m.st.Loader), GameVersion: cmp.Or(d.q.Game, m.st.GameVersion)})
		text := m.p.T("tui.mods.no_stable", server)
		switch {
		case d.beta:
			text = m.p.T("tui.mods.no_version", server)
		case len(d.card.Versions) > 0:
			text = m.p.T("tui.mods.only_betas", server, m.p.T("tui.mods.also_beta"))
		}
		s.under = append(s.under, para{text: text}, para{})
		return s
	}
	label := m.p.T("tui.mods.card_add")
	if c.File != "" {
		label = m.p.T("tui.mods.card_change")
	}
	s.list = &pickList{accept: label, enter: d.choose}
	for _, v := range shown {
		parts := []string{v.Number}
		if v.Installed {
			parts = append(parts, m.p.T("cli.upgrade_installed"))
		}
		if v.Beta {
			parts = append(parts, m.p.T("cli.mods_beta"))
		}
		if len(v.Needs) > 0 {
			parts = append(parts, m.p.T("tui.mods.with", strings.Join(v.Needs, ", ")))
		}
		s.list.rows = append(s.list.rows, pickRow{text: strings.Join(parts, "  ")})
	}
	s.under = append(s.under, para{})
	s.buttons = append(s.buttons, button{label: label, press: func(m *model) tea.Cmd { return d.choose(m, m.popupItem()) }})
	return s
}
