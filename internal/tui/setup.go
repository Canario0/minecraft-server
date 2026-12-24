// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// loaderCalls is how many call timeouts a loader request gets.
const loaderCalls = 10

// installer is what the onboarding uses: it begins with the settings that config.toml has.
type installer interface {
	Setup
	Catalog
	Settings(context.Context) (api.Settings, error)
}

// onboardingScreen creates a server, one step at a time. Until the last one is confirmed the
// service is only asked questions: nothing is downloaded or created before that.
type onboardingScreen struct {
	service installer

	lists map[listKey]*versionList // what the service has said, for each loader
	base  *api.SetupOptions        // the first answer, for what does not depend on the loader

	step     int
	at       field // what has the focus
	before   field // what had it in the step before going to its buttons
	top      int   // the first row seen, when not all of them fit
	loader   string
	choice   int    // of the versions, newest first
	cursor   int    // where the focus is, or was, in the list of the versions
	listTop  int    // the first version seen in it
	listRows int    // how many rows it has, with the names of the series
	keep     string // the version chosen before the list changed, until it is found in it
	gaveWay  string // that it was not, and which one is chosen instead
	toEnd    bool   // End was pressed before the oldest versions were known
	adminAt  string // the name as it was when the step began: Esc undoes what was written
	tests    bool   // the test versions are shown too
	memory   int    // GB
	moved    bool   // the person has changed it
	memNow   string // what config.toml has, once it is known
	backups  backupChoice
	open     bool
	admin    textField
	hardcore bool
	eula     bool
	problem  string // what is wrong with what the focus is on
	hint     string // what to do to go on

	// The Mods step: the suggested mods and those added from the search, each with its box,
	// for the loader and game of modsFor; the suggested ones without a version are missing.
	mods       []api.SetupMod
	missing    []string
	modsFor    modsKey
	modsAsking bool
	modsErr    error

	plan     *api.SetupPlan // of the version that was chosen
	planFor  planKey
	planning *planKey  // being asked
	testOK   *planKey  // a test version that the person has accepted
	again    bool      // the interrupted installation is being started again
	run      *setupRun // the installation asked from here
	watched  bool      // the installation of somebody else has been seen
	ended    string    // what happened to it, if it ended without a server
	hidden   bool      // what has the focus did not fit the last time it was drawn
	// Past the first or the last that takes the focus, ↑↓ and PgUp/PgDn scroll the rest
	// of the text, away from the focus; free says so, and home is where it was seen.
	free     bool
	home     int
	rows     int  // how many rows of the step were seen, the last time
	overflow bool // and whether there were more
}

type listKey struct {
	loader   string
	unstable bool
}

type modsKey struct{ loader, game string }

type planKey struct {
	loader, version string
	unstable        bool
}

// versionList is an answer to the options of a loader: its newest versions, and all of
// them once the person gets near the end of those.
type versionList struct {
	asking   bool
	o        api.SetupOptions
	err      error          // of the question itself, not of the list
	all      []string       // every version, once asked for
	fetching bool           // they are being asked for
	fetchErr error          // why they could not be had; Enter on its row asks again
	at       map[string]int // where each version is, for the versions known
}

// index is where v is among the versions known, or -1.
func (l *versionList) index(v string) int {
	if l.at == nil {
		all := l.versions()
		l.at = make(map[string]int, len(all))
		for i, s := range all {
			if _, ok := l.at[s]; !ok {
				l.at[s] = i
			}
		}
	}
	if i, ok := l.at[v]; ok {
		return i
	}
	return -1
}

// versions are those that are known: the newest, or all of them.
func (l *versionList) versions() []string {
	if l.all != nil {
		return l.all
	}
	return l.o.Versions
}

// more says that there are older ones than are known, which can be asked for.
func (l *versionList) more() bool {
	return l.all == nil && l.o.MoreVersions && l.fetchErr == nil
}

// failed says that the list could not be had at all.
func (l *versionList) failed() bool { return l.err != nil || l.o.VersionsError != nil }

type (
	optionsMsg struct {
		key listKey
		o   api.SetupOptions
		err error
	}
	planMsg struct {
		key planKey
		p   api.SetupPlan
		err error
	}
	configMsg struct {
		s   api.Settings
		err error
	}
	versionsMsg struct {
		key listKey
		v   api.SetupVersions
		err error
	}
	setupModsMsg struct {
		key modsKey
		s   api.SetupMods
		err error
	}
)

// The steps of a new server, and of one that is kept.
type stepKind int

const (
	stepType stepKind = iota
	stepVersion
	stepMemory
	stepAccess
	stepBackups
	stepSummary
	stepMods
)

// What the focus can be on. The buttons are a zone of their own, under the rest.
type fieldKind int

const (
	fieldNone fieldKind = iota
	fieldList
	fieldTests
	fieldSlider
	fieldAdmin
	fieldHardcore
	fieldEvery
	fieldKeep
	fieldEULA
	fieldBack
	fieldInstall
	fieldMod
	fieldSearch
)

// What a click on the buttons of a step is on: on the rest, it is the place of what is
// clicked among the fields of the step.
const (
	clickBack = 1<<10 + iota
	clickInstall
)

func newOnboarding(service installer) *onboardingScreen {
	o := &onboardingScreen{service: service, lists: map[listKey]*versionList{}, loader: "fabric", admin: textField{Model: textinput.New()}, backups: backupsFrom(config.Default())}
	in := &o.admin
	in.Prompt = ""
	in.SetVirtualCursor(false)
	in.KeyMap.Paste = key.NewBinding() // the terminal pastes
	in.CharLimit = 16
	in.SetStyles(textinput.Styles{Cursor: textinput.CursorStyle{Shape: tea.CursorBlock, Blink: true}})
	in.Focus()
	return o
}

