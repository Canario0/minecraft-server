// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/settings"
	"github.com/Canario0/minecraft-server/internal/state"
)

// settingsFake is what the service has of the settings. It is used with service.mu
// held.
type settingsFake struct {
	items    []api.Setting
	revs     map[string]int      // of each file
	calls    []api.SettingChange // what has been saved
	batches  int                 // how many saves have been asked for
	refuse   map[string]error    // what a change of each one answers, instead of saving it
	hold     chan struct{}       // a change waits for it, if it is not nil
	reads    int
	files    map[string]string // the content of each file
	saved    []api.SettingsFile
	answer   error // what saving a file answers, instead of saving it
	failRead error // what reading them answers, if it is not nil
}

// exampleSettings are those of the screens that were approved.
func exampleSettings() *settingsFake {
	values := map[string]string{
		"server.memory": "6G", "server.stop_timeout": "1m", "server.warn_players": "10s",
		"backups.every": "24h", "backups.keep": "3", "backups.warn_players": "30s", "backups.stop_server": "false",
		"updates.auto_mods": "false", "updates.check_every": "12h", "updates.window": "04:00-06:00", "updates.start_timeout": "30m",
		"max-players": "20", "white-list": "true", "motd": "El server de Pepe", "difficulty": "easy", "gamemode": "survival",
		"server-port": "25565", "online-mode": "true", "view-distance": "10", "simulation-distance": "10",
		"ui.language": "auto", "ui.mouse": "true",
	}
	f := &settingsFake{revs: map[string]int{settings.Config: 1, settings.Properties: 1}, refuse: map[string]error{}, files: map[string]string{
		api.SettingsProperties: "motd=El server de Pepe\nmax-players=20\n",
	}}
	for _, it := range settings.Catalog {
		s := api.Setting{Key: it.Key, Value: values[it.Key]}
		if it.Key == "white-list" {
			s.Note = msg("settings.enforced")
		}
		f.items = append(f.items, s)
	}
	return f
}

func (f *settingsFake) revision(file string) string {
	if file == settings.Properties && !slices.ContainsFunc(f.items, func(s api.Setting) bool { return s.Key == "motd" }) {
		return ""
	}
	return file + strconv.Itoa(f.revs[file])
}

func (f *settingsFake) item(key string) *api.Setting {
	i := slices.IndexFunc(f.items, func(s api.Setting) bool { return s.Key == key })
	if i < 0 {
		return nil
	}
	return &f.items[i]
}

// put saves a value, as mcsctl does if mine, or from outside.
func (f *settingsFake) put(key, value string, mine bool) {
	it, _ := settings.Find(key)
	s := f.item(key)
	s.Value, s.Pending = value, mine && it.Restart
	f.revs[it.File]++
}

// settings changes what the service has of the settings.
func (s *service) settings(change func(f *settingsFake)) {
	s.change(func() { change(s.fake()) })
}

func (s *service) fake() *settingsFake {
	if s.set == nil {
		s.set = exampleSettings()
	}
	return s.set
}

func (s *service) changes() []api.SettingChange {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.fake().calls)
}

func (s *service) Settings(context.Context) (api.Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, "settings")
	if s.err != nil {
		return api.Settings{}, s.err
	}
	f := s.fake()
	if f.failRead != nil {
		return api.Settings{}, f.failRead
	}
	f.reads++
	for i := range f.items {
		f.items[i].Note = i18n.Message{}
		if f.items[i].Key == "white-list" && f.items[i].Value == "true" {
			f.items[i].Note = msg("settings.enforced")
		}
	}
	return api.Settings{Items: slices.Clone(f.items), Config: f.revision(settings.Config), Properties: f.revision(settings.Properties)}, nil
}

// SetSettings keeps in calls each of the values, in the order of the catalog, with the
// revision of its file that it was sent with.
func (s *service) SetSettings(ctx context.Context, ch api.SettingsChanges) error {
	s.mu.Lock()
	f := s.fake()
	var all []string
	var sent []api.SettingChange
	for _, it := range settings.Catalog {
		if v, ok := ch.Values[it.Key]; ok {
			all = append(all, it.Key+"="+v)
			rev := ch.Config
			if it.File == settings.Properties {
				rev = ch.Properties
			}
			sent = append(sent, api.SettingChange{Key: it.Key, Value: v, Revision: rev})
		}
	}
	s.calls = append(s.calls, "set "+strings.Join(all, " "))
	f.batches++
	hold := f.hold
	s.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	bad := &api.Error{Code: 400}
	for _, c := range sent {
		if err := f.refuse[c.Key]; err != nil {
			delete(f.refuse, c.Key)
			return err
		}
		it, _ := settings.Find(c.Key)
		if err := it.Check(c.Value, 0); err != nil {
			for _, m := range api.Messages(err) {
				bad.Msgs, bad.Keys = append(bad.Msgs, m), append(bad.Keys, c.Key)
			}
		}
	}
	if len(bad.Msgs) > 0 {
		return bad
	}
	for _, c := range sent {
		if it, _ := settings.Find(c.Key); c.Revision != f.revision(it.File) {
			return api.ErrSettingsChanged
		}
	}
	for _, c := range sent {
		f.put(c.Key, c.Value, true)
	}
	f.calls = append(f.calls, sent...)
	return nil
}

func (s *service) SettingsFile(_ context.Context, name string) (api.SettingsFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, "file "+name)
	f := s.fake()
	return api.SettingsFile{Name: name, Content: f.files[name], Revision: f.revision(name)}, s.err
}

func (s *service) SaveSettingsFile(_ context.Context, file api.SettingsFile) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, "save "+file.Name)
	f := s.fake()
	if err := f.answer; err != nil {
		return err
	}
	if file.Revision != f.revision(file.Name) {
		return api.ErrSettingsChanged
	}
	f.saved = append(f.saved, file)
	f.files[file.Name] = file.Content
	f.revs[file.Name]++
	return nil
}

// inSettings opens the tab of the settings, and waits for them.
func inSettings(t *testing.T, s *service, lang string, w, h int) *rig {
	t.Helper()
	r := newRig(t, s, lang, w, h)
	r.shows(map[string]string{"en": "● Running", "es": "● En marcha"}[lang])
	r.keys("7")
	r.until("the settings", func() bool { return r.m.settings.loaded })
	return r
}

// toSetting takes the focus to a setting with the arrows.
func (r *rig) toSetting(key string) {
	r.t.Helper()
	if r.m.settings.button != noButton {
		r.keys("esc") // back to the settings
	}
	for range 2 * len(settings.Catalog) {
		if r.m.settings.focus == key {
			return
		}
		down := slices.IndexFunc(settings.Catalog, func(it settings.Item) bool { return it.Key == key }) >
			slices.IndexFunc(settings.Catalog, func(it settings.Item) bool { return it.Key == r.m.settings.focus })
		if down {
			r.keys("down")
		} else {
			r.keys("up")
		}
	}
	r.t.Fatalf("no focus on %s: it is on %s\n%s", key, r.m.settings.focus, r.text())
}

// The names, the groups and the values of the screens that were approved fit in 80x24.
// What does not fit scrolls, with the focus always seen.
func TestSettingsTab80x24(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string][]string{
		"en": {"1 Summ.  2 Cons.  3 Play.  4 Mods  5 Backu.  6 Updat.  7 Setti.", "Settings", "Server", "Memory", "‹ 6 GB ›", "Time to stop before offering to force", "‹ 1m ›",
			"Backups", "Backup every", "‹ 24h ›", "Stop the server for automatic backups",
			"Minecraft", "Max players", "‹ 20 ›",
			"↑↓ move", "←→ change", "Ctrl+C quit"},
		"es": {"1 Resu.  2 Cons.  3 Juga.  4 Mods  5 Back.  6 Upda.  7 Ajust.", "Ajustes", "Servidor", "Memoria", "‹ 6 GB ›", "Espera antes de ofrecer forzar",
			"Backups", "Hacer un backup cada", "‹ 24h ›", "Parar el servidor en los automáticos",
			"Minecraft", "Jugadores máximos",
			"↑↓ mover", "←→ cambiar", "Ctrl+C salir"},
	} {
		r := inSettings(t, newService(), lang, 80, 24)
		r.shows(want...)
		r.fits(80, 24)
		r.shows(map[string]string{"en": "more below", "es": "hay más abajo"}[lang])
		server := map[string]string{"en": "Ctrl+S server", "es": "Ctrl+S servidor"}[lang]
		for range len(settings.Catalog) {
			r.keys("down")
			r.fits(80, 24)
			if r.m.page().cursor == nil {
				t.Fatalf("%s: the focus on %s is not seen\n%s", lang, r.m.settings.focus, r.text())
			}
			if rows := strings.Split(r.text(), "\n"); !strings.Contains(rows[len(rows)-1], server) {
				t.Errorf("%s: on %s the bar has no %s\n%s", lang, r.m.settings.focus, server, r.text())
			}
		}
		r.shows(map[string]string{"en": "Interface", "es": "Interfaz"}[lang], map[string]string{"en": "Mouse", "es": "Ratón"}[lang],
			map[string]string{"en": "more above", "es": "hay más arriba"}[lang])

		// With the mark of a restart beside the values the names have less room: a long
		// one goes on in the next row, and the name in the file is never cut.
		r.toSetting("difficulty")
		r.keys("right")
		r.saves()
		r.shows(map[string]string{"en": "needs restart", "es": "pide reinicio"}[lang])
		r.toSetting("online-mode")
		r.shows("(online-mode)")
		r.fits(80, 24)
		for _, row := range strings.Split(r.text(), "\n") {
			if strings.Contains(row, "Mojang") && strings.Contains(row, "…") {
				t.Errorf("%s: cut: %q", lang, row)
			}
		}

		// Without the note of the whitelist, and with room, all of it fits.
		s := newService()
		s.settings(func(f *settingsFake) { f.item("white-list").Value = "false" })
		r = inSettings(t, s, lang, 80, 40)
		if text := r.text(); strings.Contains(text, "↑ ") || strings.Contains(text, "↓ "+map[string]string{"en": "more", "es": "hay"}[lang]) {
			t.Errorf("%s: it does not all fit\n%s", lang, text)
		}
		for _, it := range settings.Catalog {
			r.shows(r.m.p.T(it.Label), r.m.p.T(settings.GroupLabel(it.Group)))
		}
		r.fits(80, 40)
	}
}

