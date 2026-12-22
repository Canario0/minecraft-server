// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// progress tells how a stop or a restart goes, whoever asked for it. It goes on while its
// pop-up is hidden.
type progress struct {
	name string    // stop or restart
	id   string    // of the operation; empty if there is none, as when somebody types stop in the game
	run  time.Time // when the Minecraft that stops was launched
	mine bool      // this interface asked for it, so it gets the answer
	by   string    // who did, if it was not here
	// since is when it was asked for, or a bit before. An older event is of another one.
	since time.Time

	began      bool // the service has shown it, or has answered
	warned     bool // the players have been told
	cancelling bool // asked, without an answer yet; likewise
	forcing    bool
	forced     string // what a force did, as the service says it: see api.Killed.Outcome
	note       string // something that the person has to know
	noted      bool   // that is about a failure
	// What the service said before that poll does not count: it is from before an answer.
	poll int
	end  *ending
	told bool // the person has seen it
}

// ending is how it ended.
type ending struct {
	title, text string
	danger      bool
	stays       bool // until the person closes it: it is not what was expected
}

type cancelMsg struct {
	f   *progress
	err error
}

const cancelLimit = 5 * time.Second // to answer to a cancellation

// newProgress follows what is being done now.
func newProgress(m *model) *progress {
	f := &progress{name: "stop"}
	f.take(m)
	return f
}

// take goes on with the operation in progress, or with the stop that has none.
func (f *progress) take(m *model) {
	*f = progress{name: f.name, run: m.st.Started, since: m.now(), began: true, note: f.note, poll: f.poll}
	if op := m.stopping(); op != nil {
		f.name, f.id, f.since = op.Name, op.ID, op.Since
		if f.mine = m.asked[op.ID]; !f.mine {
			f.by = plain(op.User)
		}
	}
}

// openFollow shows the pop-up of what is being done.
func (m *model) openFollow() tea.Cmd {
	if m.following == nil || m.following.end != nil {
		m.following = newProgress(m)
	}
	return m.open(m.following)
}

// request asks for a stop or a restart of the Minecraft launched at run, and follows it.
func (m *model) request(name string, run time.Time) tea.Cmd {
	f := &progress{name: name, id: api.NewID(), run: run, mine: true, since: m.now()}
	m.following = f
	m.asked[f.id] = true
	o := api.StopOptions{ID: f.id, Started: run}
	do := m.server.Stop
	if name == "restart" {
		do = m.server.Restart
	}
	ask := m.operate(name, f.id, func(ctx context.Context) (api.Killed, error) { return api.Killed{}, do(ctx, o) })
	return tea.Batch(ask, m.open(f))
}

// followed looks at what is being followed after a change. If nobody is looking when it
// ends, there is a note.
func (m *model) followed() (say tea.Cmd) {
	f := m.following
	if f == nil {
		return nil
	}
	if f.end == nil && m.online() {
		f.look(m)
	}
	switch {
	case f.end == nil:
	case m.showing(f):
		f.told = true
	default:
		m.following = nil
		if !f.told && f.mine {
			say = m.noteEnding(f.end)
		}
	}
	return say
}

func (m *model) noteEnding(e *ending) tea.Cmd {
	text := strings.TrimSuffix(e.title+". "+e.text, ". ")
	if e.danger {
		m.note = note{id: m.note.id + 1, text: text, bad: true}
		return nil
	}
	return m.good(text)
}

// showing reports whether the person sees the pop-up of f.
func (m *model) showing(f *progress) bool {
	if m.popup == nil || f == nil {
		return false
	}
	shown, ok := m.popup.dialog.(*progress)
	return ok && shown == f
}

func (f *progress) look(m *model) {
	if m.looked < f.poll || f.forcing { // the answer tells more
		return
	}
	op := m.st.Operation
	switch other := m.stopping(); {
	case op != nil && op.ID == f.id:
		f.began = true
		f.warned = f.warned || op.Step == api.StepWarning
		return
	case f.mine && !f.began: // what the service does is still from before
		return
	case other != nil && f.forced == "": // it has taken the place of this one
		// After a force, what it did is the end of this, also if a restart is between its
		// halves: it finds no Java and launches none.
		f.take(m)
		if !f.mine && f.by != "" {
			f.note, f.by = m.p.T("tui.follow.now_"+f.name, f.by), ""
		}
		return
	case m.waiting(f.id), m.phase() == supervisor.Stopping, m.phase() == supervisor.Starting:
		return
	}
	f.end = f.outcome(m)
}

