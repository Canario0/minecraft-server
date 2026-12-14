package daemon

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// logChange leaves in the log what happens to Minecraft, whoever caused it.
func (d *daemon) logChange(s supervisor.Snapshot) {
	defer d.logPanic("change of phase")
	d.log.Printf("minecraft: %s", describe(s))
}

// describe returns a snapshot in one line.
func describe(s supervisor.Snapshot) string {
	text := string(s.Phase)
	if s.PID != 0 {
		text += ", PID " + strconv.Itoa(s.PID)
	}
	if s.Reason.Key != "" {
		text += ": " + i18n.New("en").M(s.Reason)
	}
	return strings.Map(func(r rune) rune { // some reasons quote the output of Java
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
}