// openOnboarding shows the onboarding instead of the tabs.
func (m *model) openOnboarding() tea.Cmd {
	m.screen, m.tabbing = onboarding, false
	if m.ob == nil {
		m.ob = newOnboarding(m.installer)
	}
	return tea.Batch(m.ob.ask(m, listKey{}), m.ob.readConfig(m))
}

// readConfig asks for the settings, which begin the steps of memory and backups with
// what config.toml has: without it, with the defaults.
func (o *onboardingScreen) readConfig(m *model) tea.Cmd {
	ctx, b, limit := m.ctx, o.service, m.t.setting
	return func() tea.Msg {
		var got api.Settings
		err := within(ctx, limit, func(ctx context.Context) (err error) { got, err = b.Settings(ctx); return err })
		return configMsg{got, err}
	}
}

func (o *onboardingScreen) gotConfig(msg configMsg) {
	if msg.err != nil {
		return
	}
	for _, it := range msg.s.Items {
		switch it.Key {
		case "server.memory":
			if o.memNow = it.Value; !o.moved {
				o.memory = max(1, gigabytes(it.Value))
			}
		case "backups.every":
			if every, err := time.ParseDuration(it.Value); err == nil {
				o.backups.setEvery(every)
			}
		case "backups.keep":
			if keep, err := strconv.Atoi(it.Value); err == nil {
				o.backups.setKeep(keep)
			}
		}
	}
}

// recovering reports whether the server that is there is kept.
func (m *model) recovering() bool { return m.st.Setup == api.SetupRecover }

// ask asks for the options of a loader, unless that is being done or has been done.
// The empty key is for the first question, whose answer says which loader it is of.
func (o *onboardingScreen) ask(m *model, k listKey) tea.Cmd {
	if l := o.lists[k]; l != nil && (l.asking || l.err == nil && l.o.VersionsError == nil) {
		return nil
	}
	o.lists[k] = &versionList{asking: true}
	ctx, b, limit := m.ctx, o.service, m.t.call
	return func() tea.Msg {
		call, cancel := context.WithTimeout(ctx, loaderCalls*limit) // the loader is asked, through the network
		defer cancel()
		opts, err := b.SetupOptions(call, k.loader, k.unstable)
		return optionsMsg{k, opts, err}
	}
}

func (o *onboardingScreen) gotOptions(m *model, msg optionsMsg) tea.Cmd {
	l := &versionList{o: msg.o, err: msg.err}
	o.lists[msg.key] = l
	if msg.err != nil || msg.key.loader != "" {
		return o.resolve(m)
	}
	o.base = &msg.o
	o.lists[listKey{msg.o.Loader, false}] = l
	if !slices.Contains(msg.o.Loaders, o.loader) && len(msg.o.Loaders) > 0 {
		o.loader = msg.o.Loaders[0]
	}
	if o.memNow == "" {
		o.memory = max(1, gigabytes(msg.o.MemoryDefault))
	}
	return o.resolve(m)
}

// fetch asks for all the versions of the list of k, if there are more than are known and
// they are not being asked for. With the test versions it asks for the others too, which
// say which ones are not tests.
func (o *onboardingScreen) fetch(m *model, k listKey) tea.Cmd {
	l := o.lists[k]
	if l == nil || l.asking || !l.more() || l.fetching {
		return nil
	}
	l.fetching = true
	ctx, b, limit := m.ctx, o.service, m.t.call
	cmd := func() tea.Msg {
		call, cancel := context.WithTimeout(ctx, loaderCalls*limit)
		defer cancel()
		v, err := b.SetupVersions(call, k.loader, k.unstable)
		return versionsMsg{k, v, err}
	}
	if k.unstable {
		return tea.Batch(cmd, o.fetch(m, listKey{k.loader, false}))
	}
	return cmd
}

func (o *onboardingScreen) gotVersions(m *model, msg versionsMsg) tea.Cmd {
	l := o.lists[msg.key]
	if l == nil || !l.fetching {
		return nil
	}
	l.fetching = false
	switch {
	case msg.err != nil:
		l.fetchErr = msg.err
	case len(msg.v.Versions) < len(l.o.Versions): // never fewer than were shown
		l.fetchErr = api.Fail(0, "tui.setup.versions_lost")
	default:
		l.all, l.at = msg.v.Versions, nil
	}
	if o.toEnd && o.list() == l {
		o.toEnd = false
		o.cursor = o.count() - 1
		o.at = field{kind: fieldList, option: o.cursor}
	}
	return o.resolve(m)
}

// resolve chooses again the version that was chosen before the list changed, where it is
// in the list now. Until the list says, it stays chosen, and if only the newest are known
// the rest is asked for. If it is not there at all, the newest that is not a test is
// chosen instead, and the step says so: a choice never changes without a word.
func (o *onboardingScreen) resolve(m *model) tea.Cmd {
	l := o.list()
	if o.keep == "" || l == nil || l.asking || l.failed() {
		return nil
	}
	if i := l.index(o.keep); i >= 0 {
		o.choice, o.cursor, o.keep = i, i, ""
		return nil
	}
	if l.more() || l.fetching {
		return o.fetch(m, listKey{o.loader, o.tests})
	}
	if l.fetchErr != nil || len(l.versions()) == 0 {
		return nil // it stays chosen, and the list has a row to ask again
	}
	i := max(0, slices.IndexFunc(l.versions(), o.stable))
	key := "tui.setup.version_gone"
	if !o.tests {
		key = "tui.setup.test_gave_way"
	}
	o.gaveWay = m.p.T(key, plain(o.keep), plain(l.versions()[i]))
	o.choice, o.cursor, o.keep = i, i, ""
	return nil
}

