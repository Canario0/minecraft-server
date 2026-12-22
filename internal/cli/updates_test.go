// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

// foundUpdates is what a look finds: two mods, a dependency, the loader, a hotfix that
// one mod lacks, and a jar that is not on Modrinth.
func foundUpdates() api.Updates {
	return api.Updates{
		Checked: madeAt, AutoMods: true, Window: "04:00-06:00", Next: madeAt.Add(12 * time.Hour),
		Found: &state.Found{
			Game: "26.3",
			Mods: []state.ModUpdate{
				{File: "lithium.jar", Name: "Lithium", From: "0.14.0", To: "0.15.0"},
				{Name: "LuckPerms", Dependency: true, To: "5.4"},
			},
			Loader:    &state.Step{From: "0.20.1", To: "0.20.2"},
			Hotfix:    &state.Hotfix{Version: "26.3.1", Missing: []state.Jar{{File: "easyauth.jar", Name: "EasyAuth", Why: "no_version"}}},
			Unchecked: []state.Jar{{File: "own.jar", Name: "own", Why: "not_on_modrinth"}},
		},
	}
}

func TestUpdatesList(t *testing.T) {
	b := &fakeBackend{found: foundUpdates()}
	serve(t, place(t), b)
	code, out, errOut := call("updates")
	if code != 0 || errOut != "" || !strings.Contains(out, "Never looked for updates") || !strings.Contains(out, "mcsctl updates check") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	code, out, errOut = call("updates", "check")
	if code != 0 || errOut != "" {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	for _, w := range []string{
		"Lithium 0.14.0 → 0.15.0", "new dependency: LuckPerms", "loader 0.20.1 → 0.20.2",
		"Minecraft 26.3.1 is out (1 mod has no version for it yet)\n    change to it with: mcsctl upgrade 26.3.1\n", "not on Modrinth: own.jar",
		"Last look: " + when(madeAt), "Applied by themselves between 04:00-06:00: mods and loader", "Next look: " + when(madeAt.Add(12*time.Hour)),
	} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in %q", w, out)
		}
	}
	if _, out, _ = call("updates"); !strings.Contains(out, "Lithium 0.14.0 → 0.15.0") || strings.Contains(out, "Never") {
		t.Errorf("after the look: %q", out)
	}
	t.Setenv("LC_ALL", "es")
	if _, out, _ = call("updates"); !strings.Contains(out, "ha salido Minecraft 26.3.1 (1 mod aún no tiene versión compatible)\n    cambia a ella con: mcsctl upgrade 26.3.1\n") || !strings.Contains(out, "no está en Modrinth: own.jar") {
		t.Errorf("es: %q", out)
	}
}

// A hotfix alone is said, and never as if everything were up to date.
func TestUpdatesListHotfixAlone(t *testing.T) {
	jar := state.Jar{File: "a.jar", Why: "no_version"}
	for want, missing := range map[string][]state.Jar{
		"  Minecraft 26.3.1 is out\n":                                     nil,
		"  Minecraft 26.3.1 is out (3 mods have no version for it yet)\n": {jar, jar, jar},
	} {
		u := api.Updates{Checked: madeAt, Found: &state.Found{Game: "26.3", Hotfix: &state.Hotfix{Version: "26.3.1", Missing: missing}}}
		serve(t, place(t), &fakeBackend{updates: u})
		if _, out, _ := call("updates"); !strings.Contains(out, want) || strings.Contains(out, "up to date") || strings.Contains(out, "updates apply") {
			t.Errorf("no %q in %q", want, out)
		}
	}
}

