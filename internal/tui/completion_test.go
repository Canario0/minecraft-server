package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/complete"
)

// tree is part of what Minecraft 26.3 reports, as the service serves it.
func tree(t *testing.T) *complete.Data {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("..", "complete", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	d, err := complete.Parse("26.3", read("commands.json"), read("registries.json"), read("pack.json"))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// completing is a Console with the commands known, and nothing written.
func completing(t *testing.T, lang string) (*rig, *service) {
	t.Helper()
	s := newService()
	s.tree = tree(t)
	s.say(numbered(0, 50)...)
	r := newRigOn(t, s, lang, 80, 24, console)
	r.shows("line 000049.")
	r.until("the commands", func() bool { return r.m.console.comp.data != nil })
	return r, s
}

func (r *rig) line() string { return r.m.console.input.Value() }

// clear empties the command line.
func (r *rig) clear() { r.m.console.write("") }

// candidates is the row of the candidates, "" if it is not shown.
func (r *rig) candidates() string {
	for _, row := range strings.Split(r.text(), "\n") {
		if strings.Contains(row, "│ Tab ") {
			return strings.TrimSpace(strings.Trim(strings.TrimSpace(row), "│"))
		}
	}
	return ""
}

func (r *rig) lineIs(want string) {
	r.t.Helper()
	r.until(fmt.Sprintf("the line is %q", want), func() bool { return r.line() == want })
}

func TestTabCompletes(t *testing.T) {
	t.Parallel()
	r, _ := completing(t, "en")
	r.types("wh")
	r.keys("tab")
	r.lineIs("whitelist")
	if row := r.candidates(); row != "" {
		t.Errorf("one candidate, and a row: %q", row)
	}
	r.keys("tab")
	r.idle(5 * time.Millisecond) // that the second Tab changes nothing
	if r.line() != "whitelist" || r.candidates() != "" {
		t.Errorf("%q %q", r.line(), r.candidates())
	}
	// From where the cursor is, and what comes after it stays.
	r.clear()
	r.types("op Ana")
	for range 4 {
		r.keys("left")
	}
	r.keys("backspace", "backspace", "w", "h", "tab")
	r.lineIs("whitelist Ana")
	r.keys("x")
	if r.line() != "whitelistx Ana" {
		t.Errorf("the cursor is not after the word: %q", r.line())
	}
}

func TestTabCycles(t *testing.T) {
	t.Parallel()
	r, _ := completing(t, "en")
	r.types("whitelist ")
	for i, want := range []string{"add", "list", "off", "on", "reload", "remove", "add"} {
		r.keys("tab")
		r.lineIs("whitelist " + want)
		row := r.candidates()
		if !strings.Contains(row, "["+want+"]") || !strings.HasSuffix(row, fmt.Sprintf("%d/6", i%6+1)) || strings.Count(row, "[") != 1 {
			t.Errorf("%d: %q", i, row)
		}
	}
	if row := r.candidates(); row != "Tab  [add]  list  off  on  reload  remove  1/6" {
		t.Errorf("%q", row)
	}
	// The "\t" that some terminals send is the same.
	r.send(tea.KeyPressMsg{Code: '\t', Text: "\t"})
	r.lineIs("whitelist list")
}

func TestEscRestoresTheWord(t *testing.T) {
	t.Parallel()
	for lang, undo := range map[string]string{"en": "Esc undo", "es": "Esc deshacer"} {
		r, _ := completing(t, lang)
		r.types("whitelist r")
		r.keys("tab", "tab")
		r.lineIs("whitelist remove")
		r.shows(undo)
		r.keys("esc")
		r.lineIs("whitelist r")
		if r.candidates() != "" || r.m.screen != console || r.m.tabbing || r.quit {
			t.Errorf("%s:\n%s", lang, r.text())
		}
		r.hides(undo)
		// The next Esc is the one that came before.
		r.keys("shift+up")
		r.shows("Esc ")
		r.keys("tab", "esc")
		if r.line() != "whitelist r" || r.m.console.comp.cycling() || r.m.console.log.atEnd() {
			t.Errorf("%s: %q", lang, r.line())
		}
	}
}

// Esc right after Tab puts back what was typed, once, with one candidate or several.
// The next Esc does what it did before.
func TestEscRightAfterTab(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ typed, tabs, written string }{
		{"wh", "tab", "whitelist"},
		{"wh", "tab tab", "whitelist"},
		{"whitelist r", "tab tab", "whitelist remove"},
		{"op Ana", "", ""},
	} {
		r, _ := completing(t, "en")
		r.keys("shift+up")
		r.types(tt.typed)
		if tt.written == "" { // a word in the middle
			for range 4 {
				r.keys("left")
			}
			r.keys("backspace", "backspace", "w", "h", "tab")
			tt.typed, tt.written = "wh Ana", "whitelist Ana"
		} else {
			r.keys(strings.Fields(tt.tabs)...)
		}
		r.lineIs(tt.written)
		r.shows("Esc undo")
		r.keys("esc")
		r.lineIs(tt.typed)
		if r.m.console.log.atEnd() || r.says("Esc undo") || r.candidates() != "" {
			t.Errorf("%q: the Esc of before was done too\n%s", tt.typed, r.text())
		}
		r.keys("esc") // now the one of before: to the newest lines
		r.until("the end", func() bool { return r.m.console.log.atEnd() })
		if r.line() != tt.typed || r.m.screen != console {
			t.Errorf("%q: %q", tt.typed, r.line())
		}
	}
	// Once something else is pressed, Esc is the one of before.
	r, _ := completing(t, "en")
	r.keys("shift+up")
	r.types("wh")
	r.keys("tab", "x", "esc")
	r.until("the end", func() bool { return r.m.console.log.atEnd() })
	if r.line() != "whitelistx" {
		t.Errorf("%q", r.line())
	}
}

func TestTypingKeepsTheCandidate(t *testing.T) {
	t.Parallel()
	s := newService()
	s.tree = tree(t)
	r := newRig(t, s, "en", 80, 24)
	r.shows("Ana, Luis, Pepe")
	r.keys("2")
	r.until("the commands", func() bool { return r.m.console.comp.data != nil })
	r.types("give A")
	r.keys("tab")
	r.lineIs("give Ana")
	r.keys(" ")
	r.lineIs("give Ana ")
	// With several, any key keeps the one chosen. Enter only that: the next one sends it.
	r.clear()
	r.types("whitelist r")
	r.keys("tab", "tab", "enter")
	r.lineIs("whitelist remove")
	if r.candidates() != "" || slices.Contains(s.sent(), "whitelist remove") {
		t.Errorf("the first Enter: %q, sent %q", r.candidates(), s.sent())
	}
	r.keys("enter")
	r.until("sends it", func() bool { return slices.Contains(s.sent(), "whitelist remove") })
	if r.candidates() != "" || r.line() != "" {
		t.Errorf("%q %q", r.candidates(), r.line())
	}
	for _, k := range []string{"x", "left", "shift+up", "ctrl+f", "shift+tab"} {
		r.keys("esc", "esc", "esc")
		r.clear()
		r.types("whitelist ")
		r.keys("tab", k)
		if !strings.HasPrefix(r.line(), "whitelist add") || r.candidates() != "" {
			t.Errorf("%s: %q %q", k, r.line(), r.candidates())
		}
	}
}

func TestTabNeverLeavesTheConsole(t *testing.T) {
	t.Parallel()
	for _, known := range []bool{false, true} {
		for lang, note := range map[string]string{"en": "Commands cannot be completed yet", "es": "Aún no se pueden completar"} {
			s := newService()
			if known {
				s.tree = tree(t)
			}
			r := newRigOn(t, s, lang, 80, 24, console)
			r.until("asks", func() bool { return s.called("completion") == 1 && !r.m.console.comp.asking })
			r.types("whitelist ")
			r.keys("tab")
			if !known {
				r.shows(note)
			}
			told := r.m.note.id
			for range 5 {
				r.keys("tab")
			}
			r.idle(5 * time.Millisecond) // that Tab never leaves the Console
			if r.m.screen != console || r.m.tabbing || r.m.popup != nil || r.quit {
				t.Errorf("%s %v:\n%s", lang, known, r.text())
			}
			if !known && (r.m.note.id != told || r.line() != "whitelist ") {
				t.Errorf("%s: said again, or changed %q", lang, r.line())
			}
			if known && strings.Contains(r.text(), note) {
				t.Errorf("%s:\n%s", lang, r.text())
			}
		}
	}
}

func TestCompletionAsksOnce(t *testing.T) {
	t.Parallel()
	r, s := completing(t, "en")
	r.types("whitelist ")
	for range 10 {
		r.keys("tab")
	}
	r.clear()
	r.types("wh")
	r.keys("tab")
	r.lineIs("whitelist")
	r.leaves()
	r.keys("2", "tab")
	r.idle(5 * time.Millisecond) // that they are not asked for again
	if n := s.called("completion"); n != 1 {
		t.Errorf("%d calls", n)
	}
	// Another game, other commands.
	s.change(func() { s.st.GameVersion = "26.4" })
	r.until("asks again", func() bool { return s.called("completion") == 2 })

	// Without them yet, it asks again on a Tab, but not often: they are learnt in some
	// seconds.
	s = newService()
	r = newRigOn(t, s, "en", 80, 24, console)
	r.until("asks", func() bool { return s.called("completion") == 1 && !r.m.console.comp.asking })
	s.change(func() { s.tree = tree(t) })
	r.types("wh")
	asked := r.m.console.comp.askedAt
	r.keys("tab", "tab")
	// A question would be marked as it is decided, before it is sent.
	if comp := r.m.console.comp; comp.asking || !comp.askedAt.Equal(asked) || r.line() != "wh" {
		t.Errorf("asked again: %v %v, %q", comp.asking, comp.askedAt, r.line())
	}
	r.pass(time.Minute)
	r.keys("tab")
	r.lineIs("whitelist")
	if n := s.called("completion"); n != 2 {
		t.Errorf("%d calls", n)
	}
}

func TestCompletionRow80x24AndNoColor(t *testing.T) {
	t.Parallel()
	for _, profile := range []colorprofile.Profile{colorprofile.TrueColor, colorprofile.ASCII} {
		for _, lang := range []string{"en", "es"} {
			r, _ := completing(t, lang)
			r.send(tea.ColorProfileMsg{Profile: profile})
			r.types("give Ana d")
			r.keys("tab")
			first := r.line()
			r.until("the row", func() bool { return r.candidates() != "" })
			all := r.m.console.comp.data.Complete("give Ana d", []string{"Ana"}).Candidates.Slice()
			if len(all) < 20 {
				t.Fatalf("only %d", len(all))
			}
			for i := range len(all) + 1 {
				row := r.candidates()
				word := strings.TrimPrefix(r.line(), "give Ana minecraft:")
				if !strings.Contains(row, "["+word+"]") || !strings.HasSuffix(row, fmt.Sprintf("  %d/%d", i%len(all)+1, len(all))) || !strings.Contains(row, "…") {
					t.Fatalf("%s %v %d: %q for %q", lang, profile, i, row, word)
				}
				r.fits(80, 24)
				if n := len(r.m.console.comp.page.items); n == 0 || n > 30 {
					t.Fatalf("%d candidates kept for a row of 80", n)
				}
				r.keys("tab")
			}
			if r.line() != "give Ana "+all[1] || first != "give Ana "+all[0] {
				t.Errorf("%q %q", first, r.line())
			}
			// Brackets are where the focus is: the tabs have none while it is here.
			if strings.Count(r.text(), "[") != 1 {
				t.Errorf("%s:\n%s", lang, r.text())
			}
		}
	}
}

func TestClickCandidate(t *testing.T) {
	t.Parallel()
	r, _ := completing(t, "en")
	r.types("whitelist ")
	r.keys("tab")
	r.until("the row", func() bool { return r.candidates() != "" })
	x, y := r.find("  off  ")
	r.down(x+2, y)
	r.up(x+2, y)
	r.lineIs("whitelist off")
	if r.candidates() != "" || r.m.screen != console {
		t.Errorf("%q", r.candidates())
	}
	// A click somewhere else is like a key: the candidate stays.
	r.clear()
	r.types("whitelist o")
	r.keys("tab", "tab")
	r.lineIs("whitelist on")
	r.click("line 000049.")
	if r.line() != "whitelist on" || r.candidates() != "" {
		t.Errorf("%q %q", r.line(), r.candidates())
	}
	// And Esc in the bar is Esc.
	r.clear()
	r.types("whitelist r")
	r.keys("tab")
	r.click("Esc undo")
	r.lineIs("whitelist r")
}

// Without the service, Tab asks once each time, not again and again.
func TestCompletionWithoutService(t *testing.T) {
	t.Parallel()
	s := newService()
	s.err = api.ErrInterrupted
	r := newRigOn(t, s, "en", 80, 24, console)
	r.until("asks", func() bool { return s.called("completion") == 1 && !r.m.console.comp.asking })
	r.types("wh")
	r.keys("tab")
	r.until("asks again", func() bool { return s.called("completion") == 2 && !r.m.console.comp.asking })
	r.idle(20 * time.Millisecond) // that they are not asked for a third time
	if n := s.called("completion"); n != 2 || r.line() != "wh" {
		t.Errorf("%d calls, %q", n, r.line())
	}
	s.change(func() { s.err, s.tree = nil, tree(t) })
	r.keys("tab")
	r.lineIs("whitelist")
}

// In any width the row fits, and the one chosen is seen if it fits at all.
func TestCompletionRowInEveryWidth(t *testing.T) {
	t.Parallel()
	r, _ := completing(t, "en")
	r.types("give Ana d")
	r.keys("tab")
	for w := minWidth; w <= 120; w++ {
		r.send(tea.WindowSizeMsg{Width: w, Height: 24})
		for range 3 {
			r.keys("tab")
			r.fits(w, 24)
			word := strings.TrimPrefix(r.line(), "give Ana minecraft:")
			if w >= 50 && !strings.Contains(r.candidates(), "["+word+"]") {
				t.Errorf("%d: %q for %q", w, r.candidates(), word)
			}
		}
	}
}

// Tab is in the bar once the commands are known.
func TestBarSaysTab(t *testing.T) {
	t.Parallel()
	for lang, hint := range map[string]string{"en": "Tab complete", "es": "Tab completar"} {
		s := newService()
		r := newRigOn(t, s, lang, 80, 24, console)
		r.until("asks", func() bool { return s.called("completion") == 1 && !r.m.console.comp.asking })
		if r.says(hint) {
			t.Errorf("%s: without commands\n%s", lang, r.text())
		}
		r, _ = completing(t, lang)
		r.shows(hint)
		r.fits(80, 24)
	}
}

// A line that Tab has completed is sent as it is shown, with Enter. While candidates are
// shown, Enter takes the one that is written, and the next Enter sends.
func TestSendWhatWasCompleted(t *testing.T) {
	t.Parallel()
	r, s := completing(t, "en")
	r.types("gi")
	r.keys("tab")
	if got := r.m.console.input.Value(); got != "give" {
		t.Fatalf("%q", got)
	}
	r.types(" @p minecraft:diamond_s")
	r.keys("tab")
	line := r.m.console.input.Value()
	if !strings.HasPrefix(line, "give @p minecraft:diamond_s") {
		t.Fatalf("%q", line)
	}
	// As a terminal that says which text a key has sends Enter: with "\r", as Tab with
	// "\t".
	enter := tea.KeyPressMsg{Code: tea.KeyEnter, Text: "\r"}
	cycling := r.m.console.comp.cycling()
	r.send(enter)
	if cycling { // the first Enter takes the candidate
		r.send(enter)
	}
	r.until("sent", func() bool { return s.called("command "+line) == 1 })

	r.types("whitelist ")
	r.keys("tab") // add, list, off, on, reload, remove
	if !r.m.console.comp.cycling() {
		t.Fatalf("no candidates for %q", r.m.console.input.Value())
	}
	chosen := r.m.console.input.Value()
	r.keys("enter")
	if r.m.console.comp.cycling() || s.called("command "+chosen) != 0 || r.m.console.input.Value() != chosen {
		t.Errorf("the first Enter: %q, sent %d", r.m.console.input.Value(), s.called("command "+chosen))
	}
	r.keys("enter")
	r.until("sent", func() bool { return s.called("command "+chosen) == 1 })
}

// Tab completes the arguments too: the values of the game, its registries, and the
// players that are known, which are those of the whitelist and those who have played.
func TestTabCompletesArguments(t *testing.T) {
	t.Parallel()
	s := newService()
	s.tree, s.known = tree(t), []string{"Zoe"}
	s.say(numbered(0, 50)...)
	r := newRigOn(t, s, "en", 80, 24, console)
	r.until("the commands and the names", func() bool {
		return r.m.console.comp.data != nil && slices.Equal(r.m.console.comp.known, []string{"Zoe"})
	})
	r.types("gamemode ")
	r.keys("tab")
	r.lineIs("gamemode adventure")
	if row := r.candidates(); row != "Tab  [adventure]  creative  spectator  survival  1/4" {
		t.Errorf("%q", row)
	}
	r.keys("tab")
	r.lineIs("gamemode creative")
	r.keys("enter", " ", "Z", "tab")
	r.lineIs("gamemode creative Zoe")
	for _, tt := range []struct{ typed, first string }{
		{"give Zoe diam", "give Zoe minecraft:diamond"},
		{"give @", "give @p"},
		{"effect give @p spe", "effect give @p minecraft:speed"},
		{"execute as @a run gamemode cr", "execute as @a run gamemode creative"},
		{"execute in the_e", "execute in minecraft:the_end"},
		{"whitelist add z", "whitelist add Zoe"},
	} {
		r.keys("esc", "esc")
		r.clear()
		r.types(tt.typed)
		r.keys("tab")
		r.lineIs(tt.first)
		r.fits(80, 24)
	}
	// The row shows the ids without "minecraft:", and the line has them whole.
	r.keys("esc", "esc")
	r.clear()
	r.types("give Zoe diam")
	r.keys("tab")
	r.lineIs("give Zoe minecraft:diamond")
	if row := r.candidates(); !strings.HasPrefix(row, "Tab  [diamond]  diamond_axe  ") || strings.Contains(row, "minecraft:") {
		t.Errorf("%q", row)
	}
}

// Where nothing completes what goes there, Tab says what it is, and writes nothing.
func TestTabSaysWhatGoesThere(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		r, _ := completing(t, lang)
		for _, tt := range []struct{ typed, hint string }{
			{"tp 10 ", "<y> <z>"},
			{"give @p minecraft:diamond ", "<count>"},
			{"say hello", "<message>"},
		} {
			r.clear()
			r.types(tt.typed)
			r.keys("tab")
			r.shows(tt.hint)
			if r.line() != tt.typed || r.m.console.comp.undoable() || r.says("Esc undo") || r.says("Esc deshacer") {
				t.Errorf("%s %q: %q\n%s", lang, tt.typed, r.line(), r.text())
			}
			r.fits(80, 24)
			r.keys("1")
			r.hides(tt.hint)
			if r.line() != tt.typed+"1" {
				t.Errorf("%s: %q", lang, r.line())
			}
		}
	}
}

