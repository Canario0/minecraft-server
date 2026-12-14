package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

func dangerous(s *service) int { return s.called("stop") + s.called("restart") + s.called("kill") }

// Somebody who believes that the console is open writes on the summary.
func TestTypingOnTheSummary(t *testing.T) {
	words := []string{"say hello", "stay", "system", "sys", "ry", "restart everybody", "fy", "sorry", "yes", "ssy"}
	for _, overdue := range []bool{false, true} {
		for name, pace := range map[string]time.Duration{"machine": 0, "fast": 80 * time.Millisecond, "human": 300 * time.Millisecond} {
			for _, word := range words {
				s := newService()
				if s.st.StopOverdue = overdue; overdue {
					s.st.Phase = "stopping"
				}
				r := newRig(t, s, "en", 80, 24)
				r.until("there is a status", func() bool { return r.m.known })
				for _, c := range word {
					r.keys(string(c))
					r.pass(pace)
				}
				r.idle(5 * time.Millisecond)
				if dangerous(s) != 0 {
					t.Errorf("%q at %s speed, overdue %v: %v", word, name, overdue, s.all())
				}
				r.pass(time.Minute)
				for _, open := range []string{"", "s", "f"} {
					if open != "" {
						r.keys("esc", open)
						r.pass(time.Minute)
					}
					before := r.m.ask
					r.send(tea.PasteMsg{Content: word + "\ny\n"})
					if r.m.ask != before {
						t.Errorf("pasting %q changes the question", word)
					}
				}
				r.idle(5 * time.Millisecond)
				if dangerous(s) != 0 {
					t.Errorf("pasting %q: %v", word, s.all())
				}
			}
		}
	}
}

// Who holds y after the key of a question does not confirm it.
func TestHeldYes(t *testing.T) {
	for _, key := range []string{"s", "r", "f"} {
		s := newService()
		if key == "f" {
			s.st.Phase, s.st.StopOverdue = "stopping", true
		}
		r := newRig(t, s, "en", 80, 24)
		r.until("there is a status", func() bool { return r.m.known })
		r.keys(key)
		r.pass(150 * time.Millisecond)
		r.keys("y")
		r.pass(500 * time.Millisecond)
		for range 100 { // 3 s
			r.keys("y")
			r.pass(30 * time.Millisecond)
		}
		r.idle(5 * time.Millisecond)
		if dangerous(s) != 0 {
			t.Fatalf("%s: holding y confirms: %v", key, s.all())
		}
		r.pass(time.Second)
		r.keys("y")
		r.until("one y after a pause confirms", func() bool { return dangerous(s) == 1 })
	}
}

// Any key that is not an answer takes the question away, and does nothing else.
func TestOtherKeysCloseTheQuestion(t *testing.T) {
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.shows("Ana, Luis, Pepe")
	for _, key := range []string{"n", "esc", "enter", "space", "a", "r", "q", "f", "m", "1", "2", "x", "up"} {
		r.keys("s")
		r.shows("Stop Minecraft?")
		r.pass(time.Minute)
		r.keys(key)
		if r.m.ask != nil || r.quit || r.m.screen != summary || !r.m.mouse {
			t.Errorf("%s: question %v, quit %v, screen %v, mouse %v", key, r.m.ask, r.quit, r.m.screen, r.m.mouse)
			r.m.ask, r.quit, r.m.screen, r.m.mouse = nil, false, summary, true
		}
	}
	r.idle(5 * time.Millisecond)
	if dangerous(s) != 0 {
		t.Errorf("%v", s.all())
	}
}

// asking is a model of a size that asks something, without a service behind.
func asking(t *testing.T, lang string, kind action, players *api.Players, w, h int) *model {
	t.Helper()
	s := newService()
	m := newModel(t.Context(), s, i18n.New(lang), true)
	clock := time.Now()
	m.now = func() time.Time { return clock }
	m.update(tea.WindowSizeMsg{Width: w, Height: h})
	st := s.st
	if kind == askForce {
		st.Phase, st.StopOverdue = "stopping", true
	}
	m.update(statusMsg{st: st})
	st.Players, st.PlayersAsked = players, true
	m.update(playersMsg{since: st.Since, st: st})
	m.do(kind)
	if m.ask == nil {
		t.Fatal("it does not ask")
	}
	clock = clock.Add(5 * time.Second)
	return m
}

