// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/roster"
)

func (m *machine) writeList(file, content string) {
	m.t.Helper()
	must(m.t, os.WriteFile(filepath.Join(m.p.ServerDir, file), []byte(content), 0o644))
}

func (r *running) roster() api.PlayerList {
	r.t.Helper()
	list, err := r.Players(r.t.Context())
	must(r.t, err)
	return list
}

func playerNames(list api.PlayerList) (names []string) {
	for _, p := range list.Players {
		names = append(names, p.Name)
	}
	return names
}

func TestPlayersList(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	g := newGame(t, m, "Zoe", "Eva")
	m.writeList(roster.WhitelistFile, `[{"uuid":"00000001-0000-4000-8000-000000000000","name":"Luis"},{"uuid":"00000002-0000-4000-8000-000000000000","name":"Ana"},{"uuid":"00000003-0000-4000-8000-000000000000","name":"Zoe"},{"uuid":"00000004-0000-4000-8000-000000000000","name":"Pepe"}]`)
	m.writeList(roster.OpsFile, `[{"uuid":"00000003-0000-4000-8000-000000000000","name":"Zoe","level":4},{"uuid":"00000005-0000-4000-8000-000000000000","name":"Carl","level":1}]`)
	bans, err := json.Marshal([]roster.Ban{
		{Entry: roster.Entry{Name: "Bad"}, Reason: "\x1b[31mgrief\nand\tmore\u202e"},
		{Entry: roster.Entry{Name: "Pepe"}, Reason: strings.Repeat("ñ", 101)},
		{Entry: roster.Entry{Name: "Abe"}},
	})
	must(t, err)
	m.writeList(roster.BansFile, string(bans))
	m.writeList(roster.KnownFile, `[{"uuid":"00000009-0000-4000-8000-000000000000","name":"Jorge","expiresOn":"2099-01-01 00:00:00 +0000"}]`)
	r := m.boot()
	r.until("running")

	want := api.PlayerList{
		Whitelist: true, Enforced: true, OpLevel: 2, OnlineKnown: true, Notice: true,
		Players: []api.Player{
			{Name: "Eva", UUID: roster.OfflineUUID("eva"), Online: true},
			{Name: "Zoe", UUID: "00000003-0000-4000-8000-000000000000", Online: true, Listed: true, Level: 4},
			{Name: "Ana", UUID: "00000002-0000-4000-8000-000000000000", Listed: true},
			{Name: "Carl", UUID: "00000005-0000-4000-8000-000000000000", Level: 1},
			{Name: "Luis", UUID: "00000001-0000-4000-8000-000000000000", Listed: true},
			{Name: "Pepe", UUID: "00000004-0000-4000-8000-000000000000", Listed: true, Banned: true, BanReason: strings.Repeat("ñ", 99) + "…"},
			{Name: "Abe", Banned: true},
			{Name: "Bad", Banned: true, BanReason: "grief and more"},
		},
	}
	got := r.roster()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	for _, p := range got.Players {
		if n := utf8.RuneCountInString(p.BanReason); n > 100 {
			t.Errorf("the reason of %s has %d characters", p.Name, n)
		}
	}

	g.have("\x1b[2J") // a name that cannot be shown
	if got := r.roster(); got.OnlineKnown || slices.ContainsFunc(got.Players, func(p api.Player) bool { return p.Online }) {
		t.Errorf("without names: %+v", got)
	}
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	if got := r.roster(); !got.OnlineKnown || !got.Whitelist || len(got.Players) != 7 { // nobody plays
		t.Errorf("stopped: %+v", got)
	}
}

