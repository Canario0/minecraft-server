// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

// closingFake is what the service does with the maintenance.
type closingFake struct {
	plan     func(on bool) api.MaintenancePlan // nil: nothing to agree to
	progress []api.Progress                    // told before it waits for waits["maintenance"]
	requests []api.MaintenanceRequest
}

func (s *service) MaintenancePlan(ctx context.Context, on bool) (p api.MaintenancePlan, err error) {
	if err := s.do(ctx, fmt.Sprint("maintenance plan ", on)); err != nil {
		return p, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing.plan != nil {
		p = s.closing.plan(on)
	}
	return p, nil
}

func (s *service) SetMaintenance(ctx context.Context, r api.MaintenanceRequest, on func(api.Progress)) error {
	s.mu.Lock()
	s.closing.requests = append(s.closing.requests, r)
	progress := slices.Clone(s.closing.progress)
	s.mu.Unlock()
	for _, p := range progress {
		on(p)
	}
	return s.do(ctx, "maintenance")
}

func (s *service) maintenanceRequests() []api.MaintenanceRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.closing.requests)
}

func asking(key string, args ...string) api.MaintenancePlan {
	return api.MaintenancePlan{Asks: []i18n.Message{msg(key, args...)}}
}

// halfPast is today at 12:30.
func halfPast() time.Time {
	now := time.Now()
	return time.Date(now.Year(), now.Month(), now.Day(), 12, 30, 0, 0, time.Local)
}

// maintenanceService has the example of the design: Ana and Marta, who play, are
// administrators, and Luis is not.
func maintenanceService(m *api.Maintenance, warnings ...string) *service {
	s := rosterService(someone())
	s.roster.Players[2].Level = 0
	s.players = &api.Players{Online: 3, Max: 20, Names: []string{"Ana", "Marta", "Luis"}}
	s.st.Maintenance = m
	for _, w := range warnings {
		s.st.Warnings = append(s.st.Warnings, msg(w))
	}
	return s
}

func since(reason string) *api.Maintenance {
	return &api.Maintenance{Since: halfPast(), User: "ana", Reason: reason}
}

// toMaintenance opens the dialog from the menu, and waits for what the service says.
func (r *rig) toMaintenance() {
	r.t.Helper()
	r.until("a status", r.m.online)
	r.keys("ctrl+s")
	r.press(r.m.p.T("tui.menu.maintenance"))
	r.answers()
}

func (r *rig) answers() {
	r.t.Helper()
	r.until("the answers", func() bool {
		if r.m.popup == nil {
			return false
		}
		d, ok := r.m.popup.dialog.(*maintenanceDialog)
		return ok && d.known && d.of == r.m.about() && !r.m.players.asking
	})
	r.pass(time.Second)
}

func (r *rig) rowUnderTabs() string {
	return strings.TrimRight(strings.Split(r.text(), "\n")[r.m.padY+1], " ")
}

