// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/state"
)

// withRoster changes what the service has of the players.
func (s *service) withRoster(change func(l *api.PlayerList)) { s.change(func() { change(&s.roster) }) }

// Players answers what there was when it was asked, however long it is held.
func (s *service) Players(ctx context.Context) (api.PlayerList, error) {
	s.mu.Lock()
	s.calls = append(s.calls, "roster")
	l, wait, err := s.roster, s.waits["roster"], cmp.Or(s.err, s.fails["roster"])
	l.Players = slices.Clone(l.Players)
	s.mu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
			return api.PlayerList{}, ctx.Err()
		}
	}
	return l, err
}

// someone is a list in the order of the service, with somebody of each kind. Marta, who is
// an administrator, is not in the whitelist.
func someone() api.PlayerList {
	return api.PlayerList{Whitelist: true, OpLevel: 4, OnlineKnown: true, Notice: true, Players: []api.Player{
		{Name: "Ana", Online: true, Listed: true, Level: 4},
		{Name: "Marta", Online: true, Level: 2},
		{Name: "Luis", Listed: true, Level: 1},
		{Name: "Sara", Listed: true},
		{Name: "Pepe", Banned: true, BanReason: "griefing"},
	}}
}

func rosterService(l api.PlayerList) *service {
	s := newService()
	s.roster = l
	return s
}

// inPlayers opens the tab of the players, and waits for them.
func inPlayers(t *testing.T, s *service, lang string, w, h int) *rig {
	t.Helper()
	r := newRig(t, s, lang, w, h)
	r.until("a status", r.m.online)
	r.keys("3")
	r.until("the players", func() bool { return r.m.screen == playersTab && r.m.roster.loaded })
	return r
}

// inside are the rows of the frame that have something, without its sides.
func (r *rig) inside() (rows []string) {
	for _, row := range strings.Split(r.text(), "\n") {
		if row = strings.TrimSpace(row); strings.HasPrefix(row, "│") {
			if row = strings.TrimRight(strings.Trim(row, "│"), " "); row != "" {
				rows = append(rows, row[1:])
			}
		}
	}
	return rows
}

func (r *rig) hasInside(want ...string) {
	r.t.Helper()
	if got := r.inside(); !slices.Equal(got, want) {
		r.t.Errorf("it has\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestPlayersTab(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string][]string{
		"en": {
			"Whitelist on: only who is in it, and the administrators, can join",
			"▸ Ana    playing  whitelist   administrator · owner (4)",
			"  Marta  playing  not listed  administrator · game master (2)",
			"  Luis            whitelist   administrator · moderator (1)",
			"  Sara            whitelist",
			"  Pepe                        banned · \"griefing\"",
			"These levels are Minecraft's. A permissions mod or plugin may change what",
			"they allow",
			"Nothing marked: Enter opens the actions of a person",
			"  Add…",
		},
		"es": {
			"Whitelist puesta: solo entra quien está en ella o es administrador",
			"▸ Ana    jugando  whitelist      admin · todo (4)",
			"  Marta  jugando  sin whitelist  admin · comandos de juego (2)",
			"  Luis            whitelist      admin · moderador (1)",
			"  Sara            whitelist",
			"  Pepe                           baneado · «griefing»",
			"Estos niveles son los de Minecraft. Un mod o plugin de permisos puede",
			"cambiar lo que permiten",
			"Nada marcado: Enter abre las acciones de una persona",
			"  Añadir…",
		},
	} {
		r := inPlayers(t, rosterService(someone()), lang, 80, 24)
		r.hasInside(want...)
		r.fits(80, 24)
		title := map[string]string{"en": "┌─ Players ─", "es": "┌─ Jugadores ─"}[lang]
		r.shows(title)

		// Space is for the buttons: on a person it does nothing.
		before := r.text()
		r.done(func() { r.keys("space") })
		if r.m.popup != nil || r.text() != before {
			t.Errorf("%s: Space does something\n%s", lang, r.text())
		}

		// Where the columns do not fit, each row still says what they are.
		r.send(tea.WindowSizeMsg{Width: 40, Height: 24})
		r.fits(40, 24)
		r.shows(map[string]string{"en": "  Pepe  banned · \"griefing\"", "es": "  Pepe  baneado · «griefing»"}[lang])
	}

	// Without colours too, the focus is seen.
	r := inPlayers(t, rosterService(someone()), "en", 80, 24)
	r.send(tea.ColorProfileMsg{Profile: colorprofile.ASCII})
	r.shows("▸[Ana]   playing  whitelist")
}

func TestTheLongestRowFits(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string][]string{
		"en": {
			"Whitelist on: only who is in it, and the administrators, can join",
			"▸ Longest_Name_016  playing  not listed  administrator · game master (2)",
			"  Luis                       whitelist   administrator · moderator (1)",
			"Nothing marked: Enter opens the actions of a person",
			"  Add…",
		},
		"es": {
			"Whitelist puesta: solo entra quien está en ella o es administrador",
			"▸ Longest_Name_016  jugando  sin whitelist  admin · comandos de juego (2)",
			"  Luis                       whitelist      admin · moderador (1)",
			"Nada marcado: Enter abre las acciones de una persona",
			"  Añadir…",
		},
	} {
		r := inPlayers(t, rosterService(api.PlayerList{Whitelist: true, OnlineKnown: true, OpLevel: 4, Players: []api.Player{
			{Name: "Longest_Name_016", Online: true, Level: 2}, {Name: "Luis", Level: 1, Listed: true},
		}}), lang, 80, 24)
		r.hasInside(want...)
		r.fits(80, 24)
	}
}

