// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

// menuOf opens the actions of name.
func (r *rig) menuOf(name string) {
	r.t.Helper()
	r.keys("home")
	for range r.m.roster.rows(r.m) {
		if r.m.roster.focus != name {
			r.keys("down")
		}
	}
	if r.m.roster.focus != name {
		r.t.Fatalf("no row of %s\n%s", name, r.text())
	}
	r.pass(time.Second) // an Enter after a pop-up is not one held down
	r.keys("enter")
	r.until("the actions of "+name, func() bool { return r.m.popup != nil && r.m.popup.dialog == playerMenu{name} })
}

// chooses presses each one of the labels, from the actions of name.
func (r *rig) chooses(name string, labels ...string) {
	r.t.Helper()
	r.menuOf(name)
	for _, label := range labels {
		r.press(label)
	}
	r.until("it closes", func() bool { return r.m.popup == nil })
}

func (r *rig) marked(want ...api.PlayerChange) {
	r.t.Helper()
	if got := r.m.roster.changes; !slices.Equal(got, want) {
		r.t.Errorf("marked %+v, want %+v", got, want)
	}
}

// onlyRead fails if anything but questions about the players was asked of the service.
func (r *rig) onlyRead(s *service) {
	r.t.Helper()
	for _, call := range []string{"roster plan", "roster apply"} {
		if n := s.called(call); n > 0 {
			r.t.Errorf("%q was called %d times", call, n)
		}
	}
}

func TestMarkLevels(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string]struct{ mod, all, gone, title, build, stop, notice, op, now, access string }{
		"en": {"[moderator (1)]", "[owner (4)]", "[no longer op]", "Level of Sara", "Build in the protected area", "Also /stop", "These levels are Minecraft's", "owner (4) that of /op", "moderator (1) now", "It also adds them"},
		"es": {"[moderador (1)]", "[todo (4)]", "[ya no es admin]", "Nivel de Sara", "Construir en la zona protegida", "Además /stop", "Estos niveles son los de Minecraft", "todo (4) el de /op", "moderador (1) ahora", "También le añade"},
	} {
		s := rosterService(someone())
		r := inPlayers(t, s, lang, 80, 24)
		text := r.m.p.T
		says := func(text string) { // whatever there is between its words
			t.Helper()
			if !strings.Contains(strings.Join(strings.Fields(strings.NewReplacer("│", "", "›", "").Replace(r.text())), " "), text) {
				t.Errorf("%s: no %q\n%s", lang, text, r.text())
			}
		}
		op := func(name string, level int) api.PlayerChange {
			return api.PlayerChange{Name: name, Action: api.Op, Level: level}
		}

		// It begins on the level that /op gives, and says what the one with the focus allows.
		r.menuOf("Sara")
		r.press(text("tui.players.op"))
		r.opened(want.title, want.stop)
		says(want.op)
		says(want.notice)
		if r.says(want.access) { // she has it already
			t.Errorf("%s: it gives her access\n%s", lang, r.text())
		}
		r.keys("up", "up", "up")
		r.shows(want.build)
		r.hides(want.stop)
		r.keys("enter")
		r.shows(want.mod)
		r.marked(op("Sara", 1))

		// Another level takes its place.
		r.chooses("Sara", text("tui.players.level"), text("tui.players.mark"))
		r.shows(want.all)
		r.hides(want.mod)
		r.marked(op("Sara", 4))

		// The level that they have is no change; and the end of it takes the place of a level.
		r.menuOf("Luis")
		r.press(text("tui.players.level"))
		r.opened(want.title[:5])
		says(want.now)
		r.keys("up", "up", "enter")
		r.marked(op("Sara", 4), op("Luis", 2))
		r.chooses("Luis", text("tui.players.deop"))
		r.shows(want.gone)
		r.marked(op("Sara", 4), api.PlayerChange{Name: "Luis", Action: api.Deop})
		r.menuOf("Luis")
		r.press(text("tui.players.level"))
		r.opened(want.title[:5])
		says(want.now)
		r.keys("up", "up", "up", "enter")
		r.marked(op("Sara", 4))
		r.chooses("Sara", text("tui.players.undo_op"))
		r.marked()

		// Who is not in the whitelist gets in with it.
		s.withRoster(func(l *api.PlayerList) {
			l.Notice, l.OpLevel, l.Players = false, 2, append(l.Players, api.Player{Name: "Jorge", Online: true})
		})
		r.pass(r.m.t.players)
		r.shows("Jorge")
		r.menuOf("Jorge")
		r.press(text("tui.players.op"))
		r.opened(want.access)
		if r.m.popupItem() != 1 || r.says(want.notice) {
			t.Errorf("%s: it begins on %d, or it has the notice\n%s", lang, r.m.popupItem(), r.text())
		}
		r.keys("esc")
		r.marked()
		r.onlyRead(s)
	}
}