func TestMaintenanceRow(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		for _, size := range [][2]int{{30, 20}, {80, 15}, {80, 24}, {200, 60}, {40, 12}} {
			var frames [2][4]int
			for i, m := range []*api.Maintenance{nil, since(strings.Repeat("cambio de disco ", 12))} {
				r := newRig(t, maintenanceService(m), lang, size[0], size[1])
				row := ""
				tabsOf(t, r, func(tab string) {
					where := fmt.Sprint(lang, size, " tab ", tab)
					x, y, w, h := box(t, r)
					if got := [4]int{x, y, w, h}; tab == "1" {
						frames[i], row = got, r.rowUnderTabs()
					} else if got != frames[i] {
						t.Errorf("%s: the frame is at %v, and in the first tab at %v", where, got, frames[i])
					}
					r.fits(size[0], size[1])
					if m == nil {
						return
					}
					if got := r.rowUnderTabs(); got != row || !strings.Contains(got, "◆ "+r.m.p.T("tui.maintenance")) || y != r.m.padY+2 {
						t.Errorf("%s: %q, and the frame in row %d", where, got, y)
					}
				})
				if m == nil {
					continue
				}
				if size[0] >= 80 && (!strings.Contains(row, "12:30") || !strings.Contains(row, r.m.p.T("cli.maintenance_admins")+" · cambio") || !strings.HasSuffix(row, "…")) {
					t.Errorf("%s %v: %q", lang, size, row)
				}
				if size[0] == 30 && !strings.HasSuffix(row, " 12:30") {
					t.Errorf("%s %v: without the hour: %q", lang, size, row)
				}
			}
			if same := frames[0] == frames[1]; same != (size[1] >= roomy) {
				t.Errorf("%s %v: without it %v, with it %v", lang, size, frames[0], frames[1])
			}
		}
	}

	// It is only what the status says, it is cleaned, and it says another day with its date.
	s := maintenanceService(nil)
	r := newRig(t, s, "es", 80, 24)
	r.until("a status", r.m.online)
	if row := r.rowUnderTabs(); row != "" {
		t.Errorf("without maintenance: %q", row)
	}
	set := func(m *api.Maintenance) { s.change(func() { s.st.Maintenance = m }) }
	set(since("disco\x1b[2J 日本\u202e"))
	r.shows("◆ Mantenimiento desde las 12:30 · solo administradores · disco 日本")
	other := time.Date(2026, 1, 2, 9, 5, 0, 0, time.Local)
	set(&api.Maintenance{Since: other, User: "ana"})
	r.shows("◆ Mantenimiento desde el 2026-01-02 09:05 · solo administradores")
	r.click("solo administradores")
	r.answers()
	r.tells("Desde el 2026-01-02 09:05, por ana.")
	r.keys("esc")
	set(nil)
	r.hides("Mantenimiento")
}

func TestMaintenanceRowWhenOpen(t *testing.T) {
	t.Parallel()
	open := since("disco")
	open.Open = true
	for _, tt := range []struct {
		lang, warning string
		w             int
		want          string
	}{
		{"es", "", 80, "! Mantenimiento: ABIERTO por /whitelist off · Ctrl+S para cerrar"},
		{"en", "", 80, "! Maintenance: OPEN by /whitelist off · Ctrl+S to close"},
		{"es", "", 30, "! Mantenimiento: ABIERTO"},
		{"es", "", 20, "! ABIERTO"},
		{"es", "maintenance.left_closing", 80, "! Mantenimiento: a medio cerrar · Ctrl+S para seguir"},
		{"en", "maintenance.left_opening", 80, "! Maintenance: half open · Ctrl+S to go on"},
		{"es", "maintenance.left_opening", 30, "! Mantenimiento: a medio abrir"},
		{"es", "maintenance.left_closing", 30, "! A medio cerrar"},
	} {
		s := maintenanceService(open)
		if tt.warning != "" {
			s = maintenanceService(open, tt.warning)
		}
		r := newRig(t, s, tt.lang, tt.w, 20)
		r.until("a status", r.m.online)
		if got := strings.TrimSpace(r.rowUnderTabs()); got != tt.want {
			t.Errorf("%+v: %q", tt, got)
		}
		red := strings.Contains(r.m.maintenanceRow(r.m.full()).rows[0], r.m.look.red.Render(tt.want))
		if red != (tt.warning == "") {
			t.Errorf("%+v: red %v", tt, red)
		}
		if tt.w == 80 && tt.warning != "" && !r.says(r.m.p.T("tui." + tt.warning)[5:]) {
			t.Errorf("the summary does not say how to go on\n%s", r.text())
		}
	}
}