// near asks for the older versions when the focus gets near the end of those known.
func (o *onboardingScreen) near(m *model) tea.Cmd {
	l := o.list()
	if l == nil || o.current(m) != stepVersion || o.cursor < len(l.versions())-2*max(3, o.listRows) {
		return nil
	}
	return o.fetch(m, listKey{o.loader, o.tests})
}

// list is the answer for the loader and the versions that are chosen now, or nil.
func (o *onboardingScreen) list() *versionList {
	if l := o.lists[listKey{o.loader, o.tests}]; l != nil && !l.asking {
		return l
	}
	return nil
}

// gigabytes is how many whole ones a size like 6G or 1536M has, or 0 if it is not one.
func gigabytes(size string) int {
	n, _ := config.MemoryBytes(size)
	return int(n >> 30)
}

// most is the top of the memory bar, in GB.
func (o *onboardingScreen) most() int {
	if o.base == nil {
		return o.memory
	}
	return max(int(o.base.MemoryTotal>>30), o.memory, gigabytes(o.base.MemoryDefault), 1)
}

// memorySetting is what is asked for: nothing, if it was not moved, so that the service
// keeps what config.toml has or gives its default.
func (o *onboardingScreen) memorySetting() string {
	if !o.moved {
		return ""
	}
	return strconv.Itoa(o.memory) + "G"
}

// steps are those of what is being created.
func (o *onboardingScreen) steps(m *model) []stepKind {
	if m.recovering() {
		return []stepKind{stepMemory, stepSummary}
	}
	all := []stepKind{stepType, stepVersion}
	if o.hasMods() {
		all = append(all, stepMods)
	}
	return append(all, stepMemory, stepAccess, stepBackups, stepSummary)
}

// hasMods reports whether the loader takes mods or plugins.
func (o *onboardingScreen) hasMods() bool { return o.loader == "fabric" || o.loader == "paper" }

func (o *onboardingScreen) current(m *model) stepKind {
	all := o.steps(m)
	o.step = min(o.step, len(all)-1)
	return all[o.step]
}

// field is something that the focus can be on: each option of a list is one.
type field struct {
	kind   fieldKind
	option int  // of a list
	texts  bool // it takes what is written
}

func (f field) is(g field) bool { return f.kind == g.kind && f.option == g.option }

// onButtons reports whether it is one of the buttons of the step.
func (f field) onButtons() bool { return f.kind == fieldBack || f.kind == fieldInstall }

// fields are those of the step, from the top, without its buttons: ↑↓ go through them
// and never further.
func (o *onboardingScreen) fields(m *model) []field {
	var all []field
	switch o.current(m) {
	case stepType:
		for i := range o.loaders() {
			all = append(all, field{kind: fieldList, option: i})
		}
	case stepVersion:
		// The list of the versions is one field, however long it is: its option is
		// where the focus is in it, and ↑↓ go through it before they leave it.
		if n := o.count(); n > 0 {
			o.cursor = max(0, min(o.cursor, n-1))
			all = append(all, field{kind: fieldList, option: o.cursor})
		}
		all = append(all, field{kind: fieldTests})
	case stepMods:
		for i := range o.mods {
			all = append(all, field{kind: fieldMod, option: i})
		}
		all = append(all, field{kind: fieldSearch})
	case stepMemory:
		all = append(all, field{kind: fieldSlider})
	case stepAccess:
		all = append(all, field{kind: fieldList}, field{kind: fieldList, option: 1}, field{kind: fieldAdmin, texts: true}, field{kind: fieldHardcore})
	case stepBackups:
		all = append(all, field{kind: fieldEvery})
		if o.backups.every > 0 {
			all = append(all, field{kind: fieldKeep})
		}
	default:
		if !m.recovering() {
			all = append(all, field{kind: fieldEULA})
		}
	}
	return all
}

// hasBack reports whether the step has a Back button.
func (o *onboardingScreen) hasBack() bool { return o.step > 0 }

// focused is what has the focus. If that is not there any more, as an option of a list
// that has changed, it is another of the same kind; if there is no field, also while
// the list of a loader is not read yet, it is Install.
func (o *onboardingScreen) focused(m *model) field {
	all := o.fields(m)
	switch {
	case o.at.onButtons():
		return o.at
	case len(all) == 0:
		o.at = field{kind: fieldInstall}
		return o.at
	}
	i := o.slot(m, o.at)
	if i < 0 {
		i = slices.IndexFunc(all, func(f field) bool { return f.kind == o.at.kind })
	}
	if i < 0 {
		return all[0] // the same: until a key moves it
	}
	o.at = all[i]
	return o.at
}

// slot is where a field is among those of the step, or -1.
func (o *onboardingScreen) slot(m *model, f field) int {
	return slices.IndexFunc(o.fields(m), f.is)
}

// arrive puts the focus where a step begins: on what is chosen in it, if it is a list.
func (o *onboardingScreen) arrive(m *model) {
	o.top, o.problem, o.hint, o.free = 0, "", "", false
	o.at = field{kind: fieldList, option: o.chosen(m)}
	o.cursor, o.listTop, o.toEnd = max(0, o.choice), 0, false
	o.adminAt = o.admin.Value()
	// A list that is being read still gets the focus when it comes, not the box below it.
	if all := o.fields(m); len(all) > 0 && !slices.Contains([]stepKind{stepType, stepVersion, stepAccess}, o.current(m)) {
		o.at = all[0]
	}
	if o.current(m) == stepMods { // on Next: Enter keeps what is suggested and goes on
		o.before, o.at = field{kind: fieldMod}, field{kind: fieldInstall}
	}
	o.focused(m)
}