func TestMarkAccessAndBan(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	r := inPlayers(t, s, "es", 80, 24)
	mark := func(name, action string, level int) api.PlayerChange {
		return api.PlayerChange{Name: name, Action: action, Level: level}
	}
	r.chooses("Marta", "Añadir a la whitelist")
	r.shows("[whitelist]", "1 cambio sin aplicar: Marta: whitelist")
	r.chooses("Luis", "Quitar de la whitelist")
	r.shows("[sin whitelist]", "2 cambios sin aplicar:")
	r.chooses("Pepe", "Perdonar")
	r.shows("[perdonar]")
	r.marked(mark("Marta", api.WhitelistAdd, 0), mark("Luis", api.WhitelistRemove, 0), mark("Pepe", api.Pardon, 0))
	r.chooses("Marta", "No añadir")
	r.chooses("Pepe", "Dejar baneado")
	r.marked(mark("Luis", api.WhitelistRemove, 0))

	// A level gives access too, so what takes it away goes after it.
	r.menuOf("Luis")
	r.press("Cambiar nivel…")
	r.opened("Nivel de Luis")
	r.keys("up", "enter")
	r.shows("[gestión de jugadores (3)] [sin whitelist]")
	r.marked(mark("Luis", api.Op, 3), mark("Luis", api.WhitelistRemove, 0))
	if got := r.m.roster.after(r.m.roster.person("luis")); got.Listed || got.Level != 3 {
		t.Errorf("Luis will be %+v", got)
	}

	// A ban takes the place of all of them, and only it can be taken out.
	r.menuOf("Luis")
	r.press("Banear…")
	r.opened("Banear a Luis", "Motivo")
	r.types("roba")
	r.keys("enter")
	r.shows("[banear]", "Luis: banear («roba»)")
	r.marked(api.PlayerChange{Name: "Luis", Action: api.Ban, Reason: "roba"})
	r.menuOf("Luis")
	if got := r.buttons(); !slices.Equal(got, []string{"Cerrar", "No banear"}) {
		t.Errorf("with a ban marked: %q", got)
	}
	r.press("No banear")
	r.marked()

	// What is already so takes the mark out, however the name is written.
	roster := &r.m.roster
	for _, c := range []api.PlayerChange{mark("", api.WhitelistAdd, 0), mark("", api.Op, 1), mark("", api.Pardon, 0)} {
		roster.changes = []api.PlayerChange{mark("Luis", api.WhitelistRemove, 0), mark("Luis", api.Deop, 0), mark("Luis", api.Ban, 0)}
		roster.mark("LUIS", c)
		if len(roster.changes) != 2 || slices.ContainsFunc(roster.changes, func(o api.PlayerChange) bool { return kindOf(o.Action) == kindOf(c.Action) }) {
			t.Errorf("after %s: %+v", c.Action, roster.changes)
		}
	}
	r.onlyRead(s)
}

