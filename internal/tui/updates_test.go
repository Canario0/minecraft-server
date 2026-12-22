package tui

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

// someUpdates is what a look found two hours ago: mods, the loader, and a hotfix that a
// mod has no version for.
func someUpdates() api.Updates {
	return api.Updates{
		Checked: time.Now().Add(-2 * time.Hour), Window: "04:00-06:00",
		Found: &state.Found{
			Game: "26.3",
			Mods: []state.ModUpdate{
				{File: "lithium.jar", Project: "gvQqBUqZ", Name: "Lithium", From: "0.14.0", To: "0.15.0"},
				{File: "cloth.jar", Project: "9s6osm5g", Name: "Cloth Config", To: "15.0", Dependency: true},
				{File: "sodium.jar.disabled", Project: "AANobbMI", Name: "Sodium", From: "0.5", To: "0.6", Reenable: true},
			},
			Loader:    &state.Step{From: "0.16.0", To: "0.17.0"},
			Hotfix:    &state.Hotfix{Version: "26.3.1", Missing: []state.Jar{{File: "iris.jar", Name: "Iris", Why: "no_version"}}},
			Unchecked: []state.Jar{{File: "mine.jar", Why: "not_on_modrinth"}},
		},
		Held: []i18n.Message{msg("update.held.players")},
	}
}

// oneMod is a look that found a new version of a mod, and nothing else.
func oneMod() api.Updates {
	return api.Updates{Checked: time.Now().Add(-time.Hour), Found: &state.Found{Game: "26.3", Mods: []state.ModUpdate{
		{File: "lithium.jar", Project: "gvQqBUqZ", Name: "Lithium", From: "0.14.0", To: "0.15.0"},
	}}}
}

// inUpdates opens the tab of the updates, and waits for them.
func inUpdates(t *testing.T, s *service, lang string, w, h int) *rig {
	t.Helper()
	r := newRig(t, s, lang, w, h)
	r.until("a status", r.m.online)
	r.text()
	r.keys("4")
	r.until("the updates", func() bool { return r.m.updates.loaded })
	return r
}

// press moves the focus of the pop-up to the button with label, and presses it.
func (r *rig) press(label string) {
	r.t.Helper()
	r.until("the button "+label, func() bool {
		return r.m.popup != nil && slices.ContainsFunc(r.m.popup.dialog.sheet(r.m).buttons, func(b button) bool { return b.label == label })
	})
	buttons := r.m.popup.dialog.sheet(r.m).buttons
	i := slices.IndexFunc(buttons, func(b button) bool { return b.label == label })
	for r.m.popup.focus < i {
		r.pass(time.Second)
		r.keys("tab")
	}
	r.pass(time.Second)
	r.keys("enter")
}

// focused waits until the button with label has the focus.
func (r *rig) focused(label string) {
	r.t.Helper()
	r.until("the focus on "+label, func() bool { return strings.Contains(r.plain(), "[ "+label+" ]") })
}

func TestUpdatesTab(t *testing.T) {
	t.Parallel()
	s := newService()
	s.updates().u = someUpdates()
	r := inUpdates(t, s, "en", 80, 24)
	if r.m.screen != updatesTab {
		t.Fatalf("4 opens %v", r.m.screen)
	}
	r.shows("Lithium 0.14.0 → 0.15.0", "new dependency: Cloth Config", "Sodium 0.5 → 0.6, turned on again", "loader 0.16.0 → 0.17.0",
		"game hotfix 26.3.1 (Iris has no version for it yet)", "not on Modrinth: mine.jar", "Last look: 2 h ago",
		"Waiting to apply them by itself: somebody is playing", "Check now", "Apply…", "Change version…")
	if r.says("gvQqBUqZ") {
		t.Errorf("an ID of Modrinth is shown\n%s", r.text())
	}
	rows := strings.Split(r.text(), "\n")
	if tabs := rows[0]; !strings.Contains(tabs, "4 Updates") || !strings.Contains(tabs, "5 Settings") {
		t.Errorf("the tabs: %q", tabs)
	}
	r.fits(80, 24)
	r.keys("5")
	r.shows("Memory")
	if r.m.screen != settingsTab {
		t.Errorf("5 opens %v", r.m.screen)
	}
	r.keys("shift+tab", "4")
	r.until("they are read again", func() bool { return s.called("updates") == 2 })

	es := newService()
	es.updates().u = someUpdates()
	r = inUpdates(t, es, "es", 80, 24)
	r.shows("4 Novedades", "5 Ajustes", "Lithium 0.14.0 → 0.15.0", "dependencia nueva: Cloth Config", "Buscar ahora")
}