// chosen is the option of the list of the step that is chosen.
func (o *onboardingScreen) chosen(m *model) int {
	switch o.current(m) {
	case stepType:
		return max(0, slices.Index(o.loaders(), o.loader))
	case stepVersion:
		return max(0, o.choice)
	case stepAccess:
		if o.open {
			return 1
		}
	}
	return 0
}

// pick chooses an option of the list of the step. Only Space, Enter and a click do:
// moving the focus over it does not. On the row that asks again for the older versions,
// it asks, and reports that nothing was chosen.
func (o *onboardingScreen) pick(m *model, option int) (bool, tea.Cmd) {
	o.problem = ""
	switch o.current(m) {
	case stepType:
		if all := o.loaders(); option < len(all) {
			o.loader = all[option]
		}
	case stepVersion:
		if l := o.list(); l != nil && l.fetchErr != nil && option >= len(l.versions()) {
			l.fetchErr = nil
			return false, o.fetch(m, listKey{o.loader, o.tests})
		}
		o.choice, o.keep, o.gaveWay = option, "", ""
	case stepAccess:
		o.open = option == 1
	}
	return true, nil
}

// choice is an option of the version step.
type choice struct {
	version string // empty for asking again
	retry   bool
}

// count is how many rows the list of the versions has that take the focus: the known
// versions, and after them the one that asks again for the rest, if they could not be
// had; or only that, if the list could not be had at all.
func (o *onboardingScreen) count() int {
	l := o.list()
	switch {
	case l == nil:
		return 0
	case l.failed():
		return 1
	case l.fetchErr != nil:
		return len(l.versions()) + 1
	}
	return len(l.versions())
}

// entry is the option i of the list of the versions.
func (o *onboardingScreen) entry(i int) choice {
	l := o.list()
	if l == nil || l.failed() {
		return choice{retry: true}
	}
	if all := l.versions(); i >= 0 && i < len(all) {
		return choice{version: all[i]}
	}
	return choice{retry: true}
}

// version is the one that is chosen now: while the list changes, the one chosen before.
func (o *onboardingScreen) version() string {
	if o.keep != "" {
		return o.keep
	}
	n := o.count()
	if n == 0 {
		return ""
	}
	return o.entry(max(0, min(o.choice, n-1))).version
}

// stable reports whether v is in the list without the test versions, as far as it is
// known: one older than the oldest of it that is known is not said to be a test, until
// the rest of it is known too.
func (o *onboardingScreen) stable(v string) bool {
	l := o.lists[listKey{o.loader, false}]
	switch {
	case l == nil || l.failed() || l.index(v) >= 0:
		return true
	case !l.more() && !l.fetching:
		return false
	}
	known := l.versions()
	shown := o.list()
	if len(known) == 0 || shown == nil {
		return true
	}
	return shown.index(v) > shown.index(known[len(known)-1])
}

// loaders are those that the service has, in its order.
func (o *onboardingScreen) loaders() []string {
	if o.base == nil {
		return nil
	}
	return o.base.Loaders
}

// onboardingPressed is for a key while the onboarding is shown, without a pop-up.
func (m *model) onboardingPressed(k tea.KeyPressMsg) tea.Cmd {
	o := m.ob
	a := setupKeys.action(k.String())
	if m.unfree(a) {
		return nil
	}
	if m.focusHidden() {
		return m.onboardingAct(a)
	}
	if m.onboardingView() == viewForm {
		if f := o.focused(m); f.texts && (a == none || a == setupToggle || a == setupLess || a == setupMore || a == setupHome || a == setupEnd) {
			o.problem, o.hint = "", ""
			return o.edit(m, k)
		}
	}
	return m.onboardingAct(a)
}

// onboardingAct is what a key, or a click on the bar, does in the onboarding.
func (m *model) onboardingAct(a action) tea.Cmd {
	o := m.ob
	v := m.onboardingView()
	o.admin.all = false // it was not written
	page := max(1, o.rows-2)
	switch a {
	case toggleMouse:
		return m.do(a)
	case setupPageUp, setupPageDn, setupUp, setupDown:
		by := map[action]int{setupPageUp: -page, setupPageDn: page, setupUp: -1, setupDown: 1}[a]
		if !focusing(v) { // with nothing to focus, they move the text; else they move the focus
			o.top = max(0, o.top+by) // and at most the end, once drawn
			return nil
		}
		if o.free || m.atEdge(a) { // where the focus can go no further, the text goes on
			if !o.free {
				m.page()
				o.free, o.home = true, o.top
			}
			switch t := o.top + by; {
			case o.top > o.home && t <= o.home, o.top < o.home && t >= o.home:
				o.top = o.home
			default:
				o.top = max(0, t)
			}
			m.page() // at most the end
			if o.top == o.home {
				o.free = false // back where the focus is seen, as it was
			}
			return nil
		}
	}
	if m.unfree(a) {
		return nil
	}
	switch a {
	case setupUp, setupDown, setupPageUp, setupPageDn, setupHome, setupEnd, setupLess, setupMore, setupToggle, setupNext, setupZone, setupUnzone:
		if m.focusHidden() {
			return nil // what it would act on, or go to, is not on the screen
		}
	}
	if a == setupToggle && (v != viewForm || o.focused(m).onButtons()) {
		m.releaseSpace()
		a = setupNext
	}
	switch v {
	case viewForm:
		return m.onboardingDo(a)
	case viewProgress:
		if a == setupNext && o.run.ended {
			return m.finished()
		}
	case viewLoading:
		if a == setupNext {
			return o.ask(m, listKey{})
		}
	default:
		if a == setupNext {
			return m.onboardingButton(v)
		}
	}
	return nil
}