func TestPlayersWithTheWhitelistOff(t *testing.T) {
	t.Parallel()
	l := someone()
	l.Whitelist, l.Notice = false, false
	l.Players = append(l.Players, api.Player{Name: "Jorge"})
	for lang, want := range map[string][]string{
		"en": {
			"Whitelist off: anybody who is not banned can join",
			"▸ Ana    playing  administrator · owner (4)",
			"  Marta  playing  administrator · game master (2)",
			"  Luis            administrator · moderator (1)",
			"  Pepe            banned · \"griefing\"",
			"  Sara            known",
			"  Jorge           known",
			"Nothing marked: Enter opens the actions of a person",
			"  Add…",
		},
		"es": {
			"Whitelist quitada: puede entrar cualquiera que no esté baneado",
			"▸ Ana    jugando  admin · todo (4)",
			"  Marta  jugando  admin · comandos de juego (2)",
			"  Luis            admin · moderador (1)",
			"  Pepe            baneado · «griefing»",
			"  Sara            conocido",
			"  Jorge           conocido",
			"Nada marcado: Enter abre las acciones de una persona",
			"  Añadir…",
		},
	} {
		r := inPlayers(t, rosterService(l), lang, 80, 24)
		r.hasInside(want...)
		r.fits(80, 24)
		r.keys("end") // the focus goes as they are shown, not as they came
		if r.m.roster.focus != "Jorge" {
			t.Errorf("%s: the last is %q", lang, r.m.roster.focus)
		}
		dimmed := r.m.look.dim.Render("x")
		dimmed = dimmed[:strings.Index(dimmed, "x")]
		for _, row := range strings.Split(r.raw(), "\n") {
			if strings.Contains(ansi.Strip(row), "  Sara ") && !strings.Contains(row, dimmed) {
				t.Errorf("%s: Sara is not dimmed: %q", lang, row)
			}
		}
	}
}

