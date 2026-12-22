// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

func TestSummary80x24(t *testing.T) {
	t.Parallel()
	s := newService()
	s.st.History = []state.Event{event(0, "pepe", "start", ""), event(48*time.Hour, "ana", "command", "say hola")}
	r := newRig(t, s, "es", 80, 24)
	r.shows("Fabric 26.3", "● En marcha   desde hace 3 d 4 h", "3 de 20    Ana, Luis, Pepe", "3,1 de 6 GB",
		"1 Resumen", "2 Consola", "Lo último", "pepe ha arrancado Minecraft", "ana ha escrito: say hola",
		"←→ elegir", "Ctrl+S servidor", "Ctrl+C salir", "[1 Resumen]")
	r.fits(80, 24)
	if n := len(strings.Split(r.text(), "\n")); n != 24 {
		t.Errorf("%d lines", n)
	}
	r.shows("Mods        ninguno")
	for _, not := range []string{"Pendiente", "Cambia los mods", "│ Updates", "tui.", "%!"} {
		if strings.Contains(r.text(), not) {
			t.Errorf("it shows %q\n%s", not, r.text())
		}
	}
	s.change(func() { s.st.Warnings = []i18n.Message{msg("daemon.fix_config", "/etc/mcsctl/config.toml")} })
	r.shows("Pendiente", "! arregla los ajustes con: sudoedit /etc/mcsctl/config.toml")
	r.fits(80, 24)
}

func TestSmallTerminal(t *testing.T) {
	t.Parallel()
	s := newService()
	s.st.Warnings = []i18n.Message{msg("daemon.foreign_files", "3", "minecraft", "minecraft:", "/var/lib/mcsctl/minecraft")}
	s.st.Reason = msg("supervisor.mods", "abc")
	s.say(numbered(0, 50)...)
	s.say(info("%s", strings.Repeat("long ", 100)), info("%s", strings.Repeat("家", 200)))
	for _, size := range [][2]int{{40, 10}, {1, 1}, {0, 0}, {80, 1}, {1, 24}, {20, 8}, {21, 9}, {30, 5}, {59, 16}, {300, 100}} {
		for _, lang := range []string{"en", "es"} {
			r := newRig(t, s, lang, 80, 24)
			r.shows("26.3")
			for _, keys := range [][]string{nil, {"s"}, {"esc", "2"}, {"pgup"}, {"ctrl+s"}, {"esc", "shift+tab"}} {
				r.keys(keys...)
				r.consoleSettled()
				r.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
				r.fits(size[0], size[1])
				r.down(0, 0)
				r.move(size[0]/2, size[1]/2)
				r.fits(size[0], size[1])
				r.up(size[0]/2, size[1]/2)
				r.send(tea.WindowSizeMsg{Width: 80, Height: 24})
				r.fits(80, 24)
			}
		}
	}
}

func TestKeys(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(info("hello there"))
	r := newRig(t, s, "en", 80, 24)
	r.shows("Running")
	r.keys("2")
	r.shows("Console · live", "hello there")
	r.keys("1", "q", "s", "m")
	r.shows("› 1qsm")
	r.keys("esc") // it never leaves the tab
	r.shows("› 1qsm")
	r.leaves()
	r.shows("for 3 d")
	r.keys("1", "2")
	r.shows("› 1qsm")
	r.leaves()
	for _, l := range []string{"q", "s", "r", "a", "m"} { // letters are never commands, now or later
		if _, cmd := r.m.Update(press(l)); cmd != nil {
			t.Errorf("%q gives something to do", l)
		}
	}
	if r.quit || r.m.popup != nil || !r.m.mouse {
		t.Fatalf("a letter did something\n%s", r.text())
	}
	r.keys("ctrl+c")
	r.until("quits", func() bool { return r.quit })
	r.quit = false
	r.keys("2", "ctrl+c")
	r.until("quits from the console", func() bool { return r.quit })
	if s.called("stop")+s.called("restart") != 0 {
		t.Errorf("%v", s.all())
	}
}

