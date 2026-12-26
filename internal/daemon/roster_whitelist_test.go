// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/state"
)

const (
	twoOps = `[{"uuid":"00000001-0000-4000-8000-000000000000","name":"Ana","level":4,"bypassesPlayerLimit":true},{"uuid":"00000002-0000-4000-8000-000000000000","name":"Luis","level":1}]`
	anaIn  = `[{"uuid":"00000001-0000-4000-8000-000000000000","name":"Old_Ana","note":"since the beginning"}]`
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
		names, added := strings.CutPrefix(e.Detail, "whitelist add ")
		if e.User == user && e.Action == opPlayers && added && slices.Contains(strings.Split(names, ", "), name) {
			n++
		}
	}
	return n
}

// leftOut are the events that say that administrators could not be put in the whitelist.
func (m *machine) leftOut() (events []state.Event) {
	for _, e := range m.state().Get().History {
		if e.Action == actionLeftOut {
			events = append(events, e)
		}
	}
	return events
}

// leftOutLog is what the log says of them, whole.
func (m *machine) leftOutLog() string {
	_, why, _ := strings.Cut(m.logged(), "administrators may be missing from the whitelist: ")
	why, _, _ = strings.Cut(why, "\n")
	return why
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
		if list := m.list(roster.WhitelistFile); !strings.Contains(list, "since the beginning") || !strings.Contains(list, `"uuid": "00000002-0000-4000-8000-000000000000"`) {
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
		m.writeList(roster.OpsFile, strings.TrimSuffix(twoOps, "]")+`,{"uuid":"00000003-0000-4000-8000-000000000000","name":"Eva","level":2}]`) // /op Eva
		restart(t, r)
		m.wantListed("Eva", "Luis", "Old_Ana")
		if m.addedBy(me(t), "Luis") != 1 || m.addedBy(me(t), "Eva") != 1 || m.addedBy(me(t), "Ana") != 0 {
			t.Errorf("history %+v", m.state().Get().History)
		}
		kept(t, m)
		if !strings.Contains(m.properties(), "white-list=true\n") || m.leftOut() != nil {
			t.Errorf("failed %v\n%s", m.leftOut(), m.properties())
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
		must(t, r.Start(t.Context()))
		r.until("running")
		if m.addedBy(me(t), "Luis") != 1 {
			t.Errorf("history %+v", m.state().Get().History)
		}
		m.writeList(roster.WhitelistFile, anaIn)
		restart(t, r)
		m.wantListed("Old_Ana")
	})
	t.Run("stopped after it ran", func(t *testing.T) {
		t.Parallel()
		m, r := openServer(t, false)
		must(t, r.Stop(t.Context(), api.StopOptions{}))
		must(t, r.set("white-list", "true"))
		m.wantListed("Old_Ana") // the launch does it, and only once
		must(t, r.Start(t.Context()))
		r.until("running")
		m.wantListed("Luis", "Old_Ana")
		if m.addedBy(me(t), "Luis") != 1 {
			t.Errorf("history %+v", m.state().Get().History)
		}
		m.writeList(roster.WhitelistFile, anaIn)
		restart(t, r)
		m.wantListed("Old_Ana")
	})
	t.Run("off and on again after it ran", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t)
		m.install()
		m.writeConfig(commented)
		m.writeList(roster.WhitelistFile, anaIn)
		r := m.boot() // with the whitelist on
		r.until("running")
		must(t, r.Stop(t.Context(), api.StopOptions{}))
		must(t, r.set("white-list", "false"))
		m.writeList(roster.OpsFile, twoOps)
		must(t, r.set("white-list", "true"))
		m.wantListed("Luis", "Old_Ana") // that launch would not do it
		m.writeList(roster.WhitelistFile, anaIn)
		must(t, r.Start(t.Context()))
		r.until("running")
		m.wantListed("Old_Ana") // once
		if m.addedBy(me(t), "Luis") != 1 {
			t.Errorf("history %+v", m.state().Get().History)
		}
	})
	t.Run("many", func(t *testing.T) {
		t.Parallel()
		m, r := openServer(t, true)
		ops := make([]string, 60)
		names := []string{"Old_Ana"}
		for i := range ops {
			ops[i] = fmt.Sprintf(`{"uuid":"n%d","name":"Op_%02d","level":4}`, i, i)
			names = append(names, fmt.Sprintf("Op_%02d", i))
		}
		m.writeList(roster.OpsFile, "["+strings.Join(ops, ",")+"]")
		must(t, r.set("white-list", "true"))
		slices.Sort(names)
		m.wantListed(names...)
		var said []string
		for _, e := range m.state().Get().History {
			if e.Action == opPlayers {
				said = append(said, e.Detail)
			}
		}
		if want := []string{"whitelist add Op_00, Op_01, Op_02, Op_03, Op_04 (+55)"}; !slices.Equal(said, want) {
			t.Errorf("the history says %q", said)
		}
	})
	t.Run("the list cannot be written", func(t *testing.T) {
		t.Parallel()
		m, r := openServer(t, false)
		must(t, r.set("white-list", "true"))
		must(t, os.Chmod(m.p.ServerDir, 0o500))
		t.Cleanup(func() { os.Chmod(m.p.ServerDir, 0o755) })
		r.d.keepAdmins(me(t))
		if got := m.leftOut(); len(got) != 1 || !strings.Contains(m.leftOutLog(), roster.WhitelistFile) || m.addedBy(me(t), "Luis") != 0 {
			t.Errorf("history %+v", m.state().Get().History)
		}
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
		if err := r.SetSettings(t.Context(), api.SettingsChanges{Values: map[string]string{"white-list": "true"}, Properties: "old"}); err == nil {
			t.Error("settings over an old file were saved")
		}
		m.wantListed("Old_Ana") // nothing was saved
		must(t, r.set("max-players", "10"))
		m.wantListed("Old_Ana")
		m.replaceProperty("white-list=false", "white-list=true") // by hand: not ours
		must(t, r.set("white-list", "true"))                     // on already
		must(t, r.Start(t.Context()))
		restart(t, r)
		m.wantListed("Old_Ana")

		// Turned on in the game too, whose Minecraft has it on since.
		m, r = openServer(t, false)
		held := m.properties()
		must(t, r.set("max-players", "10")) // that it is back tells that Minecraft wrote the file
		must(t, r.set("white-list", "true"))
		m.gameWrites(held, map[string]string{"white-list": "true"})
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
		t.Run(file+" broken", func(t *testing.T) {
			t.Parallel()
			m, r := openServer(t, false)
			good := m.list(file)
			m.writeList(file, `[{"uuid":`)
			must(t, r.set("white-list", "true"))
			restart(t, r)
			if got := m.list(file); got != `[{"uuid":` {
				t.Errorf("the broken file is now %q", got)
			}
			if !strings.Contains(m.logged(), file) || !strings.Contains(m.properties(), "white-list=true\n") {
				t.Errorf("%s\n%s", m.logged(), m.properties())
			}
			m.writeList(file, good) // too late: it is not tried again
			restart(t, r)
			m.wantListed("Old_Ana")
			if got := m.leftOut(); len(got) != 1 || got[0].User != me(t) || got[0].Detail != "" || !strings.Contains(m.leftOutLog(), file) {
				t.Errorf("history %+v", got)
			}
		})
	}
	t.Run("one that has no account", func(t *testing.T) {
		t.Parallel()
		m, r := openServer(t, true)
		m.writeList(roster.OpsFile, `[{"name":"Eva","level":4},{"uuid":"00000002-0000-4000-8000-000000000000","name":"Luis","level":1}]`)
		must(t, r.set("white-list", "true"))
		m.wantListed("Luis", "Old_Ana")
		if got := m.leftOut(); len(got) != 1 || !strings.Contains(m.leftOutLog(), "Eva") || strings.Contains(m.leftOutLog(), "Luis") {
			t.Errorf("history %+v", got)
		}
	})
}