// Whatever the size, nothing breaks, and what can be pressed is seen.
func TestSettingsSmallTerminal(t *testing.T) {
	t.Parallel()
	r := inSettings(t, newService(), "es", 80, 24)
	r.s.settings(func(f *settingsFake) { f.item("motd").Error = msg("settings.not_applied", "motd", "x", "disk full") })
	r.keys("right") // with a draft, and the line that says so
	for _, size := range [][2]int{{40, 10}, {30, 9}, {20, 8}, {19, 7}, {10, 3}, {1, 1}, {0, 0}, {80, 24}} {
		r.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, key := range []string{"down", "down", "down", "down", "down", "enter", "x", "esc", "up", "shift+tab", "esc"} {
			r.keys(key)
			r.fits(size[0], size[1])
			page := r.m.page()
			for _, z := range page.zones {
				if z.y < 0 || z.y >= len(page.rows) || z.x0 < 0 || z.x1() > size[0] {
					t.Errorf("%v: a zone out of sight: %+v", size, z)
				}
			}
		}
	}
	r.discards()
	// The button that turns it off is pressed only if it is seen. Whether it is, and
	// what Enter did, are known as soon as the keys are handled.
	for _, size := range [][2]int{{40, 10}, {30, 9}, {20, 8}, {10, 3}} {
		r.send(tea.WindowSizeMsg{Width: 80, Height: 24})
		r.toSetting("online-mode")
		before := len(r.s.changes())
		r.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		r.keys("right")
		r.text()
		if !r.m.settings.seenButtons {
			// No button that is not seen gets the focus.
			for range 3 * len(settings.Catalog) {
				r.keys("tab")
				r.text()
				if r.m.settings.button != noButton {
					t.Fatalf("%v: the focus on a button that is not seen\n%s", size, r.text())
				}
			}
			r.send(tea.WindowSizeMsg{Width: 80, Height: 24})
			r.discards()
			continue
		}
		r.pressSave()
		if r.m.popup == nil {
			t.Fatalf("%v: no pop-up\n%s", size, r.text())
		}
		r.pass(time.Second)
		r.keys("right")
		r.pass(time.Second)
		seen := slices.ContainsFunc(r.m.page().zones, func(z zone) bool { return z.do == pressButton && z.button == r.m.popup.focus })
		r.keys("enter")
		r.fits(size[0], size[1])
		if !seen {
			if r.m.popup == nil || r.m.settings.sending != nil {
				t.Errorf("%v: a button that is not seen has been pressed\n%s", size, r.text())
			}
			r.keys("esc")
			r.send(tea.WindowSizeMsg{Width: 80, Height: 24})
			r.discards()
			continue
		}
		r.until("turned off", func() bool { return r.m.settings.sending == nil && len(r.s.changes()) == before+1 })
		if c := r.s.changes()[before]; c.Key != "online-mode" || c.Value != "false" || r.m.popup != nil {
			t.Errorf("%v: %+v", size, c)
		}
		r.send(tea.WindowSizeMsg{Width: 80, Height: 24})
		r.toSetting("online-mode")
		r.keys("right") // on again, without asking
		r.saves()
		if len(r.s.changes()) != before+2 {
			t.Errorf("%v: not on again", size)
		}
	}
}

// Enter edits a text, which Esc leaves as it was and Enter puts in the draft.
func TestTextEdit(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 80, 24)
	r.toSetting("motd")
	r.keys("enter")
	r.shows("Enter done", "Esc cancel")
	r.types("!!")
	r.shows("El server de Pepe!!")
	r.keys("esc")
	if len(r.m.settings.draft) != 0 {
		t.Errorf("Esc keeps it: %+v", r.m.settings.draft)
	}
	r.hides("Pepe!!")
	r.shows("El server de Pepe", "Enter write")
	if r.m.screen != settingsTab {
		t.Error("Esc has changed the tab")
	}
	r.keys("enter")
	r.types("!!")
	r.keys("enter")
	r.shows("● Server list message", "El server de Pepe!!", "● 1 change not saved")
	if r.m.settings.edit != nil || s.batches() != 0 {
		t.Errorf("editing %v, saved %d", r.m.settings.edit != nil, s.batches())
	}
	r.saves()
	if c := s.changes(); len(c) != 1 || c[0].Key != "motd" || c[0].Value != "El server de Pepe!!" {
		t.Errorf("%+v", c)
	}
	// With the mark of the restart beside it, a long text is cut; Enter shows all of it.
	r.toSetting("motd")
	r.shows("El server de Pep", "needs restart", "Enter write")
	if r.m.settings.seen["motd"] != "El server de Pepe!!" {
		t.Errorf("%q", r.m.settings.seen["motd"])
	}
	// Enter with nothing changed changes nothing.
	r.keys("enter")
	r.shows("› El server de Pepe!!")
	r.keys("enter")
	if r.m.settings.edit != nil || len(r.m.settings.draft) != 0 {
		t.Errorf("Enter with nothing changed: %+v", r.m.settings.draft)
	}
	// Tab to Save while it is written saves it too.
	r.keys("enter")
	r.types("?")
	r.saves()
	if c := s.changes(); len(c) != 2 || c[1].Value != "El server de Pepe!!?" || r.m.settings.edit != nil {
		t.Errorf("%+v", c)
	}
	// A paste is one line.
	r.toSetting("motd")
	r.keys("enter")
	r.send(tea.PasteMsg{Content: " y\nmás"})
	r.shows("Pepe!!? y más")
}

// A save that has no answer does not hold the rest: it is said, the draft stays, and it
// can be saved again.
func TestSaveWithoutAnswer(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 80, 24)
	// Only the settings have so little time: the status has its own.
	r.m.t.setting = 50 * time.Millisecond
	s.settings(func(f *settingsFake) { f.hold = make(chan struct{}) }) // never answers
	r.toSetting("difficulty")
	r.keys("right")
	r.saves()
	r.m.t.setting = time.Minute // the rest answers, however slow the machine is
	if want := "mcsctl does not answer; what was saved may still be applied. Look again in a moment."; r.m.note.text != want || !r.m.note.bad {
		t.Errorf("%+v", r.m.note)
	}
	r.toSetting("difficulty")
	r.shows("what was saved may still be applied", "● 1 change not saved", "‹ Normal ›")
	s.settings(func(f *settingsFake) { f.hold = nil; f.put("max-players", "30", false) })
	r.toSetting("max-players")
	r.shows("‹ 30 ›")
	r.saves()
	if c := s.changes(); len(c) != 1 || c[0].Value != "normal" {
		t.Errorf("%+v", c)
	}
}

// What is read while a save waits for its answer can be from before it, though it was
// asked for later. It does not hide what the save read after it: the next save goes on
// from there, and is not refused as if somebody else had changed the file.
func TestReadDuringASave(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 80, 24)
	hold := make(chan struct{})
	s.settings(func(f *settingsFake) { f.hold = hold })
	r.toSetting("difficulty")
	r.keys("right")
	r.pressSave()
	if r.m.settings.sending == nil {
		t.Fatal("not saving")
	}
	reads := func() int { s.mu.Lock(); defer s.mu.Unlock(); return s.fake().reads }
	before := reads()
	r.run(r.m.settings.load(r.m)) // as when the tab is opened again, or a read is asked again
	r.until("read while it saves", func() bool { return reads() > before && !r.m.settings.asking })
	s.settings(func(f *settingsFake) { f.hold = nil })
	close(hold)
	r.until("saved", func() bool { return r.m.settings.sending == nil })
	if got := r.m.settings.data.Properties; got != "properties2" { // as soon as the answer is here
		t.Errorf("it goes on from %s", got)
	}
	r.toSetting("difficulty")
	r.shows("‹ Normal ›")
	r.keys("right")
	r.saves()
	r.until("saved again", func() bool { return r.m.settings.sending == nil })
	if c := s.changes(); len(c) != 2 || c[1].Value != "hard" {
		t.Errorf("%+v\n%s", c, r.text())
	}
	r.hides("changed outside mcsctl")
	r.hides("Nothing was saved")
}

// A save on a file that changed meanwhile saves nothing: the values are read again, it
// is said why, and the draft stays on top of them, to be saved again.
func TestConflict(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "es", 80, 24)
	r.toSetting("motd")
	r.keys("enter")
	r.types(" y Ana")
	r.keys("enter")
	reads := func() int { s.mu.Lock(); defer s.mu.Unlock(); return s.fake().reads }
	before := reads()
	s.mu.Lock()
	s.fake().put("max-players", "30", false) // not seen yet
	s.mu.Unlock()
	r.saves()
	r.toSetting("max-players")
	r.shows("No se ha guardado nada: los ajustes cambiaron mientras tanto, desde el juego o a mano.", "‹ 30 ›",
		"● 1 cambio sin guardar")
	r.toSetting("motd")
	r.shows("El server de Pepe y Ana")
	if c := s.changes(); len(c) != 0 || reads() <= before {
		t.Fatalf("%+v, read %d", c, reads()-before)
	}
	r.saves()
	if c := s.changes(); len(c) != 1 || c[0].Value != "El server de Pepe y Ana" {
		t.Errorf("%+v", c)
	}
	r.shows("pide reinicio", "1 cambio guardado.")
	r.hides("No se ha guardado nada")
	r.hides("sin guardar")

	// What the draft had is what there is now: it is no longer a change.
	r.toSetting("difficulty")
	r.keys("right", "right")
	s.mu.Lock()
	s.fake().put("difficulty", "hard", false)
	s.mu.Unlock()
	r.saves()
	r.shows("‹ Difícil ›", "No se ha guardado nada")
	r.hides("sin guardar")
}