func TestMouseTabs(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(info("hello there"))
	r := newRig(t, s, "es", 80, 24)
	r.shows("En marcha")
	r.click("2 Consola")
	r.shows("hello there")
	r.click("Resumen")
	r.shows("En marcha")
	r.click("● En marcha ▾")
	r.pass(time.Minute)
	r.click("  Parar  ")
	r.shows("¿Parar Minecraft?")
	// Twice in the same place, whatever is there now.
	r.done(func() { r.click("  Parar  ") }) // that a double click stops nothing
	if n := s.called("stop"); n != 0 {
		t.Fatal("a double click stopped the server")
	}
	r.pass(time.Minute) // then the players are asked again, and the question waits again
	n := s.called("players")
	r.until("asks", func() bool { return s.called("players") > n && !r.m.players.asking })
	r.pass(time.Second)
	r.click("Cancelar")
	r.hides("¿Parar")
	r.click("● En marcha ▾")
	r.pass(time.Minute)
	r.click("  Parar  ")
	r.shows("¿Parar Minecraft?")
	r.pass(time.Minute)
	r.click("Esc cerrar")
	r.hides("¿Parar")
	r.click("● En marcha ▾")
	r.pass(time.Minute)
	r.click("  Parar  ")
	r.pass(time.Minute)
	r.click("  Parar  ")
	r.until("stops", func() bool { return s.called("stop") == 1 })
}

func TestMouseSetting(t *testing.T) {
	t.Parallel()
	r := newRig(t, newService(), "en", 80, 24)
	r.shows("Running")
	if r.m.View().MouseMode != tea.MouseModeCellMotion || !r.m.View().AltScreen {
		t.Error("no mouse, or not in its own screen")
	}
	r.keys("m")
	if r.m.View().MouseMode == tea.MouseModeNone {
		t.Error("a letter frees the mouse")
	}
	r.keys("ctrl+t")
	if r.m.View().MouseMode != tea.MouseModeNone {
		t.Error("Ctrl+T does not free the mouse")
	}
	r.keys("2", "m", "ctrl+t")
	if r.m.View().MouseMode == tea.MouseModeNone || r.m.console.input.Value() != "m" {
		t.Error("Ctrl+T is not the same in the console, or m is not text there")
	}
	r.keys("6", "ctrl+t")
	if r.m.View().MouseMode != tea.MouseModeNone {
		t.Error("Ctrl+T does not free the mouse in the settings")
	}
	if off := newModel(t.Context(), newService(), i18n.New("en"), false); off.View().MouseMode != tea.MouseModeNone {
		t.Error("the setting is ignored")
	}
}

// Only the words are translated.
func TestSameKeysInEveryLanguage(t *testing.T) {
	t.Parallel()
	keys := func(lang string) (all []string) {
		s := newService()
		s.say(numbered(0, 100)...)
		r := newRig(t, s, lang, 200, 24)
		r.until("is running", func() bool { return r.m.phase() == "running" })
		look := func() {
			page := r.m.base()
			for _, z := range page.zones {
				if key, _, ok := strings.Cut(z.text, " "); ok && z.y == len(page.rows)-1 {
					all = append(all, key)
				}
			}
		}
		look()
		r.keys("shift+tab")
		look()
		r.keys("2")
		look()
		r.until("reads the log", func() bool { return len(r.m.console.log.lines) == 100 })
		r.keys("pgup")
		r.shows("· Esc")
		look()
		r.keys("ctrl+f")
		look()
		return all
	}
	if en, es := keys("en"), keys("es"); len(en) < 15 || !slices.Equal(en, es) {
		t.Errorf("%q\n%q", en, es)
	}
}

func TestCancelInTheHistory(t *testing.T) {
	t.Parallel()
	s := newService()
	s.st.History = []state.Event{event(0, "ana", "cancel", "stop"), event(0, "luis", "cancel", "restart"), event(0, "eva", "cancel", "other")}
	r := newRig(t, s, "en", 80, 24)
	r.shows("ana cancelled the stop", "luis cancelled the restart", "eva: cancel other")
}

