// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

func dangerous(s *service) int { return s.called("stop") + s.called("restart") + s.called("kill") }

// does is an operation in progress, whoever asked for it.
func (s *service) does(id, name, user, step string) {
	s.change(func() {
		s.st.Operation = &api.Operation{ID: id, Name: name, User: user, Step: step, Cancellable: step == api.StepAsking || step == api.StepWarning}
		if step == api.StepStopping {
			s.st.Phase = "stopping"
		}
	})
}

// warns is the countdown, with some time left for the clock of the rig.
func (r *rig) warns(id, name, user string, left time.Duration) {
	until := r.m.now().Add(left)
	r.s.change(func() {
		r.s.st.Operation = &api.Operation{ID: id, Name: name, User: user, Since: time.Now(), Step: api.StepWarning, Until: until, Cancellable: true}
	})
}

// ends is when nothing is being done any more.
func (s *service) ends(phase string) {
	s.change(func() {
		s.st.Operation, s.st.Phase, s.st.StopStep, s.st.StopOverdue = nil, phase, "", false
	})
}

// requested opens the pop-up of name and accepts it. It returns the ID of what it asks.
func (r *rig) requested(name string) string {
	r.t.Helper()
	n := r.s.called(name)
	r.ask(name)
	r.accepts()
	r.until("asks to "+name, func() bool { return r.s.called(name) == n+1 })
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	return r.s.asked[len(r.s.asked)-1].ID
}

func (r *rig) closes() {
	r.t.Helper()
	r.until("the pop-up closes", func() bool { return r.m.popup == nil })
}

// Whoever writes or pastes, in any tab and over any pop-up, never stops anything.
func TestTypingNeverActs(t *testing.T) {
	t.Parallel()
	texts := []string{"stay\n", "sys\n\n", "restart everybody\n", "sorry\n", "yes\n", "ssy", "r\ts\ty\n", "\t\n", "s\n\n\n", "say s\nr\ny\n"}
	paces := []time.Duration{0, 30 * time.Millisecond, 80 * time.Millisecond, 300 * time.Millisecond, time.Second}
	places := map[string][]string{
		"summary": nil, "console": {"2"}, "filter": {"2", "ctrl+f"}, "tabs": {"shift+tab"}, "tabs of the console": {"2", "shift+tab"},
		"menu": {"2", "ctrl+s"}, "stop": {"s"}, "restart": {"r"}, "overdue": {"ctrl+s", "down", "enter"}, "followed": {"s"},
	}
	for place, keys := range places {
		for _, pace := range paces {
			for _, text := range texts {
				if pace == time.Second && strings.Contains(text, "\t") {
					continue // Tab and a second later Enter: that is choosing
				}
				s := newService()
				switch place {
				case "overdue":
					s.st.Phase, s.st.StopOverdue = "stopping", true
				case "followed":
					s.st.Operation = &api.Operation{ID: "x", Name: "stop", User: "eva", Step: api.StepAsking, Cancellable: true}
				}
				r := newRig(t, s, "en", 80, 24)
				r.until("there is a status", func() bool { return r.m.online() })
				for _, k := range keys {
					r.pass(time.Minute)
					r.keys(k)
				}
				if s.called("cancel") != 0 {
					t.Fatalf("%s: it cancels", place)
				}
				for _, c := range text {
					switch c {
					case '\n':
						r.keys("enter")
					case '\t':
						r.keys("tab")
					default:
						r.keys(string(c))
					}
					r.pass(pace)
				}
				r.send(tea.PasteMsg{Content: text})
				r.keys("enter", "enter")
				r.polled() // that nothing dangerous is asked: a poll that comes after (a followed log never ends)
				if dangerous(s) != 0 {
					t.Fatalf("%s: %q each %v: %v", place, text, pace, s.all())
				}
			}
		}
	}
}

func TestMenu(t *testing.T) {
	t.Parallel()
	for lang, tt := range map[string]struct{ state, menu, players, start, restart, stop, follow, close, maintenance, remove string }{
		"en": {"● Running ▾", "─ Server ─", "3 players", "Start", "Restart", "Stop", "See how it goes", "Close", "Maintenance…", "Delete server…"},
		"es": {"● En marcha ▾", "─ Servidor ─", "3 jugadores", "Arrancar", "Reiniciar", "Parar", "Ver cómo va", "Cerrar", "Mantenimiento…", "Borrar servidor…"},
	} {
		for _, place := range [][]string{nil, {"2"}, {"2", "ctrl+f"}, {"shift+tab"}} {
			for _, click := range []bool{false, true} {
				s := newService()
				r := newRig(t, s, lang, 80, 24)
				r.shows(tt.state)
				r.keys(place...)
				if click {
					r.click(tt.state)
				} else {
					r.keys("ctrl+s")
				}
				r.shows(tt.menu, tt.players)
				if got := r.buttons(); !slices.Equal(got, []string{tt.close, tt.restart, tt.stop, tt.maintenance, tt.remove}) {
					t.Fatalf("%s: %q", lang, got)
				}
			}
		}
		s := newService()
		r := newRig(t, s, lang, 80, 24)
		r.shows(tt.state)
		r.keys("ctrl+s")
		for _, phase := range []struct {
			change func()
			want   []string
		}{
			{func() { s.st.Phase = "starting" }, []string{tt.close, tt.restart, tt.stop, tt.remove}},
			{func() { s.st.Operation = &api.Operation{ID: "a", Name: "start"} }, []string{tt.close, tt.stop}},
			{func() { s.st.Phase, s.st.Operation = "stopping", nil }, []string{tt.close, tt.follow}},
			{func() { s.st.Operation = &api.Operation{ID: "b", Name: "restart", Step: api.StepStopping} }, []string{tt.close, tt.follow, tt.stop}},
			{func() { s.st.Phase, s.st.Operation = "stopped", nil }, []string{tt.close, tt.start, tt.maintenance, tt.remove}},
			{func() { s.st.Phase = "failed" }, []string{tt.close, tt.start, tt.maintenance, tt.remove}},
		} {
			s.change(phase.change)
			r.until(fmt.Sprintf("%s: offers %q", lang, phase.want), func() bool { return slices.Equal(r.buttons(), phase.want) })
		}
		// The focus begins on Close. Start starts directly, after the pause of every button.
		if r.m.popup.focus != 0 {
			t.Errorf("%s: the focus begins on %d", lang, r.m.popup.focus)
		}
		r.done(func() { r.keys("down", "enter") }) // that it does not start before the pause
		if s.called("start") != 0 {
			t.Error("at once")
		}
		r.pass(time.Second)
		r.keys("enter")
		r.until("starts", func() bool { return s.called("start") == 1 })
		r.closes()
	}
}

