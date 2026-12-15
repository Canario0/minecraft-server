package tui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/settings"
)

// settingsScreen is the tab of the settings. Each change is saved at once, one after
// the other: each one needs the revision of its file that the one before has left.
type settingsScreen struct {
	data   api.Settings
	loaded bool  // there have been settings
	err    error // why they could not be read the last time
	// Questions for the settings, and changes, are counted in the order in which they
	// are asked: an answer older than the one shown says nothing new.
	asks, shown int
	asking      bool
	again       bool // ask again as soon as the answer comes

	focus string // the key of the setting with the focus
	top   int    // the first row seen, when not all of them fit

	seen    map[string]string // the value of each one when it was last read
	ours    map[string]string // the last value that was asked for here
	changed map[string]string // changed since it was seen, not here: by whom, empty if outside mcsctl
	errs    map[string]string // why the last change of each one was refused

	queue    []wanted // what waits for the change that is being saved
	saving   string   // the setting of that one, if there is one
	savingTo string

	edit *settingEdit // what is being written, if anything
	kept *keptFile    // server.properties as it was edited and could not be saved

	// runEditor gives the terminal to the editor, and gets it back when it ends.
	runEditor func(*exec.Cmd, tea.ExecCallback) tea.Cmd
}

type wanted struct {
	key, value string
	revision   string // of its file when it was written; empty for the one that there is then
}

// settingEdit is a setting that is being written.
type settingEdit struct {
	key      string
	revision string // of its file when it began, so a change made since is not written over
	input    textinput.Model
	sent     string // what is being saved, if sending
	sending  bool
}

type keptFile struct {
	f         api.SettingsFile // as it was read
	dir, path string
}

type (
	settingsMsg struct {
		id  int
		s   api.Settings
		err error
	}
	savedMsg struct {
		id         int
		key, value string
		err        error
		s          api.Settings // as they are after it
		serr       error
	}
	fileMsg struct {
		f   api.SettingsFile
		err error
	}
	editedMsg struct {
		k   keptFile
		err error
	}
	fileSavedMsg struct {
		k   keptFile
		err error
	}
)

func newSettings() settingsScreen {
	return settingsScreen{
		seen: map[string]string{}, ours: map[string]string{}, changed: map[string]string{}, errs: map[string]string{},
		runEditor: tea.ExecProcess,
	}
}

// open reads the settings again, as they may have changed while the tab was not seen.
func (s *settingsScreen) open(m *model) tea.Cmd { return s.load(m) }

// refresh reads them now and then while they are seen, so that what is changed
// outside mcsctl shows up.
func (s *settingsScreen) refresh(m *model) tea.Cmd {
	if m.screen != settingsTab || s.saving != "" {
		return nil
	}
	return s.load(m)
}

func (s *settingsScreen) load(m *model) tea.Cmd {
	if s.asking {
		s.again = true
		return nil
	}
	s.asking, s.again = true, false
	s.asks++
	id, ctx, b, limit := s.asks, m.ctx, m.b, m.t.call
	return func() tea.Msg {
		call, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		got, err := b.Settings(call)
		if errors.Is(err, context.DeadlineExceeded) {
			err = api.Fail(0, "cli.no_answer")
		}
		return settingsMsg{id, got, err}
	}
}

func (s *settingsScreen) update(m *model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case settingsMsg:
		s.asking = false
		if msg.err != nil {
			s.err = msg.err
		} else if msg.id > s.shown {
			s.apply(m, msg.id, msg.s)
		}
		if s.again {
			return s.load(m)
		}
	case savedMsg:
		return s.saved(m, msg)
	case fileMsg:
		return s.gotFile(m, msg)
	case editedMsg:
		return s.edited(m, msg)
	case fileSavedMsg:
		return s.fileSaved(m, msg)
	}
	return nil
}

// apply shows settings that have been read. A value that is not the one that was here,
// and that was not asked for here, was changed by somebody else with mcsctl, or outside
// it: from the game, or by hand in server.properties.
func (s *settingsScreen) apply(m *model, id int, got api.Settings) {
	s.shown, s.data, s.loaded, s.err = id, got, true, nil
	for _, it := range got.Items {
		if before, ok := s.seen[it.Key]; ok && before != it.Value && it.Value != s.ours[it.Key] {
			s.changed[it.Key] = who(m, it.Key)
		}
		s.seen[it.Key] = it.Value
	}
	if rows := s.rows(); len(rows) > 0 && !slices.ContainsFunc(rows, func(r shownSetting) bool { return r.it.Key == s.focus }) {
		s.focus = rows[0].it.Key
	}
}

