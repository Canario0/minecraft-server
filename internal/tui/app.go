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
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/complete"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// Backend is the service.
type Backend interface {
	Status(context.Context) (api.Status, error)
	StatusWithPlayers(context.Context) (api.Status, error)
	Start(context.Context) error
	Stop(context.Context, api.StopOptions) error
	Restart(context.Context, api.StopOptions) error
	Cancel(context.Context, string) error
	Kill(context.Context, api.KillOptions) (api.Killed, error)
	Command(context.Context, string) ([]string, error)
	Logs(context.Context, *logs.Cursor, int) (logs.Page, error)
	LogsMatching(context.Context, *logs.Cursor, logs.Query, int) (logs.Page, error)
	Follow(context.Context, logs.Cursor, func(logs.Line) error) error
	Completion(context.Context) (*complete.Data, error) // nil if the service has none yet
	KnownPlayers(context.Context) ([]string, error)
	Settings(context.Context) (api.Settings, error)
	SetSettings(context.Context, api.SettingsChanges) error
	SettingsFile(ctx context.Context, name string) (api.SettingsFile, error)
	SaveSettingsFile(context.Context, api.SettingsFile) error
	SetupOptions(ctx context.Context, loader string, unstable bool) (api.SetupOptions, error)
	SetupPlan(ctx context.Context, loader, version string, unstable bool) (api.SetupPlan, error)
	SetupVersions(ctx context.Context, loader string, unstable bool) (api.SetupVersions, error)
	Setup(context.Context, api.SetupRequest, func(api.Progress)) error // it goes on in the service if ctx ends
	Backups(context.Context, backup.Query) (api.BackupList, error)
	CreateBackup(context.Context, api.BackupRequest, func(api.Progress)) error // it goes on in the service if ctx ends
	KeepBackup(ctx context.Context, id string) (backup.Info, error)
	RenameBackup(ctx context.Context, id, name string) (backup.Info, error)
	DeleteBackup(ctx context.Context, id string) error
	FreeBackups(ctx context.Context, ids []string, protect ...string) error
	RestorePlan(ctx context.Context, id string) (api.RestorePlan, error)
	Restore(context.Context, api.RestoreRequest, func(api.Progress)) error // it goes on in the service if ctx ends
	DeletePlan(context.Context) (api.DeletePlan, error)
	DeleteServer(context.Context, api.DeleteRequest, func(api.Progress)) error // likewise
	Updates(context.Context) (api.Updates, error)
	CheckUpdates(context.Context) (api.Updates, error)
	UpdatePlan(ctx context.Context) (api.ChangePlan, error)
	ApplyUpdates(context.Context, api.ApplyRequest, func(api.Progress)) error // likewise
	UpgradePlan(ctx context.Context, version string, unstable bool) (api.ChangePlan, error)
	Upgrade(context.Context, api.UpgradeRequest, func(api.Progress)) error // likewise
	Mods(context.Context) (api.Mods, error)
	ModsPlan(context.Context, []state.ModChange) (api.ModsPlan, error)
	ApplyMods(context.Context, api.ApplyModsRequest, func(api.Progress)) error // likewise
	CheckMod(ctx context.Context, file string) (api.ModCheck, error)
	ModVersions(ctx context.Context, file string) (api.ModVersions, error)
}

