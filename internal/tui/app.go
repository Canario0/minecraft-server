// SPDX-License-Identifier: GPL-3.0-only

// Package tui is the interface that mcsctl shows in a terminal. It only talks to the
// service, so closing it changes nothing.
package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// Options are how the interface begins.
type Options struct {
	Mouse   bool // to use the mouse
	Console bool // to begin in the console and not in the summary
	// Setup is to begin in the onboarding, which says so if there is a server already.
	// Without it, the onboarding is where the interface begins when there is no server.
	Setup bool
}

// Run shows the interface until the person leaves or ctx ends, and then restores the
// terminal. Operations in progress go on in the service. What was left to do is written to
// out afterwards.
func Run(ctx context.Context, b Backend, p *i18n.Printer, o Options, out io.Writer) error {
	inner, cancel := context.WithCancel(ctx)
	defer cancel()
	env := os.Environ()
	if os.Getenv("NO_COLOR") != "" { // any value counts, not only the true ones
		env = append(env, "NO_COLOR=1")
	}
	m := newModel(inner, b, p, o.Mouse)
	if o.Console {
		m.begin(console)
	}
	m.wantSetup = o.Setup
	_, err := tea.NewProgram(m, tea.WithContext(ctx), tea.WithEnvironment(env), tea.WithOutput(indexed{os.Stdout})).Run()
	fmt.Fprint(out, m.goodbye())
	if errors.Is(err, tea.ErrProgramPanic) {
		time.Sleep(panicTime) // another goroutine is writing what happened
	}
	if ctx.Err() != nil || errors.Is(err, tea.ErrInterrupted) {
		return nil
	}
	return err
}

const panicTime = 500 * time.Millisecond

// indexed moves down a row with an index (ESC D) where the renderer writes a line feed.
// The renderer counts on staying in the same column, and a line feed goes back to the
// first one where the tty maps it (onlcr) or the terminal does (LNM, xterm.js convertEol).
type indexed struct{ *os.File }

