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
	s := newService()
	s.st.History = []state.Event{event(0, "pepe", "start", ""), event(48*time.Hour, "ana", "command", "say hola")}
	r := newRig(t, s, "es", 80, 24)
	r.shows("Fabric 26.3", "● En marcha   desde hace 3 d 4 h", "3 de 20    Ana, Luis, Pepe", "3,1 de 6 GB",
		"1 Resumen", "2 Consola", "Lo último", "pepe ha arrancado Minecraft", "ana ha escrito: say hola",
		"s parar", "r reiniciar", "q salir")
	r.fits(80, 24)
	if n := len(strings.Split(r.text(), "\n")); n != 24 {
		t.Errorf("%d lines", n)
	}
	for _, not := range []string{"Pendiente", "Mods", "Backup", "Updates", "Ajustes", "tui.", "%!"} {
		if strings.Contains(r.text(), not) {
			t.Errorf("it shows %q\n%s", not, r.text())
		}
	}
	s.change(func() { s.st.Warnings = []i18n.Message{msg("daemon.fix_config", "/etc/mcsctl/config.toml")} })
	r.shows("Pendiente", "! arregla los ajustes con: sudoedit /etc/mcsctl/config.toml")
	r.fits(80, 24)
}

func TestSmallTerminal(t *testing.T) {
	s := newService()
	s.st.Warnings = []i18n.Message{msg("daemon.foreign_files", "3", "minecraft", "minecraft:", "/opt/minecraft")}
	s.st.Reason = msg("supervisor.mods", "abc")
	s.say(numbered(0, 50)...)
	s.say(info("%s", strings.Repeat("long ", 100)), info("%s", strings.Repeat("家", 200)))
	for _, size := range [][2]int{{40, 10}, {1, 1}, {0, 0}, {80, 1}, {1, 24}, {20, 8}, {21, 9}, {30, 5}, {59, 16}, {300, 100}} {
		for _, lang := range []string{"en", "es"} {
			r := newRig(t, s, lang, 80, 24)
			r.shows("26.3")
			for _, keys := range [][]string{nil, {"s"}, {"esc", "2"}, {"pgup"}} {
				r.keys(keys...)
				r.idle(5 * time.Millisecond)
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
	s := newService()
	s.say(info("hello there"))
	r := newRig(t, s, "en", 80, 24)
	r.shows("Running")
	r.keys("2")
	r.shows("Console · live", "hello there")
	r.keys("1", "q", "s", "m")
	r.shows("› 1qsm")
	r.keys("esc")
	r.shows("● Running")
	r.keys("1", "2")
	r.shows("› 1qsm")
	r.keys("esc", "q")
	r.until("quits", func() bool { return r.quit })
	r.quit = false
	r.keys("2", "ctrl+c")
	r.until("quits from the console", func() bool { return r.quit })
	if s.called("stop")+s.called("restart") != 0 {
		t.Errorf("%v", s.all())
	}
}

func TestMouseTabs(t *testing.T) {
	s := newService()
	s.say(info("hello there"))
	r := newRig(t, s, "es", 80, 24)
	r.shows("En marcha")
	r.click("2 Consola")
	r.shows("hello there")
	r.click("Resumen")
	r.shows("En marcha")
	r.click("pestañas")
	r.shows("hello there")
	r.keys("esc")
	r.click("parar")
	r.shows("¿Parar Minecraft?")
	// Twice in the same place, whatever is there now.
	r.click("Sí, parar")
	r.idle(20 * time.Millisecond)
	if n := s.called("stop"); n != 0 {
		t.Fatal("a double click stopped the server")
	}
	r.pass(time.Minute)
	r.click("Cancelar")
	r.hides("¿Parar")
	r.click("parar")
	r.pass(time.Minute)
	r.click("Sí, parar")
	r.until("stops", func() bool { return s.called("stop") == 1 })
}

func TestMouseSetting(t *testing.T) {
	r := newRig(t, newService(), "en", 80, 24)
	r.shows("Running")
	if r.m.View().MouseMode != tea.MouseModeCellMotion || !r.m.View().AltScreen {
		t.Error("no mouse, or not in its own screen")
	}
	r.keys("m")
	if r.m.View().MouseMode != tea.MouseModeNone {
		t.Error("m does not free the mouse")
	}
	r.keys("m", "2", "m")
	if r.m.View().MouseMode == tea.MouseModeNone {
		t.Error("m is text in the console")
	}
	if off := newModel(t.Context(), newService(), i18n.New("en"), false); off.View().MouseMode != tea.MouseModeNone {
		t.Error("the setting is ignored")
	}
}

func TestStopConfirm(t *testing.T) {
	for lang, tt := range map[string]struct{ title, yes, restart, no string }{
		"en": {"Stop Minecraft?", "y Yes, stop", "y Yes, restart", "n Cancel"},
		"es": {"¿Parar Minecraft?", "y Sí, parar", "y Sí, reiniciar", "n Cancelar"},
	} {
		s := newService()
		r := newRig(t, s, lang, 80, 24)
		r.shows("Ana, Luis, Pepe")
		r.keys("y") // nothing has been asked
		// Pressed twice, or held down.
		for range 100 {
			r.keys("s")
			r.pass(30 * time.Millisecond)
		}
		r.keys("y") // too soon after the other key: it can be a word
		r.idle(10 * time.Millisecond)
		if s.called("stop")+s.called("restart") != 0 || r.quit {
			t.Fatalf("%s: confirmed without wanting to: %v", lang, s.all())
		}
		r.shows(tt.title, "3", tt.yes, tt.no)
		if n := strings.Count(r.text(), tt.yes); n != 2 {
			t.Errorf("%s: the key is %d times, not in the question and in the bar\n%s", lang, n, r.text())
		}
		for _, no := range []string{"esc", "n"} {
			r.keys(no)
			r.hides(tt.title)
			r.keys("s")
			r.shows(tt.title)
		}
		r.pass(time.Second)
		r.keys("y", "y")
		r.until("stops", func() bool { return s.called("stop") == 1 })
		r.hides(tt.title)

		r.keys("r", "r")
		r.shows(tt.restart)
		r.pass(time.Second)
		r.keys("y")
		r.until("restarts", func() bool { return s.called("restart") == 1 })
		if n := s.called("stop"); n != 1 {
			t.Errorf("%s: stopped %d times", lang, n)
		}
	}
}

// Only the words are translated.
func TestSameKeysInEveryLanguage(t *testing.T) {
	keys := func(lang string) (all []string) {
		s := newService()
		s.say(numbered(0, 100)...)
		r := newRig(t, s, lang, 80, 24)
		r.until("is running", func() bool { return r.m.phase() == "running" })
		look := func() {
			for _, h := range r.m.hints() {
				all = append(all, h.key)
			}
		}
		look()
		r.keys("s")
		look()
		r.keys("esc", "2")
		look()
		r.until("reads the log", func() bool { return len(r.m.console.log.lines) == 100 })
		r.keys("pgup")
		r.shows("End ")
		r.keys("ctrl+f")
		look()
		return all
	}
	if en, es := keys("en"), keys("es"); len(en) < 15 || !slices.Equal(en, es) {
		t.Errorf("%q\n%q", en, es)
	}
}

func TestConfirmSaysWhoIsConnected(t *testing.T) {
	for _, tt := range []struct {
		players *api.Players
		want    string
	}{
		{&api.Players{Online: 3, Max: 20}, "3 players are connected"},
		{&api.Players{Online: 1, Max: 20, Names: []string{"Ana"}}, "1 player is connected"},
		{&api.Players{Max: 20, Names: []string{}}, "Nobody is connected"},
		{nil, "It is not known whether anybody is connected"},
	} {
		s := newService()
		s.players = tt.players
		r := newRig(t, s, "en", 80, 24)
		r.until("asks for the players", func() bool { return s.called("players") == 1 })
		r.idle(10 * time.Millisecond)
		for _, key := range []string{"s", "r"} {
			r.keys(key)
			r.shows(tt.want)
			r.keys("esc")
		}
	}
}

func TestWarningIsShown(t *testing.T) {
	warn := func(s *service, name string, left time.Duration) {
		s.change(func() {
			s.st.Operation = &api.Operation{ID: "x", Name: name, User: "luis", Step: api.StepWarning, Until: time.Now().Add(left), Cancellable: true}
		})
	}
	s := newService()
	s.waits["stop"] = make(chan struct{})
	r := newRig(t, s, "es", 80, 24)
	r.shows("Ana")
	r.keys("s")
	r.pass(time.Second)
	r.keys("y")
	r.until("stops", func() bool { return s.called("stop") == 1 })
	warn(s, "stop", 10500*time.Millisecond) // the clock of the interface is one second ahead
	r.shows("Avisando a los jugadores: 10 s")
	if r.says("Parando Minecraft") {
		t.Errorf("it is not stopping yet\n%s", r.text())
	}
	r.pass(3 * time.Second)
	r.shows("Avisando a los jugadores: 7 s")
	s.change(func() {
		s.st.Phase, s.st.Operation = "stopping", &api.Operation{ID: "x", Name: "stop", Step: api.StepStopping}
	})
	r.shows("Parando Minecraft; antes guarda el mundo")
	if r.says("Avisando") {
		t.Errorf("it goes on warning\n%s", r.text())
	}

	// Somebody else asked for this one.
	s = newService()
	warn(s, "restart", 4500*time.Millisecond)
	r = newRig(t, s, "en", 80, 24)
	r.shows("Warning the players: 5 s")
	r.keys("2")
	r.shows("Console", "Warning the players: 5 s")
	s.change(func() { s.st.Operation = nil })
	r.until("it goes away", func() bool { return !r.says("Warning") })
}

func TestCancelInTheHistory(t *testing.T) {
	s := newService()
	s.st.History = []state.Event{event(0, "ana", "cancel", "stop"), event(0, "luis", "cancel", "restart"), event(0, "eva", "cancel", "other")}
	r := newRig(t, s, "en", 80, 24)
	r.shows("ana cancelled the stop", "luis cancelled the restart", "eva: cancel other")
}

func TestLateRestart(t *testing.T) {
	s := newService()
	s.fails["restart"] = &api.Error{Code: 409, Msgs: []i18n.Message{msg("daemon.restart_late")}}
	r := newRig(t, s, "es", 80, 24)
	r.shows("Ana")
	r.keys("r")
	r.pass(time.Second)
	r.keys("y")
	r.shows("volverá a arrancar cuando termine")
	if strings.Contains(r.text(), "mcsctl stop") {
		t.Errorf("it names a command, and there is a key\n%s", r.text())
	}
}

func TestForceStop(t *testing.T) {
	s := newService()
	s.fails["stop"] = &api.Error{Code: 500, Msgs: []i18n.Message{msg("supervisor.stop_timeout")}}
	r := newRig(t, s, "es", 80, 24)
	r.shows("Ana")
	if strings.Contains(r.text(), "forzar") {
		t.Errorf("it offers to force before\n%s", r.text())
	}
	r.keys("f") // nothing to force
	r.keys("s")
	r.pass(time.Second)
	r.keys("y")
	s.change(func() { s.st.Phase, s.st.Since = "stopping", time.Now() })
	r.shows("Parándose", "no ha parado a tiempo")
	if strings.Contains(r.text(), "f forzar") {
		t.Errorf("the service does not say that it is late\n%s", r.text())
	}
	s.change(func() { s.st.StopOverdue = true })
	r.shows("f forzar")
	r.pass(time.Hour)
	r.idle(20 * time.Millisecond)
	if s.called("kill") != 0 {
		t.Fatal("it forces by itself")
	}
	r.keys("f")
	r.shows("sin guardar", "Se pierde")
	r.keys("s", "enter", "f")
	r.idle(10 * time.Millisecond)
	if s.called("kill") != 0 {
		t.Fatal("without a real confirmation")
	}
	r.pass(time.Second)
	r.shows("y Sí, forzar")
	r.keys("y")
	started := r.m.st.Started
	r.until("kills", func() bool { return s.called("kill") == 1 })
	s.change(func() {
		if !s.killed.Started.Equal(started) || s.killed.Restart != "" || started.IsZero() {
			t.Errorf("it is about %v, not %v", s.killed, started)
		}
	})
	s.change(func() { s.st.Phase, s.st.StopOverdue = "stopped", false })
	r.shows("○ Parado", "a arrancar")
	r.hides("f forzar")
}

// Forcing an overdue restart is how it gets done, and not a stop.
func TestForceARestart(t *testing.T) {
	s := newService()
	s.st.Phase, s.st.StopOverdue = "stopping", true
	restart := &api.Operation{ID: "r-1", Name: "restart", User: "luis", Step: api.StepStopping}
	s.st.Operation = restart
	r := newRig(t, s, "en", 80, 24)
	r.shows("f force the stop")
	r.keys("f")
	r.shows("without saving?", "Then it starts again")

	// Somebody has stopped it meanwhile: the question was another one.
	s.change(func() { s.st.Operation = &api.Operation{ID: "s-1", Name: "stop", User: "eva", Step: api.StepStopping} })
	r.until("the question goes away", func() bool { return r.m.ask == nil })
	r.keys("f")
	r.shows("without saving?")
	if r.says("starts again") {
		t.Errorf("a stop does not start it\n%s", r.text())
	}
	r.keys("n")

	s.change(func() { s.st.Operation = restart })
	r.until("the restart", func() bool { return r.m.st.Operation.ID == "r-1" })
	r.keys("f")
	r.pass(time.Second)
	r.keys("y")
	r.until("kills", func() bool { return s.called("kill") == 1 })
	s.change(func() {
		if s.killed.Restart != "r-1" || !s.killed.Started.Equal(s.st.Started) {
			t.Errorf("%+v", s.killed)
		}
	})
}

func TestLongOperations(t *testing.T) {
	s := newService()
	s.waits["restart"] = make(chan struct{})
	s.fails["start"] = &api.Error{Code: 409, Msgs: []i18n.Message{msg("daemon.busy_restart")}}
	r := newRig(t, s, "en", 80, 24)
	r.shows("Running")
	r.keys("r")
	r.pass(time.Minute)
	r.keys("y")
	r.shows("Restarting Minecraft")
	s.change(func() { s.st.Phase = "stopped" }) // between both halves
	r.shows("Stopped")
	r.keys("2", "x")
	r.shows("› x") // it does not wait
	r.keys("esc", "a")
	r.shows("the server is being restarted; try again when that ends", "Restarting Minecraft")
	s.change(func() { s.st.Phase = "running" })
	close(s.waits["restart"])
	r.shows("Minecraft is running")
	r.hides("Restarting Minecraft")
	r.hides("try again")
}

func TestPlayersAreAskedSlowly(t *testing.T) {
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	want := func(n int, when string) {
		t.Helper()
		r.until(fmt.Sprintf("asks %d times %s", n, when), func() bool { return s.called("players") >= n })
		r.idle(40 * time.Millisecond) // many polls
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
	r.keys("esc")
	want(3, "on returning")
	for range 10 {
		r.keys("2", "esc")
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
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.shows("Ana, Luis, Pepe")
	r.idle(40 * time.Millisecond)
	if n := s.called("status"); n < 2 {
		t.Fatalf("asked %d times", n)
	}
	answer := make(chan struct{})
	s.change(func() { s.waits["status"], s.waits["restart"] = answer, answer })
	r.idle(20 * time.Millisecond) // the one that was on its way, and the one that waits
	before := s.called("status")
	for range 5 { // each one asks for the status, too
		r.keys("r")
		r.pass(time.Minute)
		r.keys("y")
		r.send(tea.ResumeMsg{})
	}
	r.idle(40 * time.Millisecond)
	if n := s.called("status") - before; n != 0 {
		t.Errorf("%d more requests while one waits", n)
	}
	s.change(func() { delete(s.waits, "status") })
	close(answer)
	r.until("goes on", func() bool { return s.called("status") > before+3 })
}

func TestUnknownNumbers(t *testing.T) {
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
		r.keys("s", "r", "a")
		r.idle(10 * time.Millisecond)
		if n := s.called("stop") + s.called("restart") + s.called("start"); n != 0 {
			t.Errorf("%v: %v", tt.err, s.all())
		}
		r.keys("2")
		r.shows(tt.want)
		r.fits(80, 24)
		r.keys("esc")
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
	s.change(func() { s.st.Reason = msg("instance.bad_manifest", "/opt/minecraft/mcsctl.json", "loader") })
	r.shows("✗ Con error", "Motivo", "/opt/minecraft/mcsctl.json")
	s.change(func() { s.st = newService().st })
	r.shows("● En marcha")
}

func TestConsoleMemory(t *testing.T) {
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
		r.idle(time.Millisecond)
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
	const total = 7000
	s := newService()
	s.say(numbered(0, total)...)
	r := newRig(t, s, "en", 80, 24)
	r.keys("2")
	r.shows("line 006999.")
	end := time.Now().Add(2 * patience)
	check := func(ns []int) {
		t.Helper()
		if time.Now().After(end) {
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
		r.idle(200 * time.Microsecond)
	}
	for high := 0; high < total-1; {
		ns := r.numbers()
		check(ns)
		if ns[0] > high+1 {
			t.Fatalf("it jumps from %d to %v", high, ns)
		}
		high = max(high, ns[len(ns)-1])
		r.keys("pgdown")
		r.idle(200 * time.Microsecond)
	}
	r.shows("Console · live")
	s.say(info("one more"))
	r.shows("one more")
}

func TestConsoleKeepsPosition(t *testing.T) {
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
	r.idle(200 * time.Millisecond)
	if after := r.numbers(); !slices.Equal(before, after) {
		t.Errorf("it moved from %v to %v", before, after)
	}
	r.keys("end")
	r.shows("line 008999.", "en vivo")
	r.hides("más abajo")
	r.send(tea.MouseWheelMsg{X: 5, Y: 5, Button: tea.MouseWheelUp})
	r.shows("más abajo")
	r.send(tea.MouseWheelMsg{X: 5, Y: 5, Button: tea.MouseWheelDown})
	r.shows("en vivo")
}

func TestHostileChat(t *testing.T) {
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
	for range 30 {
		r.keys("pgup")
	}
	r.shows("line 002999.")
	before := s.called("logs")
	r.idle(100 * time.Millisecond)
	if n := s.called("logs") - before; n > 3 {
		t.Errorf("it asked %d times more", n)
	}
}

// If the older lines are never there, it does not start again without rest.
func TestStaleAgainAndAgain(t *testing.T) {
	s := newService()
	s.say(numbered(0, 3000)...)
	s.fails["older"] = logs.ErrStale
	r := newRig(t, s, "en", 80, 24)
	r.keys("2")
	r.shows("line 002999.")
	for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); r.idle(time.Millisecond) {
		r.keys("pgup")
	}
	if n := s.called("older"); n < 2 || n > 3 {
		t.Errorf("it asked %d times", n)
	}
}

func TestCommands(t *testing.T) {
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
	r.idle(20 * time.Millisecond)
	r.shows("› new", "not running")
	r.keys("ctrl+u")
	r.send(tea.PasteMsg{Content: strings.Repeat("x", 100<<10)})
	r.shows("too big")
}

func TestFilter(t *testing.T) {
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
		for _, tt := range []struct{ key, text string }{{"1", "● Running"}, {"2", "WARN"}, {"esc", "2 Console"}} {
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

// Every phase can be told from the others, with its own keys.
func TestPhases(t *testing.T) {
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	for phase, tt := range map[string]struct{ shows, hides string }{
		string(supervisor.Running):  {"s stop", "a start"},
		string(supervisor.Starting): {"s stop", "a start"},
		string(supervisor.Stopping): {"○ Stopping", "a start"},
		string(supervisor.Stopped):  {"a start", "s stop"},
		string(supervisor.Failed):   {"a start", "s stop"},
		"dreaming":                  {"○ dreaming", "a start"},
	} {
		s.change(func() { s.st.Phase = phase })
		_, words, _ := strings.Cut(tt.shows, "○ ")
		r.shows(tt.shows, words)
		r.hides(tt.hides)
		if strings.Contains(r.text(), "tui.") || strings.Contains(r.text(), "cli.") {
			t.Errorf("%s:\n%s", phase, r.text())
		}
	}
}