// atEdge tells whether the focus can go no further the way a goes: from the first that
// takes it up, from the last down, and from a button either way, as ↑↓ never leave it.
func (m *model) atEdge(a action) bool {
	o := m.ob
	if m.onboardingView() != viewForm {
		return true // only a button has it
	}
	f := o.focused(m)
	if f.onButtons() || len(o.fields(m)) == 0 {
		return true
	}
	if f.kind == fieldList && o.current(m) == stepVersion && (a == setupDown || a == setupPageDn) {
		if l := o.list(); l != nil && (l.more() || l.fetching) {
			return false // the older versions are coming, and the focus goes on into them
		}
	}
	return o.target(m, f, a).is(f)
}

// unfree brings the text back to the focus, before any key but those that scroll it: if
// the focus was not seen, that is all the key does, and it says so.
func (m *model) unfree(a action) bool {
	o := m.ob
	switch {
	case o == nil || !o.free:
		return false
	case a == setupUp, a == setupDown, a == setupPageUp, a == setupPageDn, a == toggleMouse:
		return false
	}
	hidden := m.focusHidden()
	o.free, o.top = false, o.home
	return hidden
}

// focusHidden tells whether what has the focus does not fit on the screen as it is now.
func (m *model) focusHidden() bool {
	if m.width < minWidth || m.height < minHeight {
		return true // the onboarding is not drawn at all
	}
	m.page()
	return m.ob.hidden
}

// edit gives a key, or a paste, to the field that is being written.
func (o *onboardingScreen) edit(m *model, msg tea.Msg) tea.Cmd {
	if o.focused(m).kind == fieldAdmin {
		return o.admin.take(msg)
	}
	return nil
}

func (m *model) onboardingPaste(text string) tea.Cmd {
	o := m.ob
	if m.onboardingView() != viewForm || !o.focused(m).texts || m.focusHidden() {
		return nil
	}
	text = strings.Join(strings.Fields(text), " ")
	return o.edit(m, tea.PasteMsg{Content: text})
}

// onboardingDo is the same for a key and for a click. The arrows go through the step and
// never reach its buttons, which only Tab does; on these, ←→ choose. None goes round.
func (m *model) onboardingDo(a action) tea.Cmd {
	o := m.ob
	f := o.focused(m)
	switch a {
	case setupUp, setupDown, setupPageUp, setupPageDn, setupHome, setupEnd:
		o.at = o.target(m, f, a)
		if o.at.kind == fieldList && o.current(m) == stepVersion {
			o.cursor = o.at.option
			if a == setupEnd && o.list().more() {
				o.toEnd = true // once the oldest are known
				return o.fetch(m, listKey{o.loader, o.tests})
			}
			return o.near(m)
		}
	case setupLess, setupMore:
		switch f.kind {
		case fieldSlider:
			o.memory = max(1, min(o.most(), o.memory+map[action]int{setupLess: -1, setupMore: 1}[a]))
			o.moved = true
		case fieldEvery, fieldKeep:
			o.backups.move(f.kind, map[action]int{setupLess: -1, setupMore: 1}[a])
		case fieldTests, fieldHardcore, fieldEULA, fieldMod:
			return o.toggle(m, f)
		case fieldBack, fieldInstall: // the one that goes on is the first
			if o.hasBack() {
				o.at.kind = map[action]fieldKind{setupLess: fieldInstall, setupMore: fieldBack}[a]
			}
		}
	case setupToggle:
		if f.kind == fieldList {
			_, cmd := o.pick(m, f.option)
			return cmd
		}
		return o.toggle(m, f)
	// Tab enters the buttons on the one that goes on, the first, and goes along them;
	// Shift+Tab goes back the same way. As in the settings, and neither goes round.
	case setupZone:
		switch {
		case f.kind == fieldInstall && o.hasBack():
			o.at.kind = fieldBack
		case f.onButtons():
		default:
			o.before, o.at = f, field{kind: fieldInstall}
		}
	case setupUnzone:
		switch {
		case f.kind == fieldBack:
			o.at.kind = fieldInstall
		case f.kind == fieldInstall && len(o.fields(m)) > 0:
			o.leaveButtons()
		} // in the step nothing comes before it: Shift+Tab does nothing there
	case setupBack: // the step before, from the buttons too: Back is what goes there
		if f.texts && o.admin.Value() != o.adminAt {
			o.admin.SetValue(o.adminAt) // first what was written, as in any field
			o.admin.CursorEnd()
			o.problem = ""
			return nil
		}
		return o.back(m)
	case setupNext:
		return o.next(m)
	}
	return nil
}

// target is where a key that moves takes the focus from f: through the fields, and in the
// list of the versions through it first. It never leaves for the buttons, and it is f
// where it can go no further that way.
func (o *onboardingScreen) target(m *model, f field, a action) field {
	all := o.fields(m)
	if f.onButtons() || len(all) == 0 {
		return f
	}
	page := max(1, (o.rows-2)/2) // a page of fields, as in the settings
	if o.current(m) == stepVersion && o.count() > 0 {
		n, l := o.count(), o.list()
		inList := field{kind: fieldList}
		switch {
		case a == setupHome:
			return inList
		case a == setupEnd:
			inList.option = n - 1
			return inList
		case f.kind == fieldList:
			i := f.option + map[action]int{setupUp: -1, setupDown: 1, setupPageUp: -o.listPage(), setupPageDn: o.listPage()}[a]
			if i >= n && (a == setupDown || f.option == n-1) && !l.more() && !l.fetching {
				return field{kind: fieldTests} // after the last, the box below
			}
			inList.option = max(0, min(n-1, i))
			return inList
		}
	}
	i := max(0, o.slot(m, f))
	switch a {
	case setupHome:
		i = 0
	case setupEnd:
		i = len(all) - 1
	default:
		i += map[action]int{setupUp: -1, setupDown: 1, setupPageUp: -page, setupPageDn: page}[a]
	}
	return all[max(0, min(len(all)-1, i))]
}

