package backup

import (
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
)

// shown is a name from a folder or an archive as it can be shown to a person.
func shown(name string) string { return logs.Sanitize(name) }

// cannotRead is err, which happened reading name, in the words of the person.
func cannotRead(name string, err error) error {
	return i18n.NewError(err, "backup.cannot_read", shown(name), i18n.Known(err))
}

// cannotExtract is err, which happened writing name, in the words of the person.
func cannotExtract(name string, err error) error {
	return i18n.NewError(err, "backup.cannot_extract", shown(name), i18n.Known(err))
}

func unsafeEntry(name string) error { return i18n.NewError(nil, "backup.unsafe_entry", shown(name)) }