// A server that never started notes nothing for its launch, so an operation is no reason to wait.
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
	m.wantListed("Luis", "Old_Ana")
	close(release)
	must(t, <-done)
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
	if strings.Contains(m.properties(), "white-list=true\n") {
		t.Errorf("it could be written: %s", m.properties())
	}
}

// Half a restore has set the lists aside, and one made now would take the place of the old one.
func TestWhitelistOnWithSomethingUnfinished(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(s *state.State){
		"restore":  func(s *state.State) { s.Restore = &state.Restore{Backup: "y", Phase: phaseSwapping} },
		"change":   func(s *state.State) { s.Change = &state.Change{ID: "x", Kind: opUpdate, Phase: changeStuck} },
		"deletion": func(s *state.State) { s.Deletion = &state.Deletion{} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, r := openServer(t, true)
			must(t, r.d.state.Update(set))
			must(t, os.Remove(filepath.Join(m.p.ServerDir, roster.WhitelistFile)))
			must(t, r.set("white-list", "true"))
			if _, err := os.Stat(filepath.Join(m.p.ServerDir, roster.WhitelistFile)); !os.IsNotExist(err) {
				t.Errorf("there is a whitelist: %v", err)
			}
		})
	}
}

// The first launch notes what it launches with only when it is about to begin.
func TestWhitelistOnBeforeTheFirstLaunch(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.whitelistOff()
	m.writeConfig(commented)
	m.writeList(roster.OpsFile, twoOps)
	m.writeList(roster.WhitelistFile, anaIn)
	launching, launch := make(chan struct{}), make(chan struct{})
	m.o.launching = sync.OnceFunc(func() { close(launching); <-launch })
	r := m.boot()
	<-launching
	must(t, r.set("white-list", "true"))
	close(launch)
	m.wantListed("Luis", "Old_Ana")
	r.until("running")
}