// buttons are those of the pop-up, as they are seen.
func (r *rig) buttons() (all []string) {
	if r.m.popup == nil {
		return nil
	}
	for _, z := range r.m.page().zones {
		if z.do == pressButton {
			all = append(all, strings.Trim(z.text, " []"))
		}
	}
	return all
}

// If there is nothing to do, the menu says why.
func TestMenuWithNothing(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		change func(*service)
		want   string
	}{
		"no service": {func(s *service) { s.err = api.ErrNoDaemon }, "systemctl start mcsctl"},
		"reload":     {func(s *service) { s.st.Operation = &api.Operation{ID: "a", Name: "reload"} }, "mcsctl"},
	} {
		s := newService()
		tt.change(s)
		r := newRig(t, s, "en", 80, 24)
		r.until("there is an answer", func() bool { return r.m.known || r.m.err != nil && r.m.failures > 1 })
		r.keys("ctrl+s")
		r.shows(tt.want)
		if got := r.buttons(); !slices.Equal(got, []string{"Close"}) {
			t.Errorf("%s: %q\n%s", name, got, r.text())
		}
		r.pass(time.Second)
		r.keys("enter")
		r.closes()
		r.ask("stop")
		r.ask("restart")
		if r.m.popup != nil {
			t.Errorf("%s: it asks\n%s", name, r.text())
		}
	}
	// Without a server, or while it is being set up, the onboarding is shown, and it has
	// no menu.
	for name, change := range map[string]func(*service){
		"setup":        func(s *service) { s.st.Phase, s.st.Operation = "stopped", &api.Operation{ID: "a", Name: "setup"} },
		"unconfigured": func(s *service) { s.st = api.Status{Phase: "stopped", Setup: api.SetupNew} },
	} {
		s := newService()
		change(s)
		r := newRig(t, s, "en", 80, 24)
		r.shows("Let's set up your server")
		r.keys("ctrl+s") // a pop-up would open at once
		if r.m.popup != nil || r.says("Ctrl+S") {
			t.Errorf("%s: a menu\n%s", name, r.text())
		}
	}
}

func TestConfirmSaysWhoLeaves(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		players  *api.Players
		want, es string
	}{
		{&api.Players{Online: 3, Max: 20, Names: []string{"Ana", "Luis", "Pepe"}}, "3 players will be disconnected: Ana, Luis, Pepe", "Se desconectarán 3 jugadores: Ana, Luis, Pepe"},
		{&api.Players{Online: 3, Max: 20}, "3 players will be disconnected.", "Se desconectarán 3 jugadores."},
		{&api.Players{Online: 1, Max: 20, Names: []string{"Ana"}}, "1 player will be disconnected: Ana", "Se desconectará 1 jugador: Ana"},
		{&api.Players{Max: 20, Names: []string{}}, "Nobody is connected.", "No hay nadie conectado."},
		{nil, "It is not known whether anybody is connected.", "No se sabe si hay alguien conectado."},
	} {
		for lang, want := range map[string]string{"en": tt.want, "es": tt.es} {
			s := newService()
			s.players = tt.players
			r := newRigOn(t, s, lang, 80, 24, console) // where nobody had asked for them
			r.until("there is a status", func() bool { return r.m.online() })
			r.keys("ctrl+s", "down") // past Close
			r.pass(time.Second)
			r.keys("down")
			r.pass(time.Second)
			r.keys("enter")
			r.shows(want, map[string]string{"en": "The world is saved first.", "es": "Antes se guarda el mundo."}[lang])
			r.leavesConfirm()
			for _, name := range []string{"stop", "restart"} {
				r.ask(name)
				r.shows(want)
				r.keys("esc")
			}
		}
	}
}

func (r *rig) leavesConfirm() { r.keys("esc"); r.leaves() }

