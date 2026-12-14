// Package tui is the interface that mcsctl shows in a terminal. It only talks to the
// service, so closing it changes nothing.
package tui

import (
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// Backend is the service.
type Backend interface {
	Status(context.Context) (api.Status, error)
	StatusWithPlayers(context.Context) (api.Status, error)
	Start(context.Context) error
	Stop(context.Context) error
	Restart(context.Context) error
	Kill(context.Context) error
	Command(context.Context, string) ([]string, error)
	Logs(context.Context, *logs.Cursor, int) (logs.Page, error)
	LogsMatching(context.Context, *logs.Cursor, logs.Query, int) (logs.Page, error)
	Follow(context.Context, logs.Cursor, func(logs.Line) error) error
}

var _ Backend = (*api.Client)(nil)

// Run shows the interface until the person leaves or ctx ends, and then restores the
// terminal. Operations in progress go on in the service.
func Run(ctx context.Context, b Backend, p *i18n.Printer, mouse bool) error {
	inner, cancel := context.WithCancel(ctx)
	defer cancel()
	env := os.Environ()
	if os.Getenv("NO_COLOR") != "" { // any value counts, not only the true ones
		env = append(env, "NO_COLOR=1")
	}
	_, err := tea.NewProgram(newModel(inner, b, p, mouse), tea.WithContext(ctx), tea.WithEnvironment(env)).Run()
	if errors.Is(err, tea.ErrProgramPanic) {
		time.Sleep(panicTime) // another goroutine is writing what happened
	}
	if ctx.Err() != nil || errors.Is(err, tea.ErrInterrupted) {
		return nil
	}
	return err
}

const panicTime = 500 * time.Millisecond

// timing is how long things take. The tests change it.
type timing struct {
	poll    time.Duration // between one status and the next
	retry   time.Duration // the same while there is no service
	players time.Duration // between one question about the players and the next: Minecraft logs each one
	again   time.Duration // the same on coming back to the summary
	call    time.Duration // the most that a status can take
	note    time.Duration // that good news is shown
	// doubleClick is the most between the two clicks of one.
	doubleClick time.Duration
	batch       time.Duration // that lines of the log are gathered before they are shown
}

type screen int

const (
	summary screen = iota
	console
)

type model struct {
	ctx  context.Context
	b    Backend
	p    *i18n.Printer
	now  func() time.Time
	t    timing
	look look
	// What decides look.
	dark     bool
	complete lipgloss.CompleteFunc

	width, height int
	screen        screen
	mouse         bool
	resumed       chan struct{} // closed on coming back from a suspension; nil if there is none

	st       api.Status
	known    bool  // there has been a status
	err      error // why there is not one now
	failures int   // in a row
	polling  bool
	again    bool // ask for another status as soon as this one comes
	polls    int  // only the timer of the last one counts
	players  players

	ops     []operation
	opCount int
	ask     *question
	note    note
	beating bool // there is a timer for what changes every second

	console consoleScreen
}

func newModel(ctx context.Context, b Backend, p *i18n.Printer, mouse bool) *model {
	m := &model{
		ctx: ctx, b: b, p: p, now: time.Now, mouse: mouse, dark: true, complete: lipgloss.Complete(0),
		t: timing{
			poll: 2 * time.Second, retry: time.Second, players: 10 * time.Second, again: 2 * time.Second,
			doubleClick: 500 * time.Millisecond, call: 3 * time.Second, note: 6 * time.Second, batch: 40 * time.Millisecond,
		},
	}
	m.console = newConsole(p)
	m.paint()
	return m
}

func (m *model) paint() {
	m.look = newLook(m.dark, m.complete)
	m.console.paint()
}

func (m *model) Init() tea.Cmd { return tea.Batch(tea.RequestBackgroundColor, m.poll()) }

type (
	pollMsg   int
	statusMsg struct {
		st  api.Status
		err error
	}
	beatMsg struct{}
)

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := m.update(msg)
	return m, tea.Batch(cmd, m.beat())
}