// A look that fails while the tab is open is shown at once, as one that works is.
func TestUpdatesTabSeesAFailedLook(t *testing.T) {
	t.Parallel()
	s := newService()
	s.updates().u = oneMod()
	s.st.Updates = &api.UpdatesBrief{Mods: 1, Checked: s.updates().u.Checked}
	r := inUpdates(t, s, "en", 80, 24)
	r.shows("Lithium 0.14.0 → 0.15.0")
	s.change(func() {
		s.updates().u.Problem = []i18n.Message{msg("fetch.no_host", "api.modrinth.com")}
		s.st.Updates.Failed = true
	})
	r.shows("The last look failed: cannot find api.modrinth.com")
}

func TestUpdatesUpToDate(t *testing.T) {
	t.Parallel()
	s := newService()
	s.updates().u = api.Updates{Checked: time.Now().Add(-time.Hour), Found: &state.Found{Game: "26.3"}}
	r := inUpdates(t, s, "en", 80, 24)
	r.shows("Everything is up to date.", "Last look: 1 h ago", "Change version…")
	if r.says("Apply…") {
		t.Errorf("it offers to apply nothing\n%s", r.text())
	}

	never := newService()
	r = inUpdates(t, never, "en", 80, 24)
	r.shows("Never looked for updates.", "Check now")
}

func TestUpdatesCheckNow(t *testing.T) {
	t.Parallel()
	s := newService()
	s.updates().u = api.Updates{Checked: time.Now().Add(-time.Hour), Found: &state.Found{Game: "26.3"}}
	s.updates().found = oneMod()
	s.waits["check"] = make(chan struct{})
	r := inUpdates(t, s, "en", 80, 24)
	r.focused("Check now") // the focus begins on it
	r.keys("enter")
	r.shows("Looking for updates…")
	s.change(func() { close(s.waits["check"]) })
	r.shows("Lithium 0.14.0 → 0.15.0", "Apply…")
	r.hides("Looking for updates…")

	// A look that fails says why; and so does one that the service tried by itself.
	s.change(func() {
		s.fails["check"] = api.Fail(0, "fetch.no_host", "api.modrinth.com")
		s.updates().u.Problem = []i18n.Message{msg("fetch.timeout", "api.modrinth.com")}
	})
	r.keys("enter")
	r.shows("Cannot find api.modrinth.com; check the internet connection")
	r.keys("shift+tab", "5", "4")
	r.shows("The last look failed: cannot download api.modrinth.com: no data arrived for too long")
}

// What comes from Modrinth is shown, never what it could do to the terminal.
func TestUpdatesAreSanitized(t *testing.T) {
	t.Parallel()
	s := newService()
	u := oneMod()
	u.Found.Mods[0].Name, u.Found.Mods[0].To = "Evil\x1b[2J", "1.0\x1b]52;c;aGk=\x07"
	s.updates().u = u
	r := inUpdates(t, s, "en", 80, 24)
	r.shows("Evil")
	if raw := r.raw(); strings.Contains(raw, "\x1b[2J") || strings.Contains(raw, "\x1b]52") {
		t.Errorf("the terminal gets %q", raw)
	}
}

// While something else is being done, the tab says what and until when, and offers
// nothing that would have to wait for it.
func TestUpdatesWhileBusy(t *testing.T) {
	t.Parallel()
	s := newService()
	s.updates().u = oneMod()
	r := inUpdates(t, s, "en", 80, 24)
	r.shows("Apply…")
	s.change(func() {
		s.st.Operation = &api.Operation{ID: "b", Name: "backup", Ends: r.m.now().Add(10 * time.Minute)}
	})
	r.shows("A backup is being made; try again when it ends; it should end around")
	r.hides("Apply…")
	if r.says("Change version…") {
		t.Errorf("it offers to change the version\n%s", r.text())
	}
	s.change(func() {
		s.st.Operation = &api.Operation{ID: "u", Name: "update", Step: api.StepDownloading, Done: 1, Total: 3}
	})
	r.shows("Downloading the updates (1 of 3)")
}