// who changed a setting the last time, as the history says: empty if it was outside
// mcsctl, which is also what a hand edit of the file while Minecraft is stopped is.
func who(m *model, key string) string {
	it, _ := settings.Find(key)
	for _, e := range m.st.History {
		switch {
		case e.Action == "setting" && strings.HasPrefix(e.Detail, key+"="):
			return e.User
		case e.Action == "settings_file" && e.Detail == it.File:
			return e.User
		case e.Action == "setting_game" && strings.HasPrefix(e.Detail, key+"="):
			return ""
		}
	}
	return ""
}

// shownSetting is a setting as it is shown: what it is, and what the service says of it.
type shownSetting struct {
	it  settings.Item
	set api.Setting
}

// rows are the settings there are, in the order of the catalog.
func (s *settingsScreen) rows() []shownSetting {
	var rows []shownSetting
	for _, it := range settings.Catalog {
		if i := slices.IndexFunc(s.data.Items, func(set api.Setting) bool { return set.Key == it.Key }); i >= 0 {
			rows = append(rows, shownSetting{it, s.data.Items[i]})
		}
	}
	return rows
}

func (s *settingsScreen) focused() (shownSetting, int, bool) {
	rows := s.rows()
	i := slices.IndexFunc(rows, func(r shownSetting) bool { return r.it.Key == s.focus })
	if i < 0 {
		return shownSetting{}, -1, false
	}
	return rows[i], i, true
}

// value is the one that is shown: the one asked for, while it is being saved.
func (s *settingsScreen) value(r shownSetting) string {
	for i := len(s.queue) - 1; i >= 0; i-- {
		if s.queue[i].key == r.it.Key {
			return s.queue[i].value
		}
	}
	if s.saving == r.it.Key {
		return s.savingTo
	}
	return r.set.Value
}

func (s *settingsScreen) revision(file string) string {
	if file == settings.Properties {
		return s.data.Properties
	}
	return s.data.Config
}

func (s *settingsScreen) pressed(m *model, k tea.KeyPressMsg) tea.Cmd {
	name := k.String()
	if e := s.edit; e != nil {
		if a := editKeys.action(name); a != none {
			return m.do(a)
		}
		if name == "tab" || name == "\t" || name == "shift+tab" {
			return nil // whoever writes leaves with Enter or Esc, and nothing is lost
		}
		var cmd tea.Cmd
		e.input, cmd = e.input.Update(k)
		return cmd
	}
	return m.byKey(settingsKeys.action(strings.ToLower(name)))
}

