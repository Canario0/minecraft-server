// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

func deletable() *fakeBackend {
	return &fakeBackend{deletePlan: api.DeletePlan{Dir: "/var/lib/mcsctl/minecraft", Backups: "/var/lib/mcsctl/backups", Players: &api.Players{Online: 1, Max: 20}}}
}

func TestDeleteServer(t *testing.T) {
	b := deletable()
	b.deleteAll = func(_ api.DeleteRequest, on func(api.Progress)) error {
		on(api.Progress{Step: msg("delete.stopping")})
		on(api.Progress{Warning: msg("delete.leftover", "/var/lib/mcsctl/minecraft.deleting-1", "busy")})
		on(api.Progress{Step: msg("delete.done", backupID(0), "/var/lib/mcsctl/minecraft.logs-1")})
		return nil
	}
	serve(t, place(t), b)
	if code, out, errOut := call("delete-server"); code != 1 || out != "" || !strings.Contains(errOut, "needs you to type confirm") || b.deletions != nil {
		t.Errorf("no terminal: %d %q %q", code, out, errOut)
	}
	b.calls = nil
	if code, _, errOut := call("delete-server", "--confirm", "yes"); code != 1 || b.deletions != nil || b.calls != nil || !strings.Contains(errOut, "type confirm") {
		t.Errorf("another word: %d %q %v %v", code, errOut, b.deletions, b.calls)
	}
	if code, _, errOut := call("delete-server", "--yes"); code != 1 || !strings.Contains(errOut, "--yes is not an option") || b.deletions != nil {
		t.Errorf("yes: %d %q", code, errOut)
	}
	code, out, errOut := call("delete-server", "--confirm", "confirmar", "--now")
	want := "Stopping Minecraft\n! the server is deleted, but /var/lib/mcsctl/minecraft.deleting-1 could not be removed: busy; remove it by hand\nServer deleted. Its backup is " + backupID(0) + ", and its logs are in /var/lib/mcsctl/minecraft.logs-1\n"
	if code != 0 || out != want || errOut != "" || len(b.deletions) != 1 || b.deletions[0].Confirm != "confirmar" || !b.deletions[0].Now || b.deletions[0].ID == "" {
		t.Fatalf("given: %d %q %q %+v", code, out, errOut, b.deletions)
	}
	for lang, tt := range map[string]struct {
		typed, word, prompt string
	}{
		"en": {"confirm\n", "confirm", "To delete it, type confirm:"},
		"es": {"confirmar\n", "confirmar", "Para borrarlo, teclea confirmar:"},
	} {
		t.Setenv("LC_ALL", lang)
		b.deletions = nil
		code, out, _ := typing(tt.typed, "delete-server")
		if code != 0 || len(b.deletions) != 1 || b.deletions[0].Confirm != tt.word || !strings.Contains(out, "/var/lib/mcsctl/minecraft") || !strings.Contains(out, tt.prompt+"\n") && !strings.Contains(out, tt.prompt+" ") || strings.Contains(out, "%!") {
			t.Errorf("%s: %d %q %+v", lang, code, out, b.deletions)
		}
	}
	t.Setenv("LC_ALL", "en")
	for _, typed := range []string{"\n", "yes\n", "confirmar\n", "Confirm\n"} {
		b.deletions = nil
		if code, _, errOut := typing(typed, "delete-server"); code != 1 || b.deletions != nil || !strings.Contains(errOut, "Nothing was deleted") {
			t.Errorf("%q: %d %q %v", typed, code, errOut, b.deletions)
		}
	}
	if code, out, _ := typing("confirm\n", "delete-server"); !strings.Contains(out, "1 player") {
		t.Errorf("%d %q", code, out)
	}
}

func TestDeleteServerBlocked(t *testing.T) {
	full := msg("backup.no_space", "/srv", i18n.Size(9<<30), i18n.Size(1<<30), i18n.Size(2<<30))
	b := deletable()
	b.deletePlan.Problems, b.deletePlan.Free = []i18n.Message{full}, &api.FreeOffer{IDs: []string{backupID(8)}, Bytes: 3 << 30}
	serve(t, place(t), b)
	code, out, errOut := call("delete-server", "--confirm", "confirm")
	if code != 1 || out != "" || b.deletions != nil || !strings.HasPrefix(errOut, "Error: there is not enough room in /srv") || !strings.HasSuffix(errOut, "8 GB are missing. Delete backups with mcsctl backup delete, or from the panel\n") {
		t.Errorf("plan: %d %q %q %v", code, out, errOut, b.deletions)
	}
	b = deletable()
	b.deleteAll = func(api.DeleteRequest, func(api.Progress)) error {
		return &api.Error{Code: 409, Msgs: []i18n.Message{full}, Free: &api.FreeOffer{IDs: []string{"x"}, Bytes: 1 << 30}}
	}
	serve(t, place(t), b)
	if code, _, errOut := call("delete-server", "--confirm", "confirm"); code != 1 || !strings.HasSuffix(errOut, "8 GB are missing. Delete backups with mcsctl backup delete, or from the panel\n") {
		t.Errorf("request: %d %q", code, errOut)
	}
}

func TestServiceErrorsAreWorded(t *testing.T) {
	for _, tt := range []struct {
		args []string
		err  i18n.Message
		want string
	}{
		{[]string{"backup", "restore", backupID(1), "--yes"}, msg("backup.restore_leftover", "/srv/restore-X"), "/srv/restore-X is left from an earlier restore"},
		{[]string{"delete-server", "--confirm", "confirm"}, msg("delete.unfinished"), "a deletion of the server has not finished"},
		{[]string{"backup", "create"}, msg("backup.dir_not_writable", "/mnt/b", "/mnt/b"), "sudo chown -R minecraft:minecraft /mnt/b"},
		{[]string{"backup", "create"}, msg("setup.config_unreadable", "/etc/mcsctl/config.toml"), "cannot be read"},
	} {
		b := deletable()
		b.err = &api.Error{Code: 409, Msgs: []i18n.Message{tt.err}}
		serve(t, place(t), b)
		if code, _, errOut := call(tt.args...); code != 1 || !strings.Contains(errOut, tt.want) {
			t.Errorf("%v: %d %q", tt.args, code, errOut)
		}
	}
}

func TestDeleteServerInterrupted(t *testing.T) {
	press, ended := make(chan os.Signal, 1), make(chan struct{})
	var got atomic.Value
	b := deletable()
	b.deleteAll = func(r api.DeleteRequest, _ func(api.Progress)) error {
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
	if code, out, _ := interrupting(press, "delete-server", "--confirm", "confirm"); code != 130 || out != "Minecraft has been left as it was\n" {
		t.Errorf("%d %q", code, out)
	}
	press <- os.Interrupt
	b.deletions = nil
	if code, _, _ := interrupting(press, "delete-server", "--confirm", "confirm"); code != 130 || b.deletions != nil {
		t.Errorf("before: %d %v", code, b.deletions)
	}
}