// The count of before is not the one of now.
func TestOldPlayersAreUnknown(t *testing.T) {
	t.Parallel()
	const unknown = "It is not known whether anybody is connected"
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.shows("Ana, Luis, Pepe")
	r.keys("2")
	r.pass(time.Hour)
	s.change(func() { s.fails["players"] = api.ErrInterrupted })
	r.leaves()
	r.ask("stop")
	if !r.says("Asking who is connected") && !r.says(unknown) {
		t.Errorf("on returning\n%s", r.text())
	}
	r.shows(unknown)
	r.keys("esc")
	r.shows("last seen: Ana")
	s.change(func() { delete(s.fails, "players") })
	r.pass(10 * time.Second)
	r.shows("3 of 20")
}

// All of it: the question, the countdown, the steps and the end.
func TestStopFromBeginningToEnd(t *testing.T) {
	t.Parallel()
	for lang, tt := range map[string][]string{
		"en": {"Stop Minecraft?", "Warning the players: 7 s", "Stopping in 7 s", "Cancel the stop", "Hide", "✓ Players warned", "◐ Disconnecting the players…", "○ Save the world", "✓ Players disconnected", "◐ Saving the world…", "12s so far", "Minecraft has stopped", "○ Stopped ▾"},
		"es": {"¿Parar Minecraft?", "Avisando a los jugadores: 7 s", "Se para en 7 s", "Cancelar la parada", "Ocultar", "✓ Jugadores avisados", "◐ Desconectando a los jugadores…", "○ Guardar el mundo", "✓ Jugadores desconectados", "◐ Guardando el mundo…", "Lleva 12s", "Minecraft se ha parado", "○ Parado ▾"},
	} {
		s := newService()
		s.waits["stop"] = make(chan struct{})
		r := newRig(t, s, lang, 80, 24)
		r.m.t.brief = 50 * time.Millisecond
		r.shows("Ana, Luis, Pepe")
		id := r.requested("stop")
		if o := s.asked[0]; id == "" || !o.Started.Equal(s.st.Started) || o.Now {
			t.Errorf("%+v", o)
		}
		r.warns(id, "stop", "repa", 6500*time.Millisecond)
		r.shows(tt[1], tt[2])
		if got := r.buttons(); !slices.Equal(got, []string{tt[4], tt[3]}) { // Hide first: it is harmless
			t.Errorf("%q", got)
		}
		s.does(id, "stop", "repa", api.StepStopping)
		s.change(func() { s.st.StopStep = "players" })
		r.shows(tt[5], tt[6], tt[7])
		if got := r.buttons(); !slices.Equal(got, tt[4:5]) {
			t.Errorf("%q", got)
		}
		at := r.m.now().Add(-12 * time.Second)
		s.change(func() { s.st.StopStep, s.st.Operation.Since = "world", at })
		r.shows(tt[8], tt[9], tt[10])
		s.ends("stopped")
		close(s.waits["stop"])
		r.shows(tt[11])
		r.closes()
		r.shows(tt[12])
		if dangerous(s) != 1 || s.called("cancel") != 0 {
			t.Errorf("%v", s.all())
		}
	}
}

func TestRestartFromBeginningToEnd(t *testing.T) {
	t.Parallel()
	s := newService()
	s.waits["restart"] = make(chan struct{})
	r := newRig(t, s, "es", 80, 24)
	r.m.t.brief = 50 * time.Millisecond
	r.shows("Ana, Luis, Pepe")
	id := r.requested("restart")
	r.warns(id, "restart", "repa", 6500*time.Millisecond)
	r.shows("Se reinicia en 7 s", "Avisando a los jugadores: 7 s", "Cancelar el reinicio", "○ Volver a arrancar")
	s.does(id, "restart", "repa", api.StepStopping)
	r.shows("◐ Reiniciando ▾", "○ Guardar el mundo", "○ Volver a arrancar")
	s.does(id, "restart", "repa", api.StepStarting)
	at := r.m.now().Add(-30 * time.Second)
	s.change(func() { s.st.Phase, s.st.Started, s.st.Operation.Since = "starting", at, at })
	r.shows("✓ Minecraft se ha parado", "◐ Arrancando otra vez…", "Lleva 30s")
	s.ends("running")
	r.shows("Arrancando otra vez") // the answer has not come
	close(s.waits["restart"])
	r.shows("Minecraft está en marcha")
	r.closes()
}

// In each second, with the keyboard or with the mouse, and once only.
func TestCancelTheCountdown(t *testing.T) {
	t.Parallel()
	for left := 10; left >= 1; left-- {
		for _, key := range []string{"s", "r"} {
			name := map[string]string{"s": "stop", "r": "restart"}[key]
			s := newService()
			answer := make(chan struct{})
			s.waits[name] = answer
			s.fails[name] = &api.Error{Code: 409, Msgs: []i18n.Message{msg("daemon.cancelled", "repa")}}
			r := newRig(t, s, "en", 80, 24)
			r.m.t.brief = 50 * time.Millisecond
			r.until("there is a status", func() bool { return r.m.online() })
			id := r.requested(name)
			r.warns(id, name, "repa", 10*time.Second)
			r.shows("Warning the players: 10 s")
			r.pass(time.Duration(10-left) * time.Second)
			r.shows(fmt.Sprintf("Warning the players: %d s", left))
			r.pass(time.Second / 2)
			if left%2 == 0 {
				r.pass(time.Second / 4)
				x, y := r.find("Cancel the " + name)
				for range 2 {
					r.down(x, y)
					r.up(x, y)
				}
			} else {
				r.pass(time.Second / 4)
				r.keys("down") // past Hide; a moment after it, Enter counts
				r.pass(time.Second / 8)
				r.keys("enter", "enter")
			}
			r.until("cancels", func() bool { return s.called("cancel") >= 1 })
			s.ends("running")
			close(answer)
			r.shows("Cancelled", "Minecraft is still running")
			r.closes()
			if !slices.Equal(s.cancels, []string{id}) || dangerous(s) != 1 {
				t.Errorf("%d s: %v, %v", left, s.cancels, s.all())
			}
		}
	}
}

