// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
)

func TestFocusOnTheTabs(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(numbered(0, 100)...)
	for _, place := range [][]string{{"1"}, {"2"}, {"2", "ctrl+f"}, {"2", "shift+up"}} {
		for _, profile := range []colorprofile.Profile{colorprofile.TrueColor, colorprofile.ASCII} {
			r := newRig(t, s, "en", 80, 24)
			r.send(tea.ColorProfileMsg{Profile: profile})
			r.shows("● Running")
			r.keys("2")
			r.shows("line 000099.")
			r.types("say hi")
			r.keys("1")
			r.leaves()
			r.keys(place...)
			was, at := r.text(), r.m.screen
			r.keys("shift+tab")
			marked := func(tab string) {
				t.Helper()
				c := r.m.View().Cursor
				x, y := r.find("[" + tab + "]")
				if c == nil || c.X != x+1 || c.Y != y || !strings.Contains(r.reversed(), tab) {
					t.Errorf("%v: the cursor is at %+v; reversed is %q", place, c, r.reversed())
				}
			}
			// The state of the server is the last of them. Nothing goes round, and Shift+Tab
			// goes nowhere from the first zone.
			names := []string{"1 Summ.", "2 Cons.", "3 Play.", "4 Mods", "5 Backu.", "6 Updat.", "7 Setti.", "● Running ▾"}
			marked(names[at])
			at4 := int(at)
			for _, key := range []string{"right", "right", "right", "right", "right", "right", "right", "right", "left", "left", "left", "left", "left", "left", "left", "left", "right", "shift+tab", "shift+tab"} {
				r.keys(key)
				switch key {
				case "left":
					at4 = max(0, at4-1)
				case "right":
					at4 = min(7, at4+1)
				}
				marked(names[at4])
			}
			for _, key := range []string{"x", "s", "r", "q", "a", "m", "8", "0", "9", "up", "down", "pgup", "end", "ctrl+f", "ctrl+l", "shift+up", "shift+tab"} {
				r.keys(key)
			}
			r.send(tea.PasteMsg{Content: "2\nsay hello\n"})
			if r.m.popup != nil || r.quit || !r.m.tabbing || r.m.screen != at {
				t.Fatalf("%v: something happens\n%s", place, r.text())
			}
			r.shows("Esc back")
			r.keys("esc")
			if now := r.text(); now != was || r.m.screen != at {
				t.Errorf("%v: it was\n%s\nand is\n%s", place, was, now)
			}
			r.keys("shift+tab", "1")
			if !r.m.tabbing || r.m.screen != summary {
				t.Error("1 does not open the summary, with the focus on the tabs")
			}
			r.keys("shift+tab", "right", "enter")
			if r.m.tabbing || r.m.screen != console || r.m.View().Cursor == nil {
				t.Error("Enter does not open the console")
			}
			r.done(func() { r.keys("enter", "enter") }) // held down: nothing is sent
			if n := len(s.sent()); n != 0 {
				t.Fatalf("it sends %q", s.sent())
			}
			r.keys("shift+tab")
			x, y := r.find("line")
			r.down(x, y)
			r.up(x, y)
			if r.m.tabbing {
				t.Error("a click on the page does not take the focus there")
			}
		}
	}
}

// Esc undoes one step each time, the bar says which, and it never takes away what is written.
func TestEsc(t *testing.T) {
	t.Parallel()
	for lang, tt := range map[string][]string{
		"en": {"cancel", "back", "newest", "clear filter"},
		"es": {"cancelar", "volver", "lo último", "quitar filtro"},
	} {
		s := newService()
		s.say(numbered(0, 300)...)
		r := newRig(t, s, lang, 80, 24)
		r.until("there is a status", func() bool { return r.m.online() })
		says := func(label string) {
			t.Helper()
			rows := strings.Split(r.text(), "\n")
			bar := rows[len(rows)-1]
			if label == "" && strings.Contains(bar, "Esc") || label != "" && !strings.Contains(bar, "Esc "+label) {
				t.Errorf("%s: the bar is %q, want Esc %q", lang, bar, label)
			}
		}
		says("")
		r.keys("2")
		r.shows("line 000299.")
		says("")
		r.types("say hi")
		r.keys("ctrl+f")
		r.types("line")
		r.keys("enter")
		r.shows("«line»", "line 000299.")
		r.keys("shift+up", "ctrl+f", "shift+tab", "ctrl+s")
		if r.m.popup == nil {
			t.Fatal("no menu")
		}
		for i, undone := range []func() bool{
			func() bool { return r.m.popup == nil && r.m.tabbing },
			func() bool { return !r.m.tabbing && r.m.console.filtering },
			func() bool { return !r.m.console.filtering && !r.m.console.log.live },
			func() bool { return r.m.console.log.live && r.m.console.filtered() },
			func() bool { return !r.m.console.filtered() },
			func() bool { return true }, func() bool { return true },
		} {
			if i > 0 {
				says(append([]string{tt[1], tt[0], tt[2], tt[3]}, "", "")[i-1])
			}
			r.keys("esc")
			if !undone() || r.m.screen != console || r.quit || r.m.console.input.Value() != "say hi" {
				t.Fatalf("%s: step %d\n%s", lang, i, r.text())
			}
		}
		says("")
		r.leaves()
		r.keys("esc", "esc")
		if r.m.screen != summary || r.quit {
			t.Error("Esc leaves the summary")
		}
	}
}