// listPage is how many versions PgUp and PgDn go over: those that are seen at once.
func (o *onboardingScreen) listPage() int { return max(1, o.listRows-1) }

// leaveButtons goes back to what had the focus in the step.
func (o *onboardingScreen) leaveButtons() {
	o.at = o.before
	if o.at.onButtons() {
		o.at = field{}
	}
}

func (o *onboardingScreen) toggle(m *model, f field) tea.Cmd {
	switch f.kind {
	case fieldTests: // the same list, with or without the test versions, and the same version chosen
		o.keep, o.gaveWay = o.version(), ""
		o.tests, o.choice, o.cursor, o.listTop, o.problem, o.toEnd = !o.tests, -1, 0, 0, "", false
		return tea.Batch(o.ask(m, listKey{o.loader, o.tests}), o.resolve(m))
	case fieldHardcore:
		o.hardcore = !o.hardcore
	case fieldEULA:
		o.eula, o.hint = !o.eula, ""
	case fieldMod:
		if f.option < len(o.mods) {
			o.mods[f.option].Ticked = !o.mods[f.option].Ticked
		}
	case fieldSearch:
		return o.search(m)
	}
	return nil
}

// back is Esc: the step before, with what was chosen in it. In the first one it does
// nothing, and it never leaves.
func (o *onboardingScreen) back(m *model) tea.Cmd {
	if o.step == 0 {
		return nil
	}
	o.step--
	o.arrive(m)
	return o.askMods(m)
}

// onward goes to the step after the version, and asks for its mods if it is theirs.
func (o *onboardingScreen) onward(m *model) tea.Cmd {
	o.step++
	o.arrive(m)
	return o.askMods(m)
}

// askMods asks for the mods that the step suggests, unless it has them, or is asking, for
// the loader and game chosen. Those added from the search stay, if the game is the same.
func (o *onboardingScreen) askMods(m *model) tea.Cmd {
	k := modsKey{o.loader, o.version()}
	if o.current(m) != stepMods || o.modsFor == k && (o.modsAsking || o.modsErr == nil) {
		return nil
	}
	if o.modsFor != k {
		o.mods, o.missing = nil, nil
	}
	o.modsFor, o.modsAsking, o.modsErr = k, true, nil
	b := o.service
	return m.inServiceFor(modsCall, func(ctx context.Context) tea.Msg {
		s, err := b.SetupMods(ctx, k.loader, k.game, false)
		return setupModsMsg{k, s, err}
	})
}

// gotMods puts the suggested mods first, and then those added from the search.
func (o *onboardingScreen) gotMods(msg setupModsMsg) {
	if msg.key != o.modsFor || !o.modsAsking {
		return
	}
	o.modsAsking, o.modsErr = false, msg.err
	if msg.err != nil {
		return
	}
	offered := msg.s.Offered[:min(len(msg.s.Offered), api.MaxSetupMods)]
	o.missing = msg.s.Missing[:min(len(msg.s.Missing), api.MaxSetupMods)]
	added := slices.DeleteFunc(o.mods, func(s api.SetupMod) bool {
		return slices.ContainsFunc(offered, func(f api.SetupMod) bool { return f.Project == s.Project })
	})
	o.mods = slices.Concat(offered, added)
}

// search opens the search of Modrinth for the loader and game chosen.
func (o *onboardingScreen) search(m *model) tea.Cmd {
	d := newModSearch(o.service, api.ModQuery{Loader: o.loader, Game: o.version()}, addSetupMod)
	d.marked = func(m *model, project string) bool {
		i := m.ob.modAt(project)
		return i >= 0 && m.ob.mods[i].Ticked
	}
	return m.openSearch(d, "")
}

// addSetupMod puts a version that a card chose in the list of the step, ticked, with the focus.
func addSetupMod(m *model, c api.ModCard, v api.ModVersion) tea.Cmd {
	o := m.ob
	if o == nil {
		return nil
	}
	i := o.modAt(c.Project)
	switch {
	case i >= 0:
		o.mods[i].Version, o.mods[i].Ticked = v, true
	case len(o.mods) >= api.MaxSetupMods:
		o.problem = m.p.T("tui.setup.mods_full", strconv.Itoa(api.MaxSetupMods))
		return nil
	default:
		o.mods = append(o.mods, api.SetupMod{ModHit: c.ModHit, Version: v, Ticked: true})
		i = len(o.mods) - 1
	}
	o.at, o.problem = field{kind: fieldMod, option: i}, ""
	return nil
}

// modAt is where the mod of project is in the list of the step, or -1.
func (o *onboardingScreen) modAt(project string) int {
	return slices.IndexFunc(o.mods, func(s api.SetupMod) bool { return s.Project == project })
}

// ticked are the mods that are installed: those ticked, if they are of the loader and game chosen.
func (o *onboardingScreen) ticked() (all []api.SetupMod) {
	if !o.hasMods() || o.modsFor != (modsKey{o.loader, o.version()}) {
		return nil
	}
	for _, s := range o.mods {
		if s.Ticked {
			all = append(all, s)
		}
	}
	return all
}

// picks are what the setup is asked to install.
func (o *onboardingScreen) picks() (all []api.ModPick) {
	for _, s := range o.ticked() {
		all = append(all, api.ModPick{Project: s.Project, Version: s.Version.ID})
	}
	return all
}

