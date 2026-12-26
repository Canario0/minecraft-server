// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

const ms = time.Millisecond

// ask is a pop-up of two buttons: the first closes it, and then says that it was pressed.
type ask struct {
	id     string
	red    bool
	chosen func(m *model, label string) tea.Cmd
}

func (a *ask) next(*model) dialog { return a }

func (a *ask) sheet(*model) sheet {
	s := sheet{id: a.id, title: "Which one?", text: []para{{text: a.id}, {}}}
	for i, l := range []string{"Neither", "This one"} {
		s.buttons = append(s.buttons, button{label: l, danger: a.red && i == 1, press: func(m *model) tea.Cmd { return a.chosen(m, l) }})
	}
	return s
}

// twoAsks shows a pop-up whose second button opens another one just like it, which is red
// or not, and what has been pressed in that one.
func twoAsks(t *testing.T, red bool) (r *rig, pressed *[]string) {
	t.Helper()
	r = newRig(t, newService(), "en", 80, 24)
	r.until("a status", r.m.online)
	pressed = new([]string)
	second := &ask{id: "second", red: red, chosen: func(_ *model, l string) tea.Cmd { *pressed = append(*pressed, l); return nil }}
	first := &ask{id: "first", chosen: func(m *model, _ string) tea.Cmd { return m.open(second) }}
	r.act(func(m *model) tea.Cmd { return m.open(first) })
	r.pass(time.Second)
	return r, pressed
}

// The second click of a double one, and a key that is still held down, press nothing in
// the pop-up that the first one opened.
func TestWhatOpensAPopupDoesNotAnswerIt(t *testing.T) {
	t.Parallel()
	for _, red := range []bool{false, true} {
		for _, gap := range []time.Duration{0, 100 * ms, 200 * ms, 390 * ms} {
			r, pressed := twoAsks(t, red)
			x, y := r.find("This one")
			r.down(x, y)
			r.up(x, y)
			r.shows("second")
			r.pass(gap)
			r.down(x, y)
			r.up(x, y)
			if len(*pressed) != 0 {
				t.Errorf("red %v: a double click of %v presses %q", red, gap, *pressed)
			}
		}
		for _, key := range []string{"enter", "space"} {
			for _, first := range []time.Duration{0, 250 * ms, 500 * ms, 660 * ms} {
				r, pressed := twoAsks(t, red)
				r.keys("right")
				r.pass(time.Second)
				r.keys(key)
				r.shows("second")
				r.pass(first)
				for range 50 {
					r.keys(key)
					r.pass(33 * ms)
				}
				if len(*pressed) != 0 {
					t.Errorf("red %v: %s held down presses %q", red, key, *pressed)
				}
				r.pass(time.Second)
				r.keys(key)
				if got := strings.Join(*pressed, ","); got != "Neither" {
					t.Errorf("red %v: %s after a pause presses %q", red, key, got)
				}
			}
		}
	}
}

// What the person has opened, without a red button, is answered at once with other keys;
// a red button, or a pop-up that has come by itself, waits as long as always.
func TestPopupsOpenedByThePerson(t *testing.T) {
	t.Parallel()
	for _, red := range []bool{false, true} {
		r, pressed := twoAsks(t, red)
		r.keys("right")
		r.pass(time.Second)
		r.keys("enter")
		r.pass(150 * ms)
		r.keys("right")
		r.pass(150 * ms)
		r.keys("enter")
		if got := len(*pressed) == 1; got == red {
			t.Errorf("red %v: pressed %q", red, *pressed)
		}
	}
	for _, harmless := range []bool{false, true} {
		r, pressed := twoAsks(t, false)
		r.act(func(m *model) tea.Cmd {
			return m.open(&ask{id: "itself", red: !harmless, chosen: func(_ *model, l string) tea.Cmd { *pressed = append(*pressed, l); return nil }})
		})
		r.pass(690 * ms)
		r.click("This one")
		if len(*pressed) != 0 {
			t.Errorf("harmless %v: pressed %q before the wait", harmless, *pressed)
		}
		r.shows("Too soon")
		r.pass(20 * ms)
		r.click("This one")
		if len(*pressed) != 1 {
			t.Errorf("harmless %v: not pressed after the wait", harmless)
		}
	}
}

