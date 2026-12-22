// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"cmp"
	"slices"
	"strconv"
	"time"

	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/present"
)

// everyChoices are the times that the arrows go through; 0 is never.
var everyChoices = []time.Duration{6 * time.Hour, 12 * time.Hour, 24 * time.Hour, 48 * time.Hour, 0}

// backupsKeepTop is how many the arrows go up to: the service takes up to config.KeepMax.
const backupsKeepTop = 30

// backupChoice is the schedule of the backups step. It begins with what config.toml has
// (now), and only what the person changes is asked of the service.
type backupChoice struct {
	every, everyNow       time.Duration
	keep, keepNow         int
	movedEvery, movedKeep bool
}

func backupsFrom(c config.Config) backupChoice {
	b := c.Backups
	return backupChoice{every: b.Every, everyNow: b.Every, keep: b.Keep, keepNow: b.Keep}
}

// setEvery and setKeep take what config.toml has, without undoing a choice.
func (b *backupChoice) setEvery(d time.Duration) {
	if b.everyNow = d; !b.movedEvery {
		b.every = d
	}
}

func (b *backupChoice) setKeep(n int) {
	if b.keepNow = n; !b.movedKeep {
		b.keep = n
	}
}

// everies are the choices, with the one that config.toml has if it is not among them.
func (b *backupChoice) everies() []time.Duration {
	all := slices.Clone(everyChoices)
	if !slices.Contains(all, b.everyNow) {
		all = append(all, b.everyNow)
	}
	// Never goes last: 0 is the greatest.
	slices.SortFunc(all, func(x, y time.Duration) int { return cmp.Compare(uint64(x-1), uint64(y-1)) })
	return all
}

func (b *backupChoice) keepTop() int { return max(backupsKeepTop, b.keepNow) }

// move goes by one on the field, and never past the first or the last.
func (b *backupChoice) move(kind fieldKind, by int) {
	if kind == fieldKeep {
		b.keep, b.movedKeep = max(1, min(b.keepTop(), b.keep+by)), true
		return
	}
	all := b.everies()
	b.every, b.movedEvery = all[max(0, min(len(all)-1, slices.Index(all, b.every)+by))], true
}

func (b *backupChoice) everySetting() string {
	if !b.movedEvery {
		return ""
	}
	return config.FormatDuration(b.every)
}

func (b *backupChoice) keepSetting() *int {
	if !b.movedKeep || b.every == 0 {
		return nil
	}
	keep := b.keep
	return &keep
}

// every is how a time between backups is said: whole hours up to two days, or that
// there are none.
func (m *model) every(d time.Duration) string {
	if d == 0 {
		return m.p.T("tui.setup.backups.never")
	}
	if d < 48*time.Hour && d%time.Hour == 0 {
		return strconv.Itoa(int(d/time.Hour)) + " h"
	}
	return present.Duration(d, " ")
}

func (m *model) backupsStep(w int) (b block) {
	o := m.ob
	f := o.focused(m)
	b.add(m.p.T("tui.setup.backups.ask"), "")
	every, keep := m.p.T("tui.setup.backups.every"), m.p.T("tui.setup.backups.keep")
	size := max(width(every), width(keep))
	m.choiceRow(&b, 0, f.kind == fieldEvery, pad(every, size)+"  ‹ "+m.every(o.backups.every)+" ›", m.look.cyan, "", w)
	if o.backups.every > 0 {
		m.choiceRow(&b, 1, f.kind == fieldKeep, pad(keep, size)+"  ‹ "+strconv.Itoa(o.backups.keep)+" ›", m.look.cyan, "", w)
	}
	b.add("")
	m.dimRows(&b, m.p.T("tui.setup.backups.info"), w)
	return b
}

// backupsLine is what the summary says of them.
func (m *model) backupsLine() string {
	o := m.ob
	if o.backups.every == 0 {
		return m.p.T("tui.setup.backups.off")
	}
	return m.p.T("tui.setup.backups.value", m.every(o.backups.every), strconv.Itoa(o.backups.keep))
}
