package tui

import (
	"context"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/present"
)

// changeCall is the most that a look for updates, or a plan, takes: they ask Modrinth and
// the loaders.
const changeCall = 5 * time.Minute

// updatesScreen is the tab of the updates: what the last look found, and the buttons to
// look again, to apply them and to change the version of the game. Only the buttons take
// the focus.
type updatesScreen struct {
	u        api.Updates
	loaded   bool
	err      error // why they could not be read, or looked for, the last time
	asking   bool
	checking bool
	gen      int              // only the answer to the last question counts
	seen     api.UpdatesBrief // what the status said of the last look
	button   int              // the one with the focus, from 0
	scroll   int
	page     int
	more     bool // not all of the text fits

	free *api.FreeOffer // what makes room, after an update that lacked it; why is what it said
	why  string
}

type updatesMsg struct {
	gen     int
	u       api.Updates
	err     error
	checked bool // it is the answer to a look, not to a reading
}

// open reads them again, as they may have changed while the tab was not seen.
func (s *updatesScreen) open(m *model) tea.Cmd { return s.reload(m) }

// refresh reads them again when the status says that there has been another look, that
// worked or failed, or when they could not be read.
func (s *updatesScreen) refresh(m *model) tea.Cmd {
	var seen api.UpdatesBrief // a look that works changes Checked; one that fails, Failed
	if b := m.st.Updates; b != nil {
		seen = *b
	}
	changed := !seen.Checked.Equal(s.seen.Checked) || seen.Failed != s.seen.Failed
	s.seen = seen
	switch {
	case m.screen != updatesTab || s.asking:
		return nil
	case !s.loaded && s.err != nil, changed && s.loaded:
		return s.reload(m)
	}
	return nil
}

func (s *updatesScreen) reload(m *model) tea.Cmd {
	s.gen++
	s.asking = true
	gen, b := s.gen, m.b
	return m.inService(func(ctx context.Context) tea.Msg {
		u, err := b.Updates(ctx)
		return updatesMsg{gen: gen, u: u, err: err}
	})
}

// check looks for updates now. What it finds takes the place of what there is.
func (s *updatesScreen) check(m *model) tea.Cmd {
	if s.checking {
		return nil
	}
	s.gen++
	s.checking, s.asking = true, true
	gen, b := s.gen, m.b
	return m.inServiceFor(changeCall, func(ctx context.Context) tea.Msg {
		u, err := b.CheckUpdates(ctx)
		return updatesMsg{gen: gen, u: u, err: err, checked: true}
	})
}

func (s *updatesScreen) update(m *model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case updatesMsg:
		if msg.checked {
			s.checking = false
		}
		if msg.gen != s.gen {
			return nil
		}
		s.asking = false
		if msg.err != nil {
			s.err = msg.err
			return nil
		}
		s.u, s.err, s.loaded = msg.u, nil, true
	case pickedMsg:
		msg.d.got(m, msg)
	}
	return nil
}

// found reports whether the last look found something to apply.
func (s *updatesScreen) found(m *model) bool {
	if s.u.Found == nil {
		return false
	}
	_, any := present.FoundLines(m.p, s.u.Found)
	return any
}

// buttons are the actions of the tab, in the order of Tab.
func (s *updatesScreen) buttons(m *model) []tabButton {
	if !m.online() || !m.st.Configured || !s.loaded && s.err == nil {
		return nil
	}
	all := []tabButton{{m.p.T("tui.updates.check"), s.check}}
	if m.st.Operation == nil && s.found(m) {
		all = append(all, tabButton{m.p.T("tui.updates.apply"), func(m *model) tea.Cmd { return m.plan(&planning{change: &gameChange{}}) }})
	}
	if m.st.Operation == nil {
		all = append(all, tabButton{m.p.T("tui.updates.change"), func(m *model) tea.Cmd {
			d := &versionPick{}
			return tea.Batch(m.open(d), d.ask(m))
		}})
	}
	if s.free != nil {
		all = append(all, tabButton{m.p.T("tui.backups.free"), func(m *model) tea.Cmd { return m.open(freeAsk{offer: s.free}) }})
	}
	return all
}