func TestForceInTheHistory(t *testing.T) {
	t.Parallel()
	s := newService()
	s.st.History = []state.Event{event(0, "ana", "kill", ""), event(0, "luis", "kill", api.Unseen), event(0, "eva", "stop", api.Crashed)}
	r := newRig(t, s, "en", 80, 24)
	r.shows("ana forced Minecraft to end", "luis tried to force Minecraft to end; it may not have saved",
		"eva kept Minecraft stopped after it had crashed")
}

func (r *rig) accepts() {
	r.t.Helper()
	r.pass(time.Second)
	r.keys("right")
	r.pass(time.Second)
	r.keys("enter")
}

func TestLongOperations(t *testing.T) {
	t.Parallel()
	s := newService()
	s.waits["restart"] = make(chan struct{})
	s.fails["start"] = &api.Error{Code: 409, Msgs: []i18n.Message{msg("daemon.busy_restart")}}
	r := newRig(t, s, "en", 80, 24)
	r.shows("Running")
	r.ask("restart")
	r.accepts()
	r.shows("Restarting Minecraft")
	r.until("the restart is asked for", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.asked) > 0 })
	s.change(func() { // between both halves
		s.st.Phase, s.st.Operation = "stopped", &api.Operation{ID: s.asked[0].ID, Name: "restart", Step: api.StepStarting}
	})
	r.shows("Stopped")
	r.keys("esc", "2", "x")
	r.shows("› x") // it does not wait
	r.leaves()
	r.ask("start")
	r.shows("the server is being restarted; try again when that ends")
	s.change(func() { s.st.Phase, s.st.Operation = "running", nil })
	close(s.waits["restart"])
	r.shows("✓ Minecraft is running")
	r.hides("try again")
}

func TestPlayersAreAskedSlowly(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	want := func(n int, when string) {
		t.Helper()
		r.until(fmt.Sprintf("asks %d times %s", n, when), func() bool { return s.called("players") >= n })
		r.polled() // that they do not ask again: a poll that comes after
		if got := s.called("players"); got != n {
			t.Fatalf("%s: asked %d times, want %d", when, got, n)
		}
	}
	want(1, "on opening")
	r.pass(9 * time.Second)
	want(1, "before the interval")
	r.pass(1 * time.Second)
	want(2, "after it")
	r.keys("2")
	r.pass(time.Hour)
	want(2, "in the console")
	r.leaves()
	want(3, "on returning")
	for range 10 {
		r.keys("2")
		r.leaves()
	}
	want(3, "going back and forth")
	s.change(func() { s.st.Phase = "starting" })
	r.shows("Starting")
	s.change(func() { s.st.Phase, s.st.Since = "running", time.Now() })
	want(4, "after a start")
	s.change(func() { s.st.Phase = "stopped" })
	r.shows("Stopped")
	r.pass(time.Hour)
	want(4, "stopped")
}

// A service that takes long to answer gets no more questions meanwhile.
func TestSlowStatus(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.shows("Ana, Luis, Pepe")
	r.until("it asks again", func() bool { return s.called("status") >= 2 })
	answer := make(chan struct{})
	s.change(func() { s.waits["status"], s.waits["restart"] = answer, answer })
	// The one that was on its way comes, and the next one waits. Only one is asked at a
	// time, so then no other can be on its way.
	r.until("a question waits", func() bool { return s.holding() == 1 })
	before, polls := s.called("status"), r.m.polls
	for range 5 { // each one asks for the status, too
		r.ask("restart")
		r.pass(time.Minute)
		r.keys("y")
		r.send(tea.ResumeMsg{})
	}
	// Nothing ends while the answer is held, so there is nothing to wait for: a request
	// is begun by the model, which counts it, before its command runs.
	if n := r.m.polls - polls; n != 0 {
		t.Errorf("%d more polls while one waits", n)
	}
	if n := s.called("status") - before; n != 0 {
		t.Errorf("%d more requests while one waits", n)
	}
	s.change(func() { delete(s.waits, "status") })
	close(answer)
	r.until("goes on", func() bool { return s.called("status") > before+3 })
}

