package tui

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// place is a screen with the focus somewhere, and how to get there from the start.
type place struct {
	name  string
	setup bool   // in the onboarding, not with a server
	text  bool   // the focus is on something where letters are written
	first string // the key that the bar names first: the one for the focus
	reach func(r *rig)
}

// places are the screens of the interface and the places of the focus in each.
func places() []place {
	popup := func(open func(r *rig)) func(r *rig) {
		return func(r *rig) {
			open(r)
			r.until("the pop-up", func() bool { return r.m.popup != nil })
			r.pass(time.Second)
		}
	}
	settingsAt := func(key string) func(r *rig) {
		return func(r *rig) {
			r.keys("3")
			r.until("the settings", func() bool { return r.m.settings.loaded })
			r.toSetting(key)
		}
	}
	withDraft := func(then func(r *rig)) func(r *rig) {
		return func(r *rig) {
			settingsAt("difficulty")(r)
			r.keys("right")
			r.text()
			then(r)
		}
	}
	step := func(n int, then ...string) func(r *rig) {
		return func(r *rig) {
			r.until("the first step", func() bool { return r.m.ob != nil && r.m.ob.base != nil && r.m.onboardingView() == viewForm })
			for range n {
				r.pass(time.Second)
				r.keys("enter")
				r.until("the step", func() bool { return r.m.ob.planning == nil })
			}
			r.keys(then...)
		}
	}
	return []place{
		{name: "summary", first: "←→", reach: func(r *rig) {}},
		{name: "tabs, from the console", first: "←→", reach: func(r *rig) { r.keys("2", "shift+tab") }},
		{name: "tabs, on the server", first: "←→", reach: func(r *rig) { r.keys("right", "right", "right") }},
		{name: "tabs, from the settings", first: "←→", reach: func(r *rig) { settingsAt("server.memory")(r); r.keys("shift+tab") }},
		{name: "console", text: true, first: "Enter", reach: func(r *rig) { r.keys("2") }},
		{name: "console, scrolled", text: true, first: "Enter", reach: func(r *rig) { r.keys("2", "pgup") }},
		{name: "console, filter", text: true, first: "Enter", reach: func(r *rig) { r.keys("2", "ctrl+f") }},
		{name: "settings, a value", first: "←→", reach: settingsAt("server.memory")},
		{name: "settings, a box", first: "Space", reach: settingsAt("white-list")},
		{name: "settings, a text", first: "Enter", reach: settingsAt("motd")},
		{name: "settings, the last", first: "Space", reach: settingsAt("ui.mouse")},
		{name: "settings, writing", text: true, first: "Enter", reach: func(r *rig) { settingsAt("motd")(r); r.keys("enter") }},
		{name: "settings, a draft", first: "←→", reach: withDraft(func(r *rig) {})},
		{name: "settings, Save", first: "Enter", reach: withDraft(func(r *rig) { r.keys("tab") })},
		{name: "settings, Discard", first: "Enter", reach: withDraft(func(r *rig) { r.keys("tab", "tab") })},
		{name: "menu", first: "Enter", reach: popup(func(r *rig) { r.keys("ctrl+s") })},
		{name: "stop", first: "Enter", reach: popup(func(r *rig) { r.until("a status", r.m.online); r.ask("stop") })},
		{name: "unsaved", first: "Enter", reach: popup(withDraft(func(r *rig) { r.keys("ctrl+s") }))},
		{name: "step 1", setup: true, first: "Enter", reach: step(0)},
		{name: "step 2", setup: true, first: "Enter", reach: step(1)},
		{name: "step 2, the box", setup: true, first: "Space", reach: step(1, strings.Fields(strings.Repeat("down ", 10))...)},
		{name: "step 3", setup: true, first: "←→", reach: step(2)},
		{name: "step 4", setup: true, first: "Enter", reach: step(3)},
		{name: "step 4, the name", setup: true, text: true, first: "Enter", reach: step(3, "down", "down")},
		{name: "step 4, hardcore", setup: true, first: "Space", reach: step(3, "down", "down", "down")},
		{name: "step 5", setup: true, first: "Space", reach: step(4)},
		{name: "step 5, Install", setup: true, first: "Enter", reach: step(4, "tab")},
		{name: "step 5, Back", setup: true, first: "Enter", reach: step(4, "tab", "shift+tab")},
	}
}

// where is all that tells where the focus is and what is chosen: two equal ones are the
// same place, with the same values.
func where(r *rig) string {
	m := r.m
	all := fmt.Sprintf("screen %v tabbing %v chosen %v mouse %v quit %v left %v", m.screen, m.tabbing, m.chosen, m.mouse, r.quit, m.left)
	if p := m.popup; p != nil {
		all += fmt.Sprintf(" popup %v %d", reflect.TypeOf(p.dialog), p.focus)
	}
	s := &m.settings
	all += fmt.Sprintf(" setting %s %d %v %v", s.focus, s.button, s.draft, s.edit != nil)
	c := &m.console
	all += fmt.Sprintf(" console %q %q %v %v", c.input.Value(), c.filter.Value(), c.filtering, c.log.live)
	if o := m.ob; o != nil {
		all += fmt.Sprintf(" step %d %+v %v %v %v %v %d %q", o.step, o.at, o.loader, o.choice, o.tests, o.open, o.memory, o.admin.Value())
		all += fmt.Sprintf(" %v %v", o.hardcore, o.eula)
	}
	return all
}