// Clicks on a red button never count before its wait is over, and do after it, however
// many there were before.
func TestClicksTooSoonDoNotWaitAgain(t *testing.T) {
	t.Parallel()
	for _, gap := range []time.Duration{100 * ms, 200 * ms, 400 * ms, 650 * ms} {
		r, pressed := twoAsks(t, true)
		r.click("Neither")
		x, y := r.find("This one")
		since := time.Duration(0)
		for len(*pressed) == 0 && since < 3*time.Second {
			r.pass(gap)
			since += gap
			r.down(x, y)
			r.up(x, y)
		}
		if since < r.m.t.answer || since >= r.m.t.answer+gap {
			t.Errorf("each %v: pressed after %v", gap, since)
		}
	}
}

// writing is in the settings with the message of the server list being written, with spaces
// and exclamation marks.
func writing(t *testing.T, s *service, lang string) *rig {
	t.Helper()
	r := inSettings(t, s, lang, 80, 24)
	r.toSetting("motd")
	r.keys("enter")
	r.types(" now! with spaces!")
	r.text()
	return r
}

var draftWords = map[string]struct{ save, discard, title, summary, discarded string }{
	"en": {"  Save  ", "  Discard  ", "Save the changes?", " Summ. ", "1 change discarded: Server list message."},
	"es": {"  Guardar  ", "  Descartar  ", "¿Guardar los cambios?", " Resu. ", "1 cambio descartado: Mensaje de la lista de servidores."},
}

// Whoever clicks a tab with a draft, and then Save or Discard again and again until it
// answers, gets an answer.
func TestSaveTheChangesWithTheMouse(t *testing.T) {
	t.Parallel()
	for lang, words := range draftWords {
		for _, label := range []string{words.save, words.discard} {
			for _, gap := range []time.Duration{200 * ms, 400 * ms, 650 * ms} {
				t.Run(fmt.Sprint(lang, label, gap), func(t *testing.T) {
					t.Parallel()
					s := newService()
					r := writing(t, s, lang)
					r.click(words.summary)
					r.shows(words.title)
					clicks := 0
					for r.m.popup != nil && clicks < 8 {
						r.pass(gap)
						r.click(label)
						clicks++
					}
					if most := int((r.m.t.answer + gap - 1) / gap); clicks > most {
						t.Errorf("%d clicks, want at most %d", clicks, most)
					}
					r.until("gone", func() bool { return r.m.screen == summary && len(r.m.settings.draft) == 0 })
					if saved := s.batches() == 1; saved != (label == words.save) {
						t.Errorf("saved %v", saved)
					}
				})
			}
		}
	}
}

// Discard says what it has discarded, however it is pressed and also while it is written.
func TestDiscardAlwaysSaysIt(t *testing.T) {
	t.Parallel()
	for lang, words := range draftWords {
		for name, discard := range map[string]func(r *rig){
			"a click":             func(r *rig) { r.click(words.discard) },
			"a click after Enter": func(r *rig) { r.keys("enter"); r.click(words.discard) },
			"Enter":               func(r *rig) { r.keys("tab", "tab", "enter") },
			"Space":               func(r *rig) { r.keys("tab", "tab", "space") },
			"a click, back as it was": func(r *rig) {
				r.keys("enter", "enter")
				for range len(" now! with spaces!") {
					r.keys("backspace")
				}
				r.click(words.discard)
			},
		} {
			r := writing(t, newService(), lang)
			before := r.m.settings.seen["motd"]
			discard(r)
			st := &r.m.settings
			if len(st.draft) != 0 || st.edit != nil || st.button != noButton || r.m.note.text != words.discarded {
				t.Errorf("%s, %s: draft %v, writing %v, note %q", lang, name, st.draft, st.edit != nil, r.m.note.text)
			}
			r.shows(before)
		}
	}
}

