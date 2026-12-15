package tui

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
)

// onboardingScreen creates a server, one step at a time. Until the last one is confirmed the
// service is only asked questions: nothing is downloaded or created before that.
type onboardingScreen struct {
	lists map[listKey]*versionList // what the service has said, for each loader
	base  *api.SetupOptions        // the first answer, for what does not depend on the loader

	step        int
	at          field // what has the focus
	before      field // what had it in the step before going to its buttons
	top         int   // the first row seen, when not all of them fit
	loader      string
	choice      int  // of the versions shown; the last one is Other
	beforeOther int  // the one before Other, for when what is written in it is emptied
	tests       bool // the test versions are shown too
	other       textinput.Model
	memory      int  // GB
	moved       bool // the person has changed it
	open        bool
	admin       textinput.Model
	hardcore    bool
	eula        bool
	problem     string // what is wrong with what the focus is on
	hint        string // what to do to go on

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

type planKey struct {
	loader, version string
	unstable        bool
}

// versionList is an answer to the options of a loader.
type versionList struct {
	asking bool
	o      api.SetupOptions
	err    error // of the question itself, not of the list
}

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
)

var playerName = regexp.MustCompile(`^[A-Za-z0-9_]{3,16}$`)

// The steps of a new server, and of one that is kept.
type stepKind int

const (
	stepType stepKind = iota
	stepVersion
	stepMemory
	stepAccess
	stepSummary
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
	fieldEULA
	fieldBack
	fieldInstall
)

// What a click on the buttons of a step is on: on the rest, it is the place of what is
// clicked among the fields of the step.
const (
	clickBack = 1<<10 + iota
	clickInstall
)

func newOnboarding() *onboardingScreen {
	o := &onboardingScreen{lists: map[listKey]*versionList{}, loader: "fabric", other: textinput.New(), admin: textinput.New()}
	for _, in := range []*textinput.Model{&o.other, &o.admin} {
		in.Prompt = ""
		in.SetVirtualCursor(false)
		in.KeyMap.Paste = key.NewBinding() // the terminal pastes
		in.CharLimit = 64
		in.SetStyles(textinput.Styles{Cursor: textinput.CursorStyle{Shape: tea.CursorBlock, Blink: true}})
		in.Focus()
	}
	o.admin.CharLimit = 16
	return o
}

// openOnboarding shows the onboarding instead of the tabs.
func (m *model) openOnboarding() tea.Cmd {
	m.screen, m.tabbing = onboarding, false
	if m.ob == nil {
		m.ob = newOnboarding()
	}
	return m.ob.ask(m, listKey{})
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
	ctx, b, limit := m.ctx, m.b, m.t.call
	return func() tea.Msg {
		call, cancel := context.WithTimeout(ctx, 10*limit) // the loader is asked, through the network
		defer cancel()
		opts, err := b.SetupOptions(call, k.loader, k.unstable)
		return optionsMsg{k, opts, err}
	}
}

func (o *onboardingScreen) gotOptions(m *model, msg optionsMsg) tea.Cmd {
	l := &versionList{o: msg.o, err: msg.err}
	o.lists[msg.key] = l
	if msg.err != nil || msg.key.loader != "" {
		return nil
	}
	o.base = &msg.o
	o.lists[listKey{msg.o.Loader, false}] = l
	if !slices.Contains(msg.o.Loaders, o.loader) && len(msg.o.Loaders) > 0 {
		o.loader = msg.o.Loaders[0]
	}
	o.memory = max(1, gigabytes(msg.o.MemoryDefault))
	return nil
}

// list is the answer for the loader and the versions that are chosen now, or nil.
func (o *onboardingScreen) list() *versionList {
	if l := o.lists[listKey{o.loader, o.tests}]; l != nil && !l.asking {
		return l
	}
	return nil
}

// gigabytes is how many whole ones a size like 6G or 1536M has.
func gigabytes(size string) int {
	if size == "" {
		return 0
	}
	n, err := strconv.Atoi(size[:len(size)-1])
	if err != nil {
		return 0
	}
	if strings.HasSuffix(size, "M") {
		return n >> 10
	}
	return n
}