// Nothing is saved if a value is not valid: its row says why and gets the focus, and the
// draft stays.
func TestInvalidValue(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 80, 24)
	r.toSetting("max-players")
	r.keys("enter", "backspace", "backspace")
	r.types("0")
	r.keys("enter")
	r.toSetting("server.memory")
	r.keys("right")
	r.saves()
	r.shows("✗ max-players must be a whole number from 1 to 1000", "Nothing was saved: a value is not valid.", "● 2 changes not saved", "‹ 0 ›")
	if r.m.settings.focus != "max-players" || len(s.changes()) != 0 {
		t.Errorf("on %s, saved %+v", r.m.settings.focus, s.changes())
	}
	// Once it is right it is all saved.
	r.keys("enter", "backspace")
	r.types("12")
	r.keys("enter")
	r.hides("whole number")
	r.saves()
	if c := s.changes(); len(c) != 2 || c[0].Value != "7G" || c[1].Value != "12" {
		t.Errorf("%+v", c)
	}

	s.settings(func(f *settingsFake) {
		f.refuse["server.memory"] = &api.Error{Code: 400, Msgs: []i18n.Message{msg("settings.too_much_memory", "server.memory", "8G", "6 GB")},
			Keys: []string{"server.memory"}}
	})
	r.toSetting("server.memory")
	r.keys("right")
	r.saves()
	r.shows("✗ server.memory cannot be 8G: this machine has 6 GB", "‹ 8 GB ›")
	r.discards()
	r.toSetting("server.memory")
	r.shows("‹ 7 GB ›")
	r.hides("cannot be")

	// What could not be applied before the last start, and what the service notes.
	s.settings(func(f *settingsFake) { f.item("motd").Error = msg("settings.not_applied", "motd", "New", "disk full") })
	r.toSetting("motd")
	r.shows("✗ motd=New could not be applied before Minecraft started (disk full)", "enforced: whoever is not on the list is kicked out")

	// Whatever answers on the socket cannot send the terminal a sequence that it obeys:
	// an APC goes through the renderer as it is.
	s.settings(func(f *settingsFake) {
		f.item("motd").Error = msg("settings.not_applied", "motd", "New", "disk\x1b_evil\x1b\\ full")
	})
	r.shows("(disk full)")
	if strings.Contains(r.raw(), "\x1b_") {
		t.Errorf("an APC reaches the terminal: %q", r.raw())
	}
}

// Turning off the check of accounts is asked when it is saved, in a pop-up with the focus
// on Cancel.
func TestOnlineModeAsks(t *testing.T) {
	t.Parallel()
	for lang, tt := range map[string]struct{ title, text, yes string }{
		"en": {"Stop checking accounts?", "Without checking accounts, anyone can join with someone else's name, an administrator's too.", "Stop checking"},
		"es": {"¿Dejar de comprobar cuentas?", "Sin comprobar cuentas, cualquiera puede entrar con el nombre de otro, también el de un administrador.", "Dejar de comprobar"},
	} {
		s := newService()
		r := inSettings(t, s, lang, 80, 24)
		r.toSetting("online-mode")
		r.keys("right")
		if r.m.popup != nil {
			t.Fatalf("%s: asked before saving", lang)
		}
		r.pressSave()
		r.shows(tt.title, tt.yes)
		if sheet := r.m.popup.dialog.sheet(r.m); sheet.text[0].text != tt.text || sheet.danger || r.m.popup.focus != 0 /* red is for what stops the server */ {
			t.Errorf("%s: %+v, focus %d", lang, sheet, r.m.popup.focus)
		}
		r.pass(time.Second)
		r.keys("enter") // Cancel
		r.until("closed", func() bool { return r.m.popup == nil })
		if s.batches() != 0 || r.m.settings.draft["online-mode"] != "false" {
			t.Fatalf("%s: Cancel: %d, %+v", lang, s.batches(), r.m.settings.draft)
		}
		r.pass(time.Second)
		r.pressSave()
		r.shows(tt.title)
		r.pass(time.Second)
		for _, key := range []string{"y", "s", "space", "1", "3"} {
			r.keys(key)
		}
		r.pass(time.Second)
		r.keys("enter")
		r.until("closed by letters", func() bool { return r.m.popup == nil })
		if s.batches() != 0 {
			t.Fatalf("%s: a letter has turned it off", lang)
		}
		r.pass(time.Second)
		r.pressSave()
		r.shows(tt.title)
		r.keys("right")
		r.pass(time.Second)
		r.keys("enter")
		r.until("off", func() bool { return len(s.changes()) == 1 && r.m.settings.sending == nil })
		if c := s.changes()[0]; c.Key != "online-mode" || c.Value != "false" || r.m.popup != nil {
			t.Errorf("%+v", c)
		}
		r.shows("☐")
		r.pass(time.Second)
		r.keys("right") // on again, without asking
		r.saves()
		if len(s.changes()) != 2 || r.m.popup != nil {
			t.Error("asks to turn it on")
		}
	}
}

// Turning off the whitelist is asked too, in the same way; with the accounts, both
// together.
func TestWhitelistAsks(t *testing.T) {
	t.Parallel()
	for lang, tt := range map[string]struct{ title, text, yes, both, save string }{
		"en": {"Turn off the whitelist?", "Without the whitelist, anyone who finds the server can join.", "Turn it off",
			"Open the server to anyone?", "Save"},
		"es": {"¿Quitar la lista de invitados?", "Sin lista de invitados, cualquiera que encuentre el servidor puede entrar.", "Quitar la lista",
			"¿Abrir el servidor a cualquiera?", "Guardar"},
	} {
		s := newService()
		s.roster.OnlineKnown = true // nobody plays
		r := inSettings(t, s, lang, 80, 24)
		r.toSetting("white-list")
		r.keys("space")
		r.toSetting("difficulty")
		r.keys("right") // saved with it
		r.pressSave()
		r.shows(tt.title, tt.yes)
		if sheet := r.m.popup.dialog.sheet(r.m); sheet.text[0].text != tt.text || sheet.danger || r.m.popup.focus != 0 /* red is for what stops the server */ {
			t.Errorf("%s: %+v, focus %d", lang, sheet, r.m.popup.focus)
		}
		r.fits(80, 24)
		r.pass(time.Second)
		r.keys("enter") // Cancel
		if r.m.popup != nil || s.batches() != 0 {
			t.Fatalf("%s: Cancel has turned it off", lang)
		}
		r.pass(time.Second)
		r.pressSave()
		r.shows(tt.title)
		r.keys("right")
		r.pass(time.Second)
		r.keys("enter")
		r.until("off", func() bool { return len(s.changes()) == 2 && r.m.settings.sending == nil })
		if c := s.changes(); c[0].Key != "white-list" || c[0].Value != "false" || c[1].Key != "difficulty" {
			t.Errorf("%+v", c)
		}
		r.shows("☐")
		r.toSetting("white-list")
		r.keys("space") // on again, without asking
		r.saves()
		if len(s.changes()) != 3 || r.m.popup != nil {
			t.Error("asks to turn it on")
		}

		r.toSetting("white-list")
		r.keys("space")
		r.toSetting("online-mode")
		r.keys("space")
		r.pass(time.Second)
		r.pressSave()
		r.shows(tt.both, tt.save)
		if sheet := r.m.popup.dialog.sheet(r.m); len(sheet.text) != 3 || r.m.popup.focus != 0 {
			t.Errorf("%s: %+v", lang, sheet)
		}
		r.fits(80, 24)
		r.keys("right")
		r.pass(time.Second)
		r.keys("enter")
		r.until("both off", func() bool { return len(s.changes()) == 5 && r.m.settings.sending == nil })
	}
}

// ui.language and ui.mouse are for this interface too, as soon as they are saved.
func TestLanguageAppliesNow(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 80, 24)
	r.toSetting("ui.language")
	r.keys("right", "right")
	r.shows("‹ Español ›", "Settings")
	r.saves()
	r.shows("Ajustes", "‹ Español ›", "Idioma", "↑↓ mover", "Rendimiento")
	r.keys("shift+tab")
	r.shows("6 Upda. [7 Ajust.]")
	r.keys("esc")
	r.toSetting("ui.mouse")
	if r.m.View().MouseMode != tea.MouseModeCellMotion {
		t.Fatal("no mouse to begin with")
	}
	r.keys("enter")
	if r.m.View().MouseMode != tea.MouseModeCellMotion {
		t.Fatal("the mouse is free before it is saved")
	}
	r.saves()
	r.until("the mouse is free", func() bool { return r.m.View().MouseMode == tea.MouseModeNone })
	r.shows("☐")
}

// The summary says how many changes wait for a restart.
func TestSummaryShowsPending(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string][]string{
		"en": {"To do", "2 changes of the settings wait for a restart"},
		"es": {"Pendiente", "2 cambios de los ajustes esperan a un reinicio"},
	} {
		s := newService()
		r := newRig(t, s, lang, 80, 24)
		r.shows(map[string]string{"en": "● Running", "es": "● En marcha"}[lang])
		if strings.Contains(r.text(), want[0]) {
			t.Errorf("%s: pending with nothing\n%s", lang, r.text())
		}
		s.change(func() { s.st.Pending = []string{"server.memory", "motd"} })
		r.shows(want...)
		r.fits(80, 24)
		s.change(func() { s.st.Pending = []string{"motd"} })
		r.shows(map[string]string{"en": "1 change of the settings waits for a restart", "es": "1 cambio de los ajustes espera a un reinicio"}[lang])
	}
}

