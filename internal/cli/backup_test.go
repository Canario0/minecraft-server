package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

var madeAt = time.Date(2026, 12, 16, 10, 30, 0, 0, time.UTC)

func backupID(n int) string { return fmt.Sprintf("20261201-%06d-AAAAA", 999999-n) }

// typing runs mcsctl for somebody who answers, one line at a time, in a terminal.
func typing(text string, args ...string) (code int, stdout, stderr string) {
	var out, errOut strings.Builder
	a := newApp("9.9", &out, &errOut)
	a.in, a.terminal = iotest.OneByteReader(strings.NewReader(text)), func() bool { return true }
	code = a.run(args)
	return code, out.String(), errOut.String()
}

func TestBackupCreate(t *testing.T) {
	b := &fakeBackend{backup: func(_ api.BackupRequest, on func(api.Progress)) error {
		for _, key := range []string{"daemon.backup.saving", "daemon.backup.copying", "daemon.backup.checking"} {
			on(api.Progress{Step: msg(key)})
		}
		on(api.Progress{Warning: msg("backup.unsteady", "2")})
		on(api.Progress{Step: msg("daemon.backup.done", backupID(0), madeAt.Format(time.RFC3339), i18n.Size(412<<20))})
		return nil
	}}
	serve(t, place(t), b)
	for lang, want := range map[string]string{
		"en": "Saving the world\nCopying the server\nChecking the backup\n! 2 files kept changing while they were copied; the backup may not be coherent for them\nBackup made: " + when(madeAt) + ", 412 MB\n",
		"es": "Guardando el mundo\nCopiando el servidor\nComprobando el backup\n! 2 ficheros cambiaban mientras se copiaban; puede que el backup no sea coherente en ellos\nBackup hecho: " + when(madeAt) + ", 412 MB\n",
	} {
		t.Setenv("LC_ALL", lang)
		b.requests, b.calls = nil, nil
		if code, out, errOut := call("backup", "create"); code != 0 || out != want || errOut != "" {
			t.Errorf("%s: %d %q %q, want %q", lang, code, out, errOut, want)
		}
		if len(b.requests) != 1 || b.requests[0].ID == "" || b.requests[0].Temp || b.requests[0].Now || b.queries != nil {
			t.Errorf("%s: %+v", lang, b.requests)
		}
	}
	b.requests = nil
	if code, _, _ := call("backup", "create", "--temp", "--now"); code != 0 || len(b.requests) != 1 || !b.requests[0].Temp || !b.requests[0].Now {
		t.Errorf("%d %+v", code, b.requests)
	}
}

func TestBackupCreateSaysAnOddDoneStep(t *testing.T) {
	serve(t, place(t), &fakeBackend{backup: func(_ api.BackupRequest, on func(api.Progress)) error {
		on(api.Progress{Step: msg("daemon.backup.done", backupID(0))})
		return nil
	}})
	if code, out, _ := call("backup", "create"); code != 0 || !strings.Contains(out, backupID(0)) {
		t.Errorf("%d %q", code, out)
	}
}

func TestBackupCreateFails(t *testing.T) {
	b := &fakeBackend{err: api.Fail(409, "backup.not_steady")}
	serve(t, place(t), b)
	want := "Error: Minecraft is starting or stopping; make the backup when it has finished\n"
	if code, out, errOut := call("backup", "create"); code != 1 || out != "" || errOut != want {
		t.Errorf("%d %q %q", code, out, errOut)
	}
}

func TestBackupCreateInterrupted(t *testing.T) {
	press, ended := make(chan os.Signal, 1), make(chan struct{})
	var id atomic.Value
	b := &fakeBackend{backup: func(r api.BackupRequest, _ func(api.Progress)) error {
		id.Store(r.ID)
		press <- os.Interrupt
		<-ended
		return api.Fail(409, "daemon.cancelled", "ana")
	}}
	b.cancel = func(got string) error {
		if got != id.Load() {
			t.Errorf("it cancels %q, not %q", got, id.Load())
		}
		close(ended)
		return nil
	}
	serve(t, place(t), b)
	if code, out, _ := interrupting(press, "backup", "create"); code != 130 || out != "Minecraft has been left as it was\n" {
		t.Errorf("%d %q", code, out)
	}
}

