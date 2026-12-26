// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// replaceProperty changes a line of server.properties behind the back of the service.
func (m *machine) replaceProperty(old, new string) {
	m.t.Helper()
	path := filepath.Join(m.p.ServerDir, "server.properties")
	data, err := os.ReadFile(path)
	must(m.t, err)
	if !strings.Contains(string(data), old) {
		m.t.Fatalf("no %s in:\n%s", old, data)
	}
	must(m.t, os.WriteFile(path, []byte(strings.Replace(string(data), old, new, 1)), 0o644))
}

// fakeAlso adds a line to what the fake server reads as it starts.
func (m *machine) fakeAlso(line string) {
	m.t.Helper()
	m.fakeEnv += line + "\n"
	m.writeFake()
}

func (r *running) changePlayers(changes ...api.PlayerChange) ([]api.Progress, error) {
	var got []api.Progress
	err := r.ApplyPlayers(r.t.Context(), api.ApplyPlayersRequest{Changes: changes}, func(p api.Progress) { got = append(got, p) })
	return got, err
}

func (r *running) playersPlan(changes ...api.PlayerChange) api.PlayersPlan {
	r.t.Helper()
	plan, err := r.PlayersPlan(r.t.Context(), changes)
	must(r.t, err)
	return plan
}

func (r *running) player(name string) api.Player {
	r.t.Helper()
	for _, p := range r.roster().Players {
		if roster.Same(p.Name, name) {
			return p
		}
	}
	return api.Player{}
}

// commanded are the console commands in the history, the oldest first.
func (r *running) commanded() (lines []string) {
	r.t.Helper()
	for _, e := range r.d.state.Get().History {
		if e.Action == "command" {
			if e.User != me(r.t) {
				r.t.Errorf("%q is of %q", e.Detail, e.User)
			}
			lines = append(lines, e.Detail)
		}
	}
	slices.Reverse(lines)
	return lines
}

func did(ps []api.Progress) (said []string) {
	for _, p := range ps {
		said = append(said, strings.Join(append([]string{p.Step.Key}, p.Step.Args...), " "))
	}
	return said
}

// wantFailed checks that err is of names, and returns why each one failed.
func wantFailed(t *testing.T, err error, names ...string) (why []i18n.Message) {
	t.Helper()
	var got []string
	for _, m := range api.Messages(err) {
		if m.Key != "players.failed" {
			t.Fatalf("got %v", err)
		}
		got = append(got, m.Args[0])
		inner, _ := i18n.Embedded(m.Args[1])
		why = append(why, inner...)
	}
	if !slices.Equal(got, names) || len(why) != len(names) {
		t.Fatalf("got %v, want the names %q", err, names)
	}
	return why
}

