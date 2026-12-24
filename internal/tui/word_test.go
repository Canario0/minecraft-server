// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/settings"
	"github.com/Canario0/minecraft-server/internal/state"
)

// wordsFake is what the service answers about restoring and deleting the server. It is
// used with service.mu held.
type wordsFake struct {
	restore    api.RestorePlan // its Backup is the one that is asked about
	restoreErr error
	remove     api.DeletePlan
	removeErr  error
	restores   []api.RestoreRequest
	deletes    []api.DeleteRequest
	plans      []string
	steps      []api.Progress // what a restore or a deletion says before it waits
}

func (s *service) wordy() *wordsFake {
	if s.words == nil {
		s.words = &wordsFake{}
	}
	return s.words
}

func (s *service) RestorePlan(ctx context.Context, id string) (api.RestorePlan, error) {
	if err := s.do(ctx, "restore plan"); err != nil {
		return api.RestorePlan{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.wordy()
	f.plans = append(f.plans, "restore "+id)
	plan := f.restore
	if i := s.backs().index(id); i >= 0 {
		plan.Backup = s.backs().items[i]
	}
	return plan, f.restoreErr
}

func (s *service) Restore(ctx context.Context, r api.RestoreRequest, on func(api.Progress)) error {
	s.mu.Lock()
	f := s.wordy()
	f.restores = append(f.restores, r)
	steps := slices.Clone(f.steps)
	s.mu.Unlock()
	for _, p := range steps {
		on(p)
	}
	return s.do(ctx, "restore")
}

func (s *service) DeletePlan(ctx context.Context) (api.DeletePlan, error) {
	if err := s.do(ctx, "delete plan"); err != nil {
		return api.DeletePlan{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.wordy()
	f.plans = append(f.plans, "delete")
	return f.remove, f.removeErr
}

func (s *service) DeleteServer(ctx context.Context, r api.DeleteRequest, on func(api.Progress)) error {
	s.mu.Lock()
	f := s.wordy()
	f.deletes = append(f.deletes, r)
	steps := slices.Clone(f.steps)
	s.mu.Unlock()
	for _, p := range steps {
		on(p)
	}
	return s.do(ctx, "delete")
}

func (s *service) restoreRequests() []api.RestoreRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.wordy().restores)
}

func (s *service) deleteRequests() []api.DeleteRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.wordy().deletes)
}

func (s *service) planCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.wordy().plans)
}

// bar is the row of keys, without the spaces between them.
func (r *rig) bar() string {
	rows := strings.Split(r.plain(), "\n")
	return strings.Join(strings.Fields(rows[len(rows)-1]), " ")
}

// goesToCancel is whether the focus is on the field of the pop-up: Enter there moves it.
func (r *rig) goesToCancel() bool { return strings.Contains(r.bar(), "Enter go to Cancel") }

// toRestore opens the window that restores the backup of a row of the tab.
func toRestore(t *testing.T, s *service, lang string, w, h int, keys ...string) *rig {
	t.Helper()
	r := inBackups(t, s, lang, w, h)
	r.keys(keys...)
	r.keys("enter")
	r.until("the menu", func() bool { return r.m.popup != nil })
	r.pass(time.Second)
	r.keys("down")
	r.pass(time.Second)
	r.keys("enter")
	return r
}

// toDelete walks the menu of the server to its last entry, Delete server…, and presses it.
// It returns that entry.
func (r *rig) toDelete() button {
	r.t.Helper()
	r.keys("ctrl+s")
	r.until("the menu", func() bool { return r.m.popup != nil })
	buttons := r.m.popup.dialog.sheet(r.m).buttons
	for range len(buttons) - 1 {
		r.pass(time.Second)
		r.keys("down")
	}
	r.pass(time.Second)
	r.keys("enter")
	return buttons[len(buttons)-1]
}

// opened waits for a window, and for the moment when Tab and Enter count in it.
func (r *rig) opened(text ...string) {
	r.t.Helper()
	r.shows(text...)
	r.pass(time.Second)
}

const restoreTitle = "Restore backup"

// otherVersion is a service whose last backup is of another version: its restore asks for it.
func otherVersion() *service {
	s := newService()
	typical(s)
	s.wordy().restore = api.RestorePlan{Confirm: "26.2", Current: &api.Found{}, NoBackup: &api.BackupPlan{}}
	return s
}

