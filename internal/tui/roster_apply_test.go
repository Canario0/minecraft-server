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
	"github.com/Canario0/minecraft-server/internal/state"
)

// applyFake is what the service does with the changes to the players.
type applyFake struct {
	plan     func([]api.PlayerChange) api.PlayersPlan // nil: all of them, without a restart
	progress []api.Progress                           // told before it waits for waits["roster apply"]
	planned  [][]api.PlayerChange
	requests []api.ApplyPlayersRequest
}

func (s *service) PlayersPlan(ctx context.Context, changes []api.PlayerChange) (api.PlayersPlan, error) {
	s.mu.Lock()
	s.applied.planned = append(s.applied.planned, changes)
	plan := api.PlayersPlan{Changes: changes}
	if s.applied.plan != nil {
		plan = s.applied.plan(changes)
	}
	s.mu.Unlock()
	return plan, s.do(ctx, "roster plan")
}

func (s *service) ApplyPlayers(ctx context.Context, r api.ApplyPlayersRequest, on func(api.Progress)) error {
	s.mu.Lock()
	s.applied.requests = append(s.applied.requests, r)
	progress := slices.Clone(s.applied.progress)
	s.mu.Unlock()
	for _, p := range progress {
		on(p)
	}
	return s.do(ctx, "roster apply")
}

func (s *service) appliedRequests() []api.ApplyPlayersRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.applied.requests)
}

func did(key string, args ...string) api.Progress { return api.Progress{Step: msg(key, args...)} }

func playersFailed(name string, why i18n.Message) i18n.Message {
	return msg("players.failed", name, i18n.Embed(why))
}

// markSome marks a level, an access that goes, and a pardon.
func (r *rig) markSome() []api.PlayerChange {
	all := []api.PlayerChange{{Name: "Marta", Action: api.Op, Level: 3}, {Name: "Luis", Action: api.WhitelistRemove}, {Name: "Pepe", Action: api.Pardon}}
	for _, c := range all {
		r.m.roster.mark(c.Name, c)
	}
	return all
}

// toApply presses the button that applies.
func (r *rig) toApply() {
	r.t.Helper()
	r.keys("home", "tab")
	r.focused(r.m.p.T("tui.updates.apply"))
	r.pass(time.Second)
	r.keys("enter")
}

// tells waits for a pop-up that says each text, however its rows are cut.
func (r *rig) tells(want ...string) {
	r.t.Helper()
	for _, text := range want {
		r.until("the pop-up says "+text, func() bool {
			if r.m.popup == nil {
				return false
			}
			s := r.m.popup.dialog.sheet(r.m)
			said := s.title
			for _, p := range slices.Concat(s.text, s.under) {
				said += "\n" + p.text
			}
			if s.list != nil {
				for _, row := range s.list.rows {
					said += "\n" + row.text
				}
			}
			return strings.Contains(said, text)
		})
	}
	r.pass(time.Second)
}

func (r *rig) agrees(label string) {
	r.t.Helper()
	n := len(r.s.appliedRequests())
	r.press(label)
	r.until("the request", func() bool { return len(r.s.appliedRequests()) == n+1 })
}

