// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// plan is a dialog that has nothing to do with the server.
type plan struct {
	title, text string
	menu        bool
	labels      []string
	pressed     []string
	closes      bool
}

func (p *plan) next(*model) dialog {
	if p.title == "" {
		return nil
	}
	return p
}

func (p *plan) sheet(*model) sheet {
	s := sheet{id: "plan", title: p.title, menu: p.menu, text: []para{{text: p.text}, {}, {text: "It can be left out.", spare: true}, {}}}
	for i, l := range p.labels {
		s.buttons = append(s.buttons, button{label: l, danger: i > 0, press: func(m *model) tea.Cmd {
			p.pressed = append(p.pressed, l)
			if p.closes {
				m.close()
			}
			return nil
		}})
	}
	return s
}

func planned(t *testing.T, w, h int) (*rig, *plan) {
	t.Helper()
	s := newService()
	s.say(numbered(0, 100)...)
	r := newRigOn(t, s, "en", w, h, console)
	r.until("the log", func() bool { return len(r.m.console.log.lines) == 100 && r.m.online() })
	p := &plan{title: "Delete the backup?", text: "It is the only one.", labels: []string{"Keep it", "Delete"}}
	r.run(r.m.open(p))
	return r, p
}

func (p *plan) wants(t *testing.T, when string, want ...string) {
	t.Helper()
	if got := strings.Join(p.pressed, ","); got != strings.Join(want, ",") {
		t.Errorf("%s: pressed %q, want %q", when, got, want)
	}
	p.pressed = nil
}

func TestPopupKeys(t *testing.T) {
	t.Parallel()
	r, p := planned(t, 80, 24)
	for _, tt := range []struct{ keys, want string }{
		// None goes round: one too many from the first is never the last, which is the
		// dangerous one, nor the other way.
		{"", "Keep it"}, {"right", "Delete"}, {"right right", "Delete"}, {"left", "Keep it"}, {"tab", "Delete"},
		{"tab tab tab", "Delete"}, {"shift+tab", "Keep it"}, {"down", "Delete"}, {"down down", "Delete"}, {"up", "Keep it"},
		{"down up", "Keep it"}, {"tab shift+tab", "Keep it"}, {"right right left", "Keep it"},
		{"right x", "Keep it"}, {"x tab", "Keep it"}, {"x right", "Delete"}, // whoever writes is not choosing
	} {
		r.run(r.m.open(p))
		r.pass(time.Second)
		r.keys(strings.Fields(tt.keys)...)
		r.pass(time.Second)
		r.keys("enter")
		p.wants(t, tt.keys, tt.want)
	}
	for _, key := range []string{"d", "D", "k", "y", "Y", "s", "1", "2", "q", "pgup", "end", "ctrl+f", "ctrl+l", "ctrl+c", "ctrl+s", "shift+up"} { // it is modal: Ctrl+C too
		r.pass(time.Second)
		r.keys(key)
		if len(p.pressed) != 0 || r.m.popup == nil || r.m.console.filtering || r.m.console.filtered() || !r.m.mouse || !r.m.console.log.live || r.m.console.input.Value() != "" || r.quit || r.m.left {
			t.Fatalf("%s does something: %q\n%s", key, p.pressed, r.text())
		}
	}
	r.keys("ctrl+t") // the mouse, as on every screen
	if r.m.mouse || r.m.popup == nil {
		t.Error("Ctrl+T does not free the mouse in a pop-up")
	}
	r.keys("ctrl+t")
	r.keys("esc")
	if r.m.popup != nil || len(p.pressed) != 0 {
		t.Error("Esc does not close it, or does more")
	}
	// Enter closes it, and is still held down; or it goes away by itself when somebody is
	// going to press Enter. What is written under it is not sent.
	r.types("list")
	for name, closes := range map[string]func(){
		"by Enter":  func() { r.pass(time.Second); r.keys("enter") },
		"by itself": func() { p.title = ""; r.send(tea.KeyPressMsg{}) },
		"by time": func() {
			r.m.popup.dialog = told{title: "Done", text: "All"}
			r.m.expired(popupMsg{r.m.popup, r.m.popup.turn})
		},
	} {
		p.title, p.closes = "Delete it?", true
		r.run(r.m.open(p))
		closes()
		if r.m.popup != nil {
			t.Fatalf("%s: it is open", name)
		}
		r.done(func() { // that nothing is sent
			for range 100 {
				r.keys("enter")
				r.pass(33 * time.Millisecond)
			}
		})
		if got := r.s.sent(); len(got) != 0 {
			t.Errorf("%s: it sends %q", name, got)
		}
		r.pass(time.Second)
	}
	r.keys("enter")
	r.until("a new Enter sends", func() bool { return len(r.s.sent()) == 1 })
}

