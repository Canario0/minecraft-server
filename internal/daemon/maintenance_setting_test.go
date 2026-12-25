// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/roster"
)

// whitelistNote is the note of the setting white-list, or "".
func (r *running) whitelistNote() string {
	for _, it := range r.settings().Items {
		if it.Key == "white-list" {
			return it.Note.Key
		}
	}
	return ""
}

func TestWhitelistSettingDuringMaintenance(t *testing.T) {
	t.Parallel()
	ways := map[string]func(t *testing.T, r *running, value bool){
		"one": func(t *testing.T, r *running, value bool) { must(t, r.set("white-list", fmt.Sprint(value))) },
		"several": func(t *testing.T, r *running, value bool) {
			must(t, r.setAll(map[string]string{"motd": "New", "white-list": fmt.Sprint(value), "ui.mouse": "true"}))
		},
		"the file": func(t *testing.T, r *running, value bool) {
			r.saveProperties(t, fmt.Sprintf("white-list=%v", !value), fmt.Sprintf("white-list=%v\nmotd=New", value))
		},
	}
	for name, save := range ways {
		for _, value := range []bool{false, true} {
			for _, stopped := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %v, stopped %v", name, value, stopped), func(t *testing.T) {
					t.Parallel()
					m, r := maintained{on: !value, enforced: true, stopped: stopped, playing: []string{"Ana"}}.boot(t)
					r.close()
					if got := values(r.settings())["white-list"]; got != fmt.Sprint(!value) {
						t.Errorf("before it is %s", got)
					}
					save(t, r, value)
					m.wantWhitelist(true)
					m.wantListed("Ana", "Luis")
					note := ""
					if value {
						note = "settings.enforced"
					}
					if got := values(r.settings())["white-list"]; got != fmt.Sprint(value) || r.whitelistNote() != note || r.roster().Whitelist != value {
						t.Errorf("shown %s, %q", got, r.whitelistNote())
					}
					if f, err := r.SettingsFile(t.Context(), api.SettingsProperties); err != nil || !strings.Contains(f.Content, fmt.Sprintf("white-list=%v\n", value)) {
						t.Errorf("the file shows %v, %v", f.Content, err)
					}
					for _, key := range r.status().Pending {
						if key == "white-list" {
							t.Error("it waits for a restart")
						}
					}
					if stopped {
						must(t, r.Start(t.Context()))
					} else {
						must(t, r.Restart(t.Context(), api.StopOptions{}))
					}
					m.wantWhitelist(true)
					m.wantListed("Ana", "Luis")
					if name != "one" && !strings.Contains(m.properties(), "motd=New") {
						t.Errorf("the rest is not saved:\n%s", m.properties())
					}
					r.open()
					if value { // the administrators go in with it
						m.wantOpen(true, "Luis")
					} else {
						m.wantOpen(false)
					}
					m.maintenanceEvents()
				})
			}
		}
	}
}

// What is saved without touching the setting leaves it, also if the file has the one of now.
func TestOtherSettingsDuringMaintenance(t *testing.T) {
	t.Parallel()
	m, r := maintained{}.boot(t)
	r.close()
	r.saveProperties(t, "enable-query=false", "enable-query=false\nmotd=New")
	must(t, r.set("max-players", "10"))
	m.wantWhitelist(true)
	if !strings.Contains(m.properties(), "motd=New\n") || !strings.Contains(m.properties(), "max-players=10\n") {
		t.Errorf("not saved:\n%s", m.properties())
	}
	r.open()
	m.wantOpen(false)
}

func TestWhitelistSettingWithTheServerOpen(t *testing.T) {
	t.Parallel()
	m, r := maintained{}.boot(t)
	r.close()
	r.inTheGame("whitelist off")
	eventually(t, "it is open", func() bool { return r.status().Maintenance.Open })
	must(t, r.set("white-list", "true"))
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	m.wantWhitelist(false)
	r.open()
	m.wantOpen(true, "Luis")
}

func TestPendingWhitelistGoesToTheEnd(t *testing.T) {
	t.Parallel()
	for _, value := range []bool{false, true} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			t.Parallel()
			m, r := maintained{on: !value}.boot(t)
			must(t, r.set("white-list", fmt.Sprint(value)))
			r.close()
			if got := values(r.settings())["white-list"]; got != fmt.Sprint(value) || r.roster().Whitelist != value {
				t.Errorf("shown %s", got)
			}
			must(t, r.Restart(t.Context(), api.StopOptions{}))
			m.wantWhitelist(true)
			m.wantListed("Ana", "Luis")
			r.open()
			if value { // as the restart that it waited for would do
				m.wantOpen(true, "Luis")
			} else {
				m.wantOpen(false)
			}
		})
	}
}

// All of them are saved, or none.
func TestWhitelistSettingThatCannotBeSaved(t *testing.T) {
	t.Parallel()
	m, r := maintained{stopped: true, prepare: func(m *machine) {
		m.o.rename = func(from, to string) error {
			if filepath.Base(to) == "server.properties" {
				return errors.New("no")
			}
			return os.Rename(from, to)
		}
	}}.boot(t)
	r.close()
	before := m.properties()
	if err := r.setAll(map[string]string{"motd": "New", "white-list": "true"}); err == nil {
		t.Error("it was saved")
	}
	if got := values(r.settings())["white-list"]; got != "false" || m.properties() != before || m.addedBy(me(t), "Luis") != 0 {
		t.Errorf("now %s\n%s", got, m.properties())
	}
	r.open()
	m.wantOpen(false)
}

