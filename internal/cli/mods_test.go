package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

// modding is a service with Lithium and its update, EasyAuth off, a jar not on Modrinth, two
// copies of Sodium, and one more that has not been asked about.
func modding() *fakeBackend {
	return &fakeBackend{modList: api.Mods{
		Loader: "fabric", Game: "26.3", Checked: madeAt,
		Installed: []api.Mod{
			{File: "lithium.jar", SHA512: "l1", Name: "Lithium", ID: "lithium", Version: "0.14.0", Project: "gvQqBUqZ",
				Update: &state.ModUpdate{File: "lithium.jar", Name: "Lithium", From: "0.14.0", To: "0.15.0"}},
			{File: "easyauth.jar.disabled", SHA512: "e1", Name: "EasyAuth", ID: "easyauth", Version: "1.0.0", Project: "aZj58GfX", Disabled: true},
			{File: "own.jar", SHA512: "o1", Name: "Own", ID: "own", Version: "1", Own: true},
			{File: "sodium-a.jar", SHA512: "s1", Name: "Sodium", ID: "sodium", Version: "1", Project: "AANobbMI", Copy: true},
			{File: "sodium-b.jar.disabled", SHA512: "s2", Name: "Sodium", ID: "sodium", Version: "2", Project: "AANobbMI", Copy: true, Disabled: true},
			{File: "new.jar", SHA512: "n1", Name: "Fresh", ID: "fresh", Version: "3", ByChange: true, Disabled: true},
		},
		NoUndo: []i18n.Message{msg("mods.no_undo_update")},
	}}
}

// row is the line of the list that begins with name.
func row(out, name string) string {
	for l := range strings.Lines(out) {
		if strings.HasPrefix(l, "  "+name+" ") {
			return l
		}
	}
	return ""
}

func TestModsList(t *testing.T) {
	b := modding()
	b.modList.Pending = []state.PendingChange{{Action: "disable", File: "lithium.jar", SHA512: "l1", Name: "Lithium", User: "ana", At: madeAt}}
	b.modList.LastFailure = &state.Failure{At: madeAt, Reason: []i18n.Message{msg("mods.put_back")}, Blamed: []state.Blamed{
		{File: "own.jar", Name: "Own", Reason: "missing", Other: "fabric-api", Offer: true},
		{File: "lithium.jar", Name: "Lithium", Reason: "crashed"},
	}}
	serve(t, place(t), b)
	code, out, errOut := call("mods")
	if code != 0 || errOut != "" {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	for name, cells := range map[string][]string{
		"Lithium":  {"0.14.0", "on", "Modrinth", "→ 0.15.0", "[turn off]"},
		"EasyAuth": {"1.0.0", "off", "Modrinth"},
		"Own":      {"1", "on", "own"},
		"Fresh":    {"3", "off*", "not looked up"},
	} {
		r := row(out, name)
		for _, c := range cells {
			if !strings.Contains(r, c) {
				t.Errorf("%s: no %q in %q", name, c, r)
			}
		}
	}
	if strings.Count(out, "sodium-a.jar") != 1 || strings.Count(out, "sodium-b.jar.disabled") != 1 {
		t.Errorf("the copies by their files: %q", out)
	}
	for _, w := range []string{
		"Last look: " + when(madeAt),
		"Not applied yet:\n  turn off Lithium, by ana, " + when(madeAt) + "\nApply them with: mcsctl mods apply\n",
		"* turned off by a change of version",
		"The last changes to mods failed, " + when(madeAt) + ":\n  the mods are back as they were before the change\n",
		"  Own needs fabric-api\n    Turn it off with: mcsctl mods disable own.jar\n  Lithium failed as it started\n",
		"The last changes to mods cannot be undone after the update of the server",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in\n%s", w, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if len([]rune(line)) > 80 {
			t.Errorf("longer than 80: %q", line)
		}
	}

	b.modList.Pending, b.modList.LastFailure, b.modList.Undo, b.modList.NoUndo = nil, nil, true, nil
	if _, out, _ = call("mods"); !strings.Contains(out, "The last changes can be undone: mcsctl mods undo") || strings.Contains(out, "Not applied") {
		t.Errorf("undo: %q", out)
	}
	t.Setenv("LC_ALL", "es")
	if _, out, _ = call("mods"); !strings.Contains(row(out, "EasyAuth"), "desactivado") || !strings.Contains(out, "mcsctl mods undo") {
		t.Errorf("es: %q", out)
	}
}

