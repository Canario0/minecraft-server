// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"errors"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

const (
	maxCommand = 32 << 10 // bytes, as in the command line
	maxPast    = 100
	wheelRows  = 3
	someRows   = 5 // with a key that is held down it has to be fast, and never lose the place
)

// consoleScreen is the log with a line to write commands. Once it has been opened it
// goes on following the log, whatever tab is shown.
type consoleScreen struct {
	service followed

	log     scrollback
	feed    *feed // nil if nothing is being followed
	loaded  bool  // there has been a first page, maybe empty
	lost    bool  // the feed is waiting for the service
	why     int   // the note that says why the feed ended, 0 if none
	asking  int   // the older page that is being asked for, 0 if none
	asked   int
	blocked bool // an older page failed: do not ask again until the view moves
	query   logs.Query

	staleAt   time.Time // when the log was started again because of an older page
	staleWait time.Duration
	resting   bool // waiting to start again: no more questions until then
	ending    bool // going to the end, which takes the place of all this: likewise

	input textField // Ctrl+A goes to its beginning, as in a shell
	// The line for the filter takes the place of input while it is being written.
	filter    textField
	filtering bool

	past  []string // commands, the oldest first
	index int      // the one that input shows; len(past) is a new one
	draft string   // what was being written before looking at past
	queue []string // commands to send, one at a time so that they keep their order
	busy  bool     // sending current
	// What was being sent the last time, and what went wrong while leaving.
	current string
	failed  []string

	comp completion // Tab
}

type (
	olderMsg struct {
		id     int
		before logs.Cursor
		page   logs.Page
		err    error
	}
	// restartMsg starts following again after feed failed.
	restartMsg struct {
		feed *feed
		from *logs.Cursor
	}
	sentMsg struct {
		text string
		err  error
	}
)

func newConsole(p *i18n.Printer, service followed) consoleScreen {
	c := consoleScreen{service: service, input: textField{Model: textinput.New()}, filter: textField{Model: textinput.New()}}
	c.log.live, c.log.say = true, p.T
	for _, in := range []*textinput.Model{&c.input.Model, &c.filter.Model} {
		in.Prompt = ""
		in.SetVirtualCursor(false)
		in.KeyMap.Paste = key.NewBinding() // the terminal pastes
		in.Focus()
	}
	return c
}

// paint leaves the text as it is, without the colours of the widget.
func (c *consoleScreen) paint() {
	for _, in := range []*textinput.Model{&c.input.Model, &c.filter.Model} {
		in.SetStyles(textinput.Styles{Cursor: textinput.CursorStyle{Shape: tea.CursorBlock, Blink: true}})
	}
}

// open starts following the log the first time.
func (c *consoleScreen) open(m *model) tea.Cmd {
	ask := c.askCompletion(m) // so that the bar can say whether Tab completes
	if c.feed != nil || c.loaded {
		return ask
	}
	return tea.Batch(ask, c.follow(m, nil))
}

// follow goes on from a place, or starts again from the end if it is nil.
func (c *consoleScreen) follow(m *model, from *logs.Cursor) tea.Cmd {
	c.unfollow()
	c.resting, c.ending = false, from == nil
	if c.ending {
		c.asking = 0
	}
	c.feed = follow(m.ctx, c.service, from, c.query)
	c.log.cut = false
	return c.feed.read(m.t.batch)
}

func (c *consoleScreen) unfollow() {
	if c.feed != nil {
		c.feed.cancel()
	}
	c.feed, c.lost = nil, false
}

