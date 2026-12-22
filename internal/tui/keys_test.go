// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"os"
	"strings"
	"testing"
)

// The tests read the keys as on any keyboard, whatever the machine they run on.
// TestKeysOnAMac reads them as on a Mac.
func TestMain(m *testing.M) {
	onMac = false
	os.Exit(m.Run())
}

func TestKeyLabels(t *testing.T) {
	for shown, want := range map[string][2]string{
		"Ctrl+C":   {"Ctrl+C", "Ctrl+C"},
		"Ctrl+S":   {"Ctrl+S", "Ctrl+S"},
		"Enter":    {"Enter", "Enter"},
		"PgUp":     {"PgUp", "Fn+↑"},
		"PgDn":     {"PgDn", "Fn+↓"},
		"End":      {"End", "Fn+→"},
		"Ctrl+End": {"Ctrl+End", "Ctrl+Fn+→"},
		"Alt+X":    {"Alt+X", "Option+X"},
		"Shift+↑":  {"Shift+↑", "Shift+↑"},
	} {
		if got := label(shown, false); got != want[0] {
			t.Errorf("%s: %q, want %q", shown, got, want[0])
		}
		if got := label(shown, true); got != want[1] {
			t.Errorf("%s on a Mac: %q, want %q", shown, got, want[1])
		}
	}
}

// On a Mac the keys that its keyboards do not have are named as they are pressed there.
// It changes how all the keys are named, so it does not run beside the other tests.
func TestKeysOnAMac(t *testing.T) {
	onMac = true
	defer func() { onMac = false }()
	if got := consoleKeys.pair(scrollUp, scrollDown); got != "Fn+↑↓" {
		t.Errorf("%q", got)
	}
	s := newService()
	s.say(numbered(0, 100)...)
	r := newRigOn(t, s, "en", 80, 24, console)
	r.shows("line 000099.")
	r.keys("shift+up", "ctrl+f") // with the filter open, Esc is for the filter
	r.shows("lines below · Ctrl+Fn+→", "Ctrl+S server", "Ctrl+C quit")
	onMac = false
	r.keys("esc", "ctrl+end", "shift+up", "ctrl+f")
	r.shows("lines below · Ctrl+End")
}

// At 80x24, whatever is on the screen and in both languages, the bar has what is done to
// what has the focus, first, and how to leave, last; and mostly the server.
func TestBarsKeepWhatMatters(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		w := map[string]map[string]string{
			"en": {"server": "Ctrl+S server", "quit": "Ctrl+C quit", "filter": "Ctrl+F filter", "apply": "Enter apply", "in": "Enter go in",
				"leave": "Ctrl+C quit without changes", "next": "Enter next", "accept": "Enter accept", "open": "Enter open",
				"choose": "←→ choose", "send": "Enter send", "close": "Esc close"},
			"es": {"server": "Ctrl+S servidor", "quit": "Ctrl+C salir", "filter": "Ctrl+F filtrar", "apply": "Enter aplicar", "in": "Enter entrar",
				"leave": "Ctrl+C salir sin cambios", "next": "Enter seguir", "accept": "Enter aceptar", "open": "Enter abrir",
				"choose": "←→ elegir", "send": "Enter enviar", "close": "Esc cerrar"},
		}[lang]
		bar := func(r *rig, what string, want ...string) {
			t.Helper()
			r.fits(80, 24)
			rows := strings.Split(r.text(), "\n")
			got := strings.Join(strings.Fields(rows[len(rows)-1]), " ")
			for _, h := range want {
				if !strings.Contains(got, h) {
					t.Errorf("%s %s: no %q in %q", lang, what, h, got)
				}
			}
			if what != "menu" && !strings.HasSuffix(got, w["quit"]) && !strings.HasSuffix(got, w["leave"]) {
				t.Errorf("%s %s: how to leave is not the last in %q", lang, what, got)
			}
		}
		s := newService()
		s.say(numbered(0, 100)...)
		r := newRig(t, s, lang, 80, 24)
		r.shows(map[string]string{"en": "● Running", "es": "● En marcha"}[lang])
		bar(r, "summary", w["choose"], w["in"], w["server"], w["quit"])
		r.keys("2", "shift+tab")
		bar(r, "tabs", w["choose"], w["in"], w["server"], w["quit"])
		r.keys("esc")
		r.shows("line 000099.")
		bar(r, "console", w["send"], w["filter"], w["server"], w["quit"])
		r.keys("shift+up")
		bar(r, "console, scrolled", w["send"], w["filter"], w["quit"])
		// With what completes the commands, which has its key too.
		c := newService()
		c.tree = tree(t)
		c.say(numbered(0, 100)...)
		cr := newRigOn(t, c, lang, 80, 24, console)
		cr.until("the commands", func() bool { return cr.m.console.comp.data != nil })
		cr.shows("line 000099.")
		bar(cr, "console, with completion", w["send"], w["filter"], w["quit"], map[string]string{"en": "Tab complete", "es": "Tab completar"}[lang])
		cr.keys("shift+up")
		bar(cr, "console, with completion, scrolled", w["send"], map[string]string{"en": "Shift+Tab tabs", "es": "Shift+Tab pestañas"}[lang], w["quit"]) // the way out before the filter
		r.keys("ctrl+f")
		bar(r, "filter", w["apply"], w["server"], w["quit"])
		r.keys("esc", "esc", "ctrl+s")
		r.shows(strings.Replace(w["close"], "Esc", "Enter", 1)) // on Close, Enter closes it
		r.keys("down")
		r.shows(w["open"])
		bar(r, "menu", w["open"], w["close"])

		o := newRig(t, newSetupService(), lang, 80, 24)
		for step := 1; step <= 7; step++ {
			o.shows(stepText(lang, step))
			first := w["next"]
			switch step {
			case 3: // the search for more mods
				first = w["open"]
			case 7: // the box of the EULA
				first = map[string]string{"en": "Space mark", "es": "Space marcar"}[lang]
			}
			bar(o, stepText(lang, step), first, w["leave"])
			if step < 7 {
				o.onward(step)
			}
		}
	}
}

func stepText(lang string, n int) string {
	return map[string][]string{
		"en": {"", "Step 1 of 7", "Step 2 of 7", "Step 3 of 7", "Step 4 of 7", "Step 5 of 7", "Step 6 of 7", "Step 7 of 7"},
		"es": {"", "Paso 1 de 7", "Paso 2 de 7", "Paso 3 de 7", "Paso 4 de 7", "Paso 5 de 7", "Paso 6 de 7", "Paso 7 de 7"},
	}[lang][n]
}