// Space presses the button with the focus in a pop-up, and what is under it does not get
// the Space that is still held down.
func TestSpacePressesInAPopup(t *testing.T) {
	t.Parallel()
	for lang, words := range draftWords {
		for i, label := range []string{"Cancel", words.save, words.discard} {
			s := newService()
			r := writing(t, s, lang)
			r.keys("tab", "shift+tab", "shift+tab", "1") // to the tabs, and to another one
			r.shows(words.title)
			for range i {
				r.keys("right")
			}
			r.pass(r.m.t.answer)
			r.keys("space")
			if r.m.popup != nil {
				t.Fatalf("%s, %s: not pressed\n%s", lang, label, r.text())
			}
			r.until("the answer", func() bool { return r.m.settings.sending == nil })
			if left, draft := r.m.screen == summary, len(r.m.settings.draft) != 0; left != (i > 0) || draft != (i == 0) || (s.batches() == 1) != (i == 1) {
				t.Errorf("%s, %s: left %v, draft %v, %d saved", lang, label, left, draft, s.batches())
			}
		}
	}
	// The box that has the focus under it stays as it is.
	r := inSettings(t, newService(), "en", 80, 24)
	r.toSetting("white-list")
	r.act(func(m *model) tea.Cmd {
		return m.open(&ask{id: "over", chosen: func(m *model, _ string) tea.Cmd { m.close(); return nil }})
	})
	r.pass(time.Second)
	for range 40 {
		r.keys("space")
		r.pass(33 * ms)
	}
	if r.m.popup != nil || len(r.m.settings.draft) != 0 {
		t.Errorf("held down: draft %v", r.m.settings.draft)
	}
	r.pass(time.Second)
	r.keys("space")
	if len(r.m.settings.draft) != 1 {
		t.Error("Space does nothing after a pause")
	}
}

// Space presses the buttons at the foot of the tabs and of the onboarding too.
func TestSpacePressesTheFoot(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		s := newService()
		r := inSettings(t, s, lang, 80, 24)
		r.toSetting("white-list")
		r.keys("space", "tab", "tab")
		for range 40 { // held down, it does not change the box that gets the focus back
			r.keys("space")
			r.pass(33 * ms)
		}
		if len(r.m.settings.draft) != 0 || s.batches() != 0 {
			t.Errorf("%s: Discard: %v", lang, r.m.settings.draft)
		}
		r.toSetting("difficulty")
		r.keys("right", "tab", "space")
		r.until("saved", func() bool { return r.m.settings.sending == nil && s.batches() == 1 })

		b := newService()
		typical(b)
		b.waits["backup"] = make(chan struct{})
		r = newRig(t, b, lang, 80, 24)
		r.until("a status", r.m.online)
		r.keys("5")
		r.until("the backups", func() bool { return r.m.backups.loaded })
		r.text()
		r.keys("space") // on a backup it is not a button
		if r.m.popup != nil {
			t.Fatalf("%s: Space on a backup opens %T", lang, r.m.popup.dialog)
		}
		r.keys("tab", "space")
		r.until("its name", func() bool { return r.m.popup != nil })
		r.pass(time.Second)
		r.keys("enter")
		r.until("the backup", func() bool { return b.called("backup") == 1 && r.m.popup != nil })

		u := newService()
		r = newRig(t, u, lang, 80, 24)
		r.until("a status", r.m.online)
		r.keys("6")
		r.until("the updates", func() bool { return r.m.updates.loaded })
		r.keys("space")
		if !r.m.updates.checking {
			t.Errorf("%s: Space does not check", lang)
		}

		o := newRig(t, newSetupService(), lang, 80, 24)
		o.shows(stepText(lang, 1))
		o.keys("tab", "space")
		o.shows(stepText(lang, 2))
		o.keys("tab", "tab")
		o.pass(time.Second)
		o.keys("space") // Back
		o.shows(stepText(lang, 1))
	}
}

