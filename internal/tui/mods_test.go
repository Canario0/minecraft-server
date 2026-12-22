package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

// modsFake is what the service has of the mods. It is used with service.mu held.
type modsFake struct {
	list     api.Mods
	plan     func(changes []state.ModChange) api.ModsPlan // nil plans each change as asked
	undo     api.ModsPlan
	checks   map[string]api.ModCheck
	versions map[string]api.ModVersions
	progress []api.Progress // what an apply says before it waits for waits["mods apply"]

	plans             [][]state.ModChange
	applied, reverted []api.ApplyModsRequest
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
	f.plans, f.applied, f.reverted = slices.Clone(f.plans), slices.Clone(f.applied), slices.Clone(f.reverted)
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

func (s *service) RevertPlan(ctx context.Context) (api.ModsPlan, error) {
	if err := s.do(ctx, "mods undo plan"); err != nil {
		return api.ModsPlan{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.modsOf().undo, nil
}

func (s *service) RevertMods(ctx context.Context, r api.ApplyModsRequest, _ func(api.Progress)) error {
	s.change(func() { f := s.modsOf(); f.reverted = append(f.reverted, r) })
	return s.do(ctx, "mods undo")
}

func (s *service) CheckMod(ctx context.Context, file string) (api.ModCheck, error) {
	if err := s.do(ctx, "mods check"); err != nil {
		return api.ModCheck{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.modsOf().checks[file], nil
}

func (s *service) ModVersions(ctx context.Context, file string) (api.ModVersions, error) {
	if err := s.do(ctx, "mods versions"); err != nil {
		return api.ModVersions{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.modsOf().versions[file], nil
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
	r.keys("3")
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
		"en": {"1 Summary", "2 Console", "3 Mods", "4 Backups", "5 Updates", "6 Settings", "Mods · Fabric 26.3",
			"● Lithium", "● EasyAuth", "3.4.1", "→ 3.4.2", "○ Essential Commands", "own", "Nothing marked"},
		"es": {"1 Resumen", "2 Consola", "3 Mods", "4 Backups", "5 Updates", "6 Ajustes", "● En marcha ▾", "Mods · Fabric 26.3",
			"● Lithium", "○ Essential Commands", "propio", "Nada marcado"},
	} {
		r := inMods(t, modsService(), lang, 80, 24)
		r.shows(want...)
		r.fits(80, 24)
		if r.says("gvQqBUqZ") {
			t.Errorf("an ID of Modrinth is shown\n%s", r.text())
		}
		r.keys("6")
		r.until("the settings", func() bool { return r.m.screen == settingsTab })
		r.keys("shift+tab", "4")
		r.until("the backups", func() bool { return r.m.screen == backupsTab })
	}

	// With Paper the tab is the same; with Vanilla there is no tab, and the numbers are as before.
	paper := modsService()
	paper.st.Loader = "paper"
	r := inMods(t, paper, "en", 80, 24)
	r.shows("1 Summary  2 Console  3 Mods  4 Backups  5 Updates  6 Settings", "Mods · Paper 26.3")
	r.fits(80, 24)
	vanilla := newService()
	vanilla.st.Loader = "vanilla"
	r = newRig(t, vanilla, "en", 80, 24)
	r.shows("3 Backups", "5 Settings")
	if r.says("Mods") {
		t.Errorf("a Vanilla server has mods\n%s", r.text())
	}
	r.keys("3")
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
	r.shows("1 change not applied: turn off Lithium", "[turn off]")
	if got := r.rowOf("Lithium"); got != before {
		t.Errorf("the table moved from row %d to %d", before, got)
	}
	if !slices.Equal(r.m.mods.changes, []state.ModChange{{Action: "disable", File: "lithium-0.21.2.jar", SHA512: "aa11", Name: "Lithium"}}) {
		t.Fatalf("changes %+v", r.m.mods.changes)
	}
	r.keys("down", "down", "space") // the one that is off is turned on
	r.shows("2 changes not applied: turn off Lithium · turn on Essential Commands")
	r.keys("up", "up", "space") // the opposite of a change takes it out
	r.shows("1 change not applied: turn on Essential Commands")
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
	if got := r.buttons(); !slices.Equal(got, []string{"Close", "Turn off", "Update to 3.4.2", "Check for an update", "Compatible versions", "Delete"}) {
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
	if !r.m.popup.dialog.sheet(r.m).buttons[5].loses {
		t.Errorf("Delete loses nothing")
	}
	r.press("Delete")
	r.shows("1 change not applied: delete EasyAuth", "[delete]")
	if c := r.m.mods.changes; len(c) != 1 || c[0].Action != "remove" {
		t.Errorf("changes %+v", c)
	}
}

// A check asks Modrinth now; what it finds can be marked. The versions say which games have one.
func TestModsCheckAndVersions(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().checks = map[string]api.ModCheck{"lithium-0.21.2.jar": {File: "lithium-0.21.2.jar", Name: "Lithium",
		Update:  &state.ModUpdate{File: "lithium-0.21.2.jar", Name: "Lithium", From: "0.21.2", To: "0.21.3"},
		With:    []state.ModUpdate{{Name: "Fabric API", To: "0.140", Dependency: true}},
		Missing: []api.ModConflict{{Name: "Lithium", With: "Fabric API"}}}}
	s.modsOf().versions = map[string]api.ModVersions{"lithium-0.21.2.jar": {File: "lithium-0.21.2.jar", Name: "Lithium", More: true,
		Games: []api.GameSupport{{Game: "26.4", Version: "0.22.0", Beta: true}, {Game: "26.3", Version: "0.21.3", Installed: true}}}}
	r := inMods(t, s, "en", 80, 24)
	r.keys("enter")
	r.opened("Lithium")
	r.press("Check for an update")
	r.opened("Lithium 0.21.2 → 0.21.3", "with: new dependency: Fabric API", "Lithium may need Fabric API, which is not there")
	r.press("Mark the update")
	r.shows("1 change not applied: update Lithium", "→ 0.21.3")
	r.pass(time.Second)
	r.keys("enter")
	r.opened("Lithium")
	r.press("Compatible versions")
	r.opened("26.4  0.22.0  (test version)", "26.3  0.21.3  (installed)", "Modrinth has versions for older games too")
	r.fits(80, 24)

	// Of one that Modrinth does not know, what the jar says.
	s.withMods(func(f *modsFake) {
		f.versions["mimod.jar"] = api.ModVersions{File: "mimod.jar", Name: "mimod.jar", Own: true, Declared: ">=26.1"}
	})
	r.keys("esc", "down", "down", "down")
	r.pass(time.Second)
	r.keys("enter")
	r.opened("mimod.jar")
	r.press("Compatible versions")
	r.opened("mimod.jar is not on Modrinth; it says that it is for: >=26.1")
}

// Apply shows the plan with the players and the backup, as a restore does, and sends what
// was marked with the plan that was read. Once applied, the list is empty.
func TestModsApply(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().plan = func(changes []state.ModChange) api.ModsPlan {
		p := asAsked(changes)
		p.Lost, p.Backup = []string{"Lithium"}, true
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
	r.opened("Apply the changes to mods", "turned off: Lithium", "The blocks and items of Lithium go from the world", "Make a backup first", "3 players will be disconnected")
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

// What makes the plan another one by the time it is applied is shown, and asked again.
func TestModsApplyPlanChanged(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.fails["mods apply"] = api.ErrPlanChanged
	r := inMods(t, s, "en", 80, 24)
	r.keys("space", "tab", "enter")
	r.opened("Apply the changes to mods")
	r.press("Apply")
	r.opened("What it would do is no longer what was", "turned off: Lithium")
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
	r.opened("Apply the changes to mods", "Cannot be done: turn off Lithium", "a mod that needs one of those turned off may stay on")
	if got := r.buttons(); !slices.Equal(got, []string{"Cancel"}) {
		t.Errorf("buttons %q", got)
	}
}

// Undo has its own plan, which says what it undoes; where it cannot be done, the tab says why.
func TestModsUndo(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().list.Undo = true
	s.modsOf().undo = api.ModsPlan{ID: "undo", Undoes: &api.ModsApplied{User: "ana", At: time.Now().Add(-time.Hour), Names: "Lithium"},
		Enabled: []api.ModOn{{File: "lithium-0.21.2.jar", Name: "Lithium"}}, Notes: []i18n.Message{msg("mods.revert_keeps")},
		Stale: []api.StaleChange{{ModChange: state.ModChange{Action: "enable", Name: "Iris"}, Why: "gone"}}}
	r := inMods(t, s, "en", 80, 24)
	r.keys("tab")
	r.focused("Undo…")
	r.keys("enter")
	r.opened("Undo the last changes to mods", "Undoes the changes to mods of ana", "turned on: Lithium", "Only the mod files go back", "Cannot be done: turn on Iris")
	r.press("Undo")
	r.until("the request", func() bool { return len(s.seenMods().reverted) == 1 })
	if got := s.seenMods().reverted[0]; got.Plan != "undo" || got.Changes != nil {
		t.Errorf("undone %+v", got)
	}

	no := modsService()
	no.modsOf().list.NoUndo = []i18n.Message{msg("mods.no_undo_restore")}
	r = inMods(t, no, "en", 80, 24)
	r.shows("The last changes to mods cannot be undone after the restore of a backup")
	if r.says("Undo…") {
		t.Errorf("it offers to undo\n%s", r.text())
	}
}

// The last failure names the mods it blames, and offers to turn them off: that marks them.
func TestModsBlamed(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().list.LastFailure = &state.Failure{At: time.Now().Add(-time.Minute), Reason: []i18n.Message{msg("mods.put_back")},
		Blamed: []state.Blamed{{File: "sodium-extra.jar", SHA512: "ee55", Name: "Sodium Extra", Reason: "missing", Other: "Sodium", Offer: true}}}
	r := inMods(t, s, "en", 80, 24)
	r.shows("The last changes to mods failed", "The mods are back as they were before the change", "Sodium Extra needs Sodium")
	r.keys("tab")
	r.focused("Turn off Sodium Extra")
	r.keys("enter")
	r.shows("1 change not applied: turn off Sodium Extra")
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
	r.opened("1 change to mods is not applied", "turn off Lithium")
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
	r.shows("Mods", "4 on, 1 off", "The last automatic backup had no room: 2.1 GB are missing")
	r.keys("3", "space", "shift+tab", "1")
	r.shows("4 on, 1 off · 1 change not applied")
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
	list.LastFailure = &state.Failure{At: time.Now(), Reason: []i18n.Message{msg("mods.put_back")},
		Blamed: []state.Blamed{{File: "sodium-extra.jar", Name: "Sodium Extra", Reason: "missing", Other: "Sodium", Offer: true}}}
	list.Undo = true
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
	r.click("● EasyAuth")
	r.shows("1 change not applied: turn off EasyAuth")
	x, y := r.find("● Sodium Extra")
	r.down(x-2, y) // where the focus mark goes is the mark's too
	r.up(x-2, y)
	r.shows("2 changes not applied: turn off EasyAuth · turn off Sodium Extra")
	r.click("Essential Commands")
	r.opened("essential-commands.jar.disabled")
	r.keys("esc")
	r.click("Apply and restart…")
	r.opened("Apply the changes to mods")
}

// The rows of the buttons are those of all that can be there, so a mark never moves the
// table, whatever the failure blames.
func TestModsMarkKeepsTheTable(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().list.Undo = true
	s.modsOf().list.LastFailure = &state.Failure{At: time.Now().Add(-time.Minute), Reason: []i18n.Message{msg("mods.put_back")},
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
	r.shows("1 change not applied: turn off EasyAuth · ! Taken out, as its file change")
	if c := r.m.mods.changes; len(c) != 1 || c[0].File != "easyauth-3.4.1.jar" {
		t.Fatalf("changes %+v", c)
	}
	r.keys("up", "space")
	r.shows("2 changes not applied: turn off EasyAuth · turn off Lithium")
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
	r.keys("3")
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
		p.Backup = true
		p.Problems = []i18n.Message{msg("backup.no_space", "/var/lib/mcsctl/backups", "2 GB", "1 GB", "2 GB")}
		p.Free = &api.FreeOffer{IDs: []string{"old"}, Bytes: 1 << 30}
		return p
	}
	r := inMods(t, s, "en", 80, 24)
	r.keys("space", "tab", "enter")
	r.opened("Apply the changes to mods", "Delete old backups in the Backups tab to make room")
	if got := r.buttons(); !slices.Equal(got, []string{"Cancel"}) {
		t.Errorf("buttons %q", got)
	}
}

// A long name blamed is cut once, by the row of buttons.
func TestModsBlamedLongName(t *testing.T) {
	t.Parallel()
	s := modsService()
	s.modsOf().list.LastFailure = &state.Failure{At: time.Now(), Reason: []i18n.Message{msg("mods.put_back")},
		Blamed: []state.Blamed{{File: "sodium-extra.jar", Name: "BadName中文字符中文字符中文字符中文字符", Reason: "missing", Other: "Sodium", Offer: true}}}
	r := inMods(t, s, "es", 40, 24)
	r.shows("Desactivar BadName")
	if r.says("……") {
		t.Errorf("cut twice\n%s", r.text())
	}
}