func TestRestoreAsksTheVersion(t *testing.T) {
	t.Parallel()
	s := otherVersion()
	id := s.backs().items[2].ID
	r := toRestore(t, s, "en", 80, 24, "end")
	r.opened(restoreTitle, "This backup is of 26.2", "Type 26.2 to continue:")
	if !r.goesToCancel() {
		t.Fatalf("the focus is not on the field: %q", r.bar())
	}
	r.types("26.3")
	r.shows("[ 26.3")
	r.keys("tab", "right")
	r.pass(time.Second)
	r.done(func() { r.keys("enter") })
	r.shows("Type 26.2 first")
	if got := s.restoreRequests(); len(got) != 0 {
		t.Fatalf("restored with the wrong word: %v", got)
	}
	r.keys("backspace", "backspace", "backspace", "backspace")
	r.types("26.2")
	r.hides("Type 26.2 first")
	r.keys("tab", "right")
	r.pass(time.Second)
	r.keys("enter")
	r.until("the request", func() bool { return len(s.restoreRequests()) == 1 })
	if got := s.restoreRequests()[0]; got.Confirm != "26.2" || got.Backup != id || got.ID == "" {
		t.Errorf("asked for %+v", got)
	}
}

func TestEnterInTheFieldNeverConfirms(t *testing.T) {
	t.Parallel()
	s := otherVersion()
	r := toRestore(t, s, "en", 80, 24, "end")
	r.opened("Type 26.2 to continue:")
	r.types("26.2")
	r.pass(time.Second)
	r.done(func() { r.keys("enter") })
	if r.goesToCancel() || !strings.Contains(r.plain(), "[ Cancel ]") {
		t.Fatalf("the focus did not go to Cancel\n%s", r.plain())
	}
	r.pass(time.Second)
	r.done(func() { r.keys("enter") }) // Cancel
	if got := s.restoreRequests(); len(got) != 0 || r.m.popup != nil {
		t.Errorf("Enter in the field restored %v, or the window stays", got)
	}
}

func TestDigitsAndLettersAreText(t *testing.T) {
	t.Parallel()
	s := otherVersion()
	r := toRestore(t, s, "en", 80, 24, "end")
	r.opened("Type 26.2 to continue:")
	r.types("14sy")
	r.shows("[ 14sy")
	if r.m.screen != backupsTab || r.m.popup == nil || len(s.restoreRequests()) != 0 {
		t.Errorf("a letter did something: tab %v", r.m.screen)
	}
}

func TestEscInTheField(t *testing.T) {
	t.Parallel()
	s := otherVersion()
	r := toRestore(t, s, "en", 80, 24, "end")
	r.opened("Type 26.2 to continue:")
	r.types("26")
	r.keys("esc")
	r.hides("[ 26")
	r.shows("Type 26.2 to continue:")
	r.keys("esc")
	if r.m.popup != nil {
		t.Errorf("Esc on an empty field does not close it")
	}
}

func TestRestoreSameVersionNoField(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	s.wordy().restore = api.RestorePlan{Current: &api.Found{}, NoBackup: &api.BackupPlan{}}
	r := toRestore(t, s, "en", 80, 24)
	r.shows(restoreTitle, "☐ Back up what there is now first", "What there is now is lost once the restored server starts.", "What was played since then is lost")
	if r.says("Type") || !strings.Contains(r.plain(), "[ Cancel ]") {
		t.Fatalf("there is a field, or the focus is not on Cancel\n%s", r.plain())
	}
	r.keys("right")
	r.pass(time.Second)
	r.keys("enter")
	r.until("the request", func() bool { return len(s.restoreRequests()) == 1 })
	if got := s.restoreRequests()[0]; got.Confirm != "" || got.Backup != s.backs().items[0].ID || !got.NoBackup {
		t.Errorf("asked for %+v", got)
	}
}