func (s *settingsScreen) paste(text string) {
	if s.edit == nil {
		return
	}
	text = logs.Sanitize(strings.Join(strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' }), " "))
	s.edit.input, _ = s.edit.input.Update(tea.PasteMsg{Content: text})
}

// pick is a click on a setting.
func (s *settingsScreen) pick(i int) {
	if rows := s.rows(); s.edit == nil && i >= 0 && i < len(rows) {
		s.focus = rows[i].it.Key
	}
}

func (s *settingsScreen) do(m *model, a action) tea.Cmd {
	r, i, ok := s.focused()
	if !ok && a != cancelSetting {
		return nil
	}
	rows := s.rows()
	switch a {
	case settingUp:
		s.focus = rows[max(0, i-1)].it.Key
	case settingDown:
		s.focus = rows[min(len(rows)-1, i+1)].it.Key
	case previousSetting:
		if i == 0 {
			return m.do(goToTabs)
		}
		s.focus = rows[i-1].it.Key
	case settingLess, settingMore:
		dir := 1
		if a == settingLess {
			dir = -1
		}
		return s.step(m, r, dir)
	case settingToggle:
		if r.it.Kind == settings.Bool {
			return s.step(m, r, 1)
		}
	case settingEnter:
		switch r.it.Kind {
		case settings.Bool:
			return s.step(m, r, 1)
		case settings.Choice:
		default:
			s.begin(m, r)
		}
	case saveSetting:
		return s.save(m)
	case cancelSetting:
		if s.edit != nil {
			delete(s.errs, s.edit.key) // it was for what was being written
		}
		s.edit = nil
	case editFile:
		return s.editFile(m)
	}
	return nil
}

// step changes a value to the one before or after it. A box only has two.
func (s *settingsScreen) step(m *model, r shownSetting, dir int) tea.Cmd {
	now := s.value(r)
	next := ""
	switch r.it.Kind {
	case settings.Choice:
		if i := slices.Index(r.it.Choices, now) + dir; i >= 0 && i < len(r.it.Choices) && slices.Contains(r.it.Choices, now) {
			next = r.it.Choices[i]
		}
	case settings.Bool:
		next = strconv.FormatBool(now != "true")
		if r.it.Key == "online-mode" && next == "false" {
			return m.open(offline{})
		}
	case settings.Int:
		if n, err := strconv.Atoi(now); err == nil {
			next = strconv.Itoa(min(r.it.Max, max(r.it.Min, n+dir)))
		}
	case settings.Size:
		next = stepMemory(now, dir)
	case settings.Duration:
		next = stepDuration(r.it.Key, now, dir)
	}
	if next == "" || next == now {
		return nil
	}
	return s.change(m, wanted{key: r.it.Key, value: next})
}

// stepMemory goes to the next whole gigabyte, from 1 GB.
func stepMemory(now string, dir int) string {
	if !config.ValidMemory(now) {
		return ""
	}
	n, _ := strconv.Atoi(now[:len(now)-1])
	mb := n
	if now[len(now)-1] == 'G' {
		mb = n << 10
	}
	gb := mb >> 10
	if dir > 0 {
		gb++
	} else if mb%1024 == 0 {
		gb--
	}
	if gb < 1 {
		return ""
	}
	return strconv.Itoa(gb) + "G"
}

// The times that the arrows go through: those in between can be written.
var durationSteps = map[string][]time.Duration{
	"server.stop_timeout": {10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour},
	"server.warn_players": {0, 10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute},
}

func stepDuration(key, now string, dir int) string {
	d, err := time.ParseDuration(now)
	if err != nil {
		return ""
	}
	steps := durationSteps[key]
	if dir < 0 {
		steps = slices.Clone(steps)
		slices.Reverse(steps)
	}
	for _, step := range steps {
		if dir > 0 && step > d || dir < 0 && step < d {
			return config.FormatDuration(step)
		}
	}
	return ""
}

// begin writes a setting, from the value that it has.
func (s *settingsScreen) begin(m *model, r shownSetting) {
	in := textinput.New()
	in.Prompt = ""
	in.SetVirtualCursor(false)
	in.KeyMap.Paste = key.NewBinding() // the terminal pastes
	in.SetStyles(textinput.Styles{Cursor: textinput.CursorStyle{Shape: tea.CursorBlock, Blink: true}})
	in.CharLimit = 1 << 10
	in.SetValue(s.value(r))
	in.CursorEnd()
	in.Focus()
	s.edit = &settingEdit{key: r.it.Key, revision: s.revision(r.it.File), input: in}
	m.note.text = ""
}

// save sends what has been written, against the file as it was when it began.
func (s *settingsScreen) save(m *model) tea.Cmd {
	e := s.edit
	if e == nil || e.sending {
		return nil
	}
	value := e.input.Value()
	r, _, ok := s.focused()
	if ok && r.it.Key == e.key && value == r.set.Value && s.saving != e.key {
		s.edit = nil
		return nil
	}
	e.sent, e.sending = value, true
	return s.change(m, wanted{key: e.key, value: value, revision: e.revision})
}

// change saves a value now, or after the change that is being saved.
func (s *settingsScreen) change(m *model, w wanted) tea.Cmd {
	m.note.text = ""
	delete(s.errs, w.key)
	s.queue = slices.DeleteFunc(s.queue, func(q wanted) bool { return q.key == w.key })
	s.queue = append(s.queue, w)
	return s.next(m)
}

func (s *settingsScreen) next(m *model) tea.Cmd {
	for s.saving == "" && len(s.queue) > 0 {
		w := s.queue[0]
		s.queue = s.queue[1:]
		it, _ := settings.Find(w.key)
		if w.revision == "" {
			w.revision = s.revision(it.File)
		}
		s.saving, s.savingTo, s.ours[w.key] = w.key, w.value, w.value
		delete(s.changed, w.key)
		s.asks++
		id, ctx, b := s.asks, m.ctx, m.b
		return func() tea.Msg {
			err := b.SetSetting(ctx, api.SettingChange{Key: w.key, Value: w.value, Revision: w.revision})
			got, serr := b.Settings(ctx)
			return savedMsg{id, w.key, w.value, err, got, serr}
		}
	}
	return nil
}

// saved is the answer to a change. Whatever it was, it is said.
func (s *settingsScreen) saved(m *model, msg savedMsg) tea.Cmd {
	s.saving, s.savingTo = "", ""
	if msg.serr == nil && msg.id > s.shown {
		s.apply(m, msg.id, msg.s)
	}
	e := s.edit
	if e != nil && e.sending && e.key == msg.key && e.sent == msg.value {
		e.sending = false
	} else {
		e = nil // what is written is not what was saved
	}
	var invalid *api.Error
	switch {
	case msg.err == nil:
		if e != nil && e.input.Value() == msg.value {
			s.edit = nil
		}
		s.here(m, msg.key, msg.value)
	case errors.Is(msg.err, api.ErrSettingsChanged):
		text := m.p.T("tui.settings.changed")
		if e != nil {
			it, _ := settings.Find(e.key)
			e.revision = s.revision(it.File) // what is there now has been seen
			text += " " + m.p.T("tui.settings.kept")
		}
		m.note = note{id: m.note.id + 1, text: text, warn: true}
		if msg.serr != nil {
			return tea.Batch(s.load(m), s.next(m))
		}
	case errors.As(msg.err, &invalid) && invalid.Code == 400:
		s.errs[msg.key] = m.explain(msg.err)
	default:
		m.fail(msg.err)
	}
	return s.next(m)
}

// here is what a setting of this interface changes in it at once.
func (s *settingsScreen) here(m *model, key, value string) {
	switch key {
	case "ui.language":
		m.p = i18n.New(i18n.Detect(value, os.Getenv))
		m.console.log.say = m.p.T
	case "ui.mouse":
		m.mouse, m.armed = value == "true", armed{}
	}
}

// offline asks before anybody can join with any name.
type offline struct{}

func (offline) next(m *model) dialog {
	if r, _, ok := m.settings.focused(); !ok || r.it.Key != "online-mode" || m.settings.value(r) != "true" {
		return nil
	}
	return offline{}
}

func (offline) sheet(m *model) sheet {
	return sheet{
		id: "online-mode", title: m.p.T("tui.settings.online.title"), danger: true,
		text: []para{{text: m.p.T("tui.settings.online.text")}, {}},
		buttons: []button{
			{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
			{label: m.p.T("tui.settings.online.yes"), danger: true, press: func(m *model) tea.Cmd {
				m.close()
				return m.settings.change(m, wanted{key: "online-mode", value: "false"})
			}},
		},
	}
}

// editFile opens server.properties in the editor: the copy that could not be saved
// last time, if there is one.
func (s *settingsScreen) editFile(m *model) tea.Cmd {
	if s.data.Properties == "" {
		m.fail(api.Fail(0, "cli.config_no_server"))
		return nil
	}
	if s.kept != nil {
		return s.openEditor(*s.kept)
	}
	ctx, b := m.ctx, m.b
	return func() tea.Msg {
		f, err := b.SettingsFile(ctx, api.SettingsProperties)
		return fileMsg{f, err}
	}
}

func (s *settingsScreen) gotFile(m *model, msg fileMsg) tea.Cmd {
	if msg.err != nil {
		m.fail(msg.err)
		return nil
	}
	dir, err := os.MkdirTemp("", "mcsctl-edit-")
	if err != nil {
		m.fail(err)
		return nil
	}
	k := keptFile{f: msg.f, dir: dir, path: filepath.Join(dir, "server.properties")}
	if err := os.WriteFile(k.path, []byte(msg.f.Content), 0o600); err != nil {
		os.RemoveAll(dir)
		m.fail(err)
		return nil
	}
	return s.openEditor(k)
}

func (s *settingsScreen) openEditor(k keptFile) tea.Cmd {
	return s.runEditor(editorCommand(k.path), func(err error) tea.Msg { return editedMsg{k, err} })
}

// editor is $VISUAL, $EDITOR, editor or vi, the first that there is, as for the command
// line. The variables can have options, as in "code --wait".
func editor() string {
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
		if _, err := exec.LookPath("editor"); err == nil { // Debian's choice
			editor = "editor"
		}
	}
	return editor
}

func editorCommand(path string) *exec.Cmd {
	return exec.Command("/bin/sh", "-c", editor()+` "$1"`, "sh", path)
}

// edited sends what was written, if anything was.
func (s *settingsScreen) edited(m *model, msg editedMsg) tea.Cmd {
	k := msg.k
	data, err := os.ReadFile(k.path)
	switch {
	case err != nil:
		s.kept = nil
		m.fail(err)
		return nil
	case string(data) == k.f.Content:
		s.kept = nil
		os.RemoveAll(k.dir)
		if msg.err != nil {
			m.fail(api.Fail(0, "cli.editor_failed", editor(), msg.err.Error()))
			return nil
		}
		return m.good(m.p.T("cli.config_unchanged"))
	case msg.err != nil:
		s.keep(m, k, api.Fail(0, "cli.editor_failed", editor(), msg.err.Error()))
		return nil
	}
	ctx, b := m.ctx, m.b
	f := k.f
	f.Content = string(data)
	return func() tea.Msg { return fileSavedMsg{k, b.SaveSettingsFile(ctx, f)} }
}

func (s *settingsScreen) fileSaved(m *model, msg fileSavedMsg) tea.Cmd {
	if msg.err == nil {
		s.kept = nil
		os.RemoveAll(msg.k.dir)
		return tea.Batch(m.good(m.p.T("cli.config_saved")), s.load(m))
	}
	s.keep(m, msg.k, msg.err)
	if errors.Is(msg.err, api.ErrSettingsChanged) {
		s.kept = nil // the next time, from the file as it is then
		return s.load(m)
	}
	return nil
}

// keep says why what was written in the editor was not saved, and where it is.
func (s *settingsScreen) keep(m *model, k keptFile, err error) {
	s.kept = &k
	m.note = note{id: m.note.id + 1, text: m.explain(err) + ". " + m.p.T("cli.config_kept", k.path), bad: true}
}

// waiting says how many changes wait for a restart, if any do.
func (s *settingsScreen) waiting(m *model) string {
	n := 0
	for _, r := range s.rows() {
		if r.set.Pending {
			n++
		}
	}
	switch {
	case n == 0 || !m.online():
		return ""
	case n == 1:
		return m.p.T("tui.settings.waiting.one", everywhereKeys.shown(openMenu))
	}
	return m.p.T("tui.settings.waiting.many", strconv.Itoa(n), everywhereKeys.shown(openMenu))
}

// hints are the keys of the bar, the most important first.
func (s *settingsScreen) hints(m *model) []hint {
	quitting := settingsKeys.hint(quit, m.p.T("tui.quit"))
	if s.edit != nil {
		return append([]hint{editKeys.hint(saveSetting, m.p.T("tui.save"))},
			append(m.escapeHint(), everywhereKeys.hint(openMenu, m.p.T("tui.server")), alwaysKeys.hint(quit, m.p.T("tui.quit")))...)
	}
	// What is done here goes first: the tabs and the server have other ways.
	hints := m.escapeHint()
	if r, _, ok := s.focused(); ok {
		hints = append(hints, hint{settingsKeys.pair(settingUp, settingDown), m.p.T("tui.move"), settingDown})
		if r.it.Kind != settings.Text {
			hints = append(hints, hint{settingsKeys.pair(settingLess, settingMore), m.p.T("tui.change"), settingMore})
		}
		switch r.it.Kind {
		case settings.Bool:
			hints = append(hints, settingsKeys.hint(settingEnter, m.p.T("tui.change")))
		case settings.Choice:
		default:
			hints = append(hints, settingsKeys.hint(settingEnter, m.p.T("tui.edit")))
		}
	}
	if s.data.Properties != "" {
		hints = append(hints, settingsKeys.hint(editFile, m.p.T("tui.edit_file")))
	}
	return append(hints, hint{settingsKeys.span(openSummary, openSettings), m.p.T("tui.tabs"), goToTabs},
		everywhereKeys.hint(openMenu, m.p.T("tui.server")), quitting)
}

// The columns of a row.
const (
	settingIndent = 2
	valueRoom     = 19 // the most for a value with the spaces around it, unless it is being written
)

// view shows the settings in their groups, and as many as fit around the focus.
func (s *settingsScreen) view(m *model, w, h int) (title string, b block) {
	title = m.p.T("tui.settings")
	switch {
	case !m.online():
		return title, m.problem(w)
	case !s.loaded && s.err != nil:
		text := m.explain(s.err)
		m.marked(&b, m.look.red.Render("✗"), text, w)
		return title, b
	case !s.loaded:
		b.add(m.look.dim.Render(m.p.T("tui.loading")))
		return title, b
	}
	all, from, to := s.lines(m, w, true)
	if len(all.rows) > h {
		all, from, to = s.lines(m, w, false) // without the spaces between the groups
	}
	return title, s.window(m, all, from, to, h)
}

// lines are all the rows, and those of the focus.
func (s *settingsScreen) lines(m *model, w int, spaced bool) (b block, from, to int) {
	rows := s.rows()
	restart := m.p.T("tui.settings.restart")
	labels, values, right := 0, 0, 0
	for _, r := range rows {
		labels = max(labels, width(m.p.T(r.it.Label)))
		values = max(values, width(s.text(m, r))+2)
		if r.set.Pending {
			right = width(restart) + 1 // the value ends with a space
		}
	}
	values = min(values, valueRoom)
	names := min(labels, w-settingIndent-2-values-right)
	if names < 8 && right > 0 { // what waits for a restart goes under it
		right = 0
		names = min(labels, w-settingIndent-2-values)
	}
	names = max(names, min(labels, 8))
	room := max(1, w-settingIndent-names-2-right) // for the value

	var groups []string
	for _, it := range settings.Catalog {
		if !slices.Contains(groups, it.Group) {
			groups = append(groups, it.Group)
		}
	}
	said := false
	for _, group := range groups {
		first := true
		for i, r := range rows {
			if r.it.Group != group {
				continue
			}
			if first {
				if spaced && len(b.rows) > 0 {
					b.add("")
				}
				if r.it.Key == s.focus {
					from = len(b.rows) // its group is seen with it
				}
				b.add(m.look.bold.Render(fit(m.p.T(settings.GroupLabel(group)), w)))
				first = false
			} else if r.it.Key == s.focus {
				from = len(b.rows)
			}
			s.row(m, &b, i, r, names, room, right, w)
			if r.it.Key == s.focus {
				to = len(b.rows) - 1
			}
		}
		if first && !said && s.data.Properties == "" {
			said = true
			if spaced && len(b.rows) > 0 {
				b.add("")
			}
			for _, row := range wrap(m.p.T("cli.config_no_server"), w) {
				b.add(m.look.dim.Render(row))
			}
		}
	}
	return b, from, to
}

// row adds a setting: its name, its value, whether it waits for a restart, and under it
// what there is to say of it.
func (s *settingsScreen) row(m *model, b *block, i int, r shownSetting, names, room, right, w int) {
	y := len(b.rows)
	focused := r.it.Key == s.focus && !m.tabbing && m.popup == nil
	x := settingIndent + names + 2
	line := strings.Repeat(" ", settingIndent) + pad(m.p.T(r.it.Label), names) + "  "
	if e := s.edit; e != nil && e.key == r.it.Key {
		room += right
		lead := "› "
		e.input.SetWidth(max(1, room-width(lead)-3))
		e.input, _ = e.input.Update(nil) // so that it looks at the width
		shown, _ := s.item(m, lead+strings.TrimRight(e.input.View(), " "), true, m.look.cyan)
		line += shown
		if c := e.input.Cursor(); c != nil && focused {
			c.X, c.Y = min(x+1+width(lead)+c.X, w-1), y
			b.cursor = c
		}
		b.add(fit(line, w))
	} else {
		text := fit(s.text(m, r), max(1, room-2))
		style := m.look.cyan
		switch {
		case r.it.Kind == settings.Bool && s.value(r) == "true":
			style = m.look.green
		case r.it.Kind == settings.Bool:
			style = lipgloss.NewStyle()
		}
		shown, drawn := s.item(m, text, focused, style)
		b.zones = append(b.zones, zone{x0: x, y: y, text: drawn, do: pickSetting, button: i})
		if focused {
			b.cursor = underline(x+1, y)
		}
		line += shown
		if r.set.Pending && right > 0 {
			line = pad(line, x+room) + " " + m.look.yellow.Render(m.p.T("tui.settings.restart"))
		}
		b.add(fit(line, w))
	}
	under := func(mark, text string) {
		for j, row := range wrapRows(plain(text), max(1, w-settingIndent-4)) {
			if j > 0 {
				mark = " "
			}
			b.add(strings.Repeat(" ", settingIndent+2) + mark + " " + row.text)
		}
	}
	if r.set.Pending && right == 0 {
		under(m.look.yellow.Render("↻"), m.p.T("tui.settings.restart"))
	}
	if text := s.errs[r.it.Key]; text != "" {
		under(m.look.red.Render("✗"), text)
	}
	if r.set.Error.Key != "" {
		under(m.look.red.Render("✗"), m.p.M(r.set.Error))
	}
	if r.set.Note.Key != "" {
		under(m.look.dim.Render("·"), m.p.M(r.set.Note))
	}
	if by, ok := s.changed[r.it.Key]; ok && by == "" {
		under(m.look.yellow.Render("!"), m.p.T("tui.settings.outside"))
	} else if ok {
		under(m.look.yellow.Render("!"), m.p.T("tui.settings.by", plain(by)))
	}
}

// item draws a value, with the focus or not. Without colours the brackets say where the
// focus is, and only that.
func (s *settingsScreen) item(m *model, text string, focused bool, style lipgloss.Style) (shown, drawn string) {
	switch {
	case focused && m.look.plainButtons:
		drawn = "[" + text + "]"
		return m.look.tab.Bold(true).Render(drawn), drawn
	case focused:
		drawn = " " + text + " "
		return m.look.tab.Bold(true).Render(drawn), drawn
	}
	drawn = " " + text + " "
	return style.Render(drawn), drawn
}

// text is how a value is shown.
func (s *settingsScreen) text(m *model, r shownSetting) string {
	v := s.value(r)
	switch r.it.Kind {
	case settings.Bool:
		if v == "true" {
			return "☑"
		}
		return "☐"
	case settings.Choice:
		if k := r.it.ChoiceLabel(v); slices.Contains(r.it.Choices, v) && m.p.T(k) != k {
			v = m.p.T(k)
		}
	case settings.Size:
		if config.ValidMemory(v) {
			v = v[:len(v)-1] + map[byte]string{'G': " GB", 'M': " MB"}[v[len(v)-1]]
		}
	case settings.Text:
		return plain(v)
	}
	return "‹ " + plain(v) + " ›"
}

// window is the part of the rows that fits in h, with the focus in it.
func (s *settingsScreen) window(m *model, all block, from, to, h int) (b block) {
	n := len(all.rows)
	if n <= h || h <= 0 {
		s.top = 0
		return all
	}
	marks := h >= 3
	top := min(max(s.top, 0), n-h)
	for range 2 {
		above, below := 0, 0
		if marks && top > 0 {
			above = 1
		}
		if marks && top+h < n {
			below = 1
		}
		switch {
		case from < top+above:
			top = from
			if marks && top > 0 {
				top--
			}
		case to > top+h-1-below:
			top = to - h + 1
			if marks && to < n-1 {
				top++
			}
		}
		top = min(max(top, 0), n-h)
	}
	s.top = top
	rows := slices.Clone(all.rows[top : top+h])
	first, last := 0, h
	if marks && top > 0 {
		rows[0] = m.look.dim.Render("↑ " + m.p.T("tui.settings.more_above"))
		first = 1
	}
	if marks && top+h < n {
		rows[h-1] = m.look.dim.Render("↓ " + m.p.T("tui.settings.more_below"))
		last = h - 1
	}
	b.rows = rows
	for _, z := range all.zones {
		if z.y-top >= first && z.y-top < last {
			z.y -= top
			b.zones = append(b.zones, z)
		}
	}
	if c := all.cursor; c != nil && c.Y-top >= first && c.Y-top < last {
		moved := *c
		moved.Y -= top
		b.cursor = &moved
	}
	return b
}
