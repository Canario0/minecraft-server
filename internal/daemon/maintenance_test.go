// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/roster"
)

// friendsIn is a whitelist with Ana, one of the administrators of twoOps, and Eva.
const friendsIn = `[{"uuid":"1","name":"Ana"},{"uuid":"3","name":"Eva","note":"since the beginning"}]`

// maintained is a server with friendsIn and twoOps, where those play. It runs, or is stopped.
type maintained struct {
	on, enforced, stopped bool
	playing               []string
	prepare               func(m *machine) // before the service begins; may be nil
}

func (c maintained) boot(t *testing.T) (*machine, *running) {
	t.Helper()
	m := newMachine(t)
	newGame(t, m, c.playing...)
	m.writeConfig("[server]\nwarn_players = \"0s\"\n[ui]\nlanguage = \"en\"\n")
	m.replaceProperty("enforce-whitelist=true", fmt.Sprintf("enforce-whitelist=%v", c.enforced))
	m.replaceProperty("white-list=true", fmt.Sprintf("white-list=%v", c.on))
	m.writeList(roster.OpsFile, twoOps)
	m.writeList(roster.WhitelistFile, friendsIn)
	phase := "running"
	if c.stopped {
		m.saveState(stoppedNow(t))
		phase = "stopped"
	}
	if c.prepare != nil {
		c.prepare(m)
	}
	r := m.boot()
	r.until(phase)
	r.free()
	return m, r
}

func (r *running) maintenance(req api.MaintenanceRequest) (ps []api.Progress, err error) {
	err = r.d.SetMaintenance(r.t.Context(), "ana", req, func(p api.Progress) { ps = append(ps, p) })
	return ps, err
}

func (r *running) close() {
	r.t.Helper()
	_, err := r.maintenance(api.MaintenanceRequest{On: true, Reason: "new disk"})
	must(r.t, err)
}

func (r *running) open() {
	r.t.Helper()
	_, err := r.maintenance(api.MaintenanceRequest{})
	must(r.t, err)
}

func (m *machine) maintenancePath() string {
	return filepath.Join(m.p.ServerDir, ".mcsctl", "maintenance.json")
}

func (m *machine) wantInside(want ...string) {
	m.t.Helper()
	data, err := os.ReadFile(filepath.Join(m.p.ServerDir, "players.txt"))
	must(m.t, err)
	if got := strings.Fields(string(data)); !slices.Equal(got, want) {
		m.t.Errorf("inside %q, want %q", got, want)
	}
}

func (m *machine) wantWhitelist(on bool) {
	m.t.Helper()
	if !strings.Contains(m.properties(), fmt.Sprintf("white-list=%v\n", on)) {
		m.t.Errorf("the whitelist is not %v:\n%s", on, m.properties())
	}
}

// wantClosed checks that only the administrators can join, and that the rest is kept.
func (m *machine) wantClosed() {
	m.t.Helper()
	m.wantWhitelist(true)
	m.wantListed("Ana", "Luis")
	if data, err := os.ReadFile(m.maintenancePath()); err != nil || !strings.Contains(string(data), "since the beginning") || !strings.Contains(string(data), `"phase": "closed"`) {
		m.t.Errorf("saved %s, %v", data, err)
	}
}

// wantOpen checks that the server is as it was, with those also in the whitelist.
func (m *machine) wantOpen(on bool, more ...string) {
	m.t.Helper()
	m.wantWhitelist(on)
	names := append([]string{"Ana", "Eva"}, more...)
	slices.Sort(names)
	m.wantListed(names...)
	if list := m.list(roster.WhitelistFile); !strings.Contains(list, "since the beginning") {
		m.t.Errorf("a field is lost: %s", list)
	}
	if _, err := os.Lstat(m.maintenancePath()); !os.IsNotExist(err) {
		m.t.Errorf("the copy is still there: %v", err)
	}
}

// maintenanceEvents are the details of the history of maintenance mode, the oldest first.
func (m *machine) maintenanceEvents() (details []string) {
	for _, e := range m.state().Get().History {
		if e.Action == opMaintenance {
			details = append(details, e.User+" "+e.Detail)
		}
		if e.Action == actionGame {
			m.t.Errorf("taken for a change from the game: %+v", e)
		}
	}
	slices.Reverse(details)
	return details
}