// A save that ended between its files is undone at the next start, also for the saved value.
func TestWhitelistSettingInterrupted(t *testing.T) {
	t.Parallel()
	m, r := maintained{stopped: true}.boot(t)
	r.close()
	old, err := os.ReadFile(m.maintenancePath())
	must(t, err)
	must(t, r.set("white-list", "true"))
	edited, err := os.ReadFile(m.maintenancePath())
	must(t, err)
	r.shutdown()
	sum := sha256.Sum256(edited)
	beside := func(path, mark, text string) {
		must(t, os.WriteFile(filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+mark+"0123456789abcdef"), []byte(text), 0o600))
	}
	beside(m.maintenancePath(), ".saving-placed-", hex.EncodeToString(sum[:]))
	beside(m.maintenancePath(), ".saving-old-", string(old))
	properties := filepath.Join(m.p.ServerDir, "server.properties")
	beside(properties, ".saving-new-", m.properties()+"motd=New\n")
	beside(properties, ".saving-old-", m.properties())
	r = m.boot()
	r.until("stopped")
	r.free()
	if got := values(r.settings())["white-list"]; got != "false" {
		t.Errorf("white-list is %s", got)
	}
	r.open()
	m.wantOpen(false)
}

// The list and the setting have been read already to be put in their place.
func TestWhitelistSettingWhileItCloses(t *testing.T) {
	t.Parallel()
	var now atomic.Pointer[running]
	var saved []error
	m, r := maintained{prepare: func(m *machine) {
		m.o.cut = func(step string) bool {
			if r := now.Load(); step == "maintenance:listed" && r != nil {
				saved = append(saved, r.set("white-list", "true"))
			}
			return false
		}
	}}.boot(t)
	now.Store(r)
	r.close()
	r.open()
	if len(saved) != 2 {
		t.Fatalf("tried %d times", len(saved))
	}
	for _, err := range saved {
		if !isBusy(err) {
			t.Errorf("got %v", err)
		}
	}
	m.wantOpen(false)
	m.wantListed("Ana", "Eva")
	if strings.Contains(m.list(roster.WhitelistFile), "Luis") {
		t.Error("the administrators were added")
	}
}

// A page has the saved value, so one from before a change of it is old, also across the
// beginning and the end of maintenance.
func TestStalePagesDuringMaintenance(t *testing.T) {
	t.Parallel()
	page := func(t *testing.T, r *running) api.SettingsFile {
		t.Helper()
		f, err := r.SettingsFile(t.Context(), api.SettingsProperties)
		must(t, err)
		return f
	}
	save := func(t *testing.T, r *running, f api.SettingsFile) error {
		f.Content += "motd=New\n"
		return r.SaveSettingsFile(t.Context(), f)
	}
	changed := api.First(api.ErrSettingsChanged).Key
	for _, value := range []bool{false, true} { // the one that is saved meanwhile
		for _, stopped := range []bool{false, true} {
			run := func(name string, f func(t *testing.T, m *machine, r *running)) {
				t.Run(fmt.Sprintf("%s, %v, stopped %v", name, value, stopped), func(t *testing.T) {
					t.Parallel()
					m, r := maintained{on: !value, enforced: true, stopped: stopped}.boot(t) // or the setting would turn that on too
					f(t, m, r)
				})
			}
			kept := func(t *testing.T, m *machine, r *running) {
				t.Helper()
				if got := values(r.settings())["white-list"]; got != fmt.Sprint(value) || strings.Contains(m.properties(), "motd=New") {
					t.Errorf("white-list is %s\n%s", got, m.properties())
				}
			}
			run("during it", func(t *testing.T, m *machine, r *running) {
				r.close()
				f := page(t, r)
				must(t, r.set("white-list", fmt.Sprint(value)))
				wantKey(t, save(t, r, f), changed)
				kept(t, m, r)
				must(t, save(t, r, page(t, r)))
			})
			run("across the end", func(t *testing.T, m *machine, r *running) {
				r.close()
				f, s := page(t, r), r.settings()
				must(t, r.set("white-list", fmt.Sprint(value)))
				r.open()
				wantKey(t, save(t, r, f), changed)
				wantKey(t, r.SetSettings(t.Context(), api.SettingsChanges{Values: map[string]string{"motd": "New"}, Properties: s.Properties}), changed)
				kept(t, m, r)
				m.wantWhitelist(value)
			})
			run("across the beginning", func(t *testing.T, m *machine, r *running) {
				f := page(t, r)
				r.close()
				must(t, r.set("white-list", fmt.Sprint(value)))
				wantKey(t, save(t, r, f), changed)
				kept(t, m, r)
			})
			run("only the setting", func(t *testing.T, m *machine, r *running) {
				r.close()
				s := r.settings()
				must(t, r.set("white-list", fmt.Sprint(value)))
				old := api.SettingChange{Key: "white-list", Value: fmt.Sprint(!value), Revision: s.Properties}
				wantKey(t, r.SetSetting(t.Context(), old), changed)
				kept(t, m, r)
			})
		}
	}
}

// What was not seen in the page is no reason to refuse it.
func TestPageDuringMaintenanceDoesNotSeeTheTemporaryValue(t *testing.T) {
	t.Parallel()
	m, r := maintained{stopped: true}.boot(t)
	before := r.settings().Properties
	r.close()
	if got := r.settings().Properties; got != before {
		t.Error("the revision changed, and what is shown did not")
	}
	f, err := r.SettingsFile(t.Context(), api.SettingsProperties)
	if err != nil || f.Revision != before {
		t.Errorf("the file has %s, %v", f.Revision, err)
	}
	m.wantWhitelist(true)
}