// next is Enter: it chooses the option with the focus and goes on to the next step, if
// it is ready, or presses the button with the focus.
func (o *onboardingScreen) next(m *model) tea.Cmd {
	o.ended = ""
	f := o.focused(m)
	switch f.kind {
	case fieldList:
		if chose, cmd := o.pick(m, f.option); !chose {
			return cmd // it asks again for the older versions
		}
	case fieldTests, fieldHardcore, fieldEULA, fieldMod, fieldSearch: // Enter marks a box, as everywhere, and opens the search
		return o.toggle(m, f)
	case fieldBack:
		return o.back(m)
	}
	switch o.current(m) {
	case stepType:
		o.step, o.choice, o.keep, o.gaveWay = o.step+1, 0, "", ""
		o.arrive(m)
		return o.ask(m, listKey{o.loader, o.tests})
	case stepVersion:
		return o.chooseVersion(m)
	case stepMods:
		if !o.modsAsking { // what is suggested is known before going on
			o.step++
			o.arrive(m)
		}
	case stepMemory, stepBackups:
		o.step++
		o.arrive(m)
	case stepAccess:
		name := strings.TrimSpace(o.admin.Value())
		if name != "" && !instance.ValidPlayerName(name) {
			o.at, o.problem = field{kind: fieldAdmin, texts: true}, m.p.T("tui.setup.admin_bad")
			return nil
		}
		o.step++
		o.arrive(m)
	case stepSummary:
		if f.kind == fieldInstall {
			return m.install()
		}
	}
	return nil
}

// chooseVersion asks what a version needs, and goes on when it is known.
func (o *onboardingScreen) chooseVersion(m *model) tea.Cmd {
	if o.count() == 0 {
		return nil
	}
	v := o.version()
	if o.keep == "" && o.entry(o.choice).retry {
		o.problem = ""
		return o.ask(m, listKey{o.loader, o.tests})
	}
	k := planKey{o.loader, v, o.tests}
	if o.planning != nil && *o.planning == k {
		return nil
	}
	o.planning, o.problem = &k, ""
	ctx, b, limit := m.ctx, o.service, m.t.call
	return func() tea.Msg {
		call, cancel := context.WithTimeout(ctx, loaderCalls*limit)
		defer cancel()
		p, err := b.SetupPlan(call, k.loader, k.version, k.unstable)
		return planMsg{k, p, err}
	}
}

func (o *onboardingScreen) gotPlan(m *model, msg planMsg) tea.Cmd {
	if o.planning == nil || *o.planning != msg.key {
		return nil
	}
	o.planning = nil
	if m.onboardingView() != viewForm || o.current(m) != stepVersion || o.version() != msg.key.version {
		return nil // something else has been chosen meanwhile
	}
	if msg.err != nil {
		o.problem = sentence(m.explain(msg.err))
		if key := api.First(msg.err).Key; !o.tests && (key == "loader.unstable" || key == "paper.only_beta") {
			o.problem = m.p.T("tui.setup.is_test", plain(msg.key.version), m.p.T("tui.setup.tests"))
		}
		return nil
	}
	o.plan, o.planFor = &msg.p, msg.key
	if msg.p.Unstable && (o.testOK == nil || *o.testOK != msg.key) {
		return m.open(&testWarning{key: msg.key})
	}
	return o.onward(m)
}

// planned is the plan of what is chosen now, or nil if there is none.
func (o *onboardingScreen) planned() *api.SetupPlan {
	if o.plan == nil || o.planFor != (planKey{o.loader, o.version(), o.tests}) {
		return nil
	}
	return o.plan
}

// ready reports whether Install can be pressed.
func (o *onboardingScreen) ready(m *model) bool {
	if m.recovering() {
		return true
	}
	p := o.planned()
	return o.eula && p != nil && p.JavaFound
}

// request is what is asked of the service. The version always goes in it: the one that
// was looked at, and not the newest one at the moment of the setup.
func (o *onboardingScreen) request(m *model) api.SetupRequest {
	if m.recovering() {
		return api.SetupRequest{Recover: true, Memory: o.memorySetting()}
	}
	p := o.planned()
	return api.SetupRequest{
		Loader: o.loader, Version: p.Version, Memory: o.memorySetting(), AcceptEULA: o.eula,
		Admin: strings.TrimSpace(o.admin.Value()), Open: o.open, Unstable: p.Unstable, Hardcore: o.hardcore,
		BackupsEvery: o.backups.everySetting(), BackupsKeep: o.backups.keepSetting(), Mods: o.picks(),
	}
}

// install begins, if Install can be pressed and is seen.
func (m *model) install() tea.Cmd {
	o := m.ob
	if !o.ready(m) {
		if !o.eula && !m.recovering() {
			o.hint = m.p.T("tui.setup.mark_eula", setupKeys.shown(setupToggle))
		}
		return nil
	}
	if !slices.ContainsFunc(m.page().zones, func(z zone) bool { return z.do == setupClick && z.button == clickInstall }) {
		return nil
	}
	m.release()
	run := &setupRun{recover: m.recovering(), req: o.request(m), news: make(chan setupMsg, 64)}
	o.run = run
	ctx, b := m.ctx, o.service
	go func() {
		tell := func(msg setupMsg) {
			select {
			case run.news <- msg:
			case <-ctx.Done():
			}
		}
		err := b.Setup(ctx, run.req, func(p api.Progress) { tell(setupMsg{run: run, p: &p}) })
		tell(setupMsg{run: run, end: true, err: err})
	}()
	return tea.Batch(run.read(m.ctx), m.poll())
}

// setupRun is an installation asked from here. It goes on in the service if this
// interface is closed.
type setupRun struct {
	recover bool
	req     api.SetupRequest
	news    chan setupMsg
	lines   []setupLine
	ended   bool
	stopped bool // somebody forced a stop, so Minecraft is not started
	err     error
}