func TestNoticeOfNewLines(t *testing.T) {
	t.Parallel()
	for lang, tt := range map[string]struct{ many, one, below string }{
		"en": {"↓ 24 new lines · Esc", "↓ 1 new line · Esc", "↓ 5 lines below · Esc"},
		"es": {"↓ 24 líneas nuevas · Esc", "↓ 1 línea nueva · Esc", "↓ 5 líneas más abajo · Esc"},
	} {
		for what, back := range map[string]func(*rig){
			"Esc":      func(r *rig) { r.keys("esc") },
			"Ctrl+End": func(r *rig) { r.keys("ctrl+end") },
			"a click":  func(r *rig) { r.click(tt.many) },
			"scrolling": func(r *rig) {
				for range 10 {
					r.keys("shift+down")
				}
			},
			"the wheel": func(r *rig) {
				for range 20 {
					r.send(tea.MouseWheelMsg{X: 5, Y: 5, Button: tea.MouseWheelDown})
				}
			},
			"a command": func(r *rig) { r.types("x"); r.keys("enter") },
		} {
			s := newService()
			s.say(numbered(0, 100)...)
			r := newRigOn(t, s, lang, 80, 24, console)
			r.shows("line 000099.")
			r.keys("shift+up")
			r.shows(tt.below, "line 000094.")
			if r.says("line 000095.") {
				t.Errorf("not five rows\n%s", r.text())
			}
			s.say(numbered(100, 101)...)
			r.shows(tt.one)
			s.say(numbered(101, 124)...)
			r.shows(tt.many, "line 000094.")
			for _, row := range strings.Split(r.text(), "\n") {
				if i := strings.Index(row, "↓ 24"); i >= 0 && !strings.HasSuffix(row, tt.many+" ── │") {
					t.Errorf("not at the right: %q", row)
				}
			}
			back(r)
			r.shows("line 000123.")
			r.hides("↓ 24")
			if !r.m.console.log.live {
				t.Errorf("%s: it is not live", what)
			}
		}
	}
	// Esc is for something else first: it is not said where it would be a lie.
	s := newService()
	s.say(numbered(0, 100)...)
	r := newRigOn(t, s, "en", 80, 24, console)
	r.shows("line 000099.")
	r.keys("shift+up", "ctrl+f")
	r.shows("5 lines below · Ctrl+End")
	r.keys("ctrl+end")
	r.hides("below")
}

// The log, the filter and what is being written of each tab are as they were.
func TestTabsKeepTheirState(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(numbered(0, 300)...)
	r := newRigOn(t, s, "en", 80, 24, console)
	r.shows("line 000299.")
	r.keys("ctrl+f")
	r.types("line")
	r.keys("enter")
	r.shows("«line»", "line 000299.")
	r.types("say hello")
	r.keys("left", "left", "shift+up", "ctrl+f")
	r.types(" 0")
	r.keys("left")
	was, cursor := r.text(), r.m.View().Cursor.Position
	for _, way := range []string{"shift+tab 1 2", "shift+tab left enter 2", "shift+tab right right esc", "ctrl+s esc", "shift+tab ctrl+s esc esc"} {
		r.keys(strings.Fields(way)...)
		if now := r.text(); now != was || r.m.View().Cursor.Position != cursor {
			t.Errorf("%s: it was\n%s\nand is\n%s", way, was, now)
		}
		r.pass(time.Second)
	}
	r.keys("esc", "X")
	if v := r.m.console.input.Value(); v != "say helXlo" {
		t.Errorf("%q", v)
	}
}