// The rules of docs/tui-controls.md, in every place of the focus, in both languages and
// at 80x24 and 40x10.
func TestControlsAreConsistent(t *testing.T) {
	t.Parallel()
	letters := strings.Split("abcdefghijklmnopqrstuvwxyzQSY", "")
	for _, pl := range places() {
		for _, lang := range []string{"en", "es"} {
			for _, size := range [][2]int{{80, 24}, {40, 10}} {
				t.Run(fmt.Sprintf("%s %s %dx%d", pl.name, lang, size[0], size[1]), func(t *testing.T) {
					t.Parallel()
					open := func() *rig {
						t.Helper()
						s := newService()
						if pl.setup {
							s = newSetupService()
						}
						s.say(numbered(0, 100)...)
						r := newRig(t, s, lang, size[0], size[1])
						if !pl.setup {
							r.shows(map[string]string{"en": "● Running", "es": "● En marcha"}[lang])
						}
						pl.reach(r)
						r.text()
						return r
					}
					r := open()
					here := where(r)
					screen, popup := r.m.screen, r.m.popup

					// The bar names the key for the focus first, and how to leave last.
					rows := strings.Split(r.text(), "\n")
					bar := strings.Join(strings.Fields(rows[len(rows)-1]), " ")
					if !strings.HasPrefix(bar, pl.first+" ") {
						t.Errorf("the bar begins %q, want %q", bar, pl.first)
					}
					if quit := strings.LastIndex(bar, "Ctrl+C"); quit < 0 || strings.Contains(bar[quit:], "  ") || strings.Count(bar[quit:], "+") != 1 {
						t.Errorf("Ctrl+C is not the last in %q", bar)
					}
					r.fits(size[0], size[1])

					// Tab never changes the tab, nor the one chosen in the tab bar, nor closes
					// a pop-up.
					chosen := r.m.chosen
					for range 3 {
						r.keys("tab")
						if r.m.screen != screen || r.m.chosen != chosen && r.m.chosen != screen || (popup == nil) != (r.m.popup == nil) {
							t.Fatalf("Tab goes from %s to %v\n%s", here, r.m.screen, r.text())
						}
					}

					// ↑↓ never take the focus to a button, nor out of the content.
					if popup == nil && !strings.HasPrefix(pl.name, "console") {
						for _, key := range []string{"down", "up"} {
							r = open()
							buttons := r.m.settings.button
							var on bool
							if r.m.ob != nil {
								on = r.m.ob.focused(r.m).onButtons()
							}
							tabbing := r.m.tabbing
							for range 30 {
								r.keys(key)
							}
							if r.m.settings.button != buttons || r.m.tabbing != tabbing || r.m.screen != screen {
								t.Errorf("%s goes to a button or out: %s", key, where(r))
							}
							if r.m.ob != nil && !on && r.m.ob.focused(r.m).onButtons() {
								t.Errorf("%s goes to a button: %s", key, where(r))
							}
						}
					}

					// Esc never changes the tab, nor quits, nor drops the draft.
					r = open()
					draft := len(r.m.settings.draft)
					for range 3 {
						r.keys("esc")
						if r.m.screen != screen || r.quit || r.m.left || len(r.m.settings.draft) != draft {
							t.Fatalf("Esc goes from %s to %s", here, where(r))
						}
					}

					// Letters do nothing where they are not written.
					if !pl.text {
						r = open()
						calls := len(r.s.all())
						for _, l := range letters {
							r.keys(l)
						}
						r.idle(5 * time.Millisecond)
						if got := where(r); got != here {
							t.Errorf("letters move it from\n%s\nto\n%s", here, got)
						}
						for _, c := range r.s.all()[calls:] { // what changes something; reading is not
							if slices.ContainsFunc([]string{"start", "stop", "restart", "kill", "cancel", "command", "set ", "save ", "setup"}, func(p string) bool { return strings.HasPrefix(c, p) }) {
								t.Errorf("letters ask for %q", c)
							}
						}
					}

					// A pop-up does not go round: one key too many stays on the last button.
					if popup != nil {
						r = open()
						last := len(r.m.popup.dialog.sheet(r.m).buttons) - 1
						for _, tt := range []struct {
							keys []string
							want int
						}{
							{[]string{"right", "right", "right", "right"}, last},
							{[]string{"left", "left", "left", "left"}, 0},
							{[]string{"tab", "tab", "tab", "tab"}, last},
							{[]string{"shift+tab", "shift+tab", "shift+tab", "shift+tab"}, 0},
							{[]string{"down", "down", "down", "down"}, last},
							{[]string{"up", "up", "up", "up"}, 0},
						} {
							r.keys(tt.keys...)
							if r.m.popup == nil || r.m.popup.focus != tt.want {
								t.Errorf("%v: on %s", tt.keys, where(r))
							}
						}
					}
				})
			}
		}
	}
}