func (f indexed) Write(p []byte) (int, error) {
	if _, err := f.File.Write(bytes.ReplaceAll(p, []byte("\n"), []byte(ansi.Index))); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (f indexed) WriteString(s string) (int, error) { return f.Write([]byte(s)) }

// timing is how long things take. The tests change it.
type timing struct {
	poll    time.Duration // between one status and the next
	busy    time.Duration // the same while something is being done
	beat    time.Duration // between one turn of the spinner and the next
	retry   time.Duration // the same while there is no service
	players time.Duration // between one question about the players and the next: Minecraft logs each one
	again   time.Duration // the same on coming back to the summary
	call    time.Duration // the most that a status can take
	setting time.Duration // the same for the settings: reading them, and saving a change
	leave   time.Duration // the most to send what is waiting before leaving
	note    time.Duration // that good news is shown
	answer  time.Duration // from when a pop-up opens until Enter counts: the key or the click may be of something else
	settle  time.Duration // the same from when the focus moves: what is pasted is faster
	brief   time.Duration // that a pop-up says that it has gone well
	batch   time.Duration // that lines of the log are gathered before they are shown
	copied  time.Duration // that what to do if it cannot be pasted is shown
	click   time.Duration // the most between the clicks of a double one
	creep   time.Duration // between one step and the next while text is dragged past the edge
	relearn time.Duration // between questions for the commands of the game while the service has none
	// typing is the most between the keys of somebody who writes. What comes that soon
	// after the 2 that opened the Console, and after each other, was not written for it.
	typing time.Duration
}

type screen int

const (
	summary screen = iota
	console
	playersTab
	modsTab // only with a loader that has mods or plugins
	backupsTab
	updatesTab
	settingsTab
	screens // how many tabs there are
	// onboarding is not a tab: it takes the place of all of them until there is a server.
	onboarding = screens
)

type model struct {
	ctx    context.Context
	server Server
	p      *i18n.Printer
	now    func() time.Time
	t      timing
	look   look
	// What decides look.
	dark     bool
	complete lipgloss.CompleteFunc

	// What is drawn, and where the terminal is larger, how far into it.
	width, height int
	padX, padY    int
	screen        screen
	mouse         bool
	resumed       chan struct{} // closed on coming back from a suspension; nil if there is none

	st       api.Status
	known    bool  // there has been a status
	err      error // why there is not one now
	failures int   // in a row
	polling  bool
	leaving  bool // as soon as what is waiting has been sent
	left     bool
	again    bool // ask for another status as soon as this one comes
	polls    int  // only the timer of the last one counts
	looked   int  // the last one that had an answer
	settled  int  // the first one that knows that what was asked for here has ended
	players  players

	ops     []operation
	opCount int
	asked   map[string]bool // the IDs of the stops and restarts of this interface
	note    note
	beating bool // there is the timer of the spinner
	turn    int  // how many times it has turned

	popup     *popup
	hand      hand      // what the person does, while it is being done
	clicks    clicks    // the last ones, on one place
	following *progress // the last stop or restart that somebody has looked at here
	// tabbing is whether the focus is on the tabs, and not on what the tab shows. The
	// summary has nothing else to have it.
	tabbing bool
	chosen  screen // the one that Enter opens then; screens is the state of the server
	barTop  int    // the first row of the keys, as last drawn
	// summaryTop is the first row of the summary that is seen, when it does not all fit
	// in the summaryRows that it had the last time.
	summaryTop, summaryRows int
	summaryMore             bool // it did not all fit
	// Enter does not count until released, nor Space until spaced: it is still held down, or
	// it was for a pop-up that has just closed by itself.
	released, spaced time.Time
	typingTo         time.Time // until when what is written is of what was being written before the Console

	console consoleScreen
	// ob is the onboarding, while it is shown. wantSetup is for opening it even if there
	// is a server.
	ob          *onboardingScreen
	wantSetup   bool
	installer   installer // what the onboarding is given when it opens
	maintenance Maintenance
	room        [2]int // the rows from which and up to which a wide pop-up goes, if it fits; none if equal
	sel         selection
	armed       armed
	creeps      int // only the timer of the last one counts

	roster   playersScreen
	settings settingsScreen
	backups  backupsScreen
	updates  updatesScreen
	mods     modsScreen
	run      *opRun // the last backup, restore, deletion, update or change of version asked for from here
	deleted  bool   // the server was deleted from here: when the status says so, the onboarding opens
}

func newModel(ctx context.Context, b Backend, p *i18n.Printer, mouse bool) *model {
	m := &model{
		asked: map[string]bool{},
		ctx:   ctx, server: b, p: p, now: time.Now, mouse: mouse, dark: true, complete: lipgloss.Complete(0),
		t: timing{
			poll: 2 * time.Second, busy: 500 * time.Millisecond, beat: 250 * time.Millisecond, retry: time.Second, players: 10 * time.Second, again: 2 * time.Second,
			settle: 100 * time.Millisecond, brief: 2500 * time.Millisecond,
			answer: 700 * time.Millisecond, typing: 300 * time.Millisecond, call: 3 * time.Second, setting: 3 * time.Second, note: 6 * time.Second, leave: 3 * time.Second, batch: 40 * time.Millisecond,
			copied: 15 * time.Second, click: 400 * time.Millisecond, creep: 50 * time.Millisecond, relearn: 30 * time.Second,
		},
	}
	m.console = newConsole(p, b)
	m.settings = newSettings(b)
	m.roster.service, m.mods.service, m.backups.service, m.updates.service = b, b, b, b
	m.installer, m.maintenance = b, b
	m.begin(summary)
	m.paint()
	return m
}

// begin is the tab that the interface opens with.
func (m *model) begin(s screen) { m.screen, m.chosen, m.tabbing = s, s, s == summary }

func (m *model) paint() {
	m.look = newLook(m.dark, m.complete)
	m.console.paint()
}

func (m *model) Init() tea.Cmd {
	cmds := []tea.Cmd{tea.RequestBackgroundColor, m.poll()}
	if m.screen == console {
		cmds = append(cmds, m.console.open(m))
	}
	return tea.Batch(cmds...)
}

type (
	pollMsg   int
	statusMsg struct {
		st  api.Status
		err error
	}
	leaveMsg struct{} // there is no more time to send what is waiting
)

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m.hand = handOf(msg)
	defer func() { m.hand = hand{} }()
	cmd := m.update(msg)
	return m, tea.Batch(cmd, m.followed(), m.keepPopup(), m.keepSelection(), m.beat())
}

// hand is what the person does: a key, or something with the mouse. It is empty for what
// happens by itself.
type hand struct {
	key   string
	mouse bool
}

func handOf(msg tea.Msg) hand {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return hand{key: keyOf(msg).String()}
	case tea.MouseMsg:
		return hand{mouse: true}
	}
	return hand{}
}

