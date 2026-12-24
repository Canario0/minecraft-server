// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/state"
)

const (
	twoOps = `[{"uuid":"1","name":"Ana","level":4,"bypassesPlayerLimit":true},{"uuid":"2","name":"Luis","level":1}]`
	anaIn  = `[{"uuid":"1","name":"Old_Ana","note":"since the beginning"}]`
)

// openServer is a server without its whitelist, with two administrators, of whom Ana is in it
// under an older name. It runs, or is stopped.
func openServer(t *testing.T, stopped bool) (*machine, *running) {
	t.Helper()
	m := newMachine(t)
	m.install()
	m.whitelistOff()
	m.writeConfig(commented)
	m.writeList(roster.OpsFile, twoOps)
	m.writeList(roster.WhitelistFile, anaIn)
	phase := "running"
	if stopped {
		m.saveState(stoppedNow(t))
		phase = "stopped"
	}
	r := m.boot()
	r.until(phase)
	return m, r
}

func (m *machine) list(file string) string {
	m.t.Helper()
	data, err := os.ReadFile(filepath.Join(m.p.ServerDir, file))
	must(m.t, err)
	return string(data)
}

// addedBy counts how many times the history says that user put name in the whitelist.
func (m *machine) addedBy(user, name string) (n int) {
	for _, e := range m.state().Get().History {
		if e.User == user && e.Action == opPlayers && e.Detail == "whitelist add "+name {
			n++
		}
	}
	return n
}

func leftOut(st api.Status) (texts []string) {
	for _, w := range st.Warnings {
		if w.Key == "settings.admins_left_out" {
			texts = append(texts, i18n.New("en").M(w))
		}
	}
	return texts
}

func TestWhitelistOnAddsTheAdministrators(t *testing.T) {
	t.Parallel()
	restart := func(t *testing.T, r *running) {
		t.Helper()
		must(t, r.Restart(t.Context(), api.StopOptions{}))
		r.until("running")
	}
	kept := func(t *testing.T, m *machine) {
		t.Helper()
		if list := m.list(roster.WhitelistFile); !strings.Contains(list, "since the beginning") || !strings.Contains(list, `"uuid": "2"`) {
			t.Errorf("whitelist %s", list)
		}
		if got := m.list(roster.OpsFile); !strings.Contains(got, `"bypassesPlayerLimit":true`) {
			t.Errorf("administrators %s", got)
		}
	}

	t.Run("while it runs", func(t *testing.T) {
		t.Parallel()
		m, r := openServer(t, false)
		held := m.properties()
		must(t, r.set("white-list", "true"))
		if got := m.list(roster.WhitelistFile); got != anaIn {
			t.Errorf("a list that Minecraft holds was changed: %s", got)
		}
		must(t, r.set("white-list", "true")) // again
		m.gameWrites(held, nil)
		m.writeList(roster.OpsFile, strings.TrimSuffix(twoOps, "]")+`,{"uuid":"3","name":"Eva","level":2}]`) // /op Eva
		restart(t, r)
		m.wantListed("Eva", "Luis", "Old_Ana")
		if m.addedBy(me(t), "Luis") != 1 || m.addedBy(me(t), "Eva") != 1 || m.addedBy(me(t), "Ana") != 0 {
			t.Errorf("history %+v", m.state().Get().History)
		}
		kept(t, m)
		if !strings.Contains(m.properties(), "white-list=true\n") || leftOut(r.status()) != nil {
			t.Errorf("warnings %v\n%s", r.status().Warnings, m.properties())
		}

		// Once: who is taken out later stays out.
		m.writeList(roster.WhitelistFile, anaIn)
		restart(t, r)
		m.wantListed("Old_Ana")
	})
	t.Run("stopped", func(t *testing.T) {
		t.Parallel()
		m, r := openServer(t, true)
		must(t, r.set("white-list", "true"))
		m.wantListed("Luis", "Old_Ana")
		kept(t, m)
		m.writeList(roster.WhitelistFile, anaIn)
		must(t, r.Start(t.Context()))
		m.wantListed("Old_Ana")
	})
	t.Run("the file is edited", func(t *testing.T) {
		t.Parallel()
		m, r := openServer(t, true)
		r.saveProperties(t, "motd=", "motd=x")
		m.wantListed("Old_Ana")
		r.saveProperties(t, "white-list=false", "white-list=true")
		m.wantListed("Luis", "Old_Ana")

		m, r = openServer(t, false)
		r.saveProperties(t, "white-list=false", "white-list=true")
		m.wantListed("Old_Ana")
		restart(t, r)
		m.wantListed("Luis", "Old_Ana")
	})
	t.Run("nothing to do", func(t *testing.T) {
		t.Parallel()
		m, r := openServer(t, true)
		f, err := r.SettingsFile(t.Context(), api.SettingsProperties)
		must(t, err)
		f.Revision = "old"
		f.Content = strings.Replace(f.Content, "white-list=false", "white-list=true", 1)
		if err := r.SaveSettingsFile(t.Context(), f); err == nil {
			t.Error("an old file was saved")
		}
		m.wantListed("Old_Ana") // nothing was saved
		must(t, r.set("max-players", "10"))
		m.wantListed("Old_Ana")
		m.replaceProperty("white-list=false", "white-list=true") // by hand: not ours
		must(t, r.set("white-list", "true"))                     // on already
		must(t, r.Start(t.Context()))
		restart(t, r)
		m.wantListed("Old_Ana")

		// Turned on and off again before the restart.
		m, r = openServer(t, false)
		must(t, r.set("white-list", "true"))
		must(t, r.set("white-list", "false"))
		restart(t, r)
		m.wantListed("Old_Ana")
		must(t, r.Stop(t.Context(), api.StopOptions{}))
		m.replaceProperty("white-list=false", "white-list=true") // by hand later: not ours either
		must(t, r.Start(t.Context()))
		m.wantListed("Old_Ana")
	})
	for _, file := range []string{roster.OpsFile, roster.WhitelistFile} {
		for _, stopped := range []bool{true, false} {
			name := file + " broken, running"
			if stopped {
				name = file + " broken, stopped"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				m, r := openServer(t, stopped)
				good := m.list(file)
				m.writeList(file, `[{"uuid":`)
				must(t, r.set("white-list", "true"))
				if stopped {
					if got := leftOut(r.status()); len(got) != 1 {
						t.Errorf("at once it says %q", got)
					}
					must(t, r.Start(t.Context()))
				} else {
					restart(t, r)
				}
				if got := m.list(file); got != `[{"uuid":` {
					t.Errorf("the broken file is now %q", got)
				}
				if got := leftOut(r.status()); len(got) != 1 || !strings.Contains(got[0], file) || !strings.Contains(m.logged(), file) || !strings.Contains(m.properties(), "white-list=true") {
					t.Errorf("it says %q", got)
				}
				if h := m.state().Get().History; !slices.ContainsFunc(h, func(e state.Event) bool { return e.Action == actionLeftOut && e.User == me(t) }) {
					t.Errorf("history %+v", h)
				}
				m.writeList(file, good) // the next start tries again
				restart(t, r)
				m.wantListed("Luis", "Old_Ana")
				if got := leftOut(r.status()); got != nil {
					t.Errorf("it still says %q", got)
				}
			})
		}
	}
	t.Run("one that has no account", func(t *testing.T) {
		t.Parallel()
		m, r := openServer(t, true)
		m.writeList(roster.OpsFile, `[{"name":"Eva","level":4},{"uuid":"2","name":"Luis","level":1}]`)
		must(t, r.set("white-list", "true"))
		m.wantListed("Luis", "Old_Ana")
		if got := leftOut(r.status()); len(got) != 1 || !strings.Contains(got[0], "Eva: ") || strings.Contains(got[0], "Luis") {
			t.Errorf("it says %q", got)
		}
	})
}