func TestUpdatesListSaysWhyAndSanitizes(t *testing.T) {
	u := api.Updates{
		Checked: madeAt, Problem: []i18n.Message{msg("fetch.http_status", "https://api.modrinth.com/v2", "503")},
		Held: []i18n.Message{msg("update.held.missing", "Easy\x1b[2JAuth"), msg("daemon.cancelled", "ana")},
		Found: &state.Found{Unchecked: []state.Jar{
			{File: "a\x1b[2J.jar", Why: "missing_dependency", Needs: "LuckPerms"}, {File: "b.jar", Why: "unknown_dependency"},
			{File: "c.jar", Why: "no_version"}, {File: "d.jar", Why: "name_taken"}, {File: "e.jar", Why: "future_reason"}, {File: "f.jar", Why: "bad_file"},
		}},
	}
	serve(t, place(t), &fakeBackend{updates: u})
	code, out, errOut := call("updates")
	if code != 0 || errOut != "" || strings.Contains(out, "\x1b") || strings.Contains(out, "missing_dependency") || strings.Contains(out, "no_version") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	for _, w := range []string{
		"The last look failed: cannot download https://api.modrinth.com/v2: the server answered 503",
		"Waiting to apply them by itself: these mods would be disabled: EasyAuth", "cancelled by ana",
		"needs LuckPerms, which would not run: a.jar", "a dependency cannot be checked: b.jar",
		"no version for the game: c.jar", "file name already in use: d.jar", "future_reason: e.jar", "the file on Modrinth cannot be used: f.jar", "Applied by hand",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in %q", w, out)
		}
	}
}

// planning is a service whose updates are a mod and the loader.
func planning() *fakeBackend {
	return &fakeBackend{updatePlan: func() api.ChangePlan {
		return api.ChangePlan{
			Kind: "update", From: "26.3", To: "26.3", Loader: "fabric", LoaderFrom: "0.20.1", LoaderTo: "0.20.2",
			Mods:    []state.ModUpdate{{Name: "Lithium", From: "0.14.0", To: "0.15.0"}},
			Players: &api.Players{Online: 2, Max: 20},
		}
	}}
}

func TestUpdatesApplyAsks(t *testing.T) {
	b := planning()
	serve(t, place(t), b)
	code, out, errOut := typing("n\n", "updates", "apply")
	if code != 1 || len(b.applying) != 0 || errOut != "Nothing was updated\n" {
		t.Fatalf("%d %q %q %v", code, out, errOut, b.applying)
	}
	for _, w := range []string{"Lithium 0.14.0 → 0.15.0", "loader 0.20.1 → 0.20.2", "2 players", "Apply the updates?"} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in %q", w, out)
		}
	}
	if code, out, errOut = typing("y\n", "updates", "apply"); code != 0 || len(b.applying) != 1 || b.applying[0].Game != "" || b.applying[0].ID == "" {
		t.Errorf("%d %q %q %v", code, out, errOut, b.applying)
	}
}

func TestUpdatesApplyWithoutTerminal(t *testing.T) {
	b := planning()
	serve(t, place(t), b)
	if code, _, errOut := call("updates", "apply"); code != 1 || len(b.applying) != 0 || !strings.Contains(errOut, "--yes") {
		t.Fatalf("%d %q %v", code, errOut, b.applying)
	}
	if code, _, errOut := call("updates", "apply", "--yes", "--now"); code != 0 || len(b.applying) != 1 || !b.applying[0].Now || b.applying[0].Game != "" || b.applying[0].DisableMissing {
		t.Fatalf("%d %q %v", code, errOut, b.applying)
	}
}

func TestUpdateHasNoVersionFlag(t *testing.T) {
	place(t)
	for _, flag := range []string{"--version", "--game", "--confirm", "--disable-missing"} {
		if code, _, errOut := call("updates", "apply", flag, "26.4"); code != 1 || !strings.Contains(errOut, "is not an option") {
			t.Errorf("%s: %d %q", flag, code, errOut)
		}
	}
}