var _ Backend = (*api.Client)(nil)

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
	modsTab // only with a loader that has mods or plugins
	backupsTab
	updatesTab
	settingsTab
	screens // how many tabs there are
	// onboarding is not a tab: it takes the place of all of them until there is a server.
	onboarding = screens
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
	ob        *onboardingScreen
	wantSetup bool
	sel       selection
	armed     armed
	creeps    int // only the timer of the last one counts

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
		ctx:   ctx, b: b, p: p, now: time.Now, mouse: mouse, dark: true, complete: lipgloss.Complete(0),
		t: timing{
			poll: 2 * time.Second, busy: 500 * time.Millisecond, beat: 250 * time.Millisecond, retry: time.Second, players: 10 * time.Second, again: 2 * time.Second,
			settle: 100 * time.Millisecond, brief: 2500 * time.Millisecond,
			answer: 700 * time.Millisecond, typing: 300 * time.Millisecond, call: 3 * time.Second, setting: 3 * time.Second, note: 6 * time.Second, leave: 3 * time.Second, batch: 40 * time.Millisecond,
			copied: 15 * time.Second, click: 400 * time.Millisecond, creep: 50 * time.Millisecond, relearn: 30 * time.Second,
		},
	}
	m.console = newConsole(p)
	m.settings = newSettings()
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
		m.width, m.height = msg.Width, msg.Height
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
			return m.mouseDown(msg.X, msg.Y)
		}
	case tea.MouseMotionMsg:
		if msg.Button == tea.MouseLeft {
			return m.mouseMoved(msg.X, msg.Y)
		}
	case tea.MouseReleaseMsg:
		if msg.Button == tea.MouseLeft || msg.Button == tea.MouseNone { // some do not say which
			return m.mouseUp(msg.X, msg.Y)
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
	case settingsMsg, savedMsg, fileMsg, editedMsg, fileSavedMsg:
		return m.settings.update(m, msg)
	case backupsMsg, keptMsg, deletedMsg, freedMsg, backupCancelMsg:
		return m.backups.update(m, msg)
	case updatesMsg, pickedMsg:
		return m.updates.update(m, msg)
	case modsMsg, modCheckMsg, modVersionsMsg:
		return m.mods.update(m, msg)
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
	m.looked = m.polls
	var cmds []tea.Cmd
	wait := m.t.poll
	if msg.err != nil {
		m.err = msg.err
		m.failures++
		wait = m.t.retry
	} else {
		cmds = append(cmds, m.setStatus(msg.st), m.settings.refresh(m), m.backups.refresh(m), m.updates.refresh(m), m.mods.refresh(m))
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
	case openMods:
		if m.hasMods() {
			return m.leaveFor(modsTab)
		}
	case numberKey1, numberKey2, numberKey3, numberKey4, numberKey5, numberKey6:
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
	case previousButton, nextButton, pressFocused, toggleBox, closePopup:
		return m.popupDo(a)
	case askStart:
		if m.online() && !m.alive() {
			b := m.b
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
		return m.beforeLeaving(func(m *model) tea.Cmd { return m.mods.beforeLeaving(m, (*model).leave) })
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
		case modsTab:
			return m.mods.view(m, p.w, p.h)
		}
		return m.summary(p.w, p.h)
	}
	// Some keys depend on what is drawn: whether the buttons of a draft are seen, or the
	// summary scrolls. If it is not as in the last frame, the keys are for this one.
	parts := m.parts()
	seen, more := m.settings.seenButtons, m.summaryMore
	title, body := content(parts)
	if m.settings.seenButtons != seen || m.summaryMore != more {
		parts = m.parts()
		title, body = content(parts)
	}
	b.place(m.top(m.full()), parts.margin)
	for len(b.rows) < m.frameRow() {
		b.add("")
	}
	if m.tabbing {
		body.cursor = nil // it is on the tabs
	}
	h2 := parts.h
	if m.snug() {
		h2 = min(h2, contentRows(body))
	}
	b.place(m.look.frame(title, body, m.full(), h2+2), parts.margin)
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

// contentRows is how many rows of b have something, up to the last.
func contentRows(b block) int {
	n := len(b.rows)
	for n > 1 && strings.TrimSpace(ansi.Strip(b.rows[n-1])) == "" {
		n--
	}
	return n
}

// frameRow is the first row of the frame.
func (m *model) frameRow() int {
	if m.height >= roomy {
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
// margin is the room at the left, and at the right, of what is drawn. On a large terminal
// a box is at most boxWidth wide, in the middle: only the Console, whose log gains from
// it, takes all of it.
func (m *model) margin() int {
	switch {
	case m.screen != console && m.width > boxWidth+2:
		return (m.width - boxWidth) / 2
	case m.width >= 60:
		return 1
	}
	return 0
}

// boxWidth is the most a box is wide, but the Console's.
const boxWidth = 90

// full is how wide the box is, between the margins: never more than boxWidth outside
// the Console, also where the terminal is an odd number of columns wide.
func (m *model) full() int {
	if m.screen != console && m.width > boxWidth+2 {
		return boxWidth // the odd column, if there is one, is in the right margin
	}
	return m.width - 2*m.margin()
}

// snug reports whether a box is as tall as what it has, rather than as the terminal:
// where it is larger than the usual 80x24. The keys stay at the foot of the terminal.
func (m *model) snug() bool { return m.height > 24 && m.screen != console }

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
	case m.screen == modsTab:
		p.keys = m.look.row(m.mods.hints(m), full)
	default:
		p.keys = m.look.row(m.settings.hints(m), full)
	}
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
	for _, try := range append(tries, try{-1, full, false}, try{-1, mark + " ▾", false}) {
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
	return m.tabs(50, false)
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
	all := []screen{summary, console, modsTab, backupsTab, updatesTab, settingsTab}
	if !m.hasMods() {
		all = slices.Delete(all, 2, 3)
	}
	return all
}

// numbered is the tab that a number key opens, if there is one in that place.
func (m *model) numbered(a action) (screen, bool) {
	list, i := m.tabList(), int(a-numberKey1)
	if a < numberKey1 || a > numberKey6 || i >= len(list) {
		return 0, false
	}
	return list[i], true
}

// tabSpan is the number keys of the tabs that there are, as 1-6.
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
// tight leaves one space less between them.
func (m *model) tabs(cut int, tight bool) block {
	gap := " "
	if tight {
		gap = ""
	}
	var b block
	row, x := "", 0
	// In the console a number is text, and so it is in a setting that is being written.
	numbered := m.popup == nil && (m.tabbing || m.screen == summary || m.screen == modsTab && !m.mods.filtering || m.screen == backupsTab || m.screen == updatesTab ||
		m.screen == settingsTab && m.settings.edit == nil)
	names := m.tabNames(max(cut, 0))
	for i, tab := range m.tabList() {
		name := names[i]
		if cut < 0 && !numbered {
			name = string([]rune(name)[:1]) + "."
		}
		text, style := " "+name+" ", m.look.dim
		switch {
		case numbered && cut < 0:
			text = " " + string(rune('1'+i)) + " "
		case numbered:
			text = " " + string(rune('1'+i)) + text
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
