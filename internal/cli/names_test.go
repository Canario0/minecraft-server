// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

func TestBackupRename(t *testing.T) {
	id := backupID(7)
	b := &fakeBackend{kept: backup.Info{ID: id, Created: madeAt, Kind: backup.Automatic}}
	serve(t, place(t), b)
	at := when(madeAt)
	for lang, w := range map[string][3]string{
		"en": {"Backup " + at + ": it is now called Antes de la boda\n", "It is temporary: it can still be deleted by itself\n", "Backup " + at + ": it has no name now\n"},
		"es": {"Backup " + at + ": ahora se llama Antes de la boda\n", "Es temporal: aún se puede borrar solo\n", "Backup " + at + ": ya no tiene nombre\n"},
	} {
		t.Setenv("LC_ALL", lang)
		b.kept.Permanent, b.calls = false, nil
		if code, out, errOut := call("backup", "rename", id, "Antes de la boda"); code != 0 || out != w[0]+w[1] || errOut != "" {
			t.Errorf("%s: %d %q %q", lang, code, out, errOut)
		}
		b.kept.Permanent = true
		if code, out, _ := call("backup", "rename", id, "Antes", "de", "la", "boda"); code != 0 || out != w[0] {
			t.Errorf("%s: %d %q", lang, code, out)
		}
		if code, out, _ := call("backup", "rename", id, "--clear"); code != 0 || out != w[2] {
			t.Errorf("%s: %d %q", lang, code, out)
		}
		if want := []string{"rename " + id + " Antes de la boda", "rename " + id + " Antes de la boda", "rename " + id + " "}; !slices.Equal(b.calls, want) {
			t.Errorf("%s: %q", lang, b.calls)
		}
	}
	t.Setenv("LC_ALL", "en")
	b.calls = nil
	for _, args := range [][]string{nil, {id}, {id, ""}, {id, "  "}, {id, "x", "--clear"}, {"--clear"}} {
		if code, _, errOut := call(append([]string{"backup", "rename"}, args...)...); code != 1 || !strings.Contains(errOut, "--clear") {
			t.Errorf("%q: %d %q", args, code, errOut)
		}
	}
	if len(b.calls) != 0 {
		t.Errorf("asked: %q", b.calls)
	}
}

func TestBackupCreateWithAName(t *testing.T) {
	b := &fakeBackend{info: backup.Info{Name: "Antes de la boda"}, backup: func(_ api.BackupRequest, on func(api.Progress)) error {
		on(api.Progress{Step: msg("daemon.backup.done", backupID(0), madeAt.Format(time.RFC3339), i18n.Size(412<<20))})
		return nil
	}}
	serve(t, place(t), b)
	made := "Backup made: Antes de la boda · " + when(madeAt) + ", 412 MB\n"
	if code, out, errOut := call("backup", "create", "--name", " Antes  de la boda"); code != 0 || out != made || errOut != "" || b.requests[0].Name != "Antes de la boda" {
		t.Errorf("%d %q %q %+v", code, out, errOut, b.requests)
	}
	if _, out, _ := call("backup", "create", "--temp", "--name", "Antes de la boda"); out != made+"It is temporary: it can still be deleted by itself\n" {
		t.Errorf("temporary: %q", out)
	}
	b.info.Name = "" // a service that does not know about names
	if code, out, _ := call("backup", "create", "--name", "x"); code != 0 || !strings.Contains(out, "! the backup has no name") || !strings.Contains(out, "Backup made: "+when(madeAt)) {
		t.Errorf("an older service: %d %q", code, out)
	}
	b.requests = nil
	for _, bad := range []string{"", " ", "a\nb", "\x1b[31mred", strings.Repeat("x", 61)} {
		if code, out, errOut := call("backup", "create", "--name", bad); code != 1 || out != "" || !strings.Contains(errOut, "1 to 60 characters") || b.requests != nil {
			t.Errorf("%q: %d %q %q %v", bad, code, out, errOut, b.requests)
		}
	}
}

