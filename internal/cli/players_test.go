// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

// listed is a server with a whitelist: two who play, one of them an administrator who is
// not in it, a moderator, somebody banned with a reason and somebody only known.
func listed() *fakeBackend {
	return &fakeBackend{roster: api.PlayerList{
		Whitelist: true, OpLevel: 2, OnlineKnown: true, Notice: true,
		Players: []api.Player{
			{Name: "Ana", Online: true, Listed: true, Level: 4},
			{Name: "Marta", Online: true, Level: 2},
			{Name: "Luis", Listed: true, Level: 1},
			{Name: "Sara", Listed: true, Level: 3},
			{Name: "Pepe", Banned: true, BanReason: "griefing"},
			{Name: "Jorge"},
		},
	}}
}

func TestPlayersOutput(t *testing.T) {
	b := listed()
	serve(t, place(t), b)
	on := b.roster
	off := on
	off.Whitelist, off.Notice = false, false
	off.Players = []api.Player{on.Players[0], {Name: "Carl", Listed: true}, on.Players[2], on.Players[4], {Name: "Jorge"}}
	enforced := on
	enforced.Enforced, enforced.OnlineKnown, enforced.Players = true, false, []api.Player{{Name: "Luis", Listed: true}}
	broken := enforced
	broken.Problems = []i18n.Message{msg("instance.unreadable", "/srv/server.properties", "permission denied")}
	empty := api.PlayerList{Whitelist: true, OnlineKnown: true, Notice: true, Players: []api.Player{},
		Problems: []i18n.Message{msg("players.unreadable", "/srv/ops.json", "permission denied")}}
	nobody := api.PlayerList{Whitelist: true, OnlineKnown: true, Players: []api.Player{}}
	// Without whitelist.json nobody is known to be in it, nor to be out of it.
	unlisted := api.PlayerList{Whitelist: true, OnlineKnown: true,
		Players:  []api.Player{{Name: "Ana", Online: true, Level: 4}, {Name: "Luis", Level: 1}},
		Problems: []i18n.Message{msg("players.unreadable", "/srv/whitelist.json", "permission denied")}}
	for _, tt := range []struct {
		name, lang string
		list       api.PlayerList
		want       string
	}{
		{"on", "en", on, "Whitelist on: only who is in it, and the administrators, can join\n" +
			"  Ana    playing  whitelist   administrator · owner (4)\n" +
			"  Marta  playing  not listed  administrator · game master (2)\n" +
			"  Luis            whitelist   administrator · moderator (1)\n" +
			"  Sara            whitelist   administrator · admin (3)\n" +
			"  Pepe                        banned · \"griefing\"\n" +
			"  Jorge                       known\n" +
			"These levels are Minecraft's. A permissions mod or plugin may change what they\nallow\n"},
		{"on", "es", on, "Whitelist puesta: solo entra quien está en ella o es administrador\n" +
			"  Ana    jugando  whitelist      admin · todo (4)\n" +
			"  Marta  jugando  sin whitelist  admin · comandos de juego (2)\n" +
			"  Luis            whitelist      admin · moderador (1)\n" +
			"  Sara            whitelist      admin · gestión de jugadores (3)\n" +
			"  Pepe                           baneado · «griefing»\n" +
			"  Jorge                          conocido\n" +
			"Estos niveles son los de Minecraft. Un mod o plugin de permisos puede cambiar\nlo que permiten\n"},
		{"off", "en", off, "Whitelist off: anybody who is not banned can join\n" +
			"  Ana    playing  administrator · owner (4)\n" +
			"  Luis            administrator · moderator (1)\n" +
			"  Pepe            banned · \"griefing\"\n" +
			"  Carl            known\n" +
			"  Jorge           known\n"},
		{"off", "es", off, "Whitelist quitada: puede entrar cualquiera que no esté baneado\n" +
			"  Ana    jugando  admin · todo (4)\n" +
			"  Luis            admin · moderador (1)\n" +
			"  Pepe            baneado · «griefing»\n" +
			"  Carl            conocido\n" +
			"  Jorge           conocido\n"},
		{"enforced", "en", enforced, "Whitelist on and enforced: only who is in it, and the administrators, can join.\n" +
			"When it changes, Minecraft disconnects whoever is playing and is not in it.\n" +
			"It cannot be known who is playing now\n" +
			"  Luis  whitelist\n"},
		{"broken", "es", broken, "No se sabe cómo está la whitelist: no se puede leer server.properties\n" +
			"! no se puede leer /srv/server.properties: permission denied\n" +
			"No se puede saber quién está jugando ahora\n" +
			"  Luis  whitelist\n"},
		{"empty", "en", empty, "Whitelist on: only who is in it, and the administrators, can join\n" +
			"! cannot read /srv/ops.json, so the list of players may not be complete: permission denied\n"},
		{"nobody", "en", nobody, "Whitelist on: only who is in it, and the administrators, can join\n" +
			"Nobody is in any list\n"},
		{"unlisted", "en", unlisted, "Whitelist on: only who is in it, and the administrators, can join\n" +
			"! cannot read /srv/whitelist.json, so the list of players may not be complete: permission denied\n" +
			"  Ana   playing  administrator · owner (4)\n" +
			"  Luis           administrator · moderator (1)\n"},
		{"unlisted", "es", unlisted, "Whitelist puesta: solo entra quien está en ella o es administrador\n" +
			"! no se puede leer /srv/whitelist.json, así que la lista de jugadores puede no estar completa: permission denied\n" +
			"  Ana   jugando  admin · todo (4)\n" +
			"  Luis           admin · moderador (1)\n"},
	} {
		t.Setenv("LC_ALL", tt.lang)
		b.roster = tt.list
		if code, out, errOut := call("players"); code != 0 || out != tt.want || errOut != "" {
			t.Errorf("%s %s: %d %q\n%s", tt.name, tt.lang, code, errOut, out)
		}
	}
}

