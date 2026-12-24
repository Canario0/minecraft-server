// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/editor"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/settings"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// settingsScreen is the tab of the settings. What is changed is a draft until it is
// saved, all of it at once, or discarded.
type settingsScreen struct {
	service Settings

	data   api.Settings
	loaded bool  // there have been settings
	err    error // why they could not be read the last time
	// Questions for the settings, and changes, are counted in the order in which they
	// are asked: an answer older than the one shown says nothing new.
	asks, shown int
	asking      bool
	again       bool      // ask again as soon as the answer comes
	since       time.Time // of the newest event in the history when the settings shown were asked for

	focus string // the key of the setting with the focus, or that it came from to a button
	// button is the button of the draft with the focus, if one has it; seen is whether
	// they were drawn the last time, so that one that is not seen cannot get it.
	button      int
	seenButtons bool
	top         int    // the first row seen, when not all of them fit
	page        int    // how many settings PgUp and PgDn go over: about those that are seen
	going       []bool // of the rows drawn last, those where a name or a note goes on from the row before

	seen    map[string]string // the value of each one when it was last read
	ours    map[string]string // the last value that was asked for here
	changed map[string]change // changed since it was seen, not here
	errs    map[string]string // why the last save of each one was refused

	draft   map[string]string      // what has been changed here and is not saved, by key
	sending map[string]string      // the draft that is being saved, if it is
	after   func(m *model) tea.Cmd // what to do once it is saved, if anything

	edit *settingEdit // what is being written, if anything
	kept *keptFile    // server.properties as it was edited and could not be saved

	// runEditor gives the terminal to the editor, and gets it back when it ends.
	runEditor func(*exec.Cmd, tea.ExecCallback) tea.Cmd
}

// change is a value that a setting was seen to have, not from here, and the time from
// which the history may say who gave it that value.
type change struct {
	value string
	since time.Time
}

// settingEdit is a setting that is being written.
type settingEdit struct {
	key   string
	input textField
}

type keptFile struct {
	f         api.SettingsFile // as it was read
	dir, path string
}

type (
	settingsMsg struct {
		id    int
		s     api.Settings
		err   error
		since time.Time // see settingsScreen.since
	}
	savedMsg struct {
		values map[string]string
		err    error
		s      api.Settings // as they are after it
		serr   error
		since  time.Time
	}
	// leftOutMsg says who would be left out by the whitelist that is about to be saved.
	leftOutMsg struct{ who *leftOut }
	fileMsg    struct {
		f   api.SettingsFile
		err error
	}
	editedMsg struct {
		k   keptFile
		err error
	}
	fileSavedMsg struct {
		k      keptFile
		err    error
		opened []string // what is said of what it lets in, if it was saved
	}
)

func newSettings(service Settings) settingsScreen {
	return settingsScreen{
		service: service, seen: map[string]string{}, ours: map[string]string{}, changed: map[string]change{}, errs: map[string]string{},
		draft:     map[string]string{},
		runEditor: tea.ExecProcess,
	}
}

// open reads the settings again, as they may have changed while the tab was not seen.
func (s *settingsScreen) open(m *model) tea.Cmd { return s.load(m) }

