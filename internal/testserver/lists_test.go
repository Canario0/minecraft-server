// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	enforced  = "white-list=true\nenforce-whitelist=true\n"
	noSuch    = "That player does not exist"
	incorrect = "Incorrect argument for command"
)

// runServer makes the test binary run as the server.
const runServer = "TESTSERVER_RUN"

func TestMain(m *testing.M) {
	if os.Getenv(runServer) != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestLists(t *testing.T) {
	ana := `[{"uuid":"1","name":"Ana","level":2,"bypassesPlayerLimit":false}]`
	pepe := `[{"uuid":"2","name":"Pepe"}]`
	tests := []struct {
		name     string
		files    map[string]string
		unknown  string
		edited   map[string]string // written after the game has read its files
		commands []string
		answers  []string
		// The names in each file, with the level of administrators; "" is an empty list.
		lists      map[string]string
		properties string
		players    string
	}{
		{
			name:     "add, twice, and remove",
			commands: []string{"whitelist add Ana", "whitelist add ana", "whitelist add Luis", "whitelist remove ANA", "whitelist remove Ana"},
			answers: []string{"Added Ana to the whitelist", "Player is already whitelisted", "Added Luis to the whitelist",
				"Removed Ana from the whitelist", "Player is not whitelisted"},
			lists: map[string]string{"whitelist.json": "Luis", "usercache.json": "Ana Luis"},
		},
		{
			name:       "on and off are saved",
			files:      map[string]string{"server.properties": "motd=x\nwhite-list=false\n"},
			commands:   []string{"whitelist on", "whitelist on", "whitelist off", "whitelist off", "whitelist on"},
			answers:    []string{"Whitelist is now turned on", "Whitelist is already turned on", "Whitelist is now turned off", "Whitelist is already turned off", "Whitelist is now turned on"},
			properties: "motd=x\nwhite-list=true\n",
		},
		{
			name:       "off with no line yet",
			files:      map[string]string{"server.properties": "motd=x\n"},
			commands:   []string{"whitelist on"},
			answers:    []string{"Whitelist is now turned on"},
			properties: "motd=x\nwhite-list=true\n",
		},
		{
			name:       "the last line has no end",
			files:      map[string]string{"server.properties": "motd=x"},
			commands:   []string{"whitelist on"},
			answers:    []string{"Whitelist is now turned on"},
			properties: "motd=x\nwhite-list=true\n",
		},
		{
			name:     "one name and nothing after it",
			files:    map[string]string{"whitelist.json": pepe, "ops.json": ana},
			commands: []string{"whitelist add Luis now", "whitelist remove Pepe now", "op Luis 4", "deop Ana now", "pardon Ana now"},
			answers:  []string{incorrect, incorrect, incorrect, incorrect, incorrect},
			lists:    map[string]string{"whitelist.json": "Pepe", "ops.json": "Ana:2", "banned-players.json": "-", "usercache.json": "-"},
		},
		{
			name:     "reload reads the whitelist again",
			edited:   map[string]string{"whitelist.json": pepe},
			commands: []string{"whitelist reload", "whitelist add Pepe"},
			answers:  []string{"Reloaded the whitelist", "Player is already whitelisted"},
		},
		{
			name:     "reload of a broken whitelist empties it",
			files:    map[string]string{"server.properties": enforced, "whitelist.json": pepe, "players.txt": "Pepe"},
			edited:   map[string]string{"whitelist.json": "[{"},
			commands: []string{"whitelist reload"},
			answers:  []string{"Reloaded the whitelist", "Pepe lost connection: You are not white-listed on this server!", "Pepe left the game"},
			players:  "",
		},
		{
			name:     "kick everybody",
			files:    map[string]string{"players.txt": "Ana\nx,\n@a"},
			commands: []string{"kick @a so long"},
			answers: []string{"Kicked Ana: so long", "Kicked x,: so long", "Kicked @a: so long", "Ana lost connection: so long", "Ana left the game",
				"x, lost connection: so long", "x, left the game", "@a lost connection: so long", "@a left the game"},
		},
		{
			name:     "kick everybody but some",
			files:    map[string]string{"players.txt": "Ana\nLuis\n@a\nb\\y\"q],"},
			commands: []string{`kick @a[name=!"Ana",name=!"@a",name=!"b\\y\"q],",name=!"Nobody"] see you`, `kick @a[name=!"Ana",name=!"@a",name=!"b\\y\"q],"] bye`, `kick @a[name=!"ana",name=!"b\\y\"q],"]`},
			answers: []string{"Kicked Luis: see you", "Luis lost connection: see you", "Luis left the game", "No player was found",
				"Kicked Ana: Kicked by an operator", "Kicked @a: Kicked by an operator", "Ana lost connection: Kicked by an operator", "Ana left the game",
				"@a lost connection: Kicked by an operator", "@a left the game"},
			players: "b\\y\"q],",
		},
		{
			name:     "kick of what is not a name",
			files:    map[string]string{"players.txt": "Ana!"},
			commands: []string{"kick Ana! bye", "kick x, bye", `kick @a[name=!"Ana! bye`, `kick @a[name=!"Ana"`, "kick @z bye"},
			answers:  []string{incorrect, incorrect, incorrect, incorrect, incorrect},
			players:  "Ana!",
		},
		{
			name:     "op writes over an ops.json edited while it runs",
			files:    map[string]string{"ops.json": ana},
			edited:   map[string]string{"ops.json": "[]"},
			commands: []string{"op Luis"},
			answers:  []string{"Made Luis a server operator"},
			lists:    map[string]string{"ops.json": "Ana:2 Luis:4"},
		},
		{
			name:     "op gives the level of server.properties",
			files:    map[string]string{"server.properties": "op-permission-level=2\n"},
			edited:   map[string]string{"server.properties": "op-permission-level=3\n"},
			commands: []string{"op Ana"},
			answers:  []string{"Made Ana a server operator"},
			lists:    map[string]string{"ops.json": "Ana:2"},
		},
		{
			name:     "op of an operator changes nothing",
			files:    map[string]string{"ops.json": ana},
			edited:   map[string]string{"ops.json": "[]"},
			commands: []string{"op Ana"},
			answers:  []string{"Nothing changed. The player is already an operator"},
			lists:    map[string]string{"ops.json": ""},
		},
		{
			name:     "deop",
			files:    map[string]string{"ops.json": ana},
			commands: []string{"deop Ana", "deop Ana"},
			answers:  []string{"Made Ana no longer a server operator", "Nothing changed. The player is not an operator"},
			lists:    map[string]string{"ops.json": ""},
		},
		{
			name:     "ban and pardon",
			files:    map[string]string{"players.txt": "Ana\nLuis"},
			commands: []string{"ban Ana very rude", "ban Ana", "ban Pepe", "pardon Pepe", "pardon Pepe"},
			answers: []string{"Banned Ana: very rude", "Ana lost connection: You are banned from this server", "Ana left the game",
				"Nothing changed. The player is already banned", "Banned Pepe: Banned by an operator.", "Unbanned Pepe", "Nothing changed. The player isn't banned"},
			lists:   map[string]string{"banned-players.json": "Ana"},
			players: "Luis",
		},
		{
			name:     "kick",
			files:    map[string]string{"players.txt": "Ana\nLuis\nPepe"},
			commands: []string{"kick ana", "kick Luis be nice", "kick Nobody"},
			answers: []string{"Kicked Ana: Kicked by an operator", "Ana lost connection: Kicked by an operator", "Ana left the game",
				"Kicked Luis: be nice", "Luis lost connection: be nice", "Luis left the game", "No player was found"},
			players: "Pepe",
		},
		{
			name:     "enforced: on kicks who is not listed, operators too",
			files:    map[string]string{"server.properties": "enforce-whitelist=true\n", "whitelist.json": pepe, "ops.json": ana, "players.txt": "Ana\npepe"},
			commands: []string{"whitelist on"},
			answers:  []string{"Whitelist is now turned on", "Ana lost connection: You are not white-listed on this server!", "Ana left the game"},
			players:  "pepe",
		},
		{
			name:     "enforced: remove",
			files:    map[string]string{"server.properties": enforced, "whitelist.json": pepe, "players.txt": "Pepe"},
			commands: []string{"whitelist remove Pepe"},
			answers:  []string{"Removed Pepe from the whitelist", "Pepe lost connection: You are not white-listed on this server!", "Pepe left the game"},
			players:  "",
		},
		{
			name:     "enforced: reload",
			files:    map[string]string{"server.properties": enforced, "whitelist.json": pepe, "players.txt": "Pepe"},
			edited:   map[string]string{"whitelist.json": "[]"},
			commands: []string{"whitelist reload"},
			answers:  []string{"Reloaded the whitelist", "Pepe lost connection: You are not white-listed on this server!", "Pepe left the game"},
			players:  "",
		},
		{
			name:     "enforced: deop",
			files:    map[string]string{"server.properties": enforced, "ops.json": ana, "players.txt": "Ana"},
			commands: []string{"deop Ana"},
			answers:  []string{"Made Ana no longer a server operator", "Ana lost connection: You are not white-listed on this server!", "Ana left the game"},
			players:  "",
		},
		{
			name:     "not enforced kicks nobody",
			files:    map[string]string{"server.properties": "white-list=true\n", "whitelist.json": pepe, "players.txt": "Pepe"},
			commands: []string{"whitelist remove Pepe", "whitelist reload"},
			answers:  []string{"Removed Pepe from the whitelist", "Reloaded the whitelist"},
			players:  "Pepe",
		},
		{
			name:     "enforced but off kicks nobody",
			files:    map[string]string{"server.properties": "enforce-whitelist=true\n", "ops.json": ana, "players.txt": "Ana"},
			commands: []string{"deop Ana", "whitelist reload"},
			answers:  []string{"Made Ana no longer a server operator", "Reloaded the whitelist"},
			players:  "Ana",
		},
		{
			name: "the lists are of accounts, and an expired one is looked up",
			files: map[string]string{
				"ops.json": ana, "whitelist.json": pepe,
				"usercache.json": `[{"uuid":"1","name":"New","expiresOn":"2099-01-01 00:00:00 +0000"},{"uuid":"2","name":"Old","expiresOn":"2020-01-01 00:00:00 +0000"}]`,
			},
			commands: []string{"op New", "deop New", "whitelist remove Old"},
			answers:  []string{"Nothing changed. The player is already an operator", "Made New no longer a server operator", "Player is not whitelisted"},
			lists:    map[string]string{"ops.json": ""},
		},
		{
			name:     "names that do not exist",
			unknown:  "Nobody,Ghost",
			commands: []string{"whitelist add nobody", "whitelist remove Ghost", "op Ghost", "deop Ghost", "ban Ghost", "pardon Ghost"},
			answers:  []string{noSuch, noSuch, noSuch, noSuch, noSuch, noSuch},
			lists:    map[string]string{"whitelist.json": "-", "ops.json": "-", "banned-players.json": "-", "usercache.json": "-"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("FAKE_UNKNOWN", tt.unknown)
			var b strings.Builder
			output = &b
			t.Cleanup(func() { output = os.Stdout })
			write(t, tt.files)
			l := loadLists()
			write(t, tt.edited)
			for _, c := range tt.commands {
				cmd, rest, _ := strings.Cut(c, " ")
				l.command(cmd, rest)
			}

			var answers []string
			for line := range strings.Lines(b.String()) {
				_, text, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "]: ")
				answers = append(answers, text)
			}
			if got, want := strings.Join(answers, "\n"), strings.Join(tt.answers, "\n"); got != want {
				t.Errorf("answers:\n%s\nwant:\n%s", got, want)
			}
			for file, want := range tt.lists {
				if got := names(t, file); got != want {
					t.Errorf("%s: %q, want %q", file, got, want)
				}
			}
			if data, _ := os.ReadFile("server.properties"); tt.properties != "" && string(data) != tt.properties {
				t.Errorf("server.properties %q, want %q", data, tt.properties)
			}
			if got := strings.Join(readPlayers(), " "); got != tt.players {
				t.Errorf("players %q, want %q", got, tt.players)
			}
		})
	}
}

