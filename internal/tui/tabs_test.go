// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
)

// The first thing that the bar says is how to go to the other tabs, and the numbers are
// only in the titles where they are not text. At the right there is always the server.
func TestWayToTheOtherTab(t *testing.T) {
	t.Parallel()
	for lang, tt := range map[string]struct{ here, away, summaryTabs, consoleTabs, running, live, last, filter, cancel string }{
		"en": {"←→ choose Ctrl+S server", "Enter send Ctrl+F filter Shift+Tab tabs", "[1 Summ.] 2 Cons.  3 Play.  4 Mods  5 Backu.  6 Updat.  7 Setti.", "Summ.    Cons.    Play.    Mods    Backu.    Updat.    Setti.", "● Running", "Console · live", "Ctrl+C quit", "filter ›", "Esc cancel"},
		"es": {"←→ elegir Ctrl+S servidor", "Enter enviar Ctrl+F filtrar Shift+Tab pestañas", "[1 Resu.] 2 Cons.  3 Juga.  4 Mods  5 Back.  6 Upda.  7 Ajust.", "Resu.    Cons.    Juga.    Mods    Back.    Upda.    Ajust.", "● En marcha", "Consola · en vivo", "Ctrl+C salir", "filtrar ›", "Esc cancelar"},
	} {
		s := newService()
		s.say(numbered(0, 500)...)
		r := newRig(t, s, lang, 80, 24)
		r.shows(tt.running)
		looks := func(tabs, first string) {
			t.Helper()
			rows := strings.Split(r.text(), "\n")
			if got := rows[0]; !strings.HasPrefix(strings.TrimSpace(got), tabs+"  ") || !strings.HasSuffix(strings.TrimRight(got, " "), tt.running+" ▾") {
				t.Errorf("%s: the tabs are %q, want %q", lang, got, tabs)
			}
			if bar := strings.Join(strings.Fields(rows[len(rows)-1]), " "); !strings.HasPrefix(bar, first+" ") {
				t.Errorf("%s: the bar is %q, want first %q", lang, bar, first)
			}
			r.fits(80, 24)
		}
		looks(tt.summaryTabs, tt.here)
		r.keys("2")
		r.shows(tt.live, "line 000499.", tt.last)
		looks(tt.consoleTabs, tt.away)
		if bar := r.text()[strings.LastIndex(r.text(), "\n"):]; !strings.Contains(bar, tt.last) {
			t.Errorf("%s: not all in one row: %q", lang, bar)
		}

		// What was being done in the console is as it was.
		r.types("say 12")
		r.keys("pgup", "pgup")
		before := r.text()
		r.leaves()
		looks(tt.summaryTabs, tt.here)
		r.keys("2")
		if after := r.text(); after != before {
			t.Errorf("%s: it was\n%s\nand is\n%s", lang, before, after)
		}
		r.keys("ctrl+f")
		r.types("12")
		r.shows(tt.filter+" 12", tt.cancel)
		r.keys("esc") // only the filter
		r.shows("› say 12")
		r.keys("ctrl+end")
		looks(tt.consoleTabs, tt.away)

		r.click("Shift+Tab")
		if !r.m.tabbing {
			t.Errorf("%s: a click on Shift+Tab does not go to the tabs", lang)
		}
		r.keys("1")
		looks(tt.summaryTabs, tt.here)
		r.click(strings.Fields(tt.consoleTabs)[1])
		r.shows("› say 12")
		r.click(strings.Fields(tt.consoleTabs)[0])
		looks(tt.summaryTabs, tt.here)
		if s.called("command") != 0 {
			t.Errorf("%v", s.all())
		}
	}
}

// Tab never takes the focus anywhere: it only completes commands, in the Console. Here
// the service has none yet, which is said.
func TestTabDoesNothing(t *testing.T) {
	t.Parallel()
	// Without its text and with it, as some terminals send it.
	tabs := []tea.KeyPressMsg{{Code: tea.KeyTab}, {Code: tea.KeyTab, Text: "\t"}}
	r := newRig(t, newService(), "en", 80, 24)
	r.shows("Ana, Luis, Pepe")
	for _, where := range []string{"", "2", "ctrl+f"} {
		if where != "" {
			r.keys(where)
			r.types("say ")
		}
		r.consoleSettled()
		before, tab := r.text(), r.m.screen
		for _, k := range tabs {
			r.send(k)
		}
		if where == "2" {
			r.shows("Commands cannot be completed yet")
			before = r.text()
			for _, k := range tabs { // said once
				r.send(k)
			}
		}
		if r.m.screen != tab || r.m.tabbing != (tab == summary) || r.text() != before {
			t.Errorf("after %q it was\n%s\nand is\n%s", where, before, r.text())
		}
	}
	if in, filter := r.m.console.input.Value(), r.m.console.filter.Value(); in != "say " || filter != "say " {
		t.Errorf("%q %q", in, filter)
	}
}