func TestMenuOnlyOffersWhatMakesSense(t *testing.T) {
	t.Parallel()
	const add, remove, op, level, deop, ban, pardon = "Add to whitelist", "Remove from whitelist", "Make administrator…", "Change level…", "Take op away", "Ban…", "Pardon"
	for _, tt := range []struct {
		p       api.Player
		on, off []string
	}{
		{api.Player{}, []string{add, op, ban}, []string{op, ban}},
		{api.Player{Listed: true}, []string{remove, op, ban}, []string{op, ban}},
		{api.Player{Level: 2}, []string{add, level, deop, ban}, []string{level, deop, ban}},
		{api.Player{Level: 2, Listed: true}, []string{remove, level, deop, ban}, []string{level, deop, ban}},
		{api.Player{Banned: true}, []string{pardon}, []string{pardon}},
		{api.Player{Banned: true, Listed: true}, []string{remove, pardon}, []string{pardon}},
		{api.Player{Banned: true, Level: 4}, []string{deop, pardon}, []string{deop, pardon}},
	} {
		for _, online := range []bool{false, true} {
			for _, on := range []bool{true, false} {
				p := tt.p
				p.Name, p.Online = "Eva", online
				s := rosterService(api.PlayerList{Whitelist: on, OpLevel: 4, OnlineKnown: true, Players: []api.Player{p}})
				r := inPlayers(t, s, "en", 80, 24)
				r.menuOf("Eva")
				want := append([]string{"Close"}, map[bool][]string{true: tt.on, false: tt.off}[on]...)
				if got := r.buttons(); !slices.Equal(got, want) {
					t.Errorf("whitelist %v, %+v: %q, want %q", on, p, got, want)
				}
				r.onlyRead(s)
			}
		}
	}

	// With the whitelist turned off, access that was marked can be taken out.
	s := rosterService(someone())
	r := inPlayers(t, s, "en", 80, 24)
	r.chooses("Marta", add)
	s.withRoster(func(l *api.PlayerList) { l.Whitelist = false })
	r.pass(r.m.t.players)
	r.shows("Whitelist off", "[whitelist]")
	r.chooses("Marta", "Do not add")
	r.marked()

	// All that is known is said whole, though the row is cut; and nothing is offered for a
	// name that no command can have.
	reason := strings.TrimSpace(strings.Repeat("griefing ", 10))
	s = rosterService(api.PlayerList{Whitelist: true, OnlineKnown: true, Players: []api.Player{{Name: "Pepe", Banned: true, BanReason: reason}, {Name: "odd name", Listed: true}}})
	for _, size := range [][2]int{{80, 24}, {30, 20}} {
		r = inPlayers(t, s, "en", size[0], size[1])
		if r.says(reason) {
			t.Fatalf("the row is not cut\n%s", r.text())
		}
		r.menuOf("Pepe")
		r.shows(reason)
		r.fits(size[0], size[1])
		r.keys("esc")
		r.menuOf("odd name")
		if got := r.buttons(); !slices.Equal(got, []string{"Close"}) {
			t.Errorf("for a name that is not valid: %q", got)
		}
	}
}

