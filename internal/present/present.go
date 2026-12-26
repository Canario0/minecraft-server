// SPDX-License-Identifier: GPL-3.0-only

// Package present puts what the service says into words, the same ones for the command
// line and for the terminal interface.
package present

import (
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// Broken reports whether there is a server that cannot be used as it is.
func Broken(st api.Status) bool {
	return st.Phase == string(supervisor.Failed) ||
		st.Phase == string(supervisor.Stopped) && !st.Configured && st.Reason.Key != ""
}

// Unconfigured reports whether there is no server yet.
func Unconfigured(st api.Status) bool {
	return st.Phase == string(supervisor.Stopped) && !st.Configured && st.Reason.Key == ""
}

// Phase returns a mark and a few words for how the server is.
func Phase(p *i18n.Printer, st api.Status) (mark, words string) {
	mark, key := "○", "cli.phase."+st.Phase
	switch {
	case Broken(st):
		mark, key = "✗", "cli.phase.failed"
	case Unconfigured(st):
		key = "cli.phase.unconfigured"
	case st.Phase == string(supervisor.Running):
		mark = "●"
	}
	if words = p.T(key); words == key { // a phase of a newer service
		words = st.Phase
	}
	return mark, words
}

// LeftHalfWay reports whether maintenance was cut while it closed or opened the server, so
// it cannot be said who can join.
func LeftHalfWay(st api.Status) bool {
	return slices.ContainsFunc(st.Warnings, func(w i18n.Message) bool {
		return w.Key == "maintenance.left_closing" || w.Key == "maintenance.left_opening"
	})
}

// Server names the loader and the version of the game, ready to be shown.
func Server(st api.Status) string {
	return Capital(logs.Sanitize(st.Loader)) + " " + logs.Sanitize(st.GameVersion)
}

// Capital puts a capital letter at the beginning of s.
func Capital(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// Gigabytes writes n with at most one decimal.
func Gigabytes(p *i18n.Printer, n uint64) string {
	text := strings.TrimSuffix(strconv.FormatFloat(float64(n)/(1<<30), 'f', 1, 64), ".0")
	if text == "0" && n > 0 {
		text = "<0.1"
	}
	return strings.Replace(text, ".", p.T("cli.decimal"), 1)
}

// Duration writes the two biggest units of d, or only one if it is under an hour. space
// goes between each number and its unit.
func Duration(d time.Duration, space string) string {
	days, hours, minutes := int(d.Hours())/24, int(d.Hours())%24, int(d.Minutes())%60
	pair := func(a int, unitA string, b int, unitB string) string {
		if b == 0 {
			return strconv.Itoa(a) + space + unitA
		}
		return strconv.Itoa(a) + space + unitA + " " + strconv.Itoa(b) + space + unitB
	}
	switch {
	case d >= 24*time.Hour:
		return pair(days, "d", hours, "h")
	case d >= time.Hour:
		return pair(hours, "h", minutes, "m")
	case d >= time.Minute:
		return strconv.Itoa(minutes) + space + "m"
	}
	return strconv.Itoa(max(0, int(d.Seconds()))) + space + "s" // the clock may go back
}

// OlderVersion reports whether the service is an older release than the command.
// What is not a release, like a development build, cannot be compared.
func OlderVersion(service, command string) bool {
	s, ok1 := release(service)
	c, ok2 := release(command)
	if !ok1 || !ok2 {
		return false
	}
	for i := range s {
		if s[i] != c[i] {
			return s[i] < c[i]
		}
	}
	return false
}

// release reads a version like v1.2.3 or 1.2.3.
func release(version string) (v [3]uint64, ok bool) {
	parts := strings.Split(strings.TrimPrefix(version, "v"), ".")
	if len(parts) != len(v) {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 32)
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

// Countdown returns the seconds that are left before Minecraft begins to stop, if the
// players are being warned. It is never 0, because then it is not a countdown any more.
func Countdown(st api.Status, now time.Time) (seconds string, ok bool) {
	op := st.Operation
	if op == nil || op.Step != api.StepWarning {
		return "", false
	}
	return strconv.Itoa(max(1, int((op.Until.Sub(now)+time.Second-1)/time.Second))), true
}

// Connected says how many are playing, or that it is not known if players is nil.
func Connected(p *i18n.Printer, players *api.Players) string {
	switch {
	case players == nil:
		return p.T("online.unknown")
	case players.Online == 0:
		return p.T("online.none")
	case players.Online == 1:
		return p.T("online.one")
	}
	return p.T("online.many", strconv.Itoa(players.Online))
}

// Permanent reports whether only the person deletes the backup.
func Permanent(i backup.Info) bool { return i.Permanent || !i.Kind.Temporary() }

// Named is how a backup is called: its name, if it has one, and its date.
func Named(name, date string) string {
	if name == "" {
		return date
	}
	return name + " · " + date
}

// KindName is why a backup was made, or the kind as it is if it is not one we know.
func KindName(p *i18n.Printer, k backup.Kind) string {
	if key := "tui.backups.kind." + string(k); p.T(key) != key {
		return p.T(key)
	}
	return string(k)
}

// Schedule is how often the automatic backups are made, how many temporary ones are kept, and when is
// the next one; or that there are none.
func Schedule(p *i18n.Printer, l api.BackupList, now time.Time) string {
	if l.Every == 0 {
		return p.T("tui.backups.off")
	}
	parts := []string{p.T("tui.backups.every", Duration(l.Every, " "))}
	if l.Keep > 0 { // at least one is kept: without it, the service is of another version
		parts = append(parts, p.T("tui.backups.keeps", strconv.Itoa(l.Keep)))
	}
	if left := l.Next.Sub(now); !l.Next.IsZero() && left > 0 {
		parts = append(parts, p.T("tui.backups.next", Duration(left, " ")))
	}
	return strings.Join(parts, " · ")
}
