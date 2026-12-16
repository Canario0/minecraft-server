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
			Every: 12 * time.Hour, KeepAutomatic: 3, Next: time.Now().Add(19*time.Hour + 10*time.Second),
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
		"en": {"Temporary · deleted by themselves · 1.2 GB\n", "Permanent · only you delete them · 778 MB\n", "Every 12 h · 3 automatic kept · next in 19 h\n"},
		"es": {"Temporales · se borran solos · 1,2 GB\n", "Permanentes · solo los borras tú · 778 MB\n", "Cada 12 h · se guardan 3 automáticos · próximo en 19 h\n"},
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
		if code != tt.code || (b.calls != nil) != tt.called || !strings.Contains(errOut, tt.err) || (tt.code == 0 && !strings.Contains(out, id)) {
			t.Errorf("%s: %d %q %q %v", name, code, out, errOut, b.calls)
		}
	}
	b.err = nil
	if code, out, _ := typing("y\n", "backup", "delete", id); code != 0 || !strings.Contains(out, "Delete the backup "+id+"? It cannot be undone.") {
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
			"backup":        {"create", "list", "keep", "delete"},
			"backup create": {"--temp", "--now"},
			"backup list":   {"--json"},
			"backup delete": {"--yes"},
			"backup keep":   {"ID"},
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
