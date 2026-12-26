// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/present"
)

const (
	backupWindow = 4 * backup.MaxPage // the most rows in memory
	backupNear   = 5                  // rows from the end of what is loaded where the next page is asked for
	backupCall   = 30 * time.Second   // the most that a call about backups takes
)

// backupsScreen is the tab of the backups. It holds at most backupWindow of them, newest
// first: pages are asked for as the focus nears either end, and the farthest is let go.
type backupsScreen struct {
	service Backups

	rows   []backup.Info
	list   api.BackupList // as the last answer, without its rows
	loaded bool
	err    error // why they could not be read the last time
	top    bool  // the first row is the newest backup
	more   bool  // there are older ones than the last row
	// What is asked for is counted: an answer of an older generation, from before the list
	// was read again from the start, says nothing new.
	gen    int
	asking bool
	last   string // the newest backup that the status said the last time

	focus  string // the ID of the backup with the focus
	button int    // of the buttons, from 1; 0 if the focus is on the list
	scroll int    // the first row seen, when not all of them fit
	page   int    // how many rows PgUp and PgDn go over

	name string // of the new backup that failed the last time: it is there when it is asked for again

	free *api.FreeOffer // what makes room, after a backup that lacked it; why is what it said
	why  string
	// listed is whether the offer came with the list: the next list that has none takes it
	// away, while one that came from a failed backup stays until room is made.
	listed bool
}

type (
	backupsMsg struct {
		gen  int
		q    backup.Query
		list api.BackupList
		err  error
	}
	keptMsg struct {
		id   string
		info backup.Info
		ask  *renameAsk // the pop-up that asked, if it is renamed
		err  error
	}
	deletedMsg struct {
		id  string
		err error
	}
	freedMsg struct {
		bytes uint64
		err   error
		then  *planning // what was waiting for the room, if anything
	}
	backupCancelMsg struct {
		run *opRun
		err error
	}
)

// open reads the list from its start, as it may have changed while the tab was not seen.
func (s *backupsScreen) open(m *model) tea.Cmd { return s.reload(m) }

// refresh asks again for what could not be read, and for the list when there is a newer
// backup than the last time.
func (s *backupsScreen) refresh(m *model) tea.Cmd {
	last := ""
	if b := m.st.LastBackup; b != nil {
		last = b.ID
	}
	changed := last != s.last
	s.last = last
	switch {
	case m.screen != backupsTab || s.asking:
		return nil
	case !s.loaded && s.err != nil, changed && s.loaded && s.top:
		return s.reload(m)
	}
	return nil
}

// reload reads the first page, and keeps the focus where it was if that backup is there.
func (s *backupsScreen) reload(m *model) tea.Cmd {
	s.gen++
	return s.fetch(m, backup.Query{Limit: backup.MaxPage})
}

func (s *backupsScreen) fetch(m *model, q backup.Query) tea.Cmd {
	s.asking = true
	gen, b := s.gen, s.service
	return m.inService(func(ctx context.Context) tea.Msg {
		list, err := b.Backups(ctx, q)
		return backupsMsg{gen, q, list, err}
	})
}

// notFound reports whether the backup that was asked about is not there any more.
func notFound(err error) bool {
	e, ok := errors.AsType[*api.Error](err)
	return ok && len(e.Msgs) > 0 && e.Msgs[0].Key == "backup.not_found"
}

func (s *backupsScreen) update(m *model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case backupsMsg:
		return s.got(m, msg)
	case keptMsg:
		return s.kept(m, msg)
	case deletedMsg:
		return s.deleted(m, msg)
	case freedMsg:
		return s.freed(m, msg)
	case backupCancelMsg:
		msg.run.cancelled(m, msg.err)
	}
	return nil
}

func (s *backupsScreen) got(m *model, msg backupsMsg) tea.Cmd {
	if msg.gen != s.gen {
		return nil
	}
	s.asking = false
	if msg.err != nil {
		s.err = msg.err
		if notFound(msg.err) && s.loaded && (msg.q.Before != "" || msg.q.After != "") { // the row that is the cursor is gone
			return s.reload(m)
		}
		return nil
	}
	s.err = nil
	if msg.q.Before == "" && msg.q.After == "" {
		s.offered(m, msg.list)
	}
	items, page := msg.list.Page.Items, msg.list.Page
	s.list = msg.list
	s.list.Page.Items = nil
	switch {
	case msg.q.Before != "":
		s.rows = append(s.rows, items...)
		s.more = page.More && len(items) > 0
		if drop := min(len(s.rows)-backupWindow, max(s.at(), 0)); drop > 0 { // the focus stays
			s.rows, s.top = slices.Clone(s.rows[drop:]), false
		}
	case msg.q.After != "":
		s.rows = append(slices.Clone(items), s.rows...)
		s.top = len(items) < backup.MaxPage
		if keep := max(backupWindow, s.at()+1); len(s.rows) > keep {
			s.rows, s.more = s.rows[:keep], true
		}
	default:
		s.rows, s.top, s.more = slices.Clone(items), true, page.More
	}
	s.loaded = true
	s.index() // the focus is on a row that is there
	return s.near(m)
}

// offered takes the offer to make room that the first page of the list has, or drops the
// one that an earlier list had.
func (s *backupsScreen) offered(m *model, list api.BackupList) {
	if list.Free != nil && len(list.Free.IDs) > 0 {
		s.free, s.listed, s.why = list.Free, true, m.reason(list.Problem)
	} else if s.listed {
		s.free, s.listed, s.why = nil, false, ""
	}
}

