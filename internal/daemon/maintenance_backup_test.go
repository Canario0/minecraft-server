// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/roster"
)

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
				m.writeList(roster.WhitelistFile, `[{"uuid":"00000001-0000-4000-8000-000000000000","name":"Ana"},{"uuid":"00000002-0000-4000-8000-000000000000","name":"Luis"},{"uuid":"00000005-0000-4000-8000-000000000000","name":"Zoe"}]`)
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

// Nothing takes the place of what is not a regular file, and that is said.
func TestBackupDuringMaintenanceWithoutAFile(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		on    bool
		file  string
		spoil func(path string) error
		says  bool
	}{
		"no whitelist":               {true, roster.WhitelistFile, os.Remove, true},
		"linked whitelist":           {true, roster.WhitelistFile, linked, true},
		"linked properties":          {false, "server.properties", linked, true},
		"linked properties, both on": {true, "server.properties", linked, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, r := maintained{on: c.on, stopped: true}.boot(t)
			r.close()
			path := filepath.Join(m.p.ServerDir, c.file)
			must(t, c.spoil(path))
			ps, err := r.backup(api.BackupRequest{})
			must(t, err)
			var got []string
			for _, p := range ps {
				if p.Warning.Key != "" {
					got = append(got, p.Warning.Key, p.Warning.Args[0])
				}
			}
			var want []string
			if c.says {
				want = []string{"backup.whitelist_of_now", path}
			}
			if !slices.Equal(got, want) {
				t.Errorf("warnings %q, want %q", got, want)
			}
		})
	}
}

// linked moves path beside it, and leaves a link in its place.
func linked(path string) error {
	if err := os.Rename(path, path+".real"); err != nil {
		return err
	}
	return os.Symlink(filepath.Base(path)+".real", path)
}