func TestUnknownNumbers(t *testing.T) {
	t.Parallel()
	s := newService()
	s.st.RSSBytes = 0
	r := newRig(t, s, "en", 80, 24)
	r.shows("3 of 20    Ana, Luis, Pepe", "unknown; at most 6 GB")
	s.change(func() { s.st.MaxHeapBytes = 0 })
	r.shows("Memory      unknown ")
	s.change(func() { s.st.RSSBytes = 1 << 30 })
	r.shows("Memory      1 GB; the maximum is unknown")
	s.change(func() { s.st.RSSBytes, s.st.MaxHeapBytes = 0, 6<<30 })
	r.shows("unknown; at most 6 GB")
	if regexp.MustCompile(`\b0 (of|/)`).MatchString(r.text()) {
		t.Errorf("a zero that nobody knows\n%s", r.text())
	}
	s.change(func() { s.players = nil })
	r.pass(time.Minute)
	r.shows("unknown    last seen: Ana, Luis, Pepe")
	s.change(func() { s.players = &api.Players{Online: 2, Max: 20} })
	r.pass(time.Minute)
	r.shows("2 of 20    last seen: Ana, Luis, Pepe")
	s.change(func() { s.players = &api.Players{Max: 20, Names: []string{}} })
	r.pass(time.Minute)
	r.shows("0 of 20")
	r.hides("Ana")
	s.change(func() {
		s.players = &api.Players{Online: 60, Max: 100}
		for i := range 60 {
			s.players.Names = append(s.players.Names, fmt.Sprint("player", i))
		}
	})
	r.pass(time.Minute)
	r.shows("player0, player1", "and 5")
	r.fits(80, 24)
}

func TestProblems(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		err  error
		want string
	}{
		{api.ErrNoDaemon, "sudo systemctl start mcsctl"},
		{api.ErrPermission, "sudo usermod -aG minecraft $USER"},
		{api.ErrProtocol, "sudo systemctl restart mcsctl"},
	} {
		s := newService()
		s.say(info("hello there"))
		s.err = tt.err
		r := newRig(t, s, "es", 80, 24)
		r.shows(tt.want)
		r.fits(80, 24)
		r.done(func() { // that nothing is asked of the service
			r.ask("stop")
			r.ask("restart")
			r.ask("start")
		})
		if n := s.called("stop") + s.called("restart") + s.called("start"); n != 0 {
			t.Errorf("%v: %v", tt.err, s.all())
		}
		r.keys("2")
		r.shows(tt.want)
		r.fits(80, 24)
		r.leaves()
		s.change(func() { s.err = nil })
		r.shows("● En marcha")
		r.keys("2")
		r.shows("hello there")
	}

	// A command that can be copied is in one row.
	s := newService()
	s.err = api.ErrProtocol
	r := newRig(t, s, "es", 80, 24)
	r.until("the command", func() bool { return strings.Contains(r.text(), "│ sudo systemctl restart mcsctl ") })

	s = newService()
	s.st = api.Status{Phase: "stopped", Since: time.Now()}
	r = newRig(t, s, "es", 80, 24)
	r.shows("Sin configurar", "mcsctl setup")
	if strings.Contains(r.text(), "arrancar") {
		t.Errorf("there is nothing to start\n%s", r.text())
	}
	s.change(func() { s.st.Reason = msg("instance.bad_manifest", "/var/lib/mcsctl/minecraft/mcsctl.json", "loader") })
	r.shows("✗ Con error", "Motivo", "/var/lib/mcsctl/minecraft/mcsctl.json")
	s.change(func() { s.st = newService().st })
	r.shows("● En marcha")
}

func TestConsoleMemory(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(numbered(0, 10)...)
	r := newRig(t, s, "en", 80, 24)
	r.keys("2")
	r.shows("line 000009.")
	s.say(numbered(10, 100_000)...)
	most := 0
	r.until("the last line", func() bool {
		most = max(most, len(r.m.console.log.lines))
		return strings.Contains(r.text(), "line 099999.")
	})
	if most > 2000 {
		t.Errorf("%d lines in memory", most)
	}
	before := s.called("logs")
	for range 150 {
		r.keys("pgup")
		r.step() // fast on purpose: what is in memory is bounded at any moment
		most = max(most, len(r.m.console.log.lines))
	}
	r.until("asks for older lines", func() bool { return s.called("logs") > before })
	if most > 2000 || most < 1000 {
		t.Errorf("%d lines in memory", most)
	}
}