func TestMaintenanceDialog(t *testing.T) {
	t.Parallel()
	const reason = "cambio de disco, y vuelvo a las 18:00"
	for _, mouse := range []bool{false, true} {
		s := maintenanceService(nil)
		held := make(chan struct{})
		s.waits["maintenance"] = held
		r := newRig(t, s, "es", 80, 24)
		r.toMaintenance()
		r.tells("Se desconectará 1 jugador:", "Luis", "Motivo, si quieres darlo:")
		r.shows("● Avisar 10 s antes   ○ Ahora")
		if r.says("Marta") || r.m.popup.focus != onField {
			t.Errorf("an administrator leaves, or the focus is on %d\n%s", r.m.popup.focus, r.text())
		}

		// A bad reason is said, and kept.
		r.types("@a fuera")
		r.press("Cerrar a los jugadores")
		if got := r.m.popup.input.Value(); r.m.popup.refused == "" || got != "@a fuera" || len(s.maintenanceRequests()) != 0 {
			t.Fatalf("a bad reason: %q, %+v\n%s", got, s.maintenanceRequests(), r.text())
		}
		r.keys("shift+tab", "shift+tab", "ctrl+a")
		r.types(reason)
		if mouse {
			r.pass(time.Second)
			r.click("Ahora")
			r.shows("○ Avisar 10 s antes   ● Ahora")
			r.pass(time.Second)
			r.click("Cerrar a los jugadores")
		} else {
			for range 20 { // held down, it only goes to the button
				r.keys("enter")
				r.pass(100 * time.Millisecond)
			}
			if n := len(s.maintenanceRequests()); n != 0 || r.m.popup.focus != 1 {
				t.Fatalf("an Enter held down closes: %d", n)
			}
			r.pass(time.Second)
			r.keys("enter")
		}
		r.until("the request", func() bool { return len(s.maintenanceRequests()) == 1 })
		got := s.maintenanceRequests()[0]
		if id := got.ID; id == "" || got != (api.MaintenanceRequest{ID: id, On: true, Reason: reason, Now: mouse}) {
			t.Errorf("it asks for %+v", got)
		}

		// Cancelled in the countdown, nothing has changed.
		r.warns(got.ID, "maintenance", "ana", 7*time.Second)
		r.shows("Avisando a los jugadores: 7 s", "Mantenimiento en 7 s")
		r.pass(time.Second)
		if mouse {
			r.click("  Cancelar  ")
		} else {
			r.press("Cancelar")
		}
		r.until("cancelled", func() bool { return slices.Equal(s.cancelsMade(), []string{got.ID}) })
		s.change(func() {
			s.st.Operation = nil
			s.fails["maintenance"] = api.Fail(409, "daemon.cancelled", "ana")
			close(held)
		})
		r.shows("Cancelado", "No ha cambiado nada.")
		r.fits(80, 24)
	}
}

// During it: since when, who and why, and its end.
func TestMaintenanceEnds(t *testing.T) {
	t.Parallel()
	s := maintenanceService(since("disco"))
	s.closing.progress = []api.Progress{did("maintenance.opened")}
	r := newRig(t, s, "es", 80, 24)
	r.toMaintenance()
	r.tells("Desde las 12:30, por ana.", "Motivo: disco")
	if got := r.buttons(); !slices.Equal(got, []string{"Cancelar", "Terminar mantenimiento"}) || r.m.popup.dialog.sheet(r.m).danger {
		t.Errorf("%q\n%s", got, r.text())
	}
	r.press("Terminar mantenimiento")
	r.shows("El mantenimiento ha terminado: la whitelist vuelve a ser la tuya")
	if got := s.maintenanceRequests(); len(got) != 1 || got[0] != (api.MaintenanceRequest{ID: got[0].ID}) {
		t.Errorf("it asks for %+v", got)
	}

	for _, tt := range []struct {
		warning string
		buttons []string
		press   string
		on      bool
	}{
		{"", []string{"Cancelar", "Volver a cerrar", "Terminar mantenimiento"}, "Volver a cerrar", true},
		{"maintenance.left_closing", []string{"Cancelar", "Terminar de cerrar", "Abrir el servidor"}, "Terminar de cerrar", true},
		{"maintenance.left_closing", []string{"Cancelar", "Terminar de cerrar", "Abrir el servidor"}, "Abrir el servidor", false},
		{"maintenance.left_opening", []string{"Cancelar", "Terminar de abrir"}, "Terminar de abrir", false},
	} {
		open := since("disco")
		open.Open = true
		s := maintenanceService(open)
		if tt.warning != "" {
			s = maintenanceService(open, tt.warning)
		}
		r := newRig(t, s, "es", 80, 24)
		r.toMaintenance()
		if got := r.buttons(); !slices.Equal(got, tt.buttons) {
			t.Errorf("%s: %q\n%s", tt.warning, got, r.text())
		}
		if closes := len(tt.buttons) == 3; r.says("Se desconectará 1 jugador") != closes {
			t.Errorf("%s: who leaves\n%s", tt.warning, r.text())
		}
		r.press(tt.press)
		r.until("the request", func() bool { return len(s.maintenanceRequests()) == 1 })
		if got := s.maintenanceRequests()[0]; got.On != tt.on || got.Agreed || got.Reason != "" {
			t.Errorf("%s: it asks for %+v", tt.press, got)
		}
	}
}