// The box is above the harmless place where the focus begins; only Space, Enter and a
// click on it change it, and what is typed stays.
func TestRestoreBackupFirstBox(t *testing.T) {
	t.Parallel()
	for lang, words := range map[string]struct{ off, on, lost, saved, typed string }{
		"en": {"☐ Back up what there is now", "☑ Back up what there is now", "What there is now is lost once", "A copy of the current state is saved first.", "Type 26.2 to continue:"},
		"es": {"☐ Hacer antes una copia", "☑ Hacer antes una copia", "Lo que hay ahora se pierde", "Antes se guarda una copia del estado actual.", "Escribe 26.2 para continuar:"},
	} {
		for _, confirm := range []string{"", "26.2"} {
			s := newService()
			restorable(confirm)(s)
			r := toRestore(t, s, lang, 80, 24, "end")
			r.opened(words.off, words.lost)
			if confirm != "" {
				r.shows(words.typed)
				r.types("26.2")
				r.shows("[ 26.2")
			}
			r.fits(80, 24)
			if confirm != "" { // elsewhere it does not mark it: on a button, it presses that
				r.done(func() { r.types(" ") })
			}
			r.shows(words.off)
			r.keys("shift+tab")
			if bar := r.bar(); !strings.HasPrefix(bar, map[string]string{"en": "Space mark", "es": "Space marcar"}[lang]) {
				t.Errorf("the bar on the box: %q", bar)
			}
			if !strings.Contains(r.plain(), "["+words.off) {
				t.Errorf("the focus is not seen on the box\n%s", r.plain())
			}
			for _, key := range []string{"space", "enter"} {
				r.keys(key)
				r.shows(words.on, words.saved)
				r.hides(words.lost)
				r.keys(key)
				r.shows(words.off, words.lost)
			}
			r.pass(time.Second)
			r.click(words.off)
			r.shows(words.on, words.saved)
			r.fits(80, 24)
			if confirm != "" {
				r.shows("[ 26.2")
				r.keys("down")
			}
			r.keys("down", "right")
			r.pass(time.Second)
			r.keys("enter")
			r.until("the request", func() bool { return len(s.restoreRequests()) == 1 })
			if got := s.restoreRequests()[0]; got.NoBackup || got.Confirm != confirm {
				t.Errorf("asked for %+v", got)
			}
		}
	}
}

// A click for something else, as the pop-up opens, does not mark the box.
func TestRestoreBoxTooSoon(t *testing.T) {
	t.Parallel()
	s := newService()
	restorable("")(s)
	r := toRestore(t, s, "en", 80, 24)
	r.shows(restoreTitle)
	r.click("☐ Back up")
	r.shows("Too soon", "☐ Back up")
}

// A backup before that cannot be made is refused as it is chosen, with its own offer of
// room, and the restore without it goes on.
func TestRestoreBackupFirstRefused(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		for _, size := range [][2]int{{80, 24}, {40, 12}} {
			s := otherVersion()
			old := []string{s.backs().items[1].ID}
			short := msg("backup.no_space", "/var/lib/mcsctl/backups", i18n.Size(2<<30), i18n.Size(1<<30), i18n.Size(2<<30))
			s.wordy().restore.Problems, s.wordy().restore.Free = []i18n.Message{short}, &api.FreeOffer{IDs: old, Bytes: 409 << 20}
			r := toRestore(t, s, lang, size[0], size[1], "end")
			free := map[string]string{"en": "Delete old backups…", "es": "Borrar backups antiguos…"}[lang]
			reason := map[string]string{"en": "There is not enough room in", "es": "No hay sitio suficiente en"}[lang]
			r.opened("☐")
			if r.says(reason) || r.says(free) {
				t.Fatalf("it is refused before it is chosen\n%s", r.text())
			}
			r.types("26.2")
			r.keys("shift+tab", "space")
			r.shows("☑", reason, free)
			r.fits(size[0], size[1])
			for _, b := range r.m.popup.dialog.sheet(r.m).buttons {
				if b.danger {
					t.Errorf("%s: it can be restored: %+v", lang, b)
				}
			}
			r.keys("space")
			r.shows("☐", "[ 26.2")
			r.keys("space")
			r.shows("☑")
			r.keys("down", "down")
			r.pass(time.Second)
			r.keys("enter")
			r.shows("409 MB")
			s.change(func() { s.wordy().restore.Problems, s.wordy().restore.Free = nil, nil })
			r.keys("right")
			r.pass(time.Second)
			r.keys("enter")
			r.until("freed", func() bool { return len(s.freedBackups()) == 1 })
			if got := s.freedBackups()[0]; !slices.Equal(got, old) {
				t.Errorf("freed %v, not %v", got, old)
			}
			r.opened("☑", "26.2") // still chosen
			if r.says(reason) || len(s.restoreRequests()) != 0 {
				t.Errorf("%v\n%s", s.restoreRequests(), r.text())
			}
		}
	}
}