func TestPastedTab(t *testing.T) {
	t.Parallel()
	r := newRig(t, newService(), "en", 80, 24)
	r.shows("● Running")
	r.send(tea.PasteMsg{Content: "a\tb\t"})
	if r.m.screen != summary {
		t.Error("it leaves the summary")
	}
	r.keys("2")
	r.send(tea.PasteMsg{Content: "say a\tb"})
	if got := strings.Join(strings.Fields(r.m.console.input.Value()), " "); r.m.screen != console || got != "say a b" || strings.Contains(r.m.console.input.Value(), "\t") {
		t.Errorf("%q in\n%s", r.m.console.input.Value(), r.text())
	}
}

func TestWaitingText(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string]string{"en": "This updates by itself once it is solved.", "es": "Esto se actualizará solo en cuanto se resuelva."} {
		s := newService()
		s.err = api.ErrNoDaemon
		newRig(t, s, lang, 80, 24).shows(want)
	}
}

// The way to see the whole log again is said.
func TestEscClearsTheFilter(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("家", 60)
	for lang, tt := range map[string]struct{ clear, cancel, apply, title, level, none, how, running, live string }{
		"en": {"Esc clear filter", "Esc cancel", "Enter apply", "filter: ", "WARN or worse", "No line matches the filter.", "Esc clears it.", "● Running", "Console · live"},
		"es": {"Esc quitar filtro", "Esc cancelar", "Enter aplicar", "filtro: ", "WARN o más grave", "Ninguna línea coincide con el filtro.", "Esc lo quita.", "● En marcha", "Consola · en vivo"},
	} {
		s := newService()
		s.say(numbered(0, 500)...)
		r := newRig(t, s, lang, 80, 24)
		r.shows(tt.running)
		r.keys("2")
		r.shows("line 000499.")
		r.types("say 12")
		first := func(want string) {
			t.Helper()
			rows := strings.Split(r.text(), "\n")
			if bar := strings.Join(strings.Fields(rows[len(rows)-1]), " "); !strings.HasPrefix(bar, want+" ") || !strings.Contains(bar, "Ctrl+C ") {
				t.Errorf("%s: the bar is %q, want first %q, and how to leave", lang, bar, want)
			}
			r.fits(80, 24)
		}
		title := func() string { return strings.Split(r.text(), "\n")[2] }
		whole := func() {
			t.Helper()
			r.shows("line 000499.", "line 000490.", "› say 12", tt.live)
			if strings.Contains(title(), tt.title) || !r.m.console.log.live {
				t.Errorf("%s: %s", lang, r.text())
			}
			first(map[string]string{"en": "Enter send Ctrl+F filter", "es": "Enter enviar Ctrl+F filtrar"}[lang])
		}
		filter := func(text string) {
			r.keys("ctrl+f", "ctrl+u")
			r.types(text)
			r.keys("enter")
		}

		filter("00012")
		r.shows("line 000129.", tt.live+" · "+tt.title+"«00012»")
		r.hides("line 000499.")
		first(map[string]string{"en": "Enter send ", "es": "Enter enviar "}[lang] + tt.clear)
		r.keys("esc")
		whole()

		r.keys("ctrl+l")
		r.shows(tt.title+tt.level, tt.none+" "+tt.how)
		first(map[string]string{"en": "Enter send ", "es": "Enter enviar "}[lang] + tt.clear)
		filter("00012")
		r.shows(tt.title + tt.level + " · «00012»")
		r.keys("ctrl+f") // the line is open: Esc is about it
		r.types("99")
		if r.says(tt.how) {
			t.Errorf("%s: Esc does something else now: %s", lang, r.text())
		}
		r.shows(tt.cancel)
		first(tt.apply)
		r.keys("esc")
		r.shows("«00012»", tt.none+" "+tt.how)
		r.click(tt.clear)
		whole()

		filter("00012")
		filter("") // as before
		whole()

		r.keys("ctrl+l")
		filter(long)
		r.shows(tt.title+tt.level+" · «家", "…»")
		r.send(tea.WindowSizeMsg{Width: 40, Height: 12})
		r.fits(40, 12)
		r.send(tea.WindowSizeMsg{Width: 80, Height: 24})
		r.keys("esc", "esc") // the second one has nothing to do
		whole()
	}
}