func (s *updatesScreen) do(m *model, a action) tea.Cmd {
	buttons := s.buttons(m)
	s.button = max(0, min(s.button, len(buttons)-1))
	switch a {
	case updatesBack:
		if s.button == 0 {
			return m.do(goToTabs)
		}
		s.button--
	case updatesLeft:
		s.button = max(0, s.button-1)
	case updatesZone, updatesRight:
		s.button = max(0, min(len(buttons)-1, s.button+1))
	case updatesEnter:
		if s.button < len(buttons) {
			return buttons[s.button].press(m)
		}
	case updatesUp:
		s.scroll--
	case updatesDown:
		s.scroll++
	case updatesPageUp:
		s.scroll -= max(1, s.page)
	case updatesPageDn:
		s.scroll += max(1, s.page)
	}
	s.scroll = max(0, s.scroll) // and at most the end, once it is drawn
	return nil
}

// clicked is a click on a button, from 1: the same as the focus on it and Enter.
func (s *updatesScreen) clicked(m *model, i int) tea.Cmd {
	m.tabbing, s.button = false, i-1
	return s.do(m, updatesEnter)
}

// finish is for the end of the update or the change of version asked for from here.
func (s *updatesScreen) finish(m *model, err error) tea.Cmd {
	run := m.run
	if run == nil {
		return nil
	}
	if offer, why := m.roomFor(err, "update.no_space", "backup.no_space"); offer != nil {
		s.free, s.why = offer, why
	} else if err == nil {
		s.free = nil
	}
	say := m.ended(run, err)
	if m.screen != updatesTab {
		return say
	}
	return tea.Batch(say, s.reload(m))
}

func (s *updatesScreen) hints(m *model) []hint {
	server, quitting := everywhereKeys.hint(openMenu, m.p.T("tui.server")), alwaysKeys.hint(quit, m.p.T("tui.quit"))
	mouse := everywhereKeys.hint(toggleMouse, m.mouseLabel())
	tabs := hint{key: updatesKeys.span(openSummary, openSettings), label: m.p.T("tui.tabs"), do: goToTabs}
	buttons := s.buttons(m)
	var hints []hint
	if s.button < len(buttons) {
		hints = append(hints, updatesKeys.hint(updatesEnter, buttons[s.button].label).kept())
	}
	hints = append(hints, m.escapeHint()...)
	if len(buttons) > 1 {
		hints = append(hints, hint{key: updatesKeys.pair(updatesLeft, updatesRight), label: m.p.T("tui.popup.choose"), do: updatesRight, keep: true})
	}
	if s.more {
		hints = append(hints, hint{key: updatesKeys.pair(updatesUp, updatesDown), label: m.p.T("tui.scroll"), do: updatesDown})
	}
	return append(hints, tabs, mouse, server, quitting)
}

// view shows what was found over the buttons; what does not fit moves with ↑↓.
func (s *updatesScreen) view(m *model, w, h int) (title string, b block) {
	title = m.p.T("tui.updates")
	switch {
	case !m.online():
		return title, m.problem(w)
	case !m.st.Configured:
		b.add(m.look.dim.Render(fit(m.p.T("daemon.not_configured"), w)))
		return title, b
	case !s.loaded && s.err == nil:
		b.add(m.look.dim.Render(m.p.T("tui.loading")))
		return title, b
	}
	buttons := s.buttons(m)
	s.button = max(0, min(s.button, len(buttons)-1))
	foot := m.tabButtonRow(buttons, s.button+1, updateButton, w)
	line := m.height >= roomy
	room := h - len(foot.rows) - btoi(line)
	top := s.above(m, w)
	if room-len(top.rows) < 3 { // what was found matters more than the line over it
		top.crop(max(0, room-3))
	}
	b.place(top, 0)
	if rows := room - len(top.rows); rows > 0 && s.loaded {
		text := s.lines(m, w)
		s.page, s.more = max(1, rows-2), len(text.rows) > rows
		b.place(m.scroll(text, rows, &s.scroll, false), 0)
	}
	for len(b.rows) < room && !m.snug() { // the buttons at the foot of the box
		b.add("")
	}
	if line {
		b.add(separator)
	}
	b.place(foot, 0)
	return title, b
}

