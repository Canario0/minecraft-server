package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

const wedding = "Antes de la boda"

// named are typical, with a name for the first one and for the permanent one.
func named(s *service) {
	typical(s)
	s.backs().items[0].Name, s.backs().items[2].Name = "Diario", wedding
}

// toRename opens the pop-up of the name of the backup with the focus.
func (r *rig) toRename() {
	r.t.Helper()
	label := r.m.p.T("tui.backups.rename")
	r.pass(time.Second)
	r.keys("enter")
	r.until("the menu", func() bool { return r.m.popup != nil })
	for i, b := range r.m.popup.dialog.sheet(r.m).buttons {
		if b.label == label {
			for range i {
				r.keys("down")
			}
		}
	}
	r.pass(time.Second)
	r.keys("enter")
	r.shows(r.m.p.T("tui.backups.rename_title"))
	r.pass(time.Second)
}

func TestRenameABackup(t *testing.T) {
	t.Parallel()
	for lang, w := range map[string][4]string{
		"en": {"is now called " + wedding, "it can still be deleted by itself", "has no name now", "Save"},
		"es": {"se llama ahora " + wedding, "aún se puede borrar solo", "ya no tiene nombre", "Guardar"},
	} {
		s := newService()
		named(s)
		r := inBackups(t, s, lang, 100, 24)
		first, last := s.backs().items[0].ID, s.backs().items[2].ID
		r.toRename()
		r.shows("[ Diario", w[1])
		if !strings.HasPrefix(r.bar(), "Enter "+w[3]) {
			t.Errorf("%s: the bar %q", lang, r.bar())
		}
		r.keys("esc")
		if r.m.popup != nil || s.called("rename "+first+" Diario") != 0 {
			t.Fatalf("%s: Esc: %q", lang, s.all())
		}
		r.toRename()
		r.keys("ctrl+a")
		r.types(wedding)
		r.keys("enter")
		r.until("renamed", func() bool { return s.called("rename "+first+" "+wedding) == 1 })
		r.shows(w[0], w[1], wedding+" · "+r.m.whenAt(s.backs().items[0].Created))
		r.pass(time.Second)

		r.keys("end") // the permanent one
		r.toRename()
		if r.says(w[1]) && strings.Contains(sheetText(r.m), w[1]) {
			t.Errorf("%s: a permanent one is not deleted by itself\n%s", lang, r.text())
		}
		r.keys("ctrl+a", "backspace")
		r.click(w[3]) // with the mouse
		r.until("without a name", func() bool { return s.called("rename "+last+" ") == 1 })
		r.shows(w[2])
		if i, _ := r.m.backups.find(last); i.Name != "" || !i.Permanent && i.Kind != backup.Manual {
			t.Errorf("%s: %+v", lang, i)
		}
	}
}

// What is written in the name only writes, and the keys of a line move in it.
func TestWritingANamePressesNothing(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	r := inBackups(t, s, "en", 80, 24)
	r.toRename()
	r.types("q1 2345 sy /-ñ世")
	r.keys("left", "left", "x", "right", "y")
	r.send(tea.KeyPressMsg{Code: tea.KeyHome})
	r.types("> ")
	r.send(tea.PasteMsg{Content: "a\tb\r\nc\x1b[31m "})
	r.click("[ >")
	if got := r.m.popup.input.Value(); got != "> a    b c q1 2345 sy /-xñy世" {
		t.Errorf("%q", got)
	}
	if len(s.backupChanges()) != 0 || r.m.screen != backupsTab {
		t.Errorf("it did %q", s.backupChanges())
	}
	r.types(strings.Repeat("x", 80))
	if n := len([]rune(r.m.popup.input.Value())); n != backup.NameMost {
		t.Errorf("%d characters", n)
	}
	r.keys("tab") // Cancel
	r.pass(time.Second)
	r.keys("enter")
	if r.m.popup != nil || len(s.backupChanges()) != 0 {
		t.Errorf("Cancel: %q", s.backupChanges())
	}
}

// The Enter that opens the pop-up, held down, neither saves nor makes a backup.
func TestTheNameWaitsForEnter(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	r := inBackups(t, s, "en", 80, 24)
	r.keys("tab", "enter", "enter", "enter")
	r.shows("Too soon")
	if r.m.popup == nil || len(s.madeBackups()) != 0 {
		t.Fatalf("made %v", s.madeBackups())
	}
	r.pass(time.Second)
	r.types(wedding)
	r.keys("enter")
	r.until("made", func() bool { return len(s.madeBackups()) == 1 })
	if got := s.madeBackups()[0]; got.Name != wedding || got.Temp {
		t.Errorf("%+v", got)
	}
}

