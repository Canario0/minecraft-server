// SPDX-License-Identifier: GPL-3.0-only

package editor

import (
	"io/fs"
	"syscall"
	"testing"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

func TestName(t *testing.T) {
	t.Setenv("VISUAL", "code --wait")
	t.Setenv("EDITOR", "nano")
	if got := Name(); got != "code --wait" {
		t.Errorf("got %q", got)
	}
	t.Setenv("VISUAL", "")
	if got := Name(); got != "nano" {
		t.Errorf("got %q", got)
	}
	t.Setenv("EDITOR", "")
	if got := Name(); got != "editor" && got != "vi" {
		t.Errorf("got %q", got)
	}
}

func TestFailedSaysWhyInTheWordsOfThePerson(t *testing.T) {
	t.Setenv("VISUAL", "")
	for body, want := range map[string]i18n.Message{
		"mcsctl-no-such-editor": {Key: "cli.editor_not_found", Args: []string{"mcsctl-no-such-editor"}},
		"exit 3;":               {Key: "cli.editor_exit", Args: []string{"exit 3;", "3"}},
		"kill -KILL $$;":        {Key: "cli.editor_killed", Args: []string{"kill -KILL $$;"}},
	} {
		t.Setenv("EDITOR", body)
		err := Command(t.TempDir()).Run()
		if got := Failed(err); got.Key != want.Key || len(got.Args) != len(want.Args) || got.Args[0] != want.Args[0] || got.Args[len(got.Args)-1] != want.Args[len(want.Args)-1] {
			t.Errorf("%s: got %+v from %v, want %+v", body, got, err, want)
		}
	}
	t.Setenv("EDITOR", "nano")
	got := Failed(&fs.PathError{Op: "fork/exec", Path: "/bin/sh", Err: syscall.EACCES})
	if got.Key != "cli.editor_failed" || got.Args[1] != "os.permission" {
		t.Errorf("got %+v", got)
	}
}