func TestAddPlayer(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	s.known = []string{"Lucas", "Luis", "Lucia", "bad name"}
	r := inPlayers(t, s, "es", 80, 24)
	r.keys("tab")
	r.focused("Añadir…")
	r.keys("enter")
	r.opened("Añadir a alguien", "Lucas", "Lucia", "Marta")
	for _, name := range []string{"bad name", "Sara"} { // she is in the whitelist
		if slices.Contains((addPlayer{}).names(r.m, ""), name) {
			t.Errorf("%s is offered", name)
		}
	}
	r.types("lu")
	r.until("only those", func() bool { return slices.Equal((addPlayer{}).names(r.m, "lu"), []string{"Lucas", "Lucia"}) })
	r.hides("bad name")
	r.keys("enter")
	r.shows("Un nombre de jugador tiene de 3 a 16")
	r.marked()
	r.keys("down")
	r.pass(time.Second)
	r.keys("enter")
	r.until("the focus on Lucas", func() bool { return r.m.roster.focus == "Lucas" && r.m.popup == nil })
	r.shows("Lucas", "[whitelist]")
	r.marked(api.PlayerChange{Name: "Lucas", Action: api.WhitelistAdd})

	// The name is written as it is known. Of who is in it already, the actions open.
	add := func() {
		t.Helper()
		r.keys("tab", "tab")
		r.focused("Añadir…")
		r.pass(time.Second)
		r.keys("enter")
	}
	add()
	r.opened("Añadir a alguien")
	r.types("LUCIA")
	r.keys("enter")
	r.until("the focus on Lucia", func() bool { return r.m.roster.focus == "Lucia" && r.m.popup == nil })
	r.shows("Lucia")
	add()
	r.opened("Añadir a alguien")
	r.types("sara")
	r.keys("enter")
	r.until("the actions", func() bool { return r.m.popup != nil && r.m.popup.dialog == playerMenu{"Sara"} })
	r.keys("esc")
	r.marked(api.PlayerChange{Name: "Lucas", Action: api.WhitelistAdd}, api.PlayerChange{Name: "Lucia", Action: api.WhitelistAdd})

	// With the whitelist off it is to act on a name, which has a row while something is marked.
	s = rosterService(someone())
	s.withRoster(func(l *api.PlayerList) { l.Whitelist = false })
	r = inPlayers(t, s, "es", 80, 24)
	r.keys("tab", "enter")
	r.opened("La whitelist está quitada")
	r.types("Nuevo_1")
	r.keys("enter")
	r.opened("No está en ninguna lista")
	if got := r.buttons(); !slices.Equal(got, []string{"Cerrar", "Hacer administrador…", "Banear…"}) {
		t.Errorf("it offers %q", got)
	}
	r.press("Banear…")
	r.opened("Banear a Nuevo_1")
	r.keys("enter")
	r.until("the focus on Nuevo_1", func() bool { return r.m.roster.focus == "Nuevo_1" && r.m.popup == nil })
	r.shows("Nuevo_1", "[banear]")
	r.chooses("Nuevo_1", "No banear")
	r.hides("Nuevo_1")
	r.marked()
	r.onlyRead(s)
}

// Somebody else changes the players while there are marks: what is done goes and is said, the
// rest stays, and nothing falls on another person.
func TestMarksFollowTheLists(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	r := inPlayers(t, s, "es", 80, 24)
	r.chooses("Marta", "Añadir a la whitelist")
	r.chooses("Sara", "Quitar de la whitelist")
	r.chooses("Luis", "Quitar de admin")
	r.menuOf("Luis")
	r.press("Banear…")
	r.opened("Banear a Luis")
	s.withRoster(func(l *api.PlayerList) { // Marta is in, Luis has gone, and Eva takes his place
		l.Players = []api.Player{{Name: "Ana", Listed: true, Level: 4}, {Name: "marta", Listed: true, Level: 2}, {Name: "Eva", Listed: true}, {Name: "Sara", Listed: true}}
	})
	n := s.called("roster")
	r.pass(r.m.t.players)
	r.until("they are read", func() bool { return s.called("roster") > n && !r.m.roster.asking })
	r.marked(api.PlayerChange{Name: "Sara", Action: api.WhitelistRemove})
	r.pass(time.Second)
	r.keys("enter")
	r.shows("▸ Luis", "[banear]")
	r.marked(api.PlayerChange{Name: "Sara", Action: api.WhitelistRemove}, api.PlayerChange{Name: "Luis", Action: api.Ban})

	s.withRoster(func(l *api.PlayerList) { l.Players = append(l.Players, api.Player{Name: "Luis", Banned: true}) })
	r.pass(r.m.t.players)
	r.shows("1 cambio sin aplicar: Sara: sin whitelist · ! Ya está así: Luis")
	r.marked(api.PlayerChange{Name: "Sara", Action: api.WhitelistRemove})

	// A file that cannot be read does not say that it is done.
	s.withRoster(func(l *api.PlayerList) {
		l.Players = slices.DeleteFunc(l.Players, func(p api.Player) bool { return p.Name == "Sara" })
		l.Problems = []i18n.Message{msg("players.unreadable", "/srv/whitelist.json", "permission denied")}
	})
	r.pass(r.m.t.players)
	r.shows("/srv/whitelist.json")
	r.marked(api.PlayerChange{Name: "Sara", Action: api.WhitelistRemove})

	// Of another server, or without one, nothing stays marked.
	s.change(func() { s.st.Loader = "another" })
	r.until("the marks go", func() bool { return len(r.m.roster.changes) == 0 && r.m.roster.loaded })
	r.chooses("Ana", "Quitar de admin")
	r.menuOf("Ana")
	s.change(func() { s.st.Setup = api.SetupNew })
	r.until("the marks go, and the actions close", func() bool { return len(r.m.roster.changes) == 0 && r.m.popup == nil })
	r.onlyRead(s)
}