func TestBackupCreateInterruptedBeforeTheRequest(t *testing.T) {
	press := make(chan os.Signal, 1)
	press <- os.Interrupt
	b := &fakeBackend{}
	serve(t, place(t), b)
	if code, out, _ := interrupting(press, "backup", "create"); code != 130 || out != "Minecraft has been left as it was\n" || b.requests != nil {
		t.Errorf("%d %q %v", code, out, b.requests)
	}
}

// listing is a service with n backups, newest first; every third one is permanent.
func listing(n int) *fakeBackend {
	items := make([]backup.Info, n)
	for i := range items {
		items[i] = backup.Info{ID: backupID(i), Created: madeAt.Add(-time.Duration(i) * time.Hour), Kind: backup.Automatic, Size: 10 << 20, GameVersion: "26.3"}
		if i%3 == 0 {
			items[i].Kind, items[i].Permanent = backup.Manual, true
		}
	}
	items[1].Unsteady = []string{"world/x"}
	return &fakeBackend{backups: func(q backup.Query) (api.BackupList, error) {
		from := 0
		if q.Before != "" {
			from = slices.IndexFunc(items, func(i backup.Info) bool { return i.ID == q.Before }) + 1
		}
		to := min(from+q.Limit, n)
		return api.BackupList{
			Page: backup.Page{Items: items[from:to], More: to < n, Totals: backup.Totals{
				Temporary: backup.Group{Count: 80, Bytes: 1288490189}, Permanent: backup.Group{Count: 40, Bytes: 778 << 20},
			}},
			Every: 12 * time.Hour, Keep: 3, Next: time.Now().Add(19*time.Hour + 10*time.Second),
		}, nil
	}}
}

func TestBackupList(t *testing.T) {
	b := listing(120)
	serve(t, place(t), b)
	pages := func() []backup.Query {
		q := b.queries
		b.queries = nil
		return q
	}
	want := []backup.Query{{Limit: 50}, {Before: backupID(49), Limit: 50}, {Before: backupID(99), Limit: 50}}
	for lang, w := range map[string][]string{
		"en": {"Temporary · deleted by themselves · 1.2 GB\n", "Permanent · only you delete them · 778 MB\n", "Every 12 h · 3 temporary kept · next in 19 h\n"},
		"es": {"Temporales · se borran solos · 1,2 GB\n", "Permanentes · solo los borras tú · 778 MB\n", "Cada 12 h · se guardan 3 temporales · próximo en 19 h\n"},
	} {
		t.Setenv("LC_ALL", lang)
		code, out, errOut := call("backup", "list")
		if q := pages(); code != 0 || errOut != "" || !slices.Equal(q, want) {
			t.Errorf("%s: %d %q, queries %v", lang, code, errOut, q)
		}
		for _, s := range w {
			if !strings.Contains(out, s) {
				t.Errorf("%s: no %q in\n%s", lang, s, out)
			}
		}
		if !strings.HasSuffix(out, w[2]) || strings.Count(out, backupID(0)) != 1 || strings.Count(out, "AAAAA") != 120 {
			t.Errorf("%s:\n%s", lang, out)
		}
		for _, s := range w[:2] {
			if strings.Count(out, s) != 1 {
				t.Errorf("%s: %q is not once in\n%s", lang, s, out)
			}
		}
	}
	t.Setenv("LC_ALL", "en")
	_, out, _ := call("backup", "list")
	rows := map[string][]string{}
	for line := range strings.Lines(out) {
		if f := strings.Fields(line); len(f) > 0 && strings.HasSuffix(f[0], "AAAAA") {
			rows[f[0]] = f[1:]
		}
	}
	if got, w := rows[backupID(0)], strings.Fields(when(madeAt)+" manual 10 MB 26.3 ✓"); !slices.Equal(got, w) {
		t.Errorf("row %q, want %q", got, w)
	}
	if got, w := rows[backupID(1)], strings.Fields(when(madeAt.Add(-time.Hour))+" automatic 10 MB 26.3 ✓ !"); !slices.Equal(got, w) {
		t.Errorf("row %q, want %q", got, w)
	}
}

func TestBackupListAsksForTheNextPage(t *testing.T) {
	b := listing(120)
	serve(t, place(t), b)
	code, out, _ := typing("y\nn\n", "backup", "list")
	if code != 0 || len(b.queries) != 2 || strings.Count(out, "AAAAA") != 100 || !strings.Contains(out, "Every 12 h") {
		t.Errorf("%d, %d queries\n%s", code, len(b.queries), out)
	}
	if strings.Count(out, "[y/N]") != 2 {
		t.Errorf("it asks twice:\n%s", out)
	}
}

