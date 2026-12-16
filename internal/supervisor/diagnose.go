package supervisor

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

var (
	logLine = regexp.MustCompile(`^\[\d{2}:\d{2}:\d{2}\] \[([^\]]*)/([A-Z]+)\]: (.*)$`)

	// The whole text, because mods also log "Done (" from the server thread.
	doneLine = regexp.MustCompile(`^\[\d{2}:\d{2}:\d{2}\] \[Server thread/INFO\]: Done \(\d+[.,]\d+s\)! For help, type "help"$`)

	// The game's own crash handler, in all its outcomes. After any of them in the
	// server thread Minecraft exits with code 0. The watchdog exits with 1.
	crashRe = regexp.MustCompile(`^\[\d{2}:\d{2}:\d{2}\] \[(?:Server thread|Server Watchdog)/ERROR\]: ` +
		`(?:This crash report has been saved to: (.*)|We were unable to save this crash report to disk\.|Uncaught exception in server thread)$`)
)

// loginLine is a player logging in. The name, before the address, has no spaces,
// brackets or angle brackets, so chat cannot pass for it. An address of IPv6 has brackets.
var loginLine = regexp.MustCompile(`^\[\d{2}:\d{2}:\d{2}\] \[Server thread/INFO\]: [^\s\[\]<>]+\[.*\] logged in with entity id \d+ at \(`)

// IsLogin reports whether a line of Minecraft's log or console, with the thread as in
// the log, says that a player logged in.
func IsLogin(line string) bool { return loginLine.MatchString(line) }

var stopLine = regexp.MustCompile(`^\[\d{2}:\d{2}:\d{2}\] \[Server thread/INFO\]: Saving (players|worlds)$`)

// stopStep returns the step that a line announces, or nothing. Minecraft 26.4 does not say
// anything when it has saved the world.
func stopStep(line string) StopStep {
	if !strings.Contains(line, "]: Saving ") { // most of them
		return ""
	}
	switch m := stopLine.FindStringSubmatch(line); {
	case m == nil:
		return ""
	case m[1] == "players":
		return SavingPlayers
	}
	return SavingWorld
}

func isDone(line string) bool { return doneLine.MatchString(line) }

// paperLine is the prefix of Paper's console, which leaves out the thread that
// its log keeps.
var paperLine = regexp.MustCompile(`^\[(\d{2}:\d{2}:\d{2}) (INFO|WARN|ERROR)\]: `)

// FromPaper gives a line of Paper's console the prefix that it has in the log,
// as if it came from the server thread, so that the rules above apply to it as
// they are: only lines anchored on what Minecraft itself says count. A plugin
// could still print one of those, but plugins are code that the owner installed;
// players cannot, as Paper prefixes what they say. Other lines are left alone.
func FromPaper(line string) string {
	m := paperLine.FindStringSubmatchIndex(line)
	if m == nil {
		return line
	}
	return "[" + line[m[2]:m[3]] + "] [Server thread/" + line[m[4]:m[5]] + "]: " + line[m[1]:]
}

const (
	maxModLines = 3
	maxDetail   = 300 // bytes of each text taken from the output
)

// diagnosis looks for known causes of failure in the output of a server that is
// starting. It remembers only what it needs to explain the first one.
type diagnosis struct {
	cause   string // i18n key
	address string // where Minecraft listens
	detail  string // of cause

	inError  bool // the lines without a prefix belong to an error
	inMods   bool // ... to the one that lists the mods
	newList  bool
	mods     []string
	moreMods int
}

func (d *diagnosis) feed(line string) {
	m := logLine.FindStringSubmatch(line)
	if m == nil {
		d.feedContinuation(line)
		return
	}
	thread, level, text := m[1], m[2], m[3]
	d.inError = level == "ERROR" || level == "FATAL"
	d.inMods = false
	if addr, ok := strings.CutPrefix(text, "Starting Minecraft server on "); ok && thread == "Server thread" {
		d.address = clip(addr)
	}
	if cause, ok := strings.CutPrefix(text, "The exception was: "); ok && d.cause == "supervisor.port_in_use" && d.detail == "" {
		d.detail = clip(cause)
	}
	if d.cause != "" {
		return
	}
	switch thread + "/" + level {
	case "Server thread/WARN":
		if strings.HasPrefix(text, "**** FAILED TO BIND TO PORT!") {
			d.cause = "supervisor.port_in_use"
		}
	case "main/INFO":
		if strings.HasPrefix(text, "You need to agree to the EULA in order to run the server.") {
			d.cause = "supervisor.eula"
		}
	case "main/ERROR":
		// Fabric Loader translates the lines that follow, but not this one.
		if text == "Incompatible mods found!" {
			d.cause, d.inMods = "supervisor.mods", true
		}
	}
}

// feedContinuation takes a line without a prefix, like those of a stack trace.
func (d *diagnosis) feedContinuation(line string) {
	if d.inMods {
		item, ok := strings.CutPrefix(line, "\t - ")
		switch {
		case strings.HasPrefix(line, "\tat "):
			d.inMods = false
		case !ok:
			d.newList = true // a title
		case d.newList:
			// The last list says what is wrong, the others what to do.
			d.mods, d.moreMods, d.newList = []string{clip(item)}, 0, false
		case len(d.mods) < maxModLines:
			d.mods = append(d.mods, clip(item))
		default:
			d.moreMods++
		}
		return
	}
	if d.cause == "" && d.inError {
		text := strings.TrimPrefix(line, "Caused by: ")
		if detail, ok := strings.CutPrefix(text, "java.lang.UnsupportedClassVersionError: "); ok {
			d.cause, d.detail = "supervisor.java_class", clip(detail)
		}
	}
}

// reason returns the cause found, or a zero Message. Trying again fixes none of
// them.
func (d *diagnosis) reason() i18n.Message {
	switch d.cause {
	case "supervisor.port_in_use":
		if d.detail != "" && !strings.Contains(d.detail, "Address already in use") {
			return msg("supervisor.cannot_listen", d.address, d.detail)
		}
		return msg(d.cause, d.address[strings.LastIndex(d.address, ":")+1:])
	case "supervisor.mods":
		if len(d.mods) == 0 {
			return msg("supervisor.mods_unknown")
		}
		list := strings.Join(d.mods, "; ")
		if d.moreMods > 0 {
			list += fmt.Sprintf(" (+%d)", d.moreMods)
		}
		return msg(d.cause, list)
	case "supervisor.java_class":
		return msg(d.cause, d.detail)
	case "":
		return i18n.Message{}
	}
	return msg(d.cause)
}

func clip(s string) string {
	if len(s) > maxDetail {
		s = strings.ToValidUTF8(s[:maxDetail], "") + "…"
	}
	return s
}

// crashLine reports whether line says that the game crashed, and the name of the
// report file if there is one.
func crashLine(line string) (crash bool, report string) {
	m := crashRe.FindStringSubmatch(line)
	if m == nil {
		return false, ""
	}
	name := m[1][strings.LastIndexAny(m[1], `/\`)+1:]
	name = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, name)
	if name == "." || name == ".." {
		name = ""
	}
	return true, clip(name)
}