func (m *model) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = min(msg.Width, maxWidth), min(msg.Height, maxHeight)
		m.padX, m.padY = (msg.Width-m.width)/2, (msg.Height-m.height)/2
		m.settings.seenButtons = false // until they are drawn at this size
		if m.ob != nil {
			m.ob.free = false // where the focus was seen is not known at this size
		}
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
		return m.pressed(keyOf(msg))
	case tea.PasteMsg:
		switch {
		case m.popup != nil && m.popup.field:
			m.pasteInPopup(msg.Content)
		case m.popup != nil:
			m.popup.typed(m.now(), m.t.answer)
		case m.screen == console && !m.leaving && !m.tabbing:
			return m.console.paste(m, msg.Content)
		case m.screen == settingsTab && !m.leaving && !m.tabbing:
			m.settings.paste(msg.Content)
		case m.screen == modsTab && m.mods.filtering && !m.leaving && !m.tabbing:
			m.mods.paste(msg.Content)
		case m.screen == onboarding && !m.leaving:
			return m.onboardingPaste(msg.Content)
		}
	case tea.MouseClickMsg:
		if msg.Button == tea.MouseLeft {
			return m.mouseDown(msg.X-m.padX, msg.Y-m.padY)
		}
	case tea.MouseMotionMsg:
		if msg.Button == tea.MouseLeft {
			return m.mouseMoved(msg.X-m.padX, msg.Y-m.padY)
		}
	case tea.MouseReleaseMsg:
		if msg.Button == tea.MouseLeft || msg.Button == tea.MouseNone { // some do not say which
			return m.mouseUp(msg.X-m.padX, msg.Y-m.padY)
		}
	case creepMsg:
		return m.creep(msg)
	case tea.MouseWheelMsg:
		if m.screen == console && m.popup == nil {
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
	case cancelMsg:
		return m.gotCancel(msg)
	case popupMsg:
		m.expired(msg)
	case noteMsg:
		if int(msg) == m.note.id {
			m.note.text = ""
		}
	case leaveMsg:
		return m.quit()
	case beatMsg:
		m.beating = false
		m.turn++
	case feedMsg, olderMsg, restartMsg, sentMsg, completionMsg, knownMsg:
		return m.console.update(m, msg)
	case settingsMsg, savedMsg, leftOutMsg, fileMsg, editedMsg, fileSavedMsg:
		return m.settings.update(m, msg)
	case backupsMsg, keptMsg, deletedMsg, freedMsg, backupCancelMsg:
		return m.backups.update(m, msg)
	case updatesMsg, pickedMsg:
		return m.updates.update(m, msg)
	case rosterMsg:
		return m.roster.update(m, msg)
	case maintenanceMsg:
		msg.d.got(m, msg)
	case modsMsg, modCheckMsg:
		return m.mods.update(m, msg)
	case foundMsg:
		msg.d.got(m, msg)
	case cardMsg:
		msg.d.got(m, msg)
	case plannedMsg:
		msg.p.got(m, msg)
		return nil
	case configMsg:
		if m.ob != nil {
			m.ob.gotConfig(msg)
		}
	case optionsMsg:
		if m.ob != nil {
			return m.ob.gotOptions(m, msg)
		}
	case planMsg:
		if m.ob != nil {
			return m.ob.gotPlan(m, msg)
		}
	case setupModsMsg:
		if m.ob != nil {
			m.ob.gotMods(msg)
		}
	case versionsMsg:
		if m.ob != nil {
			return m.ob.gotVersions(m, msg)
		}
	case setupMsg:
		return m.gotSetup(msg)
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
	ctx, b, limit := m.ctx, m.server, m.t.call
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
	m.looked = m.polls
	var cmds []tea.Cmd
	wait := m.t.poll
	if msg.err != nil {
		m.err = msg.err
		m.failures++
		wait = m.t.retry
	} else {
		cmds = append(cmds, m.setStatus(msg.st), m.followMaintenance(), m.roster.refresh(m), m.settings.refresh(m), m.backups.refresh(m), m.updates.refresh(m), m.mods.refresh(m))
		if m.busy() {
			wait = min(wait, m.t.busy)
		}
	}
	if m.again {
		return tea.Batch(append(cmds, m.poll())...)
	}
	id := m.polls
	return tea.Batch(append(cmds, tea.Tick(wait, func(time.Time) tea.Msg { return pollMsg(id) }))...)
}