func TestPlayersPlan(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeList(roster.WhitelistFile, `[{"uuid":"1","name":"Ana"},{"uuid":"2","name":"Luis"}]`)
	m.writeList(roster.OpsFile, `[{"uuid":"2","name":"Luis","level":4}]`)
	m.writeList(roster.BansFile, `[{"uuid":"3","name":"Pepe"}]`)
	m.writeList(roster.KnownFile, `[{"uuid":"9","name":"Jorge","expiresOn":"2099-01-01 00:00:00 +0000"},{"uuid":"1","name":"Ana","expiresOn":"2099-01-01 00:00:00 +0000"},
		{"uuid":"2","name":"Luis","expiresOn":"2099-01-01 00:00:00 +0000"},{"uuid":"3","name":"Pepe","expiresOn":"2099-01-01 00:00:00 +0000"}]`)
	r := m.boot()
	r.until("running")
	one := func(name, action string, level int) api.PlayerChange {
		return api.PlayerChange{Name: name, Action: action, Level: level}
	}
	for _, tt := range []struct {
		name string
		ask  []api.PlayerChange
		want api.PlayersPlan
	}{
		{"what /op gives", []api.PlayerChange{one("ana", api.Op, 0), one("New", api.Op, 2)},
			api.PlayersPlan{Changes: []api.PlayerChange{one("Ana", api.Op, 0), one("New", api.Op, 2)}}},
		{"another level", []api.PlayerChange{one("jorge", api.Op, 1)},
			api.PlayersPlan{Restart: true, Changes: []api.PlayerChange{one("Jorge", api.Op, 1)}}},
		{"an administrator to what /op gives", []api.PlayerChange{one("luis", api.Op, 2)},
			api.PlayersPlan{Restart: true, Changes: []api.PlayerChange{one("Luis", api.Op, 2)}}},
		{"already so", []api.PlayerChange{
			one("ANA", api.WhitelistAdd, 0), one("luis", api.Op, 0), one("luis", api.Op, 4), one("ana", api.Deop, 0),
			one("pepe", api.Ban, 0), one("jorge", api.Pardon, 0), one("jorge", api.WhitelistRemove, 0),
		}, api.PlayersPlan{Same: []string{"Ana", "Luis", "Pepe", "Jorge"}, Changes: []api.PlayerChange{}}},
		{"twice, and in their order", []api.PlayerChange{
			one("Luis", api.Deop, 0), one("LUIS", api.Deop, 0), one("luis", api.Op, 2), one("ana", api.Kick, 0), one("Ana", api.Kick, 0),
		}, api.PlayersPlan{Changes: []api.PlayerChange{one("Luis", api.Deop, 0), one("Luis", api.Op, 2), one("Ana", api.Kick, 0)}}},
	} {
		if got := r.playersPlan(tt.ask...); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s:\ngot  %+v\nwant %+v", tt.name, got, tt.want)
		}
	}
	if sent := r.commanded(); sent != nil {
		t.Errorf("a plan sent %q", sent)
	}

	_, err := r.Command(t.Context(), "whitelist off")
	must(t, err)
	eventually(t, "the whitelist off", func() bool { return !r.roster().Whitelist })
	got := r.playersPlan(one("jorge", api.WhitelistAdd, 0), one("ana", api.WhitelistRemove, 0), one("ana", api.Ban, 0))
	if keys := problemKeys(got.Warnings); !slices.Equal(keys, []string{"players.whitelist_off"}) || len(got.Changes) != 3 {
		t.Errorf("with the whitelist off: %+v", got)
	}
}

func TestRemoveOfAnAdminWarns(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeList(roster.WhitelistFile, `[{"name":"Ana"},{"name":"Luis"}]`)
	m.writeList(roster.OpsFile, `[{"name":"Ana","level":4}]`)
	r := m.boot()
	r.until("running")
	remove := []api.PlayerChange{{Name: "ana", Action: api.WhitelistRemove}, {Name: "luis", Action: api.WhitelistRemove}}
	got := r.playersPlan(remove...)
	if len(got.Warnings) != 1 || got.Warnings[0].Key != "players.admin_still_joins" {
		t.Fatalf("warnings %+v", got.Warnings)
	}
	for _, lang := range []string{"en", "es"} {
		if text := i18n.New(lang).M(got.Warnings[0]); !strings.HasPrefix(text, "Ana ") || !strings.Contains(text, "mcsctl players deop Ana") {
			t.Errorf("%s: %q", lang, text)
		}
	}
	if got := r.playersPlan(append(remove, api.PlayerChange{Name: "Ana", Action: api.Deop})...); got.Warnings != nil {
		t.Errorf("no longer an administrator: %+v", got.Warnings)
	}
}