var lineNumber = regexp.MustCompile(`line (\d{6})\.`)

func (r *rig) numbers() (ns []int) {
	for _, m := range lineNumber.FindAllStringSubmatch(r.text(), -1) {
		n, _ := strconv.Atoi(m[1])
		ns = append(ns, n)
	}
	return ns
}

// From the end to the first line and back, every line is seen, in order.
func TestConsoleScrollsThroughEverything(t *testing.T) {
	t.Parallel()
	const total = 7000
	s := newService()
	s.say(numbered(0, total)...)
	r := newRig(t, s, "en", 80, 24)
	r.keys("2")
	r.shows("line 006999.")
	// A busy machine takes long for all the lines, but it goes on.
	seen, moved := 0, time.Now()
	check := func(ns []int) {
		t.Helper()
		if ns[0] != seen {
			seen, moved = ns[0], time.Now()
		} else if time.Since(moved) > patience {
			t.Fatalf("stuck at %v", ns)
		}
		for i := 1; i < len(ns); i++ {
			if ns[i] != ns[i-1]+1 {
				t.Fatalf("out of order: %v", ns)
			}
		}
		if n := len(r.m.console.log.lines); n > 2000 {
			t.Fatalf("%d lines in memory", n)
		}
	}
	for low := total; low > 0; {
		ns := r.numbers()
		check(ns)
		if ns[len(ns)-1] < low-1 {
			t.Fatalf("it jumps from %d to %v", low, ns)
		}
		low = min(low, ns[0])
		r.keys("pgup")
		r.step() // fast on purpose: check holds whatever has come
	}
	for high := 0; high < total-1; {
		ns := r.numbers()
		check(ns)
		if ns[0] > high+1 {
			t.Fatalf("it jumps from %d to %v", high, ns)
		}
		high = max(high, ns[len(ns)-1])
		r.keys("pgdown")
		r.step() // the same
	}
	r.shows("Console · live")
	s.say(info("one more"))
	r.shows("one more")
}

func TestConsoleKeepsPosition(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(numbered(0, 300)...)
	r := newRig(t, s, "es", 80, 24)
	r.keys("2")
	r.shows("line 000299.")
	r.keys("pgup")
	before := r.numbers()
	if slices.Contains(before, 299) {
		t.Fatalf("it does not go up: %v", before)
	}
	s.say(numbered(300, 310)...)
	r.shows("líneas más abajo", "historial")
	r.until("arrive", func() bool { return len(r.m.console.log.lines) == 310 })
	if after := r.numbers(); !slices.Equal(before, after) {
		t.Errorf("it moved from %v to %v", before, after)
	}
	s.say(numbered(310, 9000)...)
	r.until("they arrive", func() bool { l := &r.m.console.log; return l.cut || len(l.lines) >= 9000 })
	if after := r.numbers(); !slices.Equal(before, after) {
		t.Errorf("it moved from %v to %v", before, after)
	}
	r.keys("ctrl+end")
	r.shows("line 008999.", "en vivo")
	r.hides("más abajo")
	r.send(tea.MouseWheelMsg{X: 5, Y: 5, Button: tea.MouseWheelUp})
	r.shows("más abajo")
	r.send(tea.MouseWheelMsg{X: 5, Y: 5, Button: tea.MouseWheelDown})
	r.shows("en vivo")
}