// A reason that does not fit in its row goes under it, in lines of 80 columns.
func TestPlayersLongReason(t *testing.T) {
	b := listed()
	b.roster.Players[4].BanReason = strings.TrimSpace(strings.Repeat("broke the spawn ", 6))
	serve(t, place(t), b)
	_, out, _ := call("players")
	if !strings.Contains(out, "  Pepe\n    banned · \"broke the spawn") || strings.Count(out, "spawn") != 6 {
		t.Errorf("%s", out)
	}
	for line := range strings.Lines(out) {
		if len([]rune(strings.TrimSuffix(line, "\n"))) > 80 {
			t.Errorf("too long: %q", line)
		}
	}
}

func TestPlayersJSON(t *testing.T) {
	b := listed()
	serve(t, place(t), b)
	code, out, _ := call("players", "--json")
	var l api.PlayerList
	if code != 0 || json.Unmarshal([]byte(out), &l) != nil || !reflect.DeepEqual(l, b.roster) {
		t.Errorf("%d %q", code, out)
	}
}

func TestPlayersCommands(t *testing.T) {
	b := listed()
	serve(t, place(t), b)
	change := func(action string, names ...string) []api.PlayerChange {
		var all []api.PlayerChange
		for _, n := range names {
			all = append(all, api.PlayerChange{Name: n, Action: action})
		}
		return all
	}
	for args, want := range map[string][]api.PlayerChange{
		"whitelist add Ana Luis":              change(api.WhitelistAdd, "Ana", "Luis"),
		"whitelist add Ana,,Luis ana":         change(api.WhitelistAdd, "Ana", "Luis"),
		"whitelist remove Ana,":               change(api.WhitelistRemove, "Ana"),
		"op Ana LUIS,luis":                    change(api.Op, "Ana", "LUIS"),
		"op Ana --level 3":                    {{Name: "Ana", Action: api.Op, Level: 3}},
		"whitelist add Ana --offline":         {{Name: "Ana", Action: api.WhitelistAdd, Offline: true}},
		"whitelist add Ana,ana,Ana --offline": {{Name: "Ana", Action: api.WhitelistAdd, Offline: true}, {Name: "ana", Action: api.WhitelistAdd, Offline: true}},
		"deop Ana --offline --yes":            {{Name: "Ana", Action: api.Deop, Offline: true}},
		"deop Ana":                            change(api.Deop, "Ana"),
		"pardon Ana,Luis":                     change(api.Pardon, "Ana", "Luis"),
		"kick Ana Luis --reason afk":          {{Name: "Ana", Action: api.Kick, Reason: "afk"}, {Name: "Luis", Action: api.Kick, Reason: "afk"}},
		"ban Ana --reason x --yes":            {{Name: "Ana", Action: api.Ban, Reason: "x"}},
	} {
		b.playersPlanned, b.playersApplying = nil, nil
		code, out, errOut := call(append([]string{"players"}, strings.Fields(args)...)...)
		if code != 0 || len(b.playersPlanned) != 1 || !slices.Equal(b.playersPlanned[0], want) || len(b.playersApplying) != 1 {
			t.Fatalf("%s: %d %q %q %+v %+v", args, code, out, errOut, b.playersPlanned, b.playersApplying)
		}
		if r := b.playersApplying[0]; !slices.Equal(r.Changes, want) || r.ID == "" || r.Restart || r.Now {
			t.Errorf("%s: %+v", args, r)
		}
	}
	b.playersPlanned = nil
	t.Setenv("LC_ALL", "es")
	for args, want := range map[string]string{
		"op":                 "di a quién: mcsctl players op NOMBRE...",
		"whitelist add ,":    "di a quién: mcsctl players whitelist add NOMBRE...",
		"op Ana --level 0":   "el nivel de un administrador va de 1 a 4",
		"op Ana --level 5":   "el nivel de un administrador va de 1 a 4",
		"op Ana --level x":   "--level",
		"kick Ana --offline": "--offline no es una opción",
		"kick Ana --now":     "--now no es una opción",
		"nonsense":           "nonsense no es un comando",
		"whitelist nonsense": "nonsense no es un comando",
	} {
		code, _, errOut := call(append([]string{"players"}, strings.Fields(args)...)...)
		if code != 1 || !strings.Contains(errOut, want) || len(b.playersPlanned) != 0 {
			t.Errorf("%s: %d %q %+v", args, code, errOut, b.playersPlanned)
		}
	}
}