func TestBackupListJSON(t *testing.T) {
	b := listing(120)
	serve(t, place(t), b)
	code, out, errOut := call("backup", "list", "--json")
	if code != 0 || errOut != "" || len(b.queries) != 3 {
		t.Fatalf("%d %q, %d queries", code, errOut, len(b.queries))
	}
	sc := bufio.NewScanner(strings.NewReader(out))
	n := 0
	for sc.Scan() {
		var i backup.Info
		if err := json.Unmarshal(sc.Bytes(), &i); err != nil || i.ID != backupID(n) {
			t.Fatalf("line %d: %q %v", n, sc.Text(), err)
		}
		n++
	}
	if n != 120 {
		t.Errorf("%d lines", n)
	}
}

func TestBackupListWithoutBackups(t *testing.T) {
	serve(t, place(t), &fakeBackend{backups: func(backup.Query) (api.BackupList, error) {
		return api.BackupList{Problem: []i18n.Message{msg("backup.not_steady")}}, nil
	}})
	want := "! Minecraft is starting or stopping; make the backup when it has finished\nNo backups yet.\nAutomatic backups are off\n"
	if code, out, _ := call("backup", "list"); code != 0 || out != want {
		t.Errorf("%d %q", code, out)
	}
}

func TestKeepAndDelete(t *testing.T) {
	id := backupID(7)
	b := &fakeBackend{kept: backup.Info{ID: id, Created: madeAt, Permanent: true}}
	serve(t, place(t), b)
	if code, out, _ := call("backup", "keep", id); code != 0 || out != "The backup of "+when(madeAt)+" is permanent now\n" || !slices.Equal(b.calls, []string{"keep " + id}) {
		t.Errorf("keep: %d %q %v", code, out, b.calls)
	}
	for name, tt := range map[string]struct {
		run    func(...string) (int, string, string)
		args   []string
		code   int
		called bool
		err    string
	}{
		"no terminal":  {call, []string{id}, 1, false, "--yes"},
		"yes":          {call, []string{id, "--yes"}, 0, true, ""},
		"agreed":       {typing2("y\n"), []string{id}, 0, true, ""},
		"refused":      {typing2("\n"), []string{id}, 1, false, "Nothing was deleted"},
		"bad ID":       {call, []string{"../x", "--yes"}, 1, false, "../x is not the ID of a backup"},
		"no ID":        {call, nil, 1, false, "give the ID of one backup"},
		"not there":    {call, []string{id, "--yes"}, 1, true, "there is no backup " + id},
		"two of them":  {call, []string{id, id}, 1, false, "give the ID of one backup"},
		"unknown flag": {call, []string{id, "--now"}, 1, false, "--now"},
	} {
		b.calls, b.err = nil, nil
		if name == "not there" {
			b.err = api.Fail(404, "backup.not_found", id)
		}
		code, out, errOut := tt.run(append([]string{"backup", "delete"}, tt.args...)...)
		if code != tt.code || slices.Contains(b.calls, "delete "+id) != tt.called || !strings.Contains(errOut, tt.err) || (tt.code == 0 && !strings.Contains(out, id)) {
			t.Errorf("%s: %d %q %q %v", name, code, out, errOut, b.calls)
		}
	}
	b.err = nil
	if code, out, _ := typing("y\n", "backup", "delete", id); code != 0 || !strings.Contains(out, "Delete the backup of ") {
		t.Errorf("%d %q", code, out)
	}
}

func typing2(text string) func(...string) (int, string, string) {
	return func(args ...string) (int, string, string) { return typing(text, args...) }
}

func TestBackupHelp(t *testing.T) {
	place(t)
	for _, lang := range []string{"en", "es"} {
		t.Setenv("LC_ALL", lang)
		for args, words := range map[string][]string{
			"backup":         {"create", "list", "keep", "delete", "restore", "free"},
			"backup restore": {"--confirm", "--yes", "--now", "--backup-first"},
			"backup free":    {"--yes", "--restore", "--delete-server", "--backup", "--update", "--upgrade", "--backup-first"},
			"upgrade":        {"--check", "--list", "--confirm", "--unstable", "--now"},
			"delete-server":  {"--confirm", "--now"},
			"backup create":  {"--temp", "--now"},
			"backup list":    {"--json"},
			"backup delete":  {"--yes"},
			"backup keep":    {"ID"},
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
		}
	}
}