func (m *model) setStatus(st api.Status) tea.Cmd {
	started := m.phase() != supervisor.Running || !m.st.Since.Equal(st.Since)
	first := !m.known
	m.st, m.known, m.err, m.failures = st, true, nil, 0
	other := m.console.otherGame(m, st.GameVersion)
	if m.deleted && st.Setup != "" {
		m.deleted = false
		other = tea.Batch(other, m.openOnboarding())
	}
	// Somebody who has no server yet, or who is creating it, sees how; and also who
	// asked for it, with one or not.
	if first && m.screen == summary && (m.wantSetup || st.Setup != "" || st.Operation != nil && st.Operation.Name == "setup") {
		other = tea.Batch(other, m.openOnboarding())
	}
	if m.phase() != supervisor.Running {
		m.players.forget()
		return other
	}
	if started {
		m.players.forget()
	}
	return tea.Batch(other, m.askPlayers(started))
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

// busy reports whether something is being done, by this person or by another.
func (m *model) busy() bool { return len(m.ops) > 0 || m.online() && m.st.Operation != nil }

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
	name := k.String()
	if a := alwaysKeys.action(name); a != none && (a != quit || m.popup == nil) { // a pop-up is answered first
		return m.do(a)
	}
	if name == "enter" && m.popup == nil && m.now().Before(m.released) {
		m.release()
		return nil
	}
	if m.popup == nil && m.now().Before(m.spaced) {
		if name == "space" && !m.writing() {
			m.releaseSpace()
			return nil
		}
		m.spaced = time.Time{} // another key: it is not held down any more
	}
	if m.leaving {
		return nil
	}
	if m.popup != nil {
		return m.popupPressed(k)
	}
	if m.screen == onboarding {
		return m.onboardingPressed(k) // the menu of the server is not for a server being set up
	}
	if c := &m.console; c.comp.hint != "" && consoleKeys.action(name) != completeLine {
		c.comp.hint = "" // it was for that place of the line
	}
	if c := &m.console; c.comp.undoable() && name != escKey && consoleKeys.action(name) != completeLine {
		// Whatever else is pressed keeps the candidate that is written. Enter only that,
		// while they are shown: the next one sends.
		cycling := c.comp.cycling()
		c.comp.close()
		if cycling && m.screen == console && consoleKeys.action(name) == sendLine {
			return nil
		}
	}
	if a := everywhereKeys.action(name); a != none {
		return m.do(a)
	}
	if name == escKey {
		a, _ := m.escape()
		return m.do(a)
	}
	if m.tabbing {
		a := tabKeys.action(name)
		if a == leaveTabs && m.screen == summary {
			return nil // it has nothing else to go to
		}
		return m.byKey(a)
	}
	if m.screen == console {
		return m.console.pressed(m, k)
	}
	if m.screen == settingsTab {
		return m.settings.pressed(m, k)
	}
	if m.screen == backupsTab {
		return m.byKey(backupsKeys.action(name))
	}
	if m.screen == updatesTab {
		return m.byKey(updatesKeys.action(name))
	}
	if m.screen == playersTab {
		return m.byKey(playersKeys.action(name))
	}
	if m.screen == modsTab && m.mods.filtering {
		return m.mods.typed(m, k)
	}
	if m.screen == modsTab {
		return m.byKey(modsKeys.action(name))
	}
	return nil
}

// keyOf is a key without the text that some terminals send with Enter, Tab or Esc, as
// "\r" or "\t": that is not text, and the key is named by what it is, as "enter". Else
// Enter would be written in the Console instead of sending what is there.
func keyOf(k tea.KeyPressMsg) tea.KeyPressMsg {
	if strings.ContainsFunc(k.Text, unicode.IsControl) {
		k.Text = ""
	}
	return k
}

// byKey is do for a key outside the Console. A key that opens it may be part of a word.
func (m *model) byKey(a action) tea.Cmd {
	if s, ok := m.numbered(a); ok && s == console && m.screen != console {
		m.typingTo = m.now().Add(m.t.typing)
	}
	return m.do(a)
}

// release is for when Enter or Space has just done something that the next one would not:
// nobody has asked for a second one until there is a pause.
func (m *model) release() {
	m.released = m.now().Add(m.t.answer)
	m.releaseSpace()
}

// writing is whether what is typed goes to a line that is being written.
func (m *model) writing() bool {
	switch m.screen {
	case console:
		return !m.tabbing
	case settingsTab:
		return m.settings.edit != nil
	case modsTab:
		return m.mods.filtering && !m.tabbing
	case onboarding:
		return m.onboardingView() == viewForm && m.ob.focused(m).texts
	}
	return false
}

func (m *model) releaseSpace() { m.spaced = m.now().Add(m.t.answer) }

// escape is what Esc does now, apart from closing a pop-up, and how it is called. It only
// undoes one step, and never changes the tab or what is being written.
func (m *model) escape() (a action, label string) {
	c := &m.console
	switch {
	case m.tabbing && (m.screen != summary || m.chosen != summary):
		return leaveTabs, m.p.T("tui.back")
	case m.screen == settingsTab && m.settings.edit != nil:
		return cancelSetting, m.p.T("tui.cancel")
	case m.screen == settingsTab && m.settings.button != noButton:
		return leaveButtons, m.p.T("tui.back")
	case m.screen == backupsTab && m.backups.button != 0:
		return leaveBackupButtons, m.p.T("tui.back")
	case m.screen == playersTab && m.roster.button != 0:
		return leavePlayerButtons, m.p.T("tui.back")
	case m.screen == modsTab && m.mods.button != 0:
		return leaveModButtons, m.p.T("tui.back")
	case m.screen == modsTab && m.mods.filter.Value() != "":
		return modFilterBack, m.p.T("tui.clear_filter")
	case m.screen == modsTab && m.mods.filtering:
		return modFilterBack, m.p.T("tui.back")
	case m.screen == console && c.comp.undoable():
		return undoCompletion, m.p.T("tui.undo")
	case m.screen == console && c.filtering:
		return editFilter, m.p.T("tui.cancel")
	case m.screen == console && len(c.log.lines) > 0 && !c.log.atEnd():
		return scrollToEnd, m.p.T("tui.newest")
	case m.screen == console && c.filtered():
		return clearFilter, m.p.T("tui.clear_filter")
	case m.note.bad && m.note.text != "":
		return clearNote, m.p.T("tui.dismiss")
	}
	return none, ""
}