// most is the top of the memory bar, in GB.
func (o *onboardingScreen) most() int {
	if o.base == nil {
		return o.memory
	}
	return max(int(o.base.MemoryTotal>>30), o.memory, gigabytes(o.base.MemoryDefault), 1)
}

// memorySetting is what is asked for: what the service would give if it was not moved.
func (o *onboardingScreen) memorySetting() string {
	if !o.moved && o.base != nil {
		return o.base.MemoryDefault
	}
	return strconv.Itoa(o.memory) + "G"
}

// steps are those of what is being created.
func (o *onboardingScreen) steps(m *model) []stepKind {
	if m.recovering() {
		return []stepKind{stepMemory, stepSummary}
	}
	return []stepKind{stepType, stepVersion, stepMemory, stepAccess, stepSummary}
}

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
		for i, c := range o.choices() {
			all = append(all, field{kind: fieldList, option: i, texts: c.other()}) // with the focus, it is written in
		}
		all = append(all, field{kind: fieldTests})
	case stepMemory:
		all = append(all, field{kind: fieldSlider})
	case stepAccess:
		all = append(all, field{kind: fieldList}, field{kind: fieldList, option: 1}, field{kind: fieldAdmin, texts: true}, field{kind: fieldHardcore})
	default:
		if !m.recovering() {
			all = append(all, field{kind: fieldEULA})
		}
	}
	return all
}

// hasButtons reports whether the step has buttons: every step has the one that goes on,
// Next or Install, first, and Back after it from the second step.
func (o *onboardingScreen) hasButtons(m *model) bool { return true }

// hasBack reports whether the step has a Back button.
func (o *onboardingScreen) hasBack() bool { return o.step > 0 }