func TestModsListAsJSON(t *testing.T) {
	b := modding()
	b.modList.Installed[0].Name = "Lith\x1b[2Jium"
	serve(t, place(t), b)
	code, out, _ := call("mods", "--json")
	var m api.Mods
	if code != 0 || strings.Contains(out, "\x1b") || json.Unmarshal([]byte(out), &m) != nil || m.Installed[0].Name != "Lith\x1b[2Jium" || len(m.Installed) != 6 {
		t.Errorf("%d %q", code, out)
	}
}

// Without a look for updates, or with only a check of one mod, it says so.
func TestModsListLook(t *testing.T) {
	b := modding()
	b.modList.Checked = time.Time{}
	serve(t, place(t), b)
	if _, out, _ := call("mods"); !strings.Contains(out, "Only some mods were checked for updates. Check all: mcsctl updates check") {
		t.Errorf("one checked: %q", out)
	}
	b.modList.Installed[0].Update = nil
	if _, out, _ := call("mods"); !strings.Contains(out, "Never looked for updates. Look now: mcsctl updates check") {
		t.Errorf("none checked: %q", out)
	}
	b.modList.Installed = nil
	if _, out, _ := call("mods"); !strings.Contains(out, "There are no mods or plugins") {
		t.Errorf("none: %q", out)
	}
}

// A check of one mod before any look is not said as if there were none.
func TestUpdatesSomeChecked(t *testing.T) {
	u := api.Updates{Found: &state.Found{Game: "26.3", Mods: []state.ModUpdate{{File: "lithium.jar", Name: "Lithium", From: "0.14.0", To: "0.15.0"}}}}
	serve(t, place(t), &fakeBackend{updates: u})
	if _, out, _ := call("updates"); !strings.Contains(out, "Only some mods were checked for updates") || strings.Contains(out, "Never") || !strings.Contains(out, "Lithium 0.14.0 → 0.15.0") {
		t.Errorf("%q", out)
	}
}

func TestModsMark(t *testing.T) {
	b := modding()
	serve(t, place(t), b)
	code, out, errOut := call("mods", "disable", "LITHIUM", "own.JAR")
	if code != 0 || errOut != "" || len(b.marks) != 2 || b.marks[0] != (api.MarkRequest{Action: "disable", File: "lithium.jar", SHA512: "l1"}) || b.marks[1].File != "own.jar" {
		t.Fatalf("%d %q %q %+v", code, out, errOut, b.marks)
	}
	for _, w := range []string{"Marked: turn off Lithium", "Marked: turn off Own", "Apply them with: mcsctl mods apply"} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in %q", w, out)
		}
	}
	// The opposite takes the change off the list.
	if _, out, _ = call("mods", "enable", "lithium"); !strings.Contains(out, "Taken off the list: Lithium") {
		t.Errorf("opposite: %q", out)
	}
	b.marks = nil
	if _, out, _ = call("mods", "update", "easyauth"); len(b.marks) != 1 || b.marks[0].File != "easyauth.jar.disabled" {
		t.Errorf("by id: %q %+v", out, b.marks)
	}
	b.marks = nil
	for _, args := range [][]string{{"sodium"}, {"lithium", "nothing"}, {"lithium", "sodium"}} {
		code, out, errOut := call(append([]string{"mods", "remove"}, args...)...)
		if code != 1 || len(b.marks) != 0 {
			t.Errorf("%q: %d %q %q %+v", args, code, out, errOut, b.marks)
		}
		if slices.Contains(args, "sodium") && !strings.Contains(errOut, "Error: sodium can be more than one: sodium-a.jar, sodium-b.jar.disabled; use the name of the file") {
			t.Errorf("%q: %q", args, errOut)
		}
		if slices.Contains(args, "nothing") && !strings.Contains(errOut, "Error: no mod or plugin is called nothing; see them with: mcsctl mods") {
			t.Errorf("%q: %q", args, errOut)
		}
	}
	if code, _, errOut := call("mods", "remove", "sodium-b.jar.disabled"); code != 0 || len(b.marks) != 1 || b.marks[0].SHA512 != "s2" {
		t.Errorf("by file: %d %q %+v", code, errOut, b.marks)
	}
	if _, out, _ = call("mods", "disable", "fresh"); !strings.Contains(out, "Fresh stays off: no change of the game version turns it on again") {
		t.Errorf("kept off: %q", out)
	}
	if code, _, errOut := call("mods", "disable"); code != 1 || !strings.Contains(errOut, "mcsctl mods disable NAME") {
		t.Errorf("no name: %d %q", code, errOut)
	}
	t.Setenv("LC_ALL", "es")
	if _, out, _ = call("mods", "disable", "own"); !strings.Contains(out, "Marcado: desactivar Own") {
		t.Errorf("es: %q", out)
	}
}

