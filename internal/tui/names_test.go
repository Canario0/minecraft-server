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
		"es": {"ahora se llama " + wedding, "aún se puede borrar solo", "ya no tiene nombre", "Guardar"},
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
	r.pass(time.Second)
	r.keys("enter") // it says that it is too long, and cuts nothing
	r.shows("1 to 60 characters")
	if n := strings.Count(r.m.popup.input.Value(), "x"); n != 81 || len(s.backupChanges()) != 0 {
		t.Errorf("%d x, and it did %q", n, s.backupChanges())
	}
	r.types("y")
	r.hides("1 to 60 characters")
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
	r.shows("Backup hecho: hoy", "412 MB · "+wedding)

	run := &opRun{kind: "backup", name: wedding}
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
	r.shows("The service is an older mcsctl")
	if r.m.popup == nil || r.m.popup.input.Value() != "x" || r.m.note.text != "" {
		t.Fatalf("what was written is lost:\n%s", r.text())
	}
	r.keys("esc")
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

func TestTheReasonFitsInASmallWindow(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		s := newService()
		typical(s)
		s.fails["rename "+s.backs().items[0].ID+" x"] = api.Fail(404, "api.old_service")
		r := inBackups(t, s, lang, 40, 15)
		r.toRename()
		r.types("x")
		r.keys("enter")
		r.shows("systemctl reload mcsctl")
		r.fits(40, 15)
	}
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

// With many backups, or long names, there is still room to make room.
func TestMakingRoomFitsWithNames(t *testing.T) {
	t.Parallel()
	for lang, more := range map[string]string{"en": "…and %d more", "es": "…y %d más"} {
		for _, size := range [][2]int{{80, 24}, {60, 20}, {40, 15}, {40, 10}} {
			for _, n := range []int{1, 3, 4, 6, 20} {
				for _, name := range []string{"", wedding, strings.Repeat("世界", 30)} {
					s := newService()
					s.backs().items = someBackups(n, backup.Automatic)
					offer := &api.FreeOffer{Names: map[string]string{}}
					for _, i := range s.backs().items {
						offer.IDs = append(offer.IDs, i.ID)
						offer.Names[i.ID] = name
					}
					r := inBackups(t, s, lang, size[0], size[1])
					r.act(func(m *model) tea.Cmd { return m.open(freeAsk{offer: offer}) })
					r.fits(size[0], size[1])
					text, seen := r.text(), 0
					for row := range strings.Lines(text) {
						if strings.Contains(row, "│ · ") || strings.Contains(row, "│  · ") {
							seen++
							if !strings.Contains(row, ":") || name != "" && !strings.Contains(row, "… · ") && !strings.Contains(row, name+" · ") {
								t.Errorf("%s %v: the row %q", lang, size, row)
							}
						}
					}
					said := strings.Count(text, fmt.Sprintf(more, n-seen))
					if all := strings.Count(text, more[:len("…y ")]); seen == 0 || (said == 1) != (seen < n) || all != said {
						t.Errorf("%s %v, %d named %.9q: %d are seen\n%s", lang, size, n, name, seen, text)
					}
				}
			}
		}
	}
}

// A note says what was done and to which backup, whatever its name.
func TestNotesWithLongNames(t *testing.T) {
	t.Parallel()
	for lang, w := range map[string]map[string]string{
		"en": {"keep": "Backup now permanent", "rename": "it is now called", "delete": "Backup deleted", "restore": "Backup restored", "backup": "Backup made"},
		"es": {"keep": "Backup ya permanente", "rename": "ahora se llama", "delete": "Backup borrado", "restore": "Backup restaurado", "backup": "Backup hecho"},
	} {
		for _, size := range [][2]int{{80, 24}, {60, 20}, {40, 15}} {
			for _, name := range []string{strings.Repeat("世界", 30), "Antes de la boda de Ana y Luis, con el castillo ya terminado"} {
				s := newService()
				typical(s)
				s.backs().items[0].Name = name
				r := inBackups(t, s, lang, size[0], size[1])
				info := s.backs().items[0]
				at := r.m.whenAt(info.Created)
				for did, words := range w {
					r.act(func(m *model) tea.Cmd {
						m.backups.rows[0] = info
						run := &opRun{kind: did, id: "x", name: name, date: at}
						switch did {
						case "keep", "rename":
							msg := keptMsg{id: info.ID, info: info}
							if did == "rename" {
								msg.ask = &renameAsk{id: info.ID}
							}
							return m.backups.kept(m, msg)
						case "delete":
							cmd := m.backups.deleted(m, deletedMsg{id: info.ID})
							m.backups.rows = slices.Insert(m.backups.rows, 0, info)
							return cmd
						case "backup":
							run.on(api.Progress{Step: msg("daemon.backup.done", info.ID, info.Created.Format(time.RFC3339), i18n.Size(412<<20))})
						}
						return m.ended(run, nil)
					})
					r.fits(size[0], size[1])
					if text := strings.Join(strings.Fields(strings.Join(r.m.notices(size[0], max(1, size[1]/6)), " ")), " "); !strings.Contains(text, words) || !strings.Contains(text, at) || !strings.Contains(text, string([]rune(name)[:4])) {
						t.Errorf("%s %v, %s: %q", lang, size, did, text)
					} else if temporary := r.m.p.T("backup.name_temporary"); did == "rename" && size[0] > 40 && !strings.Contains(text, temporary) {
						t.Errorf("%s %v: no room for %q in %q", lang, size, temporary, text)
					}
				}
			}
		}
	}
}