// What no backup has is said with its folder, whatever the box says, before what can be
// left out where there is no room.
func TestPopupsSayWhatNoBackupHas(t *testing.T) {
	t.Parallel()
	unsaved := []api.SetAside{{Dir: "/var/lib/mcsctl/minecraft/.mcsctl/restore-20261216-101500-ABCDE-old", At: time.Now()},
		{Dir: "/var/lib/mcsctl/minecraft/.mcsctl/restore-20261215-101500-ABCDE-old"}}
	for _, lang := range []string{"en", "es"} {
		for _, size := range [][2]int{{80, 24}, {40, 24}, {40, 10}} {
			said := func(r *rig) {
				t.Helper()
				r.fits(size[0], size[1])
				all, x := "", (size[0]-min(size[0], popupWidth))/2
				for _, row := range strings.Split(r.text(), "\n") { // only what is in the pop-up
					cells := []rune(pad(row, size[0]))
					all += strings.NewReplacer("│", "", " ", "").Replace(string(cells[x : len(cells)-x]))
				}
				if strings.Contains(all, map[string]string{"en": "toosmall", "es": "demasiadopequeña"}[lang]) {
					if size[1] >= 24 {
						t.Errorf("%s %v: it does not fit\n%s", lang, size, r.text())
					}
					return // nothing can be pressed
				}
				for _, a := range unsaved {
					if !strings.Contains(all, a.Dir) {
						t.Errorf("%s %v: no %s in\n%s", lang, size, a.Dir, r.text())
					}
				}
				if !strings.Contains(all, map[string]string{"en": "Nobackupthatcanbereadhasit", "es": "Ningúnbackupquesepuedaleerlotiene"}[lang]) {
					t.Errorf("%s %v: it does not say that it is lost\n%s", lang, size, r.text())
				}
			}
			s := otherVersion()
			s.wordy().restore.Unsaved = unsaved
			r := toRestore(t, s, lang, size[0], size[1], "end")
			r.until("the plan", func() bool { _, asking := r.m.popup.dialog.(*planning); return !asking })
			r.pass(time.Second)
			said(r)
			r.keys("shift+tab", "space")
			said(r)

			d := newService()
			d.wordy().remove = api.DeletePlan{Dir: "/var/lib/mcsctl/minecraft", Backups: "/var/lib/mcsctl/backups", Unsaved: unsaved}
			r = newRig(t, d, lang, size[0], size[1])
			r.until("a status", r.m.online)
			r.text()
			r.toDelete()
			r.until("the plan", func() bool { _, asking := r.m.popup.dialog.(*planning); return !asking })
			said(r)

			update := api.ChangePlan{Kind: "update", From: "26.3", To: "26.3", Mods: oneMod().Found.Mods, JavaFound: true, Unsaved: unsaved}
			upgrade := api.ChangePlan{Kind: "upgrade", From: "26.3", To: "26.4", Confirm: "26.4", JavaMajor: 25, JavaFound: true, Unsaved: unsaved}
			for _, d := range []dialog{&changeDialog{plan: update}, &changeDialog{c: gameChange{version: "26.4"}, plan: upgrade}} {
				r.act(func(m *model) tea.Cmd { return m.open(d) })
				said(r)
			}
		}
	}
}

// Without a server there is nothing to back up, nor to lose.
func TestRestoreWithoutAServerHasNoBox(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	r := toRestore(t, s, "en", 80, 24)
	r.shows(restoreTitle)
	if r.says("☐") || r.says("What there is now") {
		t.Errorf("there is a box\n%s", r.text())
	}
}

func TestRestoreFollowsToRunning(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	s.wordy().restore = api.RestorePlan{Current: &api.Found{}, NoBackup: &api.BackupPlan{}}
	s.waits["restore"] = make(chan struct{})
	r := toRestore(t, s, "en", 80, 24)
	r.shows(restoreTitle)
	r.keys("right")
	r.pass(time.Second)
	r.keys("enter")
	r.until("the request", func() bool { return len(s.restoreRequests()) == 1 })
	id := s.restoreRequests()[0].ID
	for step, words := range map[string]string{
		api.StepExtracting: "◐ Extracting", api.StepSwapping: "◐ Putting it in place", api.StepSyncing: "◐ Writing to the disk", api.StepStarting: "◐ Starting Minecraft",
	} {
		s.change(func() { s.st.Operation = &api.Operation{ID: id, Name: "restore", Step: step, Since: time.Now()} })
		r.shows(words)
	}
	s.change(func() { s.st.Operation = nil })
	close(s.waits["restore"])
	r.shows("Minecraft is running")
}