// 3 opens the settings. In a field that is being written every letter is text, and no
// key of the settings changes the server.
func TestKeysInSettings(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.shows("● Running", "1-7 go straight in")
	r.keys("7")
	r.shows("Memory", "‹ 6 GB ›")
	if r.m.screen != settingsTab {
		t.Fatal("3 does not open the settings")
	}
	r.toSetting("motd")
	r.keys("enter")
	r.types("3e q2as")
	r.shows("El server de Pepe3e q2as")
	if r.m.screen != settingsTab || r.m.tabbing || r.m.left || r.m.settings.edit == nil {
		t.Fatal("a key of the tab was not text")
	}
	r.keys("esc")
	r.keys("esc", "esc")
	if r.m.screen != settingsTab || r.m.tabbing || r.m.settings.focus != "motd" {
		t.Error("Esc changes the tab")
	}

	// ↑↓ go from field to field; Tab and Shift+Tab never do. Without a draft Tab has
	// nowhere to go; Shift+Tab goes to the tabs, from any field.
	r.toSetting("server.stop_timeout")
	r.keys("tab")
	if r.m.settings.focus != "server.stop_timeout" || r.m.settings.button != noButton || r.m.tabbing {
		t.Errorf("Tab moves: on %s", r.m.settings.focus)
	}
	r.keys("shift+tab")
	r.shows("[7 Setti.]")
	r.keys("esc")
	if r.m.tabbing || r.m.screen != settingsTab || r.m.settings.focus != "server.stop_timeout" {
		t.Error("Esc does not come back to the same field")
	}
	r.keys("shift+tab", "left", "left", "left", "left", "left", "enter")
	r.shows("Console · live")
	r.keys("shift+tab", "7")
	r.shows("Warn players before a stop")
	r.keys("shift+tab", "left", "tab") // into what is open, whatever is chosen
	if r.m.screen != settingsTab || r.m.tabbing {
		t.Error("Tab on the tabs changes the tab, or does not go into it")
	}
	r.keys("shift+tab", "left", "left", "left", "left", "left")
	r.pass(time.Second) // a second Enter is not one held down
	r.keys("enter")
	r.shows("Console · live")
	r.keys("shift+tab", "right", "right", "right", "right", "right")
	r.pass(time.Second)
	r.keys("enter")
	r.shows("Warn players before a stop") // from the console the fifth one is the settings
	r.leaves()
	r.shows("● Running")
	r.keys("7")
	r.shows("Warn players before a stop")

	// The letters do nothing here, nor do the keys of other tabs: nothing is asked of
	// the service, which would be a command.
	for _, key := range []string{"a", "s", "r", "k", "m", "q", "e", "x", "ctrl+f", "ctrl+l", "pgup", "end"} {
		if _, cmd := r.m.Update(press(key)); cmd != nil || r.m.popup != nil || r.m.screen != settingsTab || r.m.left {
			t.Errorf("%s does something here", key)
		}
	}
	r.keys("ctrl+t")
	if r.m.mouse {
		t.Error("Ctrl+T does not turn the mouse off here")
	}
	r.keys("ctrl+c")
	if !r.quit && !r.m.left {
		t.Error("Ctrl+C does not quit")
	}
}

// Without colours, what is not saved, what waits for a restart and where the focus is
// are read in the text.
func TestSettingsNoColor(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 80, 24)
	colour := regexp.MustCompile(`\x1b\[[0-9;]*(3[0-8]|4[0-8]|9[0-7]|10[0-7])[;m]`)
	r.send(tea.ColorProfileMsg{Profile: colorprofile.ASCII})
	r.keys("right")
	r.shows("[‹ 7 GB ›]", "● Memory", "● 1 change not saved")
	if n := strings.Count(r.text(), "["); n != 1 {
		t.Errorf("%d brackets\n%s", n, r.text())
	}
	r.saves()
	r.toSetting("server.memory")
	r.shows("[‹ 7 GB ›]", "needs restart", "☐")
	r.toSetting("white-list")
	r.shows("☑")
	r.toSetting("server.memory")
	if c := colour.FindString(r.raw()); c != "" {
		t.Errorf("%q in %q", c, r.raw())
	}
	if n := strings.Count(r.text(), "["); n != 1 {
		t.Errorf("%d brackets\n%s", n, r.text())
	}
	r.toSetting("motd")
	r.keys("enter")
	r.shows("[› El server de Pepe")
	if n := strings.Count(r.text(), "["); n != 1 {
		t.Errorf("%d brackets\n%s", n, r.text())
	}
}

// A change from the game, or from a hand edit of the file, shows up as such.
func TestChangeFromOutside(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "es", 80, 24)
	s.settings(func(f *settingsFake) { f.put("difficulty", "hard", false) })
	r.toSetting("difficulty")
	r.shows("‹ Difícil ›", "! cambiado fuera de mcsctl")
	r.keys("left")
	r.saves()
	r.hides("cambiado fuera de mcsctl")

	// Somebody else, with mcsctl. The service writes the value, and then the history
	// says who: a value read before that is from outside until the history comes. If
	// the history came first, a read between the two would have the old value after
	// that event, as when the value is changed back by hand below.
	s.settings(func(f *settingsFake) { f.put("max-players", "12", true) })
	r.shows("‹ 12 ›", "! cambiado fuera de mcsctl")
	s.change(func() { s.st.History = []state.Event{event(0, "ana", "setting", "max-players=12")} })
	r.shows("‹ 12 ›", "! cambiado por ana")
	if strings.Contains(r.text(), "fuera de mcsctl") {
		t.Error(r.text())
	}

	// By hand after it: the history says nothing of that value, so it is not ana.
	s.settings(func(f *settingsFake) { f.put("max-players", "13", false) })
	r.shows("‹ 13 ›", "! cambiado fuera de mcsctl")
	r.hides("cambiado por ana")
	// Back to 12 by hand: ana gave it that value, but before it was last read.
	s.settings(func(f *settingsFake) { f.put("max-players", "12", false) })
	r.shows("‹ 12 ›", "! cambiado fuera de mcsctl")
	r.hides("cambiado por ana")
	// The history can come after the values: it is who changed it, once it is said.
	s.settings(func(f *settingsFake) { f.put("max-players", "14", true) })
	r.shows("‹ 14 ›", "! cambiado fuera de mcsctl")
	s.change(func() {
		s.st.History = append([]state.Event{event(-time.Second, "luis", "setting", "max-players=14")}, s.st.History...)
	})
	r.shows("‹ 14 ›", "! cambiado por luis")
}

// The history says what was changed, also outside mcsctl, and how many times in a row.
func TestSettingsInTheHistory(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string][]string{
		"en": {"ana changed max-players=10", "changed outside mcsctl: white-list=true", "the change by luis could not be applied: motd=Hi: all: permission denied ×3",
			"pepe edited server.properties", "pepe edited config.toml", "eva turned the whitelist on; administrators may be missing: Luis: permission denied", "a save of the settings was interrupted: config.toml is as it was before it"},
		"es": {"ana ha cambiado max-players=10", "cambiado fuera de mcsctl: white-list=true", "no se ha podido aplicar el cambio de luis: motd=Hi: all: permiso denegado ×3",
			"pepe ha editado server.properties", "pepe ha editado config.toml", "eva puso la whitelist, y pueden faltar administradores: Luis: permiso denegado", "se interrumpió un guardado de los ajustes: config.toml está como antes"},
	} {
		s := newService()
		s.st.History = []state.Event{
			event(time.Minute, "ana", "setting", "max-players=10"), event(2*time.Minute, "", "setting_game", "white-list=true"),
			{At: time.Now().Add(-3 * time.Minute), User: "luis", Action: "setting_failed", Count: 3,
				Detail: "motd=Hi: all: " + i18n.Embed(i18n.Message{Key: "error.other", Args: []string{"os.permission"}})},
			event(4*time.Minute, "pepe", "settings_file", "properties"), event(5*time.Minute, "pepe", "settings_file", "config"),
			event(6*time.Minute, "", "settings_undone", "config.toml"),
			event(7*time.Minute, "eva", "whitelist_failed", i18n.Embed(playersFailed("Luis", msg("os.permission")))),
		}
		r := newRig(t, s, lang, 100, 30)
		r.shows(want...)
		if strings.Contains(r.text(), "from the game") {
			t.Error(r.text())
		}
	}
}

// e opens server.properties in the editor, and saves it when it closes. What could
// not be saved stays where it was written.
func TestEditFile(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 80, 24)
	r.shows("Ctrl+E edit file")
	var opened []string
	write := func(text string) {
		r.m.settings.runEditor = func(c *exec.Cmd, done tea.ExecCallback) tea.Cmd {
			path := c.Args[len(c.Args)-1]
			opened = append(opened, path)
			if text != "" {
				must(t, os.WriteFile(path, []byte(text), 0o600))
			}
			return func() tea.Msg { return done(nil) }
		}
	}
	write("")
	r.keys("ctrl+e")
	r.shows("No changes; nothing was saved")
	if _, err := os.Stat(opened[0]); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy is left: %v", err)
	}

	s.settings(func(f *settingsFake) {
		f.answer = &api.Error{Code: 400, Msgs: []i18n.Message{msg("settings.bad_number", "max-players", "1", "1000")}}
	})
	write("max-players=0\n")
	r.keys("ctrl+e")
	r.shows("max-players must be a whole number from 1 to 1000", "What you wrote is kept in")
	kept, err := os.ReadFile(opened[1])
	if err != nil || string(kept) != "max-players=0\n" {
		t.Fatalf("%q %v", kept, err)
	}
	// Ctrl+E again goes on with what was written.
	s.settings(func(f *settingsFake) { f.answer = nil })
	write("max-players=5\n")
	r.keys("ctrl+e")
	r.shows("Saved")
	if opened[2] != opened[1] {
		t.Errorf("another copy: %v", opened)
	}
	s.mu.Lock()
	saved := slices.Clone(s.fake().saved)
	s.mu.Unlock()
	if len(saved) != 1 || saved[0].Content != "max-players=5\n" || saved[0].Revision != "properties1" {
		t.Errorf("%+v", saved)
	}
	if _, err := os.Stat(opened[2]); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy is left: %v", err)
	}

	// While the file is edited, somebody else changes it.
	r.m.settings.runEditor = func(c *exec.Cmd, done tea.ExecCallback) tea.Cmd {
		path := c.Args[len(c.Args)-1]
		opened = append(opened, path)
		must(t, os.WriteFile(path, []byte("motd=Mine\n"), 0o600))
		s.settings(func(f *settingsFake) { f.revs[settings.Properties]++ })
		return func() tea.Msg { return done(nil) }
	}
	r.keys("ctrl+e")
	r.shows("the file has changed", "What you wrote is kept in")
	if kept, err := os.ReadFile(opened[3]); err != nil || string(kept) != "motd=Mine\n" {
		t.Errorf("%q %v", kept, err)
	}
	os.RemoveAll(strings.TrimSuffix(opened[3], "/server.properties"))

	// What lets in whoever finds the server is said, and it stays said.
	s.settings(func(f *settingsFake) { f.files[api.SettingsProperties] = "white-list=true\nonline-mode=true\n" })
	write("white-list=false\nonline-mode=false\n")
	r.keys("ctrl+e")
	r.shows("Saved. Without checking accounts, anyone can join", "Without the whitelist, anyone who finds the server can join.")
	if !r.m.note.warn {
		t.Errorf("%+v", r.m.note)
	}
	r.pass(time.Hour)
	r.shows("Without the whitelist")
}