func TestStatusShowsUpdates(t *testing.T) {
	st := up("running", time.Hour)
	st.Updates = &api.UpdatesBrief{Mods: 3, Loader: "0.20.2", Hotfix: "26.3.1", Checked: madeAt}
	b := &fakeBackend{status: func() api.Status { return st }}
	serve(t, place(t), b)
	_, out, _ := call("status")
	if !strings.Contains(out, "Updates") || !strings.Contains(out, "3 mods, loader 0.20.2, Minecraft 26.3.1 is out (mcsctl updates)") {
		t.Errorf("%q", out)
	}
	if _, out, _ = call("status", "--json"); !strings.Contains(out, `"updates": {`) || !strings.Contains(out, `"mods": 3`) {
		t.Errorf("%q", out)
	}
	st.Updates = &api.UpdatesBrief{Mods: 1, Checked: madeAt}
	if _, out, _ = call("status"); !strings.Contains(out, "1 mod (mcsctl updates)") {
		t.Errorf("%q", out)
	}
	st.Updates = &api.UpdatesBrief{Checked: madeAt}
	if _, out, _ = call("status"); !strings.Contains(out, "none") {
		t.Errorf("%q", out)
	}
	// A failed look never reads as if nothing was found; before any look there is no row.
	st.Updates = &api.UpdatesBrief{Failed: true}
	if _, out, _ = call("status"); !strings.Contains(out, "Updates      the last look failed (mcsctl updates)\n") {
		t.Errorf("%q", out)
	}
	st.Updates = &api.UpdatesBrief{Mods: 1, Checked: madeAt, Failed: true}
	if _, out, _ = call("status"); !strings.Contains(out, "1 mod; the last look failed (mcsctl updates)") {
		t.Errorf("%q", out)
	}
	st.Updates = nil
	if _, out, _ = call("status"); strings.Contains(out, "Updates") {
		t.Errorf("%q", out)
	}
}

func TestUpdatesNoSpace(t *testing.T) {
	free := &api.FreeOffer{IDs: []string{backupID(8)}, Bytes: 3 << 30}
	for _, key := range []string{"update.no_space", "backup.no_space"} {
		for name, plan := range map[string]bool{"plan": true, "request": false} {
			b := planning()
			full := msg(key, "/srv", i18n.Size(9<<30), i18n.Size(1<<30), i18n.Size(2<<30))
			if plan {
				base := b.updatePlan
				b.updatePlan = func() api.ChangePlan {
					p := base()
					p.Problems, p.Free = []i18n.Message{full}, free
					return p
				}
			} else {
				b.apply = func(api.ApplyRequest, func(api.Progress)) error {
					return &api.Error{Code: 409, Msgs: []i18n.Message{full}, Free: free}
				}
			}
			serve(t, place(t), b)
			code, _, errOut := call("updates", "apply", "--yes")
			hint := "8 GB are missing. Delete backups with mcsctl backup delete, or from the panel"
			if code != 1 || !strings.HasPrefix(errOut, "Error: there is not enough room") || !strings.HasSuffix(errOut, hint+"\n") {
				t.Errorf("%s %s: %d %q", key, name, code, errOut)
			}
		}
	}
}

func TestUpdatesBusyKeepsEachLine(t *testing.T) {
	b := planning()
	b.apply = func(api.ApplyRequest, func(api.Progress)) error {
		return &api.Error{Code: 409, Msgs: []i18n.Message{msg("daemon.busy", "an update"), msg("daemon.busy_until", "16:40", "10 min")}}
	}
	serve(t, place(t), b)
	_, _, errOut := call("updates", "apply", "--yes")
	if strings.Count(errOut, "Error: ") != 2 || !strings.Contains(errOut, "it should end around 16:40 (in about 10 min)") {
		t.Errorf("%q", errOut)
	}
}

// upgrading is a service that has the game at 26.2 and a plan to any version.
func upgrading() (*fakeBackend, *atomic.Value) {
	game := new(atomic.Value)
	game.Store("26.2")
	b := &fakeBackend{
		status: func() api.Status {
			return api.Status{Configured: true, Loader: "fabric", GameVersion: game.Load().(string)}
		},
		upgradePlan: func(version string, unstable bool) api.ChangePlan {
			return api.ChangePlan{
				Kind: "upgrade", From: game.Load().(string), To: version, Loader: "fabric", Confirm: version, Down: version < game.Load().(string),
				Off:       []state.Jar{{File: "easyauth.jar", Name: "EasyAuth", Why: "no_version"}},
				Unchecked: []state.Jar{{File: "own.jar", Name: "own", Why: "not_on_modrinth"}},
				JavaMajor: 25, JavaFound: true, Players: &api.Players{Online: 2, Max: 20},
			}
		},
		upgrade: func(r api.UpgradeRequest) error { game.Store(r.Version); return nil },
	}
	return b, game
}