func TestTheResultSaysTheName(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	s.backs().steps = []api.Progress{{Step: msg("daemon.backup.done", "20261216-120000-AAAAA", time.Now().Format(time.RFC3339), i18n.Size(412<<20))}}
	r := inBackups(t, s, "es", 80, 24)
	r.keys("tab", "enter")
	r.pass(time.Second)
	r.types("  Antes  de la boda")
	r.keys("enter")
	r.shows("Backup hecho: " + wedding + " · hoy")

	run := &opRun{kind: "backup", result: wedding}
	run.on(s.backs().steps[0])
	run.on(api.Progress{Warning: msg("backup.name_lost")})
	if text := run.ending(r.m).text; strings.Contains(text, wedding) || !strings.Contains(text, "sin nombre") {
		t.Errorf("an older service: %q", text)
	}
}

func TestRenamingWhatIsGoneOrCannotBe(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	first := s.backs().items[0].ID
	s.fails["rename "+first+" x"] = api.Fail(404, "api.old_service")
	r := inBackups(t, s, "en", 80, 24)
	r.toRename()
	r.types("x")
	r.keys("enter")
	r.shows("the service is an older mcsctl")
	if i, ok := r.m.backups.find(first); !ok || i.Name != "" {
		t.Errorf("%+v %v", i, ok)
	}
	r.toRename()
	s.withBackups(func(f *backupsFake) { f.items = f.items[1:] })
	r.types("y")
	r.keys("enter")
	r.shows("there is no backup " + first)
	r.until("dropped", func() bool { _, ok := r.m.backups.find(first); return !ok })
}

// The name and the date are seen in every place that names a backup, at any size.
func TestNamesAtEverySize(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("世界", 30)
	for _, lang := range []string{"en", "es"} {
		for _, size := range [][2]int{{80, 24}, {60, 20}, {40, 15}} {
			for name, seen := range map[string]string{wedding: "Antes", "Año 🏰 世界の城": "Año", long: "世界", "\x1b[31mred": "red"} {
				t.Run(fmt.Sprintf("%s %dx%d %.12q", lang, size[0], size[1], name), func(t *testing.T) {
					t.Parallel()
					s := newService()
					restorable("")(s)
					items := s.backs().items
					items[0].Name, items[2].Name = name, name
					s.wordy().restore.Players = &api.Players{Online: 3}
					r := inBackups(t, s, lang, size[0], size[1])
					at := r.m.whenAt(items[0].Created)
					look := func(where string, words ...string) {
						t.Helper()
						r.fits(size[0], size[1])
						text := r.text()
						for _, w := range append(words, seen) {
							if !strings.Contains(text, w) {
								t.Errorf("%s: no %q in\n%s", where, w, text)
							}
						}
						if strings.Contains(r.raw(), "\x1b[31mred") && name != wedding {
							t.Errorf("%s: the name reaches the terminal raw", where)
						}
					}
					look("the list", at, " · "+at, r.m.whenAt(items[1].Created))
					r.keys("enter")
					look("the menu", at)
					r.keys("esc")
					r.toRename()
					look("the name", at)
					r.keys("esc")

					open := func(d dialog, words ...string) {
						t.Helper()
						r.act(func(m *model) tea.Cmd { return m.open(d) })
						look(fmt.Sprintf("%T", d), words...)
						r.keys("esc")
					}
					open(deleteAsk{items[0].ID}, at)
					open(freeAsk{offer: &api.FreeOffer{IDs: []string{items[0].ID}, Names: map[string]string{items[0].ID: name}}}, at)
					r.act(func(m *model) tea.Cmd { return m.planRestore(items[0].ID) })
					r.until("the window", func() bool { _, asking := r.m.popup.dialog.(*planning); return !asking })
					look("restore", at)
					if players := map[string]string{"en": "3 players will", "es": "Se desconectarán 3"}[lang]; !r.says(players) {
						t.Errorf("the name leaves no room for %q:\n%s", players, r.text())
					}
				})
			}
		}
	}
}

// Where there is room for all, a name takes it from what is said elsewhere: first the type.
func TestNamesTakeTheRoomOfTheRest(t *testing.T) {
	t.Parallel()
	s := newService()
	named(s)
	r := inBackups(t, s, "es", 80, 24)
	r.shows("Diario · "+r.m.whenAt(s.backs().items[0].Created), wedding+" · "+r.m.whenAt(s.backs().items[2].Created), "26.2 (otra)", "401 MB")
}
