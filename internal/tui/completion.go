package tui

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/complete"
)

// completion completes the word under the cursor with the commands that the service
// has learnt from Minecraft. With several candidates, each Tab writes the next one, and
// a row above the line shows them all.
type completion struct {
	data    *complete.Data // nil until the service has them
	asked   bool           // and if data is nil, the service had none
	askedAt time.Time
	asking  bool
	told    bool // that there are none yet has been said, once
	// A Tab that came while they were asked for. It completes when they come, if the
	// line is still the same.
	wanted bool
	line   string

	// While Tab goes through the candidates. The line is prefix, a candidate, and tail,
	// and it was prefix, word and tail.
	prefix, word, tail string
	list               []string
	at                 int
	// fresh is a word that Tab has just written: Esc puts back the one that was typed.
	fresh bool
	// hint says what goes where Tab was pressed and nothing completes it, until the
	// next key; "" if nothing is said.
	hint string

	// The names of the whitelist and of who has played, which the service knows.
	known       []string
	knownAt     time.Time // when they were asked for; zero if never
	askingKnown bool
}

type completionMsg struct {
	data *complete.Data
	err  error
}

type knownMsg struct {
	names []string
	err   error
}

func (c *completion) cycling() bool { return len(c.list) > 0 }

// undoable is whether Esc would put back the word that was typed before Tab.
func (c *completion) undoable() bool { return c.fresh || c.cycling() }

// close leaves the candidate that is written, and Esc does not undo it any more.
func (c *completion) close() { c.list, c.fresh, c.hint = nil, false, "" }

// askCompletion asks the service for the commands, unless they are known, or are being
// asked for, or it had none a moment ago: they are learnt a few seconds after Minecraft
// starts the first time.
func (c *consoleScreen) askCompletion(m *model) tea.Cmd {
	comp := &c.comp
	if comp.data != nil || comp.asking || comp.asked && m.now().Sub(comp.askedAt) < m.t.relearn {
		return nil
	}
	comp.asking, comp.asked, comp.askedAt = true, true, m.now()
	ctx, b, limit := m.ctx, m.b, m.t.call
	return tea.Batch(func() tea.Msg {
		call, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		data, err := b.Completion(call)
		return completionMsg{data, err}
	}, c.askKnown(m))
}

// askKnown asks the service for the names that it knows, unless they are being asked
// for, or were a moment ago: they change when somebody new plays, or is added to the
// whitelist.
func (c *consoleScreen) askKnown(m *model) tea.Cmd {
	comp := &c.comp
	if comp.askingKnown || !comp.knownAt.IsZero() && m.now().Sub(comp.knownAt) < m.t.players {
		return nil
	}
	comp.askingKnown, comp.knownAt = true, m.now()
	ctx, b, limit := m.ctx, m.b, m.t.call
	return func() tea.Msg {
		call, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		names, err := b.KnownPlayers(call)
		return knownMsg{names, err}
	}
}

func (c *consoleScreen) gotKnown(msg knownMsg) {
	c.comp.askingKnown = false
	if msg.err == nil {
		c.comp.known = msg.names
	}
}

