// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/roster"
)

// The lists of an older server, with another administrator and another friend.
const (
	oldOps    = `[{"uuid":"8","name":"Zoe","level":4}]`
	oldFriend = `[{"uuid":"9","name":"Pep","note":"in the backup"}]`
)

// closedWithABackup is a server in maintenance with a backup of the older one, whose whitelist
// was on if the one of now was not. spoil, which may be nil, changes the older one.
func closedWithABackup(t *testing.T, c maintained, spoil func(m *machine)) (*machine, *running, string) {
	t.Helper()
	running := !c.stopped
	c.stopped = true
	m, r := c.boot(t)
	now := m.properties()
	m.replaceProperty(fmt.Sprintf("white-list=%v", c.on), fmt.Sprintf("white-list=%v", !c.on))
	m.writeList(roster.OpsFile, oldOps)
	m.writeList(roster.WhitelistFile, oldFriend)
	if spoil != nil {
		spoil(m)
	}
	id := r.made(api.BackupRequest{})
	for file, content := range map[string]string{"server.properties": now, roster.OpsFile: twoOps, roster.WhitelistFile: friendsIn} {
		must(t, os.RemoveAll(filepath.Join(m.p.ServerDir, file)))
		m.writeList(file, content)
	}
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "only-now.txt"), nil, 0o644)) // not in the backup
	r.close()
	if running {
		must(t, r.Start(t.Context()))
		r.until("running")
		r.free()
	}
	return m, r, id
}

func (m *machine) saved() maintenance {
	m.t.Helper()
	data, err := os.ReadFile(m.maintenancePath())
	must(m.t, err)
	var saved maintenance
	must(m.t, json.Unmarshal(data, &saved))
	return saved
}

// wantOneServer checks that the server is closed, and that all of it, also what comes back at the
// end, is of the backup, or all of the server of before, whose whitelist was on if on.
func (m *machine) wantOneServer(restored, on bool) {
	m.t.Helper()
	admins, friend := []string{"Ana", "Luis"}, "Eva"
	if restored {
		admins, friend, on = []string{"Zoe"}, "Pep", !on
	}
	if got := strings.Contains(m.list(roster.OpsFile), "Zoe"); got != restored {
		m.t.Errorf("the backup is in place: %v", got)
	}
	m.wantWhitelist(true)
	m.wantListed(admins...)
	saved := m.saved()
	list, err := roster.Players(saved.Whitelist)
	must(m.t, err)
	if on != saved.On || !slices.ContainsFunc(list, func(e roster.Entry) bool { return e.Name == friend }) ||
		strings.Contains(string(saved.Whitelist), "Pep") != restored || slices.ContainsFunc(list, func(e roster.Entry) bool { return e.Name == "Luis" || e.Name == "Zoe" }) {
		m.t.Errorf("saved %v %s, want %s", saved.On, saved.Whitelist, friend)
	}
	var temporary []string
	for _, e := range saved.Temporary {
		temporary = append(temporary, e.Name)
	}
	if !slices.Equal(temporary, admins) || saved.Phase != phaseClosed || saved.User != "ana" || saved.Reason != "new disk" || saved.At.IsZero() {
		m.t.Errorf("saved %+v", saved)
	}
	m.wantNoNext()
}

func (m *machine) wantNoNext() {
	m.t.Helper()
	left, err := filepath.Glob(filepath.Join(m.p.ServerDir, ".mcsctl", "*maintenance.next*"))
	must(m.t, err)
	if len(left) != 0 {
		m.t.Errorf("left %q", left)
	}
}

// wantEnded opens the server, and checks that it is the one of the backup, or that of before.
func (m *machine) wantEnded(r *running, restored, on bool) {
	m.t.Helper()
	r.free()
	r.open()
	if !restored {
		m.wantOpen(on)
		return
	}
	m.wantWhitelist(!on)
	m.wantListed("Pep")
	if list := m.list(roster.WhitelistFile); !strings.Contains(list, "in the backup") {
		m.t.Errorf("a field is lost: %s", list)
	}
	m.maintenanceEvents() // none is taken for a change from the game
}