func TestMaintenanceClosesAndOpens(t *testing.T) {
	t.Parallel()
	for _, c := range []maintained{{}, {on: true}, {enforced: true}, {on: true, enforced: true}} {
		t.Run(fmt.Sprintf("on %v, enforced %v", c.on, c.enforced), func(t *testing.T) {
			t.Parallel()
			c.playing = []string{"Ana", "Eva", "Max"}
			m, r := c.boot(t)
			ps, err := r.maintenance(api.MaintenanceRequest{On: true, Reason: " new disk: ¡ñ! "})
			must(t, err)
			if !slices.Equal(did(ps), []string{"maintenance.closed"}) {
				t.Errorf("said %q", did(ps))
			}
			m.wantClosed()
			m.wantInside("Ana")
			for _, name := range []string{"Eva", "Max"} {
				if !strings.Contains(m.logsOfMinecraft(), name+" lost connection: new disk: ¡ñ!\n") {
					t.Errorf("%s did not read why:\n%s", name, m.logsOfMinecraft())
				}
			}
			if s := r.status().Maintenance; s == nil || s.User != "ana" || s.Reason != "new disk: ¡ñ!" || s.Since.IsZero() || s.Open {
				t.Errorf("status %+v", s)
			}
			_, err = r.maintenance(api.MaintenanceRequest{On: true})
			wantKey(t, err, "maintenance.already")

			must(t, r.Restart(t.Context(), api.StopOptions{}))
			m.wantClosed()

			ps, err = r.maintenance(api.MaintenanceRequest{})
			must(t, err)
			if !slices.Equal(did(ps), []string{"maintenance.opened"}) {
				t.Errorf("said %q", did(ps))
			}
			m.wantOpen(c.on)
			m.wantInside("Ana")
			if st := r.status(); st.Maintenance != nil || st.Pending != nil {
				t.Errorf("status %+v, pending %q", st.Maintenance, st.Pending)
			}
			if got := m.maintenanceEvents(); !slices.Equal(got, []string{"ana on: new disk: ¡ñ!", "ana off"}) {
				t.Errorf("history %q", got)
			}
			_, err = r.maintenance(api.MaintenanceRequest{})
			wantKey(t, err, "maintenance.none")
			must(t, r.Restart(t.Context(), api.StopOptions{}))
			m.wantOpen(c.on)
		})
	}
}

func TestMaintenanceStopped(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint("on ", on), func(t *testing.T) {
			t.Parallel()
			m, r := maintained{on: on, stopped: true}.boot(t)
			r.close()
			m.wantClosed()
			if r.status().Phase != "stopped" {
				t.Error("it was started")
			}
			must(t, r.Start(t.Context()))
			m.wantClosed()
			must(t, r.Stop(t.Context(), api.StopOptions{}))
			r.open()
			m.wantOpen(on)
			must(t, r.Start(t.Context()))
			m.wantOpen(on)
			if got := m.maintenanceEvents(); !slices.Equal(got, []string{"ana on: new disk", "ana off"}) {
				t.Errorf("history %q", got)
			}
		})
	}
}

func TestMaintenanceCancelled(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Ana", "Eva"}}.boot(t)
	properties := m.properties()
	long := time.Hour
	done := make(chan error, 1)
	go func() {
		_, err := r.maintenance(api.MaintenanceRequest{ID: "m-1", On: true, Reason: "new disk", Warn: &long})
		done <- err
	}()
	warning(t, r)
	must(t, r.Cancel(t.Context(), "m-1"))
	wantKey(t, <-done, keyCancelled)
	m.wantTold("[Server] Maintenance in 60 minutes: only administrators will be able to stay: new disk", "[Server] Cancelled: there will be no maintenance now")
	m.wantInside("Ana", "Eva")
	m.wantOpen(false)
	if m.properties() != properties || m.list(roster.WhitelistFile) != friendsIn || r.status().Maintenance != nil {
		t.Error("something changed")
	}
}

func TestMaintenanceWarns(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Eva"}}.boot(t)
	m.writeConfig("[server]\nwarn_players = \"1000s\"\n[ui]\nlanguage = \"en\"\n")
	eventually(t, "the setting", func() bool { return r.d.settings.current().Server.WarnPlayers == 1000*time.Second })
	_, err := r.maintenance(api.MaintenanceRequest{On: true, Now: true})
	must(t, err)
	m.wantTold("[Server] Maintenance now: only administrators can stay")
	if !strings.Contains(m.logsOfMinecraft(), "Eva lost connection: The server is in maintenance\n") {
		t.Errorf("without a reason:\n%s", m.logsOfMinecraft())
	}
	less := -time.Second
	_, err = r.maintenance(api.MaintenanceRequest{On: true, Warn: &less})
	wantCode(t, err, 400, api.First(err).Key)
}

func TestWhoComesBackIsKickedAgain(t *testing.T) {
	t.Parallel()
	back := 0
	m, r := maintained{playing: []string{"Ana", "Eva"}, prepare: func(m *machine) {
		m.o.cut = func(step string) bool {
			if step == "maintenance:kicked:Eva" && back < 1 || step == "maintenance:on" {
				back++
				m.game.have("Ana", "Eva")
			}
			return false
		}
	}}.boot(t)
	r.close()
	m.wantClosed()
	m.wantInside("Ana")
	if back != 2 {
		t.Errorf("back %d times", back)
	}
}