func TestCancelTooLate(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		err  error
		want string
	}{{api.ErrTooLate, "Too late to cancel"}, {api.ErrNoDaemon, "It is not known whether it has been cancelled"}} {
		s := newService()
		s.waits["stop"] = make(chan struct{})
		s.fails["cancel"] = tt.err
		r := newRig(t, s, "en", 80, 24)
		r.until("there is a status", func() bool { return r.m.online() })
		id := r.requested("stop")
		r.warns(id, "stop", "repa", 9*time.Second)
		r.shows("Cancel the stop")
		r.pass(time.Second)
		r.keys("down")
		r.pass(time.Second)
		r.keys("enter")
		r.shows(tt.want)
		s.does(id, "stop", "repa", api.StepStopping)
		r.hides("Cancel the stop")
		r.shows("Hide")
	}
}

// Hidden, it goes on: the top says so, the menu brings it back, and the end is a note.
func TestHide(t *testing.T) {
	t.Parallel()
	s := newService()
	s.waits["stop"] = make(chan struct{})
	r := newRig(t, s, "en", 80, 24)
	r.until("there is a status", func() bool { return r.m.online() })
	id := r.requested("stop")
	r.warns(id, "stop", "repa", 9500*time.Millisecond)
	r.shows("Cancel the stop")
	r.pass(time.Second)
	r.click("  Hide  ")
	r.closes()
	r.shows("◐ Stopping in 9 s ▾")
	r.keys("2", "ctrl+s", "down") // past Close
	r.pass(time.Second)
	r.keys("enter")
	r.shows("Cancel the stop", "Warning the players: 8 s")
	r.keys("esc")
	s.ends("stopped")
	close(s.waits["stop"])
	r.shows("✓ Minecraft has stopped", "○ Stopped ▾")
	if r.m.popup != nil {
		t.Error("it opens by itself")
	}
}

// What was not expected stays until somebody closes it.
func TestErrorStays(t *testing.T) {
	t.Parallel()
	s := newService()
	s.fails["restart"] = &api.Error{Code: 500, Msgs: []i18n.Message{msg("supervisor.port_in_use", "25565")}}
	r := newRig(t, s, "en", 80, 24)
	r.m.t.brief = time.Millisecond
	r.until("there is a status", func() bool { return r.m.online() })
	r.requested("restart")
	r.shows("It could not be restarted", "Port 25565")
	r.polled() // that the error is not taken away: a poll that comes after
	r.shows("Port 25565")
	r.pass(time.Second)
	r.keys("enter")
	r.closes()
	if r.says("Port 25565") {
		t.Errorf("twice\n%s", r.text())
	}
	// If it was hidden, the note stays.
	answer := make(chan struct{})
	s.change(func() { s.waits["restart"] = answer })
	r.requested("restart")
	r.keys("esc")
	close(answer)
	r.shows("✗ It could not be restarted", "Esc dismiss")
	r.keys("esc")
	r.hides("Port 25565")
}

// Minecraft can end by itself during the countdown, whoever follows it.
func TestMinecraftEndsDuringTheCountdown(t *testing.T) {
	t.Parallel()
	for _, crash := range []bool{false, true} {
		s := newService()
		r := newRig(t, s, "en", 80, 24)
		r.until("there is a status", func() bool { return r.m.online() })
		r.warns("x", "stop", "luis", time.Hour)
		r.ask("stop")
		r.until("it is known", func() bool { return r.m.st.Operation != nil })
		r.keys("esc")
		r.ask("stop")
		r.shows("Stopping Minecraft", "Asked by luis")
		s.ends("stopped")
		if crash {
			s.change(func() { s.st.Phase, s.st.Reason = "failed", msg("supervisor.port_in_use", "25565") })
			r.shows("Port 25565")
			r.until("only Close", func() bool { return slices.Equal(r.buttons(), []string{"Close"}) })
			r.polled() // and it stays so
			if b := r.buttons(); !slices.Equal(b, []string{"Close"}) {
				t.Errorf("%q\n%s", b, r.text())
			}
		} else {
			r.shows("Minecraft has stopped")
		}
		if dangerous(s) != 0 {
			t.Errorf("%v", s.all())
		}
	}
}