// above is what is being done, and why it could not be done.
func (s *updatesScreen) above(m *model, w int) (b block) {
	if s.checking {
		b.add(m.look.yellow.Render("◐ ") + fit(m.p.T("tui.updates.checking"), w-2))
	}
	if s.free != nil {
		m.marked(&b, m.look.red.Render("✗"), s.why, w)
	}
	if s.err != nil {
		m.marked(&b, m.look.red.Render("✗"), sentence(m.explain(s.err)), w)
	}
	if op := m.st.Operation; op != nil && (op.Name == "update" || op.Name == "upgrade") {
		m.marked(&b, m.look.yellow.Render("◐"), m.until(m.runStep(op), op), w)
	} else if op != nil {
		m.marked(&b, m.look.yellow.Render("◐"), m.busyWith(op), w)
	}
	return b
}

// lines say what the last look found, as the command line does.
func (s *updatesScreen) lines(m *model, w int) (b block) {
	u, gap := s.u, func() {
		if m.height >= roomy {
			b.add("")
		}
	}
	if u.Checked.IsZero() {
		m.marked(&b, " ", m.p.T("tui.updates.never"), w)
	} else {
		m.marked(&b, " ", m.p.T("cli.updates_checked", m.p.T("tui.backup.ago", present.Duration(m.now().Sub(u.Checked), " "))), w)
	}
	for _, p := range u.Problem {
		m.marked(&b, m.look.yellow.Render("!"), plain(m.p.T("cli.updates_failed", m.p.M(p))), w)
	}
	gap()
	var lines []string
	any := false
	if u.Found != nil {
		lines, any = present.FoundLines(m.p, u.Found)
	}
	for _, l := range lines {
		m.marked(&b, "·", plain(l), w)
	}
	if !any && !u.Checked.IsZero() && len(u.Problem) == 0 {
		m.marked(&b, m.look.green.Render("✓"), m.p.T("cli.updates_none"), w)
	}
	gap()
	if auto := m.automatic(u); auto != "" {
		m.marked(&b, " ", m.p.T("cli.updates_auto", plain(u.Window), auto), w)
	}
	for _, h := range u.Held {
		m.marked(&b, m.look.yellow.Render("!"), plain(m.p.T("cli.updates_held", m.p.M(h))), w)
	}
	if !u.Next.IsZero() {
		m.marked(&b, " ", m.p.T("cli.updates_next", m.whenAt(u.Next)), w)
	}
	return b
}

// automatic says what the service applies by itself, or is empty if nothing.
func (m *model) automatic(u api.Updates) string {
	switch {
	case u.AutoMods && u.AutoHotfix:
		return m.p.T("cli.updates_auto_both")
	case u.AutoMods:
		return m.p.T("cli.updates_auto_mods")
	case u.AutoHotfix:
		return m.p.T("cli.updates_auto_hotfix")
	}
	return ""
}

// gameChange is an update, or a change of the game to version, as it is asked for.
type gameChange struct {
	version  string // the game version to change to; empty for an update
	unstable bool
	game     string // of an update: the hotfix accepted, if any
	disable  bool   // of an update: the mods that the hotfix lacks are turned off
}

func (c *gameChange) ask(ctx context.Context, b Backend) (api.ChangePlan, error) {
	if c.version != "" {
		return b.UpgradePlan(ctx, c.version, c.unstable)
	}
	return b.UpdatePlan(ctx, c.game != "", c.disable)
}

func (c *gameChange) title(m *model) string {
	if c.version != "" {
		return m.p.T("tui.upgrade.title")
	}
	return m.p.T("tui.update.title")
}

// gotChange becomes the window that asks for the change, or the one that says why it
// cannot be done. A hotfix that every mod has is asked for with the rest; for one that
// some lack, the person chooses first.
func (p *planning) gotChange(m *model, msg plannedMsg) tea.Cmd {
	c, plan := p.change, msg.change
	problems, free := plan.Problems, plan.Free
	if msg.err != nil {
		problems, free = api.Messages(msg.err), nil
		if offer, _ := m.roomFor(msg.err, "update.no_space", "backup.no_space"); offer != nil {
			free = offer
		}
	}
	// As in the command line, the hotfix is chosen before the problems: without it, an
	// update that is only the hotfix has nothing to do.
	switch h := plan.Hotfix; {
	case c.version == "" && c.game == "" && h != nil && len(h.Missing) == 0:
		if !m.popupIs(p) { // closed meanwhile: nobody asks for it any more
			return nil
		}
		return m.plan(&planning{change: &gameChange{game: h.Version}})
	case c.version == "" && c.game == "" && h != nil:
		p.then = &hotfixAsk{plan: plan}
	case len(problems) > 0:
		p.then = &blocked{title: c.title(m), problems: problems, free: free, again: p}
	default:
		p.then = &changeDialog{c: *c, plan: plan}
	}
	return nil
}

