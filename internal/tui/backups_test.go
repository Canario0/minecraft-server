// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/present"
)

// backupsFake is what the service has of the backups, newest first. It is used with
// service.mu held.
type backupsFake struct {
	items   []backup.Info
	every   time.Duration
	keep    int
	problem []i18n.Message
	queries []backup.Query
	freed   [][]string
	protect [][]string     // what each free asked to keep
	free    *api.FreeOffer // what the first page offers
	made    []api.BackupRequest
	steps   []api.Progress // what a backup says before it waits for waits["backup"]
}

func (s *service) backs() *backupsFake {
	if s.backups == nil {
		s.backups = &backupsFake{every: 24 * time.Hour, keep: 3}
	}
	return s.backups
}

// withBackups changes what the service has of the backups.
func (s *service) withBackups(change func(f *backupsFake)) {
	s.change(func() { change(s.backs()) })
}

func (s *service) queries() []backup.Query {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.backs().queries)
}

func (s *service) madeBackups() []api.BackupRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.backs().made)
}

func (s *service) freedBackups() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.backs().freed)
}

// backupsEpoch is when the newest of the backups of the tests was made: the same in all of
// them, so that two services have the same ones.
var backupsEpoch = time.Now().Truncate(time.Second)

// someBackups are n backups, an hour apart, newest first, of 400 MB each.
func someBackups(n int, kind backup.Kind) []backup.Info {
	all := make([]backup.Info, n)
	for i := range all {
		at := backupsEpoch.Add(-time.Duration(i+1) * time.Hour)
		all[i] = backup.Info{
			ID: at.UTC().Format("20060102-150405") + "-AAAAA", Created: at, Kind: kind, GameVersion: "26.3",
			Size: 400 << 20,
		}
	}
	return all
}

func (f *backupsFake) index(id string) int {
	return slices.IndexFunc(f.items, func(b backup.Info) bool { return b.ID == id })
}

func (s *service) Backups(_ context.Context, q backup.Query) (api.BackupList, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, "backups")
	if s.err != nil {
		return api.BackupList{}, s.err
	}
	f := s.backs()
	f.queries = append(f.queries, q)
	limit := q.Limit
	if limit <= 0 {
		limit = backup.MaxPage
	}
	list := api.BackupList{Dir: "/var/lib/mcsctl/backups", Every: f.every, Keep: f.keep, Problem: f.problem}
	if q.Before == "" && q.After == "" {
		list.Free = f.free
	}
	for _, b := range f.items {
		g := &list.Page.Totals.Temporary
		if present.Permanent(b) {
			g = &list.Page.Totals.Permanent
		}
		g.Count++
		g.Bytes += b.Size
	}
	from, to := 0, min(limit, len(f.items))
	switch {
	case q.Before != "" && f.index(q.Before) < 0, q.After != "" && f.index(q.After) < 0:
		return api.BackupList{}, api.Fail(404, "backup.not_found", q.Before+q.After)
	case q.Before != "":
		from = f.index(q.Before) + 1
		to = min(from+limit, len(f.items))
	case q.After != "":
		to = f.index(q.After)
		from = max(0, to-limit)
	}
	list.Page.Items = slices.Clone(f.items[from:to])
	list.Page.More = to < len(f.items) || q.After != ""
	return list, nil
}

func (s *service) CreateBackup(ctx context.Context, r api.BackupRequest, on func(api.Progress)) error {
	s.mu.Lock()
	f := s.backs()
	f.made = append(f.made, r)
	steps := slices.Clone(f.steps)
	s.mu.Unlock()
	for _, p := range steps {
		on(p)
	}
	return s.do(ctx, "backup")
}

