// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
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
	blamed := []state.Blamed{
		{File: "own.jar", Name: "Own", Reason: "missing", Other: "fabric-api", Offer: true},
		{File: "lithium.jar", Name: "Lithium", Reason: "crashed"},
	}
	b.modList.LastFailure = &state.Failure{At: madeAt, Blamed: blamed, Reason: []i18n.Message{
		msg("mods.blamed_failed", i18n.Embed(blamed[0].Message(), blamed[1].Message())), msg("mods.backup_made", backupID(1)),
	}}
	serve(t, place(t), b)
	code, out, errOut := call("mods")
	if code != 0 || errOut != "" {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	for name, cells := range map[string][]string{
		"Lithium":  {"0.14.0", "enabled", "Modrinth", "→ 0.15.0"},
		"EasyAuth": {"1.0.0", "disabled", "Modrinth"},
		"Own":      {"1", "enabled", "own"},
		"Fresh":    {"3", "disabled*", "not looked up"},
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
		"* disabled by a change of version",
		"The last changes to mods failed, " + when(madeAt) + ":\n" +
			"  Minecraft did not start with the new mods and stays stopped: Own needs fabric-api; Lithium failed as it started\n" +
			"    Disable it with: mcsctl mods disable own.jar\n" +
			"  the world stays as it is; to go back to the one of before the change: mcsctl backup restore " + backupID(1) + "\n",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in\n%s", w, out)
		}
	}
	if strings.Count(out, "Lithium failed") != 1 {
		t.Errorf("the culprits more than once:\n%s", out)
	}
	table, _, _ := strings.Cut(out, "The last changes")
	for _, line := range strings.Split(table, "\n") {
		if len([]rune(line)) > 80 {
			t.Errorf("longer than 80: %q", line)
		}
	}

	t.Setenv("LC_ALL", "es")
	if _, out, _ = call("mods"); !strings.Contains(row(out, "EasyAuth"), "desactivado") {
		t.Errorf("es: %q", out)
	}
}

