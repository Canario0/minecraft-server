// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"strconv"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// logChange leaves in the log what happens to Minecraft, whoever caused it.
func (d *daemon) logChange(s supervisor.Snapshot) {
	defer d.logPanic("change of phase")
	d.log.Printf("minecraft: %s", describe(s))
	d.runChanged(s)
	d.noteStart(s)
	if s.Phase == supervisor.Running {
		// It has said "Done (", so its jar is in place, and it has started first.
		d.learnCommands()
	}
}

// describe returns a snapshot in English.
func describe(s supervisor.Snapshot) string {
	text := string(s.Phase)
	if s.PID != 0 {
		text += ", PID " + strconv.Itoa(s.PID)
	}
	if s.Reason.Key != "" {
		text += ": " + i18n.New("en").M(s.Reason)
	}
	return text
}