// What is not known is said, over what is.
func TestPlayersCannotBeRead(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string]struct{ old, busy, problem, properties, online, none string }{
		"en": {"The service", "Busy", "! Cannot read /srv/ops.json", "How the whitelist is cannot be known", "! It cannot be known who is playing now", "Nobody is in any list"},
		"es": {"El servicio", "Busy", "! No se puede leer /srv/ops.json", "No se sabe cómo está la whitelist", "! No se puede saber quién está jugando ahora", "No hay nadie en ninguna lista"},
	} {
		// It never could be read: why, and no list.
		s := rosterService(someone())
		s.fails["roster"] = api.Fail(404, "api.old_service")
		r := newRig(t, s, lang, 80, 24)
		r.until("a status", r.m.online)
		r.keys("3")
		r.shows("✗ " + want.old)
		if r.says("Ana") || r.says(want.none) || strings.Contains(r.inside()[0], "hitelist") {
			t.Errorf("%s: it shows a list\n%s", lang, r.text())
		}
		// It is asked again after a while, and then there is one.
		s.change(func() { delete(s.fails, "roster") })
		r.pass(r.m.t.players)
		r.shows("Ana")
		r.hides(want.old)
		// It cannot be read now: what there was stays, with why.
		s.change(func() { s.fails["roster"] = fmt.Errorf("busy") })
		r.pass(r.m.t.players)
		r.shows("✗ "+want.busy, "Ana")
		r.fits(80, 24)

		// A file cannot be read: it is said over the list, and not that there is nobody.
		l := api.PlayerList{Whitelist: true, OnlineKnown: true, Problems: []i18n.Message{msg("players.unreadable", "/srv/ops.json", "permission denied")}}
		s = rosterService(l)
		r = inPlayers(t, s, lang, 80, 24)
		r.shows(want.problem)
		if r.says(want.none) {
			t.Errorf("%s: it says that there is nobody\n%s", lang, r.text())
		}
		s.withRoster(func(l *api.PlayerList) { l.Players = []api.Player{{Name: "Luis", Listed: true}} })
		r.pass(r.m.t.players)
		r.shows("▸ Luis")
		if r.rowOf(want.problem) > r.rowOf("▸ Luis") {
			t.Errorf("%s: the problem is under the list\n%s", lang, r.text())
		}
		// Also in little room.
		r.send(tea.WindowSizeMsg{Width: 30, Height: 20})
		r.shows(want.problem, "▸ Luis")
		r.fits(30, 20)

		l.Problems = nil
		inPlayers(t, rosterService(l), lang, 80, 24).shows(want.none)

		l = someone()
		l.Whitelist, l.OnlineKnown = false, false
		l.Problems = []i18n.Message{msg("instance.unreadable", "/srv/server.properties", "permission denied")}
		r = inPlayers(t, rosterService(l), lang, 80, 24)
		r.shows(want.properties, "/srv/server.properties", want.online, "Luis            whitelist")
	}
}