// What the service refuses is said with the command that fixes it, and the rest are marked.
func TestModsMarkRefused(t *testing.T) {
	b := modding()
	b.mark = func(r api.MarkRequest) error {
		switch r.File {
		case "sodium-a.jar":
			return api.Fail(409, "mods.other_copy", "Sodium", "sodium-b.jar.disabled")
		case "own.jar":
			return api.Fail(409, "mods.too_many", "200")
		}
		return nil
	}
	serve(t, place(t), b)
	code, out, errOut := call("mods", "update", "sodium-a.jar", "own", "lithium")
	if code != 1 || len(b.marks) != 3 || !strings.Contains(out, "Marked: update Lithium") {
		t.Fatalf("%d %q %q %+v", code, out, errOut, b.marks)
	}
	for _, w := range []string{
		"Error: there is a change not applied yet for another copy of Sodium: sodium-b.jar.disabled; apply it or discard it first\nDiscard it with: mcsctl mods discard sodium-b.jar.disabled\n",
		"Error: there are 200 changes not applied yet, and no more fit; apply them or discard some\nApply them with: mcsctl mods apply\n",
	} {
		if !strings.Contains(errOut, w) {
			t.Errorf("no %q in %q", w, errOut)
		}
	}
}

// planned is a plan of the list with something of each kind.
func planned() api.ModsPlan {
	return api.ModsPlan{
		ID: "first", Loader: "fabric", Game: "26.3",
		Pending: []state.PendingChange{
			{Action: "disable", File: "lithium.jar", SHA512: "l1", Name: "Lithium", User: "ana", At: madeAt},
			{Action: "remove", File: "blocks.jar", SHA512: "b1", Name: "Blocks", User: "eva", At: madeAt},
		},
		Updates: []state.ModUpdate{{Name: "LuckPerms", To: "5.4.0", Dependency: true}, {File: "easyauth.jar", Name: "EasyAuth", From: "1.0.0", To: "2.0.0"}},
		Off: []state.Jar{
			{File: "lithium.jar", Name: "Lithium", Why: "asked"},
			{File: "needy.jar", Name: "Needy", Why: "missing_dependency", Needs: "Lithium"},
		},
		Enabled:   []api.ModOn{{File: "off.jar.disabled", Name: "Off"}, {File: "dep.jar.disabled", Name: "Dep", NeededBy: "Off"}},
		Removed:   []state.Jar{{File: "blocks.jar", Name: "Blocks", Why: "asked"}},
		Waiting:   []state.Jar{{File: "waiter.jar.disabled", Name: "Waiter", Needs: "Off"}},
		Unchecked: []state.Jar{{File: "off.jar.disabled", Name: "Off", Why: "not_on_modrinth"}},
		Lost:      []string{"Blocks"},
		Copies:    []string{"Sodium"},
		Broken:    []api.ModConflict{{Name: "A", With: "B"}},
		Missing:   []api.ModConflict{{Name: "C", With: "D"}},
		MayHave:   []string{"big.jar"},
		Done:      []state.PendingChange{{Action: "enable", File: "old.jar", Name: "Old"}},
		Offline:   true, Backup: true,
		Players: &api.Players{Online: 2, Max: 20},
	}
}