// outcome is how it ended if nobody has said it: the status does.
func (f *progress) outcome(m *model) *ending {
	same := m.st.Started.Equal(f.run)
	switch m.phase() {
	case supervisor.Running:
		if !same && f.name == "restart" {
			return f.done(m)
		}
		if !same {
			return &ending{title: m.p.T("cli.running"), text: m.p.T("tui.follow.again"), stays: true}
		}
		for _, e := range m.st.History {
			if e.Action == "cancel" && e.At.After(f.since) {
				text := m.event(e) + ". " + m.p.T("tui.follow.goes_on")
				return &ending{title: m.p.T("tui.follow.cancelled"), text: text, stays: true}
			}
		}
		return &ending{title: m.p.T("tui.follow.failed_" + f.name), text: m.p.T("tui.follow.goes_on"), stays: true}
	case supervisor.Stopped:
		if f.name == "stop" && m.st.Reason.Key == "" {
			return f.done(m)
		}
	}
	e := &ending{title: m.p.T("cli.stopped"), text: f.note, stays: true}
	if f.name == "restart" {
		e.title, e.danger = m.p.T("tui.follow.not_started"), true
	}
	if m.st.Reason.Key != "" {
		e.text = sentence(plain(m.p.M(m.st.Reason)))
	} else if h := m.st.History; e.text == "" && len(h) > 0 {
		e.text = m.event(h[0]) + "."
	}
	return e
}

// done is for when it has gone well.
func (f *progress) done(m *model) *ending {
	e := &ending{title: m.p.T("cli.stopped")}
	if f.name == "restart" {
		e.title = m.p.T("cli.running")
	}
	switch f.forced {
	case api.Forced:
		e.text = m.p.T("cli.forced") + "."
	case api.Ended:
		e.text = m.p.T("cli.not_forced") + "."
	case api.Unseen:
		e.text, e.stays = m.p.T("cli.force_unseen")+".", true
	case api.Crashed:
		e.text, e.stays = m.p.T("cli.force_crashed")+".", true
		if f.name != "restart" { // a restart goes on
			e.text += " " + m.p.T("cli.stays_stopped") + "."
		}
	}
	return e
}

// answered is for the answer to the request, which can come long before the end.
func (f *progress) answered(m *model, err error) {
	if f.end != nil {
		return
	}
	f.began, f.poll = true, m.polls+1
	if err == nil {
		f.end = f.done(m)
		return
	}
	switch msg := api.First(err); msg.Key {
	case "supervisor.stop_timeout", "daemon.restart_late", "api.interrupted": // the status says how it goes
	case "daemon.cancelled":
		if f.cancelling {
			f.end = f.cancelled(m)
		} else {
			f.end = &ending{title: m.p.T("tui.follow.cancelled"), text: m.explain(err) + ".", stays: true}
		}
	case "daemon.replaced": // by what there is now, or by what there has been
		f.note = m.explain(err) + "." // it begins with a name
	case "daemon.busy_stop", "daemon.busy_restart":
		f.note = m.p.T("tui.overtaken")
	case "daemon.already_stopped":
		f.end = &ending{title: m.p.T("daemon.already_stopped")}
	default:
		f.end = &ending{title: m.p.T("tui.follow.failed_" + f.name), text: sentence(m.explain(err)), danger: true, stays: true}
	}
}

func (f *progress) cancelled(m *model) *ending {
	return &ending{title: m.p.T("tui.follow.cancelled"), text: m.p.T("tui.follow.goes_on")}
}

func (f *progress) cancel(m *model) tea.Cmd {
	f.cancelling, f.note, f.noted = true, "", false
	return m.askCancel(f.id, func(err error) tea.Msg { return cancelMsg{f, err} })
}

// askCancel asks the service to cancel an operation, and turns the answer into a message.
func (m *model) askCancel(id string, answer func(error) tea.Msg) tea.Cmd {
	ctx, b := m.ctx, m.server
	return func() tea.Msg {
		call, stop := context.WithTimeout(ctx, cancelLimit)
		defer stop()
		return answer(b.Cancel(call, id))
	}
}