func TestApplyPlayers(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	s.waits["roster apply"] = make(chan struct{})
	s.applied.plan = func(c []api.PlayerChange) api.PlayersPlan {
		return api.PlayersPlan{Changes: c[:2], Same: []string{"Pepe"}, Warnings: []i18n.Message{msg("players.admin_still_joins", "Luis", "Luis")}}
	}
	s.applied.progress = []api.Progress{did("players.did_op", "Marta", "3"), did("players.did_whitelist_remove", "Luis")}
	r := inPlayers(t, s, "es", 80, 24)
	if r.says("Aplicar…") {
		t.Errorf("without marks it is offered to apply\n%s", r.text())
	}
	all := r.markSome()
	r.toApply()
	r.tells("Aplicar cambios", "Marta: gestión de jugadores (3); también le añade a la", "Luis: sin whitelist", "Ya está así: Pepe",
		"Luis es administrador y puede seguir entrando", "«Quitar de admin»")
	r.fits(80, 24)
	if r.says("mcsctl") || r.says("reinicia para") || r.m.popup.dialog.sheet(r.m).danger || r.m.popup.focus != 0 {
		t.Errorf("it is not a plain question\n%s", r.text())
	}
	r.press("Cancelar")
	r.marked(all...)
	if got := s.appliedRequests(); len(got) != 0 {
		t.Fatalf("Cancel applies %+v", got)
	}

	r.toApply()
	r.tells("Aplicar cambios")
	r.agrees("Aplicar")
	r.shows("Cambiando jugadores")
	got := s.appliedRequests()[0]
	if got.ID == "" || got.Restart || got.Now || !slices.Equal(got.Changes, all[:2]) {
		t.Errorf("it asks for %+v", got)
	}
	s.withRoster(func(l *api.PlayerList) {
		l.Players = slices.Clone(l.Players)
		l.Players[1].Level, l.Players[1].Listed, l.Players[2].Listed, l.Players[4].Banned = 3, true, false, false
	})
	s.change(func() { close(s.waits["roster apply"]) })
	r.tells("Marta es administrador, con el nivel 3. Luis", "ya no está en la whitelist")
	r.keys("enter")
	r.shows("Nada marcado") // and not that it was already so
	r.marked()
	if r.says("Aplicar…") {
		t.Errorf("it is offered to apply nothing\n%s", r.text())
	}
}

// With a restart it says who is playing; with a ban its button is red.
func TestWhatThrowsOutIsRed(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	r := inPlayers(t, s, "es", 80, 24)
	r.m.roster.mark("Sara", api.PlayerChange{Action: api.Ban, Reason: "roba"})
	r.toApply()
	r.tells("Sara: banear («roba»)")
	if s := r.m.popup.dialog.sheet(r.m); !s.danger || !s.buttons[1].danger || r.says("Se desconectará") {
		t.Errorf("a ban is not red, or it says who plays\n%s", r.text())
	}
	r.keys("esc")

	s.change(func() {
		s.applied.plan = func(c []api.PlayerChange) api.PlayersPlan { return api.PlayersPlan{Changes: c, Restart: true} }
	})
	r.m.roster.discard()
	r.markSome()
	r.toApply()
	r.tells("Minecraft se reinicia", "3 jugadores", "Ana, Luis, Pepe")
	r.fits(80, 24)
	if s := r.m.popup.dialog.sheet(r.m); !s.danger || !s.buttons[1].danger || !s.players {
		t.Errorf("a restart is not red\n%s", r.text())
	}
	r.agrees("Aplicar")
	if got := s.appliedRequests()[0]; !got.Restart {
		t.Errorf("it asks for %+v", got)
	}
}

func TestARestartThatAppearsIsAsked(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	s.fails["roster apply"] = api.ErrNeedsRestart
	r := inPlayers(t, s, "en", 80, 24)
	all := r.markSome()
	r.toApply()
	r.tells("Marta: admin (3)") // the question, and not that it is being looked at
	s.change(func() {
		s.applied.plan = func(c []api.PlayerChange) api.PlayersPlan { return api.PlayersPlan{Changes: c, Restart: true} }
	})
	r.agrees("Apply")
	r.tells("What it would do is no longer what was shown", "Minecraft restarts", "3 players will be disconnected")
	r.marked(all...)
	r.polled()
	if got := s.appliedRequests(); len(got) != 1 || got[0].Restart {
		t.Fatalf("a restart that nobody agreed to: %+v", got)
	}
	s.change(func() { delete(s.fails, "roster apply") })
	r.agrees("Apply")
	if got := s.appliedRequests()[1]; !got.Restart || !slices.Equal(got.Changes, all) {
		t.Errorf("it asks for %+v", got)
	}
}