// Without a server there are only the settings of mcsctl, and it says why.
func TestSettingsWithoutServer(t *testing.T) {
	t.Parallel()
	s := newService()
	s.settings(func(f *settingsFake) {
		f.items = slices.DeleteFunc(f.items, func(it api.Setting) bool { s, _ := settings.Find(it.Key); return s.File == settings.Properties })
	})
	r := inSettings(t, s, "en", 80, 24)
	r.shows("Memory")
	r.toSetting("ui.language")
	r.shows("Language", "The settings of server.properties appear when there is a server: mcsctl setup")
	r.fits(80, 24)
	// It answers the key at once, with why, and asks the service for nothing.
	r.keys("ctrl+e")
	if !r.m.note.bad || !strings.Contains(r.m.note.text, "when there is a server") {
		t.Errorf("%+v", r.m.note)
	}
	if n := s.called("file properties"); n != 0 {
		t.Error("asks for a file that is not there")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// When the list scrolls, what is seen never begins with the end of a long name or note,
// without the setting that it is of.
func TestScrollNeverBeginsInAName(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{50, 12}, {60, 12}, {44, 10}, {80, 14}} {
		r := inSettings(t, newService(), "es", size[0], size[1])
		var labels []string
		for _, it := range settings.Catalog {
			labels = append(labels, r.m.p.T(it.Label), r.m.p.T(settings.GroupLabel(it.Group)))
		}
		gap := regexp.MustCompile(`\s{2,}`)
		check := func() {
			t.Helper()
			text := r.text()
			rows := strings.Split(text, "\n")
			for y, row := range rows {
				if !strings.Contains(row, "┌─") {
					continue
				}
				first := rows[y+1]
				if strings.Contains(first, "↑ ") {
					first = rows[y+2]
				}
				first = strings.TrimSpace(strings.Trim(strings.TrimSpace(first), "│"))
				begins := gap.Split(first, 2)[0]
				ok := first == "" || strings.ContainsRune("·✗!↻↓", []rune(first)[0]) || strings.HasPrefix(first, "[") ||
					slices.ContainsFunc(labels, func(l string) bool { return strings.HasPrefix(l, begins) })
				if !ok {
					t.Errorf("%v on %s: it begins in a name: %q\n%s", size, r.m.settings.focus, first, text)
				}
				break
			}
			r.fits(size[0], size[1])
		}
		wrapped := false
		for range len(settings.Catalog) {
			r.keys("down")
			check()
			wrapped = wrapped || slices.Contains(r.m.settings.going, true)
		}
		for range len(settings.Catalog) {
			r.keys("up")
			check()
		}
		if !wrapped && size[0] <= 60 {
			t.Errorf("%v: no name is long enough to go on in another row", size)
		}
	}
}

// toButton goes to a button of the draft with Tab, as a person would.
func (r *rig) toButton(b int) {
	r.t.Helper()
	for range 3 * len(settings.Catalog) {
		r.text() // drawn, as the terminal does after the keys
		if r.m.settings.button == b {
			return
		}
		r.keys("tab")
	}
	r.t.Fatalf("no focus on button %d\n%s", b, r.text())
}

// pressSave presses Save.
func (r *rig) pressSave() {
	r.t.Helper()
	r.toButton(saveButton)
	r.pass(time.Second)
	r.keys("enter")
}

// discards presses Discard.
func (r *rig) discards() {
	r.t.Helper()
	r.toButton(discardButton)
	r.pass(time.Second)
	r.keys("enter")
}

// saves presses Save, and waits for the answer.
func (r *rig) saves() {
	r.t.Helper()
	r.pressSave()
	if r.m.settings.sending == nil {
		r.t.Fatalf("nothing is being saved\n%s", r.text())
	}
	r.until("the answer", func() bool { return r.m.settings.sending == nil })
}

// batches is how many saves have been asked of the service.
func (s *service) batches() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fake().batches
}

// ←→ change the draft, which is saved all at once, and then says what waits for a
// restart. Nothing is saved before.
func TestArrowsMakeADraft(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 80, 24)
	r.toSetting("difficulty")
	r.keys("right", "right")
	r.shows("‹ Hard ›", "● 1 change not saved", "● Difficulty", "Save", "Discard")
	if s.batches() != 0 {
		t.Fatal("saved at once")
	}
	r.keys("left", "left") // as it is
	r.hides("not saved")
	r.hides("● Difficulty")
	r.hides("Discard")
	r.keys("right", "right")
	r.toSetting("server.memory")
	r.keys("right")
	r.shows("● 2 changes not saved", "● Memory", "‹ 7 GB ›")
	r.fits(80, 24)
	r.saves()
	want := []api.SettingChange{{Key: "server.memory", Value: "7G", Revision: "config1"}, {Key: "difficulty", Value: "hard", Revision: "properties1"}}
	if c := s.changes(); !slices.Equal(c, want) || s.batches() != 1 {
		t.Errorf("%+v in %d", c, s.batches())
	}
	r.toSetting("difficulty")
	r.shows("‹ Hard ›", "needs restart", "2 changes saved.", "2 changes wait for a restart. Ctrl+S to restart.")
	r.hides("not saved")
	r.toSetting("server.memory")
	r.shows("‹ 7 GB ›")
	r.hides("●  Memory")
	// The screen is too short for both.
	if n := strings.Count(r.text(), "needs restart"); n != 1 {
		t.Errorf("%d marks\n%s", n, r.text())
	}
	r.toSetting("server.warn_players")
	r.keys("left")
	r.saves()
	if c := s.changes(); c[len(c)-1].Value != "0s" {
		t.Errorf("%+v", c)
	}
}

// While a value is written, the arrows, Tab and Shift+Tab put it in the draft. The arrows
// go to the next field or the one before; Tab to Save, Shift+Tab to the tabs: never field
// by field. Nothing is saved.
func TestTabOnlyMoves(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 80, 24)
	next := func(key string) string {
		i := slices.IndexFunc(settings.Catalog, func(it settings.Item) bool { return it.Key == key })
		return settings.Catalog[i+1].Key
	}
	r.toSetting("motd")
	r.keys("enter")
	r.types("!")
	r.keys("tab")
	if r.m.settings.edit != nil || r.m.settings.focus != "motd" || r.m.settings.button != saveButton || r.m.settings.draft["motd"] != "El server de Pepe!" {
		t.Errorf("on %s, %v: %+v", r.m.settings.focus, r.m.settings.button, r.m.settings.draft)
	}
	r.keys("esc")
	if r.m.settings.button != noButton || r.m.settings.focus != "motd" {
		t.Errorf("Esc does not come back to the field: %s, %v", r.m.settings.focus, r.m.settings.button)
	}
	r.keys("enter")
	r.types("?")
	r.keys("up")
	if r.m.settings.edit != nil || r.m.settings.focus != "white-list" || r.m.settings.draft["motd"] != "El server de Pepe!?" {
		t.Errorf("on %s: %+v", r.m.settings.focus, r.m.settings.draft)
	}
	r.toSetting("motd")
	r.keys("enter")
	r.types("¿")
	r.keys("down")
	if r.m.settings.focus != next("motd") || r.m.settings.draft["motd"] != "El server de Pepe!?¿" {
		t.Errorf("on %s: %+v", r.m.settings.focus, r.m.settings.draft)
	}
	// Nothing changed: it only moves.
	r.toSetting("motd")
	r.keys("enter", "up")
	if r.m.settings.edit != nil || r.m.settings.focus != "white-list" || len(r.m.settings.draft) != 1 {
		t.Errorf("on %s: %+v", r.m.settings.focus, r.m.settings.draft)
	}
	// A value that is not valid goes to the draft too: saving says why.
	r.toSetting("max-players")
	r.keys("enter", "backspace", "backspace")
	r.types("0")
	r.keys("down")
	if r.m.settings.draft["max-players"] != "0" || r.m.settings.focus != next("max-players") {
		t.Errorf("on %s: %+v", r.m.settings.focus, r.m.settings.draft)
	}
	// From any field, Shift+Tab goes to the tabs.
	r.toSetting("view-distance")
	r.keys("enter", "backspace", "backspace")
	r.types("8")
	r.keys("shift+tab")
	if !r.m.tabbing || r.m.settings.draft["view-distance"] != "8" || r.m.screen != settingsTab {
		t.Errorf("tabs %v: %+v", r.m.tabbing, r.m.settings.draft)
	}
	r.keys("esc")
	r.shows("● 3 changes not saved")
	if s.batches() != 0 {
		t.Error("saved")
	}
}

// Discard puts back every value as the service has it, in one go, and reads them again.
func TestDiscard(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 80, 24)
	r.toSetting("difficulty")
	r.keys("right")
	r.toSetting("motd")
	r.keys("enter")
	r.types("!")
	r.keys("tab")
	r.toSetting("server.memory")
	r.keys("right")
	r.shows("● 3 changes not saved", "Discard")
	reads := func() int { s.mu.Lock(); defer s.mu.Unlock(); return s.fake().reads }
	before := reads()
	r.discards()
	r.shows("3 changes discarded: Memory, Server list message, Difficulty.")
	r.hides("not saved")
	r.hides("Discard")
	r.until("read again", func() bool { return reads() > before })
	if s.batches() != 0 || len(r.m.settings.draft) != 0 || r.m.settings.button != noButton {
		t.Errorf("%d, %+v", s.batches(), r.m.settings.draft)
	}
	r.toSetting("difficulty")
	r.shows("‹ Easy ›")
	r.toSetting("server.memory")
	r.shows("‹ 6 GB ›")
}