// reason is the problem that the offer to make room is for: the lack of room if it is
// among them.
func (m *model) reason(problems []i18n.Message) string {
	i := slices.IndexFunc(problems, func(p i18n.Message) bool { return p.Key == "backup.no_space" })
	if i < 0 && len(problems) > 0 {
		i = 0
	}
	if i < 0 {
		return ""
	}
	return sentence(plain(m.p.M(problems[i])))
}

// near asks for the next page when the focus is close to the end of what is loaded, or
// for the one before when it is close to the start.
func (s *backupsScreen) near(m *model) tea.Cmd {
	if s.asking || !s.loaded || len(s.rows) == 0 {
		return nil
	}
	i := s.at()
	switch {
	case s.more && i >= len(s.rows)-backupNear:
		return s.fetch(m, backup.Query{Before: s.rows[len(s.rows)-1].ID, Limit: backup.MaxPage})
	case !s.top && i < backupNear:
		return s.fetch(m, backup.Query{After: s.rows[0].ID, Limit: backup.MaxPage})
	}
	return nil
}

// at is where the focus is among the rows, newest first.
func (s *backupsScreen) at() int {
	return slices.IndexFunc(s.rows, func(i backup.Info) bool { return i.ID == s.focus })
}

// order is the rows as they are shown: the temporary ones, then the permanent ones.
func (s *backupsScreen) order() []backup.Info {
	var temporary, kept []backup.Info
	for _, i := range s.rows {
		if present.Permanent(i) {
			kept = append(kept, i)
		} else {
			temporary = append(temporary, i)
		}
	}
	return append(temporary, kept...)
}

// index is where the focus is in order. If it is nowhere, it goes to the first row.
func (s *backupsScreen) index() ([]backup.Info, int) {
	order := s.order()
	if len(order) == 0 {
		return nil, -1
	}
	i := slices.IndexFunc(order, func(b backup.Info) bool { return b.ID == s.focus })
	if i < 0 {
		i, s.focus = 0, order[0].ID
	}
	return order, i
}

func (s *backupsScreen) find(id string) (backup.Info, bool) {
	i := slices.IndexFunc(s.rows, func(b backup.Info) bool { return b.ID == id })
	if i < 0 {
		return backup.Info{}, false
	}
	return s.rows[i], true
}

type tabButton struct {
	label string
	press func(*model) tea.Cmd
}

// buttons are the actions of the tab, in the order of Tab.
func (s *backupsScreen) buttons(m *model) []tabButton {
	var all []tabButton
	if m.online() && m.st.Operation == nil {
		all = append(all, tabButton{m.p.T("tui.backups.now"), func(m *model) tea.Cmd { return m.openText(backupAsk{}, s.name) }})
	}
	if s.free != nil {
		all = append(all, tabButton{m.p.T("tui.backups.free"), func(m *model) tea.Cmd { return m.open(freeAsk{offer: s.free}) }})
	}
	return all
}

func (s *backupsScreen) do(m *model, a action) tea.Cmd {
	if !m.online() && a != backupsBack {
		return nil
	}
	buttons := s.buttons(m)
	s.button = min(s.button, len(buttons))
	switch a {
	case leaveBackupButtons:
		s.button = 0
	case backupsBack:
		switch {
		case s.button > 0:
			s.button--
		default:
			return m.do(goToTabs)
		}
	case backupsZone:
		s.button = min(len(buttons), s.button+1)
	case backupLeft:
		if s.button > 1 {
			s.button--
		}
	case backupRight:
		if s.button > 0 {
			s.button = min(len(buttons), s.button+1)
		}
	case backupEnter:
		if s.button > 0 {
			return buttons[s.button-1].press(m)
		}
		if _, i := s.index(); i >= 0 {
			return m.open(backupMenu{s.focus})
		}
	case backupPress:
		if s.button > 0 {
			return buttons[s.button-1].press(m)
		}
	default:
		return s.move(m, a)
	}
	return nil
}

// move takes the focus along the rows, and asks for more of them if it nears the end.
func (s *backupsScreen) move(m *model, a action) tea.Cmd {
	s.button = 0 // ↑↓ never stay on a button
	order, i := s.index()
	if i < 0 {
		return nil
	}
	switch a {
	case backupUp:
		i--
	case backupDown:
		i++
	case backupPageUp:
		i -= max(1, s.page)
	case backupPageDn:
		i += max(1, s.page)
	case backupHome:
		if !s.top { // the newest are not loaded
			s.focus = ""
			return s.reload(m)
		}
		i = 0
	case backupEnd:
		i = len(order) - 1
	}
	s.focus = order[min(max(i, 0), len(order)-1)].ID
	return s.near(m)
}

// pick is a click on a backup: the same as the focus on it and Enter.
func (s *backupsScreen) pick(m *model, i int) tea.Cmd {
	order := s.order()
	if i < 0 || i >= len(order) {
		return nil
	}
	s.focus, s.button, m.tabbing = order[i].ID, 0, false
	return s.do(m, backupEnter)
}

// clicked is a click on a button: the same as the focus on it and Enter.
func (s *backupsScreen) clicked(m *model, i int) tea.Cmd {
	m.tabbing, s.button = false, i
	return s.do(m, backupEnter)
}

// backUp makes a backup, and follows it.
func (s *backupsScreen) backUp(m *model, name string) tea.Cmd {
	name, err := backup.CleanName(name)
	if err != nil {
		m.popup.refused = sentence(m.explain(err)) + "."
		return nil
	}
	run, b := &opRun{kind: "backup", id: api.NewID(), name: name}, s.service
	return m.runOp(run, func(ctx context.Context) error {
		return b.CreateBackup(ctx, api.BackupRequest{ID: run.id, Name: name}, run.on)
	})
}

