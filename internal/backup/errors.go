// SPDX-License-Identifier: GPL-3.0-only

package backup

import (
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
)

// Error is what the package fails with, so that others can tell it from other errors.
type Error struct{ translatable }

// translatable is named apart because a field called Error would hide the method.
type translatable = i18n.Error

func fail(err error, key string, args ...string) error {
	return &Error{*i18n.NewError(err, key, args...)}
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