func TestHostileChat(t *testing.T) {
	t.Parallel()
	const bad = "\x1b[2J\x1b]0;x\x07\u202e\r\n\u009b31m"
	s := newService()
	s.st.GameVersion += bad
	s.st.Reason, s.st.Warnings = msg("error.other", "reason"+bad), []i18n.Message{msg("error.other", "warning"+bad)}
	s.st.History = []state.Event{event(0, "pepe"+bad, "command", "say"+bad), event(0, "x"+bad, "new"+bad, bad)}
	s.players.Names = []string{"Ana" + bad}
	s.say(info("<Ana> hola%s fin", bad), "\tat x"+bad)
	s.fails["command x"] = &api.Error{Msgs: []i18n.Message{msg("error.other", "failed"+bad)}}
	r := newRig(t, s, "en", 80, 24)
	check := func() {
		t.Helper()
		view := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(r.raw(), "")
		if strings.ContainsAny(view, "\x1b\x07\r\u202e\u009b") || strings.Contains(view, "2J") {
			t.Errorf("%q", view)
		}
		r.fits(80, 24)
	}
	r.shows("reason", "warning", "Ana", "pepe")
	check()
	r.keys("2")
	r.shows("<Ana> hola")
	s.change(func() {
		s.log = append(s.log, logs.Line{Text: "say" + bad, By: "luis" + bad, At: logs.Cursor{File: s.epoch, Offset: int64(len(s.log))}})
	})
	r.shows("sent by luis")
	r.send(tea.PasteMsg{Content: "pasted" + bad})
	r.shows("› pasted")
	check()
	r.keys("ctrl+u", "x", "enter")
	r.shows("failed")
	check()
}

func TestWideText(t *testing.T) {
	t.Parallel()
	s := newService()
	text := "<Ana> 家族 👨‍👩‍👧‍👦 👍🏽 ❤️ 🇪🇸 e\u0301n\u0303 ก็ 한국어 "
	s.say(info("%s", strings.Repeat(text, 10)))
	s.players.Names = []string{"👨‍👩‍👧‍👦👍🏽❤️", "家"}
	r := newRig(t, s, "es", 80, 24)
	r.shows("家")
	border := func() {
		t.Helper()
		r.fits(80, 24)
		lines := strings.Split(r.text(), "\n")
		for _, l := range lines {
			if strings.Contains(l, "│") && (ansi.StringWidth(l) != 79 || ansi.StringWidthWc(l) != 79) {
				t.Errorf("%d and %d cells in %q", ansi.StringWidth(l), ansi.StringWidthWc(l), l)
			}
		}
	}
	border()
	r.keys("2")
	r.shows("家族")
	border()
}

func TestReconnect(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(numbered(0, 5)...)
	r := newRig(t, s, "es", 80, 24)
	r.keys("2")
	r.shows("line 000004.")
	r.types("say hol")
	s.change(func() { s.err = api.ErrNoDaemon })
	r.shows("sudo systemctl start mcsctl", "› say hol", "sin conexión")
	r.types("a")
	s.say(numbered(5, 10)...)
	s.change(func() { s.err = nil })
	r.shows("line 000009.", "› say hola", "en vivo")
	r.hides("systemctl")
	if got := r.numbers(); !slices.Equal(got, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}) {
		t.Errorf("got %v", got)
	}
	r.keys("enter")
	r.until("sends it", func() bool { return s.called("command say hola") == 1 })
}

// A live update cuts everything for less than a second.
func TestShortInterruption(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.shows("Ana")
	r.m.t.retry = time.Hour
	s.change(func() { s.err = api.ErrInterrupted })
	r.until("fails", func() bool { return r.m.failures == 1 })
	if !strings.Contains(r.text(), "● Running") || strings.Contains(r.text(), "journalctl") {
		t.Errorf("it shows it at once\n%s", r.text())
	}
}