// cancelNote says what is known after a request to cancel that did not go well. Nothing
// is said if the operation has just ended.
func (m *model) cancelNote(err error) (text string, bad bool) {
	switch {
	case errors.Is(err, api.ErrOtherOperation):
		return "", false
	case errors.Is(err, api.ErrTooLate):
		return m.p.T("tui.follow.too_late"), false
	}
	return m.p.T("tui.follow.unknown"), true
}

func (m *model) gotCancel(msg cancelMsg) tea.Cmd {
	f := msg.f
	if f.end == nil {
		if msg.err == nil {
			f.end = f.cancelled(m)
		} else {
			f.note, f.noted = m.cancelNote(msg.err)
		}
	}
	f.cancelling, f.poll = false, m.polls+1
	return m.poll()
}

// force ends the Minecraft that does not finish. restart is the restart that goes on then,
// or empty.
func (f *progress) force(m *model, restart string) tea.Cmd {
	f.forcing, f.note, f.noted = true, "", false
	o := api.KillOptions{Started: m.st.Started, Restart: restart}
	return m.operate("kill", "", func(ctx context.Context) (api.Killed, error) { return m.server.Kill(ctx, o) })
}

// killed is for the answer to a force.
func (f *progress) killed(m *model, k api.Killed, err error) {
	f.forcing, f.poll = false, m.polls+1
	if err == nil {
		f.forced = surest(f.forced, k.Outcome)
		if f.forced == api.Unseen { // Java may not end, and the person has to know it now
			f.note = m.p.T("cli.force_unseen") + "."
		}
		return
	}
	switch api.First(err).Key {
	case "supervisor.not_running", "daemon.other_run", "daemon.force_restart": // it has ended by itself, and the status says so
	default:
		f.note, f.noted = sentence(m.explain(err)), true
	}
}

// surest is what two forces of one stop did together: if one forced it, it was forced;
// if not, and one found that it had crashed, it had; if not, and one was not seen, it is
// not known.
func surest(a, b string) string {
	for _, o := range []string{api.Forced, api.Crashed, api.Unseen, api.Ended} {
		if a == o || b == o {
			return o
		}
	}
	return ""
}

func (f *progress) next(*model) dialog { return f }

func (f *progress) sheet(m *model) sheet {
	s := sheet{id: "follow " + f.id, title: m.p.T("tui.follow." + f.name), closes: m.p.T("tui.popup.hide")}
	hide := button{label: m.p.T("tui.button.hide"), press: func(m *model) tea.Cmd { m.close(); return nil }}
	if f.end != nil {
		return f.ended(m)
	}
	if f.note != "" {
		s.text = append(s.text, m.notePara(f.note, f.noted))
	}
	if f.by != "" {
		s.text = append(s.text, para{text: m.p.T("tui.follow.by", f.by)})
	}
	s.text = append(s.text, para{})
	if !m.online() {
		s.text = append(s.text, para{text: sentence(m.explain(m.err))}, para{})
		s.buttons = []button{hide}
		return s
	}
	op := m.st.Operation
	if op != nil && op.ID != f.id {
		op = nil
	}
	if m.st.StopOverdue && !f.forcing && f.forced == "" {
		return f.overdue(m, s)
	}
	s.text = append(s.text, f.steps(m, op)...)
	s.buttons = []button{hide}
	if op != nil && op.Cancellable && !f.cancelling {
		press := func(m *model) tea.Cmd { return f.cancel(m) }
		s.buttons = []button{hide, {label: m.p.T("tui.follow.cancel_" + f.name), press: press}}
	} else {
		s.foot = m.p.T("tui.follow.hidden")
	}
	return s
}