// Enter counts only after a pause, whatever there was before it.
func TestPopupIgnoresHeldKeys(t *testing.T) {
	t.Parallel()
	for _, first := range []time.Duration{0, 250 * time.Millisecond, 650 * time.Millisecond} {
		for _, every := range []time.Duration{time.Millisecond, 33 * time.Millisecond, 500 * time.Millisecond} {
			r, p := planned(t, 80, 24)
			r.keys("right")
			r.pass(first)
			for range 50 {
				r.keys("enter")
				r.pass(every)
			}
			p.wants(t, fmt.Sprintf("held from %v, each %v", first, every))
			if !r.says("Too soon") {
				t.Errorf("it does not say why\n%s", r.text())
			}
			r.pass(time.Second)
			if r.says("Too soon") {
				t.Errorf("it goes on saying it\n%s", r.text())
			}
			r.keys("enter")
			p.wants(t, "after a pause", "Delete")
		}
	}
	// Another question in the same place is a new one, for the keyboard and for the mouse.
	r, p := planned(t, 80, 24)
	r.keys("right")
	r.pass(time.Second)
	x, y := r.find("  Delete  ")
	r.down(x, y)
	p.title = "Delete all the backups?"
	r.send(tea.KeyPressMsg{Code: tea.KeyF5})
	r.up(x, y)
	r.keys("enter")
	p.wants(t, "another question")
	r.pass(time.Second)
	r.keys("enter")
	p.wants(t, "the focus goes back", "Keep it")
}

// A paste without the marks of one is like typing very fast, and Tab and Enter are in it.
func TestPastingOverAPopup(t *testing.T) {
	t.Parallel()
	texts := []string{"delete\ty\n", "\ty\n\n", "\t\n", "a\t\t\t\n\n\n", "say Restart\n", "\n\n\t\n"}
	for _, pace := range []time.Duration{0, time.Millisecond, 80 * time.Millisecond} {
		for _, text := range texts {
			for _, wait := range []time.Duration{0, time.Minute} {
				r, p := planned(t, 80, 24)
				r.pass(wait)
				if pace > 0 {
					r.send(tea.PasteMsg{Content: text})
				}
				for i, c := range text {
					switch c {
					case '\n':
						r.keys("enter")
					case '\t':
						r.keys("tab")
					default:
						r.keys(string(c))
					}
					if pace > 0 || i == 0 {
						r.pass(pace)
					}
				}
				for _, b := range p.pressed { // the first Enter after a minute is for what has the focus
					if b != "Keep it" {
						t.Errorf("%q each %v after %v presses %q", text, pace, wait, b)
					}
				}
				if v := r.m.console.input.Value(); v != "" {
					t.Errorf("%q gets to the command line", v)
				}
			}
		}
	}
}

