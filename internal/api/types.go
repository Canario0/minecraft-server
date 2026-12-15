// Package api is the local protocol between mcsctl and its service: HTTP with
// JSON over a Unix socket. Texts for people travel as i18n.Message, and the
// client translates them.
package api

import (
	"crypto/rand"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

// Protocol is the version of everything in this package. Every request and
// every response carries it, and both sides refuse a different one.
const Protocol = 1

const protocolHeader = "Mcsctl-Protocol"

type Status struct {
	Phase       string       `json:"phase"` // as in supervisor.Phase
	Reason      i18n.Message `json:"reason,omitzero"`
	Loader      string       `json:"loader"`
	GameVersion string       `json:"game_version"`
	Since       time.Time    `json:"since"`
	Started     time.Time    `json:"started,omitzero"` // of this Java, which tells it from any other; zero without it
	Configured  bool         `json:"configured"`       // there is a server with a valid manifest
	StopOverdue bool         `json:"stop_overdue"`     // Minecraft is stopping and somebody has already waited for it in vain
	// StopStep is what Minecraft has said that it is doing while it stops, as in
	// supervisor.StopStep. It is empty if it has said nothing.
	StopStep string `json:"stop_step,omitempty"`
	// Operation is the change in progress, whoever asked for it, or nil. Minecraft can
	// go on stopping after the operation that stops it has ended, if it is overdue.
	Operation    *Operation     `json:"operation,omitempty"`
	PlayersAsked bool           `json:"players_asked"` // without it Players says nothing
	Players      *Players       `json:"players"`       // nil when unknown
	RSSBytes     uint64         `json:"rss_bytes"`     // 0 when unknown
	MaxHeapBytes uint64         `json:"max_heap_bytes"`
	Warnings     []i18n.Message `json:"warnings"`
	History      []state.Event  `json:"history"` // newest first
	Version      string         `json:"version"` // of the running service
}

// Operation is a change that is being made. There is never more than one.
type Operation struct {
	ID    string    `json:"id"`             // no other one has it, not even in another service
	Name  string    `json:"name"`           // setup, start, stop, restart, or reload, which is an update of mcsctl
	User  string    `json:"user,omitempty"` // the account that asked for it; empty if nobody did
	Since time.Time `json:"since"`
	Step  string    `json:"step,omitempty"` // one of the next ones, or empty if it has none
	// Until is when the warning ends and Minecraft begins to stop. Only in StepWarning.
	Until time.Time `json:"until,omitzero"`
	// Cancellable is whether Cancel can still end it.
	Cancellable bool `json:"cancellable"`
}

// The steps of a stop and of a restart, in order. They skip those that are not needed.
// A start only has the last one.
const (
	StepAsking   = "asking"   // whether somebody is playing
	StepWarning  = "warning"  // the players know it and have until Until
	StepStopping = "stopping" // see Status.StopStep and Status.StopOverdue
	StepStarting = "starting"
)

// StopOptions are for a stop and for a restart. The zero value is what a person gets
// without asking for anything else.
type StopOptions struct {
	// ID is for the Operation, so that whoever asks for it can cancel it: see NewID.
	// Without it the service chooses one.
	ID string `json:"id,omitempty"`
	// Now is for not giving the players time. They are told all the same.
	Now bool `json:"now,omitempty"`
	// Started is the one of the status that the person saw: no other Minecraft is stopped.
	// Without it, it is the one that there is.
	Started time.Time `json:"started,omitzero"`
}

// KillOptions say what to end, and what comes after it.
type KillOptions struct {
	// Started is the one of the status that the person saw: no other Minecraft is ended.
	Started time.Time `json:"started"`
	// Restart is the ID of the restart that waits for Minecraft to stop, if it has to go on
	// and start Minecraft again. Without it Minecraft stays stopped, and a restart that is
	// in progress ends there.
	Restart string `json:"restart,omitempty"`
}

// Killed is what a kill has done.
type Killed struct {
	// Outcome is Forced, Ended, Unseen or Crashed. An older service does not say it, and an
	// older client takes Crashed for Ended.
	Outcome string `json:"outcome,omitempty"`
	// Forced is whether Minecraft has been ended without saving, for an older client.
	Forced bool `json:"forced"`
}

// What a kill has done: Minecraft has been ended without saving; or it had already
// ended by itself, or it has been stopped like always (see Client.Kill); or it had not
// been seen to end when the service stopped waiting, so nobody knows whether it saved;
// or it had crashed by itself before, and it stays stopped unless a restart goes on.
const (
	Forced  = "forced"
	Ended   = "ended"
	Unseen  = "unseen"
	Crashed = "crashed"
)

// Result is Outcome, also from an older service.
func (k Killed) Result() string {
	switch {
	case k.Outcome != "":
		return k.Outcome
	case k.Forced:
		return Forced
	}
	return Ended
}

const maxID = 64

// NewID returns an ID for an operation.
func NewID() string { return rand.Text() }

// validID reports whether a client can choose id.
func validID(id string) bool {
	return len(id) <= maxID && !strings.ContainsFunc(id, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r == '-')
	})
}