// wantTrue checks that the backup id is of the server as it was before the maintenance, with
// those added in the game, and that the rest is as it is now.
func (m *machine) wantTrue(id string, on bool, names ...string) {
	m.t.Helper()
	files := inArchive(m.t, m.backupsDir(), id)
	list, err := roster.Players(json.RawMessage(files[roster.WhitelistFile]))
	must(m.t, err)
	var got []string
	for _, e := range list {
		got = append(got, e.Name)
	}
	if slices.Sort(got); !slices.Equal(got, names) || !strings.Contains(files[roster.WhitelistFile], "since the beginning") {
		m.t.Errorf("whitelist %s, want %q", files[roster.WhitelistFile], names)
	}
	if want := strings.Replace(m.properties(), "white-list=true\n", fmt.Sprintf("white-list=%v\n", on), 1); files["server.properties"] != want {
		m.t.Errorf("server.properties\n%s\nwant\n%s", files["server.properties"], want)
	}
	valid(m.t, m.backupsDir(), id)
}

func (r *running) latest(kind backup.Kind) string {
	r.t.Helper()
	for _, b := range r.backups().Page.Items {
		if b.Kind == kind {
			return b.ID
		}
	}
	r.t.Fatalf("no backup %s", kind)
	return ""
}

func TestBackupDuringMaintenanceIsTheTrueServer(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		for _, on := range []bool{true, false} {
			m, r := maintained{on: on, stopped: stopped, playing: []string{"Ana"}}.boot(t)
			r.close()
			if stopped {
				m.writeList(roster.WhitelistFile, `[{"uuid":"1","name":"Ana"},{"uuid":"2","name":"Luis"},{"uuid":"5","name":"Zoe"}]`)
			} else {
				r.inTheGame("whitelist add Zoe")
				eventually(t, "Zoe", func() bool { return strings.Contains(m.list(roster.WhitelistFile), "Zoe") })
			}
			id := r.made(api.BackupRequest{})
			m.wantTrue(id, on, "Ana", "Eva", "Zoe")
			m.wantTrue(r.made(api.BackupRequest{Temp: true}), on, "Ana", "Eva", "Zoe")
			m.wantListed("Ana", "Luis", "Zoe") // it changes nothing in the server

			_, err := r.restore(api.RestoreRequest{Backup: id})
			must(t, err)
			m.wantTrue(r.latest(backup.BeforeRestore), on, "Ana", "Eva", "Zoe")
			r.open()
			m.wantOpen(on, "Zoe")
			m.writeList(roster.WhitelistFile, "[]")
			_, err = r.restore(api.RestoreRequest{Backup: id, NoBackup: true}) // when it is over
			must(t, err)
			m.wantOpen(on, "Zoe")
			if r.status().Maintenance != nil {
				t.Error("it is in maintenance")
			}
		}
	})
}

// What cannot be read of the maintenance does not stop a backup, which says it.
func TestBackupWithUnreadableMaintenance(t *testing.T) {
	t.Parallel()
	m, r := maintained{stopped: true}.boot(t)
	r.close()
	warnings := func() (keys, args []string) {
		ps, err := r.backup(api.BackupRequest{})
		must(t, err)
		for _, p := range ps {
			if p.Warning.Key != "" {
				keys, args = append(keys, p.Warning.Key), append(args, p.Warning.Args[0])
			}
		}
		return keys, args
	}
	if keys, _ := warnings(); keys != nil {
		t.Errorf("warnings %q", keys)
	}

	list := filepath.Join(m.p.ServerDir, roster.WhitelistFile)
	good := m.list(roster.WhitelistFile)
	m.writeList(roster.WhitelistFile, "[{")
	if keys, args := warnings(); !slices.Equal(keys, []string{"players.unreadable"}) || args[0] != list {
		t.Errorf("warnings %q %q", keys, args)
	}
	m.wantTrue(r.latest(backup.Manual), false, "Ana", "Eva")
	m.writeList(roster.WhitelistFile, good)

	must(t, os.WriteFile(m.maintenancePath(), []byte("[{"), 0o600))
	if keys, args := warnings(); !slices.Equal(keys, []string{"backup.whitelist_of_now"}) || args[0] != m.maintenancePath() {
		t.Errorf("warnings %q %q", keys, args)
	}
	sameView(t, inArchive(t, m.backupsDir(), r.latest(backup.Manual)), view(t, m.p.ServerDir))
}

func TestRestoreDuringMaintenance(t *testing.T) {
	bothWays(t, func(t *testing.T, stopped bool) {
		for _, on := range []bool{true, false} {
			m, r, id := closedWithABackup(t, maintained{on: on, stopped: stopped}, nil)
			ps, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
			must(t, err)
			if keys := did(ps); slices.Contains(keys, "maintenance.no_admins") {
				t.Errorf("said %q", keys)
			}
			m.wantOneServer(true, on)
			if s := r.status(); s.Maintenance == nil || s.Maintenance.Open || s.Phase != "running" || s.Pending != nil {
				t.Errorf("status %+v, %+v", s.Maintenance, s)
			}
			must(t, r.Restart(t.Context(), api.StopOptions{}))
			m.wantOneServer(true, on)
			m.wantEnded(r, true, on)
		}
	})
}