// restorable is a service whose plan is for restoring the backup of madeAt.
func restorable(confirm string) *fakeBackend {
	id := backupID(3)
	return &fakeBackend{restorePlan: api.RestorePlan{
		Backup:  backup.Info{ID: id, Created: madeAt, Kind: backup.Manual, GameVersion: "26.2", Size: 412 << 20},
		Confirm: confirm, Players: &api.Players{Online: 2, Max: 20}, Current: &api.Found{GameVersion: "26.2"}, BackupFirst: &api.BackupPlan{},
	}}
}

func TestRestoreSameVersion(t *testing.T) {
	id := backupID(3)
	b := restorable("")
	serve(t, place(t), b)
	code, out, errOut := typing("y\n", "backup", "restore", id)
	if code != 0 || errOut != "" || len(b.restores) != 1 || b.restores[0].Backup != id || b.restores[0].Confirm != "" || b.restores[0].ID == "" {
		t.Fatalf("%d %q %q %+v", code, out, errOut, b.restores)
	}
	if b.restores[0].BackupFirst {
		t.Errorf("a backup that nobody asked for: %+v", b.restores)
	}
	for _, w := range []string{"Restore the backup of " + when(madeAt), "What there is now is lost once the restored server starts", "--backup-first", "2 players"} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in %q", w, out)
		}
	}
	b.restores = nil
	for name, tt := range map[string]struct {
		run  func(...string) (int, string, string)
		args []string
		code int
		want int
		err  string
	}{
		"no terminal": {call, []string{id}, 1, 0, "--yes"},
		"yes":         {call, []string{id, "--yes", "--now"}, 0, 1, ""},
		"refused":     {typing2("\n"), []string{id}, 1, 0, "Nothing was restored"},
		"bad ID":      {call, []string{"x/y", "--yes"}, 1, 0, "x/y is not the ID of a backup"},
	} {
		b.restores = nil
		code, _, errOut := tt.run(append([]string{"backup", "restore"}, tt.args...)...)
		if code != tt.code || len(b.restores) != tt.want || !strings.Contains(errOut, tt.err) {
			t.Errorf("%s: %d %q %v", name, code, errOut, b.restores)
		}
	}
	t.Setenv("LC_ALL", "es")
	if _, out, _ := typing("s\n", "backup", "restore", id); !strings.Contains(out, "¿Restaurar el backup del "+when(madeAt)) {
		t.Errorf("%q", out)
	}
}

func TestRestoreOtherVersion(t *testing.T) {
	id := backupID(3)
	b := restorable("26.2")
	serve(t, place(t), b)
	for name, tt := range map[string]struct {
		run  func(...string) (int, string, string)
		args []string
		want string // the confirm sent; "-" is none
		err  string
	}{
		"yes alone":      {call, []string{"--yes"}, "-", "--confirm 26.2"},
		"yes in a tty":   {typing2("\n"), []string{"--yes"}, "-", "26.2"},
		"another":        {call, []string{"--confirm", "26.3"}, "-", "--confirm 26.2"},
		"typed":          {typing2("26.2\n"), nil, "26.2", ""},
		"typed wrong":    {typing2("26.3\n"), nil, "-", "--confirm 26.2"},
		"typed nothing":  {typing2("\n"), nil, "-", "--confirm 26.2"},
		"given":          {call, []string{"--confirm", "26.2"}, "26.2", ""},
		"given with yes": {call, []string{"--confirm", "26.2", "--yes", "--now"}, "26.2", ""},
	} {
		b.restores = nil
		code, out, errOut := tt.run(append([]string{"backup", "restore", id}, tt.args...)...)
		got := "-"
		if len(b.restores) == 1 {
			got = b.restores[0].Confirm
		}
		if got != tt.want || (tt.err == "") != (code == 0) || !strings.Contains(errOut, tt.err) {
			t.Errorf("%s: %d %q %q %+v", name, code, out, errOut, b.restores)
		}
	}
	if _, out, _ := typing("26.2\n", "backup", "restore", id); !strings.Contains(out, "26.2") {
		t.Errorf("%q", out)
	}
}