func TestModsApplyAsks(t *testing.T) {
	b := modding()
	b.modsPlan = planned
	serve(t, place(t), b)
	code, out, errOut := typing("n\n", "mods", "apply")
	if code != 1 || len(b.modsApplying) != 0 || !strings.Contains(errOut, "The mods were left as they were") {
		t.Fatalf("%d %q %q %+v", code, out, errOut, b.modsApplying)
	}
	for _, w := range []string{
		"  turn off Lithium, by ana, " + when(madeAt),
		"  new dependency: LuckPerms", "  EasyAuth 1.0.0 → 2.0.0", "  turned off: Lithium\n", "  turned off: Needy, which needs Lithium",
		"  turned on: Off\n", "  turned on: Dep, which Off needs", "  deleted: Blocks", "  not on Modrinth: off.jar.disabled",
		"  stays off: Waiter, which went off with Off; turn it on too with: mcsctl mods enable waiter.jar.disabled",
		"  as asked already: turn on Old",
		"! the blocks and items of Blocks go from the world", "! more than one copy is on of: Sodium", "! A may not work with B",
		"! C may need D, which is not there", "! these cannot be read whole, and may have what is missing: big.jar",
		"! Modrinth did not answer: this is made with the files and the last look, so a mod that needs one of those turned off may stay on",
		"2 players", "Apply these changes to mods? A backup is made first. [y/N]",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in\n%s", w, out)
		}
	}
	code, out, errOut = typing("y\n", "mods", "apply", "--now")
	if r := b.modsApplying; code != 0 || len(r) != 1 || r[0].Plan != "first" || r[0].ID == "" || !r[0].Now || r[0].Backup == nil || !*r[0].Backup {
		t.Errorf("%d %q %q %+v", code, out, errOut, r)
	}
	b.modsApplying = nil
	code, out, _ = typing("y\n", "mods", "apply", "--no-backup")
	if r := b.modsApplying; code != 0 || len(r) != 1 || r[0].Backup == nil || *r[0].Backup || !strings.Contains(out, "No backup is made") {
		t.Errorf("no backup: %d %q %+v", code, out, r)
	}
	if code, _, errOut = call("mods", "apply", "--no-backup", "--backup-first"); code != 1 || !strings.Contains(errOut, "--backup-first or --no-backup") {
		t.Errorf("both: %d %q", code, errOut)
	}
	t.Setenv("LC_ALL", "es")
	if _, out, _ = typing("n\n", "mods", "apply"); !strings.Contains(out, "puede que C necesite D, que no está") || !strings.Contains(out, "[s/N]") {
		t.Errorf("es: %q", out)
	}
}

func TestModsApplyWithoutTerminal(t *testing.T) {
	b := modding()
	b.modsPlan = func() api.ModsPlan { p := planned(); p.Backup = false; return p }
	serve(t, place(t), b)
	code, out, errOut := call("mods", "apply")
	if code != 1 || len(b.modsApplying) != 0 || !strings.Contains(errOut, "--yes") || !strings.Contains(out, "turned off: Lithium") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if code, _, errOut = call("mods", "apply", "--yes", "--backup-first"); code != 0 || len(b.modsApplying) != 1 || !*b.modsApplying[0].Backup {
		t.Errorf("%d %q %+v", code, errOut, b.modsApplying)
	}
}