// In little room nothing of what is not known goes without a sign, and the list only takes
// the rows that it needs.
func TestWhatIsNotKnownInLittleRoom(t *testing.T) {
	t.Parallel()
	crowd := make([]api.Player, 60)
	for i := range crowd {
		crowd[i] = api.Player{Name: fmt.Sprintf("player%02d", i), Listed: true}
	}
	files := []string{"whitelist.json", "ops.json", "banned-players.json"}
	for lang, want := range map[string]struct{ whitelist, one, many, online, none string }{
		"en": {"Whitelist on", "! Cannot read", "! 3 files cannot be read", "! It cannot be known", "Nobody"},
		"es": {"Whitelist puesta", "! No se puede leer", "! 3 ficheros ilegibles", "! No se puede saber", "No hay nadie"},
	} {
		for _, size := range [][2]int{{30, 20}, {40, 10}} {
			for _, problems := range []int{1, 3} {
				for _, people := range []int{0, 1, 60} {
					l := api.PlayerList{Whitelist: true, Enforced: true, Players: crowd[:people]}
					for _, f := range files[:problems] {
						l.Problems = append(l.Problems, msg("players.unreadable", "/var/lib/mcsctl/minecraft/"+f, "permission denied"))
					}
					where := fmt.Sprintf("%s %v, %d problems, %d people", lang, size, problems, people)
					r := inPlayers(t, rosterService(l), lang, size[0], size[1])
					r.fits(size[0], size[1])
					problem := map[int]string{1: want.one, 3: want.many}[problems]
					for _, sign := range []string{problem, want.online, want.whitelist} {
						if !r.says(sign) {
							t.Errorf("%s: no %q\n%s", where, sign, r.text())
						}
					}
					if people > 0 && !r.says("▸ player00") || r.says(want.none) {
						t.Errorf("%s: the people are not as they are\n%s", where, r.text())
					}
				}
			}
		}
	}

	l := api.PlayerList{Whitelist: true, Enforced: true, OnlineKnown: true, Players: crowd[:1],
		Problems: []i18n.Message{msg("players.unreadable", "/srv/ops.json", "permission denied")}}
	r := inPlayers(t, rosterService(l), "es", 40, 10)
	r.hasInside(
		"! No se puede leer /srv/ops.json, a…",
		"Whitelist puesta y obligatoria: solo",
		"entra quien está en ella o es",
		"administrador. Al cambiarla, Minecr…",
		"▸ player00  whitelist",
		"  Añadir…")
	l.Players = crowd // what is cut of the whitelist has its sign too
	r = inPlayers(t, rosterService(l), "es", 40, 10)
	r.hasInside(
		"! No se puede leer /srv/ops.json, a…",
		"Whitelist puesta y obligatoria: sol…",
		"▸ player00  whitelist",
		"  player01  whitelist",
		"↓ hay más abajo",
		"  Añadir…")
}

// An answer that comes after a later question, or after the server is deleted, is of nothing
// that is shown.
func TestLateAnswersOfThePlayers(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	r := inPlayers(t, s, "en", 80, 24)
	// late opens the tab with its answer held, and lets it go after then.
	late := func(then func()) {
		t.Helper()
		held, n := make(chan struct{}), s.called("roster")
		s.change(func() { s.waits["roster"] = held })
		r.done(func() {
			r.keys("1", "3")
			r.until("it is asked", func() bool { return s.called("roster") > n })
			s.change(func() { delete(s.waits, "roster") })
			then()
			close(held)
		})
	}
	late(func() {
		s.withRoster(func(l *api.PlayerList) { l.Players = []api.Player{{Name: "Eva", Online: true}} })
		r.keys("1", "3")
		r.shows("Eva")
	})
	if !r.says("Eva") || r.says("Ana") {
		t.Errorf("the first answer took the place of the second\n%s", r.text())
	}
	late(func() {
		held := r.m.roster.gen
		s.change(func() { s.st.Setup, s.fails["roster"] = api.SetupNew, fmt.Errorf("no server") })
		r.shows("✗ No server")
		r.hides("Eva")
		for r.m.roster.gen < held { // if the questions were counted anew, up to the one held
			r.keys("1", "3")
			r.until("it is answered", func() bool { return !r.m.roster.asking })
		}
	})
	if !r.says("✗ No server") || r.says("Eva") {
		t.Errorf("the players of a server that was deleted are shown\n%s", r.text())
	}
}

func TestLevelsNotice(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string]string{
		"en": "These levels are Minecraft's. A permissions mod or plugin may change what they allow",
		"es": "Estos niveles son los de Minecraft. Un mod o plugin de permisos puede cambiar lo que permiten",
	} {
		for _, notice := range []bool{true, false} {
			l := someone()
			l.Notice = notice
			r := inPlayers(t, rosterService(l), lang, 80, 24)
			if r.says(want) != notice {
				t.Errorf("%s: with Notice %v\n%s", lang, notice, r.text())
			}
		}
		l := someone()
		l.Players = l.Players[3:] // no administrator, and so no level
		if r := inPlayers(t, rosterService(l), lang, 80, 24); r.says(want) {
			t.Errorf("%s: it speaks of levels, and there are none\n%s", lang, r.text())
		}
	}
}