func TestApplyPlayersLive(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m, "Eva", "Zoe", "Max")
	m.writeList(roster.WhitelistFile, `[{"uuid":"00000001-0000-4000-8000-000000000000","name":"Eva"},{"uuid":"00000002-0000-4000-8000-000000000000","name":"Zoe"},{"uuid":"00000003-0000-4000-8000-000000000000","name":"Max"}]`)
	m.writeList(roster.KnownFile, cached("00000003-0000-4000-8000-000000000000", "Max", future))
	r := m.boot()
	r.until("running")
	playing := func(name string) bool { return r.player(name).Online }
	for _, tt := range []struct {
		change api.PlayerChange
		said   string
		seen   func() bool
	}{
		{api.PlayerChange{Name: "Ana", Action: api.WhitelistAdd}, "players.did_whitelist_add Ana", func() bool { return r.player("Ana").Listed }},
		{api.PlayerChange{Name: "ana", Action: api.Op}, "players.did_op Ana 2", func() bool { return r.player("Ana").Level == 2 }},
		{api.PlayerChange{Name: "ANA", Action: api.Deop}, "players.did_deop Ana", func() bool { return r.player("Ana").Level == 0 }},
		{api.PlayerChange{Name: "ana", Action: api.WhitelistRemove}, "players.did_whitelist_remove Ana", func() bool { return !r.player("Ana").Listed }},
		{api.PlayerChange{Name: "eva", Action: api.Kick, Reason: "so long"}, "players.did_kick Eva", func() bool { return !playing("Eva") }},
		{api.PlayerChange{Name: "zoe", Action: api.Ban, Reason: "grief, twice"}, "players.did_ban Zoe",
			func() bool { p := r.player("Zoe"); return p.Banned && p.BanReason == "grief, twice" && !p.Online }},
		{api.PlayerChange{Name: "zoe", Action: api.Pardon}, "players.did_pardon Zoe", func() bool { return !r.player("Zoe").Banned }},
	} {
		ps, err := r.changePlayers(tt.change)
		if err != nil || !slices.Equal(did(ps), []string{tt.said}) || !tt.seen() {
			t.Errorf("%+v: %q, %v, %+v", tt.change, did(ps), err, r.roster().Players)
		}
	}
	want := []string{"whitelist add Ana", "op Ana", "deop Ana", "whitelist remove Ana", "kick Eva so long", "ban Zoe grief, twice", "pardon Zoe"}
	if got := r.commanded(); !slices.Equal(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}

	ps, err := r.changePlayers(api.PlayerChange{Name: "max", Action: api.WhitelistAdd})
	if err != nil || !slices.Equal(did(ps), []string{"players.same Max"}) || len(r.commanded()) != len(want) {
		t.Errorf("already so: %q, %v", did(ps), err)
	}
	_, err = r.changePlayers(api.PlayerChange{Name: "Eva", Action: api.Kick})
	if why := wantFailed(t, err, "Eva"); why[0].Key != "players.not_playing" || len(r.commanded()) != len(want) {
		t.Errorf("who does not play: %+v", why)
	}
}

func TestOneUnknownNameAmongSeveral(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.rosterWait = 200 * time.Millisecond
	m.install()
	m.fakeAlso("FAKE_UNKNOWN=Nobody")
	r := m.boot()
	r.until("running")
	add := func(name string) api.PlayerChange { return api.PlayerChange{Name: name, Action: api.WhitelistAdd} }
	ps, err := r.changePlayers(add("Ana"), add("Nobody"), add("Luis"), api.PlayerChange{Name: "Nobody", Action: api.Op})
	for _, why := range wantFailed(t, err, "Nobody", "Nobody") {
		if why.Key != "players.no_account" {
			t.Errorf("why %+v", why)
		}
	}
	if want := []string{"players.did_whitelist_add Ana", "players.did_whitelist_add Luis"}; !slices.Equal(did(ps), want) {
		t.Errorf("did %q", did(ps))
	}
	if got := playerNames(r.roster()); !slices.Equal(got, []string{"Ana", "Luis"}) {
		t.Errorf("players %q", got)
	}
	if slices.Contains(r.commanded(), "op Nobody") {
		t.Error("it went on with who could not be listed")
	}
}

// Vanilla without Mojang accounts stores a name that it does not know in lower case.
func TestNameAsMinecraftStoresIt(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeList("profiles.json", `[{"uuid":"00000001-0000-4000-8000-000000000000","name":"zoe"}]`)
	r := m.boot()
	r.until("running")
	ps, err := r.changePlayers(api.PlayerChange{Name: "Zoe", Action: api.WhitelistAdd}, api.PlayerChange{Name: "Zoe", Action: api.Op})
	if want := []string{"players.did_whitelist_add zoe", "players.did_op zoe 2"}; err != nil || !slices.Equal(did(ps), want) {
		t.Errorf("did %q, %v", did(ps), err)
	}
}

func TestPlayersWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.rosterWait, m.o.maxReply = 50*time.Millisecond, 50*time.Millisecond
	m.install()
	m.fake("silent-admin", "0s")
	r := m.boot()
	r.until("running")
	_, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Ban})
	if why := wantFailed(t, err, "Ana"); why[0].Key != "players.no_answer" {
		t.Errorf("why %+v", why)
	}
}