func TestModsApplyRefused(t *testing.T) {
	free := &api.FreeOffer{IDs: []string{backupID(8)}, Bytes: 3 << 30}
	full := msg("backup.no_space", "/srv", "9 GB", "1 GB", "2 GB")
	b := modding()
	b.modsPlan = func() api.ModsPlan {
		p := planned()
		p.Stale = []api.StaleChange{{PendingChange: state.PendingChange{Action: "update", File: "gone.jar", Name: "Gone"}, Why: "gone"}}
		p.Problems = []i18n.Message{msg("mods.stale", "Gone"), full}
		p.Free = free
		p.NoBackup = api.BackupPlan{Problems: []i18n.Message{msg("mods.stale", "Gone")}}
		return p
	}
	serve(t, place(t), b)
	code, out, errOut := call("mods", "apply", "--yes")
	if code != 1 || len(b.modsApplying) != 0 || !strings.Contains(out, "! cannot be done: update Gone (the file is not there any more)") ||
		!strings.Contains(errOut, "Error: these changes cannot be done") || !strings.HasSuffix(errOut, "You can free 3 GB with: mcsctl backup free --mods --backup-first\n") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	if code, _, errOut = call("mods", "apply", "--yes", "--no-backup"); code != 1 || strings.Contains(errOut, "room") || strings.Contains(errOut, "free") {
		t.Errorf("no backup: %d %q", code, errOut)
	}
}

func TestModsPlanChangedIsShownAgain(t *testing.T) {
	b := modding()
	shown := 0
	b.modsPlan = func() api.ModsPlan {
		shown++
		p := planned()
		p.ID = []string{"first", "second", "third"}[shown-1]
		p.Off[0].Name = p.ID
		return p
	}
	b.applyMods = func(r api.ApplyModsRequest, _ func(api.Progress)) error {
		if r.Plan == "first" {
			return api.ErrPlanChanged
		}
		return nil
	}
	serve(t, place(t), b)
	code, out, errOut := typing("y\ny\n", "mods", "apply")
	first, rest, changed := strings.Cut(out, "is no longer what was shown")
	if code != 0 || shown != 2 || !changed || !strings.Contains(first, "turned off: first") || !strings.Contains(rest, "turned off: second") || len(b.modsApplying) != 2 || b.modsApplying[1].Plan != "second" {
		t.Errorf("%d %q %q %+v", code, out, errOut, b.modsApplying)
	}
	shown, b.modsApplying = 0, nil
	if code, _, errOut = call("mods", "apply", "--yes"); code != 1 || shown != 1 || !strings.Contains(errOut, "nothing was touched") {
		t.Errorf("--yes: %d %q", code, errOut)
	}
}

// --apply marks and applies the whole list; with --yes, only if nothing else was pending.
func TestModsMarkAndApply(t *testing.T) {
	b := modding()
	b.modsPlan = func() api.ModsPlan { p := planned(); p.Pending = b.modList.Pending; return p }
	serve(t, place(t), b)
	code, out, errOut := typing("y\n", "mods", "disable", "lithium", "--apply", "--now")
	if code != 0 || len(b.marks) != 1 || len(b.modsApplying) != 1 || !b.modsApplying[0].Now || !strings.Contains(out, "turn off Lithium, by") {
		t.Fatalf("%d %q %q %+v", code, out, errOut, b.modsApplying)
	}
	b.modList.Pending = []state.PendingChange{{Action: "update", File: "easyauth.jar.disabled", SHA512: "e1", Name: "EasyAuth"}}
	b.marks, b.modsApplying = nil, nil
	code, _, errOut = call("mods", "disable", "lithium", "--apply", "--yes")
	if code != 1 || len(b.marks) != 0 || len(b.modsApplying) != 0 || !strings.Contains(errOut, "mcsctl mods apply") {
		t.Errorf("others pending: %d %q", code, errOut)
	}
	// The change of that same mod is not another one.
	if code, _, errOut = call("mods", "update", "easyauth", "--apply", "--yes"); code != 0 || len(b.modsApplying) != 1 {
		t.Errorf("the same: %d %q", code, errOut)
	}
	b.modsApplying = nil
	if code, _, _ = call("mods", "disable", "lithium", "--yes"); code != 1 || len(b.modsApplying) != 0 {
		t.Errorf("--yes without --apply: %d", code)
	}
}