// A server that somebody opened is not closed again.
func TestRestoreOfAnOpenedServerStaysOpen(t *testing.T) {
	t.Parallel()
	m, r, id := closedWithABackup(t, maintained{}, func(m *machine) { must(t, os.Remove(filepath.Join(m.p.ServerDir, roster.OpsFile))) })
	r.inTheGame("whitelist off")
	eventually(t, "it is open", func() bool { return strings.Contains(m.properties(), "white-list=false\n") })
	ps, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	if slices.ContainsFunc(ps, func(p api.Progress) bool { return p.Warning.Key == "maintenance.no_admins" }) {
		t.Error("anybody can join")
	}
	m.wantWhitelist(false)
	if s := r.status().Maintenance; s == nil || !s.Open {
		t.Errorf("status %+v", s)
	}
	if saved := m.saved(); !saved.On || !strings.Contains(string(saved.Whitelist), "Pep") {
		t.Errorf("saved %+v", saved)
	}
}

// What had begun ends after the restore, with the lists of the backup.
func TestRestoreOfAServerThatIsHalfClosed(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{phaseClosing, phaseOpening} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			m, r, id := closedWithABackup(t, maintained{stopped: true}, func(m *machine) {
				if phase == phaseClosing {
					must(t, os.Remove(filepath.Join(m.p.ServerDir, roster.OpsFile)))
				}
			})
			saved := m.saved()
			saved.Phase = phase
			must(t, r.d.saveMaintenance(&saved))
			m.replaceProperty("white-list=true", "white-list=false") // not on yet, or off already
			ps, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
			must(t, err)
			alone := slices.ContainsFunc(ps, func(p api.Progress) bool { return p.Warning.Key == "maintenance.no_admins" })
			if alone != (phase == phaseClosing) {
				t.Errorf("warned that nobody can join: %v", alone)
			}
			if phase == phaseClosing {
				m.wantWhitelist(true)
				m.wantListed()
				if saved := m.saved(); saved.Phase != phaseClosed || !saved.On || !strings.Contains(string(saved.Whitelist), "Pep") {
					t.Errorf("saved %+v", saved)
				}
				return
			}
			m.wantWhitelist(true) // as in the backup
			m.wantListed("Pep")
			if r.status().Maintenance != nil {
				t.Error("it did not end")
			}
		})
	}
}

func TestRestoreOfABackupWithoutLists(t *testing.T) {
	t.Parallel()
	m, r, id := closedWithABackup(t, maintained{stopped: true}, func(m *machine) {
		for _, file := range []string{roster.OpsFile, roster.WhitelistFile} {
			must(t, os.Remove(filepath.Join(m.p.ServerDir, file)))
		}
	})
	ps, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	if !slices.ContainsFunc(ps, func(p api.Progress) bool { return p.Warning.Key == "maintenance.no_admins" }) {
		t.Errorf("said %+v", ps)
	}
	m.wantWhitelist(true)
	m.wantListed()
	r.open()
	m.wantListed()
}

func TestRestoreOfABackupWithoutProperties(t *testing.T) {
	t.Parallel()
	m, r, id := closedWithABackup(t, maintained{on: true, stopped: true}, func(m *machine) {
		must(t, os.Remove(filepath.Join(m.p.ServerDir, "server.properties")))
	})
	_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	m.wantOneServer(true, true)
}

// It fails before anything is touched, and says which file it is.
func TestRestoreOfABackupThatCannotBeRead(t *testing.T) {
	t.Parallel()
	for file, content := range map[string]string{roster.OpsFile: "[{", roster.WhitelistFile: "{}", "server.properties": "white-list=\\u12\n"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			m, r, id := closedWithABackup(t, maintained{}, func(m *machine) { m.writeList(file, content) })
			files, before := view(t, m.p.ServerDir), m.maintenanceFiles()
			_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
			wantKey(t, err, "backup.unreadable_file")
			if msg := api.First(err); len(msg.Args) != 3 || msg.Args[0] != file || msg.Args[1] != id {
				t.Errorf("said %+v", msg)
			}
			r.until("running")
			sameView(t, view(t, m.p.ServerDir), files)
			if now := m.maintenanceFiles(); now != before {
				t.Errorf("now\n%s\nit was\n%s", now, before)
			}
			m.wantNoNext()
			r.open()
			_, err = r.restore(api.RestoreRequest{Backup: id, NoBackup: true}) // as without maintenance
			if err != nil && api.First(err).Key == "backup.unreadable_file" {
				t.Error(err)
			}
		})
	}
}