func TestOpNeverGivesMore(t *testing.T) {
	t.Parallel()
	for _, level := range []int{0, 1} {
		m := newMachine(t)
		m.install()
		r := m.boot()
		r.until("running")
		// Minecraft holds 2, and the service believes that it is 1.
		must(t, r.d.state.Update(func(s *state.State) {
			delete(s.Launched.Game, "op-permission-level")
			s.Launched.Properties["op-permission-level"] = "1"
		}))
		_, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Op, Level: level})
		if why := wantFailed(t, err, "Ana"); why[0].Key != "players.other_level" || !slices.Equal(why[0].Args, []string{"2", "1"}) {
			t.Errorf("level %d: %+v", level, why)
		}
		if got := r.player("Ana").Level; got != 0 {
			t.Errorf("level %d: she stays with %d", level, got)
		}
		if got := r.commanded(); !slices.Equal(got, []string{"whitelist add Ana", "op Ana", "deop Ana"}) {
			t.Errorf("sent %q", got)
		}
	}
}

func TestOpAlsoLists(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{true, false} {
		m := newMachine(t)
		m.install()
		want, steps := []string{"whitelist add Ana", "op Ana"}, []string{"players.did_whitelist_add Ana", "players.did_op Ana 2"}
		if !on {
			m.replaceProperty("white-list=true", "white-list=false")
			want, steps = want[1:], steps[1:]
		}
		r := m.boot()
		r.until("running")
		ps, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Op})
		if err != nil || !slices.Equal(did(ps), steps) || !slices.Equal(r.commanded(), want) {
			t.Errorf("whitelist %v: %q, %v, sent %q", on, did(ps), err, r.commanded())
		}
		if p := r.player("Ana"); p.Listed != on || p.Level != 2 {
			t.Errorf("whitelist %v: %+v", on, p)
		}
	}
}

func TestApplyPlayersRefuses(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.quiet = 10 * time.Millisecond // a hundred commands
	m.install()
	m.writeList(roster.OpsFile, `[{"name":"Luis","level":4}]`)
	r := m.boot()
	r.until("running")
	many := make([]api.PlayerChange, 101)
	for i := range many {
		many[i] = api.PlayerChange{Name: fmt.Sprintf("P_%03d", i), Action: api.Ban}
	}
	good := api.PlayerChange{Name: "Ana", Action: api.WhitelistAdd}
	for _, tt := range []struct {
		key     string
		changes []api.PlayerChange
	}{
		{"api.bad_request", nil},
		{"players.too_many", many},
		{"setup.admin", []api.PlayerChange{good, {Name: "Ana\nstop", Action: api.Op}}},
		{"setup.admin", []api.PlayerChange{good, {Name: "@a", Action: api.Kick}}},
		{"setup.admin", []api.PlayerChange{good, {Action: api.Kick}}},
		{"players.bad_action", []api.PlayerChange{good, {Name: "Ana", Action: "stop"}}},
		{"players.bad_level", []api.PlayerChange{good, {Name: "Ana", Action: api.Op, Level: 5}}},
		{"players.bad_level", []api.PlayerChange{good, {Name: "Ana", Action: api.Op, Level: -1}}},
		{"api.bad_request", []api.PlayerChange{good, {Name: "Ana", Action: api.Ban, Level: 2}}},
		{"api.bad_request", []api.PlayerChange{good, {Name: "Ana", Action: api.Pardon, Reason: "x"}}},
		{"players.bad_reason", []api.PlayerChange{good, {Name: "Ana", Action: api.Ban, Reason: "a\nstop"}}},
		{"players.bad_reason", []api.PlayerChange{good, {Name: "Ana", Action: api.Kick, Reason: "a\u202eb"}}},
		{"players.bad_reason", []api.PlayerChange{good, {Name: "Ana", Action: api.Ban, Reason: strings.Repeat("ñ", 101)}}},
		{"players.reason_selector", []api.PlayerChange{good, {Name: "Ana", Action: api.Kick, Reason: "ask me@a.com"}}},
		{"players.reason_selector", []api.PlayerChange{good, {Name: "Ana", Action: api.Ban, Reason: "@s"}}},
	} {
		_, err := r.changePlayers(tt.changes...)
		wantKey(t, err, tt.key)
		_, err = r.PlayersPlan(t.Context(), tt.changes)
		wantKey(t, err, tt.key)
	}
	for _, c := range []api.PlayerChange{{Name: "Ana", Action: api.Op, Level: 1}, {Name: "Luis", Action: api.Op, Level: 2}} {
		_, err := r.changePlayers(good, c)
		wantKey(t, err, "players.needs_restart")
	}
	if sent := r.commanded(); sent != nil {
		t.Errorf("sent %q", sent)
	}
	if ps, err := r.changePlayers(many[:100]...); err != nil || len(ps) != 100 {
		t.Errorf("100 changes: %d, %v", len(ps), err)
	}
}