func TestRestoreWithoutAServerAsksShortly(t *testing.T) {
	b := restorable("")
	b.restorePlan.Current, b.restorePlan.BackupFirst = nil, nil
	serve(t, place(t), b)
	_, out, _ := typing("y\n", "backup", "restore", backupID(3))
	if len(b.restores) != 1 || !strings.Contains(out, "Restore the backup of "+when(madeAt)+"? [y/N]") || strings.Contains(out, "is lost") {
		t.Errorf("%q %v", out, b.restores)
	}
}

func TestRestoreProgress(t *testing.T) {
	id := backupID(3)
	b := restorable("")
	b.restore = func(_ api.RestoreRequest, on func(api.Progress)) error {
		on(api.Progress{Step: msg("daemon.restore.stopping")})
		on(api.Progress{Warning: msg("backup.unsteady", "1")})
		on(api.Progress{Step: msg("daemon.restore.done", id)})
		return nil
	}
	serve(t, place(t), b)
	code, out, _ := call("backup", "restore", id, "--yes")
	if code != 0 || !strings.HasPrefix(out, "What there is now is lost once the restored server starts, and no backup of it is made; --backup-first makes one\nStopping Minecraft\n! 1 file") || !strings.HasSuffix(out, "Backup "+id+" restored\n") {
		t.Errorf("%d %q", code, out)
	}
}

func TestRestoreBlockedSaysHowToFree(t *testing.T) {
	id := backupID(3)
	free := &api.FreeOffer{IDs: []string{backupID(8)}, Bytes: 3 << 30}
	full := msg("backup.no_space_restore", "/srv", "9 GB", "1 GB", "2 GB")
	for name, tt := range map[string]struct {
		plan  bool
		free  *api.FreeOffer
		hint  bool
		calls int
	}{
		"plan with an offer": {true, free, true, 0},
		"plan without":       {true, nil, false, 0},
		"request":            {false, free, true, 1},
	} {
		b := restorable("")
		if tt.plan {
			b.restorePlan.Problems, b.restorePlan.Free = []i18n.Message{full}, tt.free
		} else {
			b.restore = func(api.RestoreRequest, func(api.Progress)) error {
				return &api.Error{Code: 409, Msgs: []i18n.Message{full}, Free: tt.free}
			}
		}
		serve(t, place(t), b)
		code, out, errOut := call("backup", "restore", id, "--yes")
		hint := "You can free 3 GB with: mcsctl backup free --restore " + id
		if code != 1 || tt.plan && out != "" || len(b.restores) != tt.calls || !strings.HasPrefix(errOut, "Error: there is not enough room in /srv") || strings.Contains(errOut, hint) != tt.hint {
			t.Errorf("%s: %d %q %q %v", name, code, out, errOut, b.restores)
		}
		if tt.hint && !strings.HasSuffix(errOut, hint+"\n") {
			t.Errorf("%s: %q", name, errOut)
		}
	}
	b := restorable("")
	b.restorePlan.Problems, b.restorePlan.Free = []i18n.Message{full}, free
	serve(t, place(t), b)
	t.Setenv("LC_ALL", "es")
	if _, _, errOut := call("backup", "restore", id, "--yes"); !strings.Contains(errOut, "Puedes liberar 3 GB con: mcsctl backup free --restore "+id) {
		t.Errorf("%q", errOut)
	}
}