// A question is about the Minecraft that there was and what was being done with it.
func TestQuestionChangesWithMinecraft(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"s", "r"} {
		for name, tt := range map[string]struct {
			change func(*service)
			want   []string
		}{
			"another run": {func(s *service) { s.st.Started = time.Now() }, []string{"Nothing has been done", "not as it was"}},
			"stopped":     {func(s *service) { s.st.Phase = "stopped" }, []string{"─ Minecraft has stopped ─", "It was not from here."}},
			"no service":  {func(s *service) { s.err = api.ErrNoDaemon }, []string{"Nothing has been done", "systemctl start"}},
			"a stop": {func(s *service) {
				s.st.Operation = &api.Operation{ID: "x", Name: "stop", User: "luis", Step: api.StepAsking}
			}, []string{"Stopping Minecraft", "Somebody else has been faster.", "Asked by luis."}},
			"a restart": {func(s *service) {
				s.st.Operation = &api.Operation{ID: "x", Name: "restart", User: "luis", Step: api.StepAsking}
			}, []string{"Restarting Minecraft", "Asked by luis."}},
			"stop, in game": {func(s *service) { s.st.Phase = "stopping" }, []string{"Stopping Minecraft", "Somebody else has been faster."}},
		} {
			s := newService()
			r := newRig(t, s, "en", 80, 24)
			r.shows("Ana, Luis, Pepe")
			r.ask(map[string]string{"s": "stop", "r": "restart"}[key])
			r.shows("Minecraft?")
			r.pass(time.Minute)
			r.keys("right")
			r.pass(time.Minute)
			s.change(func() { tt.change(s) })
			r.shows(tt.want...)
			r.done(func() { r.keys("enter") }) // it was for the question: that nothing dangerous is asked
			if dangerous(s) != 0 || r.m.popup == nil {
				t.Errorf("%s: %v\n%s", name, s.all(), r.text())
			}
		}
	}
}

// A restart can be turned into a stop in any of its steps, and the question goes on.
func TestStopDuringARestart(t *testing.T) {
	t.Parallel()
	s := newService()
	s.waits["stop"] = make(chan struct{})
	r := newRig(t, s, "en", 80, 24)
	r.until("there is a status", func() bool { return r.m.online() })
	s.does("r-1", "restart", "luis", api.StepAsking)
	r.shows("Restarting ▾")
	r.ask("stop")
	r.shows("Stop Minecraft?", "It stays stopped, although it was being restarted.")
	s.does("r-1", "restart", "luis", api.StepStopping)
	r.shows("already stopping")
	s.does("r-1", "restart", "luis", api.StepStarting)
	now := time.Now()
	s.change(func() { s.st.Phase, s.st.Started = "starting", now })
	r.until("it starts", func() bool { return r.m.phase() == "starting" })
	r.shows("Stop Minecraft?")
	r.accepts()
	r.until("stops", func() bool { return s.called("stop") == 1 })
	if !s.asked[0].Started.Equal(now) {
		t.Errorf("%+v, not %v", s.asked, now)
	}
}

// If somebody takes the place of what is followed, it says who and what.
func TestFollowedOperationIsReplaced(t *testing.T) {
	t.Parallel()
	s := newService()
	s.waits["restart"] = make(chan struct{})
	s.fails["restart"] = &api.Error{Code: 409, Msgs: []i18n.Message{msg("daemon.replaced", "luis")}}
	r := newRig(t, s, "en", 80, 24)
	r.until("there is a status", func() bool { return r.m.online() })
	id := r.requested("restart")
	r.warns(id, "restart", "repa", time.Hour)
	r.shows("Cancel the restart")
	s.does("s-1", "stop", "luis", api.StepStopping)
	r.shows("Stopping Minecraft", "luis has asked to stop Minecraft.")
	close(s.waits["restart"])
	r.until("the answer", func() bool { return len(r.m.ops) == 0 })
	r.shows("luis has asked to stop Minecraft.", "Disconnect the players")
	if r.says("Start again") {
		t.Errorf("it is not a restart any more\n%s", r.text())
	}
	s.ends("stopped")
	r.shows("Minecraft has stopped")

	// So fast that the other one is never seen.
	s = newService()
	s.fails["restart"] = &api.Error{Code: 409, Msgs: []i18n.Message{msg("daemon.replaced", "luis")}}
	s.waits["restart"] = make(chan struct{})
	r = newRig(t, s, "en", 80, 24)
	r.until("there is a status", func() bool { return r.m.online() })
	r.requested("restart")
	s.ends("stopped")
	close(s.waits["restart"])
	r.shows("Minecraft has not started again", "luis")
}

// overdue is a stop or a restart that does not end, seen from the summary.
func overdue(t *testing.T, lang, restart string) (*rig, *service) {
	s := newService()
	s.st.Phase, s.st.StopOverdue, s.st.Since = "stopping", true, time.Now().Add(-5*time.Minute)
	if restart != "" {
		s.st.Operation = &api.Operation{ID: restart, Name: "restart", User: "luis", Step: api.StepStopping}
	}
	r := newRig(t, s, lang, 80, 24)
	r.until("there is a status", func() bool { return r.m.online() })
	r.keys("ctrl+s", "down") // past Close
	r.pass(time.Second)
	r.keys("enter")
	return r, s
}

