package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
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
		x, y := r.find("This one")
		r.down(x, y)
		r.up(x, y)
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
	"en": {"  Save  ", "  Discard  ", "Save the changes?", " Summary ", "1 change discarded: Server list message."},
	"es": {"  Guardar  ", "  Descartar  ", "¿Guardar los cambios?", " Resumen ", "1 cambio descartado: Mensaje de la lista de servidores."},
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
					if clicks > 2 {
						t.Errorf("%d clicks", clicks)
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
			r.pass(150 * ms)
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
		r.keys("3")
		r.until("the backups", func() bool { return r.m.backups.loaded })
		r.text()
		r.keys("space") // on a backup it is not a button
		if r.m.popup != nil {
			t.Fatalf("%s: Space on a backup opens %T", lang, r.m.popup.dialog)
		}
		r.keys("tab", "space")
		r.until("the backup", func() bool { return b.called("backup") == 1 && r.m.popup != nil })

		u := newService()
		r = newRig(t, u, lang, 80, 24)
		r.until("a status", r.m.online)
		r.keys("4")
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
					for step := 2; step <= 4; step++ {
						r.keys("enter")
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
				func(r *rig) string { return r.m.popup.word }},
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
					if after := r.m.View(); after.Content == before.Content || ansi.Strip(after.Content) != ansi.Strip(before.Content) {
						t.Errorf("%s: it is not shown as selected\n%s", where, ansi.Strip(after.Content))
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
	for step := 2; step <= 4; step++ {
		r.keys("enter")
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