// The console can be the first tab. Everything is as when it is opened later.
func TestStartInTheConsole(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(info("hello there"))
	r := newRigOn(t, s, "en", 80, 24, console)
	r.shows("Console · live", "hello there", "Shift+Tab tabs")
	if s.called("players") != 0 {
		t.Error("it asks who is playing, and nobody sees it")
	}
	r.leaves()
	r.shows("● Running", "Ana, Luis, Pepe")

	// Without a service the reason is said once, and it opens when there is one.
	for _, slow := range []bool{false, true} {
		s := newService()
		s.say(info("hello there"))
		s.err = api.ErrPermission // the log does not wait for this to change
		status := make(chan struct{})
		if slow {
			s.waits["status"] = status
		}
		r := newRigOn(t, s, "en", 80, 24, console)
		if slow {
			r.until("it asks for the log", func() bool { return s.called("logs") > 2 })
			s.change(func() { delete(s.waits, "status") })
			close(status)
		}
		r.shows("No permission")
		r.polled() // that the reason does not come twice: a poll that comes after
		if n := strings.Count(r.text(), "sudo usermod"); n != 1 {
			t.Fatalf("the reason is there %d times\n%s", n, r.text())
		}
		s.change(func() { s.err = nil })
		r.shows("hello there", "Console · live")
		if r.says("usermod") {
			t.Fatalf("it is still there\n%s", r.text())
		}
	}
}

// The error of a log that ended can come after the status is good again: it goes away when
// the log is back, and another notice does not.
func TestTheReasonOfTheLogGoesWhenItIsBack(t *testing.T) {
	t.Parallel()
	for _, other := range []bool{false, true} {
		s := newService()
		s.say(info("hello there"))
		r := newRigOn(t, s, "en", 80, 24, console)
		r.shows("hello there", "● Running")
		r.send(feedMsg{feed: r.m.console.feed, over: true, err: api.ErrPermission})
		if !r.says("sudo usermod") {
			t.Fatalf("it does not say why\n%s", r.text())
		}
		if other {
			r.m.fail(api.ErrPermission)
		}
		s.say(info("one more line"))
		r.shows("one more line")
		if r.says("sudo usermod") != other {
			t.Errorf("another notice %v:\n%s", other, r.text())
		}
	}
}

// Whoever writes 2 and more letters on the Summary, without a pause, is writing: the
// letters are not for the Console that the 2 opens.
func TestWhatIsWrittenWithTheTwoIsNotForTheConsole(t *testing.T) {
	t.Parallel()
	r := newRig(t, newService(), "en", 80, 24)
	r.m.t.typing = 300 * time.Millisecond
	r.until("there is a status", func() bool { return r.m.online() })
	r.keys("2", "x", "y", "z")
	r.pass(30 * time.Millisecond)
	r.keys("w")
	if r.m.screen != console || r.m.console.input.Value() != "" {
		t.Fatalf("screen %v, it has %q", r.m.screen, r.m.console.input.Value())
	}
	r.pass(time.Second)
	r.types("list")
	if got := r.m.console.input.Value(); got != "list" {
		t.Errorf("after a pause it has %q", got)
	}
}

// Somebody slower, who writes a word with the 2 and ends it with Enter, sends nothing: not
// what was left written in the Console before, either. After a pause, Enter sends.
func TestASlowTypistSendsNothingByAccident(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRigOn(t, s, "en", 80, 24, console)
	r.m.t.typing = 300 * time.Millisecond
	r.until("there is a status", func() bool { return r.m.online() })
	r.types("say hi") // left there
	r.leaves()
	r.pass(time.Second)
	r.keys("2")
	r.done(func() { // that nothing is sent
		for _, k := range []string{"s", "t", "o", "p", "enter"} {
			r.pass(250 * time.Millisecond)
			r.keys(k)
		}
	})
	if n := s.called("command say hi"); n != 0 || r.m.screen != console || r.m.console.input.Value() != "say hi" {
		t.Fatalf("%d sent, screen %v, it has %q", n, r.m.screen, r.m.console.input.Value())
	}
	r.pass(time.Second)
	r.keys("enter")
	r.until("it is sent", func() bool { return s.called("command say hi") == 1 })
}