func TestForce(t *testing.T) {
	t.Parallel()
	for lang, tt := range map[string]struct{ late, title, lost, then, again, wait, force, forcing, forced, saved string }{
		"en": {"! Not closing ▾", "Minecraft is not closing", "Forcing closes it WITHOUT SAVING: whatever was played last is lost.", "Then it stays stopped.", "Then it starts again", "Wait", "Force", "Forcing the stop…", "ended without saving the world", "✓ Minecraft has stopped without being forced."},
		"es": {"! No se cierra ▾", "Minecraft no se cierra", "Forzar lo cierra SIN GUARDAR: se pierde lo último que se jugó.", "Después se queda parado.", "Después vuelve a arrancar", "Esperar", "Forzar", "Forzando la parada…", "cerrado sin guardar el mundo", "✓ Minecraft se ha parado sin tener que forzarlo."},
	} {
		for _, restart := range []string{"", "r-1"} {
			for _, saved := range []bool{false, true} {
				r, s := overdue(t, lang, restart)
				s.change(func() { s.saved = saved })
				then, other := tt.then, tt.again
				if restart != "" {
					then, other = other, then
				}
				r.shows(tt.late, tt.title, tt.lost, then)
				if r.says(other) {
					t.Errorf("%s: both things\n%s", lang, r.text())
				}
				if got := r.buttons(); !slices.Equal(got, []string{tt.wait, tt.force}) {
					t.Errorf("%q", got)
				}
				r.pass(time.Hour)
				r.polled()
				r.keys("enter") // to wait is to hide it
				r.closes()
				if s.called("kill") != 0 {
					t.Fatal("it forces by itself")
				}
				answer := make(chan struct{})
				s.change(func() { s.waits["kill"] = answer })
				r.keys("ctrl+s", "down") // past Close
				r.pass(time.Second)
				r.keys("enter")
				r.shows(tt.title)
				r.accepts()
				r.until("forces", func() bool { return s.called("kill") == 1 })
				r.shows(tt.forcing)
				if k := s.killed; k.Restart != restart || !k.Started.Equal(s.st.Started) {
					t.Errorf("%+v", k)
				}
				if restart != "" {
					continue
				}
				s.ends("stopped")
				r.until("it has stopped", func() bool { return r.m.st.Operation == nil && r.m.st.Phase == "stopped" })
				close(answer)
				want := tt.forced
				if saved {
					want = tt.saved
				}
				r.shows(want)
				if saved && r.says(tt.forced) {
					t.Errorf("%s: it was saved\n%s", lang, r.text())
				}
			}
		}
	}
}

// What it says at the end is what the service knows: that it was forced, that it had
// stopped by itself, or that nobody knows, which it says at once, since it may not end.
func TestForceSaysWhatItKnows(t *testing.T) {
	t.Parallel()
	for outcome, want := range map[string]string{
		api.Forced:  "Minecraft has been ended without saving the world.",
		api.Ended:   "Minecraft has stopped without being forced.",
		api.Unseen:  "It is not known whether Minecraft has been forced to end or had ended by itself, so it may not have saved the world.",
		api.Crashed: "Minecraft had crashed before being forced, so it may not have saved the last part. It stays stopped.",
	} {
		r, s := overdue(t, "en", "")
		s.change(func() { s.outcome = outcome })
		r.accepts()
		r.until("forces", func() bool { return s.called("kill") == 1 && len(r.m.ops) == 0 })
		if outcome == api.Unseen { // the summary behind the pop-up may be in the middle of its rows
			r.until("it says it", func() bool { return r.m.popup != nil && strings.Contains(sheetText(r.m), want) })
		}
		s.ends("stopped")
		r.shows("Minecraft has stopped", want)
		for other, text := range map[string]string{api.Forced: "without saving", api.Ended: "without being forced", api.Unseen: "not known", api.Crashed: "crashed"} {
			if other != outcome && r.says(text) {
				t.Errorf("%s: it says %q\n%s", outcome, text, r.text())
			}
		}
	}
}

// A force that comes when a restart has stopped one Minecraft and not yet launched the next
// ends that restart without forcing anything, and the window says so.
func TestForceBetweenRestartHalvesSaysStopped(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string]string{"en": "Minecraft has stopped without being forced.", "es": "Minecraft se ha parado sin tener que forzarlo."} {
		r, s := overdue(t, lang, "")
		answer := make(chan struct{})
		s.change(func() { s.outcome, s.waits["kill"] = api.Ended, answer })
		r.accepts()
		r.until("forces", func() bool { return s.called("kill") == 1 })
		s.change(func() {
			s.st.Phase, s.st.StopOverdue = "stopped", false
			s.st.Operation = &api.Operation{ID: "r-1", Name: "restart", User: "luis", Step: api.StepStopping}
		})
		r.until("it is seen between both halves", func() bool { // before the answer, as it was
			return r.m.st.Phase == "stopped" && r.m.st.Operation != nil && r.m.st.Operation.ID == "r-1"
		})
		close(answer)
		r.until("it is answered", func() bool { return len(r.m.ops) == 0 })
		// A status that still has the restart comes after the answer.
		after := r.m.polls
		r.until("a status after the answer", func() bool { return r.m.looked > after })
		s.change(func() {
			s.st.History = append([]state.Event{{At: time.Now(), User: "eva", Action: "stop"}}, s.st.History...)
		})
		s.ends("stopped")
		r.shows(want)
		for _, other := range []string{"not known", "no se sabe", "without saving", "sin guardar", "crashed", "caído", "not started again", "no ha vuelto"} {
			if r.says(other) {
				t.Errorf("%s: it says %q\n%s", lang, other, r.text())
			}
		}
	}
}

// After a restart that goes on, a crash before the force is said without saying that it
// stays stopped, because it does not.
func TestForcedRestartAfterACrash(t *testing.T) {
	t.Parallel()
	r := newRig(t, newService(), "es", 80, 24)
	f := &progress{name: "restart", forced: api.Crashed}
	want := "Minecraft se había caído antes de forzarlo, así que puede que no guardara lo último."
	if e := f.done(r.m); e.text != want {
		t.Errorf("%q, want %q", e.text, want)
	}
}