func TestReasonIsOneLine(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	r := inPlayers(t, s, "en", 80, 24)
	r.menuOf("Luis")
	r.press("Ban…")
	r.opened("Ban Luis")
	paste := func(text string) {
		r.keys("ctrl+a")
		r.send(tea.PasteMsg{Content: text})
	}
	paste(strings.Repeat("é", 101))
	r.keys("enter")
	r.shows("at most 100 characters")
	r.marked()
	r.keys("ctrl+a", "backspace")
	r.types(strings.Repeat("x", 101))
	r.keys("enter")
	r.shows("at most 100 characters")
	r.marked()
	for _, bad := range []string{"\a", "\u202e", "\n"} {
		r.m.popup.input.SetValue("a" + bad + "b") // however it got there
		if strings.Contains(r.m.popup.input.Value(), bad) {
			r.m.popup.refused = ""
			r.keys("enter")
			r.shows("at most 100 characters")
		}
		r.marked()
	}
	paste("steals\nand \x1b[31mlies\a")
	r.shows("Characters that a reason cannot have were left out")
	r.keys("enter")
	r.marked(api.PlayerChange{Name: "Luis", Action: api.Ban, Reason: "steals and lies"})

	r.menuOf("Sara")
	r.press("Ban…")
	r.opened("Ban Sara")
	paste("  " + strings.Repeat("é", 100) + " ")
	r.keys("enter")
	r.until("it is marked", func() bool { return len(r.m.roster.changes) == 2 })
	if got := r.m.roster.changes[1].Reason; got != strings.Repeat("é", 100) {
		t.Errorf("the reason is %q", got)
	}
	r.onlyRead(s)
}

