// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"io"
	"log"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
)

// newLog returns a logger whose entries take exactly one line of visible text,
// because some of it comes from mods, players and files.
func newLog(w io.Writer) *log.Logger { return log.New(lineWriter{w}, "", 0) }

// lineWriter gets one entry in each Write.
type lineWriter struct{ w io.Writer }

func (l lineWriter) Write(entry []byte) (int, error) {
	line := strings.Map(func(r rune) rune {
		if api.Invisible(r) {
			return ' '
		}
		return r
	}, strings.TrimSuffix(string(entry), "\n"))
	if _, err := io.WriteString(l.w, line+"\n"); err != nil {
		return 0, err
	}
	return len(entry), nil
}
