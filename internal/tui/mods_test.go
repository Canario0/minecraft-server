// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/state"
)

// modsFake is what the service has of the mods. It is used with service.mu held.
type modsFake struct {
	list     api.Mods
	plan     func(changes []state.ModChange) api.ModsPlan // nil plans each change as asked
	checks   map[string]api.ModCheck
	progress []api.Progress // what an apply says before it waits for waits["mods apply"]

	plans   [][]state.ModChange
	applied []api.ApplyModsRequest
}

func (s *service) modsOf() *modsFake {
	if s.mods == nil {
		s.mods = &modsFake{list: api.Mods{Loader: s.st.Loader, Game: s.st.GameVersion}}
	}
	return s.mods
}

// withMods changes what the service has of the mods.
func (s *service) withMods(change func(f *modsFake)) { s.change(func() { change(s.modsOf()) }) }

// seenMods is a copy of what the service has had asked of the mods.
func (s *service) seenMods() modsFake {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := *s.modsOf()
	f.plans, f.applied = slices.Clone(f.plans), slices.Clone(f.applied)
	return f
}

func (s *service) Mods(ctx context.Context) (api.Mods, error) {
	if err := s.do(ctx, "mods"); err != nil {
		return api.Mods{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.modsOf().list, nil
}

// asAsked is a plan that does each change, and nothing else.
func asAsked(changes []state.ModChange) api.ModsPlan {
	p := api.ModsPlan{Loader: "fabric", Game: "26.3", Changes: changes}
	for _, c := range changes {
		j := state.Jar{File: c.File, Name: c.Name, Why: "asked"}
		switch c.Action {
		case "disable":
			p.Off = append(p.Off, j)
		case "enable":
			p.Enabled = append(p.Enabled, api.ModOn{File: c.File, Name: c.Name})
		case "remove":
			p.Removed = append(p.Removed, j)
		case "update":
			p.Updates = append(p.Updates, state.ModUpdate{File: c.File, Name: c.Name, From: "1", To: "2"})
		}
	}
	return p
}

func (s *service) ModsPlan(ctx context.Context, changes []state.ModChange) (api.ModsPlan, error) {
	if err := s.do(ctx, "mods plan"); err != nil {
		return api.ModsPlan{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.modsOf()
	f.plans = append(f.plans, slices.Clone(changes))
	p := asAsked(changes)
	if f.plan != nil {
		p = f.plan(changes)
	}
	if p.ID == "" {
		p.ID = "plan " + strings.Repeat("·", len(f.plans))
	}
	return p, nil
}

func (s *service) ApplyMods(ctx context.Context, r api.ApplyModsRequest, on func(api.Progress)) error {
	s.change(func() { f := s.modsOf(); f.applied = append(f.applied, r) })
	s.mu.Lock()
	progress := slices.Clone(s.modsOf().progress)
	s.mu.Unlock()
	for _, p := range progress {
		on(p)
	}
	return s.do(ctx, "mods apply")
}

func (s *service) CheckMod(ctx context.Context, file string) (api.ModCheck, error) {
	if err := s.do(ctx, "mods check"); err != nil {
		return api.ModCheck{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.modsOf().checks[file], nil
}

// someMods are five jars: two on, one with an update found, one off, and one of the owner.
func someMods() api.Mods {
	return api.Mods{Loader: "fabric", Game: "26.3", Checked: time.Now().Add(-time.Hour), Installed: []api.Mod{
		{File: "lithium-0.21.2.jar", SHA512: "aa11", Name: "Lithium", ID: "lithium", Version: "0.21.2", Project: "gvQqBUqZ",
			NeededBy: []api.ModRef{{Name: "Sodium Extra", File: "sodium-extra.jar"}}},
		{File: "easyauth-3.4.1.jar", SHA512: "bb22", Name: "EasyAuth", Version: "3.4.1", Project: "aZj58GfX",
			Update: &state.ModUpdate{File: "easyauth-3.4.1.jar", Name: "EasyAuth", From: "3.4.1", To: "3.4.2"}},
		{File: "essential-commands.jar.disabled", SHA512: "cc33", Name: "Essential Commands", Version: "0.38", Project: "6VdDUivB", Disabled: true},
		{File: "mimod.jar", SHA512: "dd44", Name: "mimod.jar", Version: "1.0", Own: true},
		{File: "sodium-extra.jar", SHA512: "ee55", Name: "Sodium Extra", Version: "0.6", Project: "PtjYWJkn",
			Needs: []api.ModRef{{Name: "Lithium", File: "lithium-0.21.2.jar"}}},
	}}
}

func modsService() *service {
	s := newService()
	s.modsOf().list = someMods()
	return s
}

// inMods opens the tab of the mods, and waits for them.
func inMods(t *testing.T, s *service, lang string, w, h int) *rig {
	t.Helper()
	r := newRig(t, s, lang, w, h)
	r.until("a status", r.m.online)
	r.keys("4")
	r.until("the mods", func() bool { return r.m.screen == modsTab && r.m.mods.loaded })
	return r
}

// rowOf is the row where text is.
func (r *rig) rowOf(text string) int {
	r.t.Helper()
	_, y := r.find(text)
	return y
}

func TestModsTab(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string][]string{
		"en": {"1 Summ.", "2 Cons.", "3 Play.", "4 Mods", "5 Backu.", "6 Updat.", "7 Setti.", "Mods · Fabric 26.3",
			"[x] Lithium", "[x] EasyAuth", "3.4.1", "→ 3.4.2", "[ ] Essential Commands", "own", "Nothing marked"},
		"es": {"1 Resu.", "2 Cons.", "3 Juga.", "4 Mods", "5 Back.", "6 Upda.", "7 Ajust.", "● En marcha ▾", "Mods · Fabric 26.3",
			"[x] Lithium", "[ ] Essential Commands", "propio", "Nada marcado"},
	} {
		r := inMods(t, modsService(), lang, 80, 24)
		r.shows(want...)
		r.fits(80, 24)
		if r.says("gvQqBUqZ") {
			t.Errorf("an ID of Modrinth is shown\n%s", r.text())
		}
		r.keys("7")
		r.until("the settings", func() bool { return r.m.screen == settingsTab })
		r.keys("shift+tab", "5")
		r.until("the backups", func() bool { return r.m.screen == backupsTab })
	}

	// With Paper the tab is the same; with Vanilla there is no tab, and the numbers are as before.
	paper := modsService()
	paper.st.Loader = "paper"
	r := inMods(t, paper, "en", 80, 24)
	r.shows("1 Summ.  2 Cons.  3 Play.  4 Mods  5 Backu.  6 Updat.  7 Setti.", "Mods · Paper 26.3")
	r.fits(80, 24)
	vanilla := newService()
	vanilla.st.Loader = "vanilla"
	r = newRig(t, vanilla, "en", 80, 24)
	r.shows("3 Players", "4 Backups", "6 Settin.")
	if r.says("Mods") {
		t.Errorf("a Vanilla server has mods\n%s", r.text())
	}
	r.keys("4")
	r.until("the backups", func() bool { return r.m.screen == backupsTab })
	if n := vanilla.called("mods"); n != 0 {
		t.Errorf("the mods of a Vanilla server are asked for %d times", n)
	}
}

// Space marks the mod with the focus; marking the opposite takes the change out. Marks ask
// nothing of the service: the plan is read when Apply… opens. The table does not move.
func TestModsMark(t *testing.T) {
	t.Parallel()
	s := modsService()
	r := inMods(t, s, "en", 80, 24)
	before := r.rowOf("Lithium")
	r.keys("space")
	r.shows("1 change not applied: disable Lithium", "[ ] Lithium")
	if got := r.rowOf("Lithium"); got != before {
		t.Errorf("the table moved from row %d to %d", before, got)
	}
	if !slices.Equal(r.m.mods.changes, []state.ModChange{{Action: "disable", File: "lithium-0.21.2.jar", SHA512: "aa11", Name: "Lithium"}}) {
		t.Fatalf("changes %+v", r.m.mods.changes)
	}
	r.keys("down", "down", "space") // the one that is off is turned on
	r.shows("2 changes not applied: disable Lithium · enable Essential Commands")
	r.keys("up", "up", "space") // the opposite of a change takes it out
	r.shows("1 change not applied: enable Essential Commands")
	r.keys("down", "down", "space")
	r.shows("Nothing marked")
	r.fits(80, 24)
	if n := s.called("mods plan"); n != 0 {
		t.Errorf("marks asked for %d plans", n)
	}
}

// Enter opens what can be done with the mod; Delete loses it, and the update found is offered.
func TestModsActions(t *testing.T) {
	t.Parallel()
	s := modsService()
	r := inMods(t, s, "en", 80, 24)
	r.keys("down", "enter")
	r.opened("EasyAuth", "easyauth-3.4.1.jar")
	if got := r.buttons(); !slices.Equal(got, []string{"Close", "Disable", "Update to 3.4.2", "Change version…", "Check for an update", "Delete"}) {
		t.Fatalf("buttons %q", got)
	}
	r.press("Update to 3.4.2")
	r.shows("1 change not applied: update EasyAuth")
	r.pass(time.Second)
	r.keys("enter")
	r.opened("EasyAuth")
	r.press("Do not update")
	r.shows("Nothing marked")
	r.pass(time.Second)
	r.keys("enter")
	r.opened("EasyAuth")
	buttons := r.m.popup.dialog.sheet(r.m).buttons
	if !buttons[slices.IndexFunc(buttons, func(b button) bool { return b.label == "Delete" })].loses {
		t.Errorf("Delete loses nothing")
	}
	r.press("Delete")
	r.shows("1 change not applied: delete EasyAuth", "[delete]")
	if c := r.m.mods.changes; len(c) != 1 || c[0].Action != "remove" {
		t.Errorf("changes %+v", c)
	}
}

// A check asks Modrinth now; what it finds can be marked.
func TestModsCheck(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().checks = map[string]api.ModCheck{"lithium-0.21.2.jar": {File: "lithium-0.21.2.jar", Name: "Lithium",
		Update:  &state.ModUpdate{File: "lithium-0.21.2.jar", Name: "Lithium", From: "0.21.2", To: "0.21.3"},
		With:    []state.ModUpdate{{Name: "Fabric API", To: "0.140", Dependency: true}},
		Missing: []api.ModConflict{{Name: "Lithium", With: "Fabric API"}}}}
	r := inMods(t, s, "en", 80, 24)
	r.keys("enter")
	r.opened("Lithium")
	r.press("Check for an update")
	r.opened("Lithium 0.21.2 → 0.21.3", "with: new dependency: Fabric API", "Lithium may need Fabric API, which is not there")
	r.press("Mark the update")
	r.shows("1 change not applied: update Lithium", "→ 0.21.3")
}

// Apply shows the plan with the players and the backup, as a restore does, and sends what
// was marked with the plan that was read. Once applied, the list is empty.
func TestModsApply(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().plan = func(changes []state.ModChange) api.ModsPlan {
		p := asAsked(changes)
		p.Lost, p.Restart = []string{"Lithium"}, true
		return p
	}
	s.modsOf().progress = []api.Progress{{Step: msg("mods.done")}}
	s.waits["mods apply"] = make(chan struct{})
	r := inMods(t, s, "en", 80, 24)
	r.keys("space")
	r.shows("1 change not applied")
	r.keys("tab")
	r.focused("Apply and restart…")
	r.keys("enter")
	r.opened("Apply changes to mods", "disabled: Lithium", "The blocks and items of Lithium go from the world", "Make a backup first", "3 players will be disconnected")
	if !strings.Contains(r.plain(), "[ Cancel ]") {
		t.Fatalf("the focus is not on Cancel\n%s", r.plain())
	}
	if !r.m.popup.dialog.sheet(r.m).danger {
		t.Errorf("it is not red")
	}
	r.press("Apply")
	r.shows("Changing mods")
	r.until("the request", func() bool { return len(s.seenMods().applied) == 1 })
	got := s.seenMods().applied[0]
	if got.ID == "" || got.Plan != "plan ·" || got.Backup == nil || !*got.Backup ||
		!slices.Equal(got.Changes, []state.ModChange{{Action: "disable", File: "lithium-0.21.2.jar", SHA512: "aa11", Name: "Lithium"}}) {
		t.Fatalf("applied %+v", got)
	}
	s.change(func() { close(s.waits["mods apply"]) })
	r.opened("The changes to mods are in place")
	r.keys("enter")
	r.shows("Nothing marked")

	// Stopped, it says that it starts.
	s.change(func() { s.st.Phase = "stopped" })
	r.polled()
	r.pass(time.Second)
	r.keys("space", "tab")
	r.focused("Apply and start…")
}

func TestModsApplyInLittleRoom(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		r := inMods(t, modsService(), lang, 30, 20)
		r.keys("space", "tab", "enter")
		r.opened(r.m.p.T("tui.mods.apply_title"), "Lithium")
		r.fits(30, 20)
	}
}

// What makes the plan another one by the time it is applied is shown, and asked again.
func TestModsApplyPlanChanged(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.fails["mods apply"] = api.ErrPlanChanged
	r := inMods(t, s, "en", 80, 24)
	r.keys("space", "tab", "enter")
	r.opened("Apply changes to mods")
	r.press("Apply")
	r.opened("What it would do is no longer what was", "disabled: Lithium")
}

// A start that fails with the new jars says so, and the marks applied leave: the jars moved.
// Any other failure says that the mods did not change, and keeps the marks.
func TestModsApplyStartFailed(t *testing.T) {
	t.Parallel()
	for _, keys := range [][]string{{"mods.stays_stopped"}, {"mods.start_not_stopped"}, {"mods.lost", "mods.stays_stopped"}, {"mods.put_back"}} {
		t.Run(strings.Join(keys, " "), func(t *testing.T) {
			t.Parallel()
			s := modsService()
			e := &api.Error{Code: 409, Msgs: []i18n.Message{msg("update.failed", "x")}}
			for _, k := range keys {
				e.Msgs = append(e.Msgs, msg(k, "y"))
			}
			s.fails["mods apply"] = e
			r := inMods(t, s, "en", 80, 24)
			r.keys("space")
			r.shows("1 change not applied")
			r.keys("tab", "enter")
			r.opened("Apply changes to mods")
			r.press("Apply")
			if keys[0] == "mods.lost" || keys[0] == "mods.put_back" {
				r.opened("The mods did not change")
				r.keys("enter")
				r.shows("1 change not applied")
				return
			}
			r.opened("Minecraft did not start with the new mods")
			s.withMods(func(f *modsFake) { f.list.Installed[0].File += ".disabled"; f.list.Installed[0].Disabled = true })
			s.change(func() { s.st.History = append([]state.Event{event(0, "", "mods_failed", "")}, s.st.History...) })
			r.keys("enter")
			r.shows("Nothing marked")
			if r.says("Taken out") || len(r.m.mods.changes) != 0 || r.m.mods.dropped != nil {
				t.Errorf("changes %+v, dropped %q\n%s", r.m.mods.changes, r.m.mods.dropped, r.text())
			}
		})
	}
}

// A start that fails blaming a mod says it once, with the backup by its id and the button to
// disable it, and no command of the CLI: in the window of the change and in the tab.
func TestModsStartFailedSaysTheCulpritOnce(t *testing.T) {
	t.Parallel()
	id := "20261222-154846-KBSIU"
	roto := state.Blamed{File: "roto-1.0.0.jar", Name: "Roto", Reason: "missing", Other: "Fabric Loader", Versions: "version 99 or later", Offer: true}
	why := []i18n.Message{msg("mods.blamed_failed", i18n.Embed(roto.Message())), msg("mods.backup_made", id)}
	culprit := `Roto necesita Fabric Loader; el log pide: "version 99 or later"`
	s := modsService()
	s.fails["mods apply"] = &api.Error{Code: 409, Msgs: why}
	r := inMods(t, s, "es", 100, 30)
	r.keys("space", "tab", "enter")
	r.press("Aplicar")
	r.opened("Minecraft no arrancó con los mods nuevos", "Se queda parado: Roto necesita", "backup de antes del cambio es", id)
	if r.says("mcsctl") || strings.Count(r.text(), "no arrancó") != 1 {
		t.Errorf("a command in the window\n%s", r.text())
	}
	r.keys("enter")
	s.withMods(func(f *modsFake) {
		f.list.LastFailure = &state.Failure{At: time.Now().Add(-time.Minute), Reason: why, Blamed: []state.Blamed{roto}}
	})
	s.change(func() { s.st.History = append([]state.Event{event(0, "", "mods_failed", "")}, s.st.History...) })
	r.shows("Los últimos cambios de mods fallaron", "y se queda parado: "+culprit, "El mundo se queda como está; el backup de antes del cambio es "+id, "Desactivar Roto")
	if r.says("mcsctl") || strings.Count(r.text(), "Roto necesita") != 1 {
		t.Errorf("the tab\n%s", r.text())
	}
}

// The summary warns of the failed start with the backup by its id, as the tab does.
func TestSummarySaysTheBackupOfAFailedStartByItsID(t *testing.T) {
	t.Parallel()
	id := "20261222-154846-KBSIU"
	roto := state.Blamed{File: "roto-1.0.0.jar", Name: "Roto", Reason: "missing", Other: "Fabric Loader", Offer: true}
	s := newService()
	s.st.Warnings = []i18n.Message{msg("mods.blamed_failed", i18n.Embed(roto.Message(), msg("mods.backup_made", id)))}
	r := newRig(t, s, "es", 100, 30)
	r.shows("Roto necesita Fabric Loader", "el backup de antes del cambio es "+id)
	if r.says("mcsctl") {
		t.Errorf("a command of the CLI\n%s", r.text())
	}
}

// A plan that cannot be applied says why in the window.
func TestModsPlanRefused(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().plan = func(changes []state.ModChange) api.ModsPlan {
		p := asAsked(changes)
		p.Stale = []api.StaleChange{{ModChange: changes[0], Why: "gone"}}
		p.Problems = []i18n.Message{msg("mods.stale", "Lithium")}
		p.NoBackup.Problems = p.Problems
		p.Offline = true
		return p
	}
	r := inMods(t, s, "en", 80, 24)
	r.keys("space", "tab", "enter")
	r.opened("Apply changes to mods", "Cannot be done: disable Lithium", "a mod that needs one of those disabled may stay enabled")
	if got := r.buttons(); !slices.Equal(got, []string{"Cancel"}) {
		t.Errorf("buttons %q", got)
	}
}

// There is no Undo, even where a service of before says that there is one.
func TestModsHasNoUndo(t *testing.T) {
	t.Parallel()
	for lang, undo := range map[string]string{"en": "Undo…", "es": "Deshacer…"} {
		s := modsService()
		must(t, json.Unmarshal([]byte(`{"undo":true}`), &s.modsOf().list))
		s.modsOf().progress = []api.Progress{{Step: msg("mods.done")}}
		r := inMods(t, s, lang, 80, 24)
		r.keys("space", "tab", "enter")
		sheet := func() []button {
			if r.m.popup == nil {
				return nil
			}
			return r.m.popup.dialog.sheet(r.m).buttons
		}
		r.until("the plan", func() bool { return len(sheet()) > 1 })
		r.press(sheet()[len(sheet())-1].label)
		r.until("the request", func() bool { return len(s.seenMods().applied) == 1 })
		r.opened(r.m.p.T("mods.done"))
		r.keys("enter")
		r.shows(r.m.p.T("tui.mods.nothing_marked"))
		if r.says(undo) {
			t.Errorf("%s: it offers to undo\n%s", lang, r.text())
		}
	}
}

// The last failure names the mods it blames, and offers to turn them off: that marks them.
func TestModsBlamed(t *testing.T) {
	t.Parallel()
	s := modsService()
	blamed := state.Blamed{File: "sodium-extra.jar", SHA512: "ee55", Name: "Sodium Extra", Reason: "missing", Other: "Sodium", Offer: true}
	s.modsOf().list.LastFailure = &state.Failure{At: time.Now().Add(-time.Minute), Reason: []i18n.Message{msg("mods.blamed_failed", i18n.Embed(blamed.Message()))},
		Blamed: []state.Blamed{blamed}}
	r := inMods(t, s, "en", 80, 24)
	r.shows("The last changes to mods failed", "Minecraft did not start with the new mods and stays stopped: Sodium Extra needs Sodium")
	r.keys("tab")
	r.focused("Disable Sodium Extra")
	r.keys("enter")
	r.shows("1 change not applied: disable Sodium Extra")
	if c := r.m.mods.changes; !slices.Equal(c, []state.ModChange{{Action: "disable", File: "sodium-extra.jar", SHA512: "ee55", Name: "Sodium Extra"}}) {
		t.Errorf("changes %+v", c)
	}
	r.fits(80, 24)
}

// Leaving with changes that are not applied asks, with the focus on staying; without them it
// does not.
func TestModsLeaving(t *testing.T) {
	t.Parallel()
	r := inMods(t, modsService(), "en", 80, 24)
	r.keys("space", "ctrl+c")
	r.opened("1 change to mods is not applied", "disable Lithium")
	if !strings.Contains(r.plain(), "[ Cancel ]") || !r.m.popup.dialog.sheet(r.m).buttons[1].loses {
		t.Fatalf("the focus is not on Cancel, or leaving loses nothing\n%s", r.plain())
	}
	r.keys("enter")
	if r.quit || r.m.popup != nil {
		t.Fatalf("Cancel leaves")
	}
	r.keys("ctrl+c")
	r.press("Leave without them")
	r.until("leaves", func() bool { return r.quit })

	r = inMods(t, modsService(), "en", 80, 24)
	r.keys("ctrl+c")
	r.until("leaves", func() bool { return r.quit })
}

// Discard asks first; the list is only in this panel.
func TestModsDiscard(t *testing.T) {
	t.Parallel()
	r := inMods(t, modsService(), "es", 80, 24)
	r.keys("space", "down", "space")
	r.shows("2 cambios sin aplicar")
	r.keys("tab", "right")
	r.focused("Descartar…")
	r.keys("enter")
	r.opened("¿Descartar los cambios?", "desactivar Lithium", "desactivar EasyAuth")
	r.press("Descartar")
	r.shows("Nada marcado")
}

// The summary says how many are on and off, the changes not applied, and the automatic
// backup that failed.
func TestModsInTheSummary(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.st.Warnings = []i18n.Message{msg("backup.automatic_no_space", "2.1 GB", "/var/backups/mcsctl")}
	r := newRig(t, s, "en", 80, 24)
	r.shows("Mods", "4 enabled, 1 disabled", "The last automatic backup had no room: 2.1 GB are missing")
	r.keys("4", "space", "shift+tab", "1")
	r.shows("4 enabled, 1 disabled · 1 change not applied")
	r.fits(80, 24)
}

// With many mods, long names and every warning, it fits at 80x24 in both languages, and in
// smaller windows.
func TestModsFit(t *testing.T) {
	t.Parallel()
	s := modsService()
	list := someMods()
	for i := range 30 {
		list.Installed = append(list.Installed, api.Mod{File: strings.Repeat("x", i) + ".jar", SHA512: "x", Name: "A mod with a very long name indeed " + strings.Repeat("x", i),
			Version: "1.0.0+build.12345-fabric-26.3", Project: "p", Update: &state.ModUpdate{To: "1.0.1+build.12346-fabric-26.3"}})
	}
	list.LastFailure = &state.Failure{At: time.Now(), Reason: []i18n.Message{msg("update.failed", "Minecraft did not start")},
		Blamed: []state.Blamed{{File: "sodium-extra.jar", Name: "Sodium Extra", Reason: "missing", Other: "Sodium", Offer: true}}}
	s.modsOf().list = list
	s.modsOf().plan = func(changes []state.ModChange) api.ModsPlan {
		p := asAsked(changes)
		p.Lost, p.Copies, p.Offline = []string{"Lithium"}, []string{"FerriteCore"}, true
		p.Broken = []api.ModConflict{{Name: "Iris", With: "Sodium", Certain: true}}
		return p
	}
	for _, lang := range []string{"en", "es"} {
		r := inMods(t, s, lang, 80, 24)
		r.keys("space", "down", "space", "down", "space")
		r.fits(80, 24)
		r.keys("tab")
		r.fits(80, 24)
		for _, size := range [][2]int{{60, 16}, {40, 10}} {
			r.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			r.fits(size[0], size[1])
		}
	}
}

// What a jar says of itself is the owner's, not ours: no control of the terminal, and never
// more than its column.
func TestModsAreBounded(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().list.Installed[0].Name = "Evil\x1b[2J" + strings.Repeat("y", 5000)
	s.modsOf().list.Installed[0].Version = "1.0\x1b]52;c;aGk=\x07" + strings.Repeat("9", 5000)
	r := inMods(t, s, "en", 80, 24)
	r.shows("Evil")
	if raw := r.raw(); strings.Contains(raw, "\x1b[2J") || strings.Contains(raw, "\x1b]52") {
		t.Errorf("the terminal gets %q", raw)
	}
	r.keys("space")
	r.shows("1 change not applied")
	r.fits(80, 24)
}

// The mouse: a click on the mark turns the mod on or off, one on its name opens its actions,
// and the buttons press.
func TestModsMouse(t *testing.T) {
	t.Parallel()
	r := inMods(t, modsService(), "en", 80, 24)
	r.click("[x] EasyAuth")
	r.shows("1 change not applied: disable EasyAuth")
	x, y := r.find("[x] Sodium Extra")
	r.down(x-2, y) // where the focus mark goes is the mark's too
	r.up(x-2, y)
	r.shows("2 changes not applied: disable EasyAuth · disable Sodium Extra")
	r.click("Essential Commands")
	r.opened("essential-commands.jar.disabled")
	r.keys("esc")
	r.click("Apply and restart…")
	r.opened("Apply changes to mods")
}

// The rows of the buttons are those of all that can be there, so a mark never moves the
// table, whatever the failure blames.
func TestModsMarkKeepsTheTable(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().list.LastFailure = &state.Failure{At: time.Now().Add(-time.Minute), Reason: []i18n.Message{msg("update.failed", "Minecraft did not start")},
		Blamed: []state.Blamed{{File: "sodium-extra.jar", SHA512: "ee55", Name: "Sodium Extra", Reason: "missing", Other: "Sodium", Offer: true}}}
	for _, w := range []int{80, 40} {
		r := inMods(t, s, "es", w, 24)
		r.shows("Desactivar Sodium Extra")
		lithium, marked := r.rowOf("Lithium"), r.rowOf("Nada marcado")
		r.keys("space")
		r.shows("1 cambio sin aplicar", "Aplicar y reiniciar…")
		if r.rowOf("Lithium") != lithium || r.rowOf("1 cambio sin aplicar") != marked {
			t.Errorf("%d: the table moved\n%s", w, r.text())
		}
		r.fits(w, 24)
	}
}

// When the list is read again, a mark whose file is gone or changed is taken out, and one
// line says which: as when an automatic update replaces the jar.
func TestModsFolderChanged(t *testing.T) {
	t.Parallel()
	s := modsService()
	r := inMods(t, s, "en", 80, 24)
	r.keys("space", "down", "space")
	r.shows("2 changes not applied")
	s.withMods(func(f *modsFake) {
		f.list.Installed[0].File, f.list.Installed[0].SHA512, f.list.Installed[0].Version = "lithium-0.21.3.jar", "ab12", "0.21.3"
	})
	s.change(func() { s.st.History = append([]state.Event{event(0, "", "update_mods", "")}, s.st.History...) })
	r.shows("1 change not applied: ! Taken out, its file changed or is gone: Lithium")
	if c := r.m.mods.changes; len(c) != 1 || c[0].File != "easyauth-3.4.1.jar" {
		t.Fatalf("changes %+v", c)
	}
	r.keys("up", "space")
	r.shows("2 changes not applied: disable EasyAuth · disable Lithium")
	r.fits(80, 24)

	// Discard, and an apply that goes well, leave nothing said of what was taken out.
	gone := func() {
		r.keys("space", "down", "space")
		r.shows("2 changes not applied")
		s.withMods(func(f *modsFake) { f.list.Installed[0].SHA512 += "x" })
		s.change(func() { s.st.History = append([]state.Event{event(0, "", "update_mods", "")}, s.st.History...) })
		r.shows("Taken out")
		r.keys("up")
	}
	r.keys("space", "down", "space", "up")
	r.shows("Nothing marked")
	gone()
	r.keys("tab", "right")
	r.focused("Discard…")
	r.keys("enter")
	r.press("Discard")
	r.shows("Nothing marked")
	r.keys("esc")
	gone()
	r.pass(time.Second) // an Enter after a pop-up is not one held down
	r.keys("tab", "enter")
	r.press("Apply")
	r.until("applied", func() bool { return len(s.seenMods().applied) == 1 && len(r.m.mods.changes) == 0 })
	r.shows("Nothing marked")
}

// A list that cannot be read is read again when the tab opens or the server changes, not at
// every look at the status.
func TestModsUnreadableOnce(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.fails["mods"] = errors.New("unreadable")
	r := newRig(t, s, "en", 80, 24)
	r.until("a status", r.m.online)
	r.keys("4")
	r.until("the error", func() bool { return r.m.mods.err != nil && !r.m.mods.asking && s.called("mods") >= 2 }) // the first status's read too
	n := s.called("mods")
	r.polled()
	r.polled()
	if got := s.called("mods"); got != n {
		t.Errorf("read %d more times", got-n)
	}
}

// Room for a backup is made in the Backups tab: here it is only said.
func TestModsNoRoom(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().plan = func(changes []state.ModChange) api.ModsPlan {
		p := asAsked(changes)
		p.Restart = true
		p.Problems = []i18n.Message{msg("backup.no_space", "/var/lib/mcsctl/backups", "2 GB", "1 GB", "2 GB")}
		p.Free = &api.FreeOffer{IDs: []string{"old"}, Bytes: 1 << 30}
		return p
	}
	r := inMods(t, s, "en", 80, 24)
	r.keys("space", "tab", "enter")
	r.opened("Apply changes to mods", "Delete old backups in the Backups tab to make room")
	if got := r.buttons(); !slices.Equal(got, []string{"Cancel"}) {
		t.Errorf("buttons %q", got)
	}
}

// A long name blamed is cut once, by the row of buttons.
func TestModsBlamedLongName(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().list.LastFailure = &state.Failure{At: time.Now(), Reason: []i18n.Message{msg("update.failed", "Minecraft did not start")},
		Blamed: []state.Blamed{{File: "sodium-extra.jar", Name: "BadName中文字符中文字符中文字符中文字符", Reason: "missing", Other: "Sodium", Offer: true}}}
	r := inMods(t, s, "es", 40, 24)
	r.shows("Desactivar BadName")
	if r.says("……") {
		t.Errorf("cut twice\n%s", r.text())
	}
}

// The box says whether the mod stays enabled once applied; Space flips it, and a box that
// says something else than now is yellow.
func TestModsBoxSaysWhatStaysOn(t *testing.T) {
	t.Parallel()
	r := inMods(t, modsService(), "en", 80, 24)
	r.shows("[x] Lithium", "[x] EasyAuth", "[ ] Essential Commands", "[x] mimod.jar")
	yellow := r.m.look.yellow.Render
	if strings.Contains(r.raw(), yellow("[x]")) || strings.Contains(r.raw(), yellow("[ ]")) {
		t.Errorf("a box is yellow with nothing marked")
	}
	r.keys("space")
	r.shows("[ ] Lithium")
	if !strings.Contains(r.raw(), yellow("[ ]")) {
		t.Errorf("the box marked is not yellow\n%q", r.raw())
	}
	r.keys("down", "down", "space")
	r.shows("[x] Essential Commands", "2 changes not applied: disable Lithium · enable Essential Commands")
	r.keys("space")
	r.shows("[ ] Essential Commands", "1 change not applied: disable Lithium")
	if r.m.mods.staysOn(r.m.mods.list.Installed[0]) || r.m.mods.staysOn(r.m.mods.list.Installed[2]) || !r.m.mods.staysOn(r.m.mods.list.Installed[1]) {
		t.Errorf("staysOn is not what the boxes say")
	}
}

// u marks the update with the box: two marks of one mod, both in the request.
func TestModsUpdateCombinesWithToggle(t *testing.T) {
	t.Parallel()
	s := modsService()
	r := inMods(t, s, "en", 80, 24)
	if strings.Contains(r.bar(), "u update") {
		t.Errorf("u is named where it does nothing: %q", r.bar())
	}
	r.keys("u")
	r.shows("Nothing marked")
	r.keys("down")
	r.until("u in the bar", func() bool { return strings.Contains(r.bar(), "u update") })
	r.keys("space", "u")
	r.shows("[ ] EasyAuth", "[update]", "2 changes not applied: disable EasyAuth · update EasyAuth")
	r.keys("u")
	r.shows("1 change not applied: disable EasyAuth")
	r.hides("[update]")
	r.keys("u")
	r.shows("2 changes not applied")
	r.fits(80, 24)
	r.keys("tab", "enter")
	r.opened("Apply changes to mods")
	r.press("Apply")
	r.until("the request", func() bool { return len(s.seenMods().applied) == 1 })
	want := []state.ModChange{{Action: "disable", File: "easyauth-3.4.1.jar", SHA512: "bb22", Name: "EasyAuth"},
		{Action: "update", File: "easyauth-3.4.1.jar", SHA512: "bb22", Name: "EasyAuth"}}
	if got := s.seenMods().applied[0].Changes; !slices.Equal(got, want) {
		t.Errorf("changes %+v", got)
	}
}

// Delete or Backspace marks the mod to be deleted, instead of its other marks; again, it
// takes that out.
func TestModsDeleteDropsOtherMarks(t *testing.T) {
	t.Parallel()
	r := inMods(t, modsService(), "en", 80, 24)
	if !strings.Contains(r.bar(), "Delete delete") {
		t.Errorf("the bar does not name Delete: %q", r.bar())
	}
	r.keys("down", "u", "space", "backspace")
	r.shows("1 change not applied: delete EasyAuth", "[delete]", "[ ] EasyAuth")
	if c := r.m.mods.changes; len(c) != 1 || c[0].Action != "remove" || c[0].File != "easyauth-3.4.1.jar" {
		t.Errorf("changes %+v", c)
	}
	r.keys("delete")
	r.shows("Nothing marked", "[x] EasyAuth")
	r.keys("delete", "u")
	r.shows("1 change not applied: update EasyAuth")
	if !strings.Contains(r.bar(), "u update Delete delete") {
		t.Errorf("the bar does not name u and Delete: %q", r.bar())
	}
	actions := func(want ...string) {
		t.Helper()
		var got []string
		for _, c := range r.m.mods.changes {
			got = append(got, c.Action+" "+c.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("changes %q, not %q", got, want)
		}
	}
	r.keys("down", "delete", "up", "space")
	r.shows("[ ] Essential Commands", "3 changes not applied")
	actions("update EasyAuth", "remove Essential Commands", "disable EasyAuth")
	r.keys("down", "space") // the box takes the place of a removal
	r.shows("[x] Essential Commands")
	actions("update EasyAuth", "disable EasyAuth", "enable Essential Commands")
}

// The menu says in words whether the mod is enabled, and why, if a change of version
// disabled it.
func TestModsMenuSaysEnabledInWords(t *testing.T) {
	t.Parallel()
	for lang, words := range map[string][3]string{
		"en": {"Enabled", "Disabled", "disabled by the change of version"},
		"es": {"Activado", "Desactivado", "desactivado por el cambio de versión"},
	} {
		s := modsService()
		s.modsOf().list.Installed[2].ByChange = true
		r := inMods(t, s, lang, 80, 24)
		says := func(want ...string) {
			t.Helper()
			r.until("the menu", func() bool { return r.m.popup != nil })
			var text []string
			for _, p := range r.m.popup.dialog.sheet(r.m).text {
				text = append(text, p.text)
			}
			for _, w := range want {
				if !slices.ContainsFunc(text, func(p string) bool { return strings.Contains(p, w) }) {
					t.Errorf("%s: no %q in %q", lang, w, text)
				}
			}
		}
		r.keys("enter")
		says(words[0])
		r.fits(80, 24)
		r.keys("esc")
		r.pass(time.Second)
		r.keys("down", "down", "enter")
		says(words[1], words[2])
		r.fits(80, 24)
	}
}

// backupPlan is a plan that moves files.
func backupPlan(s *service, change func(p *api.ModsPlan)) {
	s.modsOf().plan = func(changes []state.ModChange) api.ModsPlan {
		p := asAsked(changes)
		p.Restart = true
		if change != nil {
			change(&p)
		}
		return p
	}
}

// The backup box is always ticked; unticked, a yellow line says what is lost, and the
// request says no backup.
func TestModsBackupAlwaysTicked(t *testing.T) {
	t.Parallel()
	for lang, warning := range map[string]string{
		"en": "No backup: if something goes wrong, you will not be able to get the world back",
		"es": "Sin backup: si algo sale mal, no podrás recuperar el mundo",
	} {
		s := modsService()
		backupPlan(s, nil)
		r := inMods(t, s, lang, 80, 24)
		r.keys("space", "tab", "enter")
		box := r.m.p.T("tui.mods.backup_first")
		r.opened("☑ " + box)
		if r.says(warning[:12]) {
			t.Errorf("%s: it warns with the box ticked\n%s", lang, r.text())
		}
		r.keys("shift+tab", "space")
		r.shows("☐ "+box, warning)
		r.fits(80, 24)
		yellow := r.m.look.yellow.Render(warning[:12])
		if !strings.Contains(r.raw(), strings.TrimSuffix(yellow, "\x1b[m")) {
			t.Errorf("%s: the warning is not yellow\n%q", lang, r.raw())
		}
		r.press(r.m.p.T("tui.update.yes"))
		r.until("the request", func() bool { return len(s.seenMods().applied) == 1 })
		if b := s.seenMods().applied[0].Backup; b == nil || *b {
			t.Errorf("%s: backup %v", lang, b)
		}
	}
}

// A plan that moves no files has no backup, nor its box.
func TestModsNoBoxWithoutRestart(t *testing.T) {
	t.Parallel()
	s := modsService()
	r := inMods(t, s, "en", 80, 24)
	r.keys("space", "tab", "enter")
	r.opened("Apply changes to mods")
	if sh := r.m.popup.dialog.sheet(r.m); r.says("Make a backup first") || sh.box() != nil {
		t.Errorf("there is a box\n%s", r.text())
	}
	r.press("Apply")
	r.until("the request", func() bool { return len(s.seenMods().applied) == 1 })
	if b := s.seenMods().applied[0].Backup; b == nil || *b {
		t.Errorf("backup %v", b)
	}
}

// Where only the backup lacks room, it says that without it there is.
func TestModsFitsWithoutBackup(t *testing.T) {
	t.Parallel()
	s := modsService()
	backupPlan(s, func(p *api.ModsPlan) {
		p.Problems = []i18n.Message{msg("backup.no_space", "/var/lib/mcsctl/backups", "2 GB", "1 GB", "2 GB")}
	})
	r := inMods(t, s, "en", 80, 24)
	r.keys("space", "tab", "enter")
	r.opened("Apply changes to mods", r.m.p.T("tui.mods.fits_without_backup"))
	r.keys("shift+tab", "space")
	r.hides(r.m.p.T("tui.mods.fits_without_backup"))
	r.shows("No backup: if something goes wrong")
}

// A disabled mod on Modrinth can be checked and its update marked: it stays disabled.
func TestModsDisabledCheckAndUpdate(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().checks = map[string]api.ModCheck{"essential-commands.jar.disabled": {File: "essential-commands.jar.disabled", Name: "Essential Commands",
		Update: &state.ModUpdate{File: "essential-commands.jar.disabled", Name: "Essential Commands", From: "0.38", To: "0.39"}}}
	r := inMods(t, s, "en", 80, 24)
	r.keys("down", "down", "enter")
	r.opened("Disabled")
	r.press("Check for an update")
	r.opened("Essential Commands 0.38 → 0.39")
	r.press("Mark the update")
	r.shows("1 change not applied: update Essential Commands", "[ ] Essential Commands", "[update]")
	if r.m.mods.staysOn(r.m.mods.list.Installed[2]) {
		t.Errorf("the update enables it")
	}
}

// The table, with marks, tags and arrows, fits in both languages at 80x24 and 60x16.
func TestModsAt80x24(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		for _, size := range [][2]int{{80, 24}, {60, 16}} {
			s := modsService()
			s.modsOf().list.Installed[0].Name = "A mod with a very long name indeed"
			s.modsOf().list.Installed[0].Update = &state.ModUpdate{To: "0.21.3+build.12346-fabric-26.3"}
			r := inMods(t, s, lang, size[0], size[1])
			r.keys("space", "u", "down", "u", "down", "space", "down", "delete")
			r.shows("[" + r.m.p.T("cli.mods_action.remove") + "]")
			r.fits(size[0], size[1])
			r.keys("up", "up", "up")
			r.fits(size[0], size[1])
			r.keys("tab")
			r.fits(size[0], size[1])
			r.keys("enter")
			r.opened(r.m.p.T("tui.mods.apply_title"))
			r.fits(size[0], size[1])
		}
	}
}

// Two marks of a jar whose file changes are taken out with its name said once.
func TestModsFolderChangedNamesOnce(t *testing.T) {
	t.Parallel()
	s := modsService()
	r := inMods(t, s, "en", 80, 24)
	r.keys("down", "space", "u")
	r.shows("2 changes not applied")
	s.withMods(func(f *modsFake) { f.list.Installed[1].SHA512 += "x" })
	s.change(func() { s.st.History = append([]state.Event{event(0, "", "update_mods", "")}, s.st.History...) })
	r.shows("Taken out, its file changed or is gone: EasyAuth")
	if !slices.Equal(r.m.mods.dropped, []string{"EasyAuth"}) || len(r.m.mods.changes) != 0 {
		t.Errorf("dropped %q, changes %+v", r.m.mods.dropped, r.m.mods.changes)
	}
}

// withSodium is someMods with Sodium too, which "sod" finds with Sodium Extra.
func withSodium() *service {
	s := modsService()
	s.modsOf().list.Installed = append(s.modsOf().list.Installed,
		api.Mod{File: "sodium-0.6.5.jar", SHA512: "ff66", Name: "Sodium", Version: "0.6.5", Project: "AANobbMI"})
	return s
}

// / opens the filter, which takes what is typed, digits too. Esc empties it, and again
// closes it; Enter goes back to the list with the filter on.
func TestModsFilter(t *testing.T) {
	t.Parallel()
	r := inMods(t, withSodium(), "en", 80, 24)
	r.keys("/")
	r.types("sod")
	r.shows("Mods · Fabric 26.3 · filter: sod", "Sodium Extra", "[x] Sodium ")
	r.hides("Lithium")
	r.fits(80, 24)
	r.keys("esc")
	r.shows("Lithium")
	if !r.m.mods.filtering || r.m.mods.filter.Value() != "" {
		t.Errorf("the first Esc does not only empty it: %q, %v", r.m.mods.filter.Value(), r.m.mods.filtering)
	}
	r.keys("esc")
	r.until("closed", func() bool { return !r.m.mods.filtering })
	r.keys("/")
	r.types("5")
	r.shows("filter: 5")
	if r.m.screen != modsTab {
		t.Fatalf("a digit opens a tab")
	}
	r.keys("backspace")
	r.types("SOD")
	r.keys("enter")
	r.until("the list", func() bool { return !r.m.mods.filtering })
	r.keys("space") // the focus stayed on Sodium, which "5" found and "SOD" does too
	r.shows("1 change not applied: disable Sodium", "filter: SOD")
	r.keys("esc")
	r.shows("Lithium")
	r.hides("filter:")

	for _, lang := range []string{"en", "es"} {
		for _, size := range [][2]int{{80, 24}, {60, 16}} {
			r := inMods(t, withSodium(), lang, size[0], size[1])
			r.keys("down", "/")
			r.types("sod")
			r.shows(r.m.p.T("tui.mods.filter", "sod"))
			r.fits(size[0], size[1])
			r.keys("down")
			r.fits(size[0], size[1])
		}
	}
}

// A mark on a mod that the filter hides stays, in the row of the marks and in the request.
func TestModsFilterKeepsMarks(t *testing.T) {
	t.Parallel()
	s := withSodium()
	r := inMods(t, s, "en", 80, 24)
	r.keys("space", "/")
	r.types("sod")
	r.keys("enter")
	r.hides("[ ] Lithium")
	r.keys("space")
	r.shows("2 changes not applied: disable Lithium · disable Sodium Extra")
	r.keys("tab", "enter")
	r.opened("Apply changes to mods")
	r.press("Apply")
	r.until("the request", func() bool { return len(s.seenMods().applied) == 1 })
	want := []state.ModChange{{Action: "disable", File: "lithium-0.21.2.jar", SHA512: "aa11", Name: "Lithium"},
		{Action: "disable", File: "sodium-extra.jar", SHA512: "ee55", Name: "Sodium Extra"}}
	if got := s.seenMods().applied[0].Changes; !slices.Equal(got, want) {
		t.Errorf("changes %+v", got)
	}
}

// A filter that finds nothing says so, and no key marks anything.
func TestModsFilterNoMatch(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		r := inMods(t, modsService(), lang, 80, 24)
		r.keys("/")
		r.types("zzz")
		r.shows(r.m.p.T("tui.mods.no_match"))
		r.fits(80, 24)
		r.keys("enter", "space", "u", "delete", "enter")
		r.shows(r.m.p.T("tui.mods.no_match"))
		if len(r.m.mods.changes) != 0 || r.m.popup != nil {
			t.Errorf("%s: changes %+v, pop-up %v", lang, r.m.mods.changes, r.m.popup)
		}
		r.fits(80, 24)
	}
}

// With more mods than rows, the row under the table says which are seen.
func TestModsPageSaysWhere(t *testing.T) {
	t.Parallel()
	s := modsService()
	var many []api.Mod
	for i := range 120 {
		many = append(many, api.Mod{File: "m" + strconv.Itoa(i) + ".jar", SHA512: "x", Name: "Mod " + strconv.Itoa(i), Version: "1.0", Project: "p"})
	}
	s.modsOf().list.Installed = many
	r := inMods(t, s, "en", 80, 24)
	page := regexp.MustCompile(`(\d+)–(\d+) of 120`)
	where := func() []string {
		t.Helper()
		var got []string
		r.until("the page", func() bool { got = page.FindStringSubmatch(r.text()); return got != nil })
		return got
	}
	if got := where(); got[1] != "1" {
		t.Fatalf("the first page says %q\n%s", got[0], r.text())
	}
	r.keys("pgdown", "pgdown")
	if got := where(); got[1] == "1" {
		t.Errorf("PgDn does not move it: %q\n%s", got[0], r.text())
	}
	r.keys("end")
	if got := where(); got[2] != "120" {
		t.Errorf("the end says %q", got[0])
	}
	r.fits(80, 24)
}

// lithiumGames gives Lithium the games that its version is for.
func lithiumGames(games ...string) *service {
	s := modsService()
	s.modsOf().list.Installed[0].Games = games
	return s
}

// The games of each jar are a column where it fits; else they are in the menu of the mod.
func TestModsGamesColumnWhereItFits(t *testing.T) {
	t.Parallel()
	s := lithiumGames("26.3", "26.2", "26.1", "1.21.5", "1.21.4")
	r := inMods(t, s, "en", 120, 24)
	r.shows("1.21.4 – 26.3")
	if line := strings.Split(r.text(), "\n")[r.rowOf("Lithium")]; !strings.Contains(line, "1.21.4 – 26.3") {
		t.Errorf("not in the row of Lithium: %q", line)
	}
	r.fits(120, 24)

	r = inMods(t, s, "en", 80, 24)
	r.hides("1.21.4 – 26.3")
	r.keys("enter")
	r.opened("Game versions: 1.21.4 – 26.3")
	r.fits(80, 24)
}

// A jar whose version is not for the game of the server has a yellow "!" by its games.
func TestModsGamesMarkOtherGame(t *testing.T) {
	t.Parallel()
	s := lithiumGames("26.2", "26.1")
	s.modsOf().list.Installed[1].Games = []string{"26.3"}
	r := inMods(t, s, "en", 120, 24)
	r.shows("26.1 – 26.2 !")
	yellow := r.m.look.yellow.Render("!")
	rows := strings.Split(r.raw(), "\n")
	if !strings.Contains(rows[r.rowOf("Lithium")], yellow) {
		t.Errorf("no yellow ! by the games of Lithium: %q", rows[r.rowOf("Lithium")])
	}
	if strings.Contains(rows[r.rowOf("EasyAuth")], "!") {
		t.Errorf("a ! for a jar of the game: %q", rows[r.rowOf("EasyAuth")])
	}
}

// The menu says in words that the version of a jar is not said to be for the server's game.
func TestModsMenuSaysOtherGame(t *testing.T) {
	t.Parallel()
	for lang, words := range map[string]string{"en": "Does not say it works with 26.3", "es": "No dice que funcione con 26.3"} {
		r := inMods(t, lithiumGames("26.2", "26.1"), lang, 80, 24)
		r.keys("enter")
		r.opened("Lithium", words)
		r.fits(80, 24)
		r.keys("esc", "down")
		r.pass(time.Second)
		r.keys("enter")
		r.opened("EasyAuth")
		if r.says(words) {
			t.Errorf("%s: said of a jar with no games", lang)
		}
	}
}

// A jar that could not be read whole says so in its menu.
func TestModsNotWholeIsSaid(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().list.Installed[0].Partial = true
	r := inMods(t, s, "es", 80, 24)
	r.keys("enter")
	r.opened("Lithium", r.m.p.T("tui.mods.not_whole"))
	r.fits(80, 24)
	r.keys("esc", "down")
	r.pass(time.Second)
	r.keys("enter")
	r.opened("EasyAuth")
	if r.says(r.m.p.T("tui.mods.not_whole")) {
		t.Errorf("a jar read whole is said not to be")
	}
}

// Space, u, Delete and / are always in the bar where they do something, at 80 columns
// without colours.
func TestModsBarKeepsMarkKeys(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		r := inMods(t, modsService(), lang, 80, 24)
		p := r.m.p
		want := func(keys ...string) {
			t.Helper()
			bar := r.bar()
			for _, k := range keys {
				if !strings.Contains(bar, k) {
					t.Errorf("%s: no %q in %q", lang, k, bar)
				}
			}
		}
		space, u, del, slash := "Space "+p.T("tui.mods.toggle"), "u "+p.T("tui.mods.update"), "Delete "+p.T("tui.mods.delete_key"), "/ "+p.T("tui.filter")
		want(space, del, slash, "Enter "+p.T("tui.mods.more"), "Ctrl+C")
		r.keys("down")
		r.until("u in the bar", func() bool { return strings.Contains(r.bar(), u) })
		want(space, u, del, slash, "Ctrl+C")
		r.keys("/")
		r.types("easy")
		want("Enter "+p.T("tui.back"), "Esc", "Ctrl+C")
		if strings.Contains(r.bar(), "1-7") {
			t.Errorf("%s: the digits are named for the tabs while they are written: %q", lang, r.bar())
		}
		r.keys("enter") // Esc empties the filter, which the title says: it is the first to go
		want(space, u, del, slash, "Ctrl+C")
	}
}

// «Change version…» opens the card of the mod, and a version marks an update to it.
func TestMenuChangeVersion(t *testing.T) {
	t.Parallel()
	for lang, label := range map[string]string{"en": "Change version…", "es": "Cambiar versión…"} {
		s := modsService()
		card := lithium()
		card.Downloads = 5_000_000
		s.catalogOf().cards["lithium-0.21.2.jar"] = card
		r := inMods(t, s, lang, 80, 24)
		r.keys("enter")
		r.press(label)
		r.until("the card", func() bool { d, ok := r.m.popup.dialog.(*modCard); return ok && !d.asking })
		r.shows("0.21.3", "0.21.2", "CaffeineMC", r.m.p.T("cli.mods_downloads", present.Downloads(r.m.p, card.Downloads)))
		r.fits(80, 24)
		r.press(r.m.p.T("tui.mods.card_change"))
		want := []state.ModChange{{Action: "update", Project: "gvQqBUqZ", File: "lithium-0.21.2.jar", SHA512: "aa11", Name: "Lithium", Version: "l3"}}
		if !slices.Equal(r.m.mods.changes, want) {
			t.Fatalf("%s: changes %+v", lang, r.m.mods.changes)
		}
		r.until("closed", func() bool { return r.m.popup == nil })
	}
}

// The card of a jar of the owner says what it declares, and has nothing to press.
func TestMenuChangeVersionOwn(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.catalogOf().cards["mimod.jar"] = api.ModCard{ModHit: api.ModHit{Title: "mimod.jar"}, File: "mimod.jar", Own: true, Declared: "26.3"}
	r := inMods(t, s, "es", 80, 24)
	r.keys("down", "down", "down", "enter")
	r.press("Cambiar versión…")
	r.until("the card", func() bool { d, ok := r.m.popup.dialog.(*modCard); return ok && !d.asking })
	r.shows("no está en Modrinth", "26.3")
	if r.says(r.m.p.T("cli.mods_downloads", "0")) {
		t.Errorf("downloads of an own jar\n%s", r.text())
	}
	if got := r.buttons(); !slices.Equal(got, []string{"Cerrar"}) {
		t.Errorf("buttons %q", got)
	}
}

// A downgrade is warned of in yellow, and the backup box stays ticked.
func TestApplyDowngradeWarnsYellow(t *testing.T) {
	t.Parallel()
	for lang, warning := range map[string]string{
		"en": "Going back to an older version can break what the mod saved in the world",
		"es": "Bajar de versión puede romper lo que el mod guardó en el mundo",
	} {
		s := modsService()
		backupPlan(s, func(p *api.ModsPlan) { p.Downgrade = true })
		r := inMods(t, s, lang, 80, 24)
		r.keys("space", "tab", "enter")
		r.opened("☑ " + r.m.p.T("tui.mods.backup_first"))
		r.shows(warning)
		r.fits(80, 24)
		if !strings.Contains(r.raw(), strings.TrimSuffix(r.m.look.yellow.Render(warning[:12]), "\x1b[m")) {
			t.Errorf("%s: the warning is not yellow\n%q", lang, r.raw())
		}
	}
}

// Jars copied as root are said under the table, and only then.
func TestRootNote(t *testing.T) {
	t.Parallel()
	for lang, note := range map[string]string{"en": "Root jars: sudo mv them out of mods, then mcsctl mods add ./FILE.jar", "es": "Jars de root: sácalos de mods (sudo mv) y mcsctl mods add ./FICHERO.jar"} {
		s := modsService()
		r := inMods(t, s, lang, 80, 24)
		if r.says(note[:15]) {
			t.Errorf("%s: a note with no jar of root\n%s", lang, r.text())
		}
		s2 := modsService()
		s2.modsOf().list.Installed[3].Root = true
		r = inMods(t, s2, lang, 80, 24)
		r.shows(note)
		r.fits(80, 24)
	}
}

// The room of the changes is forgotten when the tab does not draw it, so a smaller window
// does not put the search below the screen.
func TestChangesRowForgotten(t *testing.T) {
	t.Parallel()
	r := inMods(t, modsService(), "en", 80, 24)
	r.text()
	if r.m.mods.changesRow == 0 {
		t.Fatal("no row of changes")
	}
	r.m.mods.loaded = false
	r.m.mods.err = errors.New("down")
	r.text()
	if r.m.mods.changesRow != 0 {
		t.Errorf("changesRow %d", r.m.mods.changesRow)
	}
}