// While the question about the players keeps failing, nothing new is known about who
// leaves: it is the same question, and the focus stays where it was.
func TestAFailingQuestionAboutThePlayersIsNotANewOne(t *testing.T) {
	t.Parallel()
	s := newService()
	s.fails["players"] = api.ErrInterrupted
	r := newRigOn(t, s, "en", 80, 24, console)
	r.until("there is a status", func() bool { return r.m.online() })
	r.keys("ctrl+s", "down") // past Close
	r.pass(time.Second)
	r.keys("down")
	r.pass(time.Second)
	r.keys("enter")
	r.shows("It is not known whether anybody is connected.")
	r.keys("right")
	for range 3 {
		asked := s.called("players")
		r.pass(r.m.t.players + time.Second)
		r.until("it asks again", func() bool { return s.called("players") > asked && !r.m.players.asking })
		r.shows("It is not known whether anybody is connected.")
		if r.m.popup.focus != 1 {
			t.Fatalf("the focus has gone back to %d", r.m.popup.focus)
		}
	}
}

// A stop that takes the place of the restart changes what forcing means, so it asks again.
func TestForceChangesItsMeaning(t *testing.T) {
	t.Parallel()
	r, s := overdue(t, "en", "r-1")
	r.shows("Then it starts again")
	r.pass(time.Second)
	r.keys("right")
	r.pass(time.Second)
	s.does("s-1", "stop", "eva", api.StepStopping)
	r.shows("Then it stays stopped.")
	r.keys("enter")
	r.polled()
	r.pass(time.Second)
	r.keys("enter")
	r.closes()
	if dangerous(s) != 0 {
		t.Errorf("%v", s.all())
	}
}

// A late stop is not an error: the pop-up changes by itself.
func TestStopBecomesOverdue(t *testing.T) {
	t.Parallel()
	for key, why := range map[string]string{"s": "supervisor.stop_timeout", "r": "daemon.restart_late"} {
		name := map[string]string{"s": "stop", "r": "restart"}[key]
		s := newService()
		answer := make(chan struct{})
		s.waits[name] = answer
		s.fails[name] = &api.Error{Code: 409, Msgs: []i18n.Message{msg(why)}}
		r := newRig(t, s, "en", 80, 24)
		r.until("there is a status", func() bool { return r.m.online() })
		id := r.requested(name)
		s.does(id, name, "repa", api.StepStopping)
		r.shows("Disconnect the players")
		s.change(func() {
			if key == "s" {
				s.st.Operation = nil
			}
			s.st.StopOverdue = true
		})
		r.shows("Minecraft is not closing")
		close(answer)
		r.until("the answer", func() bool { return len(r.m.ops) == 0 })
		r.shows("Minecraft is not closing", "Force")
		if r.says("✗") {
			t.Errorf("%s\n%s", name, r.text())
		}
		s.ends("stopped")
		if key == "s" {
			r.shows("Minecraft has stopped")
		}
	}
}

// One interface asks, the other sees it, cancels it, and the first one says who did.
func TestTwoInterfaces(t *testing.T) {
	t.Parallel()
	s := newService()
	answer := make(chan struct{})
	s.waits["stop"] = answer
	s.fails["stop"] = &api.Error{Code: 409, Msgs: []i18n.Message{msg("daemon.cancelled", "luis")}}
	one, two := newRig(t, s, "en", 80, 24), newRigOn(t, s, "es", 80, 24, console)
	one.until("there is a status", func() bool { return one.m.online() })
	two.until("there is a status", func() bool { return two.m.online() })
	two.keys("ctrl+s", "down") // past Close
	two.pass(time.Second)
	two.keys("enter")
	two.shows("¿Reiniciar Minecraft?")
	id := one.requested("stop")
	one.warns(id, "stop", "repa", time.Hour)
	one.shows("Cancel the stop")
	if one.says("Asked by") {
		t.Errorf("it was here\n%s", one.text())
	}
	two.shows("Alguien se te ha adelantado.", "Lo ha pedido repa.", "Cancelar la parada")
	two.pass(time.Second)
	two.keys("down")
	two.pass(time.Second)
	two.keys("enter")
	two.until("cancels", func() bool { return s.called("cancel") == 1 })
	s.ends("running")
	s.change(func() { s.st.History = []state.Event{event(0, "luis", "cancel", "stop")} })
	close(answer)
	one.shows("Cancelled", "luis")
	one.until("the answer", func() bool { return len(one.m.ops) == 0 && slices.Equal(one.buttons(), []string{"Close"}) })
	if b := one.buttons(); !slices.Equal(b, []string{"Close"}) {
		t.Errorf("%q", b)
	}
	two.shows("Cancelado", "Minecraft sigue en marcha")
	if !slices.Equal(s.cancels, []string{id}) || dangerous(s) != 1 {
		t.Errorf("%v %v", s.cancels, s.all())
	}
}

// What is at the top, from 40 columns: the state, a way to the server, is always there,
// and the names of the tabs are cut first. In the summary the bar says Ctrl+S too.
func TestTopRight(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		state, server := map[string]string{"en": "● Running ▾", "es": "● En marcha ▾"}[lang], map[string]string{"en": "Ctrl+S server", "es": "Ctrl+S servidor"}[lang]
		for w := 40; w <= 100; w++ {
			for _, h := range []int{10, 24} {
				r := newRig(t, newService(), lang, w, h)
				r.until("there is a status", func() bool { return r.m.online() })
				for _, key := range []string{"1", "2", "shift+tab"} {
					r.keys(key)
					rows := strings.Split(r.text(), "\n")
					if full := strings.Contains(rows[0], state); w >= 52 && !full || !strings.Contains(rows[0], "● ▾") && !full {
						t.Errorf("%s %dx%d: %q", lang, w, h, rows[0])
					}
					if bar := rows[len(rows)-1]; key != "2" && !strings.Contains(bar, server) {
						t.Errorf("%s %dx%d: %q", lang, w, h, bar)
					}
					r.fits(w, h)
				}
			}
		}
	}
}