// What cannot be a name is said where it is written, and stays there.
func TestARefusedNameStays(t *testing.T) {
	t.Parallel()
	const england = "🏴\U000e0067\U000e0062\U000e0065\U000e006e\U000e0067\U000e007f"
	for lang, w := range map[string][2]string{"en": {"flags of regions", "were left out"}, "es": {"banderas de regiones", "Se han quitado"}} {
		for _, size := range [][2]int{{80, 24}, {60, 20}, {40, 15}} {
			for _, where := range []string{"rename", "new"} {
				s := newService()
				typical(s)
				r := inBackups(t, s, lang, size[0], size[1])
				if where == "rename" {
					r.toRename()
				} else {
					r.keys("tab", "enter")
					r.pass(time.Second)
				}
				r.send(tea.KeyPressMsg{Code: '🏴', Text: england})
				r.types("x")
				r.keys("enter")
				r.fits(size[0], size[1])
				if !r.says(w[0]) || r.m.popup == nil || r.m.popup.input.Value() != england+"x" {
					t.Fatalf("%s %v %s, typed:\n%s", lang, size, where, r.text())
				}
				r.keys("ctrl+a", "backspace")
				r.send(tea.PasteMsg{Content: england + "\ty"})
				r.fits(size[0], size[1])
				if !r.says(w[1]) || r.m.popup.input.Value() != "🏴    y" {
					t.Errorf("%s %v %s, pasted %q:\n%s", lang, size, where, r.m.popup.input.Value(), r.text())
				}
				if len(s.backupChanges()) != 0 || len(s.madeBackups()) != 0 {
					t.Errorf("it did %q", s.all())
				}
			}
		}
	}
}

// While a name is being saved, Enter does not save it again; if the pop-up is closed, the
// reason is in the note.
func TestSavingANameOnce(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	first := s.backs().items[0].ID
	s.fails["rename "+first+" x"] = api.Fail(404, "api.old_service")
	r := inBackups(t, s, "en", 80, 24)
	r.toRename()
	r.types("x")
	d := r.m.popup.dialog.(*renameAsk)
	var asked tea.Cmd
	r.m.update(tea.KeyPressMsg{Code: tea.KeyF1}) // nothing
	asked = d.save(r.m, "x")
	if again := d.save(r.m, "x"); asked == nil || again != nil {
		t.Fatal("it is saved twice")
	}
	r.keys("esc")
	r.act(func(*model) tea.Cmd { return asked })
	r.until("the note", func() bool { return strings.Contains(r.m.note.text, "older mcsctl") })
}

// The answer to a save is for the pop-up that asked, not for another of the same backup.
func TestTheAnswerIsForThePopUpThatAsked(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		s := newService()
		typical(s)
		if fails {
			s.fails["rename "+s.backs().items[0].ID+" x"] = api.Fail(404, "api.old_service")
		}
		r := inBackups(t, s, "en", 80, 24)
		r.toRename()
		first := r.m.popup.dialog.(*renameAsk).save(r.m, "x")
		r.keys("esc")
		r.toRename()
		r.keys("ctrl+a")
		r.types("second")
		r.act(func(*model) tea.Cmd { return first })
		r.until("the note", func() bool { return r.m.note.text != "" && r.m.note.bad == fails })
		if p := r.m.popup; p == nil || p.input.Value() != "second" || p.refused != "" {
			t.Errorf("fails %v:\n%s", fails, r.text())
		}
	}
}

func TestWhatIsWrittenWhileSavingStaysIfItFails(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	s.fails["rename "+s.backs().items[0].ID+" x"] = api.Fail(404, "api.old_service")
	r := inBackups(t, s, "en", 80, 24)
	r.toRename()
	r.types("x")
	saving := r.m.popup.dialog.(*renameAsk).save(r.m, "x")
	r.types("yz")
	r.act(func(*model) tea.Cmd { return saving })
	r.shows("The service is an older mcsctl", "[ xyz")
}

// A new backup that is refused gives its name back when it is asked for again.
func TestTheNameOfARefusedBackupComesBack(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	s.fails["backup"] = api.Fail(409, "daemon.busy_backup")
	r := inBackups(t, s, "en", 80, 24)
	again := func() {
		r.keys("tab", "enter")
		r.shows("Name, if you want one:")
		r.pass(time.Second)
	}
	again()
	r.types(wedding)
	r.keys("enter")
	r.shows("The backup was not made")
	r.keys("esc")
	r.act(func(m *model) tea.Cmd { return m.backups.buttons(m)[0].press(m) })
	r.shows("[ " + wedding)
	r.pass(time.Second)
	s.change(func() { delete(s.fails, "backup") })
	r.keys("enter")
	r.until("made", func() bool { return s.called("backup") == 2 && r.m.run != nil && r.m.run.over })
	r.keys("esc")
	r.act(func(m *model) tea.Cmd { return m.backups.buttons(m)[0].press(m) })
	if got := r.m.popup.input.Value(); got != "" {
		t.Errorf("it comes back after a good one: %q", got)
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