func TestModsUndo(t *testing.T) {
	b := modding()
	b.revertPlan = func() api.ModsPlan {
		return api.ModsPlan{
			ID: "undo", Updates: []state.ModUpdate{{File: "lithium.jar", Name: "Lithium", From: "0.15.0", To: "0.14.0"}},
			Removed: []state.Jar{{File: "blocks.jar", Name: "Blocks"}}, Lost: []string{"Blocks"}, Backup: true,
			Stale:  []api.StaleChange{{PendingChange: state.PendingChange{Action: "update", Name: "Gone"}, Why: "gone"}},
			Undoes: &api.ModsApplied{User: "ana", At: madeAt, Names: "Lithium, Blocks"},
			Notes:  []i18n.Message{msg("mods.revert_keeps")},
		}
	}
	serve(t, place(t), b)
	code, out, errOut := typing("y\n", "mods", "undo", "--no-backup")
	if code != 0 || len(b.reverting) != 1 || b.reverting[0].Plan != "undo" || *b.reverting[0].Backup {
		t.Fatalf("%d %q %q %+v", code, out, errOut, b.reverting)
	}
	for _, w := range []string{
		"Undoes the changes to mods of ana, " + when(madeAt) + ": Lithium, Blocks",
		"Lithium 0.15.0 → 0.14.0", "deleted: Blocks",
		"! a change not applied yet cannot be done after the undo, which does not stop it: update Gone (the file is not there any more)",
		"Only the mod files go back: the world and the settings of the mods stay as they are now",
		"Undo the last changes to mods? No backup is made. [y/N]",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in\n%s", w, out)
		}
	}
	b.revertPlan = func() api.ModsPlan {
		return api.ModsPlan{Problems: []i18n.Message{msg("mods.no_undo_update")}, NoBackup: api.BackupPlan{Problems: []i18n.Message{msg("mods.no_undo_update")}}}
	}
	if code, _, errOut = call("mods", "undo", "--yes"); code != 1 || len(b.reverting) != 1 || !strings.Contains(errOut, "after the update of the server") {
		t.Errorf("no undo: %d %q", code, errOut)
	}
}

// A failed start that blames mods says how to turn off those that can be.
func TestModsFailedStartOffersToTurnOff(t *testing.T) {
	b := modding()
	b.modsPlan = planned
	b.status = func() api.Status {
		return api.Status{Blamed: []state.Blamed{
			{File: "own.jar", Name: "Own", Reason: "crashed", Offer: true},
			{File: "lithium.jar", Name: "Lithium", Reason: "crashed"},
			{File: "my mod.jar", Name: "Mine", Reason: "crashed", Offer: true},
		}, BlamedNote: msg("mods.blamed_undone", "x")}
	}
	b.applyMods = func(api.ApplyModsRequest, func(api.Progress)) error {
		return &api.Error{Code: 500, Msgs: []i18n.Message{msg("update.failed"), msg("mods.blamed", "Own failed as it started")}}
	}
	serve(t, place(t), b)
	code, _, errOut := call("mods", "apply", "--yes")
	want := "Error: the end of the log of Minecraft says: Own failed as it started\nTurn it off with: mcsctl mods disable own.jar\nTurn it off with: mcsctl mods disable 'my mod.jar'\n"
	if code != 1 || !strings.HasSuffix(errOut, want) || strings.Contains(errOut, "lithium.jar") {
		t.Errorf("%d %q", code, errOut)
	}
	_, out, _ := call("status")
	if !strings.Contains(out, "! The changes to mods failed and the mods of before run again") || !strings.Contains(out, "Turn it off with: mcsctl mods disable own.jar") {
		t.Errorf("status: %q", out)
	}
}

func TestModsCheck(t *testing.T) {
	b := modding()
	b.modChecks = map[string]api.ModCheck{
		"lithium.jar": {File: "lithium.jar", Name: "Lithium",
			Update: &state.ModUpdate{File: "lithium.jar", Name: "Lithium", From: "0.14.0", To: "0.15.0"},
			With:   []state.ModUpdate{{Name: "LuckPerms", To: "5.4", Dependency: true}},
			Broken: []api.ModConflict{{Name: "Lithium", With: "Own", Certain: true}},
			Off:    []state.Jar{{File: "needy.jar", Name: "Needy", Why: "missing_dependency", Needs: "Lithium"}},
		},
		"own.jar":      {File: "own.jar", Name: "Own", Why: "not_on_modrinth"},
		"sodium-a.jar": {File: "sodium-a.jar", Name: "Sodium"},
	}
	serve(t, place(t), b)
	code, out, errOut := call("mods", "check", "lithium", "own", "sodium-a.jar")
	if code != 0 || errOut != "" || !slices.Equal(b.calls[len(b.calls)-3:], []string{"check mod lithium.jar", "check mod own.jar", "check mod sodium-a.jar"}) {
		t.Fatalf("%d %q %q %q", code, out, errOut, b.calls)
	}
	for _, w := range []string{
		"Lithium 0.14.0 → 0.15.0\n  with: new dependency: LuckPerms\n",
		"! Lithium does not work with Own", "! turned off: Needy, which needs Lithium",
		"  mark it with: mcsctl mods update lithium.jar",
		"Own: not on Modrinth\n", "Sodium: it has the newest version\n",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in\n%s", w, out)
		}
	}
}