func TestUpdatesApply(t *testing.T) {
	t.Parallel()
	s := newService()
	s.updates().u = oneMod()
	s.updates().plan = func(bool, bool) api.ChangePlan {
		return api.ChangePlan{Kind: "update", From: "26.3", To: "26.3", Mods: oneMod().Found.Mods, JavaFound: true}
	}
	s.waits["update"] = make(chan struct{})
	r := inUpdates(t, s, "en", 80, 24)
	r.keys("right")
	r.focused("Apply…")
	r.keys("enter")
	r.opened("Apply the updates", "Lithium 0.14.0 → 0.15.0", "A backup is made first")
	if !strings.Contains(r.plain(), "[ Cancel ]") {
		t.Fatalf("the focus is not on Cancel\n%s", r.plain())
	}
	r.press("Apply")
	r.shows("Updating the server")
	r.until("the request", func() bool { return len(s.seenUpdates().applied) == 1 })
	f := s.seenUpdates()
	if len(f.applied) != 1 || f.applied[0].Game != "" || f.applied[0].DisableMissing || f.applied[0].ID == "" || !slices.Equal(f.plans, []string{"update false false"}) {
		t.Fatalf("asked %v, applied %+v", f.plans, f.applied)
	}
	s.change(func() { close(s.waits["update"]) })
	r.shows("Done.")
}

// A hotfix that every mod has is applied with the rest; for one that some lack, the
// person chooses to wait for them or to turn them off, as in the command line.
func TestUpdatesHotfix(t *testing.T) {
	t.Parallel()
	missing := []state.Jar{{File: "iris.jar", Name: "Iris", Why: "no_version"}}
	for _, tt := range []struct {
		name, choose string
		missing      []state.Jar
		plans        []string
		game         string
		disable      bool
		shows        string
	}{
		{"all have it", "Apply", nil, []string{"update false false", "update true false"}, "26.3.1", false, "game 26.3 → 26.3.1"},
		{"wait", "Wait for them", missing, []string{"update false false"}, "", false, "Iris has no version for it yet"},
		{"turn off", "Apply", missing, []string{"update false false", "update true true"}, "26.3.1", true, "turned off: Iris (no version for the game)"},
	} {
		s := newService()
		s.updates().u = oneMod()
		s.updates().plan = func(hotfix, disable bool) api.ChangePlan {
			p := api.ChangePlan{Kind: "update", From: "26.3", To: "26.3", Mods: oneMod().Found.Mods, JavaFound: true,
				Hotfix: &state.Hotfix{Version: "26.3.1", Missing: tt.missing}}
			if hotfix {
				p.To = "26.3.1"
			}
			if disable {
				p.Off = tt.missing
			}
			return p
		}
		r := inUpdates(t, s, "en", 80, 24)
		r.keys("right", "enter")
		if tt.missing != nil {
			r.opened("Some mods have no version for the hotfix")
			if tt.name == "turn off" {
				r.press("Turn them off")
			}
		}
		r.opened(tt.shows)
		r.press(tt.choose)
		r.until(tt.name+": the request", func() bool { return len(s.seenUpdates().applied) == 1 })
		f := s.seenUpdates()
		if got := f.applied[0]; got.Game != tt.game || got.DisableMissing != tt.disable || !slices.Equal(f.plans, tt.plans) {
			t.Errorf("%s: asked %v, applied %+v", tt.name, f.plans, got)
		}
	}
}

// Without room for the backup and the update, the window says so and offers the old
// backups whose removal makes it; then it asks again.
func TestUpdatesMakeRoom(t *testing.T) {
	t.Parallel()
	s := newService()
	old := someBackups(1, backup.Automatic)
	s.backs().items = slices.Clone(old)
	s.updates().u = oneMod()
	s.updates().plan = func(bool, bool) api.ChangePlan {
		if len(s.backs().freed) > 0 {
			return api.ChangePlan{Kind: "update", From: "26.3", To: "26.3", Mods: oneMod().Found.Mods, JavaFound: true}
		}
		return api.ChangePlan{Problems: []i18n.Message{msg("update.no_space", "/srv", "2 GB", "1 GB", "1 GB")}, Free: &api.FreeOffer{IDs: []string{old[0].ID}, Bytes: 1 << 30}}
	}
	r := inUpdates(t, s, "en", 80, 24)
	r.keys("right", "enter")
	r.opened("There is not enough room in /srv for the update")
	r.press("Delete old backups…")
	r.opened("Delete old backups")
	r.press("Delete")
	r.until("the second plan", func() bool { return len(s.seenUpdates().plans) == 2 }) // the tab behind says the same
	r.opened("Apply the updates", "Lithium 0.14.0 → 0.15.0")
	if got := s.freedBackups(); len(got) != 1 || !slices.Equal(got[0], []string{old[0].ID}) {
		t.Errorf("freed %v", got)
	}
	if f := s.seenUpdates(); len(f.plans) != 2 || len(f.applied) != 0 {
		t.Errorf("asked %v, applied %v", f.plans, f.applied)
	}
}