func (m *model) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m.console.resize(m)
	case tea.ColorProfileMsg:
		m.complete = lipgloss.Complete(msg.Profile)
		m.paint()
	case tea.BackgroundColorMsg:
		m.dark = msg.IsDark()
		m.paint()
	case tea.ResumeMsg:
		if m.resumed != nil {
			close(m.resumed)
			m.resumed = nil
		}
		return m.poll()
	case tea.KeyPressMsg:
		return m.pressed(msg)
	case tea.PasteMsg:
		if m.screen == console {
			return m.console.paste(m, msg.Content)
		}
	case tea.MouseClickMsg:
		if msg.Button == tea.MouseLeft {
			page := m.page()
			return m.clicked(page.at(msg.X, msg.Y))
		}
	case tea.MouseWheelMsg:
		if m.screen == console {
			return m.console.wheel(m, msg.Button)
		}
	case pollMsg:
		if int(msg) == m.polls {
			return m.poll()
		}
	case statusMsg:
		return m.gotStatus(msg)
	case playersMsg:
		m.gotPlayers(msg)
	case doneMsg:
		return m.done(msg)
	case noteMsg:
		if int(msg) == m.note.id {
			m.note.text = ""
		}
	case beatMsg:
		m.beating = false
	case feedMsg, olderMsg, restartMsg, sentMsg:
		return m.console.update(m, msg)
	}
	return nil
}

// poll asks for the status, unless that is being done.
func (m *model) poll() tea.Cmd {
	if m.polling {
		m.again = true
		return nil
	}
	m.polling, m.again = true, false
	m.polls++
	ctx, b, limit := m.ctx, m.b, m.t.call
	return func() tea.Msg {
		call, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		st, err := b.Status(call)
		if errors.Is(err, context.DeadlineExceeded) {
			err = api.Fail(0, "cli.no_answer")
		}
		return statusMsg{st, err}
	}
}

func (m *model) gotStatus(msg statusMsg) tea.Cmd {
	m.polling = false
	var cmds []tea.Cmd
	wait := m.t.poll
	if msg.err != nil {
		m.err = msg.err
		m.failures++
		wait = m.t.retry
		if !m.online() {
			m.ask = nil
		}
	} else {
		cmds = append(cmds, m.setStatus(msg.st))
	}
	if m.again {
		return tea.Batch(append(cmds, m.poll())...)
	}
	id := m.polls
	return tea.Batch(append(cmds, tea.Tick(wait, func(time.Time) tea.Msg { return pollMsg(id) }))...)
}

func (m *model) setStatus(st api.Status) tea.Cmd {
	started := m.phase() != supervisor.Running || !m.st.Since.Equal(st.Since)
	m.st, m.known, m.err, m.failures = st, true, nil, 0
	if m.ask != nil && !m.ask.applies(m) {
		m.ask = nil
	}
	if m.phase() != supervisor.Running {
		m.players.forget()
		return nil
	}
	if started {
		m.players.forget()
	}
	return m.askPlayers(started)
}

// online reports whether what is known of the server can be shown. One failure alone
// is not enough to hide it: when the service is updated it goes away for a moment.
func (m *model) online() bool { return m.known && m.failures < 2 }

func (m *model) phase() supervisor.Phase {
	if !m.known {
		return ""
	}
	return supervisor.Phase(m.st.Phase)
}

// beat keeps the seconds moving while somebody waits for something.
func (m *model) beat() tea.Cmd {
	waiting := len(m.ops) > 0 || m.online() && (m.phase() == supervisor.Starting || m.phase() == supervisor.Stopping)
	if m.beating || !waiting {
		return nil
	}
	m.beating = true
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return beatMsg{} })
}

// suspend gives the terminal back to the shell. Without one, as in ssh -t HOST mcsctl,
// the system does not stop the program, which would wait for ever for the signal to
// continue. So it sends that signal to itself. If it does stop, so does this, and the
// shell is the one that sends it.
func (m *model) suspend() tea.Cmd {
	if m.resumed != nil {
		return nil
	}
	resumed := make(chan struct{})
	m.resumed = resumed
	return func() tea.Msg {
		go func() {
			for {
				select {
				case <-resumed:
					return
				case <-time.After(time.Second):
					syscall.Kill(os.Getpid(), syscall.SIGCONT)
				}
			}
		}()
		return tea.SuspendMsg{}
	}
}

func (m *model) pressed(k tea.KeyPressMsg) tea.Cmd {
	if a := everywhereKeys.action(k.String()); a != none {
		return m.do(a)
	}
	if m.screen == console {
		return m.console.pressed(m, k)
	}
	keys := summaryKeys
	if m.ask != nil {
		keys = questionKeys
	}
	return m.do(keys.action(strings.ToLower(k.String())))
}