// names are those of the players that a line can complete: who is playing, as far as
// it is known, and those that the service knows. A name of the list of who is playing
// can have more, as a title before it.
func (c *consoleScreen) names(m *model) []string {
	names := slices.Clone(c.comp.known)
	for _, name := range m.players.names {
		if !strings.ContainsFunc(name, func(r rune) bool { return r == ' ' || unicode.IsControl(r) }) && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

func (c *consoleScreen) gotCompletion(m *model, msg completionMsg) tea.Cmd {
	comp := &c.comp
	comp.asking = false
	wanted := comp.wanted && comp.line == c.input.Value() && m.screen == console && !c.filtering && !m.tabbing && m.popup == nil
	comp.wanted = false
	if msg.err != nil {
		comp.asked = false // the next Tab asks again, not this one: the service may be away
		return nil
	}
	comp.data = msg.data
	if !wanted {
		return nil
	}
	return c.completeLine(m)
}

// otherGame is for a status: the commands of another version of the game are others.
func (c *consoleScreen) otherGame(m *model, game string) tea.Cmd {
	comp := &c.comp
	if comp.data == nil || game == "" || comp.data.Game == game {
		return nil
	}
	comp.data, comp.asked = nil, false
	comp.close()
	if c.feed == nil && !c.loaded { // the Console has not been opened
		return nil
	}
	return c.askCompletion(m)
}

// completeLine is Tab: the next candidate, or the first ones of the word under the
// cursor.
func (c *consoleScreen) completeLine(m *model) tea.Cmd {
	comp := &c.comp
	if c.filtering {
		return nil
	}
	if comp.cycling() {
		c.show((comp.at + 1) % len(comp.list))
		return nil
	}
	if comp.data == nil {
		if ask := c.askCompletion(m); ask != nil || comp.asking {
			comp.wanted, comp.line = true, c.input.Value()
			return ask
		}
		if comp.told {
			return nil
		}
		comp.told = true
		return m.tell(note{text: m.p.T("tui.no_completion"), warn: true}, m.t.note)
	}
	ask := c.askKnown(m) // for the next Tab: this one completes with what is known
	runes := []rune(c.input.Value())
	pos := min(c.input.Position(), len(runes))
	head, tail := string(runes[:pos]), string(runes[pos:])
	r := comp.data.Complete(head, c.names(m))
	// The word goes on after the cursor up to a space, and Tab writes it all.
	end := strings.IndexByte(tail, ' ')
	if end < 0 {
		end = len(tail)
	}
	word, list := head[r.Start:]+tail[:end], r.Candidates
	if len(list) == 0 {
		comp.hint = r.Hint
		return ask
	}
	if len(list) == 1 && word == list[0] {
		return ask // and Esc still puts back what was typed, if Tab wrote this
	}
	comp.prefix, comp.word, comp.tail = head[:r.Start], word, tail[end:]
	comp.fresh = true
	if len(list) == 1 {
		c.put(list[0])
		return ask
	}
	comp.list = list
	c.show(0)
	return ask
}

// show writes candidate i.
func (c *consoleScreen) show(i int) {
	c.comp.at = i
	c.put(c.comp.list[i])
}

// put writes a word in the place of the one that was being completed, with the cursor
// after it.
func (c *consoleScreen) put(word string) {
	comp := &c.comp
	c.input.SetValue(comp.prefix + word + comp.tail)
	c.input.SetCursor(utf8.RuneCountInString(comp.prefix + word))
}

// undo is Esc: the word as it was, and no more candidates.
func (c *consoleScreen) undo() {
	if !c.comp.undoable() {
		return
	}
	c.put(c.comp.word)
	c.comp.close()
}

// pick is a click on a candidate.
func (c *consoleScreen) pick(i int) {
	if i >= 0 && i < len(c.comp.list) {
		c.show(i)
		c.comp.close()
	}
}

// candidates is the row of the candidates, which takes the place of the divider. They are
// shown a page at a time, the one that is written in brackets: it is where Tab is, and
// the brackets say it also without colours.
func (c *consoleScreen) candidates(m *model, w int) block {
	comp := &c.comp
	key := consoleKeys.shown(completeLine)
	count := strconv.Itoa(comp.at+1) + "/" + strconv.Itoa(len(comp.list))
	label := func(i int) string {
		if i == comp.at {
			return "[" + shown(comp.list[i]) + "]"
		}
		return shown(comp.list[i])
	}
	// The same pages whichever is chosen: room for the longest count, and for brackets.
	room := w - width(key) - 2 - 2 - (2*len(strconv.Itoa(len(comp.list))) + 1) - 2
	from, to := pageOf(len(comp.list), comp.at, room, func(i int) int { return width(shown(comp.list[i])) })
	row, x := m.look.key.Render(key), width(key)
	var zones []zone
	add := func(text, styled string) {
		row += "  " + styled
		x += 2 + width(text)
	}
	if from > 0 {
		add("…", m.look.dim.Render("…"))
	}
	for i := from; i < to; i++ {
		text, styled := label(i), label(i)
		if i == comp.at {
			styled = m.look.tab.Bold(true).Render(text)
		}
		zones = append(zones, zone{x0: x + 2, text: text, do: chooseCandidate, button: i})
		add(text, styled)
	}
	if to < len(comp.list) {
		add("…", m.look.dim.Render("…"))
	}
	add(count, m.look.dim.Render(count))
	return block{rows: []string{fit(row, w)}, zones: zones}
}

// shown is a candidate as the row shows it: the ids of the game without "minecraft:",
// so that more of them fit. The line has them whole.
func shown(candidate string) string {
	return plain(strings.TrimPrefix(candidate, "minecraft:"))
}

// hinted is the row that says what goes where Tab was pressed, which takes the place
// of the divider.
func (c *consoleScreen) hinted(m *model, w int) block {
	return block{rows: []string{fit(m.look.dim.Render(plain(c.comp.hint)), w)}}
}

// pageOf returns the page of n items in which item at is, from the first, with pages
// as full as room allows. Each item takes size(i) and two spaces before it, and a page
// with items before or after it shows "…" there, which takes three more. An item that
// does not fit alone has a page of its own.
func pageOf(n, at, room int, size func(int) int) (from, to int) {
	for from = 0; from < n; from = to {
		used := size(from)
		if from > 0 {
			used += 3
		}
		for to = from + 1; to < n; to++ {
			next, more := used+2+size(to), 0
			if to+1 < n {
				more = 3
			}
			if next+more > room {
				break
			}
			used = next
		}
		if at < to {
			return from, to
		}
	}
	return at, at + 1
}