// Ctrl+A selects all that is in a field, and shows it: what is written or pasted then
// takes its place, Backspace and Delete empty it, and a key that moves only drops it.
func TestSelectAll(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		for name, f := range map[string]struct {
			open  func() *rig
			value func(r *rig) string
		}{
			"a setting": {
				func() *rig {
					r := inSettings(t, newService(), lang, 80, 24)
					r.toSetting("motd")
					r.keys("enter")
					return r
				},
				func(r *rig) string { return r.m.settings.edit.input.Value() }},
			"a setting, not being written": {
				func() *rig { r := inSettings(t, newService(), lang, 80, 24); r.toSetting("motd"); return r },
				func(r *rig) string {
					if e := r.m.settings.edit; e != nil {
						return e.input.Value()
					}
					return r.m.settings.seen["motd"]
				}},
			"the onboarding": {
				func() *rig {
					r := newRig(t, newSetupService(), lang, 80, 24)
					r.shows(stepText(lang, 1))
					for step := 2; step <= 5; step++ {
						r.onward(step - 1)
						r.shows(stepText(lang, step))
					}
					r.keys("down", "down")
					r.types("Steve")
					return r
				},
				func(r *rig) string { return r.m.ob.admin.Value() }},
			"a pop-up": {
				func() *rig {
					s := newService()
					restorable("26.2")(s)
					r := toRestore(t, s, lang, 80, 24)
					r.until("the field", func() bool { return r.m.popup.field })
					r.types("26.3")
					return r
				},
				func(r *rig) string { return r.m.popup.input.Value() }},
			"the filter": {
				func() *rig {
					r := newRigOn(t, newService(), lang, 80, 24, console)
					r.keys("ctrl+f")
					r.types("line")
					return r
				},
				func(r *rig) string { return r.m.console.filter.Value() }},
		} {
			where := lang + ", " + name
			for _, profile := range []colorprofile.Profile{colorprofile.TrueColor, colorprofile.ASCII} {
				r := f.open()
				r.send(tea.ColorProfileMsg{Profile: profile})
				had := f.value(r)
				if had == "" {
					t.Fatalf("%s: nothing to select", where)
				}
				if name != "a setting, not being written" {
					before := r.m.View()
					r.keys("ctrl+a")
					if after := r.m.View(); ansi.Strip(after.Content) != ansi.Strip(before.Content) || r.inField() != had {
						t.Errorf("%s: %q is shown as selected, want %q\n%s", where, r.inField(), had, ansi.Strip(after.Content))
					}
				}
			}
			for _, tt := range []struct {
				name string
				do   func(r *rig)
				want func(had string) string
			}{
				{"writing", func(r *rig) { r.types("ab") }, func(string) string { return "ab" }},
				{"pasting", func(r *rig) { r.send(tea.PasteMsg{Content: "new"}) }, func(string) string { return "new" }},
				{"backspace", func(r *rig) { r.keys("backspace") }, func(string) string { return "" }},
				{"delete", func(r *rig) { r.send(tea.KeyPressMsg{Code: tea.KeyDelete}) }, func(string) string { return "" }},
				{"twice", func(r *rig) { r.keys("ctrl+a", "x") }, func(string) string { return "x" }},
				{"empty, and writing", func(r *rig) { r.keys("backspace", "ctrl+a", "x", "y") }, func(string) string { return "xy" }},
			} {
				r := f.open()
				had := f.value(r)
				r.keys("ctrl+a")
				if got := f.value(r); got != had {
					t.Fatalf("%s: Ctrl+A leaves %q", where, got)
				}
				tt.do(r)
				if got := f.value(r); got != tt.want(had) {
					t.Errorf("%s, %s: %q, want %q", where, tt.name, got, tt.want(had))
				}
			}
			if name == "a pop-up" { // no cursor to move: → goes to the buttons
				r := f.open()
				r.keys("ctrl+a", "right")
				r.types("4")
				if got := f.value(r); got != "26.34" {
					t.Errorf("%s: → does not drop the selection: %q", where, got)
				}
				continue
			}
			r := f.open()
			had := f.value(r)
			r.keys("ctrl+a", "left", "x")
			if got, want := f.value(r), had[:len(had)-1]+"x"+had[len(had)-1:]; got != want {
				t.Errorf("%s: ← does not drop the selection: %q, want %q", where, got, want)
			}
		}
	}
}