// load asks for the lines that will be needed soon, and stops following if the new ones
// have no place.
func (c *consoleScreen) load(m *model) tea.Cmd {
	if c.ending {
		return nil
	}
	var cmds []tea.Cmd
	if c.log.cut {
		c.unfollow()
	}
	if c.log.wantsNewer() {
		from := c.log.end
		cmds = append(cmds, c.follow(m, &from))
	}
	if c.log.wantsOlder() && c.asking == 0 && !c.blocked && !c.lost && !c.resting {
		c.asked++
		c.asking = c.asked
		id, ctx, b, before, q := c.asking, m.ctx, c.service, *c.log.top, c.query
		cmds = append(cmds, func() tea.Msg {
			page, err := lastPage(ctx, b, &before, q)
			return olderMsg{id, before, page, err}
		})
	}
	return tea.Batch(cmds...)
}

func (c *consoleScreen) update(m *model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case feedMsg:
		if msg.feed != c.feed {
			return nil
		}
		return c.fed(m, msg)
	case olderMsg:
		if msg.id != c.asking {
			return nil
		}
		c.asking = 0
		switch {
		case msg.err == nil && (c.log.top == nil || *c.log.top != msg.before):
			// The lines that it goes before are not there any more.
		case msg.err == nil:
			c.log.prepend(msg.page, m.now())
		case errors.Is(msg.err, logs.ErrStale):
			return c.startAgain(m)
		default:
			c.blocked = true
			if m.online() && !errors.Is(msg.err, api.ErrInterrupted) {
				m.fail(msg.err)
			}
		}
		return c.load(m)
	case restartMsg:
		if msg.feed == c.feed && (msg.feed != nil || c.resting) {
			return c.follow(m, msg.from)
		}
	case completionMsg:
		return c.gotCompletion(m, msg)
	case knownMsg:
		c.gotKnown(msg)
	case sentMsg:
		if m.left {
			return nil
		}
		c.busy = false
		if msg.err != nil && m.leaving {
			c.failed = append(c.failed, plain(msg.text)+": "+m.explain(msg.err))
		} else if msg.err != nil {
			m.fail(msg.err)
			if c.input.Value() == "" {
				c.write(msg.text)
			}
		}
		if m.leaving && len(c.queue) == 0 {
			return m.quit()
		}
		return c.next(m)
	}
	return nil
}

func (c *consoleScreen) fed(m *model, msg feedMsg) tea.Cmd {
	if msg.lost || msg.back {
		c.lost, c.blocked = msg.lost, false
	}
	if c.why != 0 && (msg.back || msg.page != nil || len(msg.lines) > 0) { // it works again
		if m.note.id == c.why {
			m.note.text = ""
		}
		c.why = 0
	}
	if msg.stale {
		m.fail(api.Fail(0, "cli.lines_missing"))
	}
	if msg.page != nil {
		c.log.reset(*msg.page, m.now())
		c.loaded, c.asking, c.blocked, c.ending = true, 0, false, false
	}
	if len(msg.lines) > 0 {
		c.log.add(msg.lines, m.now())
	}
	if msg.over {
		// The status says the same when it is about the service, if not yet, soon.
		if m.known && m.failures == 0 {
			m.fail(msg.err)
			c.why = m.note.id
		}
		again := restartMsg{feed: c.feed}
		if c.loaded {
			from := c.log.end
			again.from = &from
		}
		return tea.Batch(c.load(m), tea.Tick(m.t.retry, func(time.Time) tea.Msg { return again }))
	}
	next := c.feed.read(m.t.batch)
	return tea.Batch(c.load(m), next)
}

// startAgain is for when the log is not the one that was being shown. If it happens
// again and again, it waits longer each time.
func (c *consoleScreen) startAgain(m *model) tea.Cmd {
	m.fail(api.Fail(0, "cli.lines_missing"))
	if m.now().Sub(c.staleAt) > time.Minute {
		c.staleWait = 0
	}
	wait := c.staleWait
	c.staleAt, c.staleWait = m.now(), min(max(2*wait, time.Second), 30*time.Second)
	c.unfollow()
	c.blocked = true
	if wait == 0 {
		return c.follow(m, nil)
	}
	c.resting = true
	return tea.Tick(wait, func(time.Time) tea.Msg { return restartMsg{} })
}