// escapeHint is for the bar, and empty if Esc does nothing.
func (m *model) escapeHint() []hint {
	a, label := m.escape()
	if a == none {
		return nil
	}
	return []hint{{key: escShown, label: label, do: a, keep: true}} // after the focus, before the rest
}

// do is the same for a key and for a click.
func (m *model) do(a action) tea.Cmd {
	if m.leaving && a != quit && a != suspend {
		return nil
	}
	if m.screen == onboarding && a >= setupUp && a <= setupPageDn {
		return m.onboardingAct(a)
	}
	m.console.filter.all = false // whatever is done here is not writing in it
	switch a {
	case openSummary:
		return m.leaveFor(summary)
	case openConsole:
		return m.leaveFor(console)
	case openPlayers:
		return m.leaveFor(playersTab)
	case openMods:
		if m.hasMods() {
			return m.leaveFor(modsTab)
		}
	case numberKey1, numberKey2, numberKey3, numberKey4, numberKey5, numberKey6, numberKey7:
		if s, ok := m.numbered(a); ok {
			return m.leaveFor(s)
		}
	case openBackups:
		return m.leaveFor(backupsTab)
	case openUpdates:
		return m.leaveFor(updatesTab)
	case openSettings:
		return m.enter(settingsTab)
	case backupUp, backupDown, backupPageUp, backupPageDn, backupHome, backupEnd, backupEnter, backupPress, backupLeft, backupRight,
		backupsZone, backupsBack, leaveBackupButtons:
		return m.backups.do(m, a)
	case updatesUp, updatesDown, updatesPageUp, updatesPageDn, updatesLeft, updatesRight, updatesEnter, updatesZone, updatesBack:
		return m.updates.do(m, a)
	case modUp, modDown, modPageUp, modPageDn, modHome, modEnd, modLeft, modRight, modEnter, modToggle, modUpdate, modDelete, modFilter, modFilterBack, modsZone, modsBack, leaveModButtons:
		return m.mods.do(m, a)
	case settingUp, settingDown, settingPageUp, settingPageDn, settingLess, settingMore, settingEnter, settingToggle, keepSetting, cancelSetting, selectText,
		settingsZone, settingsBack, saveDraft, leaveButtons, editFile:
		return m.settings.do(m, a)
	case playerUp, playerDown, playerPageUp, playerPageDn, playerHome, playerEnd, playerLeft, playerRight, playerEnter, playerPress,
		playersZone, playersBack, leavePlayerButtons:
		return m.roster.do(m, a)
	case summaryUp, summaryDown, summaryPageUp, summaryPageDn:
		if m.screen == summary {
			page := max(1, m.summaryRows-2)
			m.summaryTop += map[action]int{summaryUp: -1, summaryDown: 1, summaryPageUp: -page, summaryPageDn: page}[a]
			m.summaryTop = max(0, m.summaryTop) // and at most the end, once it is drawn
		}
	case goToTabs:
		m.tabbing, m.chosen = true, m.screen
	case previousTab:
		m.chosen = m.besideTab(-1)
	case nextTab:
		m.chosen = m.besideTab(1)
	case enterTab:
		m.release() // in the console it would send what is written there
		if m.chosen == screens {
			return m.do(openMenu)
		}
		return m.leaveFor(m.chosen)
	case leaveTabs:
		m.chosen, m.tabbing = m.screen, m.screen == summary
	case openMenu:
		return m.beforeLeaving(func(m *model) tea.Cmd { return m.open(menu{}) })
	case seeMaintenance:
		return m.beforeLeaving((*model).openMaintenance)
	case previousButton, nextButton, pressFocused, toggleBox, closePopup:
		return m.popupDo(a)
	case askStart:
		if m.online() && !m.alive() {
			b := m.server
			return m.operate("start", "", func(ctx context.Context) (api.Killed, error) { return api.Killed{}, b.Start(ctx) })
		}
	case clearNote:
		m.note.text = ""
	case suspend:
		return tea.Batch(m.unselect(), m.suspend())
	case toggleMouse:
		m.mouse, m.armed = !m.mouse, armed{}
		return m.unselect()
	case quit:
		if m.leaving {
			return m.leave()
		}
		return m.beforeLeaving(func(m *model) tea.Cmd { return m.leavingMarks((*model).leave) })
	default:
		return m.console.do(m, a)
	}
	return nil
}