// If the list changes while it is being asked, it is another question.
func TestTheListChangesWhileItIsAsked(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	r := inPlayers(t, s, "en", 80, 24)
	all := r.markSome()
	r.toApply()
	r.tells("Apply changes", "Pepe: pardon", "Marta: admin (3); it also adds them")
	read := func(change func(l *api.PlayerList)) {
		t.Helper()
		s.withRoster(change)
		n := s.called("roster")
		r.pass(r.m.t.players)
		r.until("they are read", func() bool { return s.called("roster") > n && !r.m.roster.asking })
	}
	plans := s.called("roster plan")
	read(func(l *api.PlayerList) { // who plays does not matter
		l.Players = slices.Clone(l.Players)
		l.Players[0].Online, l.Players[1].Online = false, false
	})
	r.polled()
	if s.called("roster plan") != plans || r.says("no longer") {
		t.Errorf("it is asked again for nothing\n%s", r.text())
	}
	read(func(l *api.PlayerList) {
		l.Players = slices.Clone(l.Players)
		l.Players[1].Listed, l.Players[4].Banned = true, false
	})
	r.tells("What it would do is no longer what was shown", "Luis: not in whitelist")
	if r.says("Pepe: pardon") || r.says("it also adds") {
		t.Errorf("it asks for what is already so\n%s", r.text())
	}
	r.agrees("Apply")
	if got := s.appliedRequests()[0].Changes; !slices.Equal(got, all[:2]) {
		t.Errorf("it asks for %+v", got)
	}
	r.keys("esc")

	// What a level gives depends on the whitelist.
	s = rosterService(someone())
	r = inPlayers(t, s, "en", 80, 24)
	r.m.roster.mark("Marta", api.PlayerChange{Action: api.Op, Level: 3})
	r.toApply()
	r.tells("it also adds them")
	read(func(l *api.PlayerList) { l.Whitelist = false })
	r.tells("What it would do is no longer what was shown", "Marta: admin (3)")
	if s := r.m.popup.dialog.sheet(r.m); strings.Contains(s.text[1].text, "also adds") {
		t.Errorf("it gives access to a whitelist that is off\n%s", r.text())
	}
	r.keys("esc")

	// And if nothing is left, there is nothing to ask.
	r = inPlayers(t, s, "en", 80, 24)
	r.m.roster.mark("Sara", api.PlayerChange{Action: api.Op, Level: 2})
	r.toApply()
	r.tells("Sara: game master (2)")
	read(func(l *api.PlayerList) { l.Players = slices.Clone(l.Players); l.Players[3].Level = 2 })
	r.until("it closes", func() bool { return r.m.popup == nil })
	r.shows("Already so: Sara")
}

func TestWhatFailsStaysMarked(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	s.waits["roster apply"] = make(chan struct{})
	why := "Minecraft dio el nivel 4 en vez del 3, así que se ha quitado enseguida; reinicia Minecraft e inténtalo otra vez"
	s.fails["roster apply"] = &api.Error{Code: 409, Msgs: []i18n.Message{playersFailed("Marta", msg("players.other_level", "4", "3"))}}
	r := inPlayers(t, s, "es", 80, 24)
	all := r.markSome()
	r.toApply()
	r.tells("Aplicar cambios")
	r.agrees("Aplicar")
	s.withRoster(func(l *api.PlayerList) {
		l.Players = slices.Clone(l.Players)
		l.Players[2].Listed, l.Players[4].Banned = false, false
	})
	s.change(func() { close(s.waits["roster apply"]) })
	r.tells("No se ha hecho todo", "Marta: "+why)
	r.keys("enter")
	r.shows("✗ Marta: Minecraft dio el nivel 4", "1 cambio sin aplicar: Marta: gestión de jugadores (3)")
	r.marked(all[0])
	if r.rowOf("✗ Marta") > r.rowOf("Marta  jug") {
		t.Errorf("the reason is not over the list\n%s", r.text())
	}
	r.pass(r.m.t.players)
	r.polled()
	r.shows("✗ Marta: Minecraft")
	r.send(window(30, 20)) // in little room it has its sign
	r.shows("✗ Marta: ")
	r.fits(30, 20)
	r.send(window(80, 24))

	// Until the next time that it is applied.
	held := make(chan struct{})
	s.change(func() { delete(s.fails, "roster apply"); s.waits["roster apply"] = held })
	r.pass(time.Second)
	r.toApply()
	r.tells("Aplicar cambios")
	r.agrees("Aplicar")
	r.hides("✗ Marta")
	s.change(func() {
		close(held)
		delete(s.waits, "roster apply")
		s.fails["roster apply"] = &api.Error{Code: 409, Msgs: []i18n.Message{playersFailed("Marta", msg("players.no_answer")), playersFailed("Sara", msg("players.no_answer"))}}
	})
	r.tells("Sara: el cambio")
	r.keys("enter")
	r.pass(time.Second)
	r.markSome()
	r.toApply()
	r.tells("Aplicar cambios")
	r.agrees("Aplicar")
	r.tells("No se ha hecho todo")
	r.keys("enter")
	r.shows("✗ Marta: el cambio", "✗ Sara: el cambio")
	r.send(window(40, 10)) // where they do not fit, how many
	r.shows("✗ 2 cambios")
	r.fits(40, 10)
	r.send(window(80, 24))
	r.m.roster.discard()
	r.hides("✗ Marta")
}