// clicked is do, but the second click of a double one does not answer what the first
// one asked.
func (m *model) clicked(a action) tea.Cmd {
	if a == yes && m.ask != nil && m.now().Sub(m.ask.at) < m.t.doubleClick {
		return nil
	}
	return m.do(a)
}

// do is the same for a key and for a click.
func (m *model) do(a action) tea.Cmd {
	switch a {
	case openSummary:
		if m.screen != summary {
			m.screen = summary
			return m.askPlayers(m.now().Sub(m.players.asked) >= m.t.again)
		}
	case openConsole:
		m.screen, m.ask = console, nil
		return m.console.open(m)
	case askStart:
		if m.online() && !m.alive() {
			return m.operate("start")
		}
	case askStop, askRestart, askForce:
		if q := (&question{kind: a, at: m.now()}); q.applies(m) {
			m.ask, m.note.text = q, ""
		}
	case yes:
		return m.confirm()
	case no:
		m.ask = nil
	case clearNote:
		m.note.text = ""
	case suspend:
		return m.suspend()
	case toggleMouse:
		m.mouse = !m.mouse
	case quit:
		return tea.Quit
	default:
		return m.console.do(m, a)
	}
	return nil
}

func (m *model) View() tea.View {
	page := m.page()
	v := tea.NewView(strings.Join(page.rows, "\n"))
	v.AltScreen = true
	if m.mouse {
		v.MouseMode = tea.MouseModeCellMotion
	}
	v.Cursor = page.cursor
	return v
}

const (
	minWidth, minHeight = 20, 8
	roomy               = 16 // rows from which there is space between the parts
)

// page is all that the terminal shows. It only depends on the model, so a click finds
// the same zones that were drawn.
func (m *model) page() block {
	w, h := m.width, m.height
	if w <= 0 || h <= 0 {
		return block{}
	}
	var b block
	if w < minWidth || h < minHeight {
		rows := wrap(m.p.T("tui.small"), w)
		b.add(rows[:min(len(rows), h)]...)
		return b
	}
	parts := m.parts()
	b.place(m.tabs(), parts.margin)
	if h >= roomy {
		b.add("")
	}
	var body block
	title := ""
	if m.screen == console {
		title, body = m.console.view(m, parts.w, parts.h)
	} else {
		title, body = m.summary(parts.w, parts.h)
	}
	b.place(m.look.frame(title, body, w-2*parts.margin, parts.h+2), parts.margin)
	b.place(block{rows: parts.notices}, parts.margin)
	b.place(parts.keys, parts.margin)
	for i, row := range b.rows {
		b.rows[i] = fit(strings.Repeat(" ", parts.margin)+row, w)
	}
	return b
}

// parts is how the terminal is shared out. w and h are the inside of the frame.
type parts struct {
	margin, w, h int
	notices      []string
	keys         block
}

func (m *model) parts() parts {
	var p parts
	if m.width >= 60 {
		p.margin = 1
	}
	full := m.width - 2*p.margin
	p.w = full - 4
	most, gap := 1, 0
	if m.height >= roomy {
		most, gap = 3, 1
	}
	p.keys = m.look.bar(m.hints(), full, most)
	p.notices = m.notices(full, max(1, m.height/6))
	for len(p.notices) < gap {
		p.notices = append(p.notices, "")
	}
	p.h = m.height - 1 - gap - 2 - len(p.notices) - len(p.keys.rows)
	for p.h < 1 && len(p.notices) > 0 {
		p.notices = p.notices[1:]
		p.h++
	}
	p.h = max(p.h, 0)
	return p
}

func (m *model) tabs() block {
	var b block
	row, x := "", 0
	for i, name := range []string{m.p.T("tui.summary"), m.p.T("tui.console")} {
		text, style := " "+string(rune('1'+i))+" "+name+" ", m.look.dim
		if screen(i) == m.screen {
			style = m.look.tab
		}
		b.zones = append(b.zones, zone{x, x + width(text), 0, openSummary + action(i)})
		row += style.Render(text) + " "
		x += width(text) + 1
	}
	b.add(strings.TrimSuffix(row, " "))
	return b
}

// hints are the keys of the bottom bar.
func (m *model) hints() []hint {
	if m.screen == console {
		return m.console.hints(m)
	}
	return m.summaryHints()
}