// The files have what the game writes in them.
func TestListFiles(t *testing.T) {
	t.Chdir(t.TempDir())
	output = &strings.Builder{}
	t.Cleanup(func() { output = os.Stdout })
	l := loadLists()
	l.command("whitelist", "add Ana")
	l.command("op", "ANA")
	l.command("ban", "Ana")

	uuid := offlineUUID("ana")
	if len(uuid) != 36 || offlineUUID("ANA") != uuid || offlineUUID("Luis") == uuid {
		t.Errorf("uuid %q", uuid)
	}
	for file, want := range map[string][]string{
		"whitelist.json":      {"name", "uuid"},
		"ops.json":            {"bypassesPlayerLimit", "level", "name", "uuid"},
		"banned-players.json": {"created", "expires", "name", "reason", "source", "uuid"},
		"usercache.json":      {"expiresOn", "name", "uuid"},
	} {
		var entries []map[string]any
		data, err := os.ReadFile(file)
		if err == nil {
			err = json.Unmarshal(data, &entries)
		}
		if err != nil || len(entries) != 1 {
			t.Fatalf("%s: %v, %s", file, err, data)
		}
		var keys []string
		for key := range entries[0] {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, want) || entries[0]["name"] != "Ana" || entries[0]["uuid"] != uuid {
			t.Errorf("%s: %s", file, data)
		}
	}
}