// What ends without being done leaves the marks, and says why.
func TestWhatIsNotDoneStaysMarked(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		err  error
		says string
	}{
		"another goes on": {api.Fail(409, "daemon.busy_backup"), "A backup is being made"},
		"another run":     {api.Fail(409, "daemon.other_run"), "That Minecraft is not the one"},
		"lost":            {api.ErrInterrupted, ""},
		"cannot be asked": {&api.Error{Code: 409, Msgs: []i18n.Message{playersFailed("Marta", msg("players.start_first"))}}, "start it from the menu of the server"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := rosterService(someone())
			s.fails["roster apply"] = tt.err
			r := inPlayers(t, s, "en", 80, 24)
			all := r.markSome()
			r.toApply()
			r.tells("Apply changes")
			r.agrees("Apply")
			r.until("it ends", func() bool { return r.m.run.over })
			r.tells("Not everything was done", tt.says)
			r.keys("enter")
			r.marked(all...)
		})
	}

	// Not even the plan can be known.
	s := rosterService(someone())
	s.fails["roster plan"] = api.Fail(400, "players.too_many", "100")
	r := inPlayers(t, s, "en", 80, 24)
	all := r.markSome()
	r.toApply()
	r.tells("At most 100 changes of players")
	if got := r.buttons(); !slices.Equal(got, []string{"Close"}) {
		t.Errorf("it offers %q", got)
	}
	r.keys("enter")
	r.marked(all...)
}

func TestCancelInTheCountdown(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	held := make(chan struct{})
	s.waits["roster apply"] = held
	s.applied.plan = func(c []api.PlayerChange) api.PlayersPlan { return api.PlayersPlan{Changes: c, Restart: true} }
	s.applied.progress = []api.Progress{did("players.did_whitelist_remove", "Luis"),
		{Warning: msg("players.not_done", i18n.Embed(playersFailed("Pepe", msg("players.no_answer"))))}}
	r := inPlayers(t, s, "en", 80, 24)
	all := r.markSome()
	r.toApply()
	r.tells("Minecraft restarts")
	r.agrees("Apply")
	id := s.appliedRequests()[0].ID
	s.withRoster(func(l *api.PlayerList) { l.Players = slices.Clone(l.Players); l.Players[2].Listed = false })
	s.change(func() {
		s.st.Operation = &api.Operation{ID: id, Name: "players", User: "ana", Since: time.Now(), Step: api.StepWarning, Until: time.Now().Add(time.Hour), Cancellable: true}
		s.st.History = []state.Event{event(0, "ana", "players", "whitelist remove Luis")}
	})
	r.shows("Changing players", "Warning the players")
	if r.says("Already so") {
		t.Errorf("what it does is said to be so already\n%s", r.text())
	}
	r.press("Cancel")
	r.until("cancelled", func() bool { return slices.Equal(s.cancelsMade(), []string{id}) })
	s.change(func() {
		s.st.Operation = nil
		s.fails["roster apply"] = api.Fail(409, "daemon.cancelled", "ana")
		close(held)
	})
	r.tells("What was done stays; the rest is still marked", "Pepe: the change has not been seen")
	r.keys("enter")
	r.shows("✗ Pepe: the change has not been seen")
	r.marked(all[0], all[2])
	if n := len(s.appliedRequests()); n != 1 {
		t.Errorf("asked %d times", n)
	}
}