// The least important keys are the ones that go when there is no room. What is written,
// which has the focus, and how to leave always stay; the filter, the tabs and the server
// go last, and at 80 columns there is room for them.
func TestBarOfTheConsole(t *testing.T) {
	t.Parallel()
	for lang, all := range map[string][]string{
		"en": {"Enter send", "Ctrl+F filter", "Shift+Tab tabs", "Shift+↑↓ scroll", "↑ previous", "Ctrl+L level", "Ctrl+T mouse: on", "Ctrl+S server", "Ctrl+C quit"},
		"es": {"Enter enviar", "Ctrl+F filtrar", "Shift+Tab pestañas", "Shift+↑↓ mover", "↑ anterior", "Ctrl+L nivel", "Ctrl+T ratón: sí", "Ctrl+S servidor", "Ctrl+C salir"},
	} {
		stays := []string{all[0], all[1], all[2], all[7], all[8]}
		most := 0
		for w := minWidth; w <= 140; w++ {
			r := newRigOn(t, newService(), lang, w, 24, console)
			rows := strings.Split(r.text(), "\n")
			bar := strings.Join(strings.Fields(rows[len(rows)-1]), " ")
			// Where nothing else fits, Enter, Ctrl+C and Shift+Tab are their keys alone.
			bare := map[string]string{"Enter": all[0], "Shift+Tab": all[2], "Ctrl+C": all[8]}
			words := strings.Fields(bar)
			for i, word := range words {
				if full, ok := bare[word]; ok && (i+1 == len(words) || strings.ContainsAny(words[i+1], "+↑↓") || words[i+1] == "Enter") {
					words[i] = full
				}
			}
			bar = strings.Join(words, " ")
			// Those that stay, if they fit, and the first of the others that fit.
			var want []string
			others := 0
			for _, h := range all {
				if strings.Contains(bar, h) && !slices.Contains(stays, h) {
					others++
				}
			}
			seen := 0
			for _, h := range all {
				if slices.Contains(stays, h) {
					if strings.Contains(bar, h) {
						want = append(want, h)
					}
					continue
				}
				if seen < others {
					want = append(want, h)
					seen++
				}
			}
			if got := strings.Join(want, " "); got != bar {
				t.Errorf("%s %d: %q, want %q", lang, w, bar, got)
			}
			if !strings.HasSuffix(bar, all[8]) || w >= 30 && !strings.HasPrefix(bar, all[0]) {
				t.Errorf("%s %d: no focus or no way to leave in %q", lang, w, bar)
			}
			n := strings.Count(bar, "Ctrl+") + strings.Count(bar, "Shift+") + strings.Count(bar, "↑ ") + strings.Count(bar, "Enter ")
			if w >= 80 {
				for _, h := range stays {
					if !strings.Contains(bar, h) {
						t.Errorf("%s %d: no %s in %q", lang, w, h, bar)
					}
				}
			}
			if n < most && w != 60 { // from 60 there is a margin at each side
				t.Errorf("%s %d: fewer keys than with less room: %q", lang, w, bar)
			}
			most = n
			r.fits(w, 24)
		}
		if most < len(all) {
			t.Errorf("%s: only %d keys", lang, most)
		}
	}
	// Each one can be clicked.
	s := newService()
	s.say(numbered(0, 100)...)
	for click, want := range map[string]func(m *model) bool{
		"Shift+Tab":     func(m *model) bool { return m.tabbing },
		"Shift+↑↓":      func(m *model) bool { return !m.console.log.live },
		"Ctrl+F filter": func(m *model) bool { return m.console.filtering },
		"Ctrl+S server": func(m *model) bool { return m.popup != nil },
		"● Running ▾":   func(m *model) bool { return m.popup != nil },
	} {
		r := newRigOn(t, s, "en", 140, 24, console) // with room for all of them
		r.shows("line 000099.", "● Running")
		r.click(click)
		if !want(r.m) {
			t.Errorf("a click on %s does nothing\n%s", click, r.text())
		}
	}
}