// Changing the version is chosen from a list, and asks to type the version: a key alone
// never changes it. An older one is warned of.
func TestUpdatesChangeVersion(t *testing.T) {
	t.Parallel()
	s := newService()
	s.updates().u = oneMod()
	s.updates().upgrade = func(version string, unstable bool) api.ChangePlan {
		return api.ChangePlan{Kind: "upgrade", From: "26.3", To: version, Down: version < "26.3", Unstable: unstable,
			JavaMajor: 25, JavaFound: true, Confirm: version}
	}
	r := inUpdates(t, s, "en", 80, 24)
	r.keys("right", "right")
	r.focused("Change version…")
	r.keys("enter")
	r.opened("Change version", "The server has 26.3")
	r.press("26.2")
	r.opened("game 26.3 → 26.2", "Going from 26.3 to 26.2 keeps the world as it is", "Type 26.2 to continue:")
	if !r.goesToCancel() {
		t.Fatalf("the focus is not on the field: %q", r.bar())
	}
	r.types("26.")
	r.keys("tab", "right")
	r.pass(time.Second)
	r.done(func() { r.keys("enter") })
	r.shows("Type 26.2 first")
	if f := s.seenUpdates(); len(f.upgrades) != 0 {
		t.Fatalf("changed with %+v", f.upgrades)
	}
	r.types("2")
	r.keys("tab", "right")
	r.pass(time.Second)
	r.keys("enter")
	r.until("the request", func() bool { return len(s.seenUpdates().upgrades) == 1 })
	if got := s.seenUpdates().upgrades[0]; got.Version != "26.2" || got.Confirm != "26.2" || got.Unstable || got.ID == "" {
		t.Errorf("asked for %+v", got)
	}
}

func TestUpdatesChangeToATestVersion(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inUpdates(t, s, "en", 80, 24)
	r.keys("right", "enter")
	r.opened("Change version")
	if r.says("26.4-rc-1") {
		t.Fatalf("a test version without asking\n%s", r.text())
	}
	r.press("Include test versions")
	r.press("26.4-rc-1")
	r.opened("This is a test version of the game", "Type 26.4-rc-1 to continue:")
	if f := s.seenUpdates(); !slices.Equal(f.plans, []string{"upgrade 26.4-rc-1 true"}) {
		t.Errorf("asked %v", f.plans)
	}
}

func TestUpdatesTabFits(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{80, 24}, {40, 10}} {
		for _, lang := range []string{"en", "es"} {
			s := newService()
			s.updates().u = someUpdates()
			r := inUpdates(t, s, lang, size[0], size[1])
			r.shows("Lithium")
			r.fits(size[0], size[1])
			if top := strings.Split(r.text(), "\n")[0]; !strings.Contains(top, "●") {
				t.Errorf("%s %v: the state is cut: %q", lang, size, top)
			}
			for range 3 {
				r.keys("right")
				r.fits(size[0], size[1])
			}
			for range 20 {
				r.keys("down")
				r.fits(size[0], size[1])
			}
			r.keys("enter")
			r.until("the window", func() bool { return r.m.popup != nil })
			r.fits(size[0], size[1])
		}
	}
	s := newService()
	s.updates().u = someUpdates()
	r := inUpdates(t, s, "en", 80, 24)
	if text := r.plain(); !strings.Contains(text, "[ Check now ]") {
		t.Errorf("without colours the focus is not seen\n%s", text)
	}
}

// hotfixOnly is a service that found only a hotfix: a plan without it has nothing to do,
// as the service says. missing are the mods that lack it.
func hotfixOnly(missing []state.Jar) *service {
	s := newService()
	s.updates().u = api.Updates{Checked: time.Now(), Found: &state.Found{Game: "26.3", Hotfix: &state.Hotfix{Version: "26.3.1", Missing: missing}}}
	s.updates().plan = func(hotfix, disable bool) api.ChangePlan {
		p := api.ChangePlan{Kind: "update", From: "26.3", To: "26.3", JavaFound: true, Hotfix: &state.Hotfix{Version: "26.3.1", Missing: missing}}
		switch {
		case !hotfix:
			p.Problems = []i18n.Message{msg("update.nothing")}
		case disable:
			p.To, p.Off = "26.3.1", missing
		default:
			p.To = "26.3.1"
		}
		return p
	}
	return s
}