// runOp asks for a backup, a restore or a deletion, and follows it.
func (m *model) runOp(run *opRun, do func(context.Context) error) tea.Cmd {
	m.run, run.since = run, m.now()
	ask := m.operate(run.kind, run.id, func(ctx context.Context) (api.Killed, error) { return api.Killed{}, do(ctx) })
	return tea.Batch(ask, m.open(run))
}

// finish is for the end of the backup, restore or deletion that was asked for from here.
func (s *backupsScreen) finish(m *model, err error) tea.Cmd {
	run := m.run
	if run == nil {
		return nil
	}
	if offer, why := m.roomFor(err, "backup.no_space"); offer != nil {
		s.free, s.listed, s.why = offer, false, why
	} else if err == nil {
		s.free, s.listed = nil, false
	}
	if run.kind == "backup" {
		s.name = ""
		if err != nil {
			s.name = run.name
		}
	}
	say := m.ended(run, err)
	if m.screen != backupsTab {
		return say
	}
	return tea.Batch(say, s.reload(m))
}

// roomFor is the offer to make room that err makes, if it failed for lack of it, and why.
func (m *model) roomFor(err error, keys ...string) (*api.FreeOffer, string) {
	e, ok := errors.AsType[*api.Error](err)
	if !ok || e.Free == nil || len(e.Free.IDs) == 0 || len(e.Msgs) == 0 || !slices.Contains(keys, e.Msgs[0].Key) {
		return nil, ""
	}
	return e.Free, sentence(plain(m.p.M(e.Msgs[0])))
}

// ended is for the end of what was asked for from here, and says how it went if nobody
// sees it.
func (m *model) ended(run *opRun, err error) tea.Cmd {
	run.over, run.err = true, err
	if m.popupIs(run) {
		return nil
	}
	end := run.ending(m)
	if end.danger {
		m.note = note{id: m.note.id + 1, text: end.text, bad: true}
		return nil
	}
	return m.goodNamed(run.name, func(name string) string {
		run.name = name
		return run.ending(m).text
	})
}

// popupIs reports whether the pop-up is d.
func (m *model) popupIs(d dialog) bool { return m.popup != nil && m.popup.dialog == d }

// inService runs a request for the service in the background.
func (m *model) inService(do func(context.Context) tea.Msg) tea.Cmd {
	return m.inServiceFor(backupCall, do)
}

// inServiceFor is inService for a request that may take up to limit.
func (m *model) inServiceFor(limit time.Duration, do func(context.Context) tea.Msg) tea.Cmd {
	ctx := m.ctx
	return func() tea.Msg {
		call, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		return do(call)
	}
}

func (s *backupsScreen) keep(m *model, id string) tea.Cmd {
	b := s.service
	return m.inService(func(ctx context.Context) tea.Msg {
		info, err := b.KeepBackup(ctx, id)
		return keptMsg{id: id, info: info, err: err}
	})
}

func (s *backupsScreen) rename(m *model, ask *renameAsk, name string) tea.Cmd {
	b, id := s.service, ask.id
	return m.inService(func(ctx context.Context) tea.Msg {
		info, err := b.RenameBackup(ctx, id, name)
		return keptMsg{id: id, info: info, ask: ask, err: err}
	})
}

// gone is for a backup that another client has deleted: it is dropped, and the list is
// read again.
func (s *backupsScreen) gone(m *model, id string, err error) tea.Cmd {
	m.fail(err)
	s.drop(id)
	return s.reload(m)
}

func (s *backupsScreen) kept(m *model, msg keptMsg) tea.Cmd {
	asking := msg.ask != nil && m.popupIs(msg.ask)
	if asking {
		msg.ask.saving = false
	}
	switch {
	case notFound(msg.err):
		return s.gone(m, msg.id, msg.err)
	case msg.err != nil && asking:
		m.popup.refused = sentence(m.explain(msg.err)) + "."
		return nil
	case msg.err != nil:
		m.fail(msg.err)
		return nil
	}
	if asking {
		m.close()
	}
	if i := slices.IndexFunc(s.rows, func(b backup.Info) bool { return b.ID == msg.info.ID }); i >= 0 {
		s.count(s.rows[i], -1)
		s.rows[i] = msg.info
		s.count(msg.info, 1)
	}
	at := m.whenAt(msg.info.Created)
	return m.goodNamed(msg.info.Name, func(name string) string {
		switch {
		case msg.ask == nil:
			return m.p.T("tui.backups.kept", dated(at, name))
		case name == "":
			return m.p.T("tui.backups.unnamed", at)
		case !present.Permanent(msg.info):
			return m.p.T("tui.backups.renamed", at, name) + ". " + m.p.T("backup.name_temporary")
		}
		return m.p.T("tui.backups.renamed", at, name)
	})
}

func (s *backupsScreen) remove(m *model, id string) tea.Cmd {
	b := s.service
	return m.inService(func(ctx context.Context) tea.Msg { return deletedMsg{id, b.DeleteBackup(ctx, id)} })
}

func (s *backupsScreen) deleted(m *model, msg deletedMsg) tea.Cmd {
	switch {
	case notFound(msg.err):
		return s.gone(m, msg.id, msg.err)
	case msg.err != nil:
		m.fail(msg.err)
		return nil
	}
	info, ok := s.find(msg.id)
	if !ok {
		return nil
	}
	s.drop(msg.id)
	say := m.goodNamed(info.Name, func(name string) string {
		return m.p.T("tui.backups.deleted", dated(m.whenAt(info.Created), name))
	})
	if len(s.rows) == 0 && s.more && !s.asking {
		return tea.Batch(say, s.reload(m))
	}
	return say
}