// planText is what a change would do, and what it warns of. Where there is no room, what
// it does is left out, but for the change of the game version, which comes first.
func (m *model) planText(plan api.ChangePlan) []para {
	var text []para
	lines, warnings := present.PlanLines(m.p, plan)
	for i, l := range lines {
		text = append(text, para{mark: "·", text: plain(l), spare: i > 0 || plan.To == plan.From})
	}
	for _, w := range warnings {
		text = append(text, para{mark: m.look.yellow.Render("!"), text: sentence(plain(w))})
	}
	return text
}

// hotfixAsk asks whether to apply the updates and wait for the mods that the hotfix lacks,
// or to turn those off to apply it too.
type hotfixAsk struct{ plan api.ChangePlan }

func (d *hotfixAsk) next(*model) dialog { return d }

func (d *hotfixAsk) sheet(m *model) sheet {
	s := sheet{title: m.p.T("tui.update.title"), danger: true, players: true}
	s.text = append(m.planText(d.plan), para{}, para{text: m.p.T("tui.update.hotfix_ask", plain(d.plan.Hotfix.Version))})
	who, known := m.whoLeaves()
	s.text = append(s.text, spared(who)...)
	s.id = "hotfix\x00" + known
	version := d.plan.Hotfix.Version
	s.buttons = []button{{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }}}
	if len(d.plan.Problems) == 0 { // the rest can be applied without the hotfix
		s.buttons = append(s.buttons, button{label: m.p.T("tui.update.wait"), danger: true, press: func(m *model) tea.Cmd { return m.apply(gameChange{}) }})
	}
	s.buttons = append(s.buttons, button{label: m.p.T("tui.update.disable"), press: func(m *model) tea.Cmd {
		return m.plan(&planning{change: &gameChange{game: version, disable: true}})
	}})
	return s
}

// changeDialog asks before the server is updated, or its version changed. The version
// has to be typed to change it: the game never changes version without somebody asking.
type changeDialog struct {
	c    gameChange
	plan api.ChangePlan
}

func (d *changeDialog) next(*model) dialog { return d }