// leaveFor opens another tab, after asking about the draft of the settings, if it is
// left behind.
func (m *model) leaveFor(s screen) tea.Cmd {
	if m.screen != settingsTab || s == settingsTab {
		return m.enter(s)
	}
	return m.beforeLeaving(func(m *model) tea.Cmd { return m.enter(s) })
}

// enter opens a tab, with the focus on what it shows: on the tabs in the summary, which
// has nothing else to have it.
func (m *model) enter(s screen) tea.Cmd {
	m.tabbing, m.chosen = s == summary, s
	if s == console {
		m.screen = s
		return m.console.open(m)
	}
	if s == settingsTab {
		m.screen = s
		return m.settings.open(m)
	}
	if s == backupsTab {
		m.screen = s
		return m.backups.open(m)
	}
	if s == updatesTab {
		m.screen = s
		return m.updates.open(m)
	}
	if s == playersTab {
		m.screen = s
		return m.roster.open(m)
	}
	if s == modsTab {
		m.screen = s
		return m.mods.open(m)
	}
	if m.screen == s {
		return nil
	}
	m.screen = s
	return m.askPlayers(m.now().Sub(m.players.asked) >= m.t.again)
}

func (m *model) View() tea.View {
	page := m.page()
	pad := strings.Repeat(" ", m.padX)
	v := tea.NewView(strings.Repeat("\n", m.padY) + pad + strings.Join(page.rows, "\n"+pad))
	v.AltScreen = true
	if m.mouse {
		v.MouseMode = tea.MouseModeCellMotion
	}
	if c := page.cursor; c != nil {
		moved := *c
		moved.X, moved.Y = c.X+m.padX, c.Y+m.padY
		v.Cursor = &moved
	}
	return v
}

const (
	minWidth, minHeight = 20, 8
	maxWidth, maxHeight = 134, 40 // all the keys of the Console fit; in the middle of a larger terminal
	roomy               = 16      // rows from which there is space between the parts
)

// page is all that the terminal shows. It only depends on the model, so a click finds
// the same zones that were drawn.
func (m *model) page() block {
	b := m.base()
	if m.popup == nil || m.width < minWidth || m.height < minHeight {
		return b
	}
	if b, ok := m.cover(b); ok {
		return b
	}
	return m.tooSmall()
}

// base is what there is under the pop-up.
func (m *model) base() block {
	w, h := m.width, m.height
	if w <= 0 || h <= 0 {
		return block{}
	}
	var b block
	if w < minWidth || h < minHeight {
		return m.tooSmall()
	}
	if m.screen == onboarding {
		return m.onboardingPage()
	}
	content := func(p parts) (string, block) {
		switch m.screen {
		case console:
			return m.console.view(m, p.w, p.h)
		case settingsTab:
			return m.settings.view(m, p.w, p.h)
		case backupsTab:
			return m.backups.view(m, p.w, p.h)
		case updatesTab:
			return m.updates.view(m, p.w, p.h)
		case playersTab:
			return m.roster.view(m, p.w, p.h)
		case modsTab:
			return m.mods.view(m, p.w, p.h)
		}
		return m.summary(p.w, p.h)
	}
	// Some keys depend on what is drawn: whether the buttons of a draft are seen, or the
	// summary scrolls. If it is not as in the last frame, the keys are for this one.
	parts := m.parts()
	seen, more, unseen := m.settings.seenButtons, m.summaryMore, m.roster.unseen
	title, body := content(parts)
	if m.settings.seenButtons != seen || m.summaryMore != more || m.roster.unseen != unseen {
		parts = m.parts()
		title, body = content(parts)
	}
	m.room = [2]int{}
	if m.screen == modsTab && m.mods.changesRow > 0 {
		m.room = [2]int{m.frameRow() + 1, m.frameRow() + 1 + m.mods.changesRow}
	}
	b.place(m.top(m.full()), parts.margin)
	if m.inMaintenance() {
		b.place(m.maintenanceRow(m.full()), parts.margin)
	}
	for len(b.rows) < m.frameRow() {
		b.add("")
	}
	if m.tabbing {
		body.cursor = nil // it is on the tabs
	}
	b.place(m.look.frame(title, body, m.full(), parts.h+2), parts.margin)
	b.place(block{rows: parts.notices}, parts.margin)
	for len(b.rows) < h-len(parts.keys.rows) {
		b.add("") // the keys at the foot
	}
	m.barTop = len(b.rows)
	b.place(parts.keys, parts.margin)
	for i, row := range b.rows {
		b.rows[i] = fit(strings.Repeat(" ", parts.margin)+row, w)
	}
	b.crop(h)
	b.dropHidden()
	m.highlight(&b)
	return b
}

// frameRow is the first row of the frame. The row of the maintenance has the empty one before
// it, where there is one.
func (m *model) frameRow() int {
	if m.height >= roomy || m.inMaintenance() {
		return 2
	}
	return 1
}