// A field that is left does not come back with its text selected.
func TestSelectionIsLeftWithTheField(t *testing.T) {
	t.Parallel()
	r := newRig(t, newSetupService(), "en", 80, 24)
	r.shows(stepText("en", 1))
	for step := 2; step <= 5; step++ {
		r.onward(step - 1)
		r.shows(stepText("en", step))
	}
	r.keys("down", "down")
	r.types("Steve")
	r.keys("ctrl+a", "up", "down", "x")
	if got := r.m.ob.admin.Value(); got != "Stevex" {
		t.Errorf("with the keys: %q", got)
	}
	r.keys("ctrl+a")
	r.click("Steve")
	r.keys("y")
	if got := r.m.ob.admin.Value(); got != "Stevexy" {
		t.Errorf("with the mouse: %q", got)
	}
}

// In the line of the Console Ctrl+A goes to the beginning, as in any shell.
func TestCtrlAInTheConsole(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, newService(), "en", 80, 24, console)
	r.types("list")
	r.keys("ctrl+a", "x")
	if got := r.m.console.input.Value(); got != "xlist" {
		t.Errorf("%q", got)
	}
}

// Enter held down is the same key on the terminals that send its text with it.
func TestHeldEnterWithItsText(t *testing.T) {
	t.Parallel()
	enter := tea.KeyPressMsg{Code: tea.KeyEnter, Text: "\r"}
	r, pressed := twoAsks(t, false)
	r.send(enter)
	r.shows("second")
	r.pass(500 * ms)
	r.send(enter)
	if len(*pressed) != 0 {
		t.Errorf("it presses %q", *pressed)
	}
}

// Where there is room, the bar says it while a setting is written.
func TestBarSaysSelectAll(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string]string{"en": "Ctrl+A select all", "es": "Ctrl+A elegir todo"} {
		r := inSettings(t, newService(), lang, 100, 24)
		r.toSetting("motd")
		r.keys("enter")
		r.shows(want)
		r.click(want)
		r.keys("x")
		if got := r.m.settings.edit.input.Value(); got != "x" {
			t.Errorf("%s: a click on it leaves %q", lang, got)
		}
	}
}

// inField is what the screen marks as selected in the row of the cursor: what is reversed there, or, in a
// field that is reversed because it has the focus, what is not.
func (r *rig) inField() string {
	page := r.m.page()
	if page.cursor == nil {
		return ""
	}
	canvas := lipgloss.NewCanvas(r.m.width, 1)
	canvas.Compose(lipgloss.NewLayer(page.rows[page.cursor.Y]))
	marked := func(x int) bool { return canvas.CellAt(x, 0).Style.Attrs&uv.AttrReverse != 0 }
	item := page.cursor.X < r.m.width && marked(page.cursor.X) // the end of the field
	text := ""
	for x := page.cursor.X - 1; x >= 0; x-- {
		c := canvas.CellAt(x, 0)
		if c.Width == 0 { // the rest of a wide one
			continue
		}
		if marked(x) == item {
			break
		}
		text = c.Content + text
	}
	return text
}