type setupLine struct {
	text    string
	warning bool
}

type setupMsg struct {
	run *setupRun
	p   *api.Progress
	end bool
	err error
}

func (r *setupRun) read(ctx context.Context) tea.Cmd {
	return func() tea.Msg {
		select {
		case msg := <-r.news:
			return msg
		case <-ctx.Done():
			return nil
		}
	}
}

func (m *model) gotSetup(msg setupMsg) tea.Cmd {
	r := msg.run
	if m.ob == nil || m.ob.run != r {
		return nil
	}
	switch {
	case msg.p != nil && msg.p.Warning.Key != "":
		r.lines = append(r.lines, setupLine{plain(m.p.M(msg.p.Warning)), true})
		r.stopped = r.stopped || msg.p.Warning.Key == "daemon.stays_forced"
	case msg.p != nil && msg.p.Step.Key != "":
		r.lines = append(r.lines, setupLine{text: plain(m.p.M(msg.p.Step))})
	case msg.end:
		r.ended, r.err = true, msg.err
		if errors.Is(msg.err, api.ErrInterrupted) || errors.Is(msg.err, context.Canceled) {
			// Nobody knows how it goes: the status says it.
			m.ob.run, m.ob.watched = nil, true
		}
		return m.poll()
	}
	return r.read(m.ctx)
}

// finished is Enter once the installation has ended: the summary if there is a server,
// and the onboarding again if there is not.
func (m *model) finished() tea.Cmd {
	o := m.ob
	if o.run.err == nil || m.online() && m.st.Setup == "" && m.st.Operation == nil {
		return m.toSummary()
	}
	o.run, o.step = nil, len(o.steps(m))-1
	o.arrive(m)
	o.before, o.at = o.at, field{kind: fieldInstall}
	return nil
}

func (m *model) toSummary() tea.Cmd {
	m.ob, m.wantSetup = nil, false
	m.release()
	return m.enter(summary)
}

// onboardingButton is Enter, or a click, on the only button of a screen that only says
// something.
func (m *model) onboardingButton(v onboardingView) tea.Cmd {
	switch v {
	case viewProgress:
		if m.ob.run.ended {
			return m.finished()
		}
	case viewConfigured, viewReady:
		return m.toSummary()
	case viewInterrupted:
		m.ob.again = true
		m.release()
	}
	return nil
}

// click is on an option, a box, a field or a button: it puts the focus there, and
// chooses the option, marks the box or presses the button.
func (m *model) onboardingClick(t int) tea.Cmd {
	o := m.ob
	if o == nil {
		return nil
	}
	o.free = false // what is clicked was seen; the text follows the focus again
	o.admin.all = false
	if v := m.onboardingView(); v != viewForm {
		return m.onboardingButton(v)
	}
	switch t {
	case clickBack:
		if o.hasBack() {
			o.at = field{kind: fieldBack}
			return o.back(m)
		}
		return nil
	case clickInstall:
		o.at = field{kind: fieldInstall}
		return o.next(m)
	}
	if t >= clickVersion { // a version, which gets the focus and is chosen
		if i := t - clickVersion; i < o.count() {
			o.at, o.cursor = field{kind: fieldList, option: i}, i
			return o.next(m)
		}
		return nil
	}
	fields := o.fields(m)
	if t < 0 || t >= len(fields) {
		return nil
	}
	// What focus and Enter would do: an option is chosen and it goes on, a box is
	// marked. A field to write in, or the slider, only gets the focus.
	f := fields[t]
	o.at = f
	switch f.kind {
	case fieldList, fieldTests, fieldHardcore, fieldEULA, fieldMod, fieldSearch:
		return o.next(m)
	}
	return nil
}

// testWarning asks before a test version is used.
type testWarning struct{ key planKey }

func (t *testWarning) next(m *model) dialog {
	o := m.ob
	if o == nil || m.screen != onboarding || o.run != nil || o.planned() == nil || o.planFor != t.key {
		return nil
	}
	return t
}

func (t *testWarning) sheet(m *model) sheet {
	return sheet{
		id: "test " + t.key.version, title: m.p.T("tui.setup.test_title"),
		text: []para{{text: m.p.T("tui.setup.test_warning")}, {}},
		buttons: []button{
			{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
			{label: m.p.T("tui.setup.test_yes"), loses: true, press: func(m *model) tea.Cmd {
				m.close()
				o := m.ob
				k := t.key
				o.testOK = &k
				return o.onward(m)
			}},
		},
	}
}

// What the onboarding shows. Something that is being installed goes first, and only
// then what the folder of the server has: halfway, a setup can look like anything.
type onboardingView int

const (
	viewLoading onboardingView = iota
	viewForm
	viewProgress    // the one asked from here
	viewWatching    // the one of somebody else, or of before
	viewReady       // that one has ended with a server
	viewConfigured  // there was a server already
	viewForeign     // the folder has files of others
	viewInterrupted // and of an installation that was cut short
	viewOffline
)

func (m *model) onboardingView() onboardingView {
	o := m.ob
	switch {
	case o.run != nil:
		return viewProgress
	case !m.online():
		return viewOffline
	case m.st.Operation != nil && m.st.Operation.Name == "setup":
		o.watched = true
		return viewWatching
	case o.watched && m.st.Setup == "":
		return viewReady
	case o.watched:
		o.watched, o.ended = false, m.p.T("tui.setup.not_finished")
	}
	switch m.st.Setup {
	case "":
		return viewConfigured
	case api.SetupForeign:
		return viewForeign
	case api.SetupInterrupted:
		if !o.again {
			return viewInterrupted
		}
	}
	if o.base == nil {
		return viewLoading
	}
	return viewForm
}
