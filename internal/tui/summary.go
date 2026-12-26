// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

func (m *model) mouseLabel() string {
	if m.mouse {
		return m.p.T("tui.mouse_on")
	}
	return m.p.T("tui.mouse_off")
}

// summary is the first tab: whether it works, who is there and what there is to do.
func (m *model) summary(w, h int) (title string, b block) {
	if !m.online() {
		return "mcsctl", m.fitted(m.problem(w), h)
	}
	title = "mcsctl"
	if m.st.Configured {
		title = present.Server(m.st)
	}
	m.head(&b, w)
	if len(m.st.Warnings) > 0 || len(m.st.Pending) > 0 {
		b.add("", m.look.bold.Render(m.p.T("tui.pending")))
		if n := len(m.st.Pending); n > 0 {
			text := m.p.T("tui.restart_waiting.one")
			if n > 1 {
				text = m.p.T("tui.restart_waiting.many", strconv.Itoa(n))
			}
			m.marked(&b, m.look.cyan.Render("i"), text, w)
		}
		for _, warning := range m.st.Warnings {
			if warning.Key == "" {
				continue
			}
			m.marked(&b, m.look.yellow.Render("!"), plain(m.p.M(panel(warning))), w)
		}
	}
	if room := min(h-len(b.rows)-2, len(m.st.History)); room > 0 {
		b.add("", m.look.bold.Render(m.p.T("tui.latest")))
		m.events(&b, m.st.History[:room], w)
	}
	// What does not fit moves with ↑↓ and PgUp/PgDn, as it says.
	return title, m.fitted(b, h)
}

// fitted is the part of the summary that is seen in h rows: what does not fit moves with
// ↑↓ and PgUp/PgDn, as the bar says.
func (m *model) fitted(b block, h int) block {
	m.summaryRows, m.summaryMore = h, len(b.rows) > h
	return m.scroll(b, h, &m.summaryTop, false)
}

// marked adds a paragraph with something before its first row.
func (m *model) marked(b *block, mark, text string, w int) {
	b.write(passage{id: text, text: text}, paragraph(text, w-2), mark+" ", unstyled)
}

func unstyled(s ...string) string { return s[0] }

// head is how the server is now.
func (m *model) head(b *block, w int) {
	st := m.st
	mark, words, style := m.phaseWords()
	row := style.Render(mark + " " + words)
	if st.Configured && !st.Since.IsZero() {
		row += "   " + m.p.T("tui.since", present.Duration(m.now().Sub(st.Since), " "))
	}
	b.add(row)
	if present.Unconfigured(st) {
		b.add("")
		text := m.p.T("daemon.not_configured")
		b.write(passage{id: text, text: text}, wrapRows(text, w), "", unstyled)
		return
	}
	if st.Reason.Key != "" {
		b.add("", m.look.bold.Render(m.p.T("cli.reason")))
		m.marked(b, " ", plain(m.p.M(st.Reason)), w)
	}
	if st.StopOverdue {
		b.add("")
		m.marked(b, m.look.yellow.Render("!"), m.p.T("tui.overdue", everywhereKeys.shown(openMenu)), w)
	}
	if m.phase() == supervisor.Running {
		label := func(key string) string { return pad(m.p.T(key), 12) }
		players, marks := m.playersText(w-12), m.marksText()
		if marks != "" {
			players = m.playersText(w-12-width(" · "+marks)) + " · " + marks
		}
		b.add("", label("cli.players")+players, label("cli.memory")+m.memoryText())
	} else {
		b.add("")
		if text := m.marksText(); text != "" {
			b.add(pad(m.p.T("cli.players"), 12) + fit(text, w-12))
		}
	}
	b.add(pad(m.p.T("tui.backup"), 12) + m.backupText())
	if u := st.Updates; u != nil {
		b.add(pad(m.p.T("tui.updates"), 12) + fit(m.updatesText(*u), w-12))
	}
	if m.hasMods() { // from the first status, so that nothing moves when they are read
		b.add(pad(m.p.T("tui.mods"), 12) + fit(m.modsBrief(), w-12))
	}
}