// tooSmall takes the place of what does not fit.
func (m *model) tooSmall() (b block) {
	key := "tui.small"
	if m.popup != nil {
		key = "tui.small_popup"
	}
	rows := wrap(m.p.T(key), m.width)
	b.add(rows[:min(len(rows), m.height)]...)
	return b
}

// parts is how the terminal is shared out. w and h are the inside of the frame.
type parts struct {
	margin, w, h int
	notices      []string
	keys         block
}

// margin is how many columns are empty at each side.
func (m *model) margin() int {
	if m.width >= 60 {
		return 1
	}
	return 0
}

// full is how wide the frame is, between the margins.
func (m *model) full() int { return m.width - 2*m.margin() }

func (m *model) parts() parts {
	p := parts{margin: m.margin()}
	full := m.full()
	p.w = full - 4
	gap := 0
	if m.height >= roomy {
		gap = 1
	}
	switch {
	case m.popup != nil:
		p.keys = m.look.row(m.popupHints(), full)
	case m.tabbing:
		p.keys = m.look.row(m.tabHints(), full)
	case m.screen == console:
		p.keys = m.look.row(m.console.hints(m), full)
	case m.screen == backupsTab:
		p.keys = m.look.row(m.backups.hints(m), full)
	case m.screen == updatesTab:
		p.keys = m.look.row(m.updates.hints(m), full)
	case m.screen == playersTab:
		p.keys = m.look.row(m.roster.hints(m), full)
	case m.screen == modsTab:
		p.keys = m.look.row(m.mods.hints(m), full)
	default:
		p.keys = m.look.row(m.settings.hints(m), full)
	}
	p.notices = m.notices(full, max(1, m.height/6))
	least := gap
	if m.height >= roomy && full < 40 && len(p.keys.rows) < 2 {
		least++ // some tabs need two rows of keys: the frame is the same in all
	}
	for len(p.notices) < least {
		p.notices = append([]string{""}, p.notices...)
	}
	p.h = m.height - m.frameRow() - 2 - len(p.notices) - len(p.keys.rows)
	for p.h < 1 && len(p.notices) > 0 {
		p.notices = p.notices[1:]
		p.h++
	}
	p.h = max(p.h, 0)
	return p
}

// top is the first row: the tabs at the left, and what happens to the server at the right,
// which is the last of them for the keys.
func (m *model) top(w int) block {
	mark, words, style := m.state()
	// Where it does not all fit, the tabs come closer and their longest names are cut first,
	// a letter at a time, so that the state, a way to the server, is always there.
	full := mark + " " + words + " ▾"
	type try struct {
		cut   int // letters taken from the names; -1 leaves only the numbers
		text  string
		tight bool
	}
	tries := []try{{0, full, false}}
	for cut := range 50 {
		tries = append(tries, try{cut, full, true})
	}
	for _, try := range append(tries, try{-1, full, false}, try{-1, mark + " ▾", false}, try{-1, mark + " ▾", true}) {
		b := m.tabs(try.cut, try.tight)
		row := b.rows[0]
		text := " " + try.text + " "
		gap := btoi(!try.tight) // close together, the room of the names parts them
		x := w - width(text) - gap
		if x < width(row)+gap {
			continue
		}
		if m.tabbing && m.chosen == screens && m.popup == nil {
			text = "[" + text[1:len(text)-1] + "]" // the brackets are for when there are no colours
			style = m.look.tab.Bold(true)
			b.cursor = underline(x+1, 0)
		}
		b.zones = append(b.zones, zone{x0: x, text: text, do: openMenu})
		b.rows[0] = pad(row, x) + style.Render(text)
		return b
	}
	return m.tabs(-1, true)
}

// lastTab is the last that the arrows reach on the tabs: the state of the server, if it
// fits.
func (m *model) lastTab() screen {
	for _, z := range m.top(m.full()).zones {
		if z.do == openMenu {
			return screens
		}
	}
	return screens - 1
}

// hasMods is whether the server has mods or plugins: those of Fabric or Paper.
func (m *model) hasMods() bool {
	return m.known && m.st.Configured && (m.st.Loader == "fabric" || m.st.Loader == "paper")
}

// tabList are the tabs, in their order: Mods only where the server has them.
func (m *model) tabList() []screen {
	all := []screen{summary, console, playersTab, modsTab, backupsTab, updatesTab, settingsTab}
	if !m.hasMods() {
		all = slices.Delete(all, 3, 4)
	}
	return all
}

// numbered is the tab that a number key opens, if there is one in that place.
func (m *model) numbered(a action) (screen, bool) {
	list, i := m.tabList(), int(a-numberKey1)
	if a < numberKey1 || a > numberKey7 || i >= len(list) {
		return 0, false
	}
	return list[i], true
}

// tabSpan is the number keys of the tabs that there are, as 1-7.
func (m *model) tabSpan(k keymap) string {
	return k.span(numberKey1, numberKey1+action(len(m.tabList())-1))
}