// A hotfix alone is an update too, as on Vanilla, where it is the only kind there is.
func TestUpdatesHotfixOnly(t *testing.T) {
	t.Parallel()
	s := hotfixOnly(nil)
	r := inUpdates(t, s, "en", 80, 24)
	r.keys("right", "enter")
	r.opened("game 26.3 → 26.3.1")
	r.press("Apply")
	r.until("the request", func() bool { return len(s.seenUpdates().applied) == 1 })
	if got := s.seenUpdates().applied[0]; got.Game != "26.3.1" || got.DisableMissing {
		t.Errorf("applied %+v", got)
	}

	s = hotfixOnly([]state.Jar{{File: "iris.jar", Name: "Iris", Why: "no_version"}})
	r = inUpdates(t, s, "en", 80, 24)
	r.keys("right", "enter")
	r.opened("Some mods have no version for the hotfix 26.3.1")
	if labels := r.labels(); slices.Contains(labels, "Wait for them") { // there is nothing else to apply
		t.Errorf("it offers %q", labels)
	}
	r.press("Turn them off")
	r.opened("turned off: Iris")
	r.press("Apply")
	r.until("the request", func() bool { return len(s.seenUpdates().applied) == 1 })
	if got := s.seenUpdates().applied[0]; got.Game != "26.3.1" || !got.DisableMissing {
		t.Errorf("applied %+v", got)
	}
}

// labels are those of the buttons of the pop-up.
func (r *rig) labels() (all []string) {
	for _, b := range r.m.popup.dialog.sheet(r.m).buttons {
		all = append(all, b.label)
	}
	return all
}

// Where there is little room, what goes is never the change of the game version.
func TestUpdatesSayTheGameChangesAt40x10(t *testing.T) {
	t.Parallel()
	for _, missing := range [][]state.Jar{nil, {{File: "iris.jar", Name: "Iris", Why: "no_version"}}} {
		s := hotfixOnly(missing)
		s.updates().u.Found.Mods = someUpdates().Found.Mods
		inner := s.updates().plan
		s.updates().plan = func(hotfix, disable bool) api.ChangePlan {
			p := inner(hotfix, disable)
			p.Problems, p.Mods, p.LoaderFrom, p.LoaderTo = nil, someUpdates().Found.Mods, "0.16.0", "0.17.0"
			return p
		}
		r := inUpdates(t, s, "en", 40, 10)
		r.keys("right", "enter")
		r.until("the window", func() bool { _, ok := r.m.popup.dialog.(*planning); return !ok })
		r.shows(map[bool]string{true: "game 26.3 → 26.3.1", false: "hotfix 26.3.1:"}[missing == nil]) // only the window says it
		r.fits(40, 10)
	}
}

// A plan that comes after its window was closed opens nothing: not over another window.
func TestALatePlanOpensNothing(t *testing.T) {
	t.Parallel()
	s := hotfixOnly(nil)
	r := inUpdates(t, s, "en", 80, 24)
	r.keys("ctrl+s")
	r.until("the menu", func() bool { return r.m.popup != nil })
	menu := r.m.popup.dialog
	plan, _ := s.UpdatePlan(t.Context(), false, false)
	r.done(func() { r.send(plannedMsg{p: &planning{change: &gameChange{}}, change: plan}) })
	if r.m.popup == nil || r.m.popup.dialog != menu || len(s.seenUpdates().plans) != 1 {
		t.Errorf("the pop-up is %T, plans %v", r.m.popup, s.seenUpdates().plans)
	}
}

// The versions shown are those of the last question: an older answer is let go, and while
// the new one comes none can be chosen.
func TestVersionPickTakesTheLastAnswer(t *testing.T) {
	t.Parallel()
	s := newService()
	tests, once := make(chan struct{}), sync.Once{}
	t.Cleanup(func() { once.Do(func() { close(tests) }) })
	s.versions = func(loader string, unstable bool) (api.SetupVersions, error) {
		if unstable {
			<-tests
		}
		return api.SetupVersions{Loader: loader, Versions: usualOptions(loader, unstable).Versions}, nil
	}
	r := inUpdates(t, s, "en", 80, 24)
	r.keys("right", "enter")
	r.opened("Change version", "26.2")
	d := r.m.popup.dialog.(*versionPick)
	r.press("Include test versions")
	r.until("it asks", func() bool { return d.asking })
	if labels := r.labels(); slices.Contains(labels, "26.2") {
		t.Errorf("the old list can be chosen: %q", labels)
	}
	r.send(pickedMsg{d: d, seq: d.seq - 1, v: api.SetupVersions{Versions: []string{"9.9"}}})
	if labels := r.labels(); slices.Contains(labels, "9.9") || !d.asking {
		t.Errorf("an older answer is taken: %q", labels)
	}
	once.Do(func() { close(tests) })
	r.shows("26.4-rc-1")
}