// drop takes a backup out of the rows, and the focus goes to the one next to it.
func (s *backupsScreen) drop(id string) {
	info, ok := s.find(id)
	if !ok {
		return
	}
	order, i := s.index()
	s.rows = slices.DeleteFunc(s.rows, func(b backup.Info) bool { return b.ID == id })
	s.count(info, -1)
	if rest := slices.DeleteFunc(slices.Clone(order), func(b backup.Info) bool { return b.ID == id }); len(rest) > 0 {
		s.focus = rest[min(i, len(rest)-1)].ID
	} else {
		s.focus = ""
	}
}

// count adds n backups like b to the totals.
func (s *backupsScreen) count(b backup.Info, n int) {
	g := &s.list.Page.Totals.Temporary
	if present.Permanent(b) {
		g = &s.list.Page.Totals.Permanent
	}
	g.Count += n
	g.Bytes += int64(n) * b.Size
}

// makeRoom deletes what the offer says. then is the restore that waits for the room: what
// it is about is kept.
func (s *backupsScreen) makeRoom(m *model, offer *api.FreeOffer, then *planning) tea.Cmd {
	b := s.service
	var keep []string
	if then != nil && then.id != "" {
		keep = []string{then.id}
	}
	return m.inService(func(ctx context.Context) tea.Msg {
		return freedMsg{offer.Bytes, b.FreeBackups(ctx, offer.IDs, keep...), then}
	})
}

func (s *backupsScreen) freed(m *model, msg freedMsg) tea.Cmd {
	var say tea.Cmd
	switch {
	case msg.err == nil:
		say = m.good(m.p.T("tui.backups.freed", m.p.Bytes(int64(msg.bytes))))
		s.free, s.listed, m.updates.free = nil, false, nil
	case errors.Is(msg.err, api.ErrFreeChanged): // what was offered is not what there is
		m.fail(msg.err)
		s.free, s.listed, m.updates.free = nil, false, nil
	default:
		m.fail(msg.err)
		return nil
	}
	return tea.Batch(say, s.reload(m), msg.then.again(m))
}

// whenAt is the day and the hour of a backup.
func (m *model) whenAt(at time.Time) string {
	clock := at.Local().Format("15:04")
	switch m.daysAgo(at) {
	case 0:
		return m.p.T("tui.today") + " " + clock
	case 1:
		return m.p.T("tui.yesterday") + " " + clock
	}
	return m.when(at) + " " + clock
}

// named is how a backup is called: its name, if it has one, and when it was made.
func (m *model) named(i backup.Info) string { return present.Named(plain(i.Name), m.whenAt(i.Created)) }

// dated is a backup in what says how something ended: its name goes last, as it can be long.
func dated(date, name string) string {
	if name == "" {
		return date
	}
	return date + " · " + name
}

// namedIn is named in w cells: what is cut is the name.
func (m *model) namedIn(i backup.Info, w int) string {
	date := m.whenAt(i.Created)
	return present.Named(fit(plain(i.Name), w-width(" · "+date)), date)
}

// nameParas is the name of a backup in a pop-up that says its date.
func (m *model) nameParas(name string) []para {
	if name = plain(name); name == "" {
		return nil
	}
	return []para{{text: name, style: m.look.bold.Render, short: true, last: true}}
}

// idTime is when the backup with an ID was made, if the ID says it.
func idTime(id string) (time.Time, bool) {
	if !backup.ValidID(id) {
		return time.Time{}, false
	}
	at, err := time.Parse("20060102-150405", id[:15])
	return at, err == nil
}

// opRun is an operation that was asked for from here, of any of the kinds, and what is said
// of it.
type opRun struct {
	kind       string // backup, restore, delete, update, upgrade, mods, players or maintenance
	id         string
	since      time.Time
	name, date string      // of the backup that is made or restored; when it is made, the service says the date
	change     *gameChange // what an update or an upgrade was asked for
	mods       *modsAsk    // what changes to mods were asked for
	kick       bool        // of the players, somebody is disconnected and nothing else
	asked      int         // how many changes to the players
	closing    api.MaintenanceRequest
	// made is the step that says that it has ended, and warnings are what it warned of.
	// They are written while the call goes on, and read after the call has ended.
	made       i18n.Message
	did        []i18n.Message // each change to the players
	warnings   []i18n.Message
	over       bool
	err        error
	cancelling bool
	note       string
	noted      bool
}

// runWords are the keys of what each kind says when it is being done, when it fails and
// when it is cancelled.
var runWords = map[string]struct{ making, failed, cancelled string }{
	"backup":      {"tui.backups.making", "tui.backups.not_made", "tui.backups.cancelled"},
	"restore":     {"tui.restore.making", "tui.restore.not_done", "tui.restore.cancelled"},
	"delete":      {"tui.delete.making", "tui.delete.not_done", "tui.delete.cancelled"},
	"update":      {"tui.update.making", "tui.update.not_done", "tui.update.cancelled"},
	"upgrade":     {"tui.upgrade.making", "tui.upgrade.not_done", "tui.upgrade.cancelled"},
	"mods":        {"tui.mods.making", "tui.mods.not_done", "tui.mods.cancelled"},
	"players":     {"tui.state.players", "tui.players.not_done", "tui.players.cancelled"},
	"maintenance": {"tui.state.maintenance", "tui.maintenance.not_done", "tui.maintenance.cancelled"},
}

