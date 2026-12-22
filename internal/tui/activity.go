// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// activity is what is in progress, in the words of every part of the interface.
type activity struct {
	name    string // "Restoring"
	step    string // "extracting"; empty if it is not known
	percent string // "43 %" of the step; empty if it is not known
	took    string // "1m 12s"; empty if it is not known
	amount  string // "43 MB of 100 MB"; empty if it is not known
	more    string // when it should end, or that it can be long
	done    float64
}

// activity is what is in progress, whoever asked for it. It is not ok if there is
// nothing, or if it cannot be known: a status from before an answer still has what ended.
func (m *model) activity() (a activity, ok bool) {
	op := m.st.Operation
	if !m.online() || m.looked < m.settled {
		return a, false
	}
	if op == nil {
		switch m.phase() { // without an operation: a stop typed in the game, or a start after a crash
		case supervisor.Starting:
			op = &api.Operation{Name: "start", Since: m.st.Since}
		case supervisor.Stopping:
			op = &api.Operation{Name: "stop", Step: api.StepStopping, Since: m.st.Since}
		default:
			i := slices.IndexFunc(m.ops, func(op operation) bool { return op.name != "kill" })
			if i < 0 {
				return a, false
			}
			op = &api.Operation{Name: m.ops[i].name, Since: m.ops[i].since} // the service has not said it yet
		}
	}
	if !slices.Contains([]string{"start", "stop", "restart", "backup", "restore", "delete", "update", "upgrade", "mods"}, op.Name) {
		return a, false
	}
	return m.describe(op), true
}

func (m *model) describe(op *api.Operation) activity {
	a := activity{name: m.p.T("tui.state." + op.Name), step: m.stepWords(op)}
	if !op.Since.IsZero() {
		a.took = elapsed(m.now().Sub(op.Since))
	}
	switch {
	case op.Ends.After(m.now()):
		a.more = m.p.T("tui.doing.ends", op.Ends.Local().Format("15:04"))
	case op.Name == "start":
		a.more = m.p.T("tui.doing.long")
	}
	if op.Total <= 0 {
		return a
	}
	switch op.Step {
	case api.StepCopying, api.StepChecking, api.StepExtracting, api.StepDownloading:
		a.amount = m.p.T("tui.of", m.p.Bytes(op.Done), m.p.Bytes(op.Total))
	default:
		return a
	}
	a.done = min(1, float64(op.Done)/float64(op.Total))
	a.percent = strconv.Itoa(int(100*a.done)) + " %"
	return a
}

// stepWords is what op is doing, or empty for what a newer service does.
func (m *model) stepWords(op *api.Operation) string {
	switch op.Step {
	case api.StepWarning:
		if left, ok := present.Countdown(m.st, m.now()); ok {
			return m.p.T("tui.doing.warning", left)
		}
	case api.StepStopping:
		switch supervisor.StopStep(m.st.StopStep) {
		case supervisor.SavingPlayers:
			return m.p.T("tui.doing.players")
		case supervisor.SavingWorld:
			return m.p.T("tui.doing.saving")
		}
		if op.Name != "stop" { // which says so already
			return m.p.T("tui.doing.stopping")
		}
	case api.StepStarting:
		if op.Name != "start" {
			return m.p.T("tui.doing.starting")
		}
	case api.StepSaving, api.StepConfirming:
		return m.p.T("tui.doing.saving")
	case api.StepCopying, api.StepChecking, api.StepExtracting, api.StepSyncing, api.StepSwapping, api.StepRemoving,
		api.StepDownloading, api.StepReplacing:
		return m.p.T("tui.doing." + op.Step)
	}
	return ""
}

// line is all of it in one row of at most w cells: where there is no room, first goes what
// is known elsewhere, and then the end of the words.
func (a activity) line(w int) string {
	join := func(parts ...string) string {
		return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " · ")
	}
	step := strings.TrimSpace(a.step + " " + a.percent)
	for _, text := range []string{join(a.name, step, a.took, a.more), join(a.name, step, a.took)} {
		if width(text) <= w {
			return text
		}
	}
	words, rest := a.step, ""
	if words == "" {
		words = a.name
	}
	if a.percent != "" {
		rest = " " + a.percent
	}
	if a.took != "" {
		rest += " · " + a.took
	}
	return fit(fit(present.Capital(words), max(1, w-width(rest)))+rest, w)
}

// paras are it in a pop-up whose title is its name. They are always four rows, so that
// nothing moves when the step changes, or when it is known when it should end.
func (m *model) paras(a activity) []para {
	const mark = " " // under the words of the first row
	step, bar, last := a.step, para{mark: mark, text: " ", spare: true}, a.took
	if step == "" {
		step = a.name
	}
	if a.percent != "" {
		w := min(m.width, popupWidth)
		cells := max(1, w-2*popupSide(w)-width(mark)-1-width("  100 %"))
		full := int(float64(cells) * a.done)
		bar.text = strings.Repeat("█", full) + strings.Repeat("░", cells-full) + "  " + a.percent
		bar.style = m.look.green.Render
	}
	if a.amount != "" {
		last += " · " + a.amount
	}
	return []para{{mark: m.spinner(), text: present.Capital(step)}, bar, {mark: mark, text: last + " ", spare: true},
		{mark: mark, text: present.Capital(a.more) + " ", spare: true}}
}

// elapsed is a time to look at while it goes on.
func elapsed(d time.Duration) string {
	if d >= time.Minute && d < time.Hour {
		s := int(d.Seconds())
		return strconv.Itoa(s/60) + "m " + strconv.Itoa(s%60) + "s"
	}
	return present.Duration(d, "")
}

// spinner is the mark of what is in progress. It is the same everywhere.
func (m *model) spinner() string {
	turns := []string{"◐", "◓", "◑", "◒"}
	return m.look.yellow.Render(turns[m.turn%len(turns)])
}

type beatMsg struct{}

// beat turns the spinner, and with it the seconds, while something is known to go on:
// there is one timer at most, and none while the service does not answer.
func (m *model) beat() tea.Cmd {
	_, going := m.activity()
	going = going || m.busy() || m.screen == updatesTab && m.updates.checking
	if m.beating || !going || !m.known || m.err != nil {
		return nil
	}
	m.beating = true
	return tea.Tick(m.t.beat, func(time.Time) tea.Msg { return beatMsg{} })
}