// The backup before is made only if it is asked for, and then it can be refused.
func TestRestoreBackupFirst(t *testing.T) {
	id := backupID(3)
	for _, confirm := range []string{"", "26.2"} {
		b := restorable(confirm)
		serve(t, place(t), b)
		code, out, errOut := call("backup", "restore", id, "--yes", "--confirm", "26.2", "--backup-first")
		if code != 0 || len(b.restores) != 1 || !b.restores[0].BackupFirst || strings.Contains(out, "is lost") {
			t.Errorf("%d %q %q %+v", code, out, errOut, b.restores)
		}
		code, out, _ = call("backup", "restore", id, "--yes", "--confirm", "26.2")
		if code != 0 || len(b.restores) != 2 || b.restores[1].BackupFirst || !strings.Contains(out, "What there is now is lost") {
			t.Errorf("without it: %d %q %+v", code, out, b.restores)
		}
	}
	b := restorable("")
	serve(t, place(t), b)
	if _, out, _ := typing("y\n", "backup", "restore", id, "--backup-first"); !strings.Contains(out, "a backup of how it is now is made first. [y/N]") {
		t.Errorf("%q", out)
	}

	full := msg("backup.no_space", "/b", "9 GB", "1 GB", "2 GB")
	offer := &api.FreeOffer{IDs: []string{backupID(4)}, Bytes: 3 << 30}
	b = listing(5)
	b.restorePlan = restorable("").restorePlan
	b.restorePlan.BackupFirst = &api.BackupPlan{Problems: []i18n.Message{full}, Free: offer}
	serve(t, place(t), b)
	code, _, errOut := call("backup", "restore", id, "--yes", "--backup-first")
	if hint := "mcsctl backup free --restore " + id + " --backup-first\n"; code != 1 || len(b.restores) != 0 || !strings.Contains(errOut, "not enough room in /b") || !strings.HasSuffix(errOut, hint) {
		t.Errorf("%d %q %+v", code, errOut, b.restores)
	}
	if code, _, errOut := call("backup", "restore", id, "--yes"); code != 0 || len(b.restores) != 1 {
		t.Errorf("without it: %d %q", code, errOut)
	}
	if code, out, _ := call("backup", "free", "--yes", "--restore", id); code != 0 || out != "There are no old temporary backups to delete\n" || b.freed != nil {
		t.Errorf("without it: %d %q %v", code, out, b.freed)
	}
	if code, _, errOut := call("backup", "free", "--yes", "--restore", id, "--backup-first"); code != 0 || len(b.freed) != 1 || !slices.Equal(b.freed[0], offer.IDs) || !slices.Equal(b.protected[0], []string{id}) {
		t.Errorf("%d %q %v %v", code, errOut, b.freed, b.protected)
	}
	b.freed = nil
	if code, _, errOut := call("backup", "free", "--yes", "--backup-first"); code != 1 || !strings.Contains(errOut, "--backup-first goes only with --restore") || b.freed != nil {
		t.Errorf("alone: %d %q %v", code, errOut, b.freed)
	}
}

// What no backup has is said with its folder whatever is asked, and by both commands.
func TestWhatNoBackupHasIsSaid(t *testing.T) {
	id := backupID(3)
	b := restorable("26.2")
	b.deletePlan = deletable().deletePlan
	unsaved := []api.SetAside{{Dir: "/srv/.mcsctl/restore-A-old", At: madeAt}, {Dir: "/srv/.mcsctl/restore-B-old"}}
	b.restorePlan.Unsaved, b.deletePlan.Unsaved = unsaved, unsaved
	up, _ := upgrading()
	b.status = up.status
	b.updatePlan = func(hotfix, disable bool) api.ChangePlan {
		p := planning(easyAuth).updatePlan(hotfix, disable)
		p.Unsaved = unsaved
		return p
	}
	b.upgradePlan = func(version string, unstable bool) api.ChangePlan {
		p := up.upgradePlan(version, unstable)
		p.Unsaved = unsaved
		return p
	}
	serve(t, place(t), b)
	for lang, header := range map[string]string{
		"en": "This also deletes for good what earlier restores set aside. No backup has it, not even one made now:\n",
		"es": "Esto también borra para siempre lo que apartaron restauraciones anteriores. Ningún backup lo tiene, ni siquiera uno hecho ahora:\n",
	} {
		t.Setenv("LC_ALL", lang)
		want := header + "  /srv/.mcsctl/restore-A-old (" + when(madeAt) + ")\n  /srv/.mcsctl/restore-B-old\n"
		restore := []string{"backup", "restore", id, "--yes", "--confirm", "26.2"}
		for _, args := range [][]string{restore, append(slices.Clone(restore), "--backup-first"), {"delete-server", "--confirm", "confirm"},
			{"updates", "apply", "--yes"}, {"updates", "apply", "--yes", "--disable-missing"}, {"upgrade", "26.3", "--confirm", "26.3"}} {
			if code, out, errOut := call(args...); code != 0 || strings.Count(out, want) != 1 {
				t.Errorf("%v: %d %q %q", args, code, out, errOut)
			}
		}
	}
	t.Setenv("LC_ALL", "en")
	for _, tt := range []struct {
		typed         string
		args          []string
		before, after string // of what is said
	}{
		{"confirm\n", []string{"delete-server"}, "This deletes the server in", "To delete it"},
		{"w\n", []string{"updates", "apply"}, "Lithium", "wait for them (w)"},
		{"26.3\n", []string{"upgrade", "26.3"}, "game 26.2 → 26.3", "type its version"},
	} {
		code, out, _ := typing(tt.typed, tt.args...)
		at := strings.Index(out, "This also deletes for good")
		if before, after := strings.Index(out, tt.before), strings.Index(out, tt.after); code != 0 || before < 0 || at < before || after < at {
			t.Errorf("%v: %d %q", tt.args, code, out)
		}
	}
}