func (d *changeDialog) sheet(m *model) sheet {
	plan, upgrade := d.plan, d.c.version != ""
	s := sheet{title: d.c.title(m), danger: true, players: true, text: m.planText(plan)}
	warn := func(text string) {
		s.text = append(s.text, para{mark: m.look.yellow.Render("!"), text: sentence(plain(text))})
	}
	if upgrade && plan.Unstable {
		warn(m.p.T("cli.upgrade_unstable"))
	}
	if upgrade && plan.Down {
		s.text = append(s.text, para{mark: m.look.red.Render("!"), text: plain(m.p.T("update.down", plan.From, plan.To)), style: m.look.red.Render})
	}
	switch java := strconv.Itoa(plan.JavaMajor); {
	case !upgrade:
		s.text = append(s.text, para{text: m.p.T("tui.update.info"), spare: true})
	case plan.JavaFound:
		s.text = append(s.text, para{text: sentence(m.p.T("cli.upgrade_java", java)), spare: true})
	case plan.JavaHint != "":
		warn(m.p.T("cli.upgrade_java_missing", java) + ": " + plan.JavaHint)
	default:
		warn(m.p.T("cli.upgrade_java_missing", java))
	}
	who, known := m.whoLeaves()
	s.text = append(s.text, spared(who)...)
	s.id = strings.Join([]string{"change", d.c.version, d.c.game, strconv.FormatBool(d.c.disable), known}, "\x00")
	yes := m.p.T("tui.update.yes")
	if upgrade {
		want := plan.Confirm
		if want == "" { // a key alone never changes the version
			want = d.c.version
		}
		s.field = m.fieldOf(want)
		s.text = append(s.text, para{}, m.prompt(s.field))
		yes = m.p.T("tui.upgrade.yes")
	}
	s.buttons = []button{
		{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
		{label: yes, danger: true, press: func(m *model) tea.Cmd {
			if upgrade {
				return m.upgrade(d.c, s.field.typed)
			}
			return m.apply(d.c)
		}},
	}
	return s
}

// apply applies the updates, and follows it.
func (m *model) apply(c gameChange) tea.Cmd {
	run, b := &opRun{kind: "update", id: api.NewID()}, m.b
	req := api.ApplyRequest{ID: run.id, Game: c.game, DisableMissing: c.disable}
	return m.runOp(run, func(ctx context.Context) error { return b.ApplyUpdates(ctx, req, run.on) })
}

// upgrade changes the version of the game to the one typed, and follows it.
func (m *model) upgrade(c gameChange, typed string) tea.Cmd {
	run, b := &opRun{kind: "upgrade", id: api.NewID()}, m.b
	req := api.UpgradeRequest{ID: run.id, Version: c.version, Confirm: typed, Unstable: c.unstable}
	return m.runOp(run, func(ctx context.Context) error { return b.Upgrade(ctx, req, run.on) })
}

// versionPick lists the versions of the game to change to, a page at a time. It holds
// them only while it is open.
type versionPick struct {
	unstable bool
	asking   bool
	seq      int // of the last question: only its answer counts
	err      error
	versions []string // newest first, without the installed one
	from     int      // the first one shown
}

type pickedMsg struct {
	d   *versionPick
	seq int
	v   api.SetupVersions
	err error
}

func (d *versionPick) ask(m *model) tea.Cmd {
	d.seq++
	d.asking = true
	b, loader, unstable, seq := m.b, m.st.Loader, d.unstable, d.seq
	return m.inServiceFor(loaderCalls*m.t.call, func(ctx context.Context) tea.Msg {
		v, err := b.SetupVersions(ctx, loader, unstable)
		return pickedMsg{d: d, seq: seq, v: v, err: err}
	})
}

func (d *versionPick) got(m *model, msg pickedMsg) {
	if msg.seq != d.seq {
		return
	}
	d.asking, d.err, d.from, d.versions = false, msg.err, 0, nil
	for _, v := range msg.v.Versions {
		if v != m.st.GameVersion {
			d.versions = append(d.versions, v)
		}
	}
}

func (d *versionPick) next(*model) dialog { return d }

// page is how many versions are shown at once: as many as fit.
func (d *versionPick) page(m *model) int { return min(8, max(1, m.height-14)) }

func (d *versionPick) sheet(m *model) sheet {
	page := d.page(m)
	s := sheet{id: "versions\x00" + strconv.FormatBool(d.unstable) + "\x00" + strconv.Itoa(d.from), title: m.p.T("tui.upgrade.title"), menu: true}
	s.text = []para{{text: m.p.T("tui.upgrade.now", plain(m.st.GameVersion))}, {}}
	switch {
	case d.asking:
		s.text = append(s.text, para{text: m.p.T("tui.word.checking"), style: m.look.dim.Render}, para{})
	case d.err != nil:
		s.text = append(s.text, para{mark: m.look.red.Render("✗"), text: sentence(m.explain(d.err))}, para{})
	case len(d.versions) == 0:
		s.text = append(s.text, para{text: m.p.T("tui.upgrade.none"), style: m.look.dim.Render}, para{})
	}
	s.buttons = []button{closing(m)}
	if d.asking { // the list shown is not the one asked for
		page = 0
	}
	if d.from > 0 && !d.asking {
		s.buttons = append(s.buttons, button{label: m.p.T("tui.upgrade.newer"), press: func(*model) tea.Cmd {
			d.from = max(0, d.from-page)
			return nil
		}})
	}
	for _, v := range d.versions[min(d.from, len(d.versions)):min(d.from+page, len(d.versions))] {
		s.buttons = append(s.buttons, button{label: plain(v), press: func(m *model) tea.Cmd {
			return m.plan(&planning{change: &gameChange{version: v, unstable: d.unstable}})
		}})
	}
	if d.from+page < len(d.versions) && !d.asking {
		s.buttons = append(s.buttons, button{label: m.p.T("tui.upgrade.older"), press: func(*model) tea.Cmd {
			d.from += page
			return nil
		}})
	}
	tests := m.p.T("tui.setup.tests")
	if d.unstable {
		tests = m.p.T("tui.upgrade.no_tests")
	}
	s.buttons = append(s.buttons, button{label: tests, press: func(m *model) tea.Cmd {
		d.unstable = !d.unstable
		return d.ask(m)
	}})
	return s
}