func TestFocusFollowsThePerson(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	r := inPlayers(t, s, "en", 80, 24)
	read := func(change func(l *api.PlayerList)) {
		t.Helper()
		s.withRoster(change)
		n := s.called("roster")
		r.pass(r.m.t.players)
		r.until("they are read again", func() bool { return s.called("roster") > n && !r.m.roster.asking })
	}
	r.keys("down", "down")
	r.shows("▸ Luis")
	read(func(l *api.PlayerList) { // others leave, and the name is written otherwise
		l.Players = []api.Player{{Name: "luis", Listed: true, Level: 1}, {Name: "Sara", Listed: true}}
	})
	r.shows("▸ luis")
	read(func(l *api.PlayerList) { // others come before
		l.Players = append([]api.Player{{Name: "Eva", Online: true}, {Name: "Iris", Online: true}}, l.Players...)
	})
	r.shows("▸ luis", "  Eva")
	r.keys("up")
	r.shows("▸ Iris")
	read(func(l *api.PlayerList) { l.Players = slices.Delete(l.Players, 1, 2) }) // Iris is not there any more
	r.shows("▸ luis")                                                            // who takes the place
	r.keys("end")
	read(func(l *api.PlayerList) { l.Players = l.Players[:2] })
	r.shows("▸ luis") // the last
	read(func(l *api.PlayerList) { l.Players = nil })
	r.keys("down", "end")
	r.shows("Nobody is in any list")

	// The mouse and the keys, in a list that does not fit.
	read(func(l *api.PlayerList) {
		for i := range 60 {
			l.Players = append(l.Players, api.Player{Name: fmt.Sprintf("player%02d", i), Listed: true})
		}
	})
	click := func(name string) { // the focus, and the actions
		t.Helper()
		r.click(name)
		r.opened(name)
		if got := r.m.popup.dialog; got != (playerMenu{name}) {
			t.Errorf("a click on %s opens %+v", name, got)
		}
		r.keys("esc")
		r.shows("▸ " + name)
	}
	click("player05")
	for _, tt := range [][2]string{{"end", "player59"}, {"up", "player58"}, {"home", "player00"}, {"up", "player00"}, {"down", "player01"}} {
		r.keys(tt[0])
		r.shows("▸ " + tt[1])
	}
	r.keys("pgdown")
	if r.m.roster.focus <= "player05" || !r.says("▸ "+r.m.roster.focus) {
		t.Errorf("a page down it is on %s\n%s", r.m.roster.focus, r.text())
	}
	r.keys("pgup")
	r.shows("▸ player01")
	r.keys("end") // scrolled, a click is on who is seen there
	click("player50")
	r.keys("home", "down", "shift+tab")
	if !r.m.tabbing || r.m.chosen != playersTab {
		t.Error("Shift+Tab does not go to the tabs")
	}
	r.keys("tab")
	r.shows("▸ player01")
}

// They are read on opening the tab, when the status has something new, and from time to
// time; only while they are seen.
func TestWhenPlayersAreRead(t *testing.T) {
	t.Parallel()
	s := rosterService(someone())
	r := newRig(t, s, "en", 80, 24)
	r.until("a status", r.m.online)
	reads := func(want int, why string) {
		t.Helper()
		r.until(fmt.Sprintf("%d reads: %s", want, why), func() bool { return s.called("roster") >= want && !r.m.roster.asking })
		r.polled()
		r.polled()
		if n := s.called("roster"); n != want {
			t.Fatalf("%s: read %d times, want %d", why, n, want)
		}
	}
	r.pass(time.Minute)
	reads(0, "not seen")
	r.keys("3")
	reads(1, "opened")
	s.change(func() { s.st.History = []state.Event{event(0, "ana", "whitelist", "")} })
	reads(2, "something was done")
	r.pass(r.m.t.players)
	reads(3, "a while later")
	r.keys("1")
	r.pass(time.Minute)
	reads(3, "not seen any more")
	r.keys("3")
	reads(4, "opened again")
	r.shows("Ana")
	s.change(func() { // the server was deleted: nobody of it is shown any more
		s.st.Setup, s.fails["roster"] = api.SetupNew, fmt.Errorf("no server")
	})
	r.shows("✗ No server")
	r.hides("Ana")
}

