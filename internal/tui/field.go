// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/Canario0/minecraft-server/internal/logs"
)

// selectAllKey selects all that is written in a field.
const selectAllKey = "ctrl+a"

// textField is a line to write in whose text can be selected, but only all of it: the
// widget has no selection.
type textField struct {
	textinput.Model
	all bool // it is selected
}

// textMost is the most characters of any text in a field.
const textMost = 1 << 10

// newField is a field with value in it, of at most limit characters.
func newField(value string, limit int) textField {
	in := textinput.New()
	in.Prompt = ""
	in.SetVirtualCursor(false)
	in.KeyMap.Paste = key.NewBinding() // the terminal pastes
	in.SetStyles(textinput.Styles{Cursor: textinput.CursorStyle{Shape: tea.CursorBlock, Blink: true}})
	in.CharLimit = limit
	in.SetValue(value)
	in.CursorEnd()
	in.Focus()
	return textField{Model: in}
}

// oneLine is what is pasted, without its line breaks nor what cannot be shown.
func oneLine(text string) string {
	return logs.Sanitize(strings.Join(strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' }), " "))
}

func (f *textField) selectAll() {
	f.all = f.Value() != ""
	f.CursorEnd()
}

// take gives a key or a paste to the field. What is written takes the place of what is
// selected, and any other key only drops the selection.
func (f *textField) take(msg tea.Msg) (cmd tea.Cmd) {
	selected := f.all
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if msg.String() == selectAllKey {
			f.selectAll()
			return nil
		}
		selected = selected && typed(msg)
	case tea.PasteMsg:
		selected = selected && msg.Content != ""
	}
	if selected {
		f.SetValue("")
	}
	f.all = false
	f.Model, cmd = f.Update(msg)
	return cmd
}

// fitTo makes the field w wide, and returns what is seen of it: without the padding of the
// widget, but with the spaces at the end of the text up to the cursor.
func (f *textField) fitTo(w int) string {
	f.SetWidth(w)
	f.Model, _ = f.Update(nil) // so that it looks at the width
	text := strings.TrimRight(f.View(), " ")
	if c := f.Cursor(); c != nil {
		text += strings.Repeat(" ", max(0, c.X-width(text)))
	}
	return text
}

// prompt is the field after label, in a row w wide, with the cursor where it is in it.
func (f *textField) prompt(label string, w int) block {
	value := fit(f.fitTo(max(1, w-width(label)-1)), w-width(label))
	b := block{rows: []string{f.marked(label+value, value, width(label), false)}}
	if cursor := f.Cursor(); cursor != nil {
		cursor.X = min(cursor.X+width(label), w-1)
		b.cursor = cursor
	}
	return b
}

// marked shows the selection in row, where value begins at x. In a row that is reversed
// already, as that of the focus, what is selected is not.
func (f *textField) marked(row, value string, x int, reversed bool) string {
	if !f.all {
		return row
	}
	style := lipgloss.NewStyle().Reverse(!reversed).Underline(reversed)
	return lipgloss.StyleRanges(row, lipgloss.NewRange(x, x+width(value), style))
}