// What is selected is all that is seen of the text: also its spaces at the ends, wide
// characters, and the end of one that does not fit.
func TestWhatIsSelected(t *testing.T) {
	t.Parallel()
	for _, text := range []string{" ", "   ", " two ends  ", "日本語 servidor", "ñandú é", strings.Repeat("0123456789 ", 12) + "end"} {
		for _, size := range [][2]int{{80, 24}, {40, 10}} {
			for name, r := range map[string]*rig{
				"setting": inSettings(t, newService(), "en", size[0], size[1]),
				"filter":  newRigOn(t, newService(), "en", size[0], size[1], console),
			} {
				if name == "filter" {
					r.keys("ctrl+f")
				} else {
					r.toSetting("motd")
					r.keys("ctrl+a", "backspace")
				}
				r.send(tea.PasteMsg{Content: text})
				r.keys("ctrl+a")
				if got := r.inField(); got != text && (len(text) < 100 && size[0] > 40 || len(got) < 5 || !strings.HasSuffix(text, got)) {
					t.Errorf("%s %v: %q is shown as selected of %q\n%s", name, size, got, text, r.text())
				}
				if r.keys("left"); r.inField() == text {
					t.Errorf("%s %v: %q is still shown as selected", name, size, text)
				}
			}
		}
	}
}