// Every tab can be seen, chosen and clicked, with seven of them.
func TestSevenTabsFit(t *testing.T) {
	t.Parallel()
	all := []screen{summary, console, playersTab, modsTab, backupsTab, updatesTab, settingsTab}
	for _, lang := range []string{"en", "es"} {
		for _, size := range [][2]int{{80, 24}, {30, 20}} {
			r := newRig(t, newService(), lang, size[0], size[1])
			r.until("a status", r.m.online)
			tabs := func() (all []zone) {
				for _, z := range r.m.page().zones { // only those that are seen in full
					if z.y == 0 && z.do >= openSummary && z.do <= openSettings {
						all = append(all, z)
					}
				}
				return all
			}
			first := tabs()
			for i, tab := range all {
				r.keys("shift+tab", fmt.Sprint(i+1))
				if r.m.screen != tab {
					t.Fatalf("%s %v: %d opens %v, want %v", lang, size, i+1, r.m.screen, tab)
				}
				now := tabs()
				if len(now) != len(all) {
					t.Fatalf("%s %v: in %v only %d tabs are seen\n%s", lang, size, tab, len(now), r.text())
				}
				for j, z := range now {
					if z.do != openSummary+action(all[j]) || z.x0 != first[j].x0 || z.x1() != first[j].x1() {
						t.Errorf("%s %v: in %v the tab %d has moved: %+v, it was %+v", lang, size, tab, j, z, first[j])
					}
				}
				if !strings.Contains(strings.Split(r.text(), "\n")[0], "▾") {
					t.Errorf("%s %v: the state of the server is not seen\n%s", lang, size, r.text())
				}
				r.fits(size[0], size[1])

				for _, x := range []int{now[i].x0, now[i].x1() - 1} {
					r.keys("shift+tab", map[bool]string{true: "2", false: "1"}[tab == summary])
					r.down(x, 0)
					r.up(x, 0)
					if r.m.screen != tab {
						t.Errorf("%s %v: a click at %d opens %v, want %v", lang, size, x, r.m.screen, tab)
					}
				}

				r.keys("shift+tab", "1")
				for range i {
					r.keys("right")
				}
				if i > 0 && !strings.Contains(strings.Split(r.text(), "\n")[0], fmt.Sprintf("[%d", i+1)) {
					t.Errorf("%s %v: the tab chosen is not seen\n%s", lang, size, r.text())
				}
				r.keys("enter")
				if r.m.screen != tab {
					t.Errorf("%s %v: the arrows and Enter open %v, want %v", lang, size, r.m.screen, tab)
				}
				r.pass(time.Second) // Enter is not held down any more
			}
		}
	}
}