// besideTab is the tab, or the state of the server after the last, that is by the chosen
// one: before it if by is -1, after it if 1.
func (m *model) besideTab(by int) screen {
	list := m.tabList()
	if m.lastTab() == screens {
		list = append(list, screens)
	}
	i := max(0, slices.Index(list, m.chosen))
	return list[min(max(i+by, 0), len(list)-1)]
}

// tabName is the name of a tab.
func (m *model) tabName(s screen) string {
	switch s {
	case console:
		return m.p.T("tui.console")
	case playersTab:
		return m.p.T("cli.players")
	case modsTab:
		return m.p.T("tui.mods")
	case backupsTab:
		return m.p.T("tui.backups")
	case updatesTab:
		return m.p.T("tui.updates")
	case settingsTab:
		return m.p.T("tui.settings")
	}
	return m.p.T("tui.summary")
}

// tabNames are the names of the tabs with cut letters taken, one at a time from the
// longest, which then ends in a dot; none is left with less than one letter.
func (m *model) tabNames(cut int) []string {
	var names [][]rune
	for _, tab := range m.tabList() {
		names = append(names, []rune(m.tabName(tab)))
	}
	for range cut {
		long := 0
		for i, n := range names {
			if len(n) > len(names[long]) {
				long = i
			}
		}
		n := names[long]
		if len(n) <= 2 {
			break
		}
		names[long] = append(n[:len(n)-2:len(n)-2], '.') // a letter, and the dot or room for it
	}
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = string(n)
	}
	return out
}

// tabs are the titles of the tabs; with cut above 0, cut letters taken from their names
// (see tabNames); below 0, only their numbers, or their first letters where those are text.
// tight leaves one space less between them, and nothing after a number or a first letter.
func (m *model) tabs(cut int, tight bool) block {
	gap := " "
	if tight {
		gap = ""
	}
	var b block
	row, x := "", 0
	// In the console a number is text, and so it is in a setting that is being written.
	numbered := m.popup == nil && (m.tabbing || m.screen == summary || m.screen == playersTab || m.screen == modsTab && !m.mods.filtering || m.screen == backupsTab || m.screen == updatesTab ||
		m.screen == settingsTab && m.settings.edit == nil)
	names := m.tabNames(max(cut, 0))
	for i, tab := range m.tabList() {
		name := names[i]
		if cut < 0 {
			after := "."
			if numbered {
				name, after = string(rune('1'+i)), " "
			}
			name = string([]rune(name)[:1])
			if !tight {
				name += after
			}
		}
		// As wide with the numbers as without them, so that the names never move.
		text, style := "   "+name+" ", m.look.dim
		switch {
		case cut < 0:
			text = " " + name + " "
		case numbered:
			text = " " + string(rune('1'+i)) + " " + name + " "
		}
		current, chosen := tab == m.screen, m.tabbing && m.popup == nil && tab == m.chosen
		switch {
		case chosen: // the brackets are for when there are no colours
			text = "[" + text[1:len(text)-1] + "]"
			style = m.look.tab.Bold(true)
			b.cursor = underline(x+1, 0)
		case current && m.tabbing:
			style = m.look.bold.Underline(true)
		case current:
			style = m.look.tab
		}
		b.zones = append(b.zones, zone{x0: x, text: text, do: openSummary + action(tab)})
		row += style.Render(text) + gap
		x += width(text) + len(gap)
	}
	b.add(strings.TrimSuffix(row, gap))
	return b
}

// tabHints are the keys of the bar while the focus is on the tabs, as it always is in
// the summary.
func (m *model) tabHints() []hint {
	enter := m.p.T("tui.enter")
	if m.chosen == screens {
		enter = m.p.T("tui.server")
	}
	// The server goes before going in: in the summary it is the only way to act.
	hints := []hint{
		{key: tabKeys.pair(previousTab, nextTab), label: m.p.T("tui.popup.choose"), do: nextTab, keep: true},
		everywhereKeys.hint(openMenu, m.p.T("tui.server")).kept(),
		tabKeys.hint(enterTab, enter),
	}
	for _, h := range m.escapeHint() { // here it only takes the choice back: it can go first
		h.keep = false
		hints = append(hints, h)
	}
	if m.screen == summary && m.summaryMore { // what does not fit in it
		key := tabKeys.pair(summaryUp, summaryDown) + " " + tabKeys.shown(summaryPageUp) + "/" + tabKeys.shown(summaryPageDn)
		hints = append(hints, hint{key: key, label: m.p.T("tui.scroll"), do: summaryPageDn})
	}
	return append(hints,
		hint{key: m.tabSpan(tabKeys), label: m.p.T("tui.straight"), do: none},
		everywhereKeys.hint(toggleMouse, m.mouseLabel()),
		alwaysKeys.hint(quit, m.p.T("tui.quit")),
	)
}