func TestLeavingWithMarksOfBoth(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.roster = someone()
	r := inPlayers(t, s, "en", 80, 24)
	r.chooses("Marta", "Add to whitelist")
	r.keys("shift+tab", "4")
	r.until("the mods", func() bool { return r.m.mods.loaded })
	r.keys("space")
	r.shows("1 change not applied: disable Lithium")

	r.keys("ctrl+c")
	r.opened("Leave without applying?", "1 change to players is not applied", "Marta: whitelist", "1 change to mods is not applied", "disable Lithium")
	r.fits(80, 24)
	r.press("Cancel")
	if r.quit || len(r.m.mods.changes) != 1 || len(r.m.roster.changes) != 1 {
		t.Fatal("staying loses something")
	}

	// Each tab discards its own.
	r.keys("tab", "right")
	r.focused("Discard…")
	r.pass(time.Second)
	r.keys("enter")
	r.opened("Discard the changes?", "disable Lithium")
	if r.says("Marta") {
		t.Errorf("the tab of the mods discards the players\n%s", r.text())
	}
	r.press("Discard")
	r.shows("Nothing marked")
	r.marked(api.PlayerChange{Name: "Marta", Action: api.WhitelistAdd})

	r.pass(time.Second)
	r.keys("ctrl+c")
	r.opened("Leave without applying?", "Marta: whitelist")
	r.press("Cancel")
	r.keys("shift+tab", "shift+tab", "3")
	r.until("the players", func() bool { return r.m.screen == playersTab && r.m.roster.loaded })
	r.keys("tab")
	r.focused("Discard…")
	r.pass(time.Second)
	r.keys("enter")
	r.opened("Discard the changes?", "Marta: whitelist")
	r.press("Discard")
	r.marked()

	r.chooses("Marta", "Add to whitelist")
	r.keys("ctrl+c")
	r.press("Leave without them") // asked once
	r.until("it leaves", func() bool { return r.quit })
	r.onlyRead(s)
}

func TestNothingMovesWhenMarking(t *testing.T) {
	t.Parallel()
	crowd := someone()
	for i := range 40 {
		crowd.Players = append(crowd.Players, api.Player{Name: fmt.Sprintf("player%02d", i), Listed: true})
	}
	for _, list := range []api.PlayerList{someone(), crowd} {
		for _, lang := range []string{"en", "es"} {
			for _, size := range [][2]int{{80, 24}, {30, 20}, {640, 90}} {
				r := inPlayers(t, rosterService(list), lang, size[0], size[1])
				where := fmt.Sprintf("%s %v, %d people", lang, size, len(list.Players))
				// skeleton is where the frame, the tabs and each person are.
				skeleton := func() (rows []string) {
					all := strings.Split(r.text(), "\n")
					for _, row := range all[:len(all)-1] {
						name := ""
						if _, in, ok := strings.Cut(row, "│"); ok {
							for _, p := range list.Players {
								if strings.HasPrefix(strings.TrimLeft(in, " ▸"), p.Name+" ") {
									name = p.Name
								}
							}
						}
						if !strings.Contains(row, "│") {
							name = row
						}
						rows = append(rows, name)
					}
					return rows
				}
				before := skeleton()
				roster := &r.m.roster
				for _, c := range []api.PlayerChange{{Action: api.WhitelistRemove}, {Action: api.Op, Level: 3}, {Action: api.Ban, Reason: "griefing"}} {
					roster.mark("Ana", c)
					if now := skeleton(); !slices.Equal(now, before) {
						t.Errorf("%s: %s moves something\n%s", where, c.Action, r.text())
					}
					r.fits(size[0], size[1])
				}
				for _, p := range []string{"Marta", "Luis", "Sara"} {
					roster.mark(p, api.PlayerChange{Action: api.Ban})
				}
				roster.dropped = []string{"Pepe"}
				roster.focus = "Ana"
				if now := skeleton(); !slices.Equal(now, before) {
					t.Errorf("%s: many marks move something\n%s", where, r.text())
				}
				if !r.says(map[string]string{"en": "[ban]", "es": "[banear]"}[lang]) {
					t.Errorf("%s: the mark is not seen\n%s", where, r.text())
				}
				r.fits(size[0], size[1])
			}
		}
	}
}

// A click acts on who was pressed, not on who is there when it is released.
func TestClickOnARowThatMoves(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	r := inPlayers(t, s, "en", 80, 24)
	x, y := r.find("Luis")
	r.down(x, y)
	s.withRoster(func(l *api.PlayerList) {
		l.Players = slices.Insert(l.Players, 0, api.Player{Name: "Eva", Listed: true})
	})
	r.pass(r.m.t.players)
	r.shows("Eva")
	r.up(x, y)
	if r.m.popup != nil {
		t.Errorf("it opens %+v", r.m.popup.dialog)
	}
}
