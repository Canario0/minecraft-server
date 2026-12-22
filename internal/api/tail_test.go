// SPDX-License-Identifier: GPL-3.0-only

package api

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Canario0/minecraft-server/internal/logs"
)

// tailLog is a log whose lines are its positions.
type tailLog struct {
	lines   []string
	follows int
}

var errEnough = errors.New("enough")

func (l *tailLog) Status(context.Context) (Status, error) { return Status{}, nil }

// Follow loses its place after the first line the first time, and later ends after
// what there is.
func (l *tailLog) Follow(_ context.Context, at logs.Cursor, emit func(logs.Line) error) error {
	l.follows++
	for i := int(at.Offset); i < len(l.lines); i++ {
		if err := emit(logs.Line{Text: l.lines[i], At: logs.Cursor{File: "latest.log", Offset: int64(i + 1)}}); err != nil {
			return err
		}
		if l.follows == 1 {
			return logs.ErrStale
		}
	}
	return errEnough
}

func (l *tailLog) end(context.Context) (logs.Page, error) {
	return logs.Page{Next: logs.Cursor{File: "latest.log", Offset: int64(len(l.lines))}}, nil
}

// What is written after it says that lines may be missing is not missing.
func TestTailShowsWhatComesAfterTheWarning(t *testing.T) {
	l := &tailLog{lines: []string{"1"}}
	var shown []string
	tail := Tail{
		Client: l,
		End:    l.end,
		Reset:  func(logs.Page) error { return nil },
		Line:   func(line logs.Line) error { shown = append(shown, line.Text); return nil },
		Lost:   func() { t.Error("lost") },
		Back:   func() { t.Error("back") },
		Stale: func() {
			shown = append(shown, "warning")
			l.lines = append(l.lines, "2") // somebody reads it, and Minecraft writes
		},
	}
	if err := tail.Run(t.Context(), &logs.Cursor{File: "latest.log"}); err != errEnough {
		t.Fatal(err)
	}
	if want := []string{"1", "warning", "2"}; !slices.Equal(shown, want) {
		t.Errorf("%q, want %q", shown, want)
	}
}