func TestSummaryShowsUpdates(t *testing.T) {
	t.Parallel()
	s := newService()
	s.st.Updates = &api.UpdatesBrief{Mods: 2, Loader: "0.17.0", Hotfix: "26.3.1", Checked: time.Now()}
	r := newRig(t, s, "en", 80, 24)
	r.shows("Updates     2 mods, loader 0.17.0, game hotfix 26.3.1")
	s.change(func() { s.st.Updates = &api.UpdatesBrief{Checked: time.Now()} })
	r.shows("Everything is up to date.")
	s.change(func() { s.st.Updates = &api.UpdatesBrief{Checked: time.Now(), Failed: true} })
	r.shows("The last look failed")
	r.hides("up to date")
	es := newService()
	es.st.Updates = &api.UpdatesBrief{Mods: 1}
	newRig(t, es, "es", 80, 24).shows("Novedades   1 mod")
}

// Enter on Cancel applies nothing; Apply runs to the end and the list empties.
func TestApplyDialog(t *testing.T) {
	t.Parallel()
	s := newService()
	s.updates().u = oneMod()
	s.updates().plan = func(bool, bool) api.ChangePlan {
		return api.ChangePlan{Kind: "update", From: "26.3", To: "26.3", Mods: oneMod().Found.Mods, JavaFound: true}
	}
	r := inUpdates(t, s, "en", 80, 24)
	r.keys("right", "enter")
	r.opened("Apply the updates", "Lithium 0.14.0 → 0.15.0")
	r.keys("enter")
	r.hides("Apply the updates")
	if got := s.seenUpdates().applied; len(got) != 0 {
		t.Fatalf("Cancel applied %+v", got)
	}
	r.pass(time.Second)
	r.keys("enter")
	r.opened("Apply the updates")
	r.press("Apply")
	r.shows("Done.", "Everything is up to date.")
	r.hides("Lithium")
}

// No letter chooses in the question about the hotfix; only the buttons do.
func TestApplyHotfixChoice(t *testing.T) {
	t.Parallel()
	s := newService()
	s.updates().u = oneMod()
	s.updates().plan = func(hotfix, disable bool) api.ChangePlan {
		return api.ChangePlan{Kind: "update", From: "26.3", To: "26.3", Mods: oneMod().Found.Mods, JavaFound: true,
			Hotfix: &state.Hotfix{Version: "26.3.1", Missing: []state.Jar{{File: "iris.jar", Name: "Iris", Why: "no_version"}}}}
	}
	r := inUpdates(t, s, "en", 80, 24)
	r.keys("right", "enter")
	r.opened("Some mods have no version for the hotfix")
	for _, c := range "abcdefghijklmnopqrstuvwxyzAWDYN0123456789 " {
		r.keys(string(c))
	}
	r.pass(time.Second)
	if len(s.seenUpdates().applied) != 0 || r.m.popup == nil {
		t.Fatalf("a letter chose: applied %+v\n%s", s.seenUpdates().applied, r.plain())
	}
	r.keys("enter")
	r.hides("Some mods have no version for the hotfix")
	if got := s.seenUpdates().applied; len(got) != 0 {
		t.Fatalf("Cancel applied %+v", got)
	}
}

// Problems in the plan block it with the reason, and nothing is applied.
func TestApplyBlocked(t *testing.T) {
	t.Parallel()
	s := newService()
	s.updates().u = oneMod()
	s.updates().plan = func(bool, bool) api.ChangePlan {
		return api.ChangePlan{Problems: []i18n.Message{msg("update.no_space", "/srv", "2 GB", "1 GB", "1 GB")}}
	}
	r := inUpdates(t, s, "en", 80, 24)
	r.keys("right", "enter")
	r.opened("There is not enough room in /srv for the update")
	if strings.Contains(r.plain(), "Delete old backups…") {
		t.Fatalf("offers to free room that is not there\n%s", r.plain())
	}
	r.keys("enter")
	if got := s.seenUpdates().applied; len(got) != 0 {
		t.Fatalf("applied %+v", got)
	}
}