func TestKickIsNow(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	s.applied.progress = []api.Progress{did("players.did_kick", "Marta")}
	r := inPlayers(t, s, "es", 80, 24)
	offers := func(name string, want bool) {
		t.Helper()
		r.menuOf(name)
		if got := slices.Contains(r.buttons(), "Expulsar…"); got != want {
			t.Errorf("%s can be kicked: %v\n%s", name, got, r.text())
		}
		r.keys("esc")
	}
	offers("Ana", true)
	offers("Luis", false)
	all := r.markSome()

	r.menuOf("Marta")
	r.press("Expulsar…")
	r.tells("Expulsar a Marta", "puede volver a entrar", "Motivo")
	if !r.m.popup.dialog.sheet(r.m).danger {
		t.Error("it is not red")
	}
	r.types("a dormir")
	r.keys("enter")
	r.shows("Se ha expulsado a Marta")
	want := api.PlayerChange{Name: "Marta", Action: api.Kick, Reason: "a dormir"}
	got := s.appliedRequests()
	if len(got) != 1 || got[0].ID == "" || got[0].Restart || !slices.Equal(got[0].Changes, []api.PlayerChange{want}) {
		t.Fatalf("it asks for %+v", got)
	}
	r.marked(all...)
	if s.called("roster plan") != 0 || r.m.popup != nil {
		t.Errorf("a kick is planned, or something is open\n%s", r.text())
	}

	// If it fails, why; and the reason is not kept as one of the marks.
	s.change(func() {
		s.applied.progress = nil
		s.fails["roster apply"] = &api.Error{Code: 409, Msgs: []i18n.Message{playersFailed("Marta", msg("players.online_unknown"))}}
	})
	r.menuOf("Marta")
	r.press("Expulsar…")
	r.tells("Expulsar a Marta")
	r.keys("enter")
	r.shows("✗ Marta: no se puede saber quién está jugando")
	r.marked(all...)
	if len(r.m.roster.failed) != 0 {
		t.Errorf("the marks failed: %+v", r.m.roster.failed)
	}

	// One at a time, and only while Minecraft runs.
	s.change(func() { s.st.Operation = &api.Operation{ID: "x", Name: "backup", Since: time.Now()} })
	r.polled()
	offers("Ana", false)
	s.change(func() { s.st.Operation, s.st.Phase = nil, "stopped" })
	r.polled()
	offers("Ana", false)
}

func TestApplyWhileSomethingElseGoesOn(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	r := inPlayers(t, s, "en", 80, 24)
	r.markSome()
	r.shows("Apply…")
	s.change(func() { s.st.Operation = &api.Operation{ID: "x", Name: "backup", Since: time.Now()} })
	r.hides("Apply…")
	r.shows("Discard…", "Add…")
	s.change(func() { s.st.Operation = nil })
	r.shows("Apply…")
}

// Stopped, there is no restart; an account that is not known has to wait for a start.
func TestApplyWithMinecraftStopped(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	s.st.Phase = "stopped"
	s.fails["roster apply"] = &api.Error{Code: 409, Msgs: []i18n.Message{playersFailed("Nuevo_1", api.First(api.ErrStartFirst))}}
	r := inPlayers(t, s, "es", 80, 24)
	r.m.roster.mark("Nuevo_1", api.PlayerChange{Action: api.Op, Level: 2})
	r.toApply()
	r.tells("Nuevo_1: comandos de juego (2)")
	if r.says("reinicia para") || r.m.popup.dialog.sheet(r.m).danger {
		t.Errorf("it speaks of a restart\n%s", r.text())
	}
	r.agrees("Aplicar")
	r.tells("Nuevo_1: ", "arranca Minecraft desde el menú del servidor")
	r.keys("enter")
	r.marked(api.PlayerChange{Name: "Nuevo_1", Action: api.Op, Level: 2})
	r.shows("✗ Nuevo_1")
}

