package instance

import (
	"errors"
	"io/fs"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// ProblemError is a problem with the server's files, with a translatable
// description. It wraps the cause, if there is one.
type ProblemError struct {
	Msg i18n.Message
	Err error
}

func (e *ProblemError) Error() string         { return i18n.New("en").M(e.Msg) }
func (e *ProblemError) Unwrap() error         { return e.Err }
func (e *ProblemError) Message() i18n.Message { return e.Msg }

func problem(key string, args ...string) error {
	return &ProblemError{Msg: i18n.Message{Key: key, Args: args}}
}

// unreadable reports that path could not be read or understood. It hides
// os.ErrNotExist, which callers could take for "there is no world yet".
func unreadable(path string, err error) error {
	reason := err
	var pe *fs.PathError
	if errors.As(err, &pe) {
		reason = pe.Err // the message already names the path
	}
	e := &ProblemError{Msg: i18n.Message{Key: "instance.unreadable", Args: []string{path, reason.Error()}}}
	if !errors.Is(err, fs.ErrNotExist) {
		e.Err = err
	}
	return e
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
	reason := err
	var pe *fs.PathError
	if errors.As(err, &pe) {
		reason = pe.Err
	}
	return &ProblemError{Msg: i18n.Message{Key: "instance.cannot_write", Args: []string{path, reason.Error()}}, Err: err}
}