func TestStaleLog(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(numbered(0, 3000)...)
	r := newRig(t, s, "en", 80, 24)
	r.keys("2")
	r.shows("line 002999.")
	again := func(epoch string) {
		s.change(func() { s.epoch, s.log = epoch, nil })
		s.say(info("from %s", epoch))
	}
	again("a")
	r.shows("from a", "some lines may be missing")
	if strings.Contains(r.text(), "line 002999.") {
		t.Errorf("what is gone stays\n%s", r.text())
	}
	again("b")
	r.shows("from b")

	// An older page is what is not there.
	s.change(func() { s.epoch, s.log = "c", nil })
	s.say(numbered(0, 3000)...)
	r.shows("line 002999.")
	r.m.console.log.top = &logs.Cursor{File: "gone", Offset: 5}
	before := s.called("logs")
	for range 30 {
		r.keys("pgup")
	}
	r.shows("line 002999.")
	for range 3 { // that it does not go on asking: polls that come after (a followed log never ends)
		r.polled()
	}
	if n := s.called("logs") - before; n > 3 {
		t.Errorf("it asked %d times more", n)
	}
}

// If the older lines are never there, it does not start again without rest.
// In series, before the others: it counts what happens in 300 ms.
func TestStaleAgainAndAgain(t *testing.T) {
	s := newService()
	s.say(numbered(0, 3000)...)
	s.fails["older"] = logs.ErrStale
	r := newRig(t, s, "en", 80, 24)
	r.keys("2")
	r.shows("line 002999.")
	// The first time it starts again at once, however long that takes here.
	r.until("it asks again", func() bool {
		r.keys("pgup")
		return s.called("older") >= 2
	})
	// For a while, that it does not go on asking: nothing would say so.
	for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); r.step() {
		r.keys("pgup")
	}
	if n := s.called("older"); n > 3 {
		t.Errorf("it asked %d times", n)
	}
}

func TestCommands(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(info("hello there"))
	s.fails["command bad"] = &api.Error{Code: 409, Msgs: []i18n.Message{msg("supervisor.not_running")}}
	r := newRig(t, s, "en", 80, 24)
	r.keys("2", "enter", " ", "enter", "ctrl+u")
	for _, c := range []string{"one", "two", "bad"} {
		r.types(c)
		r.keys("enter")
	}
	r.shows("the server is not running", "› bad")
	var sent []string
	for _, c := range s.all() {
		if c, ok := strings.CutPrefix(c, "command "); ok {
			sent = append(sent, c)
		}
	}
	if !slices.Equal(sent, []string{"one", "two", "bad"}) {
		t.Errorf("sent %q", sent)
	}
	r.keys("ctrl+u")
	r.types("draft")
	for _, want := range []string{"bad", "two", "one", "one"} {
		r.keys("up")
		r.shows("› " + want)
	}
	for _, want := range []string{"two", "bad", "draft", "draft"} {
		r.keys("down")
		r.shows("› " + want)
	}

	// What is being typed is worth more than what failed.
	s.change(func() { s.waits["command bad"] = make(chan struct{}) })
	r.keys("ctrl+u")
	r.types("bad")
	r.keys("enter")
	r.types("new")
	s.change(func() { close(s.waits["command bad"]) })
	r.until("the answer", func() bool { return !r.m.console.sending() })
	r.shows("› new", "not running")
	r.keys("ctrl+u")
	r.send(tea.PasteMsg{Content: strings.Repeat("x", 100<<10)})
	r.shows("too big")
}

func TestFilter(t *testing.T) {
	t.Parallel()
	s := newService()
	for i := range 500 {
		s.say(info("<Ana> number %d", i), strings.Replace(info("careful %d", i), "INFO", "WARN", 1))
	}
	r := newRig(t, s, "en", 80, 24)
	r.keys("2")
	r.shows("<Ana> number 499")
	r.types("keep")
	r.keys("ctrl+f")
	r.types("ANA")
	r.keys("enter")
	r.hides("careful")
	r.shows("<Ana> number 499", "<Ana> number 490", "› keep", "ANA")
	s.say(info("<Luis> no"), info("<Ana> yes"))
	r.shows("<Ana> yes")
	r.hides("Luis")
	r.keys("ctrl+l")
	r.shows("No line matches")
	r.keys("ctrl+f", "ctrl+u", "enter")
	r.shows("careful 499", "WARN")
	r.hides("Ana")
	r.keys("ctrl+l", "ctrl+l")
	r.shows("<Ana> yes", "<Luis> no", "careful 499")
}