// popupSizes are the edges, and a fixed sample of the sizes from 16×4 to 100×26. With
// MCSCTL_LONG_TESTS=1 they are all those of a grid over the same sizes instead of the sample.
func popupSizes() (sizes [][2]int) {
	for _, w := range []int{0, 1, minWidth - 1, minWidth} {
		for _, h := range []int{0, 1, minHeight - 1, minHeight, 24} {
			sizes = append(sizes, [2]int{w, h})
		}
	}
	for _, h := range []int{0, 1, minHeight - 1, 24} {
		sizes = append(sizes, [2]int{80, h})
	}
	if longTests() {
		for w := 16; w <= 100; w += 1 + w/30*9 {
			for h := 4; h <= 26; h += 1 + h/9*3 {
				sizes = append(sizes, [2]int{w, h})
			}
		}
		return sizes
	}
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 6 {
		sizes = append(sizes, [2]int{16 + rnd.IntN(85), 4 + rnd.IntN(23)})
	}
	return sizes
}

// In each cell of many sizes: what is seen is what is pressed, and there are all the
// buttons or none.
func TestPopupSizes(t *testing.T) {
	t.Parallel()
	var drawn, small atomic.Int64
	t.Run("sizes", func(t *testing.T) {
		for _, menu := range []bool{false, true} {
			for _, size := range popupSizes() {
				w, h := size[0], size[1]
				t.Run(fmt.Sprintf("menu %v %dx%d", menu, w, h), func(t *testing.T) {
					t.Parallel()
					if popupAt(t, menu, w, h) {
						drawn.Add(1)
					} else {
						small.Add(1)
					}
				})
			}
		}
	})
	enough := int64(15) // drawn
	if longTests() {
		enough = 50
	}
	if drawn.Load() < enough || small.Load() < 20 {
		t.Errorf("%d drawn, %d too small", drawn.Load(), small.Load())
	}
}

