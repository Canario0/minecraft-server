// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"strconv"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/present"
)

// aboutMost is the most bytes of a description of Modrinth: 200 runes.
const aboutMost = 200 * utf8.UTFMax

// clean is a text of Modrinth as it can be shown: on one line, without controls, and short.
func clean(s string, most int) string { return plain(mods.Clean(s, most)) }

// modSearch looks for mods on Modrinth, a page at a time and only when Enter is pressed.
// Enter on a hit opens its card, where add marks one of its versions.
type modSearch struct {
	q      api.ModQuery // the last one asked for
	add    func(*model, api.ModCard, api.ModVersion) tea.Cmd
	beta   bool                                // the cards offer betas
	marked func(m *model, project string) bool // whether a hit is marked already; nil: none is
	asking bool
	asked  bool
	found  api.ModResults
	err    error
	gen    int // only the answer to the last question counts
	// What the field had, and the hit with the focus, when a card was opened.
	typed string
	item  int
}

type foundMsg struct {
	d   *modSearch
	gen int
	r   api.ModResults
	err error
}

// newModSearch is a search with the loader and game of q, empty for the server's.
func newModSearch(q api.ModQuery, add func(*model, api.ModCard, api.ModVersion) tea.Cmd) *modSearch {
	return &modSearch{q: api.ModQuery{Loader: q.Loader, Game: q.Game}, add: add}
}

// catalog is the part of the service that the search and the cards ask.
func (m *model) catalog() Catalog { return m.mods.service }

// openSearch opens d with text in its field, and the focus where it was.
func (m *model) openSearch(d *modSearch, text string) tea.Cmd {
	cmd := m.open(d)
	m.popup.input = newField(text, mods.MaxQuery)
	if m.popup.list {
		m.popup.focus, m.popup.item = onList, d.item
	}
	return cmd
}

func (d *modSearch) ask(m *model, text string, offset int) tea.Cmd {
	d.gen++
	d.asking, d.asked, d.err = true, true, nil
	d.q.Text, d.q.Offset = text, offset
	gen, q, b := d.gen, d.q, m.catalog()
	return m.inServiceFor(modsCall, func(ctx context.Context) tea.Msg {
		r, err := b.SearchMods(ctx, q)
		return foundMsg{d: d, gen: gen, r: r, err: err}
	})
}

func (d *modSearch) got(m *model, msg foundMsg) {
	if msg.gen != d.gen {
		return
	}
	d.asking, d.err = false, msg.err
	if msg.err != nil {
		return
	}
	d.found = msg.r
	if p := m.popup; p != nil && p.dialog == d {
		p.item, p.top = 0, 0
	}
}

// page asks for the page after the one shown, by 1, or before it, by -1, if there is one.
func (d *modSearch) page(m *model, by int) tea.Cmd {
	offset := d.found.Offset + by*mods.PageSize
	if d.asking || !d.asked || offset < 0 || offset >= d.found.Total || offset > mods.MaxOffset {
		return nil
	}
	return d.ask(m, d.q.Text, offset)
}

// key turns the pages, and b the betas where it is not written.
func (d *modSearch) key(m *model, key string) (tea.Cmd, bool) {
	switch {
	case key == "pgdown":
		return d.page(m, 1), true
	case key == "pgup":
		return d.page(m, -1), true
	case key == "b" && m.popup.focus == onBox: // elsewhere it is written
		d.beta = !d.beta
		return nil, true
	}
	return nil, false
}

// openCard opens the card of hit i, which comes back here.
func (d *modSearch) openCard(m *model, i int) tea.Cmd {
	if i < 0 || i >= len(d.found.Hits) {
		return nil
	}
	d.typed, d.item = m.popup.input.Value(), i
	c := &modCard{hit: d.found.Hits[i], q: d.q, add: d.add, back: d, beta: d.beta, asking: true}
	return tea.Batch(m.open(c), c.ask(m))
}

func (d *modSearch) next(*model) dialog { return d }

func (d *modSearch) sheet(m *model) sheet {
	s := sheet{id: "mod search", title: m.p.T("tui.mods.search_title"), wide: true, field: m.textFieldOf(1),
		text: []para{{box: betaBox(m, &d.beta)}},
		buttons: []button{closing(m), {label: m.p.T("tui.mods.search"), press: func(m *model) tea.Cmd {
			return d.ask(m, m.popup.input.Value(), 0)
		}}}}
	dim := m.look.dim.Render
	switch hits := d.found.Hits; {
	case d.asking:
		s.under = append(s.under, para{text: m.p.T("tui.mods.searching"), style: dim})
	case d.err != nil:
		s.under = append(s.under, para{mark: m.look.red.Render("✗"), text: sentence(m.explain(d.err))})
	case !d.asked:
		s.under = append(s.under, para{text: m.p.T("tui.mods.type_search"), style: dim})
	case len(hits) == 0:
		s.under = append(s.under, para{text: m.p.T("cli.mods_search_none", clean(d.q.Text, mods.MaxQuery))})
	}
	if hits := d.found.Hits; len(hits) > 0 {
		s.list = &pickList{accept: m.p.T("tui.popup.open"), clicks: true, enter: d.openCard}
		for _, h := range hits {
			tail := "  " + pad(clean(h.Author, mods.MaxTitle), 16) + "  " + pad(present.Downloads(m.p, h.Downloads), 6)
			if d.marked != nil && d.marked(m, h.Project) {
				tail = "  " + m.p.T("tui.mods.hit_marked") + tail
			}
			s.list.rows = append(s.list.rows, pickRow{text: clean(h.Title, mods.MaxTitle), tail: tail})
		}
		first, last := d.found.Offset+1, d.found.Offset+len(hits)
		s.under = append(s.under, para{text: m.p.T("tui.mods.page", strconv.Itoa(first), strconv.Itoa(last), strconv.Itoa(max(d.found.Total, last))), style: dim})
		if i := m.popupItem(); i < len(hits) {
			s.under = append(s.under, para{text: clean(hits[i].Description, aboutMost), cut: true})
		}
		if d.found.Total > mods.PageSize {
			s.keys = append(s.keys, hint{key: modsKeys.shown(modPageUp) + "/" + modsKeys.shown(modPageDn), label: m.p.T("tui.mods.pages")})
		}
	}
	s.under = append(s.under, para{}, para{text: m.p.T("tui.mods.own_jar"), style: dim, spare: true})
	if m.popup != nil && m.popup.focus == onBox {
		s.keys = append(s.keys, hint{key: "b", label: m.p.T("tui.mods.betas"), do: toggleBox})
	}
	return s
}

// betaBox is the selector of the versions offered: the stable ones, or also the betas.
func betaBox(m *model, beta *bool) *boxField {
	return &boxField{off: m.p.T("tui.mods.stable"), label: m.p.T("tui.mods.also_beta"), marked: *beta, toggle: func() { *beta = !*beta }}
}