// Whatever says the date of a backup says its name too.
func TestNamesAreSaid(t *testing.T) {
	id := backupID(3)
	named := "Antes de la boda · " + when(madeAt)
	b := restorable("")
	b.restorePlan.Backup.Name = "Antes de la boda"
	b.info, b.kept = b.restorePlan.Backup, b.restorePlan.Backup
	serve(t, place(t), b)
	for _, lang := range []string{"en", "es"} {
		t.Setenv("LC_ALL", lang)
		for _, args := range [][]string{{"delete"}, {"restore"}, {"restore", "--backup-first"}, {"keep"}} {
			code, out, errOut := typing("n\n", slices.Concat([]string{"backup", args[0], id}, args[1:])...)
			refused := args[0] == "keep" || code == 1 && errOut != "" && !strings.Contains(errOut, "Error") // a no is no error
			if !strings.Contains(out, named) || !refused {
				t.Errorf("%s %q: %q %q", lang, args, out, errOut)
			}
		}
		b.restorePlan.Confirm = "26.2"
		if _, out, _ := typing("n\n", "backup", "restore", id); !strings.Contains(out, named) {
			t.Errorf("%s, another version: %q", lang, out)
		}
		b.restorePlan.Confirm = ""
	}
}

func TestNamesInTheList(t *testing.T) {
	items := []backup.Info{
		{ID: backupID(0), Created: madeAt, Kind: backup.Manual, Name: "Antes de la boda", Size: 1 << 20, GameVersion: "26.3"},
		{ID: backupID(1), Created: madeAt, Kind: backup.Manual, Name: "世界の城 🏰", Size: 1 << 20, GameVersion: "26.3"},
		{ID: backupID(2), Created: madeAt, Kind: backup.Automatic, Size: 1 << 20, GameVersion: "26.3"},
		{ID: backupID(3), Created: madeAt, Kind: backup.Automatic, Name: "\x1b[31mred", Size: 1 << 20, GameVersion: "26.3"},
	}
	offer := &api.FreeOffer{IDs: []string{items[3].ID}, Bytes: 1 << 20}
	b := &fakeBackend{backups: func(backup.Query) (api.BackupList, error) {
		return api.BackupList{Page: backup.Page{Items: items}, Free: offer}, nil
	}}
	serve(t, place(t), b)
	_, out, _ := call("backup", "list")
	at, column := when(madeAt), -1
	for i, want := range []string{"Antes de la boda · " + at, "世界の城 🏰 · " + at, at, "red · " + at} {
		line := ""
		for l := range strings.Lines(out) {
			if strings.Contains(l, items[i].ID) {
				line = l
			}
		}
		before, _, ok := strings.Cut(line, "26.3")
		if !ok || !strings.Contains(line, items[i].ID+"  "+want+"  ") || strings.Contains(line, "\x1b") {
			t.Errorf("%q, want %q", line, want)
		}
		if w := ansi.StringWidth(before); column >= 0 && w != column {
			t.Errorf("the columns do not match:\n%s", out)
		} else {
			column = w
		}
	}
	if _, out, _ := call("backup", "list", "--json"); !strings.Contains(out, `"name":"Antes de la boda"`) || strings.Count(out, `"name"`) != 3 || strings.Contains(out, "\x1b") {
		t.Errorf("json: %s", out)
	}
}

func TestCompletionOfBackups(t *testing.T) {
	b := &fakeBackend{backups: func(backup.Query) (api.BackupList, error) {
		return api.BackupList{Page: backup.Page{Items: []backup.Info{
			{ID: backupID(0), Created: madeAt, Kind: backup.Manual, Name: "Antes de la boda"},
			{ID: backupID(1), Created: madeAt, Kind: backup.Automatic},
		}}}, nil
	}}
	p := place(t)
	for _, name := range []string{"rename", "keep", "delete", "restore"} {
		if _, out, _ := call("__complete", "backup", name, ""); !strings.HasPrefix(out, ":4\n") {
			t.Errorf("%s without a service: %q", name, out)
		}
	}
	serve(t, p, b)
	for _, name := range []string{"rename", "keep", "delete", "restore"} {
		want := backupID(0) + "\tAntes de la boda · " + when(madeAt) + "\n" + backupID(1) + "\t" + when(madeAt) + "\n:4\n"
		if _, out, _ := call("__complete", "backup", name, "2026"); !strings.HasPrefix(out, want) {
			t.Errorf("%s: %q, want %q", name, out, want)
		}
		if _, out, _ := call("__complete", "backup", name, backupID(0), ""); !strings.HasPrefix(out, ":4\n") {
			t.Errorf("%s, after the ID: %q", name, out)
		}
	}
}