func TestModsVersions(t *testing.T) {
	b := modding()
	b.modVersions = map[string]api.ModVersions{
		"lithium.jar": {File: "lithium.jar", Name: "Lithium", More: true, OwnOrder: true, Games: []api.GameSupport{
			{Game: "26.4", Version: "0.16.0-beta", Beta: true}, {Game: "26.3", Version: "0.15.0", Installed: true}, {Game: "26.2", Version: "0.13.0"},
		}},
		"own.jar":      {File: "own.jar", Name: "Own", Own: true, Declared: ">=26.1"},
		"sodium-a.jar": {File: "sodium-a.jar", Name: "Sodium", Own: true},
		"new.jar":      {File: "new.jar", Name: "Fresh", Own: true, Declared: "1.21", OrLater: true},
	}
	serve(t, place(t), b)
	code, out, errOut := call("mods", "versions", "lithium")
	if code != 0 || errOut != "" || !strings.HasPrefix(out, "26.4  0.16.0-beta  (test version)\n26.3  0.15.0  (installed)\n26.2  0.13.0\n") ||
		!strings.Contains(out, "Modrinth has versions for older games too") || !strings.Contains(out, "by their numbers") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	for name, want := range map[string]string{
		"own":          "Own is not on Modrinth; it says that it is for: >=26.1\n",
		"sodium-a.jar": "Sodium is not on Modrinth, and it does not say which games it is for\n",
		"fresh":        "Fresh is not on Modrinth; it says that it is for 1.21 or later\n",
	} {
		if _, out, _ := call("mods", "versions", name); out != want {
			t.Errorf("%s: %q", name, out)
		}
	}
	if code, _, errOut := call("mods", "versions", "lithium", "own"); code != 1 || !strings.Contains(errOut, "mcsctl mods versions NAME") {
		t.Errorf("two: %d %q", code, errOut)
	}
}

func TestModsDiscard(t *testing.T) {
	b := modding()
	b.modList.Pending = []state.PendingChange{
		{Action: "disable", File: "lithium.jar", SHA512: "l1", Name: "Lithium"},
		{Action: "remove", File: "gone.jar", SHA512: "g1", Name: "Gone"},
	}
	serve(t, place(t), b)
	code, out, errOut := call("mods", "discard", "gone", "LITHIUM")
	if code != 0 || len(b.discards) != 2 || b.discards[0] != (api.DiscardRequest{File: "gone.jar", SHA512: "g1"}) || !strings.Contains(out, "Taken off the list: Gone") {
		t.Fatalf("%d %q %q %+v", code, out, errOut, b.discards)
	}
	b.discards = nil
	if code, _, errOut = call("mods", "discard", "own"); code != 1 || len(b.discards) != 0 || !strings.Contains(errOut, "Own has no change not applied yet") {
		t.Errorf("not pending: %d %q", code, errOut)
	}
	if code, out, _ = call("mods", "discard"); code != 0 || len(b.discards) != 1 || !b.discards[0].All || !strings.Contains(out, "The list of changes is empty") {
		t.Errorf("all: %d %q %+v", code, out, b.discards)
	}
}

