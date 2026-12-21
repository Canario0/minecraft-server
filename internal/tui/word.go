package tui

import (
	"context"
	"errors"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/present"
)

// wordField is a line in a pop-up where the person types want before its dangerous
// button acts (D12). What is typed is kept by the pop-up.
type wordField struct {
	want  string
	typed string
}

// fieldOf is the field of the open pop-up for want, with what has been typed in it.
func (m *model) fieldOf(want string) *wordField {
	f := &wordField{want: want}
	if m.popup != nil {
		f.typed = m.popup.word
	}
	return f
}

// prompt asks for the word, or says that it is wrong if the red button was pressed first.
func (m *model) prompt(f *wordField) para {
	if m.popup != nil && m.popup.wrong {
		return para{text: m.p.T("tui.word.first", plain(f.want)), style: m.look.red.Render}
	}
	return para{text: m.p.T("tui.word.type", plain(f.want))}
}

// fieldRow draws the field: between brackets, so that it is seen without colour.
func (m *model) fieldRow(f *wordField, w int) (b block) {
	size := min(max(width(f.want), 8), w-4)
	text := []rune(f.typed)
	text = text[max(0, len(text)-size):]
	row := "[ " + pad(string(text), size) + " ]"
	if focused := m.popup.focus == onField; focused {
		row = m.look.bold.Render(row)
		if m.popup.all {
			row = lipgloss.StyleRanges(row, lipgloss.NewRange(2, 2+width(string(text)), m.look.bold.Reverse(true)))
		}
		b.cursor = tea.NewCursor(2+width(string(text)), 0)
		b.cursor.Shape = tea.CursorBar
	}
	b.add(row)
	return b
}

// spared marks the rows of who as what can be left out where there is no room: the field
// and the buttons matter more.
func spared(rows []para) []para {
	for i := range rows {
		rows[i].spare = true
	}
	return rows
}

// inWords is a time in words, as in "5 h 12 min".
func (m *model) inWords(d time.Duration) string {
	text := present.Duration(d, " ")
	if short, ok := strings.CutSuffix(text, " m"); ok {
		return short + " " + m.p.T("tui.minutes")
	}
	return text
}

// planning asks the service what restoring a backup, deleting the server, updating it or
// changing its version would do, and becomes the window that asks for it, or the one that
// says why it cannot be done.
type planning struct {
	id     string      // of the backup to restore; empty for the deletion of the server
	change *gameChange // an update or a change of version instead, if not nil
	first  bool        // the backup before a restore is chosen already
	then   dialog

	changed bool // what was agreed to is not what it would do any more
}

type plannedMsg struct {
	p       *planning
	restore api.RestorePlan
	remove  api.DeletePlan
	change  api.ChangePlan
	err     error
}

func (m *model) planRestore(id string) tea.Cmd { return m.plan(&planning{id: id}) }
func (m *model) planDelete() tea.Cmd           { return m.plan(&planning{}) }

func (m *model) plan(p *planning) tea.Cmd { return tea.Batch(m.open(p), p.ask(m)) }

// again asks for the plan once more, if nothing else is open: room has been made.
func (p *planning) again(m *model) tea.Cmd {
	if p == nil || m.popup != nil {
		return nil
	}
	return m.plan(&planning{id: p.id, change: p.change, first: p.first})
}

func (p *planning) ask(m *model) tea.Cmd {
	b, limit := m.b, backupCall
	if p.change != nil {
		limit = changeCall
	}
	return m.inServiceFor(limit, func(ctx context.Context) tea.Msg {
		if c := p.change; c != nil {
			plan, err := c.ask(ctx, b)
			return plannedMsg{p: p, change: plan, err: err}
		}
		if p.id == "" {
			plan, err := b.DeletePlan(ctx)
			return plannedMsg{p: p, remove: plan, err: err}
		}
		plan, err := b.RestorePlan(ctx, p.id)
		return plannedMsg{p: p, restore: plan, err: err}
	})
}

func (p *planning) got(m *model, msg plannedMsg) {
	if p.change != nil {
		p.gotChange(m, msg)
		return
	}
	var problems []i18n.Message
	var free *api.FreeOffer
	title, plan := m.p.T("tui.delete.title"), dialog(&deleteDialog{plan: msg.remove})
	if p.id != "" {
		title, plan = m.p.T("tui.restore.title", m.whenAt(msg.restore.Backup.Created)), &restoreDialog{plan: msg.restore, first: p.first && msg.restore.NoBackup != nil}
	}
	switch {
	case msg.err != nil:
		problems = api.Messages(msg.err)
		if e, ok := errors.AsType[*api.Error](msg.err); ok {
			free = e.Free
		}
	case p.id != "":
		without := msg.restore.Of(false)
		problems, free = without.Problems, without.Free
	default:
		problems, free = msg.remove.Problems, msg.remove.Free
	}
	p.then = plan
	if len(problems) > 0 {
		p.then = &blocked{title: title, problems: problems, free: free, again: p}
	}
}

func (p *planning) next(*model) dialog {
	if p.then != nil {
		return p.then
	}
	return p
}

func (p *planning) sheet(m *model) sheet {
	title := m.p.T("tui.delete.menu")
	switch {
	case p.change != nil:
		title = p.change.title(m)
	case p.id != "":
		title = m.p.T("tui.restore.menu")
	}
	return sheet{id: "planning", title: title, text: []para{{text: m.p.T("tui.word.checking"), style: m.look.dim.Render}, {}}, buttons: []button{closing(m)}}
}

// blocked says why a restore, a deletion, an update or a change of version cannot be done
// now, and offers to make room if that would do.
type blocked struct {
	title    string
	problems []i18n.Message
	free     *api.FreeOffer
	again    *planning
}

func (d *blocked) next(*model) dialog { return d }