// marksText is how many changes to the players are not applied, or empty.
func (m *model) marksText() string {
	if n := len(m.roster.changes); n > 0 {
		return m.plural("tui.marks.not_applied", n)
	}
	return ""
}

// updatesText is what the last look for updates found, in short.
func (m *model) updatesText(u api.UpdatesBrief) string {
	found := present.UpdatesFound(m.p, u)
	switch {
	case u.Failed && len(found) == 0:
		return m.p.T("tui.updates.failed")
	case u.Failed:
		return plain(strings.Join(found, ", ")) + "; " + m.p.T("tui.updates.failed_too")
	case len(found) == 0:
		return m.p.T("cli.updates_none")
	}
	return plain(strings.Join(found, ", "))
}

// backupText is when the last backup was made, and when is the next one.
func (m *model) backupText() string {
	last := m.st.LastBackup
	if last == nil {
		return m.p.T("tui.backup.none")
	}
	ago := present.Duration(m.now().Sub(last.At), " ")
	if left := m.st.NextBackup.Sub(m.now()); !m.st.NextBackup.IsZero() && left > 0 {
		return m.p.T("tui.backup.ago_next", ago, present.Duration(left, " "))
	}
	return m.p.T("tui.backup.ago", ago)
}

func (m *model) memoryText() string {
	used, most := present.Gigabytes(m.p, m.st.RSSBytes), present.Gigabytes(m.p, m.st.MaxHeapBytes)
	switch {
	case m.st.RSSBytes == 0 && m.st.MaxHeapBytes == 0:
		return m.p.T("cli.no_data")
	case m.st.RSSBytes == 0:
		return m.p.T("tui.memory_unknown", most)
	case m.st.MaxHeapBytes == 0:
		return m.p.T("tui.maximum_unknown", used)
	}
	const cells = 20
	// All the memory of Java can be a bit more than the one for the game.
	full := int(min(cells, (m.st.RSSBytes*cells+m.st.MaxHeapBytes/2)/m.st.MaxHeapBytes))
	return m.look.green.Render(strings.Repeat("█", full)) + m.look.dim.Render(strings.Repeat("░", cells-full)) +
		"  " + m.p.T("tui.of", used, most) + " " + m.p.T("unit.gb")
}

// events adds the latest actions, one in each row.
func (m *model) events(b *block, events []state.Event, w int) {
	when := make([]string, len(events))
	wide := 0
	for i, e := range events {
		when[i] = m.when(e.At)
		wide = max(wide, width(when[i]))
	}
	const gap = "  "
	for i, e := range events {
		text, x, y := m.event(e), wide+len(gap), len(b.rows)
		start := len(when[i]) + len(gap)
		all := when[i] + gap + text
		seen := fit(text, w-x)
		line := len(b.texts)
		b.add(m.look.dim.Render(pad(when[i], wide)) + gap + seen)
		b.pieces = append(b.pieces, piece{0, y, when[i], line, 0, len(when[i])})
		if rest, cut := strings.CutSuffix(seen, "…"); cut && seen != text { // the dots are the rest
			b.pieces = append(b.pieces, piece{x, y, rest, line, start, start + len(rest)},
				piece{x + width(rest), y, "…", line, start + len(rest), len(all)})
		} else {
			b.pieces = append(b.pieces, piece{x, y, seen, line, start, len(all)})
		}
		b.texts = append(b.texts, passage{id: e.At.Format(time.RFC3339Nano) + text, text: all, head: start})
	}
}

// daysAgo is how many days by the calendar ago that was, at most 2.
func (m *model) daysAgo(at time.Time) int {
	at, now := at.Local(), m.now().Local()
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 12, 0, 0, 0, time.UTC) }
	return min(2, int(day(now).Sub(day(at))/(24*time.Hour)))
}