// Those with a name that no command of mcsctl can have are seen, also during maintenance, which
// gives them back whole.
func TestPlayersWithAnOddName(t *testing.T) {
	t.Parallel()
	const whitelist = `[{"uuid":"00000002-0000-4000-8000-000000000000","name":"Ana"},{"uuid":"0000000a-0000-4000-8000-000000000000","name":".Friend","note":1},{"name":"no account"}]`
	const ops = `[{"uuid":"0000000a-0000-4000-8000-000000000000","name":".Friend","level":4},{"uuid":"0000000b-0000-4000-8000-000000000000","name":"Ana ","level":3},{"uuid":"0000000c-0000-4000-8000-000000000000","name":"","level":2}]`
	_, r := maintained{on: true, stopped: true, prepare: func(m *machine) {
		m.writeList(roster.WhitelistFile, whitelist)
		m.writeList(roster.OpsFile, ops)
		m.writeList(roster.BansFile, `[{"uuid":"0000000d-0000-4000-8000-000000000000","name":"\u001b[31ma-b","reason":"no\u001b[2J"},{"uuid":"0000000e-0000-4000-8000-000000000000","name":"x y","expires":"2020-01-01 00:00:00 +0000"}]`)
	}}.boot(t)
	want := []api.Player{
		{Name: `"Ana"`, UUID: "0000000b-0000-4000-8000-000000000000", Level: 3},
		{Name: ".Friend", UUID: "0000000a-0000-4000-8000-000000000000", Listed: true, Level: 4},
		{Name: "0000000c-0000-4000-8000-000000000000", UUID: "0000000c-0000-4000-8000-000000000000", Level: 2},
		{Name: "Ana", UUID: "00000002-0000-4000-8000-000000000000", Listed: true},
		{Name: "a-b", UUID: "0000000d-0000-4000-8000-000000000000", Banned: true, BanReason: "no"},
	}
	if got := r.roster(); !reflect.DeepEqual(got.Players, want) || len(got.Problems) != 0 {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	r.close()
	if got := r.roster(); !reflect.DeepEqual(got.Players, want) {
		t.Errorf("closed: got  %+v\nwant %+v", got.Players, want)
	}
	r.open()
	var before, after []map[string]any
	list, err := roster.Raw(r.d.p.ServerDir, roster.WhitelistFile)
	must(t, err)
	must(t, json.Unmarshal(list, &after))
	must(t, json.Unmarshal([]byte(whitelist), &before))
	if !reflect.DeepEqual(after, before) {
		t.Errorf("whitelist %s", list)
	}
}

func TestPlayersWithoutWhitelist(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m)
	m.writeList(roster.WhitelistFile, `[{"name":"Listed"}]`)
	m.writeList(roster.OpsFile, `[{"name":"Admin","level":3}]`)
	m.writeList(roster.BansFile, `[{"name":"Banned"}]`)
	known := []roster.Entry{{Name: "banned"}, {Name: "ADMIN"}, {Name: "listed"}, {Name: "K_00"}}
	want := []string{"Admin", "Listed", "Banned"}
	for i := range 60 {
		name := fmt.Sprintf("K_%02d", i)
		known = append(known, roster.Entry{Name: name})
		if i < maxKnown {
			want = append(want, name)
		}
	}
	data, err := json.Marshal(known)
	must(t, err)
	m.writeList(roster.KnownFile, string(data))
	r := m.boot()
	r.until("running")
	if got := r.roster(); !got.Whitelist || !slices.Equal(playerNames(got), want[:3]) {
		t.Errorf("with the whitelist: %+v", got)
	}

	_, err = r.Command(t.Context(), "whitelist off")
	must(t, err)
	eventually(t, "the whitelist off", func() bool { return !r.roster().Whitelist })
	got := r.roster()
	if !slices.Equal(playerNames(got), want) {
		t.Fatalf("got  %q\nwant %q", playerNames(got), want)
	}
	for _, p := range got.Players[3:] {
		if p != (api.Player{Name: p.Name}) {
			t.Errorf("a known player with more than a name: %+v", p)
		}
	}

	must(t, r.set("white-list", "true"))
	if r.roster().Whitelist {
		t.Error("it says what the file has, not what the running Minecraft holds")
	}
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	if !r.roster().Whitelist {
		t.Error("with Minecraft stopped it does not say what the file has")
	}
}

func TestPlayersNamesACorruptFile(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeList(roster.WhitelistFile, `[{"name":"Ana"}]`)
	m.writeList(roster.OpsFile, `[{"name":`)
	m.writeList(roster.BansFile, `[{"name":"Pepe"}]`)
	r := m.boot()
	r.until("running")
	got := r.roster()
	if !slices.Equal(playerNames(got), []string{"Ana", "Pepe"}) {
		t.Errorf("players %+v", got.Players)
	}
	path := filepath.Join(m.p.ServerDir, roster.OpsFile)
	if len(got.Problems) != 1 || got.Problems[0].Key != "players.unreadable" || got.Problems[0].Args[0] != path || strings.Contains(got.Problems[0].Args[1], path) {
		t.Errorf("problems %+v", got.Problems)
	}

	properties := filepath.Join(m.p.ServerDir, "server.properties")
	must(t, os.Remove(properties))
	must(t, os.Mkdir(properties, 0o755))
	got = r.roster()
	if len(got.Problems) != 2 || !got.Whitelist || got.OpLevel != 4 || !slices.Equal(playerNames(got), []string{"Ana", "Pepe"}) {
		t.Errorf("without server.properties: %+v", got)
	}
}

func TestNamesIgnoreCase(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m, "Steve")
	m.writeList(roster.WhitelistFile, `[{"name":"steve"}]`)
	m.writeList(roster.OpsFile, `[{"name":"STEVE","level":2}]`)
	m.writeList(roster.BansFile, `[{"name":"sTeve","reason":"x"}]`)
	r := m.boot()
	r.until("running")
	want := []api.Player{{Name: "Steve", UUID: roster.OfflineUUID("steve"), Online: true, Listed: true, Level: 2, Banned: true, BanReason: "x"}}
	if got := r.roster(); !slices.Equal(got.Players, want) {
		t.Errorf("got %+v", got.Players)
	}
}

func TestPlayersNoticeAndNoServer(t *testing.T) {
	t.Parallel()
	for loader, notice := range map[string]bool{"fabric": true, "paper": true, "vanilla": false} {
		m := newMachine(t)
		m.installWith(loader)
		m.saveState(stoppedNow(t))
		if got := m.boot().roster(); got.Notice != notice {
			t.Errorf("%s: notice %v", loader, got.Notice)
		}
	}
	_, err := newMachine(t).boot().Players(t.Context())
	wantKey(t, err, "daemon.not_configured")
}

func TestOpLevel(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]int{"": 4, "0": 0, "1": 1, "4": 4, "5": 4, "-1": 4, "x": 4} {
		if got := opLevel(value); got != want {
			t.Errorf("%q: %d, want %d", value, got, want)
		}
	}
}

func TestPlayersEnforcedAndNobodyPlaying(t *testing.T) {
	t.Parallel()
	for _, off := range []string{"white-list", "enforce-whitelist"} {
		m := newMachine(t)
		m.install()
		m.replaceProperty(off+"=true", off+"=false")
		r := m.boot()
		r.until("running")
		got := r.roster()
		if got.Whitelist != (off != "white-list") || got.Enforced != (off != "enforce-whitelist") {
			t.Errorf("without %s: %+v", off, got)
		}
		if !got.OnlineKnown {
			t.Errorf("nobody plays, and it is known: %+v", got)
		}
	}
}