// refresh reads them now and then while they are seen, so that what is changed
// outside mcsctl shows up.
func (s *settingsScreen) refresh(m *model) tea.Cmd {
	if m.screen != settingsTab || s.sending != nil {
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
	id, ctx, b, limit, since := s.asks, m.ctx, s.service, m.t.setting, newest(m)
	return func() tea.Msg {
		var got api.Settings
		err := within(ctx, limit, func(ctx context.Context) (err error) { got, err = b.Settings(ctx); return err })
		return settingsMsg{id, got, err, since}
	}
}

// within makes a call to the service that has limit to answer, so that one that does
// not cannot hold what comes after it. It says when there was no answer.
func within(ctx context.Context, limit time.Duration, call func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	err := call(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		err = api.Fail(0, "cli.no_answer")
	}
	return err
}

func (s *settingsScreen) update(m *model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case settingsMsg:
		s.asking = false
		if msg.err != nil {
			s.err = msg.err
		} else if msg.id > s.shown {
			s.apply(msg.id, msg.s, msg.since)
		}
		if s.again {
			return s.load(m)
		}
	case savedMsg:
		return s.saved(m, msg)
	case leftOutMsg:
		values, after := s.sending, s.after
		s.sending, s.after = nil, nil
		values, same := s.stillDraft(values)
		asks := len(opens(values)) > 0 || msg.who != nil // and would take the keys of something else
		switch {
		case !same || asks && m.writing():
			m.note = note{id: m.note.id + 1, text: m.p.T("tui.settings.meanwhile"), warn: true}
			return nil
		case asks && m.popup != nil:
			m.note = note{id: m.note.id + 1, text: m.p.T("tui.settings.something_open"), warn: true}
			return nil
		case len(values) > 0:
			return s.ask(m, values, after, msg.who)
		case after != nil:
			return after(m)
		}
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
// it: from the game, or by hand in server.properties. Who it was is in the history,
// after what it had when it was asked for the time before.
func (s *settingsScreen) apply(id int, got api.Settings, since time.Time) {
	s.shown, s.data, s.loaded, s.err = id, got, true, nil
	for _, it := range got.Items {
		if before, ok := s.seen[it.Key]; ok && before != it.Value && it.Value != s.ours[it.Key] {
			s.changed[it.Key] = change{it.Value, s.since}
		}
		s.seen[it.Key] = it.Value
		if v, ok := s.draft[it.Key]; ok && v == it.Value {
			delete(s.draft, it.Key) // it is no longer a change
		}
	}
	s.since = since
	if rows := s.rows(); len(rows) > 0 && !slices.ContainsFunc(rows, func(r shownSetting) bool { return r.it.Key == s.focus }) {
		s.focus = rows[0].it.Key
	}
}

// newest is the time of the newest event of the history, as the service tells it.
func newest(m *model) time.Time {
	if len(m.st.History) == 0 {
		return time.Time{}
	}
	return m.st.History[0].At
}

// who gave a setting the value that it was seen to change to, as the history says:
// empty if it was outside mcsctl, from the game or by hand in a file, as when the
// history says nothing of it.
func who(m *model, key string, c change) string {
	it, _ := settings.Find(key)
	set := key + "=" + c.value
	for _, e := range m.st.History {
		if !e.At.After(c.since) {
			break
		}
		gave := e.Detail == set || strings.HasPrefix(e.Detail, set+";")
		switch {
		case e.Action == "setting" && gave:
			return e.User
		case e.Action == "settings_file" && e.Detail == it.File:
			return e.User
		case e.Action == "setting_game" && gave:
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

// value is the one that is shown: that of the draft, if it has one.
func (s *settingsScreen) value(r shownSetting) string {
	if v, ok := s.draft[r.it.Key]; ok {
		return v
	}
	return r.set.Value
}

func (s *settingsScreen) pressed(m *model, k tea.KeyPressMsg) tea.Cmd {
	name := k.String()
	s.settle()
	if s.button != noButton {
		return s.onButton(m, settingsKeys.action(name))
	}
	if e := s.edit; e != nil {
		if a := editKeys.action(name); a != none {
			return m.do(a)
		}
		if a := settingsKeys.action(name); a == settingDown || a == settingUp || a == settingPageUp || a == settingPageDn || a == settingsBack || a == settingsZone {
			s.putEdit(m) // what is written goes to the draft, as from any other field
			return m.do(a)
		}
		return e.input.take(k)
	}
	// A setting of text takes what is typed at once, digits and spaces too, as a field
	// to write in does everywhere: no Enter first.
	if r, _, ok := s.focused(); ok && r.it.Kind == settings.Text && m.online() && (typed(k) || name == selectAllKey) {
		s.begin(m, r)
		return s.edit.input.take(k)
	}
	return m.byKey(settingsKeys.action(name))
}

// typed reports whether a key is text, or one that changes text: not one that moves
// the focus, nor one with Ctrl or Alt.
func typed(k tea.KeyPressMsg) bool {
	switch k.String() {
	case "backspace", "delete":
		return true
	}
	return k.Text != "" && k.Mod&(tea.ModCtrl|tea.ModAlt) == 0
}

func (s *settingsScreen) paste(text string) {
	if s.edit == nil {
		return
	}
	s.edit.input.take(tea.PasteMsg{Content: oneLine(text)})
}

// pick is a click on a setting: the same as the focus on it and Enter. What is being
// written goes to the draft first, as with any other key that leaves it.
func (s *settingsScreen) pick(m *model, i int) tea.Cmd {
	rows := s.rows()
	if i < 0 || i >= len(rows) {
		return nil
	}
	s.putEdit(m)
	s.focus, s.button, m.tabbing = rows[i].it.Key, noButton, false
	return s.do(m, settingEnter)
}

func (s *settingsScreen) do(m *model, a action) tea.Cmd {
	if !m.online() && a != settingsBack {
		return nil // the settings are not shown: only the way out is
	}
	switch a {
	case keepSetting:
		s.putEdit(m)
		return nil
	case cancelSetting:
		s.edit = nil
		return nil
	case selectText:
		if s.edit != nil {
			s.edit.input.selectAll()
		}
		return nil
	case leaveButtons:
		s.button = noButton
		return nil
	case saveDraft:
		return s.save(m, nil)
	case settingsBack:
		return m.do(goToTabs)
	case settingsZone:
		if s.pending() > 0 && !s.seenButtons {
			m.base() // the draft can be from this very key: whether its buttons fit is known once drawn
		}
		if s.pending() > 0 && s.seenButtons && s.sending == nil {
			s.button = saveButton
		}
		return nil
	}
	r, i, ok := s.focused()
	if !ok {
		return nil
	}
	rows := s.rows()
	switch a {
	case settingUp:
		s.focus = rows[max(0, i-1)].it.Key
	case settingDown:
		s.focus = rows[min(len(rows)-1, i+1)].it.Key
	case settingPageUp:
		s.focus = rows[max(0, i-max(1, s.page))].it.Key
	case settingPageDn:
		s.focus = rows[min(len(rows)-1, i+max(1, s.page))].it.Key
	case settingLess, settingMore:
		dir := 1
		if a == settingLess {
			dir = -1
		}
		s.step(m, r, dir)
	case settingToggle:
		if r.it.Kind == settings.Bool {
			s.step(m, r, 1)
		}
	case settingEnter:
		switch r.it.Kind {
		case settings.Bool:
			s.step(m, r, 1)
		case settings.Choice: // the next one, and after the last the first: Enter acts
			if i := slices.Index(r.it.Choices, s.value(r)); i >= 0 {
				s.set(m, r.it.Key, r.it.Choices[(i+1)%len(r.it.Choices)])
			}
		default:
			s.begin(m, r)
		}
	case editFile:
		return s.editFile(m)
	}
	return nil
}

// step changes a value to the one before or after it. A box only has two.
func (s *settingsScreen) step(m *model, r shownSetting, dir int) {
	now := s.value(r)
	next := ""
	switch r.it.Kind {
	case settings.Choice:
		if i := slices.Index(r.it.Choices, now) + dir; i >= 0 && i < len(r.it.Choices) && slices.Contains(r.it.Choices, now) {
			next = r.it.Choices[i]
		}
	case settings.Bool:
		next = strconv.FormatBool(now != "true")
	case settings.Int:
		if n, err := strconv.Atoi(now); err == nil {
			next = strconv.Itoa(min(r.it.Max, max(r.it.Min, n+dir)))
		}
	case settings.Size:
		next = nextMemory(now, dir)
	case settings.Duration:
		next = nextDuration(r.it.Key, now, dir)
	}
	if next != "" && next != now {
		s.set(m, r.it.Key, next)
	}
}

// nextMemory goes to the next whole gigabyte, from 1 GB.
func nextMemory(now string, dir int) string {
	bytes, ok := config.MemoryBytes(now)
	if !ok {
		return ""
	}
	gb := int(bytes >> 30)
	if dir > 0 {
		gb++
	} else if bytes%(1<<30) == 0 {
		gb--
	}
	if gb < 1 {
		return ""
	}
	return strconv.Itoa(gb) + "G"
}

// The times that the arrows go through: those in between can be written.
var durationSteps = map[string][]time.Duration{
	"server.stop_timeout":   {10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour},
	"server.warn_players":   {0, 10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute},
	"backups.every":         {0, time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour, 48 * time.Hour, 7 * 24 * time.Hour},
	"backups.warn_players":  {0, 10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute},
	"updates.check_every":   {0, time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour, 48 * time.Hour, 7 * 24 * time.Hour},
	"updates.start_timeout": {5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 6 * time.Hour},
}

func nextDuration(key, now string, dir int) string {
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
	s.edit = &settingEdit{key: r.it.Key, input: newField(s.value(r), textMost)}
	m.note.text = ""
}

// set puts a value in the draft, or takes it out if it is the one that there is.
func (s *settingsScreen) set(m *model, key, value string) {
	m.note.text = ""
	delete(s.errs, key) // it was for another value
	if value == s.seen[key] {
		delete(s.draft, key)
	} else {
		s.draft[key] = value
	}
}

// putEdit puts what is being written in the draft.
func (s *settingsScreen) putEdit(m *model) {
	if e := s.edit; e != nil {
		s.edit = nil
		if r, _, ok := s.focused(); !ok || r.it.Key != e.key || e.input.Value() != s.value(r) {
			s.set(m, e.key, e.input.Value())
		}
	}
}

// The buttons of the draft, from the left.
const (
	noButton = iota
	saveButton
	discardButton
)

// pending is how many changes there are in the draft, with what is being written.
func (s *settingsScreen) pending() int {
	n := len(s.draft)
	if e := s.edit; e != nil {
		if _, in := s.draft[e.key]; !in {
			if r, _, ok := s.focused(); ok && r.it.Key == e.key && e.input.Value() != s.value(r) {
				n++
			}
		}
	}
	return n
}

// settle takes the focus from the buttons if they are gone.
func (s *settingsScreen) settle() {
	if s.pending() == 0 || s.sending != nil || !s.seenButtons {
		s.button = noButton
	}
}

// onButton is what a key does on a button of the draft. ←→ choose one, as in any row of
// buttons, and so do Tab and Shift+Tab, which then go on to the zone after or before:
// none after Discard, and the settings before Save. None goes round. ↑↓ and PgUp/PgDn
// scroll the settings under the buttons, which stay: they never leave them, nor come here.
func (s *settingsScreen) onButton(m *model, a action) tea.Cmd {
	switch a {
	case settingLess:
		s.button = saveButton
	case settingMore:
		s.button = discardButton
	case settingsZone:
		s.button = discardButton
	case settingsBack:
		if s.button == discardButton {
			s.button = saveButton
		} else {
			s.button = noButton
		}
	case settingEnter:
		return s.press(m, s.button)
	case settingToggle:
		m.releaseSpace() // what gets the focus then may be a box
		return s.press(m, s.button)
	case settingUp, settingDown, settingPageUp, settingPageDn:
		// The buttons never scroll away, and the focus never leaves them this way: the
		// settings scroll under them instead, as all of them can be read before a save.
		s.top = max(0, s.top+map[action]int{settingUp: -1, settingDown: 1, settingPageUp: -s.page, settingPageDn: s.page}[a])
	default:
		return m.byKey(a)
	}
	return nil
}

// press is what a button of the draft does, with a key or a click.
func (s *settingsScreen) press(m *model, button int) tea.Cmd {
	s.settle()
	if !s.seenButtons || s.sending != nil {
		return nil
	}
	switch button {
	case saveButton:
		return s.save(m, nil)
	case discardButton:
		return s.discard(m)
	}
	return nil
}

// unsaved is how many changes there are in the draft, with what is being written.
func (s *settingsScreen) unsaved(m *model) int {
	s.putEdit(m)
	return len(s.draft)
}

// stillDraft is what is left to save of values, which was the draft before: not what the
// service has by now. same is whether none of them has another value here since.
func (s *settingsScreen) stillDraft(values map[string]string) (left map[string]string, same bool) {
	left = map[string]string{}
	for k, v := range values {
		switch now, ok := s.draft[k]; {
		case ok && now == v:
			left[k] = v
		case ok || s.seen[k] != v:
			return nil, false
		}
	}
	return left, true
}

// opens are the settings of values that let in whoever finds the server, in the order in
// which they are shown.
func opens(values map[string]string) []string {
	var keys []string
	for _, it := range settings.Catalog {
		if v, ok := values[it.Key]; ok && settings.Opens(it.Key, v) != "" {
			keys = append(keys, it.Key)
		}
	}
	return keys
}

// closes is whether values turn the whitelist on.
func (s *settingsScreen) closes(values map[string]string) bool {
	return values["white-list"] == "true" && slices.ContainsFunc(s.data.Items, func(set api.Setting) bool {
		return set.Key == "white-list" && set.Value == "false"
	})
}

// leftOut are those who play and could not join again with the whitelist on. Without names,
// it is not known.
type leftOut struct{ names []string }

func (o *leftOut) text(m *model) string {
	if len(o.names) == 0 {
		return m.p.T("tui.settings.left_out.unknown")
	}
	key := "tui.settings.left_out.many"
	if len(o.names) == 1 {
		key = "tui.settings.left_out.one"
	}
	return m.p.T(key, m.list(o.names, 2*(min(m.width, popupWidth)-6)))
}

// look asks who would be left out: nil if nobody would.
func (s *settingsScreen) look(m *model) tea.Cmd {
	ctx, b, limit := m.ctx, m.roster.service, m.t.setting
	return func() tea.Msg {
		var list api.PlayerList
		err := within(ctx, limit, func(ctx context.Context) (err error) { list, err = b.Players(ctx); return err })
		if err != nil || !list.OnlineKnown || present.Unread(list, roster.WhitelistFile) || present.Unread(list, roster.OpsFile) {
			return leftOutMsg{&leftOut{}}
		}
		var names []string
		for _, p := range list.Players {
			if p.Online && !p.Listed && p.Level == 0 {
				names = append(names, p.Name)
			}
		}
		if len(names) == 0 || list.Whitelist { // that Minecraft has it on
			return leftOutMsg{}
		}
		return leftOutMsg{&leftOut{names}}
	}
}

// save sends the whole draft, after asking about what lets more people in or leaves
// somebody out, and then does after, if it is all saved.
func (s *settingsScreen) save(m *model, after func(*model) tea.Cmd) tea.Cmd {
	s.putEdit(m)
	switch {
	case s.sending != nil:
		if after != nil {
			s.after = after
		}
		return nil
	case len(s.draft) == 0:
		if after != nil {
			return after(m)
		}
		return nil
	}
	values := maps.Clone(s.draft) // what is changed from now on waits for the next save
	if s.closes(values) && m.online() && m.phase() == supervisor.Running {
		s.sending, s.after = values, after // it is part of the save
		return s.look(m)
	}
	return s.ask(m, values, after, nil)
}

// ask sends values, or asks first if it has to. out is who they leave out, if anybody.
func (s *settingsScreen) ask(m *model, values map[string]string, after func(*model) tea.Cmd, out *leftOut) tea.Cmd {
	if !s.closes(values) { // not any more
		out = nil
	}
	if len(opens(values)) > 0 || out != nil {
		return m.open(opening{values, out, after})
	}
	return s.send(m, values, after)
}

// send asks the service to save values, all of them or none, on the files that have been
// read: one that has changed since is not written over.
func (s *settingsScreen) send(m *model, values map[string]string, after func(*model) tea.Cmd) tea.Cmd {
	s.sending, s.after = values, after
	for k, v := range values {
		s.ours[k] = v
		delete(s.changed, k)
	}
	m.note.text = ""
	s.asks++
	ctx, b, limit, since := m.ctx, s.service, m.t.setting, newest(m)
	ch := api.SettingsChanges{Values: values, Config: s.data.Config, Properties: s.data.Properties}
	return func() tea.Msg {
		err := within(ctx, limit, func(ctx context.Context) error { return b.SetSettings(ctx, ch) })
		var got api.Settings
		serr := within(ctx, limit, func(ctx context.Context) (err error) { got, err = b.Settings(ctx); return err })
		return savedMsg{values, err, got, serr, since}
	}
}

// saved is the answer to a save. Whatever it was, it is said; what was not saved stays
// in the draft.
func (s *settingsScreen) saved(m *model, msg savedMsg) tea.Cmd {
	after := s.after
	s.sending, s.after = nil, nil
	if after != nil && msg.err != nil {
		defer func() { m.note.text += " " + m.p.T("tui.settings.stayed") }() // whatever went wrong
	}
	// What it read after saving is newer than what any read asked for before now has: one
	// asked for while it was saved can be from before, and is not shown when it comes.
	// If it could not read, the settings are read again, and that is shown.
	s.shown = s.asks
	if msg.serr == nil {
		s.apply(s.asks, msg.s, msg.since)
	}
	var invalid *api.Error
	switch {
	case msg.err == nil:
		for k, v := range msg.values {
			if s.draft[k] == v {
				delete(s.draft, k)
			}
			s.here(m, k, v)
		}
		cmds := []tea.Cmd{m.good(m.plural("tui.settings.saved", len(msg.values)))}
		if msg.serr != nil {
			cmds = append(cmds, s.load(m))
		}
		switch {
		case after == nil:
		case len(s.draft) == 0:
			cmds = append(cmds, after(m))
		default: // changed while it was saved: it is asked again
			cmds = append(cmds, m.open(unsavedChanges{after}))
		}
		return tea.Batch(cmds...)
	case errors.Is(msg.err, api.ErrSettingsChanged):
		m.note = note{id: m.note.id + 1, text: m.p.T("tui.settings.changed"), warn: true}
		if msg.serr != nil {
			return s.load(m)
		}
	case errors.As(msg.err, &invalid) && invalid.Code == 400 && len(invalid.Keys) == len(invalid.Msgs):
		byKey := map[string][]i18n.Message{}
		for i, k := range invalid.Keys {
			byKey[k] = append(byKey[k], invalid.Msgs[i])
		}
		for k, msgs := range byKey {
			s.errs[k] = m.explain(&api.Error{Code: invalid.Code, Msgs: msgs})
		}
		for _, r := range s.rows() {
			if _, bad := byKey[r.it.Key]; bad {
				s.focus, s.button, m.tabbing = r.it.Key, noButton, false // where it is
				break
			}
		}
		m.note = note{id: m.note.id + 1, text: m.plural("tui.settings.invalid", len(byKey)), bad: true}
	default:
		m.note = note{id: m.note.id + 1, text: s.explain(m, msg.err), bad: true}
	}
	return nil
}

// discard leaves every value as the service has it, and reads them again.
func (s *settingsScreen) discard(m *model) tea.Cmd {
	if s.sending != nil {
		return nil // what is being saved is not a draft any more
	}
	if e := s.edit; e != nil {
		if _, in := s.draft[e.key]; !in {
			s.putEdit(m) // what is being written is a change too
		}
	}
	s.edit, s.button = nil, noButton
	n := len(s.draft)
	var names []string
	for _, r := range s.rows() {
		if _, ok := s.draft[r.it.Key]; ok {
			names = append(names, m.p.T(r.it.Label))
		}
	}
	for k := range s.draft {
		delete(s.errs, k)
	}
	clear(s.draft)
	if n == 0 {
		return nil
	}
	text := strings.TrimSuffix(m.plural("tui.settings.discarded", n), ".") + ": " + strings.Join(names, ", ") + "."
	return tea.Batch(m.good(text), s.load(m))
}

// explain says why a change was not saved. Without an answer it may still be: the
// service goes on with it.
func (s *settingsScreen) explain(m *model, err error) string {
	if msgs := api.Messages(err); len(msgs) == 1 && msgs[0].Key == "cli.no_answer" {
		return m.p.T("tui.settings.no_answer")
	}
	return m.explain(err)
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

// opening asks, before a save of values, about those that let in whoever
// finds the server: anybody with any name, or anybody at all; and about the whitelist that
// leaves out somebody who plays.
type opening struct {
	values map[string]string
	out    *leftOut // nil if nobody is
	after  func(*model) tea.Cmd
}

func (o opening) next(m *model) dialog {
	s := &m.settings
	left, same := s.stillDraft(o.values)
	if !same || !slices.Equal(opens(left), opens(o.values)) || o.out != nil && !s.closes(left) || s.sending != nil {
		return nil
	}
	o.values = left
	return o
}

func (o opening) sheet(m *model) sheet {
	keys := opens(o.values)
	names := map[string]string{"online-mode": "online", "white-list": "whitelist"}
	title, yes := m.p.T("tui.settings.opens.title"), m.p.T("tui.button.save")
	switch {
	case o.out != nil && len(keys) > 0:
		title = m.p.T("tui.settings.unsaved.title")
	case o.out != nil:
		title = m.p.T("tui.settings.left_out.title")
	case len(keys) == 1:
		name := names[keys[0]]
		title, yes = m.p.T("tui.settings."+name+".title"), m.p.T("tui.settings."+name+".yes")
	}
	var text []para
	for _, k := range keys {
		text = append(text, para{text: m.p.T(settings.Opens(k, "false"))})
	}
	if o.out != nil {
		text = append(text, para{text: o.out.text(m)})
	}
	return sheet{
		id: "opening " + strings.Join(keys, " "), title: title,
		text: append(text, para{}),
		buttons: []button{
			{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
			{label: yes, loses: true, press: func(m *model) tea.Cmd {
				m.close()
				return m.settings.send(m, o.values, o.after)
			}},
		},
	}
}

// unsavedChanges asks what to do with the draft before something that would leave it
// behind: another tab, the menu of the server, or quitting.
type unsavedChanges struct{ then func(*model) tea.Cmd }

func (u unsavedChanges) next(m *model) dialog {
	if len(m.settings.draft) == 0 || m.settings.sending != nil {
		return nil
	}
	return u
}

func (u unsavedChanges) sheet(m *model) sheet {
	s := &m.settings
	text := []para{{text: m.plural("tui.settings.unsaved", len(s.draft))}}
	for _, r := range s.rows() {
		if _, ok := s.draft[r.it.Key]; ok {
			text = append(text, para{mark: "●", text: m.p.T(r.it.Label), style: m.look.yellow.Render})
		}
	}
	return sheet{
		id: "unsaved", title: m.p.T("tui.settings.unsaved.title"),
		text: append(text, para{}),
		buttons: []button{
			{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
			{label: m.p.T("tui.button.save"), press: func(m *model) tea.Cmd {
				m.close()
				return m.settings.save(m, u.then)
			}},
			{label: m.p.T("tui.button.discard"), loses: true, press: func(m *model) tea.Cmd {
				m.close()
				return tea.Batch(m.settings.discard(m), u.then(m))
			}},
		},
	}
}

// beforeLeaving does then, after asking what to do with the draft of the settings, if
// there is one.
func (m *model) beforeLeaving(then func(*model) tea.Cmd) tea.Cmd {
	if m.settings.unsaved(m) == 0 {
		return then(m)
	}
	if p := m.popup; p != nil {
		if _, asking := p.dialog.(unsavedChanges); asking {
			return nil
		}
	}
	return m.open(unsavedChanges{then})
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
	ctx, b, limit := m.ctx, s.service, m.t.setting
	return func() tea.Msg {
		var f api.SettingsFile
		err := within(ctx, limit, func(ctx context.Context) (err error) {
			f, err = b.SettingsFile(ctx, api.SettingsProperties)
			return err
		})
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
	return s.runEditor(editor.Command(k.path), func(err error) tea.Msg { return editedMsg{k, err} })
}

// edited sends what was written, if anything was.
func (s *settingsScreen) edited(m *model, msg editedMsg) tea.Cmd {
	k := msg.k
	data, err := os.ReadFile(k.path)
	switch {
	case err != nil:
		s.kept = nil
		os.RemoveAll(k.dir)
		m.fail(err)
		return nil
	case string(data) == k.f.Content:
		s.kept = nil
		os.RemoveAll(k.dir)
		if msg.err != nil {
			m.fail(&api.Error{Msgs: []i18n.Message{editor.Failed(msg.err)}})
			return nil
		}
		return m.good(m.p.T("cli.config_unchanged"))
	case msg.err != nil:
		s.keep(m, k, &api.Error{Msgs: []i18n.Message{editor.Failed(msg.err)}})
		return nil
	}
	ctx, b, limit := m.ctx, s.service, m.t.setting
	f := k.f
	f.Content = string(data)
	opened := openedBy(k.f.Content, f.Content)
	return func() tea.Msg {
		return fileSavedMsg{k, within(ctx, limit, func(ctx context.Context) error { return b.SaveSettingsFile(ctx, f) }), opened}
	}
}

func (s *settingsScreen) fileSaved(m *model, msg fileSavedMsg) tea.Cmd {
	s.shown = s.asks // as in saved: what was asked for before can be from before the save
	if msg.err == nil {
		s.kept = nil
		os.RemoveAll(msg.k.dir)
		if len(msg.opened) > 0 {
			text := m.p.T("cli.config_saved")
			for _, o := range msg.opened {
				text += ". " + m.p.T(o)
			}
			m.note = note{id: m.note.id + 1, text: text, warn: true} // it stays: it is a warning
			return s.load(m)
		}
		return tea.Batch(m.good(m.p.T("cli.config_saved")), s.load(m))
	}
	s.keep(m, msg.k, msg.err)
	if errors.Is(msg.err, api.ErrSettingsChanged) {
		s.kept = nil // the next time, from the file as it is then
		return s.load(m)
	}
	return nil
}

// openedBy is what is said of the settings that an edit of server.properties turns
// to a value that lets in whoever finds the server.
func openedBy(before, after string) []string {
	was, _ := instance.ParseProperties([]byte(before))
	is, err := instance.ParseProperties([]byte(after))
	if err != nil {
		return nil // it is not saved
	}
	return settings.Opened(was, is)
}

// keep says why what was written in the editor was not saved, and where it is.
func (s *settingsScreen) keep(m *model, k keptFile, err error) {
	s.kept = &k
	text := s.explain(m, err)
	if !strings.HasSuffix(text, ".") {
		text += "."
	}
	m.note = note{id: m.note.id + 1, text: text + " " + m.p.T("cli.config_kept", k.path), bad: true}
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

// hints are the keys of the bar: the one for the focus first, then Esc, the keys of the
// tab, the server, and how to leave.
func (s *settingsScreen) hints(m *model) []hint {
	s.settle()
	server, quitting := everywhereKeys.hint(openMenu, m.p.T("tui.server")), alwaysKeys.hint(quit, m.p.T("tui.quit"))
	mouse := everywhereKeys.hint(toggleMouse, m.mouseLabel())
	save := settingsKeys.hint(saveDraft, m.p.T("tui.save"))
	tabs := hint{key: m.tabSpan(settingsKeys), label: m.p.T("tui.tabs"), do: goToTabs}
	if !m.online() { // what is shown is why there are no settings
		return []hint{tabs, mouse, server, quitting}
	}
	if s.edit != nil { // Esc always says that it undoes what is being written
		hints := []hint{editKeys.hint(keepSetting, m.p.T("tui.done")).kept()}
		for _, h := range m.escapeHint() {
			hints = append(hints, h.kept())
		}
		return append(hints, save, editKeys.hint(selectText, m.p.T("tui.select_all")), server, quitting)
	}
	if s.button != noButton {
		label := map[int]string{saveButton: "tui.save", discardButton: "tui.discard"}[s.button]
		hints := append([]hint{settingsKeys.hint(settingEnter, m.p.T(label)).kept()}, m.escapeHint()...)
		return append(hints, hint{key: settingsKeys.pair(settingLess, settingMore), label: m.p.T("tui.popup.choose"), do: settingMore},
			mouse, server, quitting)
	}
	// What is done to the setting with the focus goes first, and always stays, as does
	// how to leave; the rest have other ways.
	var hints []hint
	if r, _, ok := s.focused(); ok {
		change := hint{key: settingsKeys.pair(settingLess, settingMore), label: m.p.T("tui.change"), do: settingMore}
		switch r.it.Kind {
		case settings.Bool:
			hints = append(hints, settingsKeys.hint(settingToggle, m.p.T("tui.change")).kept())
		case settings.Choice:
			hints = append(hints, change.kept())
		case settings.Text: // what is typed is written at once; Enter too shows all of it
			hints = append(hints, settingsKeys.hint(settingEnter, m.p.T("tui.write")).kept())
		default:
			hints = append(hints, change.kept(), settingsKeys.hint(settingEnter, m.p.T("tui.edit")))
		}
	}
	// The way to the buttons of a draft, and how to move: both stay, and where only one
	// fits, the draft is what matters.
	hints = append(hints, m.escapeHint()...)
	if s.pending() > 0 && s.seenButtons && s.sending == nil {
		hints = append(hints, settingsKeys.hint(settingsZone, m.p.T("tui.settings.to_save")).kept())
	}
	if len(hints) > 0 {
		hints = append(hints, hint{key: settingsKeys.pair(settingUp, settingDown), label: m.p.T("tui.move"), do: settingDown, keep: true})
	}
	if s.pending() > 0 {
		hints = append(hints, save)
	}
	if s.data.Properties != "" {
		hints = append(hints, settingsKeys.hint(editFile, m.p.T("tui.edit_file")))
	}
	return append(hints, tabs, mouse, server, quitting)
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
	// At the foot, while there is a draft, how many changes it has and the buttons, which
	// never scroll away. Where both do not fit in a row the number goes to the title.
	foot, line := s.foot(m, w, &title)
	if len(foot.rows) > 0 && h < 2+len(foot.rows) {
		foot, line = block{}, false // no room for the settings and for them
	}
	s.seenButtons = len(foot.zones) > 0
	s.settle()
	room := h - len(foot.rows)
	if line {
		room--
	}
	s.page = max(1, room/2) // settings, with their notes and the names of the groups
	all, from, to := s.lines(m, w, true)
	if len(all.rows) > room {
		all, from, to = s.lines(m, w, false) // without the spaces between the groups
	}
	b = s.window(m, all, from, to, room)
	for len(b.rows) < room && len(foot.rows) > 0 { // the buttons at the foot of the box
		b.add("")
	}
	if line {
		b.add(separator)
	}
	b.place(foot, 0)
	return title, b
}

// separator is a row that the frame draws as a line across it.
const separator = "\x00─"

// foot is the row of the draft: how many changes, and the buttons Save and Discard, as
// those of the pop-ups. Where both do not fit, the number goes to the title. line is
// whether there is room for a line above it.
func (s *settingsScreen) foot(m *model, w int, title *string) (b block, line bool) {
	n := s.pending()
	if n == 0 && s.sending == nil {
		return b, false
	}
	line = m.height >= roomy
	if s.sending != nil {
		b.add(m.look.dim.Render(fit(m.p.T("tui.settings.saving"), w)))
		return b, line
	}
	buttons := []button{{label: m.p.T("tui.button.save")}, {label: m.p.T("tui.button.discard")}}
	row, x, size := "", 0, 0
	for _, it := range buttons {
		size += width(it.label) + 4
	}
	size += 4 * (len(buttons) - 1)
	count := m.look.yellow.Render("●") + " " + m.plural("tui.settings.draft", n)
	start := w - size - 1
	if width(count)+2 > start {
		*title += " · " + m.p.T("tui.settings.draft.title", strconv.Itoa(n))
		count, start = "", max(0, w-size-1)
	}
	if size > w {
		b.add(fit(count, w))
		return b, line // no buttons that cannot be seen
	}
	row, x = count, width(count)
	for i, it := range buttons {
		focused := s.button == i+1 && !m.tabbing && m.popup == nil
		text := "  " + it.label + "  "
		if focused && m.look.plainButtons {
			text = "[ " + it.label + " ]"
		}
		if x < start {
			row += strings.Repeat(" ", start-x)
			x = start
		}
		b.zones = append(b.zones, zone{x0: x, y: 0, text: text, do: draftButton, button: i + 1})
		if focused {
			b.cursor = underline(x+2, 0)
		}
		row += m.look.button(focused, it.danger).Render(text)
		x += width(text)
		start = x + 4
	}
	b.add(row)
	return b, line
}

// lines are all the rows, and those of the focus.
func (s *settingsScreen) lines(m *model, w int, spaced bool) (b block, from, to int) {
	s.going = s.going[:0]
	defer func() { s.going = append(s.going, make([]bool, max(0, len(b.rows)-len(s.going)))...) }()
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
	focused := r.it.Key == s.focus && !m.tabbing && m.popup == nil && s.button == noButton
	x := settingIndent + names + 2
	// A name that is longer than its column goes on in the rows under it: it is never
	// cut, as the end of some is the name of the setting in the file.
	label := wrap(m.p.T(r.it.Label), names)
	if len(label) == 0 {
		label = []string{""}
	}
	line := strings.Repeat(" ", settingIndent) + pad(label[0], names) + "  "
	if _, ok := s.draft[r.it.Key]; ok {
		line = m.look.yellow.Render("●") + strings.Repeat(" ", settingIndent-1) + pad(label[0], names) + "  "
	}
	if e := s.edit; e != nil && e.key == r.it.Key {
		room += right
		lead := "› "
		value := e.input.fitTo(max(1, room-width(lead)-3))
		shown, _ := m.item(lead+value, true, m.look.cyan)
		line += e.input.marked(shown, value, 1+width(lead), true)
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
		shown, drawn := m.item(text, focused, style)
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
	for _, more := range label[1:] {
		s.going = append(s.going, make([]bool, max(0, len(b.rows)-len(s.going)))...)
		s.going = append(s.going, true)
		b.add(fit(strings.Repeat(" ", settingIndent)+more, w))
	}
	under := func(mark, text string) {
		for j, row := range wrapRows(plain(text), max(1, w-settingIndent-4)) {
			if j > 0 {
				mark = " "
				s.going = append(s.going, make([]bool, max(0, len(b.rows)-len(s.going)))...)
				s.going = append(s.going, true)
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
	if focused && r.it.Help != "" {
		under(m.look.dim.Render("·"), m.p.T(r.it.Help))
	}
	if r.set.Note.Key != "" {
		under(m.look.dim.Render("·"), m.p.M(r.set.Note))
	}
	if c, ok := s.changed[r.it.Key]; ok {
		if by := who(m, r.it.Key, c); by != "" {
			under(m.look.yellow.Render("!"), m.p.T("tui.settings.by", plain(by)))
		} else {
			under(m.look.yellow.Render("!"), m.p.T("tui.settings.outside"))
		}
	}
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
			unit := "unit.mb"
			if v[len(v)-1] == 'G' {
				unit = "unit.gb"
			}
			v = v[:len(v)-1] + " " + m.p.T(unit)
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
	if s.button != noButton { // the focus is on a button, which is always seen
		s.top = top
		return s.cut(m, all, top, h)
	}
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
	// Where the focus and what is said under it do not fit, the focus is what is seen.
	if c := all.cursor; c != nil {
		above, below := 0, 0
		if marks && top > 0 {
			above = 1
		}
		if marks && top+h < n {
			below = 1
		}
		if c.Y < top+above || c.Y > top+h-1-below {
			top = c.Y
			if marks && top > 0 {
				top--
			}
			top = min(max(top, 0), n-h)
		}
	}
	// It never begins with the end of a name or a note, whose setting would not be seen: it goes
	// on to the next one if the focus is not before it, and otherwise back to the name.
	// Where neither fits, that end is not shown.
	seen := func(top int) int {
		if marks && top > 0 {
			return top + 1
		}
		return top
	}
	going := func(top int) bool { i := seen(top); return i < len(s.going) && s.going[i] }
	if going(top) {
		down := top
		for going(down) && seen(down) < from && down < n-h {
			down++
		}
		up := top
		for going(up) && up > 0 {
			up--
		}
		switch {
		case !going(down):
			top = down
		case to < up+h-1: // the focus is still seen, above what says that there is more
			top = up
		}
	}
	s.top = top
	return s.cut(m, all, top, h)
}

// cut is the part of the rows from top that fits in h, with what says there is more.
func (s *settingsScreen) cut(m *model, all block, top, h int) (b block) {
	n := len(all.rows)
	marks := h >= 3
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
	for i := first; i < last && top+i < len(s.going) && s.going[top+i]; i++ {
		rows[i] = ""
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