// Two accounts with one name are two rows, each with the focus alone and its menu. What is
// marked is for the name, once, from either: Minecraft decides whom it reaches.
func TestTwoRowsWithAName(t *testing.T) {
	t.Parallel()
	const now, former = "069a79f4-44e9-4726-a5be-fca90e38aaf5", "853c80ef-3c37-49fd-aa49-938b674adae6"
	for _, lang := range []string{"en", "es"} {
		s := rosterService(api.PlayerList{Whitelist: true, OpLevel: 4, OnlineKnown: true, Players: []api.Player{
			{Name: "Notch", UUID: now, Listed: true},
			{Name: "Notch", UUID: former, Level: 4},
			{Name: "Sara", UUID: "3", Listed: true},
		}})
		r := inPlayers(t, s, lang, 80, 24)
		r.shows("Mojang 069a…", "Mojang 853c…")
		r.keys("home")
		for _, focus := range []string{now, former, "Sara"} {
			if r.m.roster.focus != focus || strings.Count(r.text(), "▸ ") != 1 {
				t.Errorf("%s: the focus is on %q, want %q\n%s", lang, r.m.roster.focus, focus, r.text())
			}
			r.keys("down")
		}
		remove := api.PlayerChange{Name: "Notch", Action: api.WhitelistRemove}
		deop := api.PlayerChange{Name: "Notch", Action: api.Deop}
		r.chooses(now, r.m.p.T("tui.players.remove"))
		r.marked(remove)
		r.chooses(former, r.m.p.T("tui.players.deop"))
		r.marked(remove, deop)
		r.chooses(former, r.m.p.T("tui.players.undo_whitelist_remove"))
		r.chooses(now, r.m.p.T("tui.players.undo_deop"))
		r.marked()

		// Once done it is not marked, although the other account keeps its level.
		r.chooses(former, r.m.p.T("tui.players.deop"))
		r.toApply()
		r.tells(r.m.p.T("tui.players.apply_title"))
		r.agrees(r.m.p.T("tui.update.yes"))
		r.until("it is done", func() bool { return len(r.m.roster.changes) == 0 })
		r.pass(time.Second)
		if r.m.popup != nil {
			r.keys("esc")
		}

		// The other row goes, and the mark stays.
		r.chooses(former, r.m.p.T("tui.players.deop"))
		s.withRoster(func(l *api.PlayerList) { l.Players = l.Players[1:] })
		r.pass(r.m.t.players)
		r.until("the list is read", func() bool { return len(r.m.roster.list.Players) == 2 && !r.m.roster.asking })
		r.marked(deop)
		r.menuOf("Notch")
	}
}

// Beside the account of Mojang with the same name, an offline one has its own marks.
func TestMojangRowBesideTheOffline(t *testing.T) {
	t.Parallel()
	const mojang = "069a79f4-44e9-4726-a5be-fca90e38aaf5"
	offline := roster.OfflineUUID("Notch")
	r := inPlayers(t, rosterService(api.PlayerList{Whitelist: true, OpLevel: 4, OnlineKnown: true, Offline: true, Players: []api.Player{
		{Name: "Notch", UUID: offline, Listed: true},
		{Name: "Notch", UUID: mojang, Listed: true},
	}}), "en", 80, 24)
	r.chooses(offline, "Remove from whitelist")
	r.chooses(mojang, "Remove from whitelist")
	r.marked(api.PlayerChange{Name: "Notch", Action: api.WhitelistRemove, Offline: true}, api.PlayerChange{Name: "Notch", Action: api.WhitelistRemove})
	r.chooses(mojang, r.m.p.T("tui.players.undo_whitelist_remove"))
	r.marked(api.PlayerChange{Name: "Notch", Action: api.WhitelistRemove, Offline: true})
}