func (r *opRun) on(p api.Progress) {
	if strings.HasSuffix(p.Step.Key, ".done") || p.Step.Key == "mods.kept_off" || slices.Contains([]string{"maintenance.closed", "maintenance.opened"}, p.Step.Key) {
		r.made = p.Step
	}
	if r.kind == "players" && strings.HasPrefix(p.Step.Key, "players.") {
		r.did = append(r.did, p.Step)
	}
	if p.Warning.Key != "" {
		r.warnings = append(r.warnings, p.Warning)
	}
	if p.Warning.Key == "backup.name_lost" {
		r.name = ""
	}
}

func (r *opRun) next(*model) dialog { return r }

func (r *opRun) sheet(m *model) sheet {
	if r.over {
		if failed := r.notDone(); len(failed) > 1 {
			return r.failedSheet(m, failed)
		}
		e := r.ending(m)
		return endedSheet(m, &e)
	}
	s := sheet{id: r.kind + " " + r.id, title: m.p.T(runWords[r.kind].making), closes: m.p.T("tui.popup.hide")}
	hide := button{label: m.p.T("tui.button.hide"), press: func(m *model) tea.Cmd { m.close(); return nil }}
	s.buttons = []button{hide}
	if r.note != "" {
		s.text = append(s.text, m.notePara(r.note, r.noted))
	}
	s.text = append(s.text, para{})
	if !m.online() {
		s.text = append(s.text, para{text: sentence(m.explain(m.err))}, para{})
		return s
	}
	op := m.st.Operation
	if op == nil || op.ID != r.id { // the service has not said it yet, or has ended
		op = &api.Operation{Name: r.kind, Since: r.since}
	}
	s.text = append(s.text, m.paras(m.describe(op))...)
	s.text = append(s.text, para{})
	if op.Cancellable && !r.cancelling {
		s.buttons = append(s.buttons, button{label: m.p.T("tui.button.cancel"), loses: true, press: r.cancel})
	} else {
		s.foot = m.p.T("tui.follow.hidden")
	}
	return s
}

// ending is how it ended. Its text is the one of the note, if nobody is looking.
func (r *opRun) ending(m *model) ending {
	words := runWords[r.kind]
	if r.err != nil {
		if api.First(r.err).Key == "daemon.cancelled" {
			if r.kick {
				words.cancelled = "tui.players.kick_cancelled"
			}
			return r.warned(m, ending{title: m.p.T("tui.follow.cancelled"), text: m.p.T(words.cancelled)})
		}
		failed, err := words.failed, r.err
		if r.kind == "mods" && startFailed(err) {
			failed, err = "tui.mods.not_started", underTitle(err)
		}
		e := ending{title: m.p.T(failed), text: sentence(m.explain(err)) + ".", danger: true, stays: true}
		if r.kind == "players" {
			var why []string
			for _, msg := range api.Messages(err) {
				why = append(why, m.aboutPlayer(msg))
			}
			e.text = strings.Join(why, "; ")
		}
		if r.kind == "players" || r.kind == "maintenance" {
			e = r.warned(m, e)
		}
		return e
	}
	e := ending{title: m.p.T("tui.backups"), text: r.madeText(m)}
	switch r.kind {
	case "restore":
		e.title, e.text = m.p.T("cli.running"), m.p.T("tui.restore.done", dated(r.date, plain(r.name)))
	case "delete":
		e.title = m.p.T("tui.delete.done")
	case "update", "upgrade":
		e.title = m.p.T("tui.updates")
	case "mods":
		e.title = m.p.T("tui.mods")
	case "players":
		e.title = m.p.T("cli.players")
		if len(r.did) > 0 {
			e.text = r.didText(m)
		}
	case "maintenance":
		e.title = m.p.T("tui.maintenance")
	}
	return r.warned(m, e)
}

// warned adds to e what it was warned of: what it did, and what it could not do.
func (r *opRun) warned(m *model, e ending) ending {
	for _, w := range r.warnings {
		e.text = strings.TrimSuffix(e.text, ".") + ". " + m.aboutPlayer(w)
		e.stays = true
	}
	return e
}

// madeText says how it ended, as the service says it: for a backup, when it was made and
// how big it is.
func (r *opRun) madeText(m *model) string {
	if r.kind == "backup" && len(r.made.Args) == 3 {
		at, err := time.Parse(time.RFC3339, r.made.Args[1])
		size, ok := i18n.SizeOf(r.made.Args[2])
		if err == nil && ok {
			return m.p.T("tui.backups.made", m.whenAt(at), dated(m.p.Bytes(size), plain(r.name)))
		}
	}
	if r.kind != "backup" && r.made.Key != "" {
		return plain(m.p.M(r.made))
	}
	return m.p.T("tui.follow.done")
}

func (r *opRun) cancel(m *model) tea.Cmd {
	r.cancelling, r.note, r.noted = true, "", false
	return m.askCancel(r.id, func(err error) tea.Msg { return backupCancelMsg{r, err} })
}

// cancelled is for the answer to the request to cancel. If it went well, the end of the
// operation says so.
func (r *opRun) cancelled(m *model, err error) {
	if err != nil && !r.over {
		r.cancelling = false
		r.note, r.noted = m.cancelNote(err)
	}
}

// backupMenu is what can be done with a backup.
type backupMenu struct{ id string }

func (d backupMenu) next(m *model) dialog {
	if _, ok := m.backups.find(d.id); !ok {
		return nil
	}
	return d
}