func TestMaintenanceDialogAsks(t *testing.T) {
	t.Parallel()
	const nobody = "No hay ningún administrador, así que no podrá entrar nadie."
	s := maintenanceService(nil)
	r := newRig(t, s, "es", 80, 24)
	r.toMaintenance()
	r.types("disco")
	s.change(func() {
		s.fails["maintenance"] = api.ErrMaintenanceAsks
		s.closing.plan = func(bool) api.MaintenancePlan { return asking("maintenance.no_admins") }
	})
	r.press("Cerrar a los jugadores")
	r.tells(nobody, "Lo que haría")
	if got := s.maintenanceRequests(); len(got) != 1 || got[0].Agreed {
		t.Fatalf("agreed to without asking: %+v", got)
	}
	if !strings.Contains(r.raw(), "disco") || r.m.popup.input.Value() != "disco" {
		t.Errorf("the reason is lost\n%s", r.text())
	}
	s.change(func() { delete(s.fails, "maintenance") })
	r.press("Cerrar a todos")
	r.until("the request", func() bool { return len(s.maintenanceRequests()) == 2 })
	if got := s.maintenanceRequests()[1]; !got.Agreed || got.Reason != "disco" {
		t.Errorf("it asks for %+v", got)
	}

	// Ending it, from the first time; and it fits in the smallest window.
	for _, open := range []bool{false, true} {
		m := since("disco")
		m.Open = open
		s = maintenanceService(m)
		s.closing.plan = func(on bool) api.MaintenancePlan {
			if on {
				return asking("maintenance.no_admins")
			}
			return asking("maintenance.admins_out", "Ana, Marta")
		}
		r = newRig(t, s, "es", 30, 20)
		r.toMaintenance()
		r.tells("Minecraft desconectará a estos administradores, que no están en la whitelist: Ana, Marta.")
		r.fits(30, 20)
		if r.says("La ventana es demasiado") || r.says(nobody) != open || !r.m.popup.dialog.sheet(r.m).danger {
			t.Errorf("open %v\n%s", open, r.text())
		}
		r.press("Abrir y desconectar")
		r.until("the request", func() bool { return len(s.maintenanceRequests()) == 1 })
		if got := s.maintenanceRequests()[0]; got.On || !got.Agreed {
			t.Errorf("it asks for %+v", got)
		}
	}
}