// In a server without accounts, who Minecraft took for somebody of Mojang can be marked as
// offline, in the lists where they are; and somebody new can be added so.
func TestMarkAsOffline(t *testing.T) {
	t.Parallel()
	const mojang = "069a79f4-44e9-4726-a5be-fca90e38aaf5"
	s := rosterService(api.PlayerList{Whitelist: true, OpLevel: 4, OnlineKnown: true, Offline: true, Players: []api.Player{
		{Name: "notch", UUID: mojang, Listed: true, Level: 3},
	}})
	r := inPlayers(t, s, "en", 80, 24)
	r.shows("Mojang  administrator")
	r.menuOf("notch")
	r.shows("If they play without one")
	r.press("Mark as offline")
	r.press("Mark")
	r.shows("A player name has 3 to 16 letters")
	r.types("Other")
	r.press("Mark")
	r.shows("Only the capitals of notch can change")
	r.keys("backspace", "backspace", "backspace", "backspace", "backspace")
	r.types("Notch")
	r.press("Mark")
	r.marked(api.PlayerChange{Name: "Notch", Action: api.WhitelistAdd, Offline: true}, api.PlayerChange{Name: "Notch", Action: api.Op, Level: 3, Offline: true})
	r.shows("[offline]")
	r.shows("Notch: whitelist (offline)")
	r.chooses("notch", "Do not mark as offline")
	r.marked()

	// What was marked before is for the offline account too.
	r.chooses("notch", "Change level…", "Mark")
	r.menuOf("notch")
	r.press("Mark as offline")
	r.types("Notch")
	r.press("Mark")
	r.marked(api.PlayerChange{Name: "Notch", Action: api.WhitelistAdd, Offline: true}, api.PlayerChange{Name: "Notch", Action: api.Op, Level: 4, Offline: true})

	r.done(r.m.roster.discard)
	r.click("Add…")
	r.types("Zoe")
	r.press("Add as offline")
	r.marked(api.PlayerChange{Name: "Zoe", Action: api.WhitelistAdd, Offline: true})
	r.shows("Zoe  ")
	r.menuOf(roster.OfflineUUID("Zoe"))
	r.press("Do not add")
	r.marked()
}

// Enter adds who will be able to join: the offline account only where there are such.
func TestEnterAddsWhoCanJoin(t *testing.T) {
	t.Parallel()
	for _, offline := range []bool{true, false} {
		r := inPlayers(t, rosterService(api.PlayerList{Whitelist: true, OpLevel: 4, OnlineKnown: true, Offline: offline}), "en", 80, 24)
		r.click("Add…")
		r.types("Zoe")
		r.pass(time.Second)
		r.keys("enter")
		r.marked(api.PlayerChange{Name: "Zoe", Action: api.WhitelistAdd, Offline: offline})
	}
}

// Marked by name, somebody may turn out to be an offline account, and is the same person.
func TestMarkOfWhoIsOffline(t *testing.T) {
	t.Parallel()
	s := rosterService(api.PlayerList{Whitelist: true, OpLevel: 4, OnlineKnown: true, Offline: true})
	r := inPlayers(t, s, "en", 80, 24)
	r.click("Add…")
	r.types("Zoe")
	r.press("Add")
	r.marked(api.PlayerChange{Name: "Zoe", Action: api.WhitelistAdd})
	zoe := api.Player{Name: "Zoe", UUID: roster.OfflineUUID("Zoe"), Listed: true}
	list := func(all ...api.Player) {
		s.withRoster(func(l *api.PlayerList) { l.Players = all })
		n := s.called("roster")
		r.pass(r.m.t.players)
		r.until("the list is read", func() bool { return s.called("roster") > n && !r.m.roster.asking })
	}
	list(zoe)
	r.marked()

	r.chooses(roster.OfflineUUID("Zoe"), "Ban…", "Mark")
	want := api.PlayerChange{Name: "Zoe", Action: api.Ban, Offline: true}
	r.marked(want)
	list() // somebody else takes them out
	r.marked(want)
	r.menuOf(roster.OfflineUUID("Zoe"))
	r.shows("Zoe", "Do not ban")
}

// To know that nobody plays does not take the focus from the button: somebody who joins does.
func TestNobodyLeavesKeepsTheFocus(t *testing.T) {
	t.Parallel()
	r := inPlayers(t, rosterService(api.PlayerList{Whitelist: true}), "en", 80, 24)
	known := func(now *api.Players) (known string) {
		r.done(func() {
			r.m.players.answered, r.m.players.last, r.m.players.at = true, now, r.m.now()
			_, known = r.m.whoLeaves()
		})
		return known
	}
	unknown := known(nil)
	if nobody := known(&api.Players{Names: []string{}}); nobody != unknown {
		t.Errorf("%q, and nobody: %q", unknown, nobody)
	}
	if ana := known(&api.Players{Online: 1, Names: []string{"Ana"}}); ana == unknown {
		t.Error("Ana joined and nothing changes")
	}
}