// It goes on as without maintenance, and what an earlier restore left is not used.
func TestRestoreWithUnreadableMaintenance(t *testing.T) {
	t.Parallel()
	m, r, id := closedWithABackup(t, maintained{stopped: true}, nil)
	good, err := os.ReadFile(m.maintenancePath())
	must(t, err)
	must(t, os.WriteFile(filepath.Join(filepath.Dir(m.maintenancePath()), "maintenance.next.json"), good, 0o600))
	must(t, os.WriteFile(m.maintenancePath(), []byte("[{"), 0o600))
	_, err = r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	m.wantWhitelist(true) // as in the backup
	m.wantListed("Pep")
	if data, err := os.ReadFile(m.maintenancePath()); err != nil || string(data) != "[{" {
		t.Errorf("rewritten: %s, %v", data, err)
	}
	m.wantNoNext()
}

func TestUndoneUpdateDuringMaintenance(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"", "extracting", "next:saved", "swapping:2", "next:placed"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			m, r := failingUpgrade(t, "incompatible-mod")
			m.replaceProperty("white-list=true", "white-list=false")
			m.writeList(roster.OpsFile, twoOps)
			m.writeList(roster.WhitelistFile, friendsIn)
			r.close()
			replaced, cut := m.o.cut, new(atomic.Bool)
			r.d.o.cut = func(s string) bool { return replaced(s) || s == step && !cut.Swap(true) }
			_, err := r.upgrade(api.UpgradeRequest{Version: "26.2", Confirm: "26.2"})
			if err == nil || cut.Load() != (step != "") {
				t.Fatalf("cut %v: %v", cut.Load(), err)
			}
			id := r.beforeChange()
			r.shutdown()
			m.o.cut = nil
			r = m.boot()
			r.until("running")
			r.free()
			m.wantClosed()
			m.wantNoNext()
			m.wantTrue(id, false, "Ana", "Eva")
			if got := m.manifest(); got.GameVersion != "26.3" {
				t.Errorf("manifest %+v", got)
			}
			r.open()
			m.wantOpen(false)
		})
	}
}

// Only jars move, so there is nothing of the maintenance to put back.
func TestUndoneModsDuringMaintenance(t *testing.T) {
	t.Parallel()
	m, r := maintained{stopped: true, prepare: func(m *machine) {
		m.modrinth()
		m.o.cut = func(step string) bool {
			if step == "change:replacing:1" { // a file is in the way of the second move
				must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mods", "off.jar.disabled"), []byte("mine"), 0o644))
			}
			return false
		}
	}}.boot(t)
	m.addMods(map[string][]byte{"gone.jar": modrinthtest.FabricJar("gone", "1"), "off.jar": modrinthtest.FabricJar("off", "1")})
	r.close()
	before := m.maintenanceFiles()
	r.mark(mods.ActionRemove, "gone.jar")
	r.mark(mods.ActionDisable, "off.jar")
	yes := true
	_, err := r.applyMods(api.ApplyModsRequest{Backup: &yes})
	if err == nil || !slices.ContainsFunc(api.Messages(err), func(m i18n.Message) bool { return m.Key == "mods.put_back" }) {
		t.Fatalf("not undone: %v", err)
	}
	if now := m.maintenanceFiles(); now != before {
		t.Errorf("now\n%s\nit was\n%s", now, before)
	}
	m.wantTrue(r.beforeChange(), false, "Ana", "Eva")
	r.open()
	m.wantOpen(false)
}

func TestDeleteDuringMaintenance(t *testing.T) {
	t.Parallel()
	m, r := maintained{}.boot(t)
	r.close()
	properties := m.properties()
	_, err := r.deleteServer(api.DeleteRequest{Confirm: "confirm", Now: true})
	must(t, err)
	if _, err := os.Lstat(m.maintenancePath()); !errors.Is(err, os.ErrNotExist) || r.status().Maintenance != nil {
		t.Errorf("it is still in maintenance: %v", err)
	}
	r.shutdown()
	m.install()
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "server.properties"), []byte(properties), 0o644)) // for wantTrue
	m.saveState(stoppedNow(t))
	r = m.boot()
	if r.status().Maintenance != nil {
		t.Error("the new server is in maintenance")
	}
	id := r.latest(backup.BeforeDelete)
	m.wantTrue(id, false, "Ana", "Eva")
	_, err = r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	m.wantOpen(false)
}