func TestUpgradeCheck(t *testing.T) {
	b, _ := upgrading()
	serve(t, place(t), b)
	code, out, errOut := call("upgrade", "--check", "26.3")
	if code != 0 || errOut != "" || b.upgrading != nil {
		t.Fatalf("%d %q %q %v", code, out, errOut, b.upgrading)
	}
	for _, w := range []string{"game 26.2 → 26.3", "disabled: EasyAuth (no version for the game)", "not on Modrinth: own.jar", "Java 25"} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in %q", w, out)
		}
	}
	if strings.Contains(out, "may break the world") {
		t.Errorf("not older: %q", out)
	}
	_, out, _ = call("upgrade", "--check", "26.1")
	if !strings.Contains(out, "older version: Minecraft may not start, or may break the world") {
		t.Errorf("older: %q", out)
	}
	t.Setenv("LC_ALL", "es")
	if _, out, _ = call("upgrade", "--check", "26.3"); !strings.Contains(out, "Java 25") || !strings.Contains(out, "juego 26.2 → 26.3") {
		t.Errorf("es: %q", out)
	}
}

func TestUpgradeNeedsConfirm(t *testing.T) {
	b, game := upgrading()
	serve(t, place(t), b)
	cases := map[string]func() (int, string, string){
		"no terminal":   func() (int, string, string) { return call("upgrade", "26.3") },
		"wrong":         func() (int, string, string) { return call("upgrade", "26.3", "--confirm", "26.1") },
		"space":         func() (int, string, string) { return call("upgrade", "26.3", "--confirm", "26.3 ") },
		"typed space":   func() (int, string, string) { return typing("26.3 \n", "upgrade", "26.3") },
		"typed nothing": func() (int, string, string) { return typing("\n", "upgrade", "26.3") },
		"typed another": func() (int, string, string) { return typing("26.1\n", "upgrade", "26.3") },
		"typed y":       func() (int, string, string) { return typing("y\n", "upgrade", "26.3") },
		"given another": func() (int, string, string) { return typing("26.3\n", "upgrade", "26.3", "--confirm", "26.1") },
		"yes":           func() (int, string, string) { return call("upgrade", "26.3", "--yes") },
	}
	for name, run := range cases {
		code, _, errOut := run()
		if code != 1 || len(b.upgrading) != 0 || game.Load() != "26.2" {
			t.Errorf("%s: %d %q %v", name, code, errOut, b.upgrading)
		}
		want := "--confirm 26.3"
		if name == "yes" {
			want = "is not an option"
		}
		if !strings.Contains(errOut, want) {
			t.Errorf("%s: no %q in %q", name, want, errOut)
		}
	}
}

func TestUpgradeRuns(t *testing.T) {
	b, game := upgrading()
	serve(t, place(t), b)
	if code, out, errOut := call("upgrade", "26.3", "--confirm", "26.3", "--now"); code != 0 || len(b.upgrading) != 1 || game.Load() != "26.3" {
		t.Fatalf("%d %q %q %v", code, out, errOut, b.upgrading)
	}
	if r := b.upgrading[0]; r.Version != "26.3" || r.Confirm != "26.3" || !r.Now || r.Unstable || r.ID == "" {
		t.Errorf("%+v", r)
	}
	if _, out, _ := call("status"); !strings.Contains(out, "26.3") {
		t.Errorf("status: %q", out)
	}
	code, out, errOut := typing("26.2\n", "upgrade", "26.2", "--unstable")
	if code != 0 || len(b.upgrading) != 2 || !b.upgrading[1].Unstable || !strings.Contains(out, "type its version, 26.2") || !strings.Contains(out, "older version") {
		t.Errorf("typed: %d %q %q %v", code, out, errOut, b.upgrading)
	}
}

