package backup

import (
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
)

// Error is a problem with a translatable description, as the other packages have.
type Error struct {
	Msg i18n.Message
	Err error // may be nil
}

func (e *Error) Error() string         { return i18n.New("en").M(e.Msg) }
func (e *Error) Unwrap() error         { return e.Err }
func (e *Error) Message() i18n.Message { return e.Msg }

// Detail is what the system said, in English, for the log of the service; the person
// gets Msg.
func (e *Error) Detail() string {
	if e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func fail(err error, key string, args ...string) error {
	return &Error{Msg: i18n.Message{Key: key, Args: args}, Err: err}
}

// shown is a name from a folder or an archive as it can be shown to a person.
func shown(name string) string { return logs.Sanitize(name) }

// cannotRead is err, which happened reading name, in the words of the person.
func cannotRead(name string, err error) error {
	return fail(err, "backup.cannot_read", shown(name), i18n.Known(err))
}

// cannotExtract is err, which happened writing name, in the words of the person.
func cannotExtract(name string, err error) error {
	return fail(err, "backup.cannot_extract", shown(name), i18n.Known(err))
}

func unsafeEntry(name string) error { return fail(nil, "backup.unsafe_entry", shown(name)) }