func TestWhoIsAnAdministrator(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"New_Ana", "Luis", ".Bed"}, prepare: func(m *machine) {
		// Ana has another name now, and somebody else has that of Luis.
		m.writeList(roster.KnownFile, `[{"uuid":"1","name":"New_Ana","expiresOn":"`+future+`"},{"uuid":"8","name":"Luis","expiresOn":"`+future+`"}]`)
		m.writeList(roster.OpsFile, strings.TrimSuffix(twoOps, "]")+`,{"uuid":"4","name":".Bed","level":4}]`)
	}}.boot(t)
	r.close()
	m.wantInside("New_Ana", ".Bed")
	if list := m.list(roster.WhitelistFile); !strings.Contains(list, ".Bed") {
		t.Errorf("an administrator with an odd name is left out: %s", list)
	}
}

func TestNobodyKnownStillCloses(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Ana, the Great"}, prepare: func(m *machine) { m.o.rosterWait = 100 * time.Millisecond }}.boot(t)
	ps, err := r.maintenance(api.MaintenanceRequest{On: true})
	must(t, err)
	if len(ps) != 2 || ps[0].Warning.Key != "maintenance.players_unknown" {
		t.Errorf("said %+v", ps)
	}
	m.wantClosed()
}

func TestNoAdministratorsHasToBeAgreed(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Eva"}, prepare: func(m *machine) { m.writeList(roster.OpsFile, "[]") }}.boot(t)
	plan, err := r.d.MaintenancePlan(t.Context(), true)
	must(t, err)
	if !slices.Equal(problemKeys(plan.Asks), []string{"maintenance.no_admins"}) || plan.Players == nil || !slices.Equal(plan.Players.Names, []string{"Eva"}) {
		t.Errorf("plan %+v", plan)
	}
	_, err = r.maintenance(api.MaintenanceRequest{On: true})
	wantKey(t, err, "maintenance.asks")
	m.wantInside("Eva")
	m.wantOpen(false)
	_, err = r.maintenance(api.MaintenanceRequest{On: true, Agreed: true})
	must(t, err)
	m.wantInside()
	m.wantListed()
	r.open()
	m.wantOpen(false)
}

func TestOpeningThatDisconnectsAdministratorsHasToBeAgreed(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true, enforced: true, playing: []string{"Ana"}}.boot(t)
	r.close()
	if plan, err := r.d.MaintenancePlan(t.Context(), false); err != nil || plan.Asks != nil {
		t.Errorf("Luis does not play: %+v, %v", plan, err)
	}
	m.game.have("Ana", "Luis")
	plan, err := r.d.MaintenancePlan(t.Context(), false)
	must(t, err)
	if want := []i18n.Message{message("maintenance.admins_out", "Luis")}; len(plan.Asks) != 1 || plan.Asks[0].Key != want[0].Key || !slices.Equal(plan.Asks[0].Args, want[0].Args) {
		t.Errorf("asks %+v", plan.Asks)
	}
	_, err = r.maintenance(api.MaintenanceRequest{})
	wantKey(t, err, "maintenance.asks")
	m.wantClosed()
	_, err = r.maintenance(api.MaintenanceRequest{Agreed: true})
	must(t, err)
	m.wantOpen(true)
	m.wantInside("Ana")
}

func TestUnreadableListsStopMaintenance(t *testing.T) {
	t.Parallel()
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprint("stopped ", stopped), func(t *testing.T) {
			t.Parallel()
			m, r := maintained{playing: []string{"Ana", "Eva"}, stopped: stopped}.boot(t)
			refused := func(on bool, path string) {
				t.Helper()
				good, err := os.ReadFile(path)
				if err != nil {
					must(t, os.MkdirAll(filepath.Dir(path), 0o750))
				}
				must(t, os.WriteFile(path, []byte("[{"), 0o600))
				before := m.properties()
				_, asked := r.d.MaintenancePlan(t.Context(), on)
				_, done := r.maintenance(api.MaintenanceRequest{On: on, Agreed: true})
				for _, err := range []error{asked, done} {
					if err == nil || !strings.Contains(err.Error(), path) {
						t.Errorf("%s, on %v: %v", path, on, err)
					}
				}
				if got, err := os.ReadFile(path); err != nil || string(got) != "[{" || m.properties() != before {
					t.Errorf("%s was touched: %s, %v", path, got, err)
				}
				if good == nil {
					if !slices.Contains(warningKeys(r.status()), "maintenance.unreadable") {
						t.Error("the status does not say it")
					}
					must(t, os.Remove(path))
				} else {
					must(t, os.WriteFile(path, good, 0o600))
				}
			}
			lists := []string{filepath.Join(m.p.ServerDir, roster.OpsFile), filepath.Join(m.p.ServerDir, roster.WhitelistFile)}
			for _, path := range append(lists, m.maintenancePath()) {
				refused(true, path)
			}
			m.wantOpen(false)
			m.wantInside("Ana", "Eva")
			r.close()
			for _, path := range lists {
				refused(false, path)
			}
			m.wantClosed()
			r.open()
			m.wantOpen(false)
		})
	}
}