func (d *blocked) sheet(m *model) sheet {
	s := sheet{id: "blocked " + d.title, title: d.title, buttons: []button{closing(m)}}
	s.refused(m, d.problems)
	s.text = append(s.text, para{})
	s.offer(m, d.free, d.again)
	return s
}

// offer adds the button that makes room, if old backups would do; then waits for the room.
func (s *sheet) offer(m *model, free *api.FreeOffer, then *planning) {
	if free != nil && len(free.IDs) > 0 {
		s.buttons = append(s.buttons, button{label: m.p.T("tui.backups.free"), press: func(m *model) tea.Cmd {
			return m.open(freeAsk{offer: free, then: then})
		}})
	}
}

// refused adds why something cannot be done.
func (s *sheet) refused(m *model, problems []i18n.Message) {
	for _, p := range problems {
		s.text = append(s.text, para{mark: m.look.red.Render("✗"), text: sentence(plain(m.p.M(p)))})
	}
}

// unsaved says which servers set aside go too, that no backup has. It is never left out.
func (m *model) unsaved(all []api.SetAside) (rows []para) {
	if len(all) == 0 {
		return nil
	}
	rows = append(rows, para{text: m.p.T("backup.unsaved_lost"), style: m.look.red.Render})
	for _, s := range all {
		text := plain(s.Dir)
		if !s.At.IsZero() {
			text += " (" + m.whenAt(s.At) + ")"
		}
		rows = append(rows, para{mark: "·", text: text})
	}
	return rows
}

// restoreDialog asks before a backup is restored. Another version of the game has to be
// typed: the game never changes version without somebody asking for it. The backup of what
// there is now is a choice, which first says.
type restoreDialog struct {
	plan  api.RestorePlan
	first bool
}

func (d *restoreDialog) next(*model) dialog { return d }

func (d *restoreDialog) sheet(m *model) sheet {
	info := d.plan.Backup
	s := sheet{title: m.p.T("tui.restore.title", m.whenAt(info.Created))}
	cancel := button{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }}
	box := para{box: &boxField{label: m.p.T("tui.restore.first"), marked: d.first, toggle: func() { d.first = !d.first }}}
	if p := d.plan.Of(d.first); len(p.Problems) > 0 { // only with the backup first: without it, there is no dialog
		s.id, s.buttons = "restore refused\x00"+info.ID, []button{cancel}
		s.text = append(s.text, box)
		s.refused(m, p.Problems)
		s.text = append(s.text, para{})
		s.offer(m, p.Free, &planning{id: info.ID, first: true})
		return s
	}
	s.danger, s.players = true, true
	s.text = append(m.unsaved(d.plan.Unsaved), para{text: m.p.T("tui.restore.loses", m.inWords(m.now().Sub(info.Created))), spare: true})
	known := ""
	if d.plan.Current != nil {
		var who []para
		who, known = m.whoLeaves()
		s.text = append(s.text, spared(who)...)
	}
	if d.plan.NoBackup != nil {
		if d.first {
			s.text = append(s.text, para{text: m.p.T("tui.restore.before"), spare: true})
		} else {
			s.text = append(s.text, para{text: m.p.T("tui.restore.now_lost")})
		}
		s.text = append(s.text, box)
	}
	s.id = strings.Join([]string{"restore", info.ID, known}, "\x00")
	s.text = append(s.text, para{})
	if want := d.plan.Confirm; want != "" {
		s.field = m.fieldOf(want)
		s.text = append(s.text, para{text: m.p.T("tui.restore.version", plain(want)), last: true}, m.prompt(s.field))
	}
	s.buttons = []button{cancel,
		{label: m.p.T("tui.restore.yes"), danger: true, press: func(m *model) tea.Cmd { return m.restore(d.plan, d.first) }},
	}
	return s
}

func (m *model) restore(plan api.RestorePlan, first bool) tea.Cmd {
	run, b := &opRun{kind: "restore", id: api.NewID(), result: m.whenAt(plan.Backup.Created)}, m.b
	req := api.RestoreRequest{ID: run.id, Backup: plan.Backup.ID, Confirm: plan.Confirm, NoBackup: !first}
	return m.runOp(run, func(ctx context.Context) error { return b.Restore(ctx, req, run.on) })
}

// deleteDialog asks before the server is deleted: its word is the one of the language of
// the interface, which the service takes as well as the other.
type deleteDialog struct{ plan api.DeletePlan }

func (d *deleteDialog) next(*model) dialog { return d }

func (d *deleteDialog) sheet(m *model) sheet {
	who, known := m.whoLeaves()
	s := sheet{id: "delete server\x00" + known, title: m.p.T("tui.delete.title"), danger: true, players: true, field: m.fieldOf(m.p.T("delete.word"))}
	s.text = append([]para{{text: m.p.T("tui.delete.info", plain(d.plan.Backups), plain(d.plan.Dir))}}, m.unsaved(d.plan.Unsaved)...)
	s.text = append(s.text, para{text: m.p.T("tui.delete.after"), spare: true})
	s.text = append(s.text, spared(who)...)
	s.text = append(s.text, para{}, m.prompt(s.field))
	s.buttons = []button{
		{label: m.p.T("tui.button.cancel"), press: func(m *model) tea.Cmd { m.close(); return nil }},
		{label: m.p.T("tui.delete.yes"), danger: true, press: func(m *model) tea.Cmd { return m.deleteServer(s.field.want) }},
	}
	return s
}

func (m *model) deleteServer(word string) tea.Cmd {
	run, b := &opRun{kind: "delete", id: api.NewID()}, m.b
	req := api.DeleteRequest{ID: run.id, Confirm: word}
	return m.runOp(run, func(ctx context.Context) error { return b.DeleteServer(ctx, req, run.on) })
}