// What is pressed is what was seen, although the focus goes away from the tabs.
func TestClicksWithTheFocusOnTheTabs(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(numbered(0, 100)...)
	for _, lang := range []string{"en", "es"} {
		for i := range newRigOn(t, s, lang, 80, 24, console).zonesOfTabs() {
			r := newRigOn(t, s, lang, 80, 24, console)
			z := r.zonesOfTabs()[i]
			for _, x := range []int{z.x0, z.x1() - 1} {
				r = newRigOn(t, s, lang, 80, 24, console)
				r.zonesOfTabs()
				r.down(x, z.y)
				r.up(x, z.y)
				m := r.m
				ok := map[action]bool{
					leaveTabs: !m.tabbing && m.screen == console, nextTab: m.tabbing && m.chosen == playersTab, enterTab: !m.tabbing && m.screen == console,
					openSummary: m.screen == summary && m.tabbing, toggleMouse: !m.mouse && m.tabbing, openConsole: m.screen == console && !m.tabbing, openPlayers: m.screen == playersTab && !m.tabbing, openMods: m.screen == modsTab && !m.tabbing, openBackups: m.screen == backupsTab && !m.tabbing, openUpdates: m.screen == updatesTab && !m.tabbing, openSettings: m.screen == settingsTab && !m.tabbing,
					openMenu: m.popup != nil, quit: m.left, none: !m.tabbing && m.screen == console,
				}
				if !ok[z.do] || m.console.filtering || z.do != openMenu && m.popup != nil {
					t.Errorf("%s: a click at %d on %q\n%s", lang, x, z.text, r.text())
				}
			}
		}
	}
}

func (r *rig) zonesOfTabs() []zone {
	r.shows("line 000099.", "▾")
	r.until("there is a status", func() bool { return r.m.online() })
	r.keys("shift+tab")
	return r.m.page().zones
}

// Without colours the keys of the bar are told from their words only by the space between.
func TestBarWithoutColours(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(numbered(0, 100)...)
	for _, lang := range []string{"en", "es"} {
		for _, profile := range []colorprofile.Profile{colorprofile.ANSI, colorprofile.ASCII} {
			for _, place := range [][]string{{"1"}, {"2"}, {"2", "ctrl+f"}, {"2", "shift+up"}, {"shift+tab"}, {"ctrl+s"}} {
				r := newRig(t, s, lang, 80, 24)
				r.send(tea.ColorProfileMsg{Profile: profile})
				r.shows("▾")
				r.keys(place...)
				r.consoleSettled()
				var bar []zone
				for _, z := range r.m.base().zones {
					if z.y == r.m.height-1 {
						bar = append(bar, z)
					}
				}
				if len(bar) < 2 {
					t.Fatalf("%s %v: the bar has %v", lang, place, bar)
				}
				for i := 1; i < len(bar); i++ {
					if gap := bar[i].x0 - bar[i-1].x1(); gap < 2 {
						t.Errorf("%s %v %v: %q and %q are %d apart\n%s", lang, profile, place, bar[i-1].text, bar[i].text, gap, r.text())
					}
				}
			}
		}
	}
}

// Every key that is shown comes from the keymaps, so that it is always the one that works.
// In series, before the others: it changes the keymaps of everybody.
func TestKeysAreShownFromTheKeymaps(t *testing.T) {
	maps := []*keymap{&popupKeys, &tabKeys, &consoleKeys, &everywhereKeys, &settingsKeys, &backupsKeys, &updatesKeys, &playersKeys, &modsKeys, &setupKeys}
	saved := make([]keymap, len(maps))
	for i, k := range maps {
		saved[i] = slices.Clone(*k)
		for j := range *k {
			b := &(*k)[j]
			b.shown = map[string]string{
				"left": "<", "right": ">", "up": "^", "down": "v", "shift+up": "S^", "shift+down": "Sv", "1": "one", "2": "two", "3": "three", "4": "four", "5": "five", "6": "six", "7": "seven",
			}[b.key] + map[bool]string{true: b.shown}[b.key != "left" && b.key != "right" && b.key != "up" && b.key != "down" && b.key != "shift+up" && b.key != "shift+down" && !strings.Contains("1234567", b.key)]
		}
	}
	defer func() {
		for i, k := range maps {
			*k = saved[i]
		}
	}()
	s := newService()
	s.say(numbered(0, 100)...)
	r := newRig(t, s, "en", 100, 24)
	r.shows("● Running")
	r.keys("2")
	r.shows("S^v scroll")
	r.keys("shift+tab")
	r.shows("<> choose", "one-seven go straight in")
	r.keys("ctrl+s")
	r.shows("^v choose")
	r.keys("esc", "esc")
	r.leaves()
	r.shows("one-seven go straight in")
	r.ask("stop")
	r.shows("Stop Minecraft?", "<> choose")
	for _, old := range []string{"←", "→", "↑", "↓", "1-7"} {
		if strings.Contains(r.text(), old) {
			t.Errorf("%s is written somewhere else\n%s", old, r.text())
		}
	}
}