// when is the hour if it was today, and the day if it was not.
func (m *model) when(at time.Time) string {
	switch m.daysAgo(at) {
	case 0:
		return at.Local().Format("15:04")
	case 1:
		return m.p.T("tui.yesterday")
	}
	return m.p.T("tui.date", at.Local().Format("2"), strings.Fields(m.p.T("tui.months"))[at.Local().Month()-1])
}

func (m *model) event(e state.Event) string {
	text := m.happened(e)
	if e.Count > 1 { // the same, again and again (see state.Repeat)
		text += " ×" + strconv.Itoa(e.Count)
	}
	return text
}

func (m *model) happened(e state.Event) string {
	user, detail := plain(e.User), plain(e.Detail)
	key := "tui.did." + e.Action
	switch e.Action {
	case "command":
		return m.p.T(key, user, detail)
	case "kill":
		if e.Detail == api.Unseen {
			return m.p.T(key+"_unseen", user)
		}
		return m.p.T(key, user)
	case "stop":
		if e.Detail == api.Crashed {
			return m.p.T(key+"_crashed", user)
		}
		return m.p.T(key, user)
	case "start", "restart", "setup", "whitelist_failed":
		return m.p.T(key, user)
	case "setting":
		return m.p.T(key, user, detail)
	case "setting_failed":
		// Why is said in the language of the person, where the service kept it so.
		if setting, why, ok := failedSetting(e.Detail); ok {
			detail = plain(setting) + ": " + plain(m.p.M(i18n.Message{Key: "error.other", Args: []string{why}}))
		}
		return m.p.T(key, user, detail)
	case "setting_game", "settings_undone", "settings_left", "settings_kept":
		return m.p.T(key, detail)
	case "settings_file":
		if name := api.SettingsFileName(e.Detail); name != "" {
			return m.p.T(key, user, name)
		}
	case "backup", "update", "restore":
		if e.User == "" { // the scheduled one
			return m.p.T(key+"_auto", detail)
		}
		return m.p.T(key, user, detail)
	case "backup_kept", "backup_renamed", "backup_deleted", "delete", "delete_undone", "upgrade", "players", "mods", "mods_revert", "mods_failed":
		return m.p.T(key, user, detail)
	case "backup_failed":
		return m.p.T(key)
	case "maintenance":
		if e.Detail == "off" {
			return m.p.T(key+"_off", user)
		}
		return m.p.T(key+"_on", user) + strings.TrimPrefix(detail, "on") // and the reason, if it has one
	case "cancel":
		if slices.Contains([]string{"stop", "restart", "backup", "restore", "delete", "update", "upgrade", "mods", "players", "maintenance"}, e.Detail) {
			return m.p.T(key+"_"+e.Detail, user)
		}
	}
	return strings.TrimSpace(user + ": " + plain(e.Action) + " " + detail) // from a newer service
}

// problem is what is shown when the service cannot be used.
func (m *model) problem(w int) (b block) {
	if m.err == nil {
		b.add(m.look.dim.Render(m.p.T("tui.connecting")))
		return b
	}
	title := "tui.no_service"
	if errors.Is(m.err, api.ErrPermission) {
		title = "tui.no_permission"
	}
	b.add(m.look.red.Render("✗ "+m.p.T(title)), "")
	text := m.explain(m.err)
	b.write(passage{id: text, text: text}, paragraph(text, w), "", unstyled)
	b.add("")
	for _, row := range wrap(m.p.T("tui.waiting"), w) {
		b.add(m.look.dim.Render(row))
	}
	return b
}

// failedSetting cuts the detail of a failed setting, key=value: why, into its
// setting and why. A value may hold ": ", but the why the service keeps begins
// with the mark of an embedded message, which JSON never leaves raw, so the cut is
// at the last ": " before that mark. Entries kept before the mark was used are cut
// at the first ": ".
func failedSetting(detail string) (setting, why string, ok bool) {
	if i := strings.LastIndex(detail, ": "+i18n.EmbedMark); i >= 0 {
		return detail[:i], detail[i+2:], true
	}
	return strings.Cut(detail, ": ")
}
