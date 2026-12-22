// SPDX-License-Identifier: GPL-3.0-only

// Package mcout reads the prefix of the lines of Minecraft's log and console.
package mcout

import (
	"regexp"
	"strings"
)

// Line is a line of Minecraft's log or console, split at its prefix.
type Line struct{ Clock, Thread, Level, Text string } // Thread "" in Paper's console; Text without "System chat: "

// prefix is Minecraft's "[hh:mm:ss] [thread/LEVEL]: " or Paper's console "[hh:mm:ss LEVEL]: ".
var prefix = regexp.MustCompile(`^\[(\d{2}:\d{2}:\d{2})(?:\] \[([^\]]+)/| )([A-Z]+)\]: (.*)$`)

// Parse splits s at its prefix. A line without one, like those of a stack trace, is not ok.
func Parse(s string) (Line, bool) {
	m := prefix.FindStringSubmatch(s)
	if m == nil {
		return Line{}, false
	}
	return Line{m[1], m[2], m[3], strings.TrimPrefix(m[4], "System chat: ")}, true
}

// Server reports whether the line comes from the server thread, or from Paper's console, which does not say.
func (l Line) Server() bool { return l.Thread == "Server thread" || l.Thread == "" }