// focused is what has the focus. If that is not there any more, as an option of a list
// that has changed, it is another of the same kind; if there is none, as while the list
// is read again, it is the first field for now.
func (o *onboardingScreen) focused(m *model) field {
	all := o.fields(m)
	switch {
	case o.at.onButtons() && o.hasButtons(m):
		return o.at
	case len(all) == 0 && o.hasButtons(m):
		o.at = field{kind: fieldInstall}
		return o.at
	case len(all) == 0:
		return field{} // what had it may come back, as a list that is being read again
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
	// A list that is being read still gets the focus when it comes, not the box below it.
	if all := o.fields(m); len(all) > 0 && !slices.Contains([]stepKind{stepType, stepVersion, stepAccess}, o.current(m)) {
		o.at = all[0]
	}
	o.focused(m)
}

// chosen is the option of the list of the step that is chosen.
func (o *onboardingScreen) chosen(m *model) int {
	switch o.current(m) {
	case stepType:
		return max(0, slices.Index(o.loaders(), o.loader))
	case stepVersion:
		return o.choice
	case stepAccess:
		if o.open {
			return 1
		}
	}
	return 0
}

// pick chooses an option of the list of the step. Only Space, Enter and a click do:
// moving the focus over it does not. Other, with nothing written in it, is not chosen:
// the version chosen before stays, and it says to write one. It reports whether it chose.
func (o *onboardingScreen) pick(m *model, option int) bool {
	o.problem = ""
	switch o.current(m) {
	case stepType:
		if all := o.loaders(); option < len(all) {
			o.loader = all[option]
		}
	case stepVersion:
		if all := o.choices(); option < len(all) && all[option].other() && strings.TrimSpace(o.other.Value()) == "" {
			o.problem = m.p.T("tui.setup.write_version")
			return false
		}
		o.choice = option
	case stepAccess:
		o.open = option == 1
	}
	return true
}

// wrote follows what is written in Other: with something in it, Other is the version
// chosen; emptied, the one chosen before it is again.
func (o *onboardingScreen) wrote() {
	all := o.choices()
	other := slices.IndexFunc(all, choice.other)
	switch written := strings.TrimSpace(o.other.Value()) != ""; {
	case other < 0:
	case written && o.choice != other:
		o.beforeOther, o.choice = o.choice, other
	case !written && o.choice == other:
		o.choice = min(o.beforeOther, other)
	}
}

// choice is an option of the version step.
type choice struct {
	version string // empty for Other and for asking again
	retry   bool
}

// other reports whether it is Other, where a version is written.
func (c choice) other() bool { return c.version == "" && !c.retry }

// choices are the newest versions and Other, or, if they could not be listed, asking
// again and Other.
func (o *onboardingScreen) choices() []choice {
	l := o.list()
	if l == nil {
		return nil
	}
	if l.err != nil || l.o.VersionsError != nil {
		return []choice{{retry: true}, {}}
	}
	var all []choice
	for _, v := range l.o.Versions[:min(2, len(l.o.Versions))] {
		all = append(all, choice{version: v})
	}
	return append(all, choice{})
}

// version is the one that is chosen now.
func (o *onboardingScreen) version() string {
	all := o.choices()
	if len(all) == 0 {
		return ""
	}
	o.choice = max(0, min(o.choice, len(all)-1))
	if c := all[o.choice]; c.version != "" || c.retry {
		return c.version
	}
	return strings.TrimSpace(o.other.Value())
}

// stable reports whether v is in the list without the test versions, if it is known.
func (o *onboardingScreen) stable(v string) bool {
	l := o.lists[listKey{o.loader, false}]
	return l == nil || l.o.VersionsError != nil || slices.Contains(l.o.Versions, v)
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
		if f := o.focused(m); f.texts && (a == none || a == setupToggle || a == setupLess || a == setupMore) {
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
	case setupUp, setupDown, setupPageUp, setupPageDn, setupLess, setupMore, setupToggle, setupNext, setupZone, setupUnzone:
		if m.focusHidden() {
			return nil // what it would act on, or go to, is not on the screen
		}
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
	all := o.fields(m)
	if f.onButtons() || len(all) == 0 {
		return true
	}
	i := o.slot(m, f)
	if a == setupUp || a == setupPageUp {
		return i <= 0
	}
	return i >= len(all)-1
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
func (o *onboardingScreen) edit(m *model, msg tea.Msg) (cmd tea.Cmd) {
	if o.focused(m).kind == fieldAdmin {
		o.admin, cmd = o.admin.Update(msg)
		return cmd
	}
	o.other, cmd = o.other.Update(msg)
	o.wrote()
	return cmd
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
	case setupUp, setupDown, setupPageUp, setupPageDn:
		if all := o.fields(m); !f.onButtons() && len(all) > 0 {
			page := max(1, (o.rows-2)/2) // a page of fields, as in the settings
			i := max(0, o.slot(m, f)) + map[action]int{setupUp: -1, setupDown: 1, setupPageUp: -page, setupPageDn: page}[a]
			o.at = all[max(0, min(len(all)-1, i))]
		}
	case setupLess, setupMore:
		switch f.kind {
		case fieldSlider:
			o.memory = max(1, min(o.most(), o.memory+map[action]int{setupLess: -1, setupMore: 1}[a]))
			o.moved = true
		case fieldTests, fieldHardcore, fieldEULA:
			return o.toggle(m, f)
		case fieldBack, fieldInstall: // the one that goes on is the first
			if o.hasBack() {
				o.at.kind = map[action]fieldKind{setupLess: fieldInstall, setupMore: fieldBack}[a]
			}
		}
	case setupToggle:
		if f.kind == fieldList {
			o.pick(m, f.option)
			return nil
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
		}
	case setupBack:
		if f.onButtons() && len(o.fields(m)) > 0 {
			o.leaveButtons() // one step: from the buttons to the step
			return nil
		}
		return o.back(m)
	case setupNext:
		return o.next(m)
	}
	return nil
}

// leaveButtons goes back to what had the focus in the step.
func (o *onboardingScreen) leaveButtons() {
	o.at = o.before
	if o.at.onButtons() {
		o.at = field{}
	}
}

func (o *onboardingScreen) toggle(m *model, f field) tea.Cmd {
	switch f.kind {
	case fieldTests:
		o.tests, o.choice, o.problem = !o.tests, 0, ""
		return o.ask(m, listKey{o.loader, o.tests})
	case fieldHardcore:
		o.hardcore = !o.hardcore
	case fieldEULA:
		o.eula, o.hint = !o.eula, ""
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
	return nil
}

// next is Enter: it chooses the option with the focus and goes on to the next step, if
// it is ready, or presses the button with the focus.
func (o *onboardingScreen) next(m *model) tea.Cmd {
	o.ended = ""
	f := o.focused(m)
	switch f.kind {
	case fieldList:
		if !o.pick(m, f.option) {
			return nil // Other, with nothing written yet
		}
	case fieldTests, fieldHardcore, fieldEULA: // Enter acts on a box as everywhere: it marks it
		return o.toggle(m, f)
	case fieldBack:
		return o.back(m)
	}
	switch o.current(m) {
	case stepType:
		o.step, o.choice = o.step+1, 0
		o.arrive(m)
		return o.ask(m, listKey{o.loader, o.tests})
	case stepVersion:
		return o.chooseVersion(m)
	case stepMemory:
		o.step++
		o.arrive(m)
	case stepAccess:
		name := strings.TrimSpace(o.admin.Value())
		if name != "" && !playerName.MatchString(name) {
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
	all := o.choices()
	if len(all) == 0 {
		return nil
	}
	if all[o.choice].retry {
		o.problem = ""
		return o.ask(m, listKey{o.loader, o.tests})
	}
	v := o.version()
	if v == "" {
		o.problem = m.p.T("tui.setup.write_version")
		return nil
	}
	k := planKey{o.loader, v, o.tests}
	if o.planning != nil && *o.planning == k {
		return nil
	}
	o.planning, o.problem = &k, ""
	ctx, b, limit := m.ctx, m.b, m.t.call
	return func() tea.Msg {
		call, cancel := context.WithTimeout(ctx, 10*limit)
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
		if key := api.Messages(msg.err)[0].Key; !o.tests && (key == "loader.unstable" || key == "paper.only_beta") {
			o.problem = m.p.T("tui.setup.is_test", plain(msg.key.version), m.p.T("tui.setup.tests"))
		}
		return nil
	}
	o.plan, o.planFor = &msg.p, msg.key
	if msg.p.Unstable && (o.testOK == nil || *o.testOK != msg.key) {
		return m.open(&testWarning{key: msg.key})
	}
	o.step++
	o.arrive(m)
	return nil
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
	ctx, b := m.ctx, m.b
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
	return tea.Batch(run.read(), m.poll())
}

// setupRun is an installation asked from here. It goes on in the service if this
// interface is closed.
type setupRun struct {
	recover bool
	req     api.SetupRequest
	news    chan setupMsg
	lines   []setupLine
	ended   bool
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

func (r *setupRun) read() tea.Cmd {
	return func() tea.Msg { return <-r.news }
}

func (m *model) gotSetup(msg setupMsg) tea.Cmd {
	r := msg.run
	if m.ob == nil || m.ob.run != r {
		return nil
	}
	switch {
	case msg.p != nil && msg.p.Warning.Key != "":
		r.lines = append(r.lines, setupLine{plain(m.p.M(msg.p.Warning)), true})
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
	return r.read()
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
	fields := o.fields(m)
	if t < 0 || t >= len(fields) {
		return nil
	}
	// What focus and Enter would do: an option is chosen and it goes on, a box is
	// marked. A field to write in, or the slider, only gets the focus.
	f := fields[t]
	o.at = f
	switch f.kind {
	case fieldList, fieldTests, fieldHardcore, fieldEULA:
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
			{label: m.p.T("tui.setup.test_yes"), press: func(m *model) tea.Cmd {
				m.close()
				o := m.ob
				k := t.key
				o.testOK = &k
				o.step++
				o.arrive(m)
				return nil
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