// silent-admin is of the console, so the whole program runs.
func TestSilentAdmin(t *testing.T) {
	t.Chdir(t.TempDir())
	files := map[string]string{
		"ops.json":            `[{"name":"Ana","level":2}]`,
		"banned-players.json": `[{"name":"Pepe"}]`,
		"players.txt":         "Ana\nLuis",
	}
	write(t, files)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Env = append(os.Environ(), runServer+"=1", "FAKE_MODE=silent-admin")
	cmd.Stdin = strings.NewReader("deop Ana\nban Luis\npardon Pepe\nkick Luis\nstop\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	_, answers, _ := strings.Cut(string(out), `For help, type "help"`)
	if _, first, _ := strings.Cut(strings.TrimSpace(answers), "]: "); !strings.HasPrefix(first, "Stopping the server") {
		t.Errorf("answers %q", answers)
	}
	for name, want := range files {
		if data, err := os.ReadFile(name); err != nil || string(data) != want {
			t.Errorf("%s: %q, %v", name, data, err)
		}
	}
}

func write(t *testing.T, files map[string]string) {
	t.Helper()
	for name, content := range files {
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// names is who the list in file has, or "-" if there is no file.
func names(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return "-"
	}
	var entries []struct {
		Name  string
		Level int
	}
	if err == nil {
		err = json.Unmarshal(data, &entries)
	}
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, e := range entries {
		if file == "ops.json" {
			e.Name = fmt.Sprint(e.Name, ":", e.Level)
		}
		s = append(s, e.Name)
	}
	slices.Sort(s)
	return strings.Join(s, " ")
}