// Leaving the tab, opening the menu of the server or quitting with a draft asks first,
// with the focus on Cancel: save it, discard it, or stay.
func TestLeavingAsks(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 80, 24)
	asking := func() bool {
		if r.m.popup == nil {
			return false
		}
		_, ok := r.m.popup.dialog.(unsavedChanges)
		return ok
	}
	r.toSetting("difficulty")
	r.keys("right")
	r.keys("1")
	r.shows("Save the changes?", "1 change of the settings is not saved:", "● Difficulty", "Cancel", "Save", "Discard")
	r.fits(80, 24)
	if !asking() || r.m.popup.focus != 0 || r.m.screen != settingsTab {
		t.Fatal("not asked")
	}
	r.pass(time.Second)
	r.keys("enter") // Cancel
	if r.m.popup != nil || r.m.screen != settingsTab || len(r.m.settings.draft) != 1 {
		t.Fatal("Cancel has left")
	}

	// From the tabs too; Esc is Cancel.
	r.toSetting("server.memory")
	r.keys("shift+tab", "left")
	r.pass(time.Second)
	r.keys("enter")
	if !asking() {
		t.Fatal("not asked from the tabs")
	}
	r.keys("esc")
	if r.m.popup != nil || r.m.screen != settingsTab {
		t.Fatal("Esc has left")
	}
	r.keys("esc")

	// Discard, and go.
	r.keys("2")
	r.pass(time.Second)
	r.keys("right", "right")
	r.pass(time.Second)
	r.keys("enter")
	if r.m.screen != console || len(r.m.settings.draft) != 0 || s.batches() != 0 {
		t.Fatalf("on %v: %+v", r.m.screen, r.m.settings.draft)
	}

	// Save, and go once it is saved.
	r.keys("shift+tab", "7")
	r.toSetting("difficulty")
	r.keys("right")
	r.keys("1")
	r.pass(time.Second)
	r.keys("right")
	r.pass(time.Second)
	r.keys("enter")
	r.until("saved and gone", func() bool { return r.m.screen == summary })
	if c := s.changes(); len(c) != 1 || c[0].Value != "normal" {
		t.Errorf("%+v", c)
	}

	// What is not saved keeps it here.
	r.keys("7")
	r.toSetting("max-players")
	r.pass(time.Second)
	r.keys("enter", "backspace", "backspace", "0", "tab")
	r.keys("1")
	r.pass(time.Second)
	r.keys("right")
	r.pass(time.Second)
	r.keys("enter")
	r.until("refused", func() bool { return r.m.settings.sending == nil && r.m.settings.errs["max-players"] != "" })
	if r.m.screen != settingsTab || r.m.settings.focus != "max-players" || !strings.HasSuffix(r.m.note.text, "So you are still here.") {
		t.Errorf("on %v, %s: %q", r.m.screen, r.m.settings.focus, r.m.note.text)
	}
	r.discards()

	// Changed again while it was saved: it is asked again, not dropped.
	hold := make(chan struct{})
	s.settings(func(f *settingsFake) { f.hold = hold })
	r.toSetting("difficulty")
	r.keys("left")
	r.keys("1")
	r.pass(time.Second)
	r.keys("right")
	r.pass(time.Second)
	r.keys("enter")
	if r.m.settings.sending == nil {
		t.Fatal("not saving")
	}
	r.keys("right", "right")
	s.settings(func(f *settingsFake) { f.hold = nil })
	close(hold)
	r.until("asked again", func() bool { return r.m.settings.sending == nil && asking() })
	if r.m.screen != settingsTab || r.m.settings.draft["difficulty"] != "hard" {
		t.Fatalf("on %v: %+v", r.m.screen, r.m.settings.draft)
	}
	r.pass(time.Second)
	r.keys("right", "right")
	r.pass(time.Second)
	r.keys("enter") // Discard, and go
	if r.m.screen != summary {
		t.Fatalf("on %v", r.m.screen)
	}
	r.keys("7")

	// The menu of the server, to restart.
	r.toSetting("difficulty")
	r.keys("right")
	r.keys("ctrl+s")
	if !asking() {
		t.Fatal("not asked for the menu")
	}
	r.pass(time.Second)
	r.keys("right")
	r.pass(time.Second)
	r.keys("enter")
	r.until("the menu", func() bool {
		if r.m.popup == nil {
			return false
		}
		_, ok := r.m.popup.dialog.(menu)
		return ok
	})
	if c := s.changes(); len(c) != 3 || c[1].Value != "easy" || c[2].Value != "normal" {
		t.Errorf("%+v", c)
	}
	r.keys("esc")

	// Quitting: Ctrl+C again does not drop it.
	r.keys("left")
	for _, key := range []string{"ctrl+c", "ctrl+c", "q"} {
		r.keys(key)
		if !asking() || r.quit || r.m.left {
			t.Fatalf("%s: quits", key)
		}
	}
	r.pass(time.Second)
	r.keys("right", "right")
	r.pass(time.Second)
	r.keys("enter")
	if !r.quit && !r.m.left {
		t.Error("Discard does not quit")
	}
}

// Only Tab and Shift+Tab go to the buttons of the draft and through them: Tab goes to
// Save, from any setting; then Discard, and nothing after it. Shift+Tab goes back the
// same way. On the buttons ←→ choose, ↑↓ do nothing, Enter and Space press one and Esc goes back
// to the setting. Without a draft there are no buttons.
func TestDraftButtons(t *testing.T) {
	t.Parallel()
	for lang, tt := range map[string]struct{ save, discard, row, bar, edit string }{
		"en": {"Save", "Discard", "● 1 change not saved", "Enter save  Esc back", "Esc cancel"},
		"es": {"Guardar", "Descartar", "● 1 cambio sin guardar", "Enter guardar  Esc volver", "Esc cancelar"},
	} {
		s := newService()
		r := inSettings(t, s, lang, 80, 24)
		last := settings.Catalog[len(settings.Catalog)-1].Key
		at := func(button int, key string) {
			t.Helper()
			r.text()
			if r.m.settings.button != button || r.m.settings.focus != key {
				t.Fatalf("%s: on %d, %s; want %d, %s\n%s", lang, r.m.settings.button, r.m.settings.focus, button, key, r.text())
			}
		}
		// No draft: no buttons, and Tab stays on the last one.
		r.toSetting(last)
		r.keys("tab")
		at(noButton, last)
		r.hides(tt.discard)

		r.toSetting("difficulty")
		r.keys("right")
		r.shows(tt.row, tt.save, tt.discard)
		r.fits(80, 24)
		r.toSetting(last)
		r.keys("down") // ↓ does not go to them
		at(noButton, last)
		r.keys("tab")
		at(saveButton, last)
		if rows := strings.Split(r.text(), "\n"); !strings.Contains(rows[len(rows)-1], tt.bar) {
			t.Errorf("%s: the bar on a button\n%s", lang, r.text())
		}
		for _, key := range []string{"up", "down", "e", "left"} {
			r.keys(key)
			at(saveButton, last)
		}
		r.keys("right")
		at(discardButton, last)
		for _, key := range []string{"up", "down", "right", "tab", "tab"} { // nothing after it
			r.keys(key)
			at(discardButton, last)
		}
		r.keys("left")
		at(saveButton, last)
		r.keys("tab")
		at(discardButton, last)
		r.keys("shift+tab")
		at(saveButton, last)
		r.keys("shift+tab") // the zone before: the settings, where it came from
		at(noButton, last)
		r.keys("shift+tab")
		if !r.m.tabbing || r.m.screen != settingsTab {
			t.Fatalf("%s: Shift+Tab from the settings does not go to the tabs", lang)
		}
		r.keys("tab")
		at(noButton, last)
		if r.m.settings.draft["difficulty"] != "normal" || s.batches() != 0 || r.m.screen != settingsTab {
			t.Fatalf("%s: a key on a button has done something: %+v", lang, r.m.settings.draft)
		}
		// Esc goes back to where it came from, and never discards.
		r.keys("tab", "tab")
		r.keys("esc")
		at(noButton, last)
		if len(r.m.settings.draft) != 1 || r.m.screen != settingsTab {
			t.Fatalf("%s: Esc has discarded", lang)
		}
		// Without colour the brackets are only on the focus.
		r.send(tea.ColorProfileMsg{Profile: colorprofile.ASCII})
		r.keys("tab")
		r.shows("[ " + tt.save + " ]")
		if n := strings.Count(r.text(), "["); n != 1 {
			t.Errorf("%s: %d brackets\n%s", lang, n, r.text())
		}
		r.send(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
		// Enter presses it.
		r.pass(time.Second)
		r.keys("enter")
		r.until("saved", func() bool { return r.m.settings.sending == nil && len(s.changes()) == 1 })
		r.hides(tt.discard)
		at(noButton, last)

		// While a setting is written Esc is always in the bar, and nothing that loses the draft.
		r.toSetting("motd")
		r.keys("enter")
		r.types("!")
		rows := strings.Split(r.text(), "\n")
		if bar := rows[len(rows)-1]; !strings.Contains(bar, tt.edit) || strings.Contains(bar, tt.discard) {
			t.Errorf("%s: %q", lang, bar)
		}
		r.shows(tt.discard) // what is being written is a change
		r.keys("esc")
		r.hides(tt.discard)

		// A click presses it too.
		r.toSetting("difficulty")
		r.keys("left")
		r.text()
		page := r.m.page()
		i := slices.IndexFunc(page.zones, func(z zone) bool { return z.do == draftButton && z.button == discardButton })
		if i < 0 {
			t.Fatalf("%s: no zone", lang)
		}
		r.pass(time.Second)
		r.down(page.zones[i].x0+2, page.zones[i].y)
		r.up(page.zones[i].x0+2, page.zones[i].y)
		r.hides(tt.discard)
		if len(r.m.settings.draft) != 0 {
			t.Errorf("%s: not discarded by a click", lang)
		}
	}
}

// At 40x10 the number goes to the title and the row has only the buttons, which are
// always seen.
func TestDraftButtonsSmall(t *testing.T) {
	t.Parallel()
	for lang, title := range map[string]string{"en": "Settings · 1 not saved", "es": "Ajustes · 1 sin guardar"} {
		r := inSettings(t, newService(), lang, 40, 10)
		r.keys("right")
		r.shows(title)
		for range len(settings.Catalog) {
			r.keys("down")
			r.fits(40, 10)
			r.shows(map[string]string{"en": "Discard", "es": "Descartar"}[lang])
		}
		r.toButton(discardButton)
		r.fits(40, 10)
	}
}

// PgUp and PgDn go a page of settings at once, and stop at the ends, as ↑↓ do. The
// focus stays in sight, and never goes to a button.
func TestPageThroughSettings(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 40, 10)
	r.keys("right") // a draft, with its buttons
	r.text()
	first, last := settings.Catalog[0].Key, settings.Catalog[len(settings.Catalog)-1].Key
	r.keys("pgdown")
	if f := r.m.settings.focus; f == first || f == last {
		t.Errorf("PgDn goes to %s", f)
	}
	for range len(settings.Catalog) {
		r.keys("pgdown")
		r.fits(40, 10)
	}
	if r.m.settings.focus != last || r.m.settings.button != noButton {
		t.Errorf("on %s, %d", r.m.settings.focus, r.m.settings.button)
	}
	r.shows("Mouse")
	for range len(settings.Catalog) {
		r.keys("pgup")
	}
	if r.m.settings.focus != first || r.m.tabbing {
		t.Errorf("on %s", r.m.settings.focus)
	}
	r.shows("Memory")
}

