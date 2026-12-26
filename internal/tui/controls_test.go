// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

// place is a screen with the focus somewhere, and how to get there from the start.
type place struct {
	name    string
	setup   bool             // in the onboarding, not with a server
	opts    Options          // how the interface is opened
	serve   func(s *service) // what the service is like before it opens
	text    bool             // the focus is on something where letters are written
	nofocus bool             // nothing there takes the focus: only the text, and leaving
	harmful bool             // a pop-up whose buttons act on the server: it is red
	first   string           // the key that the bar names first: the one for the focus, if there is one
	inside  bool             // the focus has moved from where the pop-up begins
	reach   func(r *rig)     // from the start
}

// places are the screens of the interface and the places of the focus in each.
func places(t *testing.T) []place {
	popup := func(open func(r *rig)) func(r *rig) {
		return func(r *rig) {
			open(r)
			r.until("the pop-up", func() bool { return r.m.popup != nil })
			r.pass(time.Second)
		}
	}
	up := func(then ...string) func(r *rig) {
		return func(r *rig) {
			r.until("a status", r.m.online)
			r.text()
			r.keys(then...)
		}
	}
	inConsole := func(then func(r *rig)) func(r *rig) {
		return func(r *rig) {
			up("2")(r)
			r.until("the lines", func() bool { return strings.Contains(r.text(), "line 000099.") })
			then(r)
		}
	}
	settingsAt := func(key string, then ...string) func(r *rig) {
		return func(r *rig) {
			up("7")(r)
			r.until("the settings", func() bool { return r.m.settings.loaded })
			r.toSetting(key)
			r.text()
			r.keys(then...)
		}
	}
	playersAt := func(then ...string) func(r *rig) {
		return func(r *rig) {
			up("3")(r)
			r.until("the players", func() bool { return r.m.roster.loaded })
			r.text()
			r.keys(then...)
		}
	}
	toApply := func(plan func(s *service)) func(r *rig) {
		return popup(func(r *rig) {
			r.s.change(func() { plan(r.s) })
			playersAt()(r)
			r.m.roster.mark("Sara", api.PlayerChange{Action: api.Op, Level: 3})
			r.keys("tab", "enter")
			r.until("the question", func() bool { return len(r.buttons()) == 2 })
		})
	}
	maintenance := popup(func(r *rig) {
		up()(r)
		r.act((*model).openMaintenance)
		r.until("the answers", func() bool { d, ok := r.m.popup.dialog.(*maintenanceDialog); return ok && d.known })
	})
	backupsAt := func(then ...string) func(r *rig) {
		return func(r *rig) {
			up("5")(r)
			r.until("the backups", func() bool { return r.m.backups.loaded })
			r.text()
			r.keys(then...)
		}
	}
	restoreAt := func(then ...string) func(r *rig) {
		return func(r *rig) {
			backupsAt(append(then, "enter")...)(r)
			r.until("the menu", func() bool { return r.m.popup != nil })
			r.pass(time.Second)
			r.keys("down")
			r.pass(time.Second)
			r.keys("enter")
			r.until("the window", func() bool { _, asking := r.m.popup.dialog.(*planning); return !asking })
			r.pass(time.Second)
		}
	}
	withDraft := func(then ...string) func(r *rig) {
		return settingsAt("difficulty", append([]string{"right"}, then...)...)
	}
	step := func(n int, then ...string) func(r *rig) {
		return func(r *rig) {
			r.until("the first step", func() bool { return r.m.ob != nil && r.m.ob.base != nil && r.m.onboardingView() == viewForm })
			for range n {
				r.pass(time.Second)
				r.keys("enter")
				r.until("the step", func() bool { return r.m.ob.planning == nil && !r.m.ob.modsAsking })
			}
			r.keys(then...)
		}
	}
	view := func(v onboardingView) func(r *rig) {
		return func(r *rig) {
			r.until(fmt.Sprint("the view ", v), func() bool { return r.m.ob != nil && r.m.onboardingView() == v })
			r.text()
		}
	}
	install := func(r *rig) {
		step(6, "space", "tab")(r)
		r.pass(time.Second)
		r.keys("enter")
		r.until("the installation", func() bool { return r.m.ob.run != nil })
	}
	// From the first version to the box of the test versions, and back: one more would
	// scroll the text past them.
	downs, ups := []string{"down", "down", "down"}, strings.Fields(strings.Repeat("up ", 3))
	stopped := func(s *service) { s.st.Phase = "stopped" }
	return []place{
		{name: "summary", first: "←→", reach: up()},
		{name: "summary, stopped", serve: stopped, first: "←→", reach: up()},
		{name: "summary, offline", serve: func(s *service) { s.err = errors.New("down") }, first: "←→", reach: func(r *rig) {
			r.until("no service", func() bool { return r.m.failures >= 2 })
		}},
		{name: "tabs, from the console", first: "←→", reach: up("2", "shift+tab")},
		{name: "tabs, on the server", first: "←→", reach: up("right", "right", "right")},
		{name: "tabs, from the settings", first: "←→", reach: settingsAt("server.memory", "shift+tab")},
		{name: "console", text: true, first: "Enter", reach: inConsole(func(r *rig) {})},
		{name: "console, scrolled", text: true, first: "Enter", reach: inConsole(func(r *rig) {
			r.keys("pgup")
			r.until("scrolled", func() bool { return !r.m.console.log.live })
		})},
		{name: "console, filter", text: true, first: "Enter", reach: inConsole(func(r *rig) { r.keys("ctrl+f") })},
		{name: "console, candidates", text: true, first: "Enter", serve: func(s *service) { s.tree = tree(t) }, reach: inConsole(func(r *rig) {
			r.until("the commands", func() bool { return r.m.console.comp.data != nil })
			r.types("whitelist ")
			r.keys("tab")
			r.until("the candidates", func() bool { return r.candidates() != "" })
		})},
		{name: "settings, a value", first: "←→", reach: settingsAt("server.memory")},
		{name: "settings, a number", first: "←→", reach: settingsAt("max-players")},
		{name: "settings, a box", first: "Space", reach: settingsAt("white-list")},
		{name: "settings, a text", text: true, first: "Enter", reach: settingsAt("motd")},
		{name: "settings, the last", first: "Space", reach: settingsAt("ui.mouse")},
		{name: "settings, writing", text: true, first: "Enter", reach: settingsAt("motd", "enter")},
		{name: "settings, a draft", first: "←→", reach: withDraft()},
		{name: "settings, Save", first: "Enter", reach: withDraft("tab")},
		{name: "settings, Discard", first: "Enter", reach: withDraft("tab", "tab")},
		{name: "settings, offline", nofocus: true, first: "1-7", reach: func(r *rig) {
			settingsAt("motd")(r)
			r.s.change(func() { r.s.err = errors.New("down") })
			r.until("offline", func() bool { return !r.m.online() })
		}},
		{name: "settings, failing", nofocus: true, serve: func(s *service) { s.fake().failRead = errors.New("busy") }, reach: func(r *rig) {
			up("7")(r)
			r.until("the error", func() bool { return r.m.settings.err != nil })
		}},
		{name: "players, a person", first: "Enter", serve: func(s *service) { s.roster = someone() }, reach: playersAt("down")},
		{name: "players, Add", first: "Enter", serve: func(s *service) { s.roster = someone() }, reach: playersAt("tab")},
		{name: "players, menu", first: "Enter", serve: func(s *service) { s.roster = someone() }, reach: popup(playersAt("enter"))},
		{name: "players, level", first: "Enter", inside: true, serve: func(s *service) { s.roster = someone() }, reach: popup(func(r *rig) {
			playersAt("enter")(r)
			r.press(r.m.p.T("tui.players.level"))
		})},
		{name: "players, ban", text: true, first: "Enter", serve: func(s *service) { s.roster = someone() }, reach: popup(func(r *rig) {
			playersAt("enter")(r)
			r.press(r.m.p.T("tui.players.ban"))
		})},
		{name: "players, adding", text: true, first: "Enter", serve: func(s *service) { s.roster = someone() }, reach: popup(playersAt("tab", "enter"))},
		{name: "players, apply", first: "Enter", serve: func(s *service) { s.roster = someone() }, reach: toApply(func(*service) {})},
		{name: "players, apply and restart", first: "Enter", harmful: true, serve: func(s *service) { s.roster = someone() }, reach: toApply(func(s *service) {
			s.applied.plan = func(c []api.PlayerChange) api.PlayersPlan { return api.PlayersPlan{Changes: c, Restart: true} }
		})},
		{name: "players, kick", text: true, first: "Enter", harmful: true, serve: func(s *service) { s.roster = someone() }, reach: popup(func(r *rig) {
			playersAt("enter")(r)
			r.press(r.m.p.T("tui.players.kick"))
		})},
		{name: "players, none", nofocus: true, first: "Tab", reach: playersAt()},
		{name: "players, offline", nofocus: true, first: "1-7", serve: func(s *service) { s.roster = someone() }, reach: func(r *rig) {
			playersAt()(r)
			r.s.change(func() { r.s.err = errors.New("down") })
			r.until("offline", func() bool { return !r.m.online() })
		}},
		{name: "backups, a row", first: "Enter", serve: typical, reach: backupsAt("down")},
		{name: "backups, the last row", first: "Enter", serve: typical, reach: backupsAt("end")},
		{name: "backups, Back up now", first: "Enter", serve: typical, reach: backupsAt("tab")},
		{name: "backups, none", nofocus: true, reach: backupsAt()},
		{name: "backups, offline", nofocus: true, serve: typical, reach: func(r *rig) {
			backupsAt()(r)
			r.s.change(func() { r.s.err = errors.New("down") })
			r.until("offline", func() bool { return !r.m.online() })
		}},
		{name: "backups, menu", first: "Enter", serve: typical, reach: popup(backupsAt("enter"))},
		{name: "backups, delete", first: "Enter", serve: typical, reach: func(r *rig) {
			backupsAt("enter")(r)
			r.until("the menu", func() bool { return r.m.popup != nil })
			r.pass(time.Second)
			r.keys("down", "down", "down", "down")
			r.pass(time.Second)
			r.keys("enter")
			r.until("the question", func() bool {
				return strings.Contains(r.text(), "Delete the backup?") || strings.Contains(r.text(), "¿Borrar el backup?")
			})
			r.pass(time.Second)
		}},
		{name: "backups, free room", first: "Enter", serve: typical, reach: func(r *rig) {
			backupsAt()(r)
			r.act(func(m *model) tea.Cmd {
				return m.open(freeAsk{offer: &api.FreeOffer{IDs: []string{r.s.backs().items[2].ID}, Bytes: 401 << 20}})
			})
			r.until("the window", func() bool { return r.m.popup != nil })
			r.pass(time.Second)
		}},
		{name: "backups, running", first: "Enter", serve: func(s *service) {
			typical(s)
			s.st.Operation = &api.Operation{ID: "x", Name: "backup", Step: api.StepCopying, Done: 1 << 20, Total: 5 << 20}
		}, reach: backupsAt("down")},
		{name: "backup follow", first: "Enter", serve: func(s *service) { typical(s); s.waits["backup"] = make(chan struct{}) }, reach: func(r *rig) {
			backupsAt("tab", "enter")(r)
			r.until("the pop-up", func() bool { return r.m.popup != nil })
			r.pass(time.Second)
			r.keys("enter")
			r.until("the backup", func() bool { _, on := r.m.popup.dialog.(*opRun); return on })
			r.pass(time.Second)
		}},
		{name: "backups, new", text: true, first: "Enter", serve: typical, reach: popup(backupsAt("tab", "enter"))},
		{name: "backups, rename", text: true, first: "Enter", serve: named, reach: func(r *rig) {
			backupsAt()(r)
			r.toRename()
		}},
		{name: "restore, a version", text: true, first: "Enter", harmful: true, serve: restorable("26.2"), reach: restoreAt("end")},
		{name: "restore, the same version", first: "Enter", harmful: true, serve: restorable(""), reach: restoreAt()},
		{name: "restore, the box", first: "Space", harmful: true, inside: true, serve: restorable(""), reach: func(r *rig) {
			restoreAt("end")(r)
			r.keys("shift+tab")
		}},
		{name: "restore, blocked", first: "Enter", serve: func(s *service) {
			restorable("26.2")(s)
			s.wordy().restore.NoBackup.Problems = []i18n.Message{msg("backup.no_space", "/var/lib/mcsctl/backups", i18n.Size(2<<30), i18n.Size(1<<30), i18n.Size(2<<30))}
			s.wordy().restore.NoBackup.Free = &api.FreeOffer{IDs: []string{s.backs().items[1].ID}, Bytes: 409 << 20}
		}, reach: restoreAt("end")},
		{name: "delete server", text: true, first: "Enter", harmful: true, serve: func(s *service) {
			s.wordy().remove = api.DeletePlan{Dir: "/var/lib/mcsctl/minecraft", Backups: "/var/lib/mcsctl/backups"}
		}, reach: func(r *rig) {
			up("ctrl+s")(r)
			r.until("the menu", func() bool { return r.m.popup != nil })
			for range len(r.m.popup.dialog.sheet(r.m).buttons) - 1 {
				r.pass(time.Second)
				r.keys("down")
			}
			r.pass(time.Second)
			r.keys("enter")
			r.until("the field", func() bool { return r.m.popup.field })
			r.pass(time.Second)
		}},
		{name: "menu", first: "Enter", reach: popup(up("ctrl+s"))},
		{name: "menu, stopped", serve: stopped, first: "Enter", reach: popup(up("ctrl+s"))},
		{name: "maintenance, begin", text: true, first: "Enter", harmful: true, serve: func(s *service) { s.roster = someone() }, reach: maintenance},
		{name: "maintenance, to agree", text: true, first: "Enter", harmful: true, serve: func(s *service) {
			s.closing.plan = func(bool) api.MaintenancePlan { return asking("maintenance.no_admins") }
		}, reach: maintenance},
		{name: "maintenance, closed", first: "Enter", serve: func(s *service) { s.st.Maintenance = &api.Maintenance{Since: time.Now(), User: "ana"} }, reach: maintenance},
		{name: "maintenance, open", first: "Enter", harmful: true, serve: func(s *service) {
			s.st.Maintenance = &api.Maintenance{Since: time.Now(), User: "ana", Open: true}
		}, reach: maintenance},
		{name: "stop", first: "Enter", harmful: true, reach: popup(func(r *rig) { up()(r); r.ask("stop") })},
		{name: "restart", first: "Enter", harmful: true, reach: popup(func(r *rig) { up()(r); r.ask("restart") })},
		{name: "follow", first: "Enter", serve: func(s *service) { s.waits["stop"] = make(chan struct{}) }, reach: func(r *rig) {
			up()(r)
			r.warns(r.requested("stop"), "stop", "repa", time.Hour)
			r.until("the countdown", func() bool { return len(r.buttons()) == 2 })
			r.pass(time.Second)
		}},
		{name: "force", first: "Enter", harmful: true, serve: func(s *service) {
			s.st.Phase, s.st.StopOverdue, s.st.Since = "stopping", true, time.Now().Add(-5*time.Minute)
		}, reach: popup(func(r *rig) {
			up("ctrl+s", "down")(r)
			r.pass(time.Second)
			r.keys("enter")
			r.until("the question", func() bool { return len(r.buttons()) == 2 })
		})},
		{name: "ended", first: "Enter", serve: func(s *service) {
			s.fails["restart"] = &api.Error{Code: 500, Msgs: []i18n.Message{msg("supervisor.port_in_use", "25565")}}
		}, reach: func(r *rig) {
			up()(r)
			r.m.t.brief = time.Millisecond
			r.requested("restart")
			r.until("the error", func() bool { return strings.Contains(r.text(), "25565") })
			r.pass(time.Second)
		}},
		{name: "unsaved", first: "Enter", reach: popup(withDraft("ctrl+s"))},
		{name: "opening", first: "Enter", reach: popup(settingsAt("online-mode", "space", "ctrl+o"))},
		{name: "step 1", setup: true, first: "Enter", reach: step(0)},
		{name: "step 2", setup: true, first: "Enter", reach: step(1)},
		{name: "step 2, the box", setup: true, first: "Space", reach: step(1, downs...)},
		{name: "step 2, older versions", setup: true, first: "Enter", serve: func(s *service) { withVersions(s, 5000) },
			reach: func(r *rig) {
				step(1, "end")(r)
				r.until("the oldest", func() bool { return r.m.ob.focused(r.m).option == 4999 })
				r.keys("pgup", "pgup")
			}},
		{name: "step 2, test version", setup: true, first: "Enter", reach: popup(func(r *rig) {
			step(1, append(slices.Clone(downs), "space")...)(r)
			r.until("the test versions", func() bool { return r.m.ob.list() != nil })
			r.keys(ups...)
			r.pass(time.Second)
			r.keys("enter")
		})},
		{name: "step 3, Mods", setup: true, first: "Enter", reach: step(2)},
		{name: "step 3, a mod", setup: true, first: "Space", serve: func(s *service) { s.suggest = suggested }, reach: step(2, "shift+tab")},
		{name: "step 3, the search", setup: true, first: "Enter", reach: step(2, "shift+tab")},
		{name: "step 4", setup: true, first: "←→", reach: step(3)},
		{name: "step 5", setup: true, first: "Enter", reach: step(4)},
		{name: "step 5, the other", setup: true, first: "Enter", reach: step(4, "down")},
		{name: "step 5, the name", setup: true, text: true, first: "Enter", reach: step(4, "down", "down")},
		{name: "step 5, hardcore", setup: true, first: "Space", reach: step(4, "down", "down", "down")},
		{name: "step 6", setup: true, first: "←→", reach: step(5)},
		{name: "step 6, keep", setup: true, first: "←→", reach: step(5, "down")},
		{name: "step 6, Next", setup: true, first: "Enter", reach: step(5, "tab")},
		{name: "step 6, Back", setup: true, first: "Enter", reach: step(5, "tab", "tab")},
		{name: "step 7", setup: true, first: "Space", reach: step(6)},
		{name: "step 7, Install", setup: true, first: "Enter", reach: step(6, "tab")},
		{name: "step 7, Back", setup: true, first: "Enter", reach: step(6, "tab", "tab")},
		{name: "loading", setup: true, nofocus: true, serve: func(s *service) {
			s.options = func(string, bool) (api.SetupOptions, error) {
				<-t.Context().Done()
				return api.SetupOptions{}, t.Context().Err()
			}
		}, reach: view(viewLoading)},
		{name: "installing", setup: true, nofocus: true, serve: func(s *service) { s.waits["setup"] = make(chan struct{}) }, reach: install},
		{name: "installed", setup: true, first: "Enter", reach: func(r *rig) {
			install(r)
			r.until("the end", func() bool { return r.m.ob.run.ended })
			r.pass(time.Second)
		}},
		{name: "folder in use", setup: true, nofocus: true, serve: func(s *service) {
			s.st.Setup = api.SetupForeign
			s.options = func(loader string, unstable bool) (api.SetupOptions, error) {
				o := usualOptions(loader, unstable)
				o.State, o.Entries, o.EntryCount = api.SetupForeign, []string{"server.jar", "world"}, 5
				return o, nil
			}
		}, reach: func(r *rig) {
			view(viewForeign)(r)
			r.until("what is in the folder", func() bool { return r.m.ob.base != nil })
		}},
		{name: "interrupted", setup: true, first: "Enter", serve: func(s *service) { s.st.Setup = api.SetupInterrupted }, reach: view(viewInterrupted)},
		{name: "configured", opts: Options{Setup: true}, first: "Enter", reach: view(viewConfigured)},
		{name: "offline", setup: true, nofocus: true, reach: func(r *rig) {
			step(0)(r)
			r.s.change(func() { r.s.err = errors.New("down") })
			view(viewOffline)(r)
		}},
	}
}