func (d backupMenu) sheet(m *model) sheet {
	info, _ := m.backups.find(d.id)
	s := sheet{id: "backup " + d.id, title: m.p.T("tui.backups.title", m.whenAt(info.Created)), menu: true,
		text: append(m.nameParas(info.Name), para{text: m.backupFacts(info)}, para{}), buttons: []button{closing(m)}}
	s.buttons = append(s.buttons, button{label: m.p.T("tui.restore.menu"), press: func(m *model) tea.Cmd { return m.planRestore(d.id) }})
	if !present.Permanent(info) {
		s.buttons = append(s.buttons, button{label: m.p.T("tui.backups.keep"), press: func(m *model) tea.Cmd {
			m.close()
			return m.backups.keep(m, d.id)
		}})
	}
	s.buttons = append(s.buttons, button{label: m.p.T("tui.backups.rename"), press: func(m *model) tea.Cmd {
		return m.openText(&renameAsk{id: d.id}, info.Name)
	}})
	s.buttons = append(s.buttons, button{label: m.p.T("tui.backups.delete"), press: func(m *model) tea.Cmd {
		return m.open(deleteAsk{d.id})
	}})
	return s
}

// backupFacts is what is known of a backup, in a line.
func (m *model) backupFacts(i backup.Info) string {
	return strings.Join([]string{m.kindName(i.Kind), m.p.Bytes(i.Size), m.versionOf(i)}, " · ")
}

func (m *model) kindName(k backup.Kind) string {
	return plain(present.KindName(m.p, k))
}

// versionOf is the version of the game of a backup, and that it is not the one of the
// server, if so.
func (m *model) versionOf(i backup.Info) string {
	v := plain(i.GameVersion)
	if m.online() && i.GameVersion != m.st.GameVersion {
		return m.p.T("tui.backups.other", v)
	}
	return v
}

// refusal is why the text in the field of the pop-up is refused, if it is.
func (m *model) refusal() []para {
	if m.popup == nil || m.popup.refused == "" {
		return nil
	}
	return []para{{text: m.popup.refused, style: m.look.red.Render}}
}

// backupAsk asks for the name of a new backup, which it can do without.
type backupAsk struct{}

func (d backupAsk) next(*model) dialog { return d }