type Players struct {
	Online int      `json:"online"`
	Max    int      `json:"max"`
	Names  []string `json:"names"` // all of them, or nil if only the count is known
}

// SetupRequest asks for a new server. Version, Memory and Admin may be empty:
// the newest game version, a value worked out from the machine, and nobody.
type SetupRequest struct {
	Loader     string `json:"loader"`
	Version    string `json:"version"`
	Memory     string `json:"memory"`
	AcceptEULA bool   `json:"accept_eula"`
	Admin      string `json:"admin"`
}

// Progress is one line of the answer to a setup. Each one has a single message.
// The last one has Done, and the setup went well if none had an Error.
type Progress struct {
	Step    i18n.Message `json:"step,omitzero"`
	Warning i18n.Message `json:"warning,omitzero"`
	Error   i18n.Message `json:"error,omitzero"`
	Done    bool         `json:"done,omitempty"`
}

// Error is a failure described by one or more translatable messages.
type Error struct {
	Code int // the HTTP status
	Msgs []i18n.Message
}

// Fail returns an Error with one message.
func Fail(code int, key string, args ...string) *Error {
	return &Error{Code: code, Msgs: []i18n.Message{{Key: key, Args: args}}}
}

func (e *Error) Error() string { return Text(i18n.New("en"), e) }

// What can go wrong without an answer from the service.
var (
	ErrNoDaemon    error = Fail(0, "api.no_daemon")
	ErrPermission  error = Fail(0, "api.permission")
	ErrProtocol    error = Fail(0, "api.protocol")
	ErrInterrupted error = Fail(0, "api.interrupted")
)

// Why an operation cannot be cancelled.
var (
	ErrOtherOperation error = Fail(http.StatusConflict, "daemon.cancel_other") // it has ended, or has not begun
	ErrTooLate        error = Fail(http.StatusConflict, "daemon.cancel_late")  // Minecraft is stopping, or nothing would be undone
)

// Messages returns everything that err says: all the parts if it is a join, and
// the text as it is where there is no translation.
func Messages(err error) []i18n.Message {
	switch e := err.(type) {
	case nil:
		return nil
	case *Error:
		return e.Msgs
	case interface{ Message() i18n.Message }:
		return []i18n.Message{e.Message()}
	case interface{ Unwrap() []error }:
		var all []i18n.Message
		for _, part := range e.Unwrap() {
			all = append(all, Messages(part)...)
		}
		return all
	}
	if translatable(err) {
		return Messages(errors.Unwrap(err))
	}
	return []i18n.Message{{Key: "error.other", Args: []string{err.Error()}}}
}

// translatable reports whether there is a translation somewhere in err.
func translatable(err error) bool {
	var many *Error
	var one interface{ Message() i18n.Message }
	return errors.As(err, &many) || errors.As(err, &one)
}

// Text is everything that err says, in the language of p.
func Text(p *i18n.Printer, err error) string {
	var parts []string
	for _, m := range Messages(err) {
		parts = append(parts, p.M(m))
	}
	return strings.Join(parts, "; ")
}