func TestUpgradeList(t *testing.T) {
	b, _ := upgrading()
	serve(t, place(t), b)
	code, out, errOut := call("upgrade", "--list")
	if code != 0 || errOut != "" || out != "26.3\n26.2  (installed)\n" {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if _, out, _ = call("upgrade", "--list", "--unstable"); out != "26.4-rc-1\n26.3\n26.2  (installed)\n" {
		t.Errorf("unstable: %q", out)
	}
	if code, _, errOut = call("upgrade", "--list", "26.3"); code != 1 || errOut == "" {
		t.Errorf("list with a version: %d %q", code, errOut)
	}
	if code, _, errOut = call("upgrade"); code != 1 || errOut == "" {
		t.Errorf("no version: %d %q", code, errOut)
	}
}

func TestUpgradeNoSpace(t *testing.T) {
	b, _ := upgrading()
	free := &api.FreeOffer{IDs: []string{backupID(8)}, Bytes: 3 << 30}
	base := b.upgradePlan
	b.upgradePlan = func(v string, u bool) api.ChangePlan {
		p := base(v, u)
		p.Problems, p.Free = []i18n.Message{msg("update.no_space", "/srv", i18n.Size(9<<30), i18n.Size(1<<30), i18n.Size(2<<30))}, free
		return p
	}
	serve(t, place(t), b)
	code, _, errOut := call("upgrade", "26.3", "--confirm", "26.3")
	if hint := "8 GB are missing. Delete backups with mcsctl backup delete, or from the panel\n"; code != 1 || !strings.HasSuffix(errOut, hint) || len(b.upgrading) != 0 {
		t.Errorf("%d %q", code, errOut)
	}
}

// If what it would do is not what was shown any more, the new plan is shown and asked for;
// with nobody to ask, it is an error.
func TestChangedPlanIsShownAgain(t *testing.T) {
	b, _ := upgrading()
	shown := 0
	id := func() string { shown++; return []string{"first", "second", "third"}[shown-1] }
	b.updatePlan = func() api.ChangePlan {
		p := planning().updatePlan()
		p.ID = id()
		p.Mods[0].To = p.ID
		return p
	}
	upgradePlan := b.upgradePlan
	b.upgradePlan = func(version string, unstable bool) api.ChangePlan {
		p := upgradePlan(version, unstable)
		p.ID = id()
		p.Off[0].Name = p.ID
		return p
	}
	b.apply = func(r api.ApplyRequest, _ func(api.Progress)) error {
		if r.Plan == "first" {
			return api.ErrPlanChanged
		}
		return nil
	}
	b.upgrade = func(r api.UpgradeRequest) error { return b.apply(api.ApplyRequest{Plan: r.Plan}, nil) }
	serve(t, place(t), b)
	for _, tt := range []struct {
		typed string
		args  []string
	}{{"y\n", []string{"updates", "apply"}}, {"26.4\n", []string{"upgrade", "26.4"}}} {
		shown, b.applying, b.upgrading = 0, nil, nil
		code, out, errOut := typing(tt.typed+tt.typed, tt.args...)
		first, rest, changed := strings.Cut(out, "is no longer what was shown")
		if code != 0 || shown != 2 || !changed || !strings.Contains(first, "first") || !strings.Contains(rest, "second") {
			t.Errorf("%q: %d %q %q", tt.args, code, out, errOut)
		}
		var ids, plans []string
		for _, r := range b.applying {
			ids, plans = append(ids, r.ID), append(plans, r.Plan)
		}
		for _, r := range b.upgrading {
			ids, plans = append(ids, r.ID), append(plans, r.Plan)
		}
		if strings.Join(plans, " ") != "first second" || ids[0] == ids[1] {
			t.Errorf("%q: plans %q of %q", tt.args, plans, ids)
		}
	}
	for _, args := range [][]string{{"updates", "apply", "--yes"}, {"upgrade", "26.4", "--confirm", "26.4"}} {
		shown = 0
		if code, _, errOut := typing("", args...); code != 1 || shown != 1 || !strings.Contains(errOut, "nothing was touched") {
			t.Errorf("%q: %d %q, shown %d", args, code, errOut, shown)
		}
	}
}

func TestOlderNumberIsSaid(t *testing.T) {
	b := planning()
	plan := b.updatePlan
	b.updatePlan = func() api.ChangePlan { p := plan(); p.Mods[0].To, p.Mods[0].Older = "0.13.9", true; return p }
	serve(t, place(t), b)
	if _, out, _ := typing("n\n", "updates", "apply"); !strings.Contains(out, "Lithium 0.14.0 → 0.13.9 (lower number)") {
		t.Errorf("%q", out)
	}
	t.Setenv("LC_ALL", "es")
	if _, out, _ := typing("n\n", "updates", "apply"); !strings.Contains(out, "Lithium 0.14.0 → 0.13.9 (número más bajo)") {
		t.Errorf("%q", out)
	}
}