// Tab in the middle of a word completes that word, all of it, and Esc puts it back.
func TestTabInTheMiddleOfAWord(t *testing.T) {
	t.Parallel()
	r, _ := completing(t, "en")
	r.types("give Ana diamond 5")
	for range len("mond 5") {
		r.keys("left")
	}
	r.keys("tab")
	r.lineIs("give Ana minecraft:diamond 5")
	r.keys("x")
	r.lineIs("give Ana minecraft:diamondx 5")
	r.clear()
	r.types("give Ana diamond 5")
	for range len("mond 5") {
		r.keys("left")
	}
	r.keys("tab", "esc")
	r.lineIs("give Ana diamond 5")
}

// The names that the service knows are asked for with the commands, and again on a Tab
// once they may have changed.
func TestKnownPlayersAreAskedAgain(t *testing.T) {
	t.Parallel()
	r, s := completing(t, "en")
	r.until("the names", func() bool { return s.called("known") == 1 && !r.m.console.comp.askingKnown })
	r.types("op ")
	asked := r.m.console.comp.knownAt
	r.keys("tab", "tab")
	// A question would be marked as it is decided, before it is sent.
	if comp := r.m.console.comp; comp.askingKnown || !comp.knownAt.Equal(asked) {
		t.Errorf("asked again: %v %v", comp.askingKnown, comp.knownAt)
	}
	s.change(func() { s.known = []string{"Nuevo"} })
	r.pass(time.Minute)
	r.keys("esc", "esc")
	r.clear()
	r.types("op N")
	r.keys("tab")
	r.until("asks again", func() bool { return s.called("known") == 2 && !r.m.console.comp.askingKnown })
	r.keys("tab")
	r.lineIs("op Nuevo")
}

// Where some id is of another namespace, the row shows them all whole: minecraft:stone
// and other:stone would look the same.
func TestRowKeepsOtherNamespaces(t *testing.T) {
	t.Parallel()
	commands := []byte(`{"type": "root", "children": {"place": {"type": "literal", "children": {
		"block": {"type": "argument", "parser": "minecraft:block_state", "executable": true}}}}}`)
	for _, tt := range []struct{ entries, row string }{
		{`"minecraft:stone": {}, "other:stone": {}`, "Tab  [minecraft:stone]  other:stone  1/2"},
		{`"minecraft:stone": {}, "minecraft:stonecutter": {}`, "Tab  [stone]  stonecutter  1/2"},
	} {
		d, err := complete.Parse("1", commands, []byte(`{"minecraft:block": {"entries": {`+tt.entries+`}}}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		s := newService()
		s.tree = d
		r := newRigOn(t, s, "en", 80, 24, console)
		r.until("the commands", func() bool { return r.m.console.comp.data != nil })
		r.types("place sto")
		r.keys("tab")
		r.lineIs("place minecraft:stone")
		if row := r.candidates(); row != tt.row {
			t.Errorf("%q, want %q", row, tt.row)
		}
	}
}