// restorable is a service whose restore asks for the version, or for nothing.
func restorable(confirm string) func(s *service) {
	return func(s *service) {
		typical(s)
		s.wordy().restore = api.RestorePlan{Confirm: confirm, Current: &api.Found{}, NoBackup: &api.BackupPlan{}}
	}
}

// where is all that tells where the focus is and what is chosen: two equal ones are the
// same place, with the same values.
func where(r *rig) string {
	m := r.m
	all := fmt.Sprintf("screen %v tabbing %v chosen %v mouse %v quit %v left %v", m.screen, m.tabbing, m.chosen, m.mouse, r.quit, m.left)
	if p := m.popup; p != nil {
		all += fmt.Sprintf(" popup %v %d", reflect.TypeOf(p.dialog), p.focus)
	}
	s := &m.settings
	all += fmt.Sprintf(" setting %s %d backup %s %d player %s %d", s.focus, s.button, m.backups.focus, m.backups.button, m.roster.focus, m.roster.button)
	if s.edit != nil { // what is written is a value once it is in the draft
		all += fmt.Sprintf(" writing %s %q", s.edit.key, s.edit.input.Value())
	}
	c := &m.console
	all += fmt.Sprintf(" console %v %v", c.filtering, c.log.live)
	if o := m.ob; o != nil {
		all += fmt.Sprintf(" step %d %+v", o.step, o.at)
	}
	return all + " " + values(r)
}