func (d backupAsk) sheet(m *model) sheet {
	s := sheet{id: "new backup", title: m.p.T("tui.backups.new_title"), text: []para{{text: m.p.T("tui.backups.new_name")}}, field: m.textFieldOf(1)}
	s.text = append(s.text, m.refusal()...)
	s.buttons = []button{
		{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
		{label: m.p.T("tui.backups.now"), press: func(m *model) tea.Cmd { return m.backups.backUp(m, s.field.typed) }},
	}
	return s
}

// renameAsk asks for the name of a backup. An empty one takes away the one that it has. It
// stays until the name is saved.
type renameAsk struct {
	id     string
	saving bool
}

func (d *renameAsk) next(m *model) dialog {
	if _, ok := m.backups.find(d.id); !ok {
		return nil
	}
	return d
}

func (d *renameAsk) sheet(m *model) sheet {
	info, _ := m.backups.find(d.id)
	s := sheet{id: "rename " + d.id, title: m.p.T("tui.backups.rename_title"), field: m.textFieldOf(1),
		text: []para{{text: m.p.T("tui.backups.rename_info", m.whenAt(info.Created)), last: true}}}
	if !present.Permanent(info) {
		s.text = append(s.text, para{text: m.p.T("backup.name_temporary") + ".", spare: true})
	}
	s.text = append(s.text, m.refusal()...)
	s.buttons = []button{
		{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
		{label: m.p.T("tui.button.save"), press: func(m *model) tea.Cmd { return d.save(m, s.field.typed) }},
	}
	return s
}

func (d *renameAsk) save(m *model, name string) tea.Cmd {
	if d.saving {
		return nil
	}
	name, err := backup.CleanName(name)
	if err != nil {
		m.popup.refused = sentence(m.explain(err)) + "."
		return nil
	}
	d.saving, m.popup.refused = true, ""
	return m.backups.rename(m, d, name)
}

// deleteAsk asks before a backup is deleted. It is not red: it does not act on the server.
type deleteAsk struct{ id string }

func (d deleteAsk) next(m *model) dialog {
	if _, ok := m.backups.find(d.id); !ok {
		return nil
	}
	return d
}

func (d deleteAsk) sheet(m *model) sheet {
	info, _ := m.backups.find(d.id)
	return sheet{
		id: "delete " + d.id, title: m.p.T("tui.backups.delete_title"),
		text: append(m.nameParas(info.Name), para{text: m.p.T("tui.backups.delete_info", m.whenAt(info.Created), m.p.Bytes(info.Size))}, para{}),
		buttons: []button{
			{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
			{label: m.p.T("tui.backups.delete_yes"), loses: true, press: func(m *model) tea.Cmd {
				m.close()
				return m.backups.remove(m, d.id)
			}},
		},
	}
}

// freeAsk asks before the old backups that would make room are deleted. then is what
// waits for the room, if anything does: it asks again once there is.
type freeAsk struct {
	offer *api.FreeOffer
	then  *planning
}

func (d freeAsk) next(*model) dialog { return d }

// freeListed is how many of the backups that go are named, and freeFew, where there is
// little room.
const freeListed, freeFew = 6, 3

func (d freeAsk) sheet(m *model) sheet {
	offer := d.offer
	s := sheet{id: "free " + strings.Join(offer.IDs, ","), title: m.p.T("tui.backups.free_title")}
	s.text = []para{
		{text: m.count("tui.backups.old", len(offer.IDs))},
		{text: m.p.T("tui.backups.free_info", m.p.Bytes(int64(offer.Bytes)))},
		{},
	}
	for i, id := range offer.IDs[:min(len(offer.IDs), freeListed)] {
		if at, ok := idTime(id); ok {
			date, name := m.whenAt(at.Local()), plain(offer.Names[id])
			row := para{mark: "·", text: date, spare: i >= freeFew}
			if name != "" {
				row.text, row.tail = name, " · "+date
			}
			s.text = append(s.text, row)
		}
	}
	more := func(listed int) para {
		return para{text: m.p.T("tui.backups.free_more", strconv.Itoa(len(offer.IDs)-listed)), style: m.look.dim.Render, spare: listed == freeListed, instead: listed == freeFew}
	}
	if len(offer.IDs) > freeListed {
		s.text = append(s.text, more(freeListed))
	}
	if len(offer.IDs) > freeFew {
		s.text = append(s.text, more(freeFew))
	}
	s.text = append(s.text, para{})
	s.buttons = []button{
		{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
		{label: m.p.T("tui.backups.delete_yes"), loses: true, press: func(m *model) tea.Cmd {
			m.close()
			return m.backups.makeRoom(m, d.offer, d.then)
		}},
	}
	return s
}

// hints are the keys of the bar: the one for the focus first, then Esc, the keys of the
// tab, the server, and how to leave.
func (s *backupsScreen) hints(m *model) []hint {
	server, quitting := everywhereKeys.hint(openMenu, m.p.T("tui.server")), alwaysKeys.hint(quit, m.p.T("tui.quit"))
	mouse := everywhereKeys.hint(toggleMouse, m.mouseLabel())
	tabs := hint{key: m.tabSpan(backupsKeys), label: m.p.T("tui.tabs"), do: goToTabs}
	if !m.online() || !s.loaded {
		return []hint{tabs, mouse, server, quitting}
	}
	buttons := s.buttons(m)
	var hints []hint
	switch {
	case s.button > 0 && s.button <= len(buttons):
		hints = append(hints, backupsKeys.hint(backupEnter, buttons[s.button-1].label).kept())
	case len(s.rows) > 0:
		hints = append(hints, backupsKeys.hint(backupEnter, m.p.T("tui.popup.open")).kept())
	}
	hints = append(hints, m.escapeHint()...)
	if len(buttons) > 0 && s.button == 0 {
		hints = append(hints, backupsKeys.hint(backupsZone, buttons[0].label).kept())
	}
	if len(buttons) > 1 && s.button > 0 {
		hints = append(hints, hint{key: backupsKeys.pair(backupLeft, backupRight), label: m.p.T("tui.popup.choose"), do: backupRight, keep: true})
	}
	if len(s.rows) > 0 {
		hints = append(hints, hint{key: backupsKeys.pair(backupUp, backupDown), label: m.p.T("tui.move"), do: backupDown, keep: true})
	}
	return append(hints, tabs, mouse, server, quitting)
}

// view shows the backups in their groups, and as many as fit around the focus.
func (s *backupsScreen) view(m *model, w, h int) (title string, b block) {
	title = m.p.T("tui.backups")
	switch {
	case !m.online():
		return title, m.problem(w)
	case !s.loaded && s.err != nil:
		m.marked(&b, m.look.red.Render("✗"), m.explain(s.err), w)
		return title, b
	case !s.loaded:
		b.add(m.look.dim.Render(m.p.T("tui.loading")))
		return title, b
	}
	title += " · " + plain(s.list.Dir)
	foot := s.foot(m, w)
	line := m.height >= roomy
	room := h - len(foot.rows)
	if line {
		room--
	}
	top, schedule := s.above(m, w), s.schedule(m, w)
	if room-len(top.rows) < 4 { // the backups matter more than the line under them
		schedule = ""
	}
	listRows := room - len(top.rows)
	if schedule != "" {
		listRows--
	}
	if listRows < 3 {
		top.crop(max(0, room-3-btoi(schedule != "")))
		listRows = room - len(top.rows) - btoi(schedule != "")
	}
	s.page = max(1, listRows-2)
	b.place(top, 0)
	if listRows > 0 {
		b.place(m.scroll(s.lines(m, w), listRows, &s.scroll, true), 0)
	}
	if schedule != "" {
		b.add(m.look.dim.Render(schedule))
	}
	for len(b.rows) < h-len(foot.rows)-btoi(line) { // the buttons at the foot of the box
		b.add("")
	}
	if line {
		b.add(separator)
	}
	b.place(foot, 0)
	return title, b
}

func btoi(ok bool) int {
	if ok {
		return 1
	}
	return 0
}

// above is what is over the backups: why one cannot be made.
func (s *backupsScreen) above(m *model, w int) (b block) {
	said := ""
	if s.free != nil {
		said = s.why
		m.marked(&b, m.look.red.Render("✗"), s.why, w)
	}
	if s.err != nil { // the page that was asked for last
		m.marked(&b, m.look.red.Render("✗"), sentence(m.explain(s.err)), w)
	}
	for _, p := range s.list.Problem {
		if text := sentence(plain(m.p.M(p))); text != said {
			m.marked(&b, m.look.yellow.Render("!"), text, w)
		}
	}
	return b
}

// schedule is how often they are made, and when is the next one.
func (s *backupsScreen) schedule(m *model, w int) string {
	return fit(present.Schedule(m.p, s.list, m.now()), w)
}

// foot is the row of buttons, one under another where they do not fit.
func (s *backupsScreen) foot(m *model, w int) block {
	buttons := s.buttons(m)
	s.button = min(s.button, len(buttons))
	return m.tabButtonRow(buttons, s.button, backupButton, w)
}

// tabButtonRow draws the buttons of a tab, one under another where they do not fit. focus is
// the one with the focus, from 1, and a click on one does do with its number.
func (m *model) tabButtonRow(buttons []tabButton, focus int, do action, w int) (b block) {
	row, x := "", 0
	flush := func() {
		if row != "" {
			b.add(strings.TrimRight(row, " "))
		}
		row, x = "", 0
	}
	for i, it := range buttons {
		focused := focus == i+1 && !m.tabbing && m.popup == nil
		text := "  " + it.label + "  "
		if focused && m.look.plainButtons {
			text = "[ " + it.label + " ]"
		}
		if x > 0 && x+2+width(text) > w {
			flush()
		}
		if x > 0 {
			row, x = row+"  ", x+2
		}
		b.zones = append(b.zones, zone{x0: x, y: len(b.rows), text: text, do: do, button: i + 1})
		if focused {
			b.cursor = underline(x+2, len(b.rows))
		}
		row += m.look.button(focused, false).Render(text)
		x += width(text)
	}
	flush()
	return b
}

// column widths of the rows.
type backupColumns struct{ when, date, kind, size, version, state int }

// lines are the groups with their rows.
func (s *backupsScreen) lines(m *model, w int) (b block) {
	order := s.order()
	if len(order) == 0 && s.list.Page.Totals == (backup.Totals{}) {
		b.add(m.look.dim.Render(fit(m.p.T("tui.backups.none"), w)))
		return b
	}
	var c backupColumns
	for _, i := range order {
		c.when = max(c.when, width(m.named(i)))
		c.date = max(c.date, width(m.whenAt(i.Created)))
		c.kind = max(c.kind, width(m.kindName(i.Kind)))
		c.size = max(c.size, width(m.p.Bytes(i.Size)))
		c.version = max(c.version, width(m.versionOf(i)))
		c.state = max(c.state, width(m.stateOf(i, false)))
	}
	t := s.list.Page.Totals
	n := 0 // the position in order, which is what a click says
	for _, g := range []struct {
		name, note string
		totals     backup.Group
		kept       bool
	}{
		{"tui.backups.temporary", "tui.backups.temporary_note", t.Temporary, false},
		{"tui.backups.permanent", "tui.backups.permanent_note", t.Permanent, true},
	} {
		if g.totals.Count == 0 && !slices.ContainsFunc(order, func(i backup.Info) bool { return present.Permanent(i) == g.kept }) {
			continue
		}
		head := m.look.bold.Render(m.p.T(g.name)) + m.look.dim.Render("  "+m.p.T(g.note)+" · "+m.p.Bytes(g.totals.Bytes))
		b.add(fit(head, w))
		for _, i := range order {
			if present.Permanent(i) != g.kept {
				continue
			}
			s.row(m, &b, n, i, c, w)
			n++
		}
	}
	return b
}

// stateOf is whether a backup was copied as it was.
func (m *model) stateOf(i backup.Info, short bool) string {
	text := m.p.T("tui.backups.verified")
	if len(i.Unsteady) > 0 {
		text = m.p.T("tui.backups.changed")
	}
	if short {
		return string([]rune(text)[:1])
	}
	return text
}

// nameShown is how much of the names is seen, if they have it, before the version and the
// size go, which the menu of the backup says too.
const nameShown = 12

// row adds a backup. Where there is no room, the type goes first, and then the words
// of whether it is verified: their marks stay. Then the names are cut, never the dates.
func (s *backupsScreen) row(m *model, b *block, n int, i backup.Info, c backupColumns, w int) {
	focused := i.ID == s.focus && s.button == 0 && !m.tabbing && m.popup == nil
	state, other := m.look.green, m.versionOf(i) != plain(i.GameVersion)
	if len(i.Unsteady) > 0 {
		state = m.look.yellow
	}
	version := pad(m.versionOf(i), c.version)
	if other {
		version = m.look.yellow.Render(version)
	}
	mark, after := "  ", "  "
	if focused { // without colours the brackets say where the focus is
		mark = m.look.cyan.Render("▸") + " "
		if m.look.plainButtons {
			mark, after = "▸[", "] "
		}
	}
	size := strings.Repeat(" ", c.size-width(m.p.Bytes(i.Size))) + m.p.Bytes(i.Size)
	full := func(room int, parts ...string) string {
		when := pad(m.namedIn(i, room), room)
		if focused {
			when = m.look.bold.Render(when)
		}
		return mark + when + after + strings.Join(parts, "  ")
	}
	kind, word, sign := pad(m.kindName(i.Kind), c.kind), state.Render(m.stateOf(i, false)), state.Render(m.stateOf(i, true))
	line := full(c.when, kind, size, version, word)
	for _, less := range [][]string{{size, version, word}, {size, version, sign}} {
		if width(line) > w {
			line = full(c.when, less...)
		}
	}
	if width(line) > w && c.when > c.date { // the names are cut
		names := min(c.when, c.date+width(" · ")+nameShown)
		for _, less := range [][]string{{size, version, sign}, {size, sign}, {sign}} {
			room := w - width(full(0, less...))
			if line = full(min(c.when, room), less...); room >= names {
				break
			}
		}
	}
	line = fit(line, w)
	y := len(b.rows)
	b.add(line)
	b.zones = append(b.zones, zone{x0: 0, y: y, text: strings.TrimRight(ansi.Strip(line), " "), do: pickBackup, button: n})
	if focused {
		b.cursor = underline(2, y)
	}
}