func TestPlayersWaitForABackup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.fake("no-save", "")
	m.o.saveWait = 3 * time.Second
	r := m.runningServer()
	backedUp := make(chan error, 1)
	go func() {
		_, err := r.backup(api.BackupRequest{})
		backedUp <- err
	}()
	m.wantSaves("save-off", "save-all flush")
	_, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Op})
	wantKey(t, err, "daemon.busy_backup")
	if sent := r.commanded(); sent != nil {
		t.Errorf("sent %q", sent)
	}
	wantKey(t, <-backedUp, "backup.save_timeout")
}

func TestCancelledPlayers(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.rosterWait = time.Second
	m.install()
	m.fakeAlso("FAKE_UNKNOWN=Nobody")
	r := m.boot()
	r.until("running")
	done := make(chan error, 1)
	go func() {
		done <- r.ApplyPlayers(t.Context(), api.ApplyPlayersRequest{ID: "p-1", Changes: []api.PlayerChange{
			{Name: "Nobody", Action: api.WhitelistAdd}, {Name: "Ana", Action: api.WhitelistAdd},
		}}, func(api.Progress) {})
	}()
	eventually(t, "the first command", func() bool { return len(r.commanded()) == 1 })
	must(t, r.Cancel(t.Context(), "p-1"))
	wantKey(t, <-done, keyCancelled)
	if sent := r.commanded(); len(sent) != 1 {
		t.Errorf("sent %q", sent)
	}
}

// holdMinecraft makes Minecraft busy until release: it does what it is told afterwards.
func (r *running) holdMinecraft(m *machine) (release func()) {
	r.t.Helper()
	late := filepath.Join(m.p.ServerDir, "late.txt")
	must(r.t, os.WriteFile(late, nil, 0o644))
	must(r.t, r.d.sup.Send("list"))
	return func() { must(r.t, os.Remove(late)) }
}

// lateOp is a server without whitelist where a command is waited for only wait.
func lateOp(t *testing.T, wait time.Duration, mode string) (*machine, *running) {
	m := newMachine(t)
	m.fake(mode, "3s")
	m.o.rosterWait, m.o.maxReply = wait, 50*time.Millisecond
	m.install()
	m.replaceProperty("white-list=true", "white-list=false")
	r := m.boot()
	r.until("running")
	return m, r
}

// wantNoLateOp checks that /op took effect and that it did not last.
func (m *machine) wantNoLateOp() {
	m.t.Helper()
	log := func() string {
		data, err := os.ReadFile(filepath.Join(m.p.ServerDir, "logs", "latest.log"))
		must(m.t, err)
		return string(data)
	}
	eventually(m.t, "the late /op", func() bool { return strings.Contains(log(), "Made Ana a server operator") })
	eventually(m.t, "the /deop", func() bool { return strings.Contains(log(), "Made Ana no longer a server operator") })
	ops, err := roster.Ops(m.p.ServerDir)
	if err != nil || len(ops) != 0 {
		m.t.Errorf("administrators %+v, %v", ops, err)
	}
}

func TestLateOpIsTakenBack(t *testing.T) {
	t.Parallel()
	m, r := lateOp(t, 50*time.Millisecond, "normal")
	release := r.holdMinecraft(m)
	_, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Op})
	release()
	if why := wantFailed(t, err, "Ana"); why[0].Key != "players.no_answer" {
		t.Errorf("why %+v", why)
	}
	m.wantNoLateOp()
}

func TestLateOpIsTakenBackWhenCancelled(t *testing.T) {
	t.Parallel()
	m, r := lateOp(t, time.Second, "normal")
	release := r.holdMinecraft(m)
	var warned []api.Progress
	done := make(chan error, 1)
	go func() {
		done <- r.ApplyPlayers(t.Context(), api.ApplyPlayersRequest{ID: "p-1", Changes: []api.PlayerChange{
			{Name: "Ana", Action: api.Op}, {Name: "Luis", Action: api.Ban},
		}}, func(p api.Progress) { warned = append(warned, p) })
	}()
	eventually(t, "the /op", func() bool { return len(r.commanded()) == 1 })
	must(t, r.Cancel(t.Context(), "p-1"))
	wantKey(t, <-done, keyCancelled)
	release()
	m.wantNoLateOp()
	if len(warned) != 1 || warned[0].Warning.Key != "players.not_done" {
		t.Errorf("the failure is not said: %+v", warned)
	}
	if !strings.Contains(m.logged(), "Ana: the change has not been seen") {
		t.Errorf("the failure is not in the log:\n%s", m.logged())
	}
	if got := r.commanded(); !slices.Equal(got, []string{"op Ana", "deop Ana"}) {
		t.Errorf("sent %q", got)
	}
}