func TestOpenedFromTheGameStaysOpen(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Ana"}}.boot(t)
	r.close()
	_, err := r.Command(t.Context(), "whitelist off")
	must(t, err)
	opened := func() bool { s := r.status().Maintenance; return s != nil && s.Open }
	eventually(t, "it is seen open", opened)
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	r.shutdown()
	r = m.boot()
	r.until("running")
	r.free()
	if m.wantWhitelist(false); !opened() {
		t.Error("it is not said")
	}
	m.game.have("Ana", "Eva")
	r.close()
	m.wantClosed()
	m.wantInside("Ana")
	if s := r.status().Maintenance; s.Open || s.Reason != "new disk" {
		t.Errorf("status %+v", s)
	}
	_, err = r.Command(t.Context(), "whitelist off")
	must(t, err)
	eventually(t, "it is open again", opened)
	_, err = r.maintenance(api.MaintenanceRequest{On: true})
	must(t, err)
	if s := r.status().Maintenance; s.Open || s.Reason != "new disk" {
		t.Errorf("the reason is lost: %+v", s)
	}
	r.open()
	m.wantOpen(false)
	m.maintenanceEvents()
}

func TestAddedInTheGameIsKept(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true, enforced: true, playing: []string{"Ana"}}.boot(t)
	r.close()
	for _, line := range []string{"whitelist add Zoe", "whitelist off"} {
		_, err := r.Command(t.Context(), line)
		must(t, err)
	}
	eventually(t, "it is open", func() bool { return r.status().Maintenance.Open })
	m.game.have("Ana", "Zoe", "Max")
	r.close() // again: she can stay
	m.wantInside("Ana", "Zoe")
	m.wantListed("Ana", "Luis", "Zoe")
	m.writeList(roster.OpsFile, strings.TrimSuffix(twoOps, "]")+`,{"uuid":"7","name":"Pep","level":2}]`) // /op Pep
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	m.wantListed("Ana", "Luis", "Pep", "Zoe")
	r.open()
	m.wantOpen(true, "Zoe")
}

func TestEmptyWhitelistComesBackEmpty(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*machine){
		"empty":   func(m *machine) { m.writeList(roster.WhitelistFile, "[]") },
		"no file": func(m *machine) { must(m.t, os.Remove(filepath.Join(m.p.ServerDir, roster.WhitelistFile))) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, r := maintained{on: true, playing: []string{"Ana"}, prepare: prepare}.boot(t)
			r.close()
			m.wantWhitelist(true)
			m.wantListed("Ana", "Luis")
			r.open()
			if got := m.list(roster.WhitelistFile); got != "[]" {
				t.Errorf("whitelist %s", got)
			}
			// What Minecraft holds is what it writes.
			_, err := r.Command(t.Context(), "whitelist add Zoe")
			must(t, err)
			eventually(t, "Zoe", func() bool { return strings.Contains(m.list(roster.WhitelistFile), "Zoe") })
			m.wantListed("Zoe")
		})
	}
}

func TestMaintenanceDropsThePendingWhitelist(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true, playing: []string{"Ana"}}.boot(t)
	must(t, r.set("white-list", "false"))
	r.close()
	if _, ok := m.state().Get().Requested["white-list"]; ok {
		t.Error("it is still pending")
	}
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	m.wantClosed()
	r.open()
	m.wantOpen(false) // as it was asked for
}

func TestMaintenanceReasonIsChecked(t *testing.T) {
	t.Parallel()
	m, r := maintained{playing: []string{"Ana", "Eva"}}.boot(t)
	for _, reason := range []string{"one\nop Eva", "a\x1b[2Jb", "a\u202eb", strings.Repeat("ñ", api.MaxReason+1)} {
		_, err := r.maintenance(api.MaintenanceRequest{On: true, Reason: reason})
		wantCode(t, err, 400, "players.bad_reason")
	}
	m.wantOpen(false)
	m.wantInside("Ana", "Eva")
	_, err := r.maintenance(api.MaintenanceRequest{On: true, Reason: strings.Repeat("ñ", api.MaxReason)})
	must(t, err)
}