// What the service warns of is always shown, and what it did and who already is so are
// said as it goes. A failure names who failed.
func TestPlayersSaysWhatIsDone(t *testing.T) {
	b := listed()
	b.playersPlan = func(c []api.PlayerChange) api.PlayersPlan {
		return api.PlayersPlan{Changes: c[:1], Same: []string{"Luis"}, Warnings: []i18n.Message{msg("players.whitelist_off")}}
	}
	b.applyPlayers = func(_ api.ApplyPlayersRequest, on func(api.Progress)) error {
		on(api.Progress{Step: msg("players.same", "Luis")})
		on(api.Progress{Step: msg("players.did_whitelist_add", "Ana")})
		return nil
	}
	serve(t, place(t), b)
	code, out, errOut := call("players", "whitelist", "add", "Ana", "Luis")
	if want := "! the whitelist is off, so who is in it does not count now\nnothing to change for Luis\nAna is in the whitelist\n"; code != 0 || out != want || errOut != "" {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	b.applyPlayers = func(api.ApplyPlayersRequest, func(api.Progress)) error {
		return &api.Error{Code: 409, Msgs: []i18n.Message{msg("players.failed", "Ana", "x"), msg("players.failed", "Luis", "y")}}
	}
	code, _, errOut = call("players", "deop", "Ana", "Luis")
	if code != 1 || errOut != "Error: Ana: x\nError: Luis: y\n" {
		t.Errorf("%d %q", code, errOut)
	}
}

// restartsFor is a plan of levels that need a restart.
func restartsFor(c []api.PlayerChange) api.PlayersPlan {
	return api.PlayersPlan{Restart: true, Changes: c}
}

func TestOpAsksBeforeARestart(t *testing.T) {
	b := listed()
	b.playersPlan = restartsFor
	serve(t, place(t), b)
	code, out, errOut := typing("n\n", "players", "op", "Ana", "Luis", "--level", "4")
	want := "What it does:\n  Ana: administrator · owner (4)\n  Luis: administrator · owner (4)\n" +
		"Apply it? Minecraft restarts: the players are warned and disconnected for a moment. [y/N] "
	if code != 1 || out != want || errOut != "Nothing was changed\n" || len(b.playersApplying) != 0 {
		t.Fatalf("%d %q %q %+v", code, out, errOut, b.playersApplying)
	}
	t.Setenv("LC_ALL", "es")
	_, out, errOut = typing("n\n", "players", "op", "Ana", "--level", "4")
	if !strings.Contains(out, "Ana: admin · todo (4)\n¿Aplicarlo? Minecraft se reinicia: se avisa a los jugadores y se les desconecta un momento. [s/N]") || errOut != "No se ha cambiado nada\n" {
		t.Errorf("es: %q %q", out, errOut)
	}
	code, out, errOut = typing("s\n", "players", "op", "Ana", "--level", "4", "--now")
	if r := b.playersApplying; code != 0 || len(r) != 1 || !r[0].Restart || !r[0].Now {
		t.Errorf("yes: %d %q %q %+v", code, out, errOut, r)
	}
	b.playersApplying = nil
	code, _, errOut = call("players", "op", "Ana", "--level", "4")
	if code != 1 || !strings.Contains(errOut, "--yes") || len(b.playersApplying) != 0 {
		t.Errorf("no terminal: %d %q %+v", code, errOut, b.playersApplying)
	}
	code, out, errOut = call("players", "op", "Ana", "--level", "4", "--yes")
	if r := b.playersApplying; code != 0 || len(r) != 1 || !r[0].Restart || r[0].Now || strings.Contains(out, "?") {
		t.Errorf("--yes: %d %q %q %+v", code, out, errOut, r)
	}
}

// The game can change between the plan and the apply: then it is planned and asked again.
func TestOpAsksWhenARestartComesUp(t *testing.T) {
	b := listed()
	shown := 0
	b.playersPlan = func(c []api.PlayerChange) api.PlayersPlan {
		shown++
		return api.PlayersPlan{Restart: shown > 1, Changes: c}
	}
	b.applyPlayers = func(r api.ApplyPlayersRequest, _ func(api.Progress)) error {
		if !r.Restart {
			return api.ErrNeedsRestart
		}
		return nil
	}
	serve(t, place(t), b)
	code, out, errOut := typing("y\n", "players", "op", "Ana")
	if r := b.playersApplying; code != 0 || shown != 2 || len(r) != 2 || !r[1].Restart || r[0].ID == r[1].ID ||
		!strings.HasPrefix(out, "! that can only be done with a restart of Minecraft\nWhat it does:\n  Ana: administrator\nApply it?") {
		t.Errorf("%d %q %q %+v", code, out, errOut, r)
	}
	shown, b.playersApplying = 0, nil
	if code, _, errOut = call("players", "op", "Ana", "--yes"); code != 1 || shown != 1 || !strings.Contains(errOut, "restart") {
		t.Errorf("--yes: %d %q", code, errOut)
	}
}

func TestBanNeedsYesWithoutATerminal(t *testing.T) {
	b := listed()
	serve(t, place(t), b)
	code, out, errOut := call("players", "ban", "Ana", "Luis")
	if code != 1 || !strings.Contains(errOut, "--yes") || len(b.playersApplying) != 0 {
		t.Fatalf("%d %q %q %+v", code, out, errOut, b.playersApplying)
	}
	code, out, errOut = typing("n\n", "players", "ban", "Ana", "Luis")
	if code != 1 || out != "Ban Ana, Luis? [y/N] " || errOut != "Nothing was changed\n" || len(b.playersApplying) != 0 {
		t.Errorf("no: %d %q %q", code, out, errOut)
	}
	t.Setenv("LC_ALL", "es")
	if _, out, _ = typing("n\n", "players", "ban", "Ana"); out != "¿Banear a Ana? [s/N] " {
		t.Errorf("es: %q", out)
	}
	if code, _, _ = typing("s\n", "players", "ban", "Ana"); code != 0 || len(b.playersApplying) != 1 {
		t.Errorf("yes: %d %+v", code, b.playersApplying)
	}
	// Who is banned already is not asked about.
	b.playersApplying, b.playersPlan = nil, func([]api.PlayerChange) api.PlayersPlan {
		return api.PlayersPlan{Changes: []api.PlayerChange{}, Same: []string{"Ana"}}
	}
	if code, _, errOut = call("players", "ban", "Ana"); code != 0 || len(b.playersApplying) != 1 {
		t.Errorf("same: %d %q", code, errOut)
	}
}

func TestPlayersCompletion(t *testing.T) {
	b := listed()
	b.roster.Players = append(b.roster.Players, api.Player{Name: "$(id)"}, api.Player{Name: ".Friend", Listed: true, Level: 4})
	p := place(t)
	if _, out, _ := call("__complete", "players", "op", ""); !strings.HasPrefix(out, ":4\n") {
		t.Errorf("without a service: %q", out)
	}
	serve(t, p, b)
	all := []string{"Ana", "Marta", "Luis", "Sara", "Pepe", "Jorge"}
	for args, want := range map[string][]string{
		"op ":                  all,
		"ban ":                 {"Ana", "Marta", "Luis", "Sara", "Jorge"},
		"deop ":                {"Ana", "Marta", "Luis", "Sara"},
		"deop Ana m":           {"Marta"},
		"pardon ":              {"Pepe"},
		"kick ":                {"Ana", "Marta"},
		"whitelist add ":       {"Marta", "Pepe", "Jorge"},
		"whitelist remove ":    {"Ana", "Luis", "Sara"},
		"op Ana,Lu":            {"Ana,Luis"},
		"op ana,":              {"ana,Marta", "ana,Luis", "ana,Sara", "ana,Pepe", "ana,Jorge"},
		"deop Ana Marta,,":     {"Marta,,Luis", "Marta,,Sara"},
		"pardon Pepe,":         nil,
		"whitelist add Pepe,m": {"Pepe,Marta"},
	} {
		_, out, _ := call(append([]string{"__complete", "players"}, strings.Split(args, " ")...)...)
		var got []string
		for l := range strings.Lines(out) {
			if name := strings.TrimSpace(l); !strings.HasPrefix(name, ":") {
				got = append(got, name)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", args, got, want)
		}
	}
}

func TestPlayersHelp(t *testing.T) {
	place(t)
	for _, lang := range []string{"en", "es"} {
		t.Setenv("LC_ALL", lang)
		for args, words := range map[string][]string{
			"players":           {"whitelist", "op", "deop", "kick", "ban", "pardon", "--json"},
			"players whitelist": {"add", "remove"},
			"players op":        {"--level", "--yes", "--now", map[string]string{"en": "keeps", "es": "conserva"}[lang]},
			"players ban":       {"--reason", "--yes"},
			"players kick":      {"--reason"},
		} {
			code, out, errOut := call(append(strings.Fields(args), "--help")...)
			if code != 0 || errOut != "" || strings.Contains(out, "cli.") {
				t.Errorf("%s %s: %d %q\n%s", lang, args, code, errOut, out)
			}
			for _, w := range words {
				if !strings.Contains(out, w) {
					t.Errorf("%s %s: no %q in\n%s", lang, args, w, out)
				}
			}
			for _, line := range strings.Split(out, "\n") {
				if len([]rune(line)) > 100 {
					t.Errorf("%s %s: too long: %q", lang, args, line)
				}
			}
		}
	}
}

// status says why Minecraft is about to stop.
func TestStatusOfAPlayersRestart(t *testing.T) {
	b := &fakeBackend{status: func() api.Status { return stopping("running", "players", "x", "warning", 9e9) }}
	serve(t, place(t), b)
	if _, out, _ := call("status"); !strings.Contains(out, "to change the administrators") {
		t.Errorf("%s", out)
	}
}

// A restart that the service is seen to be in adds no empty line to its steps.
func TestRestartHasNoEmptyLine(t *testing.T) {
	b := listed()
	ids, seen := make(chan string, 1), make(chan struct{})
	var id string
	var once sync.Once
	b.status = func() api.Status {
		select {
		case id = <-ids:
		default:
		}
		if id != "" {
			once.Do(func() { close(seen) })
		}
		return stopping("running", "players", id, api.StepStopping, 0)
	}
	b.applyPlayers = func(r api.ApplyPlayersRequest, on func(api.Progress)) error {
		ids <- r.ID
		select {
		case <-seen:
		case <-time.After(5 * time.Second):
		}
		time.Sleep(3 * lookEvery) // for the command to show what it saw
		on(api.Progress{Step: msg("update.stopping")})
		return nil
	}
	serve(t, place(t), b)
	if _, out, _ := call("players", "deop", "Ana"); out != "Stopping Minecraft\n" {
		t.Errorf("%q", out)
	}
}