func TestLateOpIsTakenBackWhenTheServiceStops(t *testing.T) {
	t.Parallel()
	m, r := lateOp(t, time.Hour, "normal") // a SIGTERM ends it at once
	release := r.holdMinecraft(m)
	go r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Op})
	eventually(t, "the /op", func() bool { return len(r.commanded()) == 1 })
	r.stop()
	eventually(t, "the /deop", func() bool { return len(r.commanded()) == 2 })
	release()
	r.shutdown()
	m.wantNoLateOp()
	if log := m.logged(); !strings.Contains(log, "players failed: Ana: ") || strings.Contains(log, "may still make them") {
		t.Errorf("the /deop did not go before the stop:\n%s", log)
	}
}

func TestLateOpThatCannotBeTakenBack(t *testing.T) {
	t.Parallel()
	m, r := lateOp(t, time.Second, "normal")
	r.holdMinecraft(m)
	done := make(chan error, 1)
	go func() {
		_, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Op})
		done <- err
	}()
	eventually(t, "the /op", func() bool { return len(r.commanded()) == 1 })
	must(t, r.Kill(t.Context(), api.KillOptions{Started: r.status().Started}))
	if why := wantFailed(t, <-done, "Ana"); why[0].Key != "players.may_be_op" {
		t.Errorf("why %+v", why)
	}
}

func TestUnreadableListIsNeverAlreadySo(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	for action, file := range map[string]string{api.Deop: roster.OpsFile, api.Pardon: roster.BansFile, api.WhitelistRemove: roster.WhitelistFile} {
		m.writeList(file, `[{"name":`)
		change := api.PlayerChange{Name: "Ana", Action: action}
		if plan := r.playersPlan(change); plan.Same != nil || !slices.Equal(plan.Changes, []api.PlayerChange{change}) {
			t.Errorf("%s: plan %+v", action, plan)
		}
		ps, err := r.changePlayers(change)
		if len(ps) != 0 || err == nil {
			t.Errorf("%s: %q, %v", action, did(ps), err)
			continue
		}
		if why := wantFailed(t, err, "Ana"); why[0].Key != "players.unreadable" {
			t.Errorf("%s: why %+v", action, why)
		}
	}
	if sent := r.commanded(); sent != nil {
		t.Errorf("sent %q", sent)
	}
}

// crashInto kills Minecraft while it does line, and waits until another one is starting.
func (r *running) crashInto(m *machine, line string) {
	r.t.Helper()
	eventually(r.t, line, func() bool { return slices.Contains(r.commanded(), line) })
	m.fake("slow", "4s")
	pid := r.d.sup.Snapshot().PID
	kill(r.t, pid, syscall.SIGKILL)
	eventually(r.t, "another Minecraft starting", func() bool {
		now := r.d.sup.Snapshot()
		return now.Phase == supervisor.Starting && now.PID != 0 && now.PID != pid
	})
	must(r.t, os.Remove(filepath.Join(m.p.ServerDir, "late.txt")))
}

func TestCrashBetweenTwoChanges(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.rosterWait, m.o.maxReply, m.o.restartDelay = 2*time.Second, 50*time.Millisecond, time.Millisecond
	m.install()
	r := m.boot()
	r.until("running")
	r.holdMinecraft(m)
	done := make(chan error, 1)
	go func() {
		_, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Ban}, api.PlayerChange{Name: "Luis", Action: api.Ban})
		done <- err
	}()
	r.crashInto(m, "ban Ana")
	if why := wantFailed(t, <-done, "Ana", "Luis"); why[1].Key != "supervisor.not_running" {
		t.Errorf("why %+v", why)
	}
	if sent := r.commanded(); !slices.Equal(sent, []string{"ban Ana"}) {
		t.Errorf("sent %q", sent)
	}
	r.until("running")
	_, err := r.Command(t.Context(), "log done") // after anything sent before
	must(t, err)
	if r.player("Luis").Banned {
		t.Error("a change that failed was done later")
	}
}