// A click on a setting while a button of the draft has the focus takes the focus to the
// setting, wholly: no button is lit, and Enter then acts on the setting, never on Save.
func TestClickLeavesTheButtons(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 80, 24)
	r.toSetting("difficulty")
	r.keys("right")
	r.toButton(saveButton)
	r.click("El server de Pepe")
	if st := &r.m.settings; st.button != noButton || st.focus != "motd" || st.edit == nil || r.m.tabbing {
		t.Fatalf("button %d, focus %s, writing %v", st.button, st.focus, st.edit != nil)
	}
	r.pass(time.Second)
	r.keys("esc") // what was being written, and nothing else
	r.keys("enter")
	if s.batches() != 0 || r.m.settings.edit == nil || r.m.settings.button != noButton {
		t.Fatalf("Enter after the click: %d saves, %+v", s.batches(), r.m.settings.button)
	}
	r.keys("esc")
	r.toSetting("server-port") // scrolls, so that the game mode is in view
	r.click("Survival")
	r.pass(time.Second)
	r.keys("enter")
	if s.batches() != 0 || r.m.settings.focus != "gamemode" || r.m.settings.button != noButton {
		t.Fatalf("Enter after the click: %d saves, on %s %d", s.batches(), r.m.settings.focus, r.m.settings.button)
	}
}

// Enter acts on the setting with the focus, as on everything: a choice goes to the next
// one, and after the last back to the first; a box is marked or unmarked.
func TestEnterActsOnTheSetting(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 80, 24)
	r.toSetting("difficulty")
	for _, want := range []string{"normal", "hard", "peaceful", "easy"} {
		r.keys("enter")
		if got := r.m.settings.value(mustShown(t, r, "difficulty")); got != want {
			t.Fatalf("%s, want %s", got, want)
		}
	}
	r.toSetting("white-list")
	r.keys("enter")
	if r.m.settings.draft["white-list"] != "false" {
		t.Fatalf("%+v", r.m.settings.draft)
	}
}

func mustShown(t *testing.T, r *rig, key string) shownSetting {
	t.Helper()
	for _, row := range r.m.settings.rows() {
		if row.it.Key == key {
			return row
		}
	}
	t.Fatalf("no %s", key)
	return shownSetting{}
}

// The keys of the bar are for the frame that they are in: the first frame with a draft
// already says how to reach its buttons, and without one, at any size, how to move.
func TestBarOfTheFirstFrame(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{80, 24}, {40, 10}} {
		r := inSettings(t, newService(), "en", size[0], size[1])
		r.toSetting("difficulty")
		r.keys("right")
		rows := strings.Split(r.text(), "\n")
		if bar := rows[len(rows)-1]; !strings.Contains(bar, "Tab to Save") {
			t.Errorf("%v: %q\n%s", size, bar, r.text())
		}
		r.keys("left") // no draft
		rows = strings.Split(r.text(), "\n")
		if bar := rows[len(rows)-1]; strings.Contains(bar, "Tab to Save") || !strings.Contains(bar, "↑↓ move") {
			t.Errorf("%v: %q", size, bar)
		}
	}
}

// A read asked for before a save answered can be from before the save, whether of the
// values or of server.properties in the editor. It is not shown: the settings are read
// again, and those are shown.
func TestReadFromBeforeTheSave(t *testing.T) {
	t.Parallel()
	for _, file := range []bool{false, true} {
		s := newService()
		r := inSettings(t, s, "en", 80, 24)
		r.toSetting("difficulty")
		r.keys("right")
		// A status asks for the settings again, so one read can be under way, as here:
		// until it is answered, load asks for nothing and returns nil.
		r.run(r.m.settings.load(r.m))
		r.until("no read under way", func() bool { return !r.m.settings.asking })
		old := r.m.settings.load(r.m)().(settingsMsg) // asked before the save, and answered with what was
		if file {
			r.send(fileSavedMsg{})
		} else {
			saved := r.m.settings.send(r.m, r.m.settings.draft, nil)().(savedMsg)
			saved.serr = errors.New("no answer") // the read after the save
			r.send(saved)
		}
		reads := s.called("settings")
		r.m.settings.data.Config = "as it was" // to tell whether the read from before is shown
		r.send(old)
		if r.m.settings.data.Config != "as it was" {
			t.Errorf("file %v: the read from before is shown", file)
		}
		r.until("read again", func() bool { return s.called("settings") > reads && !r.m.settings.asking })
		if r.m.settings.data.Config == "as it was" {
			t.Errorf("file %v: not read again", file)
		}
	}
}

// While the service cannot be reached the settings are not shown, and their keys do
// nothing: no draft, no writing, no button, nothing asked.
func TestSettingsKeysWithoutTheService(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inSettings(t, s, "en", 80, 24)
	r.toSetting("difficulty")
	s.change(func() { s.err = errors.New("down") })
	r.until("offline", func() bool { return !r.m.online() })
	calls := len(s.all())
	for _, key := range []string{"right", "left", "space", "enter", "down", "pgdown", "tab", "ctrl+o", "ctrl+e"} {
		r.keys(key)
		if st := &r.m.settings; len(st.draft) != 0 || st.edit != nil || st.button != noButton || st.focus != "difficulty" || r.m.popup != nil {
			t.Fatalf("%s: draft %v, writing %v, button %d, focus %s", key, st.draft, st.edit != nil, st.button, st.focus)
		}
	}
	for _, c := range s.all()[calls:] {
		if !strings.HasPrefix(c, "status") {
			t.Errorf("asked %q", c)
		}
	}
}

// A setting of text takes what is typed at once, digits too. ↓ leaves it with what was
// written in the draft; Esc, while writing, leaves it as it was.
func TestTextSettingTakesTyping(t *testing.T) {
	t.Parallel()
	// The bar does not say that Enter is needed first: what is typed is written.
	es := inSettings(t, newService(), "es", 80, 24)
	es.toSetting("motd")
	es.shows("Enter escribir")
	es.hides("Enter editar")
	r := inSettings(t, newService(), "en", 80, 24)
	r.toSetting("motd")
	r.shows("Enter write")
	r.keys("backspace", "4", "2")
	if e := r.m.settings.edit; e == nil || e.input.Value() != "El server de Pep42" {
		t.Fatalf("not written: %+v", e)
	}
	r.keys("esc")
	if r.m.settings.edit != nil || len(r.m.settings.draft) != 0 || r.m.settings.focus != "motd" {
		t.Errorf("Esc: draft %v, focus %s", r.m.settings.draft, r.m.settings.focus)
	}
	r.keys("x", "down")
	if got := r.m.settings.draft["motd"]; got != "El server de Pepex" || r.m.settings.focus == "motd" {
		t.Errorf("↓: draft %q, focus %s", got, r.m.settings.focus)
	}
}

// Every time of the catalog has steps for the arrows, all of them valid.
func TestEveryDurationSteps(t *testing.T) {
	t.Parallel()
	for _, it := range settings.Catalog {
		if it.Kind != settings.Duration {
			continue
		}
		steps := durationSteps[it.Key]
		if len(steps) < 3 {
			t.Errorf("%s: steps %v", it.Key, steps)
			continue
		}
		for i, step := range steps {
			now := config.FormatDuration(step)
			if err := it.Check(now, 0); err != nil {
				t.Errorf("%s: %s: %v", it.Key, now, err)
			}
			if i == 0 {
				continue
			}
			before := config.FormatDuration(steps[i-1])
			if up, down := nextDuration(it.Key, before, 1), nextDuration(it.Key, now, -1); up != now || down != before {
				t.Errorf("%s: from %s up to %q, from %s down to %q", it.Key, before, up, now, down)
			}
		}
	}
}

func TestArrowsChangeTheTimesOfTheUpdates(t *testing.T) {
	t.Parallel()
	r := inSettings(t, newService(), "en", 100, 60)
	r.m.settings.focus = "updates.start_timeout"
	r.keys("right", "left")
	r.shows("Undo an update if not started in", "the backup is put back")
	for key, want := range map[string][2]string{"updates.check_every": {"24h", "12h"}, "updates.start_timeout": {"1h", "30m"}} {
		r.m.settings.focus = key
		r.keys("right")
		if got := r.m.settings.draft[key]; got != want[0] {
			t.Errorf("%s →: %q, want %q", key, got, want[0])
		}
		r.keys("left")
		if got, ok := r.m.settings.draft[key]; ok && got != want[1] {
			t.Errorf("%s ←: %q, want %q", key, got, want[1])
		}
	}
}

func TestBackupDurationsStep(t *testing.T) {
	t.Parallel()
	// "" means there is no further step in that direction.
	for _, tt := range []struct {
		key, now string
		dir      int
		want     string
	}{
		{"backups.every", "24h", 1, "48h"}, {"backups.every", "24h", -1, "12h"}, {"backups.every", "1h", -1, "0s"},
		{"backups.every", "168h", 1, ""}, {"backups.warn_players", "30s", 1, "1m"}, {"updates.check_every", "30m", 1, "1h"},
	} {
		if got := nextDuration(tt.key, tt.now, tt.dir); got != tt.want {
			t.Errorf("%s %s %d: %q, want %q", tt.key, tt.now, tt.dir, got, tt.want)
		}
	}
}