// steps are what has been done, what is being done and what is left.
func (f *progress) steps(m *model, op *api.Operation) (all []para) {
	done := func(key string) {
		all = append(all, para{mark: m.look.green.Render("✓"), text: m.p.T(key), spare: true})
	}
	doing := func(text string) { all = append(all, para{mark: m.spinner(), text: text}) }
	later := func(key string) {
		all = append(all, para{mark: m.look.dim.Render("○"), text: m.p.T(key), style: m.look.dim.Render, spare: true})
	}
	phase := m.phase()
	left, warning := present.Countdown(m.st, m.now())
	switch {
	case warning && op != nil:
		doing(present.Capital(m.p.T("tui.doing.warning", left)))
	case f.warned:
		done("tui.step.warned")
	case phase != supervisor.Stopping && phase != supervisor.Starting:
		doing(m.p.T("tui.step.asking"))
	}
	took := ""
	if a, ok := m.activity(); ok && a.took != "" && (phase == supervisor.Stopping || phase == supervisor.Starting) {
		took = m.p.T("tui.took", a.took)
	}
	switch {
	case f.forcing || f.forced != "" && phase == supervisor.Stopping:
		doing(m.p.T("tui.step.forcing"))
	case op != nil && op.Step == api.StepStarting, phase == supervisor.Starting:
		if f.forced == api.Forced {
			done("tui.step.forced")
		} else {
			done("cli.stopped")
		}
		doing(m.p.T("tui.step.starting"))
		return append(all, para{}, para{text: took}, para{})
	default:
		if step := supervisor.StopStep(m.st.StopStep); phase != supervisor.Stopping || step == "" {
			later("tui.step.players.later")
			later("tui.step.world.later")
		} else if step == supervisor.SavingPlayers {
			doing(m.p.T("tui.step.players.now"))
			later("tui.step.world.later")
		} else {
			done("tui.step.players.done")
			doing(m.p.T("tui.step.world.now"))
		}
	}
	if f.name == "restart" {
		later("tui.step.starting.later")
	}
	return append(all, para{}, para{text: took}, para{})
}

// overdue offers to force a stop that does not finish.
func (f *progress) overdue(m *model, s sheet) sheet {
	restart, then := m.lateRestart(), "tui.force.stays"
	if restart != "" {
		then = "tui.force.restart"
	}
	run := m.st.Started
	s.id = "overdue " + restart + run.String()
	s.title, s.danger = m.p.T("tui.force.title"), true
	red := m.look.red
	s.text = append(s.text,
		para{text: m.p.T("tui.took.stopping", m.length(m.now().Sub(m.st.Since))), spare: true}, para{text: m.p.T("tui.force.maybe"), spare: true}, para{},
		para{text: m.p.T("tui.force.info"), style: red.Bold(true).Render}, para{text: m.p.T("tui.force.lost"), style: red.Render}, para{},
		para{text: m.p.T(then)}, para{})
	s.closes = ""
	s.buttons = []button{
		{label: m.p.T("tui.force.wait"), press: func(m *model) tea.Cmd { m.close(); return nil }},
		{label: m.p.T("tui.force.yes"), danger: true, press: func(m *model) tea.Cmd { return f.force(m, restart) }},
	}
	return s
}

func (f *progress) ended(m *model) sheet { return endedSheet(m, f.end) }

// endedSheet tells how something ended.
func endedSheet(m *model, e *ending) sheet {
	// What failed has a red mark; the frame is not red, as that is for what acts on the server.
	s := sheet{id: "ended", title: e.title, brief: !e.stays, buttons: []button{closing(m)}}
	mark := m.look.green.Render("✓")
	if e.danger {
		mark = m.look.red.Render("✗")
	} else if e.stays {
		mark = m.look.yellow.Render("!")
	}
	text := e.text
	if text == "" {
		text = m.p.T("tui.follow.done")
	}
	s.text = []para{{mark: mark, text: text}, {}}
	return s
}

// length writes a time in words. From two minutes on, the seconds do not matter.
func (m *model) length(d time.Duration) string {
	n := max(0, int(d/time.Second)) // the clock may go back
	switch {
	case n == 1:
		return m.p.T("game.second")
	case n < 120:
		return m.p.T("game.seconds", strconv.Itoa(n))
	}
	return m.p.T("game.minutes", strconv.Itoa(n/60))
}

// notePara is something that the person has to know: in red if it is about a failure.
func (m *model) notePara(text string, bad bool) para {
	if bad {
		return para{text: text, style: m.look.red.Render}
	}
	return para{text: text, style: m.look.yellow.Render}
}