func TestModsCompletion(t *testing.T) {
	b := modding()
	b.modList.Pending = []state.PendingChange{{Action: "disable", File: "lithium.jar", SHA512: "l1", Name: "Lithium"}}
	p := place(t)
	if _, out, _ := call("__complete", "mods", "disable", ""); !strings.HasPrefix(out, ":4\n") {
		t.Errorf("without a service: %q", out)
	}
	serve(t, p, b)
	names := func(args ...string) []string {
		_, out, _ := call(append([]string{"__complete", "mods"}, args...)...)
		var all []string
		for l := range strings.Lines(out) {
			if name, _, _ := strings.Cut(strings.TrimSpace(l), "\t"); !strings.HasPrefix(name, ":") {
				all = append(all, name)
			}
		}
		return all
	}
	for args, want := range map[string][]string{
		"disable ":      {"Lithium", "Own", "sodium-a.jar"},
		"enable ":       {"EasyAuth", "sodium-b.jar.disabled", "Fresh"},
		"disable li":    {"Lithium"},
		"disable Own ":  {"Lithium", "sodium-a.jar"},
		"discard ":      {"Lithium"},
		"versions ":     {"Lithium", "EasyAuth", "Own", "sodium-a.jar", "sodium-b.jar.disabled", "Fresh"},
		"versions Own ": nil,
	} {
		a := strings.Split(args, " ")
		if got := names(a...); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", args, got, want)
		}
	}
}

func TestModsHelp(t *testing.T) {
	place(t)
	for _, lang := range []string{"en", "es"} {
		t.Setenv("LC_ALL", lang)
		for args, words := range map[string][]string{
			"mods":         {"enable", "disable", "remove", "update", "check", "versions", "apply", "discard", "undo", "--json"},
			"mods apply":   {"--yes", "--now", "--backup-first", "--no-backup"},
			"mods undo":    {"--yes", "--now", "--backup-first", "--no-backup"},
			"mods disable": {"NAME", "--apply", "--yes", "--now", "--backup-first", "--no-backup"},
			"backup free":  {"--mods", "--mods-undo"},
		} {
			code, out, errOut := call(append(strings.Fields(args), "--help")...)
			if code != 0 || errOut != "" || strings.Contains(out, "cli.") {
				t.Errorf("%s %s: %d %q\n%s", lang, args, code, errOut, out)
			}
			for _, w := range words {
				if !strings.Contains(out, w) {
					t.Errorf("%s %s: no %q in\n%s", lang, args, w, out)
				}
			}
			for _, line := range strings.Split(out, "\n") {
				if len([]rune(line)) > 80 && args != "backup free" { // its long text was so before
					t.Errorf("%s %s: longer than 80: %q", lang, args, line)
				}
			}
		}
	}
}

func TestFreeForMods(t *testing.T) {
	b := modding()
	b.modsPlan = func() api.ModsPlan {
		return api.ModsPlan{Free: &api.FreeOffer{IDs: []string{backupID(1)}, Bytes: 1 << 30}, NoBackup: api.BackupPlan{Free: &api.FreeOffer{IDs: []string{backupID(2)}, Bytes: 1 << 30}}}
	}
	b.revertPlan = func() api.ModsPlan {
		return api.ModsPlan{NoBackup: api.BackupPlan{Free: &api.FreeOffer{IDs: []string{backupID(3)}, Bytes: 1 << 30}}}
	}
	b.backups = func(backup.Query) (api.BackupList, error) {
		return api.BackupList{Page: backup.Page{Items: []backup.Info{{ID: backupID(1)}, {ID: backupID(2)}, {ID: backupID(3)}}}}, nil
	}
	serve(t, place(t), b)
	for args, want := range map[string]string{
		"--mods --backup-first": backupID(1), "--mods": backupID(2), "--mods-undo": backupID(3),
	} {
		b.freed = nil
		if code, _, errOut := call(append([]string{"backup", "free", "--yes"}, strings.Fields(args)...)...); code != 0 || len(b.freed) != 1 || !slices.Equal(b.freed[0], []string{want}) {
			t.Errorf("%s: %d %q %q", args, code, errOut, b.freed)
		}
	}
	if code, _, errOut := call("backup", "free", "--yes", "--mods", "--update"); code != 1 || !strings.Contains(errOut, "--mods") {
		t.Errorf("two: %d %q", code, errOut)
	}
}