// The filter does not keep its text selected when it is left for another tab.
func TestFilterIsLeftWithItsSelection(t *testing.T) {
	t.Parallel()
	for name, leave := range map[string]func(r *rig){
		"mouse":     func(r *rig) { r.click(" Settings "); r.click(" 2 Console ") },
		"keys":      func(r *rig) { r.keys("shift+tab", "tab") },
		"scrolling": func(r *rig) { r.keys("pgup") },
	} {
		r := newRigOn(t, newService(), "en", 100, 24, console)
		r.keys("ctrl+f")
		r.types("line")
		r.keys("ctrl+a")
		leave(r)
		r.keys("s")
		if got := r.m.console.filter.Value(); got != "lines" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// A Space that is written is not lost because Enter has just closed a pop-up over the line.
func TestSpaceIsTextInTheConsole(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, newService(), "en", 80, 24, console)
	r.until("a status", r.m.online)
	r.keys("ctrl+s")
	r.pass(time.Second)
	r.keys("enter")
	if r.m.popup != nil {
		t.Fatal("it is open")
	}
	r.types(" say hi")
	if got := r.m.console.input.Value(); got != " say hi" {
		t.Errorf("%q", got)
	}
}

// insists clicks on a cell that does not move until done, at most 20 times.
func (r *rig) insists(x, y int, gap time.Duration, done func() bool) (clicks int) {
	for clicks < 20 && !done() {
		r.pass(gap)
		r.down(x, y)
		r.up(x, y)
		clicks++
	}
	return clicks
}

var insisting = []time.Duration{100 * ms, 200 * ms, 250 * ms, 300 * ms, 450 * ms, 650 * ms}

// The clicks that go on where the one that opened a pop-up was do not press what loses
// something in it, until there is a pause: the old backups stay.
func TestInsistingDoesNotDeleteBackups(t *testing.T) {
	t.Parallel()
	// insist opens the question from a place of the button that offers it, and goes on
	// clicking there. It is not ok if the button that deletes is not under the pointer.
	insist := func(lang string, size [2]int, n int, dir string, right bool, gap time.Duration) (ok bool) {
		s := newService()
		s.backs().items = someBackups(n, backup.Automatic)
		offer := &api.FreeOffer{Bytes: 1 << 30}
		for _, i := range s.backs().items {
			offer.IDs = append(offer.IDs, i.ID)
		}
		r := newRig(t, s, lang, size[0], size[1])
		r.until("a status", r.m.online)
		why := msg("backup.no_space", dir, i18n.Size(2<<30), i18n.Size(1<<30), i18n.Size(2<<30))
		r.act(func(m *model) tea.Cmd {
			return m.open(&blocked{title: "Restore backup", problems: []i18n.Message{why}, free: offer})
		})
		r.pass(time.Second)
		page := r.m.page()
		i := slices.IndexFunc(page.zones, func(z zone) bool { return z.do == pressButton && z.button == 1 })
		if i < 0 {
			return false // it does not fit
		}
		x, y := page.zones[i].x0+2, page.zones[i].y
		if right {
			x = page.zones[i].x1() - 2
		}
		r.down(x, y)
		r.up(x, y)
		page = r.m.page()
		if z := page.at(x, y); z.do != pressButton || z.button != 1 {
			return false
		}
		clicks := r.insists(x, y, gap, func() bool { return r.m.popup == nil })
		where := fmt.Sprintf("%s %v, %d backups, each %v", lang, size, n, gap)
		switch gone := r.m.popup == nil; {
		case gone && gap < r.m.t.answer:
			t.Errorf("%s: deleted at click %d", where, clicks+1)
		case !gone && gap >= r.m.t.answer:
			t.Errorf("%s: never answered", where)
		case gone:
			r.until("deleted", func() bool { return len(s.freedBackups()) > 0 })
		}
		return true
	}
	places := map[[2]int]int{}
	for _, lang := range []string{"en", "es"} {
		for _, size := range [][2]int{{80, 24}, {100, 30}, {60, 18}, {40, 16}, {30, 20}} {
			for _, dir := range []string{"/b", "/var/lib/mcsctl/backups"} { // the rows of the first one
				for n := range 6 {
					for _, right := range []bool{false, true} {
						if !insist(lang, size, n+1, dir, right, 800*ms) {
							continue
						}
						places[size]++
						for _, gap := range insisting {
							insist(lang, size, n+1, dir, right, gap)
						}
					}
				}
			}
		}
	}
	if len(places) < 4 {
		t.Errorf("only under the pointer at %v", places)
	}
}

// Whoever insists on Save does not open the server to anybody without a pause, and is
// answered after it.
func TestInsistingDoesNotOpenTheServer(t *testing.T) {
	t.Parallel()
	for lang, words := range draftWords {
		under := 0 // of the places of Save, those where what opens the server comes
		for _, size := range [][2]int{{80, 24}, {60, 18}, {40, 24}, {40, 16}} {
			for _, dx := range []int{0, 3, 6} {
				for _, gap := range append([]time.Duration{750 * ms}, insisting...) {
					where := fmt.Sprintf("%s %v +%d, each %v", lang, size, dx, gap)
					s := newService()
					r := inSettings(t, s, lang, size[0], size[1])
					r.toSetting("online-mode")
					r.keys("space")
					r.keys("shift+tab")
					r.act(func(m *model) tea.Cmd { return m.leaveFor(summary) })
					r.shows(words.title)
					r.pass(time.Second)
					x, y := r.find(words.save)
					x += dx
					r.down(x, y)
					r.up(x, y)
					if _, ok := r.m.popup.dialog.(opening); !ok {
						t.Fatalf("%s: %T", where, r.m.popup.dialog)
					}
					page := r.m.page()
					if z := page.at(x, y); z.do != pressButton || z.button != 1 {
						continue
					}
					under++
					clicks := r.insists(x, y, gap, func() bool { return r.m.popup == nil })
					if gap < r.m.t.answer {
						if r.m.popup == nil {
							t.Fatalf("%s: opened at click %d", where, clicks+1)
						}
						if !strings.Contains(r.text(), map[string]string{"en": "Too soon", "es": "Demasiado pronto"}[lang]) {
							t.Errorf("%s: it does not say why\n%s", where, r.text())
						}
						r.pass(r.m.t.answer)
						r.down(x, y)
						r.up(x, y)
					} else if clicks > 1 {
						t.Errorf("%s: %d clicks", where, clicks)
					}
					r.until("saved", func() bool { return r.m.popup == nil && s.batches() == 1 })
				}
			}
		}
		if under < len(insisting)+1 {
			t.Errorf("%s: only %d under the pointer", lang, under)
		}
	}
}

// What loses or opens something has the whole wait, also when the person opens it.
func TestWhatLosesSomethingWaits(t *testing.T) {
	t.Parallel()
	for name, d := range map[string]func(r *rig) dialog{
		"old backups": func(r *rig) dialog { return freeAsk{offer: &api.FreeOffer{IDs: []string{"a"}, Bytes: 1 << 20}} },
		"a backup":    func(r *rig) dialog { return deleteAsk{r.m.backups.rows[0].ID} },
		"opening": func(r *rig) dialog {
			r.m.settings.draft["online-mode"] = "false"
			return opening{values: map[string]string{"online-mode": "false"}}
		},
		"a draft": func(r *rig) dialog {
			r.m.settings.draft["difficulty"] = "hard"
			return unsavedChanges{func(*model) tea.Cmd { return nil }}
		},
	} {
		s := newService()
		typical(s)
		r := inBackups(t, s, "en", 80, 24)
		var d2 dialog = d(r)
		r.act(func(m *model) tea.Cmd {
			return m.open(&ask{id: "first", chosen: func(m *model, _ string) tea.Cmd { return m.open(d2) }})
		})
		r.pass(time.Second)
		r.keys("enter")
		p := r.m.popup
		r.pass(150 * ms)
		r.keys("right", "right")
		r.pass(500 * ms)
		r.keys("enter")
		if r.m.popup != p {
			t.Errorf("%s: answered after 650 ms", name)
		}
	}
}

// Nothing moves when it says that something was pressed too soon, nor when it stops.
func TestTooSoonMovesNothing(t *testing.T) {
	t.Parallel()
	open := map[string]func(r *rig) dialog{
		"unsaved": func(r *rig) dialog {
			r.m.settings.draft["difficulty"] = "hard"
			return unsavedChanges{func(*model) tea.Cmd { return nil }}
		},
		"menu":        func(*rig) dialog { return menu{} },
		"stop":        func(r *rig) dialog { return newConfirm(r.m, "stop") },
		"maintenance": func(r *rig) dialog { return &maintenanceDialog{known: true, warn: "10s"} },
		"backup":      func(r *rig) dialog { return backupMenu{r.m.backups.rows[0].ID} },
		"delete":      func(r *rig) dialog { return deleteAsk{r.m.backups.rows[0].ID} },
		"old backups": func(r *rig) dialog { return freeAsk{offer: &api.FreeOffer{IDs: []string{"a", "b"}, Bytes: 1 << 20}} },
		"versions":    func(*rig) dialog { return &versionPick{versions: []string{"26.2", "26.1"}} },
		"following":   func(*rig) dialog { return &opRun{kind: "backup", id: "x"} },
		"a word":      func(*rig) dialog { return &deleteDialog{plan: api.DeletePlan{Dir: "/m", Backups: "/b"}} },
	}
	seen := 0
	for name, d := range open {
		for lang, early := range map[string]string{"en": "Too soon", "es": "Demasiado pron"} {
			for _, size := range [][2]int{{100, 30}, {80, 24}, {60, 18}, {40, 24}, {40, 16}, {40, 12}, {40, 11}, {40, 10}, {30, 20}, {30, 12}, {20, 24}} {
				s := newService()
				typical(s)
				r := newRig(t, s, lang, size[0], size[1])
				r.until("a status", r.m.online)
				r.keys("5")
				r.until("the backups", func() bool { return r.m.backups.loaded })
				r.until("the players", func() bool { return r.m.players.answered && !r.m.players.asking })
				r.act(func(m *model) tea.Cmd { return m.open(d(r)) })
				before := r.m.page().zones
				i := slices.IndexFunc(before, func(z zone) bool { return z.do == pressButton })
				if i < 0 {
					continue // it does not fit
				}
				seen++
				text := r.text()
				r.pass(100 * ms)
				r.down(before[i].x0+1, before[i].y)
				where := fmt.Sprintf("%s %s %v", name, lang, size)
				if !strings.Contains(r.text(), early[:8]) {
					t.Errorf("%s: it does not say it\n%s", where, r.text())
				}
				if after := r.m.page().zones; !slices.Equal(after, before) {
					t.Errorf("%s: it moves\n%s\n%s", where, text, r.text())
				}
				r.fits(size[0], size[1])
				r.pass(time.Second)
				if after := r.m.page().zones; !slices.Equal(after, before) || strings.Contains(r.text(), early[:8]) {
					t.Errorf("%s: it moves back, or still says it", where)
				}
			}
		}
	}
	if seen < 120 {
		t.Errorf("only %d seen", seen)
	}
}