func TestWhatIsClickedIsWhatIsSeen(t *testing.T) {
	titles := map[action]string{askStop: "tui.stop.title", askRestart: "tui.restart.title", askForce: "tui.force.title"}
	drawn, small := 0, 0
	for _, lang := range []string{"en", "es"} {
		p := i18n.New(lang)
		for kind, title := range titles {
			for w := 16; w <= 100; w += 1 + w/45*6 {
				for h := 5; h <= 26; h++ {
					where := fmt.Sprintf("%s %s %dx%d", lang, title, w, h)
					m := asking(t, lang, kind, &api.Players{Online: 3, Max: 20}, w, h)
					page := m.page()
					rows := strings.Split(ansi.Strip(strings.Join(page.rows, "\n")), "\n")
					if len(rows) > h {
						t.Fatalf("%s: %d rows", where, len(rows))
					}
					texts := map[action]string{openSummary: "1 " + p.T("tui.summary"), openConsole: "2 " + p.T("tui.console")}
					for _, h := range m.answers() {
						texts[h.do] = h.key + " " + h.label
					}
					seen := map[action]bool{}
					for _, z := range page.zones {
						seen[z.do] = true
						if z.y >= len(rows) || strings.TrimSpace(ansi.Cut(rows[z.y], z.x0, z.x1())) != texts[z.do] {
							t.Fatalf("%s: %q is not at %+v\n%s", where, texts[z.do], z, strings.Join(rows, "\n"))
						}
					}
					// Both answers and what is asked, or none.
					all := strings.Join(rows, "\n")
					if seen[yes] != seen[no] || seen[yes] != strings.Contains(all, strings.Fields(p.T(title))[0]) {
						t.Fatalf("%s: yes %v, no %v\n%s", where, seen[yes], seen[no], all)
					}
					if seen[yes] {
						drawn++
						info := strings.Fields(p.T(strings.Replace(title, ".title", ".info", 1)))
						if !strings.Contains(all, info[len(info)-1]) {
							t.Fatalf("%s: a part of the question is missing\n%s", where, all)
						}
					} else {
						small++
						m.update(press("y"))
						if len(m.ops) != 0 {
							t.Fatalf("%s: y confirms what is not seen\n%s", where, all)
						}
					}
					for y, row := range rows {
						before, _, ok := strings.Cut(row, texts[no])
						if !ok {
							continue
						}
						for _, x := range []int{0, 2, width(texts[no]) - 1} {
							m := asking(t, lang, kind, nil, w, h)
							m.update(tea.MouseClickMsg{X: width(before) + x, Y: y, Button: tea.MouseLeft})
							m.update(tea.MouseReleaseMsg{X: width(before) + x, Y: y, Button: tea.MouseLeft})
							if len(m.ops) != 0 {
								t.Fatalf("%s: a click on cancel confirms\n%s", where, all)
							}
						}
					}
					if w >= 40 && h >= 12 && !seen[yes] {
						t.Fatalf("%s: it should fit\n%s", where, all)
					}
				}
			}
		}
	}
	if drawn == 0 || small == 0 {
		t.Errorf("%d drawn, %d too small", drawn, small)
	}
}

// A question is about the Minecraft that there was.
func TestQuestionClosesIfMinecraftChanges(t *testing.T) {
	for _, key := range []string{"s", "r"} {
		for name, change := range map[string]func(*service){
			"another run":   func(s *service) { s.st.Since = time.Now() },
			"another phase": func(s *service) { s.st.Phase, s.st.Since = "starting", time.Now() },
			"stopped":       func(s *service) { s.st.Phase, s.st.Since = "stopped", time.Now() },
		} {
			s := newService()
			r := newRig(t, s, "en", 80, 24)
			r.shows("Ana, Luis, Pepe")
			r.keys(key)
			r.shows("Minecraft?")
			s.change(func() { change(s) })
			r.until(name+": closes", func() bool { return r.m.ask == nil })
			r.shows("nothing has been done")
			r.pass(time.Minute)
			r.keys("y")
			r.idle(5 * time.Millisecond)
			if dangerous(s) != 0 {
				t.Errorf("%s: %v", name, s.all())
			}
		}
	}
}

// The count of before is not the one of now.
func TestOldPlayersAreUnknown(t *testing.T) {
	const unknown = "It is not known whether anybody is connected"
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.shows("Ana, Luis, Pepe")
	r.keys("2")
	r.pass(time.Hour)
	s.change(func() { s.fails["players"] = api.ErrInterrupted })
	r.keys("esc", "s")
	if !r.says(unknown) {
		t.Errorf("on returning\n%s", r.text())
	}
	r.until("asks", func() bool { return s.called("players") == 2 })
	r.idle(10 * time.Millisecond)
	if !r.says(unknown) {
		t.Errorf("after failing\n%s", r.text())
	}
	r.keys("esc")
	r.shows("last seen: Ana")
	s.change(func() { delete(s.fails, "players") })
	r.pass(10 * time.Second)
	r.shows("3 of 20")
	s.change(func() { s.fails["players"] = api.ErrInterrupted })
	r.pass(10 * time.Second)
	r.until("asks again", func() bool { return s.called("players") == 4 })
	r.idle(10 * time.Millisecond)
	r.keys("s")
	if !r.says(unknown) {
		t.Errorf("a request fails while looking\n%s", r.text())
	}
}