func TestDeleteServerFromTheMenu(t *testing.T) {
	t.Parallel()
	for lang, word := range map[string]string{"en": "confirm", "es": "confirmar"} {
		s := newService()
		s.wordy().remove = api.DeletePlan{Dir: "/var/lib/mcsctl/minecraft", Backups: "/var/lib/mcsctl/backups"}
		s.wordy().steps = []api.Progress{{Step: msg("delete.done", "20261216-101500-ABCDE", "/var/lib/mcsctl/minecraft.logs-1")}}
		r := newRig(t, s, lang, 100, 30)
		r.until("a status", r.m.online)
		r.text()
		if last := r.toDelete(); !last.danger || !strings.Contains(last.label, "…") {
			t.Fatalf("the last entry of the menu is %+v", last)
		}
		r.opened(map[string]string{"en": "Type confirm to continue:", "es": "Escribe confirmar para continuar:"}[lang])
		r.types(word)
		r.keys("tab", "right")
		r.pass(time.Second)
		r.keys("enter")
		r.until("the request", func() bool { return len(s.deleteRequests()) == 1 })
		if got := s.deleteRequests()[0]; got.Confirm != word || got.ID == "" {
			t.Errorf("%s asked for %+v", lang, got)
		}
		s.change(func() { s.st = newSetupService().st })
		r.until("the onboarding", func() bool { return r.m.screen == onboarding })
	}
}

func TestWordPopups40x10AndNoColor(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		s := otherVersion()
		s.wordy().remove = api.DeletePlan{Dir: "/var/lib/mcsctl/minecraft", Backups: "/var/lib/mcsctl/backups"}
		r := toRestore(t, s, lang, 40, 10, "end")
		r.opened("[ ")
		r.types("26.2")
		r.fits(40, 10)
		plain := r.plain()
		labels := map[string][2]string{"en": {"Cancel", "Restore"}, "es": {"Cancelar", "Restaurar"}}[lang]
		for _, want := range []string{"[ 26.2", labels[0], labels[1]} {
			if !strings.Contains(plain, want) {
				t.Errorf("%s: no %q in\n%s", lang, want, plain)
			}
		}

		d := newService()
		d.wordy().remove = api.DeletePlan{Dir: "/var/lib/mcsctl/minecraft", Backups: "/var/lib/mcsctl/backups"}
		r = newRig(t, d, lang, 40, 10)
		r.until("a status", r.m.online)
		r.text()
		r.toDelete()
		r.opened("[ ")
		word := map[string]string{"en": "confirm", "es": "confirmar"}[lang]
		r.types(word)
		r.fits(40, 10)
		delete := map[string]string{"en": "Delete server", "es": "Borrar servidor"}[lang]
		for _, want := range []string{"[ " + word, labels[0], delete} {
			if plain := r.plain(); !strings.Contains(plain, want) {
				t.Errorf("%s: no %q in\n%s", lang, want, plain)
			}
		}
	}
}