func (s *service) KeepBackup(ctx context.Context, id string) (backup.Info, error) {
	if err := s.do(ctx, "keep "+id); err != nil {
		return backup.Info{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.backs()
	i := f.index(id)
	if i < 0 {
		return backup.Info{}, api.Fail(404, "backup.not_found", id)
	}
	f.items[i].Permanent = true
	return f.items[i], nil
}

func (s *service) RenameBackup(ctx context.Context, id, name string) (backup.Info, error) {
	name, err := backup.CleanName(name)
	if err != nil {
		return backup.Info{}, err
	}
	if err := s.do(ctx, "rename "+id+" "+name); err != nil {
		return backup.Info{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.backs()
	i := f.index(id)
	if i < 0 {
		return backup.Info{}, api.Fail(404, "backup.not_found", id)
	}
	f.items[i].Name = name
	return f.items[i], nil
}

func (s *service) DeleteBackup(ctx context.Context, id string) error {
	if err := s.do(ctx, "delete "+id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.backs()
	if f.index(id) < 0 {
		return api.Fail(404, "backup.not_found", id)
	}
	f.items = slices.DeleteFunc(f.items, func(b backup.Info) bool { return b.ID == id })
	return nil
}

func (s *service) FreeBackups(ctx context.Context, ids []string, protect ...string) error {
	s.mu.Lock()
	f := s.backs()
	f.freed = append(f.freed, slices.Clone(ids))
	f.protect = append(f.protect, slices.Clone(protect))
	s.mu.Unlock()
	if err := s.do(ctx, "free"); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f.items = slices.DeleteFunc(f.items, func(b backup.Info) bool { return slices.Contains(ids, b.ID) })
	return nil
}

// inBackups opens the tab of the backups, and waits for them.
func inBackups(t *testing.T, s *service, lang string, w, h int) *rig {
	t.Helper()
	r := newRig(t, s, lang, w, h)
	r.until("a status", r.m.online)
	r.text()
	r.keys("4")
	r.until("the backups", func() bool { return r.m.backups.loaded })
	return r
}

// typical are two automatic backups, and a manual one of another version of the game.
func typical(s *service) {
	items := someBackups(3, backup.Automatic)
	items[0].Size, items[1].Size = 412<<20, 409<<20
	items[2].Kind, items[2].GameVersion, items[2].Size = backup.Manual, "26.2", 401<<20
	s.backs().items = items
}

func TestBackupsTab80x24(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	r := inBackups(t, s, "en", 80, 24)
	r.shows("Backups · /var/lib/mcsctl/backups", "Temporary", "deleted by themselves · 821 MB", "Permanent", "only you delete them · 401 MB",
		"automatic", "412 MB", "manual", "26.2 (other)", "✓ verified", "Every 1 d · 3 temporary kept")
	rows := strings.Split(r.text(), "\n")
	if tabs := rows[0]; !strings.Contains(tabs, "4 Backups") || !strings.Contains(tabs, "5 Updates") || !strings.Contains(tabs, "6 Settings") {
		t.Errorf("the tabs: %q", tabs)
	}
	r.fits(80, 24)
	r.keys("6")
	r.shows("Memory")
	if r.m.screen != settingsTab {
		t.Errorf("6 opens %v", r.m.screen)
	}
}

func TestBackupsTab40x10(t *testing.T) {
	t.Parallel()
	s := newService()
	s.backs().items = someBackups(10, backup.Automatic)
	r := inBackups(t, s, "es", 40, 10)
	r.fits(40, 10)
	for range 8 {
		r.keys("down")
		r.fits(40, 10)
		if !strings.Contains(r.text(), "▸") {
			t.Fatalf("the focus is not seen\n%s", r.text())
		}
	}
	rows := strings.Split(r.text(), "\n")
	if bar := strings.Join(strings.Fields(rows[len(rows)-1]), " "); !strings.HasPrefix(bar, "Enter abrir") || !strings.HasSuffix(bar, "Ctrl+C salir") {
		t.Errorf("the bar: %q", bar)
	}
	if r.m.backups.focus != r.m.backups.rows[8].ID {
		t.Errorf("the focus is on %s", r.m.backups.focus)
	}
}

// Without colours the focus is in brackets, and what is verified, changed or of another
// version is told with words.
func TestBackupsNoColor(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	s.backs().items[1].Unsteady = []string{"world/region/r.0.0.mca"}
	r := inBackups(t, s, "en", 100, 24)
	text := r.plain()
	lines := strings.Split(text, "\n")
	find := func(word string) string {
		for _, l := range lines {
			if strings.Contains(l, word) {
				return l
			}
		}
		t.Fatalf("no %q in\n%s", word, text)
		return ""
	}
	if l := find("412 MB"); !strings.Contains(l, "✓ verified") || !strings.Contains(l, "[") || strings.Contains(l, "other") {
		t.Errorf("the first: %q", l)
	}
	if l := find("409 MB"); !strings.Contains(l, "! changed while copying") || strings.Contains(l, "✓") {
		t.Errorf("the second: %q", l)
	}
	if l := find("26.2"); !strings.Contains(l, "26.2 (other)") {
		t.Errorf("the third: %q", l)
	}
}

func TestBackupsLazy(t *testing.T) {
	t.Parallel()
	s := newService()
	all := someBackups(500, backup.Automatic)
	s.backs().items = all
	r := inBackups(t, s, "en", 80, 24)
	if qs := s.queries(); len(qs) != 1 || qs[0].Limit != backup.MaxPage || qs[0].Before != "" || qs[0].After != "" {
		t.Fatalf("at first: %+v", qs)
	}
	settled := func() { r.until("the page", func() bool { return !r.m.backups.asking }) }
	for range 44 { // the 45th row
		r.keys("down")
	}
	settled()
	if qs := s.queries(); len(qs) != 1 {
		t.Fatalf("too soon: %+v", qs)
	}
	r.keys("down") // the 46th
	r.until("the second page", func() bool { return len(s.queries()) == 2 })
	settled()
	if q := s.queries()[1]; q.Before != all[49].ID || q.After != "" {
		t.Errorf("the second page is %+v", q)
	}
	most := 0
	for range 300 {
		r.keys("down")
		settled()
		most = max(most, len(r.m.backups.rows))
	}
	if most > backupWindow || len(r.m.backups.rows) != backupWindow || r.m.backups.rows[0].ID == all[0].ID {
		t.Errorf("%d rows at most, %d now, from %s", most, len(r.m.backups.rows), r.m.backups.rows[0].ID)
	}
	before := len(s.queries())
	for range 400 {
		r.keys("up")
		settled()
		if n := len(r.m.backups.rows); n > backupWindow {
			t.Fatalf("%d rows", n)
		}
	}
	qs := s.queries()
	after := slices.IndexFunc(qs[before:], func(q backup.Query) bool { return q.After != "" })
	if after < 0 || r.m.backups.rows[0].ID != all[0].ID || !r.m.backups.top {
		t.Errorf("going up asked %+v, and begins at %s", qs[before:], r.m.backups.rows[0].ID)
	}
}

func TestBackupRowMenu(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	r := inBackups(t, s, "en", 80, 24)
	first := s.backs().items[0].ID
	r.keys("enter")
	r.until("the menu", func() bool { return r.m.popup != nil })
	r.shows("Restore…", "Make permanent", "Delete…")
	sheet := r.m.popup.dialog.sheet(r.m)
	if r.m.popup.focus != 0 || sheet.buttons[0].label != "Close" || sheet.buttons[1].label != "Restore…" {
		t.Errorf("the menu: %d %+v\n%s", r.m.popup.focus, sheet.buttons, r.text())
	}
	r.pass(time.Second)
	r.keys("down", "down")
	r.pass(time.Second)
	r.keys("enter")
	r.until("kept", func() bool { return s.called("keep "+first) == 1 })
	r.until("permanent", func() bool {
		i, ok := r.m.backups.find(first)
		return ok && present.Permanent(i) && r.m.backups.list.Page.Totals.Permanent.Count == 2
	})
	r.shows("only you delete them · 813 MB")
	if r.m.popup != nil {
		t.Errorf("the menu is still open")
	}
	// A permanent one is not offered it again.
	r.pass(time.Second)
	r.keys("enter")
	r.until("the menu", func() bool { return r.m.popup != nil })
	for _, b := range r.m.popup.dialog.sheet(r.m).buttons {
		if b.label == "Make permanent" {
			t.Errorf("a permanent backup can be made permanent")
		}
	}
}

func TestDeleteABackupAsks(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	r := inBackups(t, s, "en", 80, 24)
	id := s.backs().items[0].ID
	open := func() {
		t.Helper()
		r.pass(time.Second)
		r.keys("enter")
		r.until("the menu", func() bool { return r.m.popup != nil })
		r.pass(time.Second)
		r.keys("down", "down", "down", "down")
		r.pass(time.Second)
		r.keys("enter") // Delete…
		r.until("the question", func() bool { return strings.Contains(r.text(), "Delete the backup?") })
		r.pass(time.Second)
	}
	open()
	sheet := r.m.popup.dialog.sheet(r.m)
	if r.m.popup.focus != 0 || sheet.buttons[0].label != "Cancel" || sheet.danger {
		t.Fatalf("it begins on %d: %+v", r.m.popup.focus, sheet)
	}
	r.keys("left")
	if r.m.popup.focus != 0 {
		t.Errorf("← goes to %d", r.m.popup.focus)
	}
	r.pass(time.Second)
	r.done(func() { r.keys("enter") })
	if r.m.popup != nil || s.called("delete "+id) != 0 {
		t.Fatalf("Enter on Cancel: %v", s.all())
	}
	open()
	r.keys("right")
	r.pass(time.Second)
	r.keys("enter")
	r.until("deleted", func() bool { return s.called("delete "+id) == 1 })
	r.until("gone", func() bool { _, ok := r.m.backups.find(id); return !ok })
	if got := r.m.backups.list.Page.Totals.Temporary.Count; got != 1 {
		t.Errorf("%d temporary ones are left", got)
	}
}

func TestBackupNow(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	s.waits["backup"] = make(chan struct{})
	r := inBackups(t, s, "en", 80, 24)
	r.done(func() { r.keys("tab") })
	rows := strings.Split(r.text(), "\n")
	if bar := strings.Join(strings.Fields(rows[len(rows)-1]), " "); r.m.backups.button != 1 || !strings.HasPrefix(bar, "Enter Back up now") {
		t.Errorf("Tab: button %d, bar %q", r.m.backups.button, bar)
	}
	r.keys("enter")
	r.shows("Make a backup", "Name, if you want one:")
	if n := len(s.madeBackups()); n != 0 {
		t.Fatalf("%d made before it is asked", n)
	}
	r.pass(time.Second)
	r.keys("enter") // without a name, Enter is enough
	r.until("asked", func() bool { return len(s.madeBackups()) == 1 && r.m.popup != nil })
	id := s.madeBackups()[0].ID
	if id == "" || s.madeBackups()[0].Now || s.madeBackups()[0].Name != "" {
		t.Fatalf("asked %+v", s.madeBackups())
	}
	s.change(func() {
		s.st.Operation = &api.Operation{ID: id, Name: "backup", Step: api.StepWarning, Until: r.m.now().Add(30 * time.Second), Cancellable: true}
	})
	r.shows("Making a backup", "Warning the players: 30 s", "Hide", "Cancel")
	r.pass(time.Second)
	r.keys("right")
	r.pass(time.Second)
	r.keys("enter")
	r.until("cancelled", func() bool { return len(s.cancelsMade()) == 1 })
	if got := s.cancelsMade(); got[0] != id {
		t.Errorf("cancelled %v, not %s", got, id)
	}
}

// backupChanges are the calls that change something in the backups.
func (s *service) backupChanges() (calls []string) {
	for _, c := range s.all() {
		if c == "backup" || c == "free" || c == "cancel" || strings.HasPrefix(c, "keep ") || strings.HasPrefix(c, "rename ") || strings.HasPrefix(c, "delete ") {
			calls = append(calls, c)
		}
	}
	return calls
}

func (s *service) cancelsMade() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.cancels)
}

func TestBackupProgressShown(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string]string{"en": "◐ Backing up · copying 48 %", "es": "◐ Haciendo un backup · copiando 48 %"} {
		s := newService()
		typical(s)
		s.st.Operation = &api.Operation{ID: "x", Name: "backup", Step: api.StepCopying, Done: 200 << 20, Total: 412 << 20}
		r := inBackups(t, s, lang, 80, 24)
		r.shows(want)
		if strings.Contains(r.text(), map[string]string{"en": "Back up now", "es": "Hacer backup ahora"}[lang]) {
			t.Errorf("%s: a backup can be asked for during one", lang)
		}
	}
}

func TestLettersDoNothingInBackups(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	r := inBackups(t, s, "en", 80, 24)
	r.done(func() { r.keys("b", "p", "d", "r", "s", "y", "x") })
	if r.m.popup != nil || len(s.backupChanges()) != 0 {
		t.Errorf("a letter has done something: %v", s.backupChanges())
	}
}

func TestSummaryBackupRow(t *testing.T) {
	t.Parallel()
	for lang, tt := range map[string]struct{ both, none string }{
		"en": {"Backup 5 h ago, next in 19 h", "Backup none yet"},
		"es": {"Backup hace 5 h, el próximo en 19 h", "Backup ninguno todavía"},
	} {
		s := newService()
		r := newRig(t, s, lang, 80, 24)
		r.shows(tt.none)
		s.change(func() {
			now := r.m.now()
			s.st.LastBackup = &api.BackupBrief{ID: "20261216-050000-AAAAA", At: now.Add(-5 * time.Hour)}
			s.st.NextBackup = now.Add(19 * time.Hour)
		})
		r.shows(tt.both)
	}
}

func TestEscInBackups(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	r := inBackups(t, s, "en", 80, 24)
	r.keys("enter")
	r.until("the menu", func() bool { return r.m.popup != nil })
	r.keys("esc")
	if r.m.popup != nil || r.m.screen != backupsTab {
		t.Errorf("Esc in the menu: %v %v", r.m.popup, r.m.screen)
	}
	r.done(func() { r.keys("esc", "esc") })
	if r.m.screen != backupsTab || r.m.tabbing || r.quit || len(s.backupChanges()) != 0 {
		t.Errorf("Esc in the list: %v", where(r))
	}
	r.keys("tab")
	if r.m.backups.button != 1 {
		t.Fatalf("Tab: button %d", r.m.backups.button)
	}
	r.keys("esc")
	if r.m.backups.button != 0 || r.m.screen != backupsTab {
		t.Errorf("Esc on a button: %d", r.m.backups.button)
	}
}

func TestOfferToFreeSpace(t *testing.T) {
	t.Parallel()
	s := newService()
	s.backs().items = someBackups(6, backup.Automatic)
	old := []string{s.backs().items[5].ID, s.backs().items[4].ID}
	s.fails["backup"] = &api.Error{
		Code: 409, Msgs: []i18n.Message{msg("backup.no_space", "/var/lib/mcsctl/backups", i18n.Size(2<<30), i18n.Size(1<<30), i18n.Size(2<<30))},
		Free: &api.FreeOffer{IDs: old, Bytes: 800 << 20},
	}
	r := inBackups(t, s, "en", 100, 24)
	r.keys("tab", "enter")
	r.pass(time.Second)
	r.keys("enter")
	r.until("the failure", func() bool { return strings.Contains(r.text(), "The backup was not made") })
	r.pass(time.Second)
	r.keys("enter") // Close
	r.pass(time.Second)
	r.until("the offer", func() bool { return r.m.popup == nil && r.m.backups.free != nil })
	r.shows("There is not enough room in /var/lib/mcsctl/backups", "Delete old backups…")
	r.keys("tab", "tab")
	r.done(func() { r.keys("enter") })
	r.shows("2 old temporary backups", "800 MB are freed")
	r.pass(time.Second)
	if r.m.popup.focus != 0 || r.m.popup.dialog.sheet(r.m).buttons[0].label != "Cancel" {
		t.Fatalf("it begins on %d", r.m.popup.focus)
	}
	r.done(func() { r.keys("enter") })
	if r.m.popup != nil || len(s.freedBackups()) != 0 {
		t.Fatalf("Cancel frees %v", s.freedBackups())
	}
	r.pass(time.Second)
	r.keys("enter")
	r.pass(time.Second)
	queries := len(s.queries())
	r.keys("right")
	r.pass(time.Second)
	r.keys("enter")
	r.until("freed", func() bool { return len(s.freedBackups()) == 1 })
	if got := s.freedBackups()[0]; !slices.Equal(got, old) {
		t.Errorf("freed %v, not %v", got, old)
	}
	r.until("refreshed", func() bool {
		return len(s.queries()) > queries && len(r.m.backups.rows) == 4 && r.m.backups.free == nil
	})
	r.hides("Delete old backups…")
}

func TestOtherOperationsShowInTheState(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{"restore": "Restoring", "delete": "Deleting the server"} {
		s := newService()
		s.st.Operation = &api.Operation{ID: "x", Name: name, Since: time.Now()}
		r := newRig(t, s, "en", 80, 24)
		r.shows(want)
	}
}

// sheetText is what the pop-up says, in one line.
func sheetText(m *model) string {
	var words []string
	for _, p := range m.popup.dialog.sheet(m).text {
		words = append(words, p.text)
	}
	return strings.Join(words, " ")
}

// What another client deletes is dropped when it turns out not to be there: keeping or
// deleting it, or asking for the page after it.
func TestABackupThatIsGone(t *testing.T) {
	t.Parallel()
	gone := func(s *service, id string) {
		s.withBackups(func(f *backupsFake) {
			f.items = slices.DeleteFunc(f.items, func(b backup.Info) bool { return b.ID == id })
		})
	}
	for _, action := range []string{"keep", "delete"} {
		s := newService()
		s.backs().items = someBackups(4, backup.Automatic)
		ghost := s.backs().items[1].ID
		r := inBackups(t, s, "en", 80, 24)
		gone(s, ghost)
		r.keys("down")
		r.pass(time.Second)
		r.keys("enter")
		r.until("the menu", func() bool { return r.m.popup != nil })
		r.pass(time.Second)
		if action == "keep" {
			r.keys("down", "down")
			r.pass(time.Second)
			r.keys("enter")
		} else {
			r.keys("down", "down", "down", "down")
			r.pass(time.Second)
			r.keys("enter")
			r.pass(time.Second)
			r.keys("right")
			r.pass(time.Second)
			r.keys("enter")
		}
		r.until(action+": dropped", func() bool {
			_, there := r.m.backups.find(ghost)
			return !there && len(r.m.backups.rows) == 3 && !r.m.backups.asking
		})
		r.shows("there is no backup")
	}

	s := newService()
	s.backs().items = someBackups(80, backup.Automatic)
	ghost := s.backs().items[49].ID
	r := inBackups(t, s, "en", 80, 24)
	gone(s, ghost)
	for range 46 {
		r.keys("down")
	}
	r.until("read again", func() bool {
		_, there := r.m.backups.find(ghost)
		return !there && len(r.m.backups.rows) >= 50 && !r.m.backups.asking && r.m.backups.err == nil
	})
}

// An answer to an earlier question changes nothing: the row that has the focus is the one
// that is restored or deleted.
func TestALateListOfBackupsIsIgnored(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	r := inBackups(t, s, "en", 80, 24)
	b := &r.m.backups
	focus, rows := b.focus, len(b.rows)
	late := backupsMsg{gen: b.gen - 1}
	late.list.Page.Items = someBackups(1, backup.Manual)
	b.got(r.m, late)
	if b.focus != focus || len(b.rows) != rows {
		t.Errorf("the focus is on %q of %d rows, want %q of %d", b.focus, len(b.rows), focus, rows)
	}
	late.gen, late.err = b.gen-1, errors.New("late")
	b.got(r.m, late)
	if b.err != nil {
		t.Errorf("the error of a late answer is shown: %v", b.err)
	}
}

func TestBackupsDoNothingWithoutTheService(t *testing.T) {
	t.Parallel()
	s := newService()
	typical(s)
	r := inBackups(t, s, "en", 80, 24)
	s.change(func() { s.err = errors.New("down") })
	r.until("offline", func() bool { return !r.m.online() })
	r.pass(time.Second)
	r.keys("enter")
	if r.m.popup != nil {
		t.Errorf("Enter opens a menu:\n%s", r.text())
	}
}