// What the service says naming commands is said with what there is in the panel.
func TestThePanelNamesNoCommands(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		p := i18n.New(lang)
		for _, key := range []string{"players.admin_still_joins", "players.may_be_op", "players.may_be_listed", "players.may_be_pardoned", "players.start_first"} {
			m := msg(key)
			if key == "players.admin_still_joins" {
				m.Args = []string{"Luis", "Luis"}
			} else if key != "players.start_first" {
				m.Args = []string{i18n.Embed(msg("players.no_answer"))}
			}
			if text := p.M(panel(playersFailed("Luis", m))); strings.Contains(text, "mcsctl") || strings.Contains(text, "%!") {
				t.Errorf("%s: %q", lang, text)
			}
		}
	}
}

func TestPlayersInTheSummary(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	r := inPlayers(t, s, "en", 80, 24)
	r.markSome()
	r.keys("shift+tab", "1")
	r.shows("Players", "3 changes not applied")
	r.fits(80, 24)
	s.change(func() { s.st.Phase = "stopped" })
	r.shows("Players     3 changes not applied")
}

func window(w, h int) tea.WindowSizeMsg { return tea.WindowSizeMsg{Width: w, Height: h} }

// However many changes there are, each one can be read before it is agreed to, and each reason
// after it; and the question fits in the smallest window.
func TestManyChangesFit(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		for _, size := range [][2]int{{80, 24}, {30, 20}} {
			s := rosterService(someone())
			var failed, warnings []i18n.Message
			var all []api.PlayerChange
			for i := range 60 {
				name := fmt.Sprintf("player%02d", i)
				all = append(all, api.PlayerChange{Name: name, Action: api.Ban, Reason: "stole everything from the chest of player " + name})
				failed, warnings = append(failed, playersFailed(name, msg("players.no_answer"))), append(warnings, msg("players.admin_still_joins", name, name))
			}
			s.applied.plan = func(c []api.PlayerChange) api.PlayersPlan {
				return api.PlayersPlan{Changes: c, Restart: true, Warnings: warnings}
			}
			s.fails["roster apply"] = &api.Error{Code: 409, Msgs: failed}
			r := inPlayers(t, s, lang, size[0], size[1])
			for _, few := range []int{1, 3, 60} {
				r.m.roster.changes = slices.Clone(all[:few])
				r.keys("home")
				r.pass(time.Second)
				r.keys("tab", "enter")
				r.tells("player00: ")
				r.fits(size[0], size[1])
				r.shows("player00: ")
				if len(r.buttons()) != 2 {
					t.Fatalf("%s %v: %d changes do not fit\n%s", lang, size, few, r.text())
				}
				if few < 60 {
					r.keys("esc")
				}
			}
			r.keys(slices.Repeat([]string{"pgdown"}, 60)...)
			r.shows("player59: ")
			r.pass(time.Second)
			r.keys("enter") // it only goes to Cancel
			if n := len(s.appliedRequests()); n != 0 || r.m.popup.focus != 0 {
				t.Fatalf("%s %v: Enter on a change applies, %d", lang, size, n)
			}
			r.agrees(r.m.p.T("tui.update.yes"))
			r.tells("player59: ")
			r.shows("player00: ")
			r.keys(slices.Repeat([]string{"pgdown"}, 60)...)
			r.shows("player59: ")
			r.fits(size[0], size[1])
			if got := len(r.m.roster.changes); got != 60 {
				t.Errorf("%d are left marked", got)
			}
		}
	}
}