func (c *consoleScreen) pressed(m *model, k tea.KeyPressMsg) tea.Cmd {
	a := consoleKeys.action(k.String())
	text := a == none // then it is for the text
	// Of the word that had the 2, Enter too: it would send what was left written.
	if (text && k.Text != "" || a == sendLine) && m.now().Before(m.typingTo) {
		m.typingTo = m.now().Add(m.t.typing)
		return nil
	}
	if text {
		return c.edit(k)
	}
	return m.do(a)
}

// edit lets the line that is being written have a key or a paste.
func (c *consoleScreen) edit(msg tea.Msg) (cmd tea.Cmd) {
	if c.filtering {
		return c.filter.take(msg)
	}
	c.input.Model, cmd = c.input.Update(msg)
	return cmd
}

func (c *consoleScreen) paste(m *model, text string) tea.Cmd {
	c.comp.close()
	text = logs.Sanitize(strings.Join(strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' }), " "))
	if len(text)+len(c.input.Value()) > maxCommand {
		m.fail(api.Fail(0, "api.too_large")) // a command cut short could be another one
		return nil
	}
	return c.edit(tea.PasteMsg{Content: text})
}

func (c *consoleScreen) page() int { return max(1, c.log.h-1) }

func (c *consoleScreen) scroll(m *model, rows int) tea.Cmd {
	c.blocked = false
	c.log.scroll(rows)
	c.log.resume = false // if text is being selected, this is what it goes back to
	m.extend()
	return c.load(m)
}

// letGo is for when text is not being selected any more: the log goes back to what it was
// doing.
func (c *consoleScreen) letGo(m *model) tea.Cmd {
	if !c.log.held {
		return nil
	}
	c.log.held = false
	if c.log.resume {
		return c.toEnd(m)
	}
	c.log.live = !c.log.cut && c.log.below() == 0 && c.log.skip == 0
	return c.load(m)
}

func (c *consoleScreen) wheel(m *model, b tea.MouseButton) tea.Cmd {
	switch b {
	case tea.MouseWheelUp:
		return c.scroll(m, -wheelRows)
	case tea.MouseWheelDown:
		return c.scroll(m, wheelRows)
	}
	return nil
}

func (c *consoleScreen) do(m *model, a action) tea.Cmd {
	switch a {
	case sendLine:
		if c.filtering {
			return c.applyFilter(m)
		}
		return c.send(m)
	case previousLine:
		c.recall(c.index - 1)
	case nextLine:
		c.recall(c.index + 1)
	case editFilter:
		c.filtering = !c.filtering
		c.filter.SetValue(c.query.Text)
		c.filter.CursorEnd()
		c.filter.all = false
	case clearFilter:
		return c.choose(m, logs.Query{})
	case nextLevel:
		q := c.query
		levels := []string{"", "WARN", "ERROR"}
		q.Level = levels[(slices.Index(levels, q.Level)+1)%len(levels)]
		return c.choose(m, q)
	case scrollUp:
		return c.scroll(m, -c.page())
	case scrollDown:
		return c.scroll(m, c.page())
	case rowsUp:
		return c.scroll(m, -someRows)
	case rowsDown:
		return c.scroll(m, someRows)
	case scrollToEnd:
		return c.toEnd(m)
	case completeLine:
		return c.completeLine(m)
	case undoCompletion:
		c.undo()
	}
	return nil
}

func (c *consoleScreen) applyFilter(m *model) tea.Cmd {
	q := c.query
	q.Text = c.filter.Value()
	if err := q.Check(); err != nil {
		m.fail(err)
		return nil
	}
	c.filtering = false
	return c.choose(m, q)
}

func (c *consoleScreen) filtered() bool { return c.query != logs.Query{} }

// choose changes the filter, and then the log is another one.
func (c *consoleScreen) choose(m *model, q logs.Query) tea.Cmd {
	if q == c.query {
		return nil
	}
	c.query = q
	c.log.lines, c.log.top, c.loaded, c.asking = nil, nil, false, 0
	c.log.live, c.log.held = true, false
	c.log.settle()
	return c.follow(m, nil)
}

// toEnd shows the newest lines, which may have been dropped.
func (c *consoleScreen) toEnd(m *model) tea.Cmd {
	if c.log.held { // whoever goes there is not selecting any more
		c.log.held, m.sel = false, selection{}
	}
	if c.log.cut {
		return c.follow(m, nil)
	}
	c.log.live = true
	c.log.settle()
	return nil
}

func (c *consoleScreen) send(m *model) tea.Cmd {
	text := c.input.Value()
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if len(c.past) == 0 || c.past[len(c.past)-1] != text {
		c.past = append(c.past, text)
		c.past = c.past[max(0, len(c.past)-maxPast):]
	}
	c.index, c.draft = len(c.past), ""
	c.input.Reset()
	c.queue = append(c.queue, text)
	m.note.text = ""
	return tea.Batch(c.toEnd(m), c.next(m))
}

// sending reports whether there are commands that have no answer yet.
func (c *consoleScreen) sending() bool { return c.busy || len(c.queue) > 0 }

func (c *consoleScreen) waiting() string { return plain(strings.Join(c.queue, " · ")) }

func (c *consoleScreen) next(m *model) tea.Cmd {
	if c.busy || len(c.queue) == 0 {
		return nil
	}
	text := c.queue[0]
	c.queue, c.busy, c.current = c.queue[1:], true, text
	ctx, b := m.ctx, c.service
	return func() tea.Msg {
		_, err := b.Command(ctx, text) // the log shows the answer
		return sentMsg{text, err}
	}
}

// recall shows a command of the past, or what was being written after the last one.
func (c *consoleScreen) recall(i int) {
	if c.filtering || i < 0 || i > len(c.past) {
		return
	}
	if c.index == len(c.past) {
		c.draft = c.input.Value()
	}
	if c.index = i; i == len(c.past) {
		c.write(c.draft)
		return
	}
	c.write(c.past[i])
}

func (c *consoleScreen) write(text string) {
	c.input.SetValue(text)
	c.input.CursorEnd()
}

func (c *consoleScreen) resize(m *model) tea.Cmd {
	p := m.parts()
	c.log.resize(p.w, p.h-2)
	return c.load(m)
}

// hints are the keys of the bar, the most important first.
func (c *consoleScreen) hints(m *model) []hint {
	tabs := consoleKeys.hint(goToTabs, m.p.T("tui.tabs"))
	server := everywhereKeys.hint(openMenu, m.p.T("tui.server"))
	level := consoleKeys.hint(nextLevel, m.p.T("tui.level"))
	mouse := everywhereKeys.hint(toggleMouse, m.mouseLabel())
	quitting := alwaysKeys.hint(quit, m.p.T("tui.quit"))
	// What is written is what has the focus, and Enter sends it. The way out, to the
	// tabs, is never left out: Tab completes here, so it is not what anyone would guess.
	// How to filter the log is kept longer than the rest.
	// Where even those do not fit, Enter and then Ctrl+C are named by their keys alone.
	tabs = tabs.kept()
	tabs.bare, quitting.bare = true, true
	send := consoleKeys.hint(sendLine, m.p.T("tui.send")).kept()
	send.bare = true
	if c.filtering {
		send.label = m.p.T("tui.apply")
		hints := append([]hint{send}, m.escapeHint()...)
		return append(hints, level, tabs, mouse, server, quitting)
	}
	hints := append([]hint{send}, m.escapeHint()...)
	if c.comp.data != nil {
		hints = append(hints, consoleKeys.hint(completeLine, m.p.T("tui.complete")).kept())
	}
	return append(hints, consoleKeys.hint(editFilter, m.p.T("tui.filter")).kept(), tabs,
		hint{key: consoleKeys.pair(rowsUp, rowsDown), label: m.p.T("tui.scroll"), do: rowsUp},
		consoleKeys.hint(previousLine, m.p.T("tui.previous")),
		level, mouse, server, quitting,
	)
}

// title says all that decides which lines are shown. w is the room for it.
func (c *consoleScreen) title(m *model, w int) string {
	state := m.p.T("tui.live")
	switch {
	case c.lost || !m.online():
		state = m.p.T("tui.offline")
	case !c.log.atEnd():
		state = m.p.T("tui.history")
	case m.phase() != supervisor.Running:
		_, words := present.Phase(m.p, m.st)
		state = plain(words)
	}
	title := m.p.T("tui.console") + " · " + state
	if c.filtered() {
		title += " · " + m.p.T("tui.filtered") + " "
	}
	if c.query.Level != "" {
		title += m.p.T("tui.or_worse", c.query.Level)
	}
	if c.query.Text != "" {
		if c.query.Level != "" {
			title += " · "
		}
		title += "«" + fit(plain(c.query.Text), max(1, w-width(title)-2)) + "»"
	}
	return title
}

// view is the log, a line that says if there is more below, and what is being written.
func (c *consoleScreen) view(m *model, w, h int) (title string, b block) {
	// The notices take rows of the log, and they change by themselves.
	c.log.resize(w, max(0, h-2))
	switch {
	case len(c.log.lines) > 0:
		b = c.log.view(m.look)
	case !m.online():
		b = m.problem(w)
	case !c.loaded:
		b.add(m.look.dim.Render(m.p.T("tui.loading")))
	case c.filtered():
		text := m.p.T("tui.no_match")
		if a, _ := m.escape(); a == clearFilter {
			text += " " + m.p.T("tui.clears_filter", escShown)
		}
		for _, row := range wrap(text, w) {
			b.add(m.look.dim.Render(row))
		}
	default:
		b.add(m.look.dim.Render(m.p.T("tui.empty_log")))
	}
	for len(b.rows) < h-2 {
		b.add("")
	}
	b.crop(h - 2)
	switch {
	case h >= 2 && c.comp.cycling():
		b.place(c.candidates(m, w), 0)
	case h >= 2 && c.comp.hint != "":
		b.place(c.hinted(m, w), 0)
	case h >= 2:
		b.place(c.divider(m, w), 0)
	}
	b.place(c.prompt(m, w), 0)
	return c.title(m, w-2), b
}

// divider says at its right if there is more below, and how to go there.
func (c *consoleScreen) divider(m *model, w int) block {
	if c.log.atEnd() || len(c.log.lines) == 0 {
		return block{rows: []string{m.look.dim.Render(strings.Repeat("─", w))}}
	}
	text := m.p.T("tui.more_below")
	if !c.log.cut {
		if n := c.log.news(); n > 0 {
			text = m.count("tui.new_lines", n)
		} else if n := c.log.below(); n > 0 {
			text = m.count("tui.lines_below", n)
		}
	}
	text = "↓ " + text
	if a, _ := m.escape(); a == scrollToEnd {
		text += " · " + escShown
	} else if !m.tabbing {
		text += " · " + consoleKeys.shown(scrollToEnd)
	}
	text = fit(text, max(1, w-6))
	x := max(0, w-width(text)-3)
	row := m.look.dim.Render(strings.Repeat("─", max(0, x-1))+" ") + m.look.yellow.Render(text) + m.look.dim.Render(" ──")
	return block{rows: []string{fit(row, w)}, zones: []zone{{x0: x, text: text, do: scrollToEnd}}}
}

func (c *consoleScreen) prompt(m *model, w int) block {
	in, label := &c.input, "› "
	if c.filtering {
		in, label = &c.filter, m.p.T("tui.filter_prompt")+" › "
	}
	return in.prompt(m.look.cyan.Render(label), w)
}