// A row fits 80 columns whatever the length of the name and the versions.
func TestModsListFits(t *testing.T) {
	b := modding()
	b.modList.Installed = append(b.modList.Installed, api.Mod{
		File: "a-very-long-file-name-of-a-mod.jar", SHA512: "x1", Name: "A Very Long Name Of A Mod Indeed", Version: "mc1.21.5-0.16.3-fabric",
		Disabled: true, ByChange: true, Partial: true, Update: &state.ModUpdate{To: "mc1.21.5-0.17.0-fabric+build.42", Older: true},
	}, api.Mod{ // wide characters take two columns each
		File: "wide.jar", SHA512: "w1", Name: "Wide", Version: "版本一二三四五六七八九十", Disabled: true, ByChange: true,
		Update: &state.ModUpdate{To: "版本一二三四五六七八九百"},
	})
	serve(t, place(t), b)
	for _, lang := range []string{"en", "es"} {
		t.Setenv("LC_ALL", lang)
		_, out, _ := call("mods")
		if r := row(out, "A Very Long"); !strings.Contains(r, "16.3") || !strings.Contains(r, "↓ …17.0") {
			t.Errorf("%s: %q", lang, out)
		}
		for l := range strings.Lines(out) {
			if n := ansi.StringWidth(strings.TrimRight(l, "\n")); n > 80 {
				t.Errorf("%s: %d columns: %q", lang, n, l)
			}
		}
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
	b.modList.Checked, b.modList.SomeChecked = time.Time{}, true
	serve(t, place(t), b)
	if _, out, _ := call("mods"); !strings.Contains(out, "Only some mods were checked for updates. Check all: mcsctl updates check") {
		t.Errorf("one checked: %q", out)
	}
	b.modList.Installed[0].Update, b.modList.SomeChecked = nil, true
	if _, out, _ := call("mods"); !strings.Contains(out, "Only some mods were checked for updates") {
		t.Errorf("one checked, with nothing newer: %q", out)
	}
	b.modList.SomeChecked = false
	if _, out, _ := call("mods"); !strings.Contains(out, "Never looked for updates. Look now: mcsctl updates check") {
		t.Errorf("none checked: %q", out)
	}
	b.modList.Installed = nil
	if _, out, _ := call("mods"); !strings.Contains(out, "There are no mods.\n") {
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

// The names are told apart first; the plan asked for has the changes of those named, and the
// request carries them.
func TestModsChange(t *testing.T) {
	b := modding()
	b.modsPlan = planned
	serve(t, place(t), b)
	code, out, errOut := call("mods", "disable", "LITHIUM", "own.JAR", "--yes")
	want := []state.ModChange{{Action: "disable", File: "lithium.jar", SHA512: "l1"}, {Action: "disable", File: "own.jar", SHA512: "o1"}}
	if code != 0 || len(b.planned) != 1 || !slices.Equal(b.planned[0], want) || len(b.modsApplying) != 1 || !slices.Equal(b.modsApplying[0].Changes, want) {
		t.Fatalf("%d %q %q %+v %+v", code, out, errOut, b.planned, b.modsApplying)
	}
	if !strings.Contains(out, "What it does:\n  new dependency: LuckPerms") {
		t.Errorf("%q", out)
	}
	b.planned = nil
	if call("mods", "update", "easyauth", "--yes"); len(b.planned) != 1 || b.planned[0][0] != (state.ModChange{Action: "update", File: "easyauth.jar.disabled", SHA512: "e1"}) {
		t.Errorf("by id: %+v", b.planned)
	}
	b.planned = nil
	for _, args := range [][]string{{"sodium"}, {"lithium", "nothing"}, {"lithium", "sodium"}} {
		code, out, errOut := call(append([]string{"mods", "remove", "--yes"}, args...)...)
		if code != 1 || len(b.planned) != 0 {
			t.Errorf("%q: %d %q %q %+v", args, code, out, errOut, b.planned)
		}
		if slices.Contains(args, "sodium") && !strings.Contains(errOut, "Error: sodium can be more than one: sodium-a.jar, sodium-b.jar.disabled; use the name of the file") {
			t.Errorf("%q: %q", args, errOut)
		}
		if slices.Contains(args, "nothing") && !strings.Contains(errOut, "Error: no mod is called nothing; see them with: mcsctl mods") {
			t.Errorf("%q: %q", args, errOut)
		}
	}
	if code, _, errOut := call("mods", "remove", "sodium-b.jar.disabled", "--yes"); code != 0 || len(b.planned) != 1 || b.planned[0][0].SHA512 != "s2" {
		t.Errorf("by file: %d %q %+v", code, errOut, b.planned)
	}
	if code, _, errOut := call("mods", "disable"); code != 1 || !strings.Contains(errOut, "mcsctl mods disable NAME") {
		t.Errorf("no name: %d %q", code, errOut)
	}
	for _, gone := range [][]string{{"mods", "apply"}, {"mods", "discard"}, {"mods", "disable", "lithium", "--apply"}, {"backup", "free"}} {
		if code, _, _ := call(gone...); code != 1 {
			t.Errorf("%q is still there: %d", gone, code)
		}
	}
}

// planned is a plan with something of each kind.
func planned() api.ModsPlan {
	return api.ModsPlan{
		ID: "first", Loader: "fabric", Game: "26.3",
		Changes: []state.ModChange{
			{Action: "disable", File: "lithium.jar", SHA512: "l1", Name: "Lithium"},
			{Action: "remove", File: "blocks.jar", SHA512: "b1", Name: "Blocks"},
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
		Done:      []state.ModChange{{Action: "enable", File: "old.jar", Name: "Old"}},
		Offline:   true, Restart: true,
		Players: &api.Players{Online: 2, Max: 20},
	}
}

func TestModsApplyAsks(t *testing.T) {
	b := modding()
	b.modsPlan = planned
	serve(t, place(t), b)
	code, out, errOut := typing("n\n", "mods", "disable", "lithium")
	if code != 1 || len(b.modsApplying) != 0 || errOut != "The mods were left as they were\n" {
		t.Fatalf("%d %q %q %+v", code, out, errOut, b.modsApplying)
	}
	for _, w := range []string{
		"What it does:\n", "  new dependency: LuckPerms", "  EasyAuth 1.0.0 → 2.0.0", "  disabled: Lithium\n", "  disabled: Needy, which needs Lithium",
		"  enabled: Off\n", "  enabled: Dep, which Off needs", "  deleted: Blocks", "  not on Modrinth: off.jar.disabled",
		"  stays disabled: Waiter, disabled with Off; enable it too with: mcsctl mods enable waiter.jar.disabled",
		"  as asked already: enable Old",
		"! the blocks and items of Blocks go from the world", "! more than one copy is enabled of: Sodium", "! A may not work with B",
		"! C may need D, which is not there", "! these cannot be read whole, and may have what is missing: big.jar",
		"! Modrinth did not answer: this is made with the files and the last look, so a mod that needs one of those disabled may stay enabled",
		"2 players", "Apply these changes to mods? A backup is made first. [y/N]",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in\n%s", w, out)
		}
	}
	code, out, errOut = typing("y\n", "mods", "disable", "lithium", "--now")
	if r := b.modsApplying; code != 0 || len(r) != 1 || r[0].Plan != "first" || r[0].ID == "" || !r[0].Now || r[0].Backup == nil || !*r[0].Backup {
		t.Errorf("%d %q %q %+v", code, out, errOut, r)
	}
	b.modsApplying = nil
	code, out, _ = typing("y\n", "mods", "disable", "lithium", "--no-backup")
	if r := b.modsApplying; code != 0 || len(r) != 1 || r[0].Backup == nil || *r[0].Backup || !strings.Contains(out, "No backup is made") {
		t.Errorf("no backup: %d %q %+v", code, out, r)
	}
	t.Setenv("LC_ALL", "es")
	if _, out, _ = typing("n\n", "mods", "disable", "lithium"); !strings.Contains(out, "puede que C necesite D, que no está") ||
		!strings.Contains(out, "se activa: Dep, porque lo necesita Off") || !strings.Contains(out, "[s/N]") {
		t.Errorf("es: %q", out)
	}
}

func TestModsApplyWithoutTerminal(t *testing.T) {
	b := modding()
	b.modsPlan = planned
	serve(t, place(t), b)
	code, out, errOut := call("mods", "disable", "lithium")
	if code != 1 || len(b.modsApplying) != 0 || !strings.Contains(errOut, "--yes") || !strings.Contains(out, "disabled: Lithium") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if code, _, errOut = call("mods", "disable", "lithium", "--yes"); code != 0 || len(b.modsApplying) != 1 || !*b.modsApplying[0].Backup {
		t.Errorf("%d %q %+v", code, errOut, b.modsApplying)
	}
}

func TestModsApplyRefused(t *testing.T) {
	free := &api.FreeOffer{IDs: []string{backupID(8)}, Bytes: 3 << 30}
	full := msg("backup.no_space", "/srv", i18n.Size(9<<30), i18n.Size(6<<30), i18n.Size(2<<30))
	b := modding()
	b.modsPlan = func() api.ModsPlan {
		p := planned()
		p.Stale = []api.StaleChange{{ModChange: state.ModChange{Action: "update", File: "gone.jar", Name: "Gone"}, Why: "gone"}}
		p.Problems = []i18n.Message{msg("mods.stale", "Gone"), full}
		p.Free = free
		p.NoBackup = api.BackupPlan{Problems: []i18n.Message{msg("mods.stale", "Gone")}}
		return p
	}
	serve(t, place(t), b)
	code, out, errOut := call("mods", "update", "lithium", "--yes")
	if code != 1 || len(b.modsApplying) != 0 || !strings.Contains(out, "! cannot be done: update Gone (the file is not there any more)") ||
		!strings.Contains(errOut, "Error: these changes cannot be done") ||
		!strings.HasSuffix(errOut, "3 GB are missing. Delete backups with mcsctl backup delete, or from the panel\n") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	if code, _, errOut = call("mods", "update", "lithium", "--yes", "--no-backup"); code != 1 || strings.Contains(errOut, "missing") || strings.Contains(errOut, "backup delete") {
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
	code, out, errOut := typing("y\ny\n", "mods", "disable", "lithium")
	first, rest, changed := strings.Cut(out, "is no longer what was shown")
	if code != 0 || shown != 2 || !changed || !strings.Contains(first, "disabled: first") || !strings.Contains(rest, "disabled: second") || len(b.modsApplying) != 2 || b.modsApplying[1].Plan != "second" {
		t.Errorf("%d %q %q %+v", code, out, errOut, b.modsApplying)
	}
	shown, b.modsApplying = 0, nil
	if code, _, errOut = call("mods", "disable", "lithium", "--yes"); code != 1 || shown != 1 || !strings.Contains(errOut, "nothing was touched") {
		t.Errorf("--yes: %d %q", code, errOut)
	}
}

// A failed start that blames mods says how to disable those that can be.
func TestModsFailedStartOffersToTurnOff(t *testing.T) {
	b := modding()
	b.modsPlan = planned
	b.status = func() api.Status {
		return api.Status{Blamed: []state.Blamed{
			{File: "own.jar", Name: "Own", Reason: "crashed", Offer: true},
			{File: "lithium.jar", Name: "Lithium", Reason: "crashed"},
			{File: "my mod.jar", Name: "Mine", Reason: "crashed", Offer: true},
			{File: "-x.jar", Name: "x", Reason: "crashed", Offer: true},
		}, BlamedNote: msg("mods.blamed_start", "x")}
	}
	b.applyMods = func(api.ApplyModsRequest, func(api.Progress)) error {
		return &api.Error{Code: 500, Msgs: []i18n.Message{msg("update.failed"), msg("mods.blamed", "Own failed as it started")}}
	}
	serve(t, place(t), b)
	code, _, errOut := call("mods", "update", "lithium", "--yes")
	want := "Error: the end of the log of Minecraft says: Own failed as it started\nDisable it with: mcsctl mods disable own.jar\n" +
		"Disable it with: mcsctl mods disable 'my mod.jar'\nDisable it with: mcsctl mods disable -- -x.jar\n"
	if code != 1 || !strings.HasSuffix(errOut, want) || strings.Contains(errOut, "lithium.jar") {
		t.Errorf("%d %q", code, errOut)
	}
	_, out, _ := call("status")
	if !strings.Contains(out, "! Minecraft did not start") || !strings.Contains(out, "Disable it with: mcsctl mods disable own.jar") {
		t.Errorf("status: %q", out)
	}
}

// withoutLoss is planned with no mod whose blocks go from the world.
func withoutLoss() api.ModsPlan {
	p := planned()
	p.Lost = nil
	return p
}

// The backup is made unless --no-backup, even when no mod that goes adds blocks.
func TestModsBackupByDefault(t *testing.T) {
	b := modding()
	b.modsPlan = withoutLoss
	serve(t, place(t), b)
	code, out, errOut := typing("y\n", "mods", "disable", "lithium")
	if r := b.modsApplying; code != 0 || len(r) != 1 || r[0].Backup == nil || !*r[0].Backup ||
		!strings.Contains(out, "Apply these changes to mods? A backup is made first. [y/N]") || strings.Contains(errOut, "Warning") {
		t.Errorf("%d %q %q %+v", code, out, errOut, r)
	}
	b.modsApplying = nil
	if code, _, _ := call("mods", "disable", "lithium", "--yes"); code != 0 || len(b.modsApplying) != 1 || !*b.modsApplying[0].Backup {
		t.Errorf("--yes: %d %+v", code, b.modsApplying)
	}
}

// --no-backup warns that the world cannot be got back, before it asks and with --yes.
func TestModsNoBackupWarns(t *testing.T) {
	b := modding()
	b.modsPlan = withoutLoss
	serve(t, place(t), b)
	for _, lang := range []string{"en", "es"} {
		t.Setenv("LC_ALL", lang)
		text := i18n.New(lang)
		warning := text.T("cli.warning", text.T("mods.no_backup"))
		b.modsApplying = nil
		code, out, errOut := call("mods", "disable", "lithium", "--no-backup", "--yes")
		if r := b.modsApplying; code != 0 || len(r) != 1 || r[0].Backup == nil || *r[0].Backup || !strings.Contains(errOut, warning) {
			t.Errorf("%s: %d %q %q %+v", lang, code, out, errOut, r)
		}
		if _, _, errOut = typing("n\n", "mods", "disable", "lithium", "--no-backup"); !strings.Contains(errOut, warning) {
			t.Errorf("%s: asked without the warning: %q", lang, errOut)
		}
	}
	if got := i18n.New("en").T("mods.no_backup"); got != "No backup: if something goes wrong, you will not be able to get the world back" {
		t.Errorf("en: %q", got)
	}
	if got := i18n.New("es").T("mods.no_backup"); got != "Sin backup: si algo sale mal, no podrás recuperar el mundo" {
		t.Errorf("es: %q", got)
	}
}

// The backup is the default of the mods commands, which have no --backup-first.
func TestModsBackupFirstIsGone(t *testing.T) {
	b := modding()
	b.modsPlan = withoutLoss
	serve(t, place(t), b)
	for _, action := range []string{"enable", "disable", "remove", "update"} {
		code, _, errOut := call("mods", action, "lithium", "--yes", "--backup-first")
		if code != 1 || !strings.Contains(errOut, "--backup-first is not an option of this command") {
			t.Errorf("%s: %d %q", action, code, errOut)
		}
	}
	if len(b.modsApplying) != 0 {
		t.Errorf("applied: %+v", b.modsApplying)
	}
}

// A plan that moves no files needs no backup, and none is asked for.
func TestModsWithoutRestartAsksNoBackup(t *testing.T) {
	b := modding()
	b.modsPlan = func() api.ModsPlan {
		p := withoutLoss()
		p.Restart = false
		return p
	}
	serve(t, place(t), b)
	for _, args := range [][]string{{"mods", "disable", "lithium"}, {"mods", "disable", "lithium", "--no-backup"}} {
		b.modsApplying = nil
		code, out, errOut := typing("y\n", args...)
		if r := b.modsApplying; code != 0 || len(r) != 1 || r[0].Backup == nil || *r[0].Backup ||
			!strings.Contains(out, "No backup is made. [y/N]") || strings.Contains(errOut, "Warning") {
			t.Errorf("%q: %d %q %q %+v", args, code, out, errOut, r)
		}
	}
}

// With no room for the backup but room without it, the refusal says to add --no-backup.
func TestModsSaysItFitsWithoutBackup(t *testing.T) {
	b := modding()
	b.modsPlan = func() api.ModsPlan {
		p := withoutLoss()
		p.Problems = []i18n.Message{msg("backup.no_space", "/srv", i18n.Size(9<<30), i18n.Size(6<<30), i18n.Size(2<<30))}
		p.Free = &api.FreeOffer{IDs: []string{backupID(8)}, Bytes: 3 << 30}
		return p
	}
	serve(t, place(t), b)
	for lang, want := range map[string]string{"en": "Without a backup there is room: add --no-backup\n", "es": "Sin backup hay sitio: añade --no-backup\n"} {
		t.Setenv("LC_ALL", lang)
		code, _, errOut := call("mods", "disable", "lithium", "--yes")
		if code != 1 || len(b.modsApplying) != 0 || !strings.HasSuffix(errOut, want) {
			t.Errorf("%s: %d %q", lang, code, errOut)
		}
	}
	if code, _, errOut := call("mods", "disable", "lithium", "--yes", "--no-backup"); code != 0 || len(b.modsApplying) != 1 {
		t.Errorf("--no-backup: %d %q", code, errOut)
	}
}

// When Minecraft stays stopped after a change, the answer and the status give the commands that
// fix it: disable the culprit, or restore the backup of before.
func TestModsFailureGivesTheCommands(t *testing.T) {
	id := backupID(8)
	blamed := []state.Blamed{{File: "own.jar", Name: "Own", Reason: "crashed", Offer: true}, {File: "lithium.jar", Name: "Lithium", Reason: "crashed"}}
	b := modding()
	b.modsPlan = withoutLoss
	b.status = func() api.Status {
		return api.Status{Phase: "stopped", Blamed: blamed}
	}
	b.applyMods = func(api.ApplyModsRequest, func(api.Progress)) error {
		return &api.Error{Code: 409, Msgs: []i18n.Message{msg("mods.blamed_failed", "Own failed as it started"), msg("mods.backup_made", id)}}
	}
	serve(t, place(t), b)
	code, _, errOut := call("mods", "update", "lithium", "--yes")
	if code != 1 || !strings.Contains(errOut, "mcsctl mods disable own.jar") || !strings.Contains(errOut, "mcsctl backup restore "+id) ||
		strings.Contains(errOut, "disable lithium.jar") {
		t.Errorf("%d %q", code, errOut)
	}
	// Java could not be stopped after the failed start: the culprits are the same.
	b.applyMods = func(api.ApplyModsRequest, func(api.Progress)) error {
		return &api.Error{Code: 409, Msgs: []i18n.Message{msg("update.failed", "x"), msg("mods.start_not_stopped", "y")}}
	}
	if code, _, errOut = call("mods", "update", "lithium", "--yes"); code != 1 || !strings.Contains(errOut, "mcsctl mods disable own.jar") {
		t.Errorf("not stopped: %d %q", code, errOut)
	}
	// The status warns once, with the culprits and the backup.
	b.status = func() api.Status {
		down := msg("mods.blamed_failed", i18n.Embed(blamed[0].Message(), msg("mods.backup_made", id)))
		return api.Status{Phase: "stopped", Blamed: blamed, Warnings: []i18n.Message{down}}
	}
	_, out, _ := call("status")
	if !strings.Contains(out, "Disable it with: mcsctl mods disable own.jar") || !strings.Contains(out, "mcsctl backup restore "+id) ||
		strings.Contains(out, "disable lithium.jar") {
		t.Errorf("status: %q", out)
	}
}

// A failed start that blames a mod says it once, with how to disable it and the backup; the
// answer, the list and the status of the demo, in Spanish.
func TestModsFailureSaysTheCulpritOnce(t *testing.T) {
	id := "20261222-154846-KBSIU"
	roto := state.Blamed{File: "roto-1.0.0.jar", Name: "Roto", Reason: "missing", Other: "Fabric Loader", Versions: "version 99 or later", Offer: true}
	failed := msg("mods.blamed_failed", i18n.Embed(roto.Message()))
	b := modding()
	b.modsPlan = withoutLoss
	b.status = func() api.Status {
		return api.Status{Phase: "stopped", Blamed: []state.Blamed{roto}, Warnings: []i18n.Message{
			msg("mods.blamed_failed", i18n.Embed(roto.Message(), msg("mods.backup_made", id))),
		}}
	}
	b.applyMods = func(api.ApplyModsRequest, func(api.Progress)) error {
		return &api.Error{Code: 409, Msgs: []i18n.Message{failed, msg("mods.backup_made", id)}}
	}
	b.modList.LastFailure = &state.Failure{At: madeAt, Reason: []i18n.Message{failed, msg("mods.backup_made", id)}, Blamed: []state.Blamed{roto}}
	serve(t, place(t), b)
	t.Setenv("LC_ALL", "es")
	culprit := `Minecraft no arrancó con los mods nuevos y se queda parado: Roto necesita Fabric Loader; el log pide: "version 99 or later"`
	disable, restore := "Desactívalo con: mcsctl mods disable roto-1.0.0.jar", "mcsctl backup restore "+id
	code, _, errOut := call("mods", "update", "lithium", "--yes")
	want := "Error: " + culprit + "\n" + disable + "\nEl mundo se queda como está; para volver al de antes del cambio: " + restore + "\n"
	if code != 1 || !strings.HasSuffix(errOut, want) || strings.Count(errOut, "Error:") != 1 {
		t.Errorf("apply %d:\n%s", code, errOut)
	}
	_, out, _ := call("mods")
	want = "  " + culprit + "\n    " + disable + "\n  el mundo se queda como está; para volver al de antes del cambio: " + restore + "\n"
	if !strings.Contains(out, want) || strings.Count(out, "Roto necesita") != 1 {
		t.Errorf("mods:\n%s", out)
	}
	_, out, _ = call("status")
	want = "! " + culprit + "; el mundo se queda como está; para volver al de antes del cambio: " + restore + "\n  " + disable + "\n"
	if !strings.Contains(out, want) || strings.Count(out, "Roto necesita") != 1 {
		t.Errorf("status:\n%s", out)
	}
}

// A culprit that cannot be disabled leaves the generic way out: the logs, a fix and a start.
func TestModsFailureWithoutOfferSaysWhatToDo(t *testing.T) {
	b := modding()
	b.modsPlan = withoutLoss
	b.status = func() api.Status {
		return api.Status{Phase: "stopped", Blamed: []state.Blamed{{File: "own.jar", Name: "Own", Reason: "crashed"}}}
	}
	b.applyMods = func(api.ApplyModsRequest, func(api.Progress)) error {
		return &api.Error{Code: 409, Msgs: []i18n.Message{msg("mods.blamed_failed", "Own failed as it started"), msg("mods.backup_made", backupID(1))}}
	}
	serve(t, place(t), b)
	code, _, errOut := call("mods", "update", "lithium", "--yes")
	if code != 1 || !strings.Contains(errOut, "mcsctl logs") || !strings.Contains(errOut, "mcsctl start") || strings.Contains(errOut, "Disable it with") {
		t.Errorf("%d %q", code, errOut)
	}
}

// The end of the log is said one line of it per line, made safe.
func TestModsLogTailIsSaidLineByLine(t *testing.T) {
	b := modding()
	b.modsPlan = withoutLoss
	b.applyMods = func(_ api.ApplyModsRequest, on func(api.Progress)) error {
		on(api.Progress{Warning: msg("update.log_tail", "first\x1b[31m line\nsecond line")})
		return nil
	}
	serve(t, place(t), b)
	_, out, _ := call("mods", "update", "lithium", "--yes")
	if !strings.Contains(out, "! The last lines of the log of Minecraft:\n  first line\n  second line\n") {
		t.Errorf("%q", out)
	}
}

// A jar that could not be read whole says so under its row, in the column of the source.
func TestModsListSaysNotReadWhole(t *testing.T) {
	b := modding()
	b.modList.Installed[2].Partial = true
	serve(t, place(t), b)
	for lang, said := range map[string]string{"en": "not read whole", "es": "no se leyó entero"} {
		t.Setenv("LC_ALL", lang)
		text := i18n.New(lang)
		_, out, _ := call("mods")
		if !strings.Contains(out, said) {
			t.Errorf("%s: %q", lang, out)
		}
		own := row(out, "Own")
		under := strings.Repeat(" ", strings.Index(own, text.T("cli.mods_src_own"))) + text.T("cli.mods_not_whole") + "\n"
		if !strings.Contains(out, own+under) || strings.Count(out, text.T("cli.mods_not_whole")) != 1 {
			t.Errorf("%s: %q", lang, out)
		}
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
		"! Lithium does not work with Own", "! disabled: Needy, which needs Lithium",
		"  update it with: mcsctl mods update lithium.jar",
		"Own: not on Modrinth\n", "Sodium: it has the newest version\n",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in\n%s", w, out)
		}
	}
	t.Setenv("LC_ALL", "es")
	if _, out, _ := call("mods", "check", "lithium"); !strings.Contains(out, "  actualízalo con: mcsctl mods update lithium.jar") {
		t.Errorf("%s", out)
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

func TestModsCompletion(t *testing.T) {
	b := modding()
	b.modList.Installed = append(b.modList.Installed, api.Mod{File: "-dash.jar", Name: "-dash"}, api.Mod{File: "odd\n.jar", Name: "Odd\x1b"},
		api.Mod{File: "a$(id)1.jar", Name: "A b"}, api.Mod{File: "a$(id)2.jar", Name: "A b"})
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
			"mods":         {"enable", "disable", "remove", "update", "check", "versions", "--json"},
			"mods disable": {"NAME", "--yes", "--now", "--no-backup"},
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
			if strings.Contains(out, "--backup-first") || strings.Contains(out, "if a mod that goes") || strings.Contains(out, "si un mod que se va") {
				t.Errorf("%s %s: the backup is not by default:\n%s", lang, args, out)
			}
			for _, gone := range []string{"apply", "discard", "--apply"} {
				if strings.Contains(out, "  "+gone+" ") {
					t.Errorf("%s %s: %q is offered", lang, args, gone)
				}
			}
			for _, line := range strings.Split(out, "\n") {
				if len([]rune(line)) > 80 {
					t.Errorf("%s %s: longer than 80: %q", lang, args, line)
				}
			}
		}
	}
}

func TestShellWord(t *testing.T) {
	for s, want := range map[string]string{
		"sodium-0.6+mc26.3.jar": "sodium-0.6+mc26.3.jar", "azAZ09._+-@:,=/": "azAZ09._+-@:,=/",
		"": "''", "a b": "'a b'", "$(id)": "'$(id)'", "a;b": "'a;b'", "a`b": "'a`b'", "a[b": "'a[b'", "a{b": "'a{b'",
		"ñ": "'ñ'", "-x": "-- -x", "- x": "-- '- x'",
	} {
		if got := shellWord(s); got != want {
			t.Errorf("%q: %s, want %s", s, got, want)
		}
	}
}