func TestMaintenanceBegunElsewhere(t *testing.T) {
	t.Parallel()
	s := maintenanceService(nil)
	r := newRig(t, s, "es", 80, 24)
	r.toMaintenance()
	r.types("disco")
	s.does("x", "maintenance", "eva", api.StepWarning)
	r.shows("Se está cambiando el modo mantenimiento")
	if got := r.buttons(); !slices.Equal(got, []string{"Cerrar"}) {
		t.Errorf("while somebody else changes it: %q", got)
	}
	s.change(func() { s.st.Operation, s.st.Maintenance = nil, &api.Maintenance{Since: halfPast(), User: "eva"} })
	r.answers()
	r.tells("Desde las 12:30, por eva.")
	if got := r.buttons(); !slices.Equal(got, []string{"Cancelar", "Terminar mantenimiento"}) {
		t.Errorf("begun elsewhere: %q", got)
	}
	s.change(func() { s.st.Maintenance = nil })
	r.answers()
	r.tells("Motivo, si quieres darlo:")

	// Somebody was faster than the request: that is not a failure.
	s.change(func() {
		s.fails["maintenance"], s.fails["maintenance plan true"] = api.ErrMaintenanceAlready, api.ErrMaintenanceAlready
		s.st.Maintenance = &api.Maintenance{Since: halfPast(), User: "eva"}
	})
	r.act(func(m *model) tea.Cmd { return m.maintain(api.MaintenanceRequest{On: true}) })
	r.answers()
	r.tells("Desde las 12:30, por eva.")
	if r.says("✗") {
		t.Errorf("a failure\n%s", r.text())
	}
	s.change(func() {
		s.fails["maintenance"], s.st.Maintenance = api.ErrMaintenanceNone, nil
		delete(s.fails, "maintenance plan true")
	})
	r.act(func(m *model) tea.Cmd { return m.maintain(api.MaintenanceRequest{}) })
	r.answers()
	r.tells("Motivo, si quieres darlo:")
}

// A service that does not know how to do it says so, and nothing is offered.
func TestMaintenanceWithAnOldService(t *testing.T) {
	t.Parallel()
	s := maintenanceService(nil)
	s.fails["maintenance plan true"] = api.Fail(404, "api.old_service")
	r := newRig(t, s, "es", 80, 24)
	r.toMaintenance()
	r.tells("El servicio es un mcsctl anterior")
	if got := r.buttons(); !slices.Equal(got, []string{"Cerrar"}) || r.m.popup.field || r.m.popup.dialog.sheet(r.m).danger {
		t.Errorf("it is offered: %q\n%s", got, r.text())
	}
}

// Who leaves is said only as far as it is known, and nobody is warned where that is not set.
func TestMaintenanceSaysWhoLeaves(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		change func(s *service)
		want   string
		warns  bool
	}{
		"unknown":         {func(s *service) { s.players = nil }, "No se sabe si hay alguien conectado.", true},
		"no names":        {func(s *service) { s.players.Names = nil }, "Se desconectará a quien no sea administrador.", true},
		"no roster":       {func(s *service) { s.fails["roster"] = api.ErrInterrupted }, "Se desconectará a quien no sea administrador.", true},
		"administrators":  {func(s *service) { s.players = &api.Players{Online: 1, Names: []string{"ana"}} }, "No se desconectará a nadie.", true},
		"stopped":         {func(s *service) { s.st.Phase = "stopped" }, "No hay nadie conectado.", false},
		"without warning": {func(s *service) { s.fake().item("server.warn_players").Value = "0s" }, "Luis", false},
	} {
		s := maintenanceService(nil)
		tt.change(s)
		r := newRig(t, s, "es", 80, 24)
		r.toMaintenance()
		r.tells(tt.want)
		if r.says("Avisar 10 s antes") != tt.warns {
			t.Errorf("%s: the warning\n%s", name, r.text())
		}
	}
}

// to takes the focus to the button with label, and waits until it can be pressed.
func (r *rig) to(label string) {
	r.t.Helper()
	for range 5 {
		if b := r.m.popup.dialog.sheet(r.m).buttons; r.m.popup.focus >= 0 && b[r.m.popup.focus].label == label {
			r.pass(time.Second)
			return
		}
		r.pass(time.Second)
		r.keys("tab")
	}
	r.t.Fatalf("no focus on %q\n%s", label, r.text())
}