// In series, before the others: it measures how fast the pages are.
func TestHugeLines(t *testing.T) {
	s := newService()
	for range 30 {
		s.say(info("%s", strings.Repeat("x", 900<<10)))
	}
	s.say(info("the last"))
	r := newRig(t, s, "en", 80, 24)
	r.keys("2")
	r.shows("the last")
	total := 0
	for _, l := range r.m.console.log.lines {
		total += len(l.text)
	}
	if total > 1<<20 {
		t.Errorf("%d bytes in memory", total)
	}
	start := time.Now()
	for range 50 {
		r.keys("pgup")
		r.raw()
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("50 pages take %v", took)
	}
}

func TestNoColor(t *testing.T) {
	t.Parallel()
	s := newService()
	s.st.Warnings = []i18n.Message{msg("error.other", "careful")}
	s.say(info("Ana joined the game"), strings.Replace(info("slow"), "INFO", "WARN", 1))
	r := newRig(t, s, "en", 80, 24)
	colour := regexp.MustCompile(`\x1b\[[0-9;]*(3[0-8]|4[0-8]|9[0-7]|10[0-7])[;m]`)
	r.shows("● Running", "! careful")
	if !colour.MatchString(r.raw()) {
		t.Fatal("there are no colours to take away")
	}
	for _, profile := range []colorprofile.Profile{colorprofile.ASCII, colorprofile.NoTTY} {
		r.send(tea.ColorProfileMsg{Profile: profile})
		for _, tt := range []struct{ key, text string }{{"1", "● Running"}, {"2", "WARN"}, {"shift+tab", "[2 Console]"}, {"ctrl+s", "Restart"}, {"esc", "[2 Console]"}, {"1", "2 Console"}} {
			r.keys(tt.key)
			r.shows(tt.text)
			if c := colour.FindString(r.raw()); c != "" {
				t.Errorf("%q in %q", c, r.raw())
			}
		}
	}
	s.change(func() { s.st.Phase, s.st.Reason = "failed", msg("supervisor.port_in_use", "25565") })
	r.shows("✗ Failed", "port 25565")
}

// Every phase can be told from the others, with what the menu of the server offers.
func TestPhases(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	for phase, tt := range map[string]struct{ shows, offers, not string }{
		string(supervisor.Running):  {"● Running", "Stop", "Start"},
		string(supervisor.Starting): {"◐ Starting", "Stop", "Start"},
		string(supervisor.Stopping): {"◐ Stopping", "See how it goes", "Start"},
		string(supervisor.Stopped):  {"Stopped", "Start", "Stop"},
		string(supervisor.Failed):   {"Failed", "Start", "Stop"},
		"dreaming":                  {"◐ dreaming", "Close", "Start"},
	} {
		s.change(func() { s.st.Phase = phase })
		r.shows(tt.shows)
		r.keys("ctrl+s")
		r.until("the menu", func() bool { return r.m.popup != nil })
		var labels []string
		for _, b := range r.m.popup.dialog.sheet(r.m).buttons {
			labels = append(labels, b.label)
		}
		if !slices.Contains(labels, tt.offers) || slices.Contains(labels, tt.not) {
			t.Errorf("%s: %q", phase, labels)
		}
		if strings.Contains(r.text(), "tui.") || strings.Contains(r.text(), "cli.") {
			t.Errorf("%s:\n%s", phase, r.text())
		}
		r.keys("esc")
	}
}

func TestBackupsInTheHistory(t *testing.T) {
	t.Parallel()
	s := newService()
	s.st.History = []state.Event{
		event(0, "ana", "backup", "20261216-120000-ABCDE"), event(0, "luis", "backup_kept", "20261215-120000-ABCDE"),
		event(0, "eva", "backup_deleted", "20261214-120000-ABCDE"), event(0, "pepe", "cancel", "backup"),
	}
	r := newRig(t, s, "en", 80, 24)
	r.shows("ana made the backup 20261216-120000-ABCDE", "luis kept the backup 20261215-120000-ABCDE",
		"eva deleted the backup 20261214-120000-ABCDE", "pepe cancelled the backup")
}