// Cancelled is only what somebody has cancelled.
func TestStopThatDoesNotHappen(t *testing.T) {
	t.Parallel()
	for _, cancelled := range []bool{false, true} {
		s := newService()
		s.st.History = []state.Event{event(time.Hour, "eva", "cancel", "stop")}
		r := newRig(t, s, "en", 80, 24)
		r.until("there is a status", func() bool { return r.m.online() })
		r.warns("x", "stop", "luis", time.Hour)
		r.shows("Stopping in")
		r.ask("stop")
		r.shows("Asked by luis")
		if cancelled {
			s.change(func() {
				s.st.History = []state.Event{event(-time.Second, "ana", "command", "list"), event(-time.Second, "luis", "cancel", "stop")}
			})
		}
		s.ends("running")
		if cancelled {
			r.shows("─ Cancelled ─", "luis cancelled the stop.", "still running.")
		} else {
			r.shows("─ It could not be stopped ─", "Minecraft is still running.")
		}
		if r.says("eva") && r.says("eva cancelled the stop. ") {
			t.Errorf("that was another one\n%s", r.text())
		}
	}
}

// Minecraft can stop by itself while the person asks for a stop.
func TestStopWhenStopped(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string]string{"en": "Minecraft was already stopped", "es": "Minecraft ya estaba parado"} {
		s := newService()
		s.fails["stop"] = api.Fail(409, "daemon.already_stopped")
		r := newRig(t, s, lang, 80, 24)
		r.shows("Ana, Luis, Pepe")
		r.requested("stop")
		s.ends("stopped")
		r.shows(want)
		if r.says("It could not be stopped") || r.says("No se ha podido parar") {
			t.Errorf("%s: it says it failed\n%s", lang, r.text())
		}
	}
}

func TestForcedRestartSaysIt(t *testing.T) {
	t.Parallel()
	for _, saved := range []bool{false, true} {
		r, s := overdue(t, "en", "r-1")
		s.change(func() { s.saved = saved })
		r.shows("Then it starts again")
		r.accepts()
		r.until("forces", func() bool { return s.called("kill") == 1 && len(r.m.ops) == 0 })
		now := r.m.now()
		s.change(func() { s.st.Started = now })
		s.ends("running")
		r.shows("Minecraft is running", map[bool]string{false: "ended without saving the world.", true: "stopped without being forced."}[saved])
	}
}

// When the names come, it is a new question: whoever presses Enter then has not read them.
func TestWhoLeavesIsPartOfTheQuestion(t *testing.T) {
	t.Parallel()
	s := newService()
	s.fails["players"] = api.ErrInterrupted
	r := newRigOn(t, s, "en", 80, 24, console)
	r.until("there is a status", func() bool { return r.m.online() })
	r.keys("ctrl+s", "down") // past Close
	r.pass(time.Second)
	r.keys("down")
	r.pass(time.Second)
	r.keys("enter")
	r.shows("It is not known whether anybody is connected.")
	r.keys("right")
	s.change(func() { delete(s.fails, "players") })
	r.pass(r.m.t.players + time.Second)
	r.shows("Ana, Luis, Pepe")
	r.done(func() { r.keys("enter") }) // that it does not stop at once
	if dangerous(s) != 0 {
		t.Fatalf("it stops at once: %v", s.all())
	}
	if r.m.popup.focus != 0 {
		t.Errorf("the focus stays on %d", r.m.popup.focus)
	}
	r.pass(time.Second)
	r.keys("right")
	r.pass(time.Second)
	r.keys("enter")
	r.until("stops", func() bool { return s.called("stop") == 1 })
}

// A pop-up that only says something is never red, as it does nothing to the server;
// one that says what went wrong has a red ✗.
func TestToldIsPlain(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.until("a status", r.m.online)
	r.ask("stop")
	r.until("the question", func() bool { return r.m.popup != nil })
	s.change(func() { s.err = errors.New("down") })
	r.until("told", func() bool {
		if r.m.popup == nil {
			return false
		}
		_, ok := r.m.popup.dialog.(told)
		return ok
	})
	sheet := r.m.popup.dialog.sheet(r.m)
	if sheet.danger || len(sheet.buttons) != 1 || sheet.buttons[0].danger || sheet.buttons[0].label != "Close" {
		t.Errorf("%+v", sheet)
	}
	if !strings.Contains(sheet.text[0].mark, "✗") {
		t.Errorf("no ✗: %+v", sheet.text[0])
	}
	if got := (told{title: "Stopped", text: "said"}).sheet(r.m); got.danger || got.text[0].mark != "" {
		t.Errorf("%+v", got)
	}
}

// A backup in progress is what the state says, with its countdown while the players are warned.
func TestBackupInTheState(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.until("there is a status", func() bool { return r.m.online() })
	r.warns("b-1", "backup", "luis", 9*time.Second)
	r.shows("◐ Backup in 9 s ▾")
	s.does("b-1", "backup", "luis", api.StepCopying)
	r.shows("◐ Backing up ▾")
}