// sendsNothing presses Enter at once, as somebody who has not read what has just changed.
func (r *rig) sendsNothing(when string) {
	r.t.Helper()
	r.keys("enter")
	if r.m.run != nil || len(r.s.maintenanceRequests()) != 0 {
		r.t.Fatalf("%s: Enter sends %+v", when, r.s.maintenanceRequests())
	}
}

// What was agreed to is only what was shown.
func TestMaintenanceAgreesAgain(t *testing.T) {
	t.Parallel()
	for label, m := range map[string]*api.Maintenance{"Cerrar a todos": nil, "Abrir y desconectar": since("")} {
		s := maintenanceService(m)
		who := "Ana"
		s.closing.plan = func(bool) api.MaintenancePlan { return asking("maintenance.admins_out", who) }
		r := newRig(t, s, "es", 80, 24)
		r.toMaintenance()
		r.to(label)
		s.change(func() {
			who, s.players = "Ana, Marta", &api.Players{Online: 2, Max: 20, Names: []string{"Marta", "Luis"}}
		})
		r.pass(r.m.t.players) // not more, or it is not known who plays, which changes the question too
		r.shows("Ana, Marta.")
		r.sendsNothing(label)
		r.press(label)
		r.until("the request", func() bool { return len(s.maintenanceRequests()) == 1 })
	}
}

// What is known from the beginning is agreed to as well as what appears later.
func TestMaintenanceAgreedAtOnce(t *testing.T) {
	t.Parallel()
	s := maintenanceService(nil)
	s.closing.plan = func(bool) api.MaintenancePlan { return asking("maintenance.no_admins") }
	r := newRig(t, s, "es", 80, 24)
	r.toMaintenance()
	r.press("Cerrar a todos")
	r.until("the request", func() bool { return len(s.maintenanceRequests()) == 1 })
	if got := s.maintenanceRequests()[0]; !got.On || !got.Agreed {
		t.Errorf("it asks for %+v", got)
	}
}

func TestMaintenanceIgnoresOldAnswers(t *testing.T) {
	t.Parallel()
	s := maintenanceService(nil)
	s.closing.plan = func(bool) api.MaintenancePlan { return asking("maintenance.no_admins") }
	r := newRig(t, s, "es", 80, 24)
	r.toMaintenance()
	d := r.m.popup.dialog.(*maintenanceDialog)
	r.send(maintenanceMsg{d: d, gen: d.gen - 1, adminsKnown: true})
	if got := r.buttons(); !slices.Equal(got, []string{"Cancelar", "Cerrar a todos"}) {
		t.Errorf("an old answer counts: %q\n%s", got, r.text())
	}
}

// Somebody else closes the server, or opens it, just before Enter.
func TestMaintenanceFlipsUnderEnter(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		from, to    *api.Maintenance
		label, plan string
	}{
		{nil, since(""), "Cerrar a los jugadores", "maintenance plan false"},
		{since(""), nil, "Terminar mantenimiento", "maintenance plan true"},
	} {
		s := maintenanceService(tt.from)
		r := newRig(t, s, "es", 80, 24)
		r.toMaintenance()
		r.to(tt.label)
		held := make(chan struct{})
		s.change(func() { s.st.Maintenance, s.waits[tt.plan] = tt.to, held })
		r.until("the other state", func() bool { return (r.m.st.Maintenance == nil) == (tt.to == nil) })
		r.sendsNothing(tt.label)
		if got := r.buttons(); !slices.Equal(got, []string{"Cerrar"}) {
			t.Errorf("%s: before the service answers: %q\n%s", tt.label, got, r.text())
		}
		close(held)
		r.until("the answer", func() bool { return len(r.buttons()) == 2 })
		r.sendsNothing(tt.label)
	}
}