// popupAt clicks in a pop-up of that size and says whether it is seen. It clicks every
// cell of the rows with buttons, and of all the rows in the sizes of 8 rows or less; with
// MCSCTL_LONG_TESTS=1, also in one width of each three.
func popupAt(t *testing.T, menu bool, w, h int) (seen bool) {
	t.Helper()
	everyRow := h <= 8 || longTests() && w%3 == 0
	where := fmt.Sprintf("menu %v %dx%d", menu, w, h)
	p := &plan{title: "Delete it?", text: "It is the only one.", labels: []string{"Keep it", "Delete"}, menu: menu}
	m := newModel(t.Context(), newService(), i18n.New("en"), true)
	clock := time.Now()
	m.now = func() time.Time { return clock }
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
	m.open(p)
	clock = clock.Add(time.Minute)
	all := ansi.Strip(m.View().Content)
	rows := strings.Split(all, "\n")
	if all == "" {
		rows = nil // none, in a terminal without rows
	}
	if len(rows) > h {
		t.Fatalf("%s: %d rows", where, len(rows))
	}
	seen = strings.Contains(all, "Keep it")
	if seen != strings.Contains(all, "Delete it?") || seen != strings.Contains(all, "one.") || seen != (strings.Count(all, "Delete") == 2) {
		t.Fatalf("%s: a part is missing\n%s", where, all)
	}
	if !seen && (w >= 24 && h >= 8 || w >= minWidth && h >= 12) {
		t.Fatalf("%s: it should fit\n%s", where, all)
	}
	for y := range h {
		if !everyRow && !slices.ContainsFunc(p.labels, func(l string) bool { return y < len(rows) && strings.Contains(rows[y], "  "+l+"  ") }) {
			continue
		}
		for x := range w {
			m.open(p)
			clock = clock.Add(time.Minute)
			want := ""
			if y < len(rows) {
				for _, l := range p.labels {
					if before, _, ok := strings.Cut(rows[y], "  "+l+"  "); ok && !strings.Contains(rows[y], "it?") {
						x0, x1 := width(before), width(before)+width(l)+4
						if menu { // to the same distance from the border
							left := before[strings.LastIndex(before, "│"):]
							inside, _, _ := strings.Cut(rows[y][len(before):], "│")
							x1 = x0 + width(inside) - width(left) + 1
						}
						if x >= x0 && x < x1 {
							want = l
						}
					}
				}
			}
			for _, enter := range []string{"Enter accept", "Enter open"} { // in the bar: the key that presses the focus
				if before, _, ok := strings.Cut(rows[min(y, len(rows)-1)], enter); ok && y < len(rows) && x >= width(before) && x < width(before)+width(enter) {
					want = p.labels[0]
				}
			}
			m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
			m.Update(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
			if got := strings.Join(p.pressed, ","); got != want {
				t.Fatalf("%s: a click on %d,%d presses %q, want %q\n%s", where, x, y, got, want, all)
			}
			p.pressed = nil
		}
	}
	m.open(p)
	clock = clock.Add(time.Minute)
	m.Update(press("right"))
	clock = clock.Add(time.Minute)
	m.Update(press("enter"))
	if pressed := len(p.pressed) == 1; pressed != seen {
		t.Fatalf("%s: seen %v, pressed %v\n%s", where, seen, pressed, all)
	}
	return seen
}

// A pop-up takes the wheel and the mouse, and everything is as it was afterwards.
func TestWhatIsUnderAPopup(t *testing.T) {
	t.Parallel()
	s := newService()
	s.say(numbered(0, 300)...)
	r := newRig(t, s, "en", 80, 24)
	r.openLog("line 000299.")
	r.keys("ctrl+f")
	r.types("line")
	r.keys("enter")
	r.shows("«line»", "line 000299.")
	r.types("say hello")
	r.keys("left", "left", "shift+up", "shift+up")
	r.drags("line 000285", "line 000286")
	r.copies()
	r.pass(time.Minute)
	r.polled() // what a minute later looks like is drawn
	before, cursor := r.raw(), *r.m.View().Cursor
	p := &plan{title: "Delete it?", text: "It is the only one.", labels: []string{"Keep it", "Delete"}}
	r.run(r.m.open(p))
	if r.raw() == before {
		t.Fatal("it is not seen")
	}
	r.send(tea.MouseWheelMsg{X: 5, Y: 5, Button: tea.MouseWheelUp})
	r.send(tea.PasteMsg{Content: "stop"})
	r.drags("line 00028", "line 00028")
	r.done(func() { r.keys("up", "down", "pgup", "end", "x") }) // that nothing under the pop-up is copied
	if len(r.copied) != 1 {
		t.Errorf("it copies %q", r.copied)
	}
	r.keys("esc")
	if after := r.raw(); after != before {
		t.Errorf("it was\n%s\nand is\n%s", ansi.Strip(before), ansi.Strip(after))
	}
	if c := *r.m.View().Cursor; c.Position != cursor.Position {
		t.Errorf("the cursor was at %v and is at %v", cursor.Position, c.Position)
	}

	// A drag ends when it opens, and the log goes on.
	r.keys("esc")
	r.shows("line 000299.")
	x, y := r.find("line 000295")
	r.down(x, y)
	r.move(x+4, y+1)
	r.run(r.m.open(p))
	r.move(x+6, y+2)
	r.up(x+6, y+2)
	r.keys("esc")
	if len(r.copied) != 1 || r.m.sel.on || r.m.sel.dragging || !r.m.console.log.live {
		t.Errorf("it is still dragging: %q, %+v", r.copied, r.m.sel)
	}
}

// reversed is everything that is seen in reverse video, in all the screen.
func (r *rig) reversed() (all string) {
	on := false
	for _, part := range strings.Split(r.raw(), "\x1b[") {
		codes, text, ok := strings.Cut(part, "m")
		if !ok {
			continue
		}
		for _, c := range strings.Split(codes, ";") {
			if c == "7" {
				on = true
			} else if c == "" || c == "0" || c == "27" {
				on = false
			}
		}
		if on {
			all += text
		}
	}
	return all
}

// The focus can be told without colours, and the cursor of the terminal is on it. As on
// the tabs, the brackets say where one is: only the focused button has them.
func TestPopupFocusWithoutColours(t *testing.T) {
	t.Parallel()
	popups := map[string]func(t *testing.T) *rig{
		"plan": func(t *testing.T) *rig {
			r, p := planned(t, 80, 24)
			p.title = "Old backup"
			r.run(r.m.open(p))
			return r
		},
		"plan menu": func(t *testing.T) *rig {
			r, p := planned(t, 80, 24)
			p.title, p.menu, p.labels = "Old backup", true, []string{"Keep it", "Copy", "Delete"}
			r.run(r.m.open(p))
			return r
		},
		"server": func(t *testing.T) *rig {
			r := newRig(t, newService(), "en", 80, 24)
			r.shows("● Running ▾")
			r.keys("ctrl+s")
			return r
		},
		"confirm": func(t *testing.T) *rig {
			r := newRig(t, newService(), "en", 80, 24)
			r.shows("● Running ▾")
			r.ask("stop")
			r.shows("Stop Minecraft?", "Ana, Luis, Pepe")
			return r
		},
		"countdown": func(t *testing.T) *rig {
			r := newRig(t, newService(), "en", 80, 24)
			r.until("there is a status", func() bool { return r.m.online() })
			r.warns("x", "stop", "luis", time.Hour)
			r.shows("Stopping in")
			r.ask("stop")
			r.shows("Hide")
			return r
		},
		"overdue": func(t *testing.T) *rig { r, _ := overdue(t, "en", ""); r.shows("Force"); return r },
	}
	for name, open := range popups {
		for _, profile := range []colorprofile.Profile{colorprofile.TrueColor, colorprofile.ANSI, colorprofile.ASCII} {
			for _, dark := range []bool{false, true} {
				r := open(t)
				r.send(tea.ColorProfileMsg{Profile: profile})
				if !dark {
					r.m.dark = false
					r.m.paint()
				}
				var labels []string
				s := r.m.popup.dialog.sheet(r.m)
				for _, b := range s.buttons {
					labels = append(labels, b.label)
				}
				next := "right"
				if s.menu {
					next = "down"
				}
				plain := profile != colorprofile.TrueColor
				for i, label := range labels {
					if i > 0 {
						r.keys(next)
					}
					where := fmt.Sprintf("%s, %v, dark %v, on %s", name, profile, dark, label)
					text := r.text()
					c := r.m.View().Cursor
					x, y := -1, -1
					for _, z := range r.m.page().zones {
						if z.do == pressButton && z.button == i {
							x, y = z.x0+strings.Index(z.text, label), z.y
						}
					}
					if c == nil || c.X != x || c.Y != y {
						t.Errorf("%s: the cursor is at %+v, and not on it at %d,%d", where, c, x, y)
					}
					reversed := r.reversed()
					for j, other := range labels {
						bracketed := strings.Contains(text, "[ "+other+" ]")
						switch {
						case j == i && plain && !bracketed:
							t.Errorf("%s: no brackets on it\n%s", where, text)
						case j == i && plain && !strings.Contains(reversed, other):
							t.Errorf("%s: it is not reversed: %q", where, reversed)
						case j != i && bracketed, !plain && bracketed:
							t.Errorf("%s: brackets on %s\n%s", where, other, text)
						case j != i && plain && strings.Contains(reversed, other):
							t.Errorf("%s: %s is reversed too: %q", where, other, reversed)
						}
					}
				}
			}
		}
	}
}

// Only a pop-up that shows who is playing makes Minecraft say it, which it writes in its log.
func TestOnlyPopupsAboutPlayersAskForThem(t *testing.T) {
	t.Parallel()
	r, _ := planned(t, 80, 24)
	r.until("the pop-up", func() bool { return r.m.popup != nil })
	r.polled()
	before := r.s.called("players")
	for range 3 {
		r.pass(r.m.t.players + time.Second)
		n := r.s.called("status")
		r.until("a poll", func() bool { return r.s.called("status") > n })
	}
	r.polled() // that the players are not asked for: a poll that comes after
	if got := r.s.called("players"); got != before {
		t.Errorf("a plan asks for the players: %d times", got-before)
	}
	r.keys("esc", "ctrl+s")
	r.shows("3 players")
	r.until("the menu asks", func() bool { return r.s.called("players") > before })
}