// While an operation goes on, which may be replacing the lists, it waits for the launch.
func TestWhitelistOnDuringAnOperation(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	copying, release := m.hold()
	r := m.stoppedServer()
	m.whitelistOff()
	m.writeList(roster.OpsFile, twoOps)
	m.writeList(roster.WhitelistFile, anaIn)
	done := make(chan error, 1)
	go func() { _, err := r.backup(api.BackupRequest{}); done <- err }()
	<-copying
	must(t, r.set("white-list", "true"))
	m.wantListed("Old_Ana")
	close(release)
	must(t, <-done)
	must(t, r.Start(t.Context()))
	m.wantListed("Luis", "Old_Ana")
}

// The administrators go first, so a cut between the two files leaves nobody out; and the
// service that comes next goes on from there.
func TestWhitelistOnIsCut(t *testing.T) {
	t.Parallel()
	m, r := openServer(t, false)
	held := m.properties()
	must(t, r.set("white-list", "true"))
	m.gameWrites(held, nil)
	r.shutdown()
	m.o.setProperty = func(string, instance.Revision, map[string]string) error {
		m.wantListed("Luis", "Old_Ana") // before the setting
		return os.ErrPermission
	}
	r = m.boot()
	r.until("running")
	if strings.Contains(m.properties(), "white-list=true\n") || m.state().Get().KeepAdmins == nil {
		t.Errorf("it is not pending: %s", m.properties())
	}
}

// A backup made between the save and the restart has the setting without the administrators.
func TestWhitelistOnComesBackWithABackup(t *testing.T) {
	t.Parallel()
	m, r := openServer(t, false)
	must(t, r.set("white-list", "true"))
	id := r.made(api.BackupRequest{})
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	m.writeList(roster.WhitelistFile, `[]`)
	_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	r.until("running")
	m.wantListed("Luis", "Old_Ana")
	if m.state().Get().KeepAdmins != nil {
		t.Error("it is still pending")
	}
}