// One maintenance ends and another begins between two looks: it is another question.
func TestMaintenanceOfSomebodyElse(t *testing.T) {
	t.Parallel()
	s := maintenanceService(since(""))
	r := newRig(t, s, "es", 80, 24)
	r.toMaintenance()
	r.to("Terminar mantenimiento")
	s.change(func() { s.st.Maintenance = &api.Maintenance{Since: halfPast().Add(time.Minute), User: "eva"} })
	r.until("that of eva", func() bool { return r.m.st.Maintenance.User == "eva" })
	r.sendsNothing("another maintenance")
	r.answers()
	r.tells("Desde las 12:31, por eva.")
	if r.m.popup.focus != 0 {
		t.Errorf("the focus is on %d", r.m.popup.focus)
	}
}

// A failure is not for ever. It is asked again now and then, and not with each status, as it can
// write in the log of Minecraft.
func TestMaintenanceAsksAgainAfterAFailure(t *testing.T) {
	t.Parallel()
	const plan = "maintenance plan true"
	s := maintenanceService(nil)
	s.fails[plan] = api.ErrInterrupted
	s.players = nil // who plays is another reason to ask again
	r := newRig(t, s, "es", 80, 24)
	r.toMaintenance() // it lets a second go by
	r.shows("✗")
	asks := func(when string, want int) {
		t.Helper()
		r.until(when, func() bool { return s.called(plan) >= want })
		for range 4 {
			r.polled()
		}
		if n := s.called(plan); n != want {
			t.Errorf("%s: asked %d times, and not %d", when, n, want)
		}
	}
	asks("at once", 1)
	r.pass(r.m.t.players - 2*time.Second)
	asks("a moment before", 1)
	r.pass(time.Second)
	asks("after a while", 2)

	held := make(chan struct{})
	s.change(func() { s.waits[plan] = held })
	r.pass(r.m.t.players)
	asks("while it waits", 3)
	r.pass(r.m.t.players)
	asks("one question at a time", 3)
	s.change(func() { delete(s.fails, plan); delete(s.waits, plan); close(held) })
	r.until("it can be closed", func() bool { return slices.Equal(r.buttons(), []string{"Cancelar", "Cerrar a los jugadores"}) })
	if r.says("✗") {
		t.Errorf("the failure stays\n%s", r.text())
	}
}

// With the countdown hidden behind something else, it says what to do.
func TestMaintenanceAsksWhileHidden(t *testing.T) {
	t.Parallel()
	s := maintenanceService(nil)
	held := make(chan struct{})
	s.waits["maintenance"], s.fails["maintenance"] = held, api.ErrMaintenanceAsks
	r := newRig(t, s, "es", 80, 24)
	r.toMaintenance()
	r.press("Cerrar a los jugadores")
	r.pass(time.Second)
	r.keys("esc", "ctrl+s")
	close(held)
	r.until("the end", func() bool { return r.m.run.over })
	r.keys("esc")
	r.shows("No se ha hecho: hay algo nuevo que aceptar. Vuelve a pedirlo desde el menú del servidor")
}

func TestMaintenanceSaysWhyItChanged(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		from, to    *api.Maintenance
		press, says string
		err         error
	}{
		{nil, since(""), "Cerrar a los jugadores", "Ya estaba cerrado.", api.ErrMaintenanceAlready},
		{since(""), nil, "Terminar mantenimiento", "Ya había terminado.", api.ErrMaintenanceNone},
	} {
		s := maintenanceService(tt.from)
		s.fails["maintenance"] = tt.err
		held := make(chan struct{})
		s.waits["maintenance"] = held
		r := newRig(t, s, "es", 80, 24)
		r.toMaintenance()
		r.press(tt.press)
		s.change(func() { s.st.Maintenance = tt.to; close(held) })
		r.answers()
		r.tells(tt.says)
		s.change(func() { s.st.Maintenance = tt.from })
		r.until("the state of before", func() bool { return (r.m.st.Maintenance == nil) == (tt.from == nil) })
		r.answers()
		if r.says(tt.says) {
			t.Errorf("it is still said\n%s", r.text())
		}
	}
}

