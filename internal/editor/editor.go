// SPDX-License-Identifier: GPL-3.0-only

// Package editor opens a file in the editor of the person, for the command line and
// the TUI alike.
package editor

import (
	"errors"
	"os"
	"os/exec"
	"strconv"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// Name is $VISUAL, $EDITOR, editor or vi, the first that there is. The variables can
// have options, as in "code --wait".
func Name() string {
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
		if _, err := exec.LookPath("editor"); err == nil { // Debian's choice
			editor = "editor"
		}
	}
	return editor
}

// Command opens path in the editor that Name gives, through the shell, which splits
// its options.
func Command(path string) *exec.Cmd {
	return exec.Command("/bin/sh", "-c", Name()+` "$1"`, "sh", path)
}

// notFound is the code with which the shell says that there is no such command.
const notFound = 127

// Failed says why the editor that Name gives failed with err, the error of running
// Command, in words that are translated.
func Failed(err error) i18n.Message {
	name := Name()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == notFound:
		return i18n.Message{Key: "cli.editor_not_found", Args: []string{name}}
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return i18n.Message{Key: "cli.editor_exit", Args: []string{name, strconv.Itoa(exit.ExitCode())}}
	case errors.As(err, &exit): // ended by a signal
		return i18n.Message{Key: "cli.editor_killed", Args: []string{name}}
	}
	return i18n.Message{Key: "cli.editor_failed", Args: []string{name, i18n.Known(err)}}
}
