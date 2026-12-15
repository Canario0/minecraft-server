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

	step, field int
	loader      string
	choice      int  // of the versions shown; the last one is Other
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

// What the focus can be on.
type fieldKind int

const (
	fieldList fieldKind = iota
	fieldTests
	fieldSlider
	fieldAdmin
	fieldHardcore
	fieldEULA
	fieldBack
	fieldInstall
)

// target is what a click is on: a field, and an option of it.
func target(field, option int) int { return field*64 + option }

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

// field is one that the focus can be on.
type field struct {
	kind  fieldKind
	texts bool // it takes what is written
}

// fields are those of the step, in order.
func (o *onboardingScreen) fields(m *model) []field {
	switch o.current(m) {
	case stepType:
		return []field{{kind: fieldList}}
	case stepVersion:
		if o.list() == nil {
			return []field{{kind: fieldTests}}
		}
		return []field{{kind: fieldList, texts: o.choosingOther()}, {kind: fieldTests}}
	case stepMemory:
		return []field{{kind: fieldSlider}}
	case stepAccess:
		return []field{{kind: fieldList}, {kind: fieldAdmin, texts: true}, {kind: fieldHardcore}}
	}
	if m.recovering() {
		return []field{{kind: fieldBack}, {kind: fieldInstall}}
	}
	return []field{{kind: fieldEULA}, {kind: fieldBack}, {kind: fieldInstall}}
}

func (o *onboardingScreen) focused(m *model) field {
	all := o.fields(m)
	o.field = max(0, min(o.field, len(all)-1))
	return all[o.field]
}

// choice is an option of the version step.
type choice struct {
	version string // empty for Other and for asking again
	retry   bool
}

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

func (o *onboardingScreen) choosingOther() bool {
	all := o.choices()
	return len(all) > 0 && o.choice == len(all)-1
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
	switch a {
	case toggleMouse:
		return m.do(a)
	case setupUp, setupDown, setupLess, setupMore, setupToggle, setupNext:
		if m.focusHidden() {
			return nil // what it would act on is not on the screen
		}
	}
	switch v := m.onboardingView(); v {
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

// onboardingDo is the same for a key and for a click.
func (m *model) onboardingDo(a action) tea.Cmd {
	o := m.ob
	n := len(o.fields(m))
	f := o.focused(m)
	switch a {
	case setupUp, setupDown:
		if f.kind == fieldList {
			o.move(m, map[action]int{setupUp: -1, setupDown: 1}[a])
		} else if a == setupUp {
			o.field = max(0, o.field-1)
		} else {
			o.field = min(n-1, o.field+1)
		}
	case setupLess, setupMore:
		if f.kind == fieldSlider {
			o.memory = max(1, min(o.most(), o.memory+map[action]int{setupLess: -1, setupMore: 1}[a]))
			o.moved = true
		}
	case setupToggle:
		return o.toggle(m, f)
	case nextField:
		o.field = (o.field + 1) % n
	case previousField:
		o.field = max(0, o.field-1)
	case setupBack:
		return o.back(m)
	case setupNext:
		return o.next(m)
	}
	return nil
}

// move goes to another option of a list.
func (o *onboardingScreen) move(m *model, by int) {
	o.problem = ""
	switch o.current(m) {
	case stepType:
		all := o.loaders()
		if i := slices.Index(all, o.loader); i >= 0 && len(all) > 0 {
			o.loader = all[max(0, min(len(all)-1, i+by))]
		}
	case stepVersion:
		if all := o.choices(); len(all) > 0 {
			o.choice = max(0, min(len(all)-1, o.choice+by))
		}
	case stepAccess:
		o.open = by > 0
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
	o.step, o.field, o.problem, o.hint = o.step-1, 0, "", ""
	return nil
}

// next is Enter: what the focus is on, or the next step if it is ready.
func (o *onboardingScreen) next(m *model) tea.Cmd {
	o.ended = ""
	f := o.focused(m)
	switch o.current(m) {
	case stepType:
		o.step, o.field, o.choice = o.step+1, 0, 0
		return o.ask(m, listKey{o.loader, o.tests})
	case stepVersion:
		return o.chooseVersion(m, f)
	case stepMemory:
		o.step, o.field = o.step+1, 0
	case stepAccess:
		name := strings.TrimSpace(o.admin.Value())
		if name != "" && !playerName.MatchString(name) {
			o.field, o.problem = 1, m.p.T("tui.setup.admin_bad")
			return nil
		}
		o.step, o.field, o.problem = o.step+1, 0, ""
	case stepSummary:
		switch f.kind {
		case fieldEULA:
			if !o.eula {
				o.hint = m.p.T("tui.setup.mark_eula", setupKeys.shown(setupToggle))
				return nil
			}
			o.field = len(o.fields(m)) - 1 // Install: never Back
		case fieldBack:
			return o.back(m)
		case fieldInstall:
			return m.install()
		}
	}
	return nil
}

// chooseVersion asks what a version needs, and goes on when it is known.
func (o *onboardingScreen) chooseVersion(m *model, f field) tea.Cmd {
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
	o.step, o.field = o.step+1, 0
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
	install := target(len(o.fields(m))-1, 0)
	if !slices.ContainsFunc(m.page().zones, func(z zone) bool { return z.do == setupClick && z.button == install }) {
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
	o.field = len(o.fields(m)) - 1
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
	case viewConfigured, viewReady:
		return m.toSummary()
	case viewInterrupted:
		m.ob.again = true
		m.release()
	}
	return nil
}

// click is on an option, a box or a button.
func (m *model) onboardingClick(t int) tea.Cmd {
	o := m.ob
	if o == nil {
		return nil
	}
	if v := m.onboardingView(); v != viewForm {
		return m.onboardingButton(v)
	}
	fields := o.fields(m)
	i, option := t/64, t%64
	if i >= len(fields) {
		return nil
	}
	o.field = i
	f := fields[i]
	switch f.kind {
	case fieldList:
		o.problem = ""
		switch o.current(m) {
		case stepType:
			if all := o.loaders(); option < len(all) {
				o.loader = all[option]
			}
		case stepVersion:
			o.choice = option
		case stepAccess:
			o.open = option == 1
		}
	case fieldTests, fieldHardcore, fieldEULA:
		return o.toggle(m, f)
	case fieldBack:
		return o.back(m)
	case fieldInstall:
		return m.install()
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
		id: "test " + t.key.version, title: m.p.T("tui.setup.test_title"), danger: true,
		text: []para{{text: m.p.T("tui.setup.test_warning")}, {}},
		buttons: []button{
			{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
			{label: m.p.T("tui.setup.test_yes"), danger: true, press: func(m *model) tea.Cmd {
				m.close()
				o := m.ob
				k := t.key
				o.testOK = &k
				o.step, o.field = o.step+1, 0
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