// Until the service has done it, the others may still be in.
func TestMaintenanceRowWhileItCloses(t *testing.T) {
	t.Parallel()
	s := maintenanceService(since("disco"))
	s.does("x", "maintenance", "ana", "")
	r := newRig(t, s, "es", 80, 24)
	r.until("a status", r.m.online)
	if got, want := strings.TrimSpace(r.rowUnderTabs()), "◆ Mantenimiento desde las 12:30 · disco"; got != want {
		t.Errorf("%q", got)
	}
	s.change(func() { s.st.Operation = nil })
	r.shows("◆ Mantenimiento desde las 12:30 · solo administradores · disco")
}

func TestMaintenanceWarnsInWords(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{"1m": "Avisar 1 min antes", "90s": "Avisar 90 s antes", "10m": "Avisar 10 min antes"} {
		s := maintenanceService(nil)
		s.fake().item("server.warn_players").Value = value
		r := newRig(t, s, "es", 80, 24)
		r.toMaintenance()
		r.shows(want)
	}
}

// Each warning says of which button it is, however little room there is.
func TestMaintenanceAsksOfBothButtons(t *testing.T) {
	t.Parallel()
	m := since("disco")
	m.Open = true
	s := maintenanceService(m)
	s.closing.plan = func(on bool) api.MaintenancePlan {
		if on {
			return asking("maintenance.no_admins")
		}
		return asking("maintenance.admins_out", "Ana, Marta, Fulano_de_Tal, Mengano_de_Cual")
	}
	r := newRig(t, s, "es", 30, 20)
	r.toMaintenance()
	for _, want := range []string{"Si lo cierras: │ │ ! No hay", "Si lo abres: │ │ ! Minecraft"} { // as they are drawn
		if drawn := strings.Join(strings.Fields(r.text()), " "); !strings.Contains(drawn, want) {
			t.Errorf("no %q\n%s", want, r.text())
		}
	}
	r.fits(30, 20)
}

func TestMaintenanceRowClickedInALowTerminal(t *testing.T) {
	t.Parallel()
	r := newRig(t, maintenanceService(since("")), "es", 80, 15)
	r.until("a status", r.m.online)
	if !r.says("Ctrl+C salir") {
		t.Errorf("the keys are pushed out\n%s", r.text())
	}
	r.click("solo administradores")
	r.answers()
	r.tells("Desde las 12:30, por ana.")
}

func TestWhitelistWaitsForTheMaintenance(t *testing.T) {
	t.Parallel()
	const waits, changes = "Vale al terminar el mantenimiento.", "Los cambios de whitelist valen al terminar el mantenimiento."
	for _, size := range [][2]int{{80, 24}, {30, 20}} {
		s := maintenanceService(nil)
		r := inPlayers(t, s, "es", size[0], size[1])
		look := func() {
			t.Helper()
			r.leaves()
			r.keys("3")
			if r.says(changes) != r.m.inMaintenance() || r.says(waits) {
				t.Errorf("%v: Players\n%s", size, r.text())
			}
			r.keys("7")
			r.until("the settings", func() bool { return r.m.settings.loaded })
			r.toSetting("white-list")
			if r.says(waits) != r.m.inMaintenance() {
				t.Errorf("%v: Settings\n%s", size, r.text())
			}
			r.fits(size[0], size[1])
		}
		look()
		s.change(func() { s.st.Maintenance = since("") })
		r.until("maintenance", r.m.inMaintenance)
		look()
	}
}

func TestMaintenanceInTheHistory(t *testing.T) {
	t.Parallel()
	m := newModel(t.Context(), newService(), i18n.New("es"), true)
	for _, tt := range [][3]string{
		{"maintenance", "on", "ana ha cerrado el servidor por mantenimiento"},
		{"maintenance", "on: disco", "ana ha cerrado el servidor por mantenimiento: disco"},
		{"maintenance", "off", "ana ha terminado el mantenimiento"},
		{"cancel", "maintenance", "ana ha cancelado el mantenimiento"},
	} {
		if got := m.event(event(0, "ana", tt[0], tt[1])); got != tt[2] {
			t.Errorf("%q", got)
		}
	}
}