func TestEditedRemovesItsFolderOnReadError(t *testing.T) {
	r := newRig(t, newService(), "en", 100, 30)
	dir := t.TempDir()
	k := keptFile{dir: dir, path: filepath.Join(dir, "server.properties")}
	s := newSettings(r.s)
	s.edited(r.m, editedMsg{k: k})
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the folder is still there: %v", err)
	}
}

// Turning the whitelist on says who is playing and could not join again; it is asked only if
// there is somebody, or if that cannot be known.
func TestWhitelistOnSaysWhoIsLeftOut(t *testing.T) {
	t.Parallel()
	type words struct{ title, one, two, unknown, cancel, save, both, opens string }
	in := map[string]words{
		"en": {"Turn on the whitelist?", "Marta is playing and is not in the whitelist. They will not be able to join again once it applies.",
			"These are playing and are not in the whitelist: Marta, Eva. They will not be able to join again once it applies.",
			"It cannot be known who is playing without being in the whitelist. They will not be able to join again once it applies.",
			"Cancel", "Save", "Save the changes?", "Without checking accounts"},
		"es": {"¿Poner la whitelist?", "Está jugando y no está en la whitelist: Marta. No podrá volver a entrar cuando se aplique.",
			"Están jugando y no están en la whitelist: Marta, Eva. No podrán volver a entrar cuando se aplique.",
			"No se puede saber quién está jugando sin estar en la whitelist. No podrá volver a entrar cuando se aplique.",
			"Cancelar", "Guardar", "¿Guardar los cambios?", "Sin comprobar cuentas"},
	}
	start := func(lang string, w, h int, set func(s *service)) (*service, *rig) {
		s := newService()
		s.settings(func(f *settingsFake) { f.item("white-list").Value = "false" })
		s.roster = api.PlayerList{OnlineKnown: true, Players: []api.Player{
			{Name: "Ana", Online: true, Level: 1}, {Name: "Luis", Online: true, Listed: true}, {Name: "Pepe"}, {Name: "Marta", Online: true},
		}}
		s.change(func() { set(s) })
		r := inSettings(t, s, lang, w, h)
		r.toSetting("white-list")
		r.keys("space")
		return s, r
	}
	two := func(s *service) { s.roster.Players = append(s.roster.Players, api.Player{Name: "Eva", Online: true}) }
	for lang, say := range in {
		for name, tt := range map[string]struct {
			set  func(s *service)
			want string
		}{
			"one":             {func(*service) {}, say.one},
			"two":             {two, say.two},
			"not known":       {func(s *service) { s.roster.OnlineKnown = false }, say.unknown},
			"no list":         {func(s *service) { s.fails["roster"] = api.Fail(404, "api.old_service") }, say.unknown},
			"a broken file":   {func(s *service) { s.roster.Problems = []i18n.Message{msg("players.unreadable", "/srv/ops.json", "x")} }, say.unknown},
			"all have access": {func(s *service) { s.roster.Players = s.roster.Players[:3] }, ""},
			"it is on there":  {func(s *service) { s.roster.Whitelist = true }, ""},
			"stopped":         {func(s *service) { s.roster.OnlineKnown = false }, ""},
		} {
			s, r := start(lang, 80, 24, tt.set)
			if name == "stopped" {
				s.change(func() { s.st.Phase = "stopped" })
				r.until("stopped", func() bool { return r.m.phase() == "stopped" })
			}
			r.toSetting("difficulty")
			r.keys("right") // saved with it
			r.pressSave()
			if tt.want == "" {
				r.until(name+": saved without asking", func() bool { return s.batches() == 1 && r.m.settings.sending == nil })
				if r.m.popup != nil || len(s.changes()) != 2 {
					t.Errorf("%s %s: %+v\n%s", lang, name, s.changes(), r.text())
				}
				continue
			}
			r.shows(say.title)
			if sheet := r.m.popup.dialog.sheet(r.m); sheet.text[0].text != tt.want || sheet.danger || r.m.popup.focus != 0 || !slices.Equal(r.buttons(), []string{say.cancel, say.save}) {
				t.Errorf("%s %s: %+v", lang, name, sheet)
			}
			for _, size := range [][2]int{{30, 20}, {80, 24}} {
				r.send(window(size[0], size[1]))
				r.fits(size[0], size[1])
				if len(r.buttons()) != 2 {
					t.Errorf("%s %s: it does not fit\n%s", lang, name, r.text())
				}
			}
			r.press(say.cancel)
			if r.m.popup != nil || s.batches() != 0 || len(r.m.settings.draft) != 2 {
				t.Fatalf("%s %s: Cancel saves", lang, name)
			}
			r.pass(time.Second)
			r.pressSave()
			r.shows(say.title)
			r.press(say.save)
			r.until(name+": saved", func() bool { return s.batches() == 1 && r.m.settings.sending == nil })
			if c := s.changes(); len(c) != 2 || c[0].Key != "white-list" || c[0].Value != "true" || r.m.popup != nil {
				t.Errorf("%s %s: %+v", lang, name, c)
			}
		}

		// With what lets others in, one pop-up; and then what was going to be done.
		for _, size := range [][2]int{{80, 24}, {30, 20}} {
			s, r := start(lang, size[0], size[1], func(s *service) {
				for i := range 30 {
					s.roster.Players = append(s.roster.Players, api.Player{Name: "Longest_Name_" + strconv.Itoa(100+i), Online: true})
				}
			})
			r.toSetting("online-mode")
			r.keys("space")
			r.act(func(m *model) tea.Cmd {
				return m.settings.save(m, func(m *model) tea.Cmd { m.screen = summary; return nil })
			})
			r.until("the question", func() bool { return len(r.buttons()) == 2 })
			sheet := r.m.popup.dialog.sheet(r.m)
			if sheet.title != say.both || !strings.HasPrefix(sheet.text[0].text, say.opens) || !strings.Contains(sheet.text[1].text, "Marta, Longest_Name_100") {
				t.Errorf("%s: %+v", lang, sheet)
			}
			r.fits(size[0], size[1])
			r.press(say.save)
			r.until("saved, and on", func() bool { return s.batches() == 1 && r.m.screen == summary })
		}
	}
}

// What is saved is what there was at the key, also if who plays has to be read first.
func TestSaveIsWhatThereWasAtTheKey(t *testing.T) {
	t.Parallel()
	begin := func(leaves bool, also ...string) (*service, *rig, func()) {
		s := newService()
		s.settings(func(f *settingsFake) { f.item("white-list").Value = "false" })
		s.roster = api.PlayerList{OnlineKnown: true}
		if leaves {
			s.roster.Players = []api.Player{{Name: "Marta", Online: true}}
		}
		hold := make(chan struct{})
		s.waits["roster"] = hold
		r := inSettings(t, s, "en", 80, 24)
		for _, key := range append(also, "white-list") {
			r.toSetting(key)
			r.keys("space")
		}
		r.pressSave()
		if r.m.settings.sending == nil {
			t.Fatal("not saving")
		}
		return s, r, func() { close(hold) }
	}
	for _, leaves := range []bool{true, false} {
		// Something else is changed meanwhile: it waits for its own Save.
		s, r, answer := begin(leaves)
		r.toSetting("difficulty")
		r.keys("right")
		later := r.m.settings.draft["difficulty"]
		r.toSetting("online-mode")
		r.keys("space")
		answer()
		if leaves {
			r.shows("Turn on the whitelist?")
			if got := r.text(); strings.Contains(got, "Without checking accounts") {
				t.Errorf("it asks for what was not saved:\n%s", got)
			}
			r.press("Save")
		}
		r.until("saved", func() bool { return s.batches() == 1 && r.m.settings.sending == nil })
		if c := s.changes(); len(c) != 1 || c[0].Key != "white-list" || c[0].Value != "true" {
			t.Errorf("saved %+v", c)
		}
		if d := r.m.settings.draft; len(d) != 2 || later == "" || d["difficulty"] != later || d["online-mode"] != "false" {
			t.Errorf("the draft is %v", d)
		}

		// The same setting is changed meanwhile: nothing is saved.
		s, r, answer = begin(leaves)
		r.toSetting("difficulty")
		r.keys("right")
		later = r.m.settings.draft["difficulty"]
		r.toSetting("white-list")
		r.keys("space")
		answer()
		r.shows("Nothing was saved")
		if d := r.m.settings.draft; r.m.popup != nil || r.m.settings.sending != nil || s.batches() != 0 || len(d) != 1 || d["difficulty"] != later {
			t.Errorf("saved %+v, the draft is %v\n%s", s.changes(), d, r.text())
		}
	}

	// A question, of either kind, does not take the keys of who writes.
	for _, ask := range []func() (*service, *rig, func()){
		func() (*service, *rig, func()) { return begin(true) },
		func() (*service, *rig, func()) { return begin(false, "online-mode") },
	} {
		s, r, answer := ask()
		r.toSetting("motd")
		r.keys("x")
		answer()
		r.shows("Nothing was saved: you were changing the settings meanwhile")
		r.keys("y")
		if r.m.popup != nil || s.batches() != 0 || r.m.settings.edit == nil || !strings.HasSuffix(r.m.settings.edit.input.Value(), "xy") || r.m.settings.draft["white-list"] != "true" {
			t.Errorf("saved %+v, the draft is %v\n%s", s.changes(), r.m.settings.draft, r.text())
		}
		// Nor the place of a pop-up that came by itself.
		s, r, answer = ask()
		r.act(func(m *model) tea.Cmd { return m.open(menu{}) })
		other := r.m.popup
		answer()
		r.until("the answer", func() bool { return r.m.settings.sending == nil })
		if other == nil || r.m.popup != other || s.batches() != 0 || r.m.settings.draft["white-list"] != "true" ||
			r.m.note.text != "Nothing was saved: something else was open. Save again." {
			t.Errorf("saved %+v, %q\n%s", s.changes(), r.m.note.text, r.text())
		}
	}
	// Without a question it is saved, and what is being written goes on.
	s, r, answer := begin(false)
	r.toSetting("motd")
	r.keys("x")
	answer()
	r.until("saved", func() bool { return s.batches() == 1 && r.m.settings.sending == nil })
	if c := s.changes(); len(c) != 1 || r.m.settings.edit == nil {
		t.Errorf("saved %+v\n%s", c, r.text())
	}
}