// values is what the person has chosen or written, wherever the focus is.
func values(r *rig) string {
	m := r.m
	s := &m.settings
	all := fmt.Sprintf("draft %v", s.draft)
	if p := m.popup; p != nil {
		all += fmt.Sprintf(" word %q", p.input.Value())
		if s := p.dialog.sheet(m); s.box() != nil {
			all += fmt.Sprintf(" box %v", s.box().marked)
		}
	}
	all += fmt.Sprintf(" console %q %q", m.console.input.Value(), m.console.filter.Value())
	if e := s.edit; e != nil { // what is being written, where it is not what there was
		if r, _, ok := s.focused(); !ok || e.input.Value() != s.value(r) {
			all += fmt.Sprintf(" writing %q", e.input.Value())
		}
	}
	if o := m.ob; o != nil {
		all += fmt.Sprintf(" onboarding %v %v %v %v %d %q %v %v", o.loader, o.choice, o.tests, o.open, o.memory,
			o.admin.Value(), o.hardcore, o.eula)
	}
	return all
}

// harmless are the labels of the buttons that a pop-up may begin on.
var harmless = []string{"Close", "Cancel", "Hide", "Wait", "Cerrar", "Cancelar", "Ocultar", "Esperar"}

// The rules of docs/tui-controls.md, in every place of the focus, in both languages and
// at 80x24 and 40x10.
func TestControlsAreConsistent(t *testing.T) {
	t.Parallel()
	letters := strings.Split("abcdefghijklmnopqrstuvwxyzQSY", "")
	for _, pl := range places(t) {
		for _, lang := range []string{"en", "es"} {
			for _, size := range [][2]int{{80, 24}, {40, 10}} {
				t.Run(fmt.Sprintf("%s %s %dx%d", pl.name, lang, size[0], size[1]), func(t *testing.T) {
					t.Parallel()
					open := func() *rig {
						t.Helper()
						s := newService()
						if pl.setup {
							s = newSetupService()
						}
						s.say(numbered(0, 100)...)
						if pl.serve != nil {
							pl.serve(s)
						}
						r := newRigWith(t, s, lang, size[0], size[1], pl.opts)
						pl.reach(r)
						r.text()
						return r
					}
					r := open()
					place := where
					if pl.inside { // what may be written takes the focus back to where it began
						place = values
					}
					here := place(r)
					screen, popup, tabbing := r.m.screen, r.m.popup, r.m.tabbing
					rows := strings.Split(r.text(), "\n")
					bar := strings.Join(strings.Fields(rows[len(rows)-1]), " ")

					// The bar names the key for the focus first. Out of a pop-up how to leave
					// is the last; a pop-up is answered first, and only its keys are named.
					if pl.first != "" && !strings.HasPrefix(bar, pl.first+" ") {
						t.Errorf("the bar begins %q, want %q", bar, pl.first)
					}
					quit := strings.LastIndex(bar, "Ctrl+C")
					switch {
					case popup != nil && quit >= 0:
						t.Errorf("Ctrl+C in a pop-up: %q", bar)
					case popup == nil && (quit < 0 || strings.Contains(bar[quit:], "  ") || strings.Count(bar[quit:], "+") != 1):
						t.Errorf("Ctrl+C is not the last in %q", bar)
					}
					// In the Console, where Tab completes, the way out to the tabs is always named.
					if screen == console && popup == nil && !tabbing && !strings.Contains(bar, "Shift+Tab") {
						t.Errorf("no way out of the Console in %q", bar)
					}
					r.fits(size[0], size[1])

					// No two keys of the bar say the same, as "Enter volver" and "Esc volver".
					{
						plainRows := strings.Split(r.plain(), "\n")
						said := map[string]bool{}
						for _, h := range strings.Split(strings.TrimSpace(plainRows[len(plainRows)-1]), "  ") {
							_, label, _ := strings.Cut(strings.TrimSpace(h), " ")
							if label != "" && said[label] {
								t.Errorf("%q twice in %q", label, plainRows[len(plainRows)-1])
							}
							said[label] = true
						}
					}

					// On every step of the onboarding the bar names the way on, right after
					// the key for the focus: Enter where it goes on, or Tab to the button.
					if screen == onboarding && popup == nil && r.m.onboardingView() == viewForm {
						hints := r.m.onboardingHints(viewForm, r.m.ob.hidden)
						// In colour and without it, where the keys are parted by more room.
						plainRows := strings.Split(r.plain(), "\n")
						plainBar := strings.Join(strings.Fields(plainRows[len(plainRows)-1]), " ")
						named := func(h hint) bool {
							in := func(bar string) bool { // in full, as it may not read as something else
								return strings.Contains(bar, h.key+" "+h.label) || h.do == setupNext && h.short != "" && strings.Contains(bar, h.key+" "+h.short)
							}
							return in(bar) && in(plainBar)
						}
						onward := func(h hint) bool {
							switch h.do {
							case setupNext:
								return h.label != r.m.p.T("tui.back")
							case setupZone, setupLess:
								return h.keep
							}
							return false
						}
						if !slices.ContainsFunc(hints[:min(2, len(hints))], func(h hint) bool { return onward(h) && named(h) }) {
							t.Errorf("no way on in %q, or without colour in %q", bar, plainBar)
						}
					}

					// The focus is seen: the cursor where letters are written, else what is
					// marked. A pop-up begins on a harmless button, and is red only if its
					// buttons act on the server.
					if !pl.nofocus {
						rows := strings.Split(r.plain(), "\n")
						seen := rows[1:]
						if tabbing && popup == nil {
							seen = rows[:1]
						}
						if pl.text && popup == nil {
							if r.m.page().cursor == nil {
								t.Errorf("no cursor\n%s", strings.Join(rows, "\n"))
							}
						} else if !slices.ContainsFunc(seen, func(row string) bool { return strings.Contains(row, "[") }) {
							t.Errorf("the focus is not seen\n%s", strings.Join(rows, "\n"))
						}
					}
					if popup != nil {
						sheet := popup.dialog.sheet(r.m)
						begin := 0
						if sheet.field != nil {
							begin = onField
						}
						if !pl.inside && popup.focus != begin || !slices.Contains(harmless, sheet.buttons[0].label) || sheet.buttons[0].danger {
							t.Errorf("it begins on %d: %+v", popup.focus, sheet.buttons)
						}
						danger := slices.ContainsFunc(sheet.buttons, func(b button) bool { return b.danger })
						if sheet.danger != pl.harmful || !sheet.menu && danger != pl.harmful {
							t.Errorf("red %v, a red button %v, want %v", sheet.danger, danger, pl.harmful)
						}
					}

					// Tab never changes the tab, nor the one chosen in the tab bar, nor closes
					// a pop-up.
					chosen := r.m.chosen
					for range 3 {
						r.keys("tab")
						if r.m.screen != screen || r.m.chosen != chosen && r.m.chosen != screen || (popup == nil) != (r.m.popup == nil) {
							t.Fatalf("Tab goes from %s to %v\n%s", here, r.m.screen, r.text())
						}
					}

					// Moving never changes a value. In the Console, ↑↓ bring back what was
					// written and Tab completes it: they are its exception.
					for _, key := range []string{"down", "up", "tab", "shift+tab"} {
						if screen == console && popup == nil && !tabbing && key != "shift+tab" {
							continue
						}
						r = open()
						before := values(r)
						for range 30 {
							r.keys(key)
							if got := values(r); got != before {
								t.Fatalf("%s changes\n%s\nto\n%s", key, before, got)
							}
						}
					}

					// ↑↓ never take the focus to a button, nor out of the content.
					if popup == nil && screen != console {
						for _, key := range []string{"down", "up"} {
							r = open()
							buttons := r.m.settings.button
							var on bool
							if r.m.ob != nil {
								on = r.m.ob.focused(r.m).onButtons()
							}
							for range 30 {
								r.keys(key)
							}
							if r.m.settings.button != buttons || r.m.tabbing != tabbing || r.m.screen != screen {
								t.Errorf("%s goes to a button or out: %s", key, where(r))
							}
							if r.m.ob != nil && !on && r.m.ob.focused(r.m).onButtons() {
								t.Errorf("%s goes to a button: %s", key, where(r))
							}
						}
					}

					// From any focus every line of the content can be reached: ↑ and PgUp
					// reach its top, and ↓ and PgDn its end, also past the first and the last
					// that take the focus.
					if popup == nil && screen != console && !tabbing {
						above := "↑ " + r.m.p.T("tui.settings.more_above")
						below := "↓ " + r.m.p.T("tui.settings.more_below")
						for _, way := range [][2]string{{"up", above}, {"pgup", above}, {"down", below}, {"pgdown", below}} {
							r = open()
							for range 60 {
								r.keys(way[0])
							}
							if text := r.plain(); strings.Contains(text, way[1]) {
								t.Errorf("%s does not reach %q\n%s", way[0], way[1], text)
							}
						}
					}

					// Shift+Tab leads to the tab bar from anywhere in a tab.
					if popup == nil && screen != onboarding {
						r = open()
						for range 5 {
							r.keys("shift+tab")
						}
						if !r.m.tabbing || r.m.screen != screen {
							t.Errorf("Shift+Tab: %s", where(r))
						}
					}

					// Esc never changes the tab, nor quits, nor drops the draft.
					r = open()
					draft := len(r.m.settings.draft)
					for range 3 {
						r.keys("esc")
						if r.m.screen != screen || r.quit || r.m.left || len(r.m.settings.draft) != draft {
							t.Fatalf("Esc goes from %s to %s", here, where(r))
						}
					}

					// Ctrl+T turns the mouse off and on, wherever the focus is, and changes
					// nothing else.
					r = open()
					mouse := r.m.mouse
					r.keys("ctrl+t")
					if r.m.mouse == mouse {
						t.Errorf("Ctrl+T: the mouse is still %v", mouse)
					}
					r.keys("ctrl+t")
					if got := place(r); got != here {
						t.Errorf("Ctrl+T twice moves it from\n%s\nto\n%s", here, got)
					}

					// In a pop-up Ctrl+C does nothing: the pop-up is answered first.
					if popup != nil {
						r = open()
						r.keys("ctrl+c")
						if got := place(r); got != here || r.quit || r.m.leaving {
							t.Errorf("Ctrl+C in a pop-up: %s", got)
						}
					}

					// Letters do nothing where they are not written: no change, and nothing
					// to do later. Neither do digits, where there are no tabs to go to.
					if !pl.text {
						r = open()
						keys := letters
						if popup != nil || screen == onboarding {
							keys = append(slices.Clone(letters), strings.Split("0123456789", "")...)
						}
						for _, l := range keys {
							if _, cmd := r.m.Update(press(l)); cmd != nil {
								t.Errorf("%q gives something to do", l)
							}
						}
						if got := place(r); got != here {
							t.Errorf("letters move it from\n%s\nto\n%s", here, got)
						}
					}

					// Digits go to the tabs where there are tabs, unless there is a draft to
					// save first; where letters are written, they are written.
					switch {
					case pl.text && popup == nil:
						r = open()
						before := where(r)
						r.keys("7")
						if where(r) == before || r.m.screen != screen || r.m.tabbing {
							t.Errorf("7 is not written: %s", where(r))
						}
					case popup == nil && screen != onboarding:
						r = open()
						r.keys("2")
						if len(r.m.settings.draft) > 0 && screen == settingsTab {
							if r.m.popup == nil {
								t.Errorf("2 leaves a draft without asking: %s", where(r))
							}
						} else if r.m.screen != console || r.m.tabbing {
							t.Errorf("2 does not open the Console: %s", where(r))
						}
					}

					// A field to write in takes what is typed at once, and never traps the focus:
					// ↑↓, Tab and Shift+Tab leave it, and Esc undoes what was written, or
					// goes back. Only the Console has its own ↑↓ and Tab. In a step of the
					// onboarding no zone comes before the content, so there Shift+Tab may do
					// nothing, but it is never written.
					if pl.text && popup == nil && screen != console {
						focus := func(r *rig) string { return strings.TrimSuffix(where(r), " "+values(r)) }
						for _, key := range []string{"up", "down", "tab", "shift+tab", "esc"} {
							r = open()
							before, at := values(r), focus(r)
							r.keys("a", "b")
							if values(r) == before {
								t.Fatalf("ab is not written: %s", where(r))
							}
							if key == "shift+tab" && screen == onboarding {
								typed := values(r)
								if r.keys(key); focus(r) == at && values(r) != typed {
									t.Errorf("Shift+Tab is written: %s", where(r))
								}
								continue
							}
							left := false
							for range 2 {
								r.keys(key)
								if focus(r) != at || values(r) == before {
									left = true
									break
								}
							}
							if !left {
								t.Errorf("%s does not leave nor undo: %s", key, where(r))
							}
						}
					}

					// A pop-up does not go round: one key too many stays on the last button.
					if popup != nil {
						r = open()
						sheet := r.m.popup.dialog.sheet(r.m)
						last, first := len(sheet.buttons)-1, sheet.stops()[0]
						left, right := first, last
						if r.m.popup.free {
							left, right = onField, onField // they move along the text
						}
						for _, tt := range []struct {
							key  string
							want int
						}{
							{"right", right},
							{"left", left},
							{"tab", last},
							{"shift+tab", first},
							{"down", last},
							{"up", first},
						} {
							for range len(sheet.stops()) + 1 {
								r.keys(tt.key)
							}
							if r.m.popup == nil || r.m.popup.focus != tt.want {
								t.Errorf("%s: on %s", tt.key, where(r))
							}
						}
					}
				})
			}
		}
	}
}

// plain is the screen as a terminal without colours draws it, where the focus is marked.
func (r *rig) plain() string {
	r.send(tea.ColorProfileMsg{Profile: colorprofile.ASCII})
	return ansi.Strip(r.raw())
}