func TestBlockedActionsSayWhy(t *testing.T) {
	t.Parallel()
	s := otherVersion()
	old, backed := []string{s.backs().items[1].ID}, s.backs().items[2].ID
	short := msg("backup.no_space", "/var/lib/mcsctl/backups", i18n.Size(2<<30), i18n.Size(1<<30), i18n.Size(2<<30))
	s.wordy().restore.NoBackup.Problems = []i18n.Message{short}
	s.wordy().restore.NoBackup.Free = &api.FreeOffer{IDs: old, Bytes: 409 << 20}
	r := toRestore(t, s, "en", 100, 30, "end")
	r.shows(restoreTitle, "There is not enough room in", "Delete old backups…")
	if r.says("Type") {
		t.Fatalf("a blocked restore asks for the word\n%s", r.text())
	}
	r.pass(time.Second)
	r.keys("down")
	r.pass(time.Second)
	r.keys("enter")
	r.shows("1 old temporary backup", "409 MB are freed")
	if !strings.Contains(r.plain(), "[ Cancel ]") {
		t.Fatalf("the offer does not begin on Cancel\n%s", r.plain())
	}
	s.change(func() { s.wordy().restore.NoBackup.Problems, s.wordy().restore.NoBackup.Free = nil, nil })
	plans := s.planCount()
	r.keys("right")
	r.pass(time.Second)
	r.keys("enter")
	r.until("freed", func() bool { return len(s.freedBackups()) == 1 })
	if got := s.freedBackups()[0]; !slices.Equal(got, old) {
		t.Errorf("freed %v, not %v", got, old)
	}
	if got := s.backs().protect; len(got) != 1 || !slices.Equal(got[0], []string{backed}) {
		t.Errorf("kept %v while freeing", got)
	}
	r.opened("Type 26.2 to continue:")
	if s.planCount() <= plans {
		t.Errorf("the plan was not asked again")
	}

	d := newService()
	d.wordy().remove = api.DeletePlan{Problems: []i18n.Message{msg("delete.not_ours", "/var/lib/mcsctl/minecraft")}}
	r = newRig(t, d, "en", 100, 30)
	r.until("a status", r.m.online)
	r.text()
	r.toDelete()
	r.shows("holds no server of mcsctl")
	if r.says("Type") || r.says("Delete old backups…") || len(d.deleteRequests()) != 0 {
		t.Errorf("a blocked deletion offers more\n%s", r.text())
	}
}

func TestTheTabOffersToFreeSpaceAfterAutomaticFailures(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	short := msg("backup.no_space", "/var/lib/mcsctl/backups", i18n.Size(2<<30), i18n.Size(1<<30), i18n.Size(2<<30))
	s.backs().problem = []i18n.Message{short}
	s.backs().free = &api.FreeOffer{IDs: []string{s.backs().items[1].ID}, Bytes: 409 << 20}
	r := inBackups(t, s, "en", 100, 24)
	r.shows("There is not enough room in", "Delete old backups…")
	s.withBackups(func(f *backupsFake) { f.free, f.problem = nil, nil })
	r.leaves()
	r.keys("4")
	r.hides("Delete old backups…")
}

func TestNewEntriesOfTheHistory(t *testing.T) {
	t.Parallel()
	s := newService()
	s.st.History = []state.Event{
		event(time.Minute, "", "backup", "20261216-101500-ABCDE"), event(2*time.Minute, "", "backup_failed", ""),
		event(3*time.Minute, "ana", "delete", "20261216-100000-ABCDE"), event(4*time.Minute, "ana", "delete_undone", "/srv/logs-1"),
		event(5*time.Minute, "luis", "restore", "20261216-090000-ABCDE"), event(6*time.Minute, "eva", "cancel", "delete"),
		event(7*time.Minute, "ana", "mods", "Lithium, Sodium"), event(8*time.Minute, "luis", "cancel", "mods"),
		event(9*time.Minute, "eva", "mods_revert", "Lithium"), event(10*time.Minute, "ana", "mods_failed", "Sodium"),
		event(11*time.Minute, "ana", "players", "op Eva 1"),
	}
	r := newRig(t, s, "en", 140, 40)
	r.shows("the automatic backup 20261216-101500-ABCDE was made", "the automatic backup could not be made",
		"ana deleted the server, after the backup 20261216-100000-ABCDE", "the deletion of the server by ana was cut short",
		"luis restored the backup 20261216-090000-ABCDE", "eva cancelled the deletion", "ana changed mods: Lithium, Sodium", "luis cancelled the changes to mods",
		"eva undid the changes to mods: Lithium", "ana changed mods, but Minecraft did not start with them and stayed stopped", "ana changed players: op Eva 1")
}

func TestAutomaticUpdateInTheHistory(t *testing.T) {
	t.Parallel()
	s := newService()
	s.st.History = []state.Event{event(time.Minute, "", "update", "20261216-101500-ABCDE"), event(2*time.Minute, "ana", "update", "20261216-091500-ABCDE"),
		event(3*time.Minute, "", "restore", "20261216-081500-ABCDE")}
	r := newRig(t, s, "en", 140, 40)
	r.shows("the server was updated by itself, after the backup 20261216-101500-ABCDE", "ana updated the server, after the backup 20261216-091500-ABCDE",
		"an automatic update failed; restored the backup 20261216-081500-ABCDE")
}