func TestLateOpIsTakenBackAfterACrash(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.rosterWait, m.o.maxReply, m.o.restartDelay = 2*time.Second, 50*time.Millisecond, time.Millisecond
	m.install()
	m.replaceProperty("white-list=true", "white-list=false")
	r := m.boot()
	r.until("running")
	r.holdMinecraft(m)
	done := make(chan error, 1)
	go func() {
		_, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Op})
		done <- err
	}()
	r.crashInto(m, "op Ana")
	if why := wantFailed(t, <-done, "Ana"); why[0].Key == "players.may_be_op" {
		t.Errorf("why %+v", why)
	}
	if sent := r.commanded(); !slices.Equal(sent, []string{"op Ana", "deop Ana"}) {
		t.Errorf("sent %q", sent)
	}
}

func TestLateOpWithoutAnAnswerWhenTheServiceStops(t *testing.T) {
	t.Parallel()
	m, r := lateOp(t, time.Hour, "normal")
	r.holdMinecraft(m)
	go r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Op})
	eventually(t, "the /op", func() bool { return len(r.commanded()) == 1 })
	r.shutdown()
	if log := m.logged(); !strings.Contains(log, "may still make them") {
		t.Errorf("it does not say that the /deop was not answered:\n%s", log)
	}
}

func TestKickKnowsWhoPlaysFirst(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.playersLimit = 200 * time.Millisecond
	g := newGame(t, m, "Ana", "Luis")
	r := m.boot()
	r.until("running")
	late := filepath.Join(m.p.ServerDir, "late.txt")
	must(t, os.WriteFile(late, nil, 0o644))
	time.AfterFunc(700*time.Millisecond, func() { os.Remove(late) })
	ps, err := r.changePlayers(api.PlayerChange{Name: "ana", Action: api.Kick})
	if err != nil || len(ps) != 1 || ps[0].Step.Key != "players.did_kick" {
		t.Errorf("when it is known a little later: %q, %v", did(ps), err)
	}

	sent := len(r.commanded())
	r.shutdown()
	m.o.rosterWait = 300 * time.Millisecond
	g.have("\x1b[2J") // a name that cannot be shown
	r = m.boot()
	r.until("running")
	_, err = r.changePlayers(api.PlayerChange{Name: "Luis", Action: api.Kick})
	if why := wantFailed(t, err, "Luis"); why[0].Key != "players.online_unknown" {
		t.Errorf("why %+v", why)
	}
	if got := r.commanded(); len(got) != sent {
		t.Errorf("sent %q", got)
	}
}

func TestExcessLevelIsTakenBackFirst(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]string{"normal": "players.other_level", "silent-admin": "players.level_stays"} {
		m := newMachine(t)
		m.o.rosterWait, m.o.maxReply = 300*time.Millisecond, 300*time.Millisecond
		m.install()
		m.fake(mode, "0s")
		m.writeList(roster.OpsFile, `[{"uuid":"1","name":"Ana","level":4}]`)
		r := m.boot()
		r.until("running")
		if mode == "normal" {
			m.writeList(roster.OpsFile, `[{"name":`) // Minecraft is halfway through it
		}
		wantKey(t, r.d.takeBack(me(t), "Ana", 4, 1), want)
		if sent := r.commanded(); !slices.Equal(sent, []string{"deop Ana"}) {
			t.Errorf("%s: sent %q", mode, sent)
		}
	}
}

func TestLevelGivenMeanwhile(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeList(roster.KnownFile, cached("1", "Ana", future))
	r := m.boot()
	r.until("running")
	release := r.holdMinecraft(m)
	done := make(chan error, 1)
	go func() {
		_, err := r.changePlayers(api.PlayerChange{Name: "Ana", Action: api.Op, Level: 2})
		done <- err
	}()
	eventually(t, "whitelist add", func() bool { return len(r.commanded()) == 1 })
	m.writeList(roster.OpsFile, `[{"uuid":"1","name":"Ana","level":4}]`)
	release()
	err := <-done
	if err == nil {
		t.Fatal("another level is said to be done")
	}
	if why := wantFailed(t, err, "Ana"); why[0].Key != "players.needs_restart" {
		t.Errorf("why %+v", why)
	}
	if sent := r.commanded(); !slices.Equal(sent, []string{"whitelist add Ana"}) {
		t.Errorf("sent %q", sent)
	}
}