func TestRestoreInterrupted(t *testing.T) {
	id := backupID(3)
	press, ended := make(chan os.Signal, 1), make(chan struct{})
	var got atomic.Value
	b := restorable("")
	b.restore = func(r api.RestoreRequest, _ func(api.Progress)) error {
		got.Store(r.ID)
		press <- os.Interrupt
		<-ended
		return api.Fail(409, "daemon.cancelled", "ana")
	}
	b.cancel = func(id string) error {
		if id != got.Load() {
			t.Errorf("it cancels %q, not %q", id, got.Load())
		}
		close(ended)
		return nil
	}
	serve(t, place(t), b)
	if code, out, _ := interrupting(press, "backup", "restore", id, "--yes"); code != 130 || !strings.HasSuffix(out, "Minecraft has been left as it was\n") {
		t.Errorf("%d %q", code, out)
	}
	press <- os.Interrupt
	b.restores = nil
	if code, out, _ := interrupting(press, "backup", "restore", id, "--yes"); code != 130 || !strings.HasSuffix(out, "Minecraft has been left as it was\n") || b.restores != nil {
		t.Errorf("before: %d %q %v", code, out, b.restores)
	}
}

// offering is a service with 5 backups whose oldest two are offered to be deleted.
func offering() *fakeBackend {
	b := listing(5)
	list := b.backups
	b.backups = func(q backup.Query) (api.BackupList, error) {
		l, err := list(q)
		if q.Before == "" {
			l.Free = &api.FreeOffer{IDs: []string{backupID(4), backupID(2)}, Bytes: 20 << 20}
		}
		return l, err
	}
	return b
}

func TestBackupFree(t *testing.T) {
	b := offering()
	serve(t, place(t), b)
	if code, out, errOut := call("backup", "free"); code != 1 || out != "" || !strings.Contains(errOut, "--yes") || b.queries != nil || b.freed != nil {
		t.Errorf("no terminal: %d %q %q %v", code, out, errOut, b.freed)
	}
	code, out, errOut := call("backup", "free", "--yes")
	want := []string{backupID(4), backupID(2)}
	if code != 0 || errOut != "" || !slices.Equal(b.freed[0], want) || !strings.Contains(out, "These go, and 20 MB are freed:") || !strings.Contains(out, "Old backups deleted: 20 MB freed") {
		t.Fatalf("%d %q %q %v", code, out, errOut, b.freed)
	}
	if a, z := strings.Index(out, want[0]), strings.Index(out, want[1]); a < 0 || z < a || strings.Contains(out, backupID(3)) || !strings.Contains(out, "automatic") {
		t.Errorf("rows: %q", out)
	}
	for _, q := range b.queries {
		if q.Limit != backup.MaxPage {
			t.Errorf("%+v", q)
		}
	}
	b.freed = nil
	if code, out, _ := typing("y\n", "backup", "free"); code != 0 || len(b.freed) != 1 || !strings.Contains(out, "Delete them?") {
		t.Errorf("asked: %d %q %v", code, out, b.freed)
	}
	b.freed = nil
	if code, _, errOut := typing("\n", "backup", "free"); code != 1 || b.freed != nil || !strings.Contains(errOut, "Nothing was deleted") {
		t.Errorf("refused: %d %q %v", code, errOut, b.freed)
	}
}

