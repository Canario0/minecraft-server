package instance

import (
	"errors"
	"io/fs"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// ProblemError is a problem with the server's files, with a translatable
// description. It wraps the cause, if there is one.
type ProblemError struct{ translatable }

// translatable is named apart because a field called Error would hide the method.
type translatable = i18n.Error

func problem(key string, args ...string) error {
	return &ProblemError{*i18n.NewError(nil, key, args...)}
}

// unreadable reports that path could not be read or understood. It hides
// os.ErrNotExist, which callers could take for "there is no world yet".
func unreadable(path string, err error) error {
	reason := i18n.Reason(err)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return &ProblemError{*i18n.NewError(err, "instance.unreadable", path, reason)}
}

// MismatchError means that the game versions of the manifest, the jar that Java
// would run and the world are not the same. World is empty when there is none,
// and Manifest when it was missing (see Reconstruct).
type MismatchError struct{ Manifest, Jar, World string }

func (e *MismatchError) Error() string { return i18n.New("en").M(e.Message()) }

func (e *MismatchError) Message() i18n.Message {
	switch {
	case e.Manifest == "":
		return i18n.Message{Key: "instance.mismatch_no_manifest", Args: []string{e.Jar, e.World}}
	case e.World == "":
		return i18n.Message{Key: "instance.mismatch_no_world", Args: []string{e.Manifest, e.Jar}}
	}
	return i18n.Message{Key: "instance.mismatch", Args: []string{e.Manifest, e.Jar, e.World}}
}

// unwritable reports that path could not be written. Unlike unreadable it keeps
// os.ErrExist visible, which callers rely on.
func unwritable(path string, err error) error {
	return &ProblemError{*i18n.NewError(err, "instance.cannot_write", path, i18n.Reason(err))}
}