func TestNewErrorsAreWorded(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]string{
		"backup.restore_leftover": "is left from an earlier restore",
		"backup.dir_not_writable": "sudo -u minecraft chmod u+rwx /srv/b",
	} {
		s := newService()
		typical(s)
		s.wordy().restore = api.RestorePlan{Current: &api.Found{}, NoBackup: &api.BackupPlan{}}
		s.fails["restore"] = &api.Error{Code: 409, Msgs: []i18n.Message{msg(key, "/srv/b", "/srv/b")}}
		r := toRestore(t, s, "en", 100, 30)
		r.shows(restoreTitle)
		r.keys("right")
		r.pass(time.Second)
		r.keys("enter")
		r.shows("The backup was not restored", want)
	}

	s := newService()
	s.wordy().remove = api.DeletePlan{Dir: "/srv/m", Backups: "/srv/b"}
	s.wordy().steps = []api.Progress{{Step: msg("delete.done", "20261216-101500-ABCDE", "/srv/m.logs-1")}, {Warning: msg("delete.leftover", "/srv/m.deleting-1", "busy")}}
	r := newRig(t, s, "en", 100, 30)
	r.until("a status", r.m.online)
	r.text()
	r.toDelete()
	r.opened("Type confirm to continue:")
	r.types("confirm")
	r.keys("tab", "right")
	r.pass(time.Second)
	r.keys("enter")
	r.shows("could not be removed", "remove it by hand")

	s = newService()
	s.st.Warnings = []i18n.Message{msg("delete.unfinished"), msg("backup.restore_unfinished")}
	r = newRig(t, s, "en", 140, 40)
	r.shows("a deletion of the server has not finished", "a restore was cut short")
	if text := r.m.explain(api.Fail(409, "setup.config_unreadable", "/x/config.toml")); !strings.Contains(text, "/x/config.toml cannot be read") {
		t.Errorf("config_unreadable says %q", text)
	}
}

func TestCancelledOfferLeavesTheTab(t *testing.T) {
	t.Parallel()
	s := otherVersion()
	short := msg("backup.no_space", "/var/lib/mcsctl/backups", i18n.Size(2<<30), i18n.Size(1<<30), i18n.Size(2<<30))
	s.wordy().restore.NoBackup.Problems = []i18n.Message{short}
	s.wordy().restore.NoBackup.Free = &api.FreeOffer{IDs: []string{s.backs().items[1].ID}, Bytes: 409 << 20}
	r := toRestore(t, s, "en", 100, 30, "end")
	r.opened("Delete old backups…")
	r.keys("down")
	r.pass(time.Second)
	r.keys("enter")
	r.opened("1 old temporary backup")
	r.keys("enter") // Cancel
	r.until("closed", func() bool { return r.m.popup == nil })
	if r.m.backups.free != nil {
		t.Errorf("the tab took the offer of a window that was cancelled")
	}
}

func TestBusyRestoreAndDeleteAreSaid(t *testing.T) {
	t.Parallel()
	for name, want := range map[string][2]string{"restore": {"◐ Restoring", "is being restored"}, "delete": {"◐ Deleting the server", "is being deleted"}} {
		s := newService()
		typical(s)
		s.st.Operation = &api.Operation{ID: "x", Name: name, Since: time.Now()}
		r := inBackups(t, s, "en", 100, 24)
		r.shows(want[0])
		r.keys("ctrl+s")
		r.shows(want[1])
		if r.says("Nothing can be done") {
			t.Errorf("%s: the menu says nothing", name)
		}
	}
}

// Whoever finds the server busy sees when the operation should end, in the TUI's own time zone.
func TestBusySaysWhenItShouldEnd(t *testing.T) {
	t.Parallel()
	ends := time.Now().Add(4*time.Minute + 30*time.Second)
	clock := ends.Local().Format("15:04 MST")
	for _, name := range []string{"restore", "update", "backup"} {
		s := newService()
		typical(s)
		s.st.Operation = &api.Operation{ID: "x", Name: name, Since: time.Now(), Ends: ends}
		r := newRig(t, s, "en", 100, 24)
		r.until("a status", r.m.online)
		r.keys("ctrl+s")
		r.shows("should end around " + clock + " (in about 5 minutes)")
	}
	s := newService()
	typical(s)
	s.st.Operation = &api.Operation{ID: "x", Name: "restore", Since: time.Now(), Ends: ends}
	r := inBackups(t, s, "es", 100, 24)
	r.shows("acaba hacia las " + ends.Local().Format("15:04"))
}