// The hint of a blocked action names the option of backup free that asks its own plan.
func TestBackupFreeForTheBlockedAction(t *testing.T) {
	full := msg("backup.no_space", "/b", "9 GB", "1 GB", "2 GB")
	offer := &api.FreeOffer{IDs: []string{backupID(4), backupID(2)}, Bytes: 20 << 20}
	b := listing(5)
	b.backup = func(api.BackupRequest, func(api.Progress)) error {
		return &api.Error{Code: 409, Msgs: []i18n.Message{full}, Free: offer}
	}
	serve(t, place(t), b)
	if code, _, errOut := call("backup", "create", "--now"); code != 1 || !strings.HasSuffix(errOut, "You can free 20 MB with: mcsctl backup free --backup\n") {
		t.Errorf("%d %q", code, errOut)
	}
	id := backupID(1)
	for _, tt := range []struct {
		args          []string
		plan, protect string
	}{
		{[]string{"--restore", id}, "restore plan " + id, id},
		{[]string{"--delete-server"}, "delete plan", ""},
		{[]string{"--backup"}, "backup plan", ""},
	} {
		b.backupPlan.Free, b.restorePlan.Free, b.deletePlan.Free = nil, nil, nil
		b.calls, b.freed, b.protected = nil, nil, nil
		code, out, _ := call(append([]string{"backup", "free", "--yes"}, tt.args...)...)
		if code != 0 || out != "There are no old temporary backups to delete\n" || b.freed != nil || !slices.Contains(b.calls, tt.plan) {
			t.Errorf("%v without an offer: %d %q %q", tt.args, code, out, b.calls)
		}
		b.backupPlan.Free, b.restorePlan.Free, b.deletePlan.Free = offer, offer, offer
		code, out, errOut := call(append([]string{"backup", "free", "--yes"}, tt.args...)...)
		if code != 0 || len(b.freed) != 1 || !slices.Equal(b.freed[0], offer.IDs) || strings.Join(b.protected[0], "") != tt.protect ||
			!strings.Contains(out, backupID(4)) || !strings.Contains(out, "Old backups deleted: 20 MB freed") {
			t.Errorf("%v: %d %q %q %v %v", tt.args, code, out, errOut, b.freed, b.protected)
		}
	}
	if code, _, errOut := call("backup", "free", "--yes", "--backup", "--delete-server"); code != 1 || !strings.Contains(errOut, "only one of") {
		t.Errorf("%d %q", code, errOut)
	}
	if code, _, errOut := call("backup", "free", "--yes", "--restore", "x/y"); code != 1 || !strings.Contains(errOut, "x/y") {
		t.Errorf("%d %q", code, errOut)
	}
}

func TestBackupFreeHasNothingToFree(t *testing.T) {
	b := listing(5)
	serve(t, place(t), b)
	if code, out, _ := call("backup", "free", "--yes"); code != 0 || out != "There are no old temporary backups to delete\n" || b.freed != nil || b.requests != nil {
		t.Errorf("%d %q %v", code, out, b.freed)
	}
}

func TestBackupFreeChanged(t *testing.T) {
	b := offering()
	b.err = api.ErrFreeChanged
	serve(t, place(t), b)
	if code, _, errOut := call("backup", "free", "--yes"); code != 1 || !strings.Contains(errOut, "not the ones that were offered") {
		t.Errorf("%d %q", code, errOut)
	}
}

func TestDeleteBackupShowsWhatGoes(t *testing.T) {
	id := backupID(3)
	b := &fakeBackend{info: backup.Info{ID: id, Created: madeAt, Kind: backup.Manual, Size: 412 << 20}}
	serve(t, place(t), b)
	code, out, _ := typing("y\n", "backup", "delete", id)
	if code != 0 || !strings.Contains(out, "Delete the backup of "+when(madeAt)+" (manual, 412 MB)? It cannot be undone.") {
		t.Errorf("%d %q", code, out)
	}
	if b.calls[0] != "info "+id || !slices.Contains(b.calls, "delete "+id) {
		t.Errorf("%v", b.calls)
	}
}

func TestBackupFreeForAChange(t *testing.T) {
	offer := &api.FreeOffer{IDs: []string{backupID(4), backupID(2)}, Bytes: 20 << 20}
	b := listing(5)
	b.updatePlan = func(bool, bool) api.ChangePlan { return api.ChangePlan{Free: offer} }
	b.upgradePlan = func(string, bool) api.ChangePlan { return api.ChangePlan{Free: offer} }
	serve(t, place(t), b)
	want := []string{backupID(4), backupID(2)}
	for _, args := range [][]string{{"backup", "free", "--update", "--yes"}, {"backup", "free", "--upgrade", "26.2", "--yes"}} {
		b.freed = nil
		code, out, errOut := call(args...)
		if code != 0 || len(b.freed) != 1 || !slices.Equal(b.freed[0], want) || !strings.Contains(out, "20 MB freed") {
			t.Errorf("%v: %d %q %q %v", args, code, out, errOut, b.freed)
		}
	}
	if code, _, errOut := call("backup", "free", "--update", "--backup", "--yes"); code != 1 || !strings.Contains(errOut, "only one") {
		t.Errorf("two: %d %q", code, errOut)
	}
}