// The restore pop-up fits 40x10 whatever the day of the backup says: the hour, "yesterday" or a date.
func TestRestorePopupFitsWhateverDayTheBackupWas(t *testing.T) {
	t.Parallel()
	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	for name, at := range map[string]time.Time{
		"today": midnight, "yesterday": midnight.AddDate(0, 0, -1), "a date": midnight.AddDate(0, 0, -20),
	} {
		for _, lang := range []string{"en", "es"} {
			t.Run(name+" "+lang, func(t *testing.T) {
				t.Parallel()
				s := otherVersion()
				s.backs().items[2].Created = at
				r := toRestore(t, s, lang, 40, 10, "end")
				r.opened("[ ")
				r.fits(40, 10)
			})
		}
	}
}

func TestGigabytesAreTranslated(t *testing.T) {
	t.Parallel()
	m := newModel(t.Context(), newService(), i18n.New("es"), true)
	gb, mb := m.p.T("unit.gb"), m.p.T("unit.mb")
	if gb == "unit.gb" || mb == "unit.mb" {
		t.Fatal("the catalog has no unit for sizes")
	}
	item, _ := settings.Find("server.memory")
	s := newSettings(newService())
	for value, want := range map[string]string{"4G": "‹ 4 " + gb + " ›", "512M": "‹ 512 " + mb + " ›"} {
		if got := s.text(m, shownSetting{it: item, set: api.Setting{Value: value}}); got != want {
			t.Errorf("%s: %q, want %q", value, got, want)
		}
	}
}

func TestEmptyMessagesAreNotShown(t *testing.T) {
	t.Parallel()
	s := newService()
	s.st.Warnings = []i18n.Message{{}, msg("delete.unfinished")}
	r := newRig(t, s, "en", 140, 40)
	r.shows("a deletion of the server has not finished")
	if got := r.m.explain(api.Fail(409, "setup.config_unreadable", "/x")); strings.Contains(got, "; ") {
		t.Errorf("one message: %q", got)
	}
	if got := r.m.explain(&api.Error{Code: 500, Msgs: []i18n.Message{{}, msg("setup.config_unreadable", "/x")}}); strings.HasPrefix(got, ";") || strings.Contains(got, "; ") {
		t.Errorf("an empty message adds %q", got)
	}
	for _, row := range strings.Split(r.text(), "\n") {
		if strings.Contains(row, "!") && strings.TrimSpace(strings.Trim(row, "│! ")) == "" {
			t.Errorf("a warning without text: %q", row)
		}
	}
}

// The menu of a backup fits 40x10 whatever the day of the backup says.
func TestBackupMenuFitsWhateverDayTheBackupWas(t *testing.T) {
	t.Parallel()
	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	for name, at := range map[string]time.Time{
		"today": midnight, "yesterday": midnight.AddDate(0, 0, -1), "a date": midnight.AddDate(0, 0, -20),
	} {
		for _, lang := range []string{"en", "es"} {
			t.Run(name+" "+lang, func(t *testing.T) {
				t.Parallel()
				s := otherVersion()
				s.backs().items[2].Created = at
				r := inBackups(t, s, lang, 40, 10)
				r.keys("end", "enter")
				r.until("the menu", func() bool { return r.m.popup != nil })
				r.pass(time.Second)
				r.fits(40, 10)
				if title := r.m.p.T("tui.backups.title", r.m.whenAt(at)); !strings.Contains(r.text(), title) {
					t.Errorf("no %q in\n%s", title, r.text())
				}
			})
		}
	}
}

func TestSetupMachineMemoryIsNeverMoreThanItHas(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string]string{"en": "has 7.9 GB.", "es": "tiene 7,9 GB."} {
		m := newModel(t.Context(), newService(), i18n.New(lang), true)
		m.ob = &onboardingScreen{base: &api.SetupOptions{MemoryTotal: 8<<30 - 1}, memory: 1}
		b := m.memoryStep(80)
		if text := strings.Join(b.rows, " "); !strings.Contains(text, want) {
			t.Errorf("%s: no %q in %q", lang, want, text)
		}
	}
}
