// SPDX-License-Identifier: GPL-3.0-only

//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"maps"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

// standing is what the lists of Minecraft say of a player.
type standing struct {
	listed bool
	level  int
	banned bool
}

// players changes who is who with mcsctl, with Minecraft running and stopped, and looks
// for each change in Minecraft's own files. It needs a server that lets in a player
// without an account, which it leaves running and with its lists empty.
func (m *machine) players(t *testing.T) {
	en := i18n.New("en")
	level, err := strconv.Atoi(strings.TrimSpace(m.must(t, "sed -n 's/^op-permission-level=//p' "+server+"/server.properties")))
	if err != nil || level == 1 || level == 3 {
		t.Fatalf("/op gives level %d, %v: the levels below have to differ from it", level, err)
	}
	want := map[string]standing{}
	do := func(args string) {
		t.Helper()
		t.Log(m.mustMcsctl(t, "players "+args))
		m.wantPlayers(t, want)
	}

	want["bob"], want["cal"] = standing{listed: true}, standing{listed: true}
	do("whitelist add Bob,Cal")
	want["bob"] = standing{listed: true, level: level}
	do("op Bob")
	want["bob"] = standing{listed: true}
	do("deop Bob")
	want["cal"] = standing{listed: true, banned: true}
	do("ban Cal --yes")
	want["cal"] = standing{listed: true}
	do("pardon Cal")

	// The game's own command, which mcsctl has to notice.
	m.mustMcsctl(t, `cmd "whitelist on"`)
	want["dee"] = standing{listed: true, level: level}
	do("op Dee")
	m.mustMcsctl(t, `cmd "whitelist off"`)

	// Turned on with mcsctl, the whitelist takes in the administrators at the next start,
	// which is the one for a level: Eve is not in it.
	m.mustMcsctl(t, `cmd "op Eve"`)
	want["eve"] = standing{level: level}
	m.wantPlayers(t, want)
	eve := func() string {
		t.Helper()
		return m.must(t, `jq -ce '.[] | select(.name | ascii_downcase == "eve")' `+server+`/ops.json`)
	}
	op := eve()
	m.mustMcsctl(t, "config set white-list true")

	// Another level needs a restart, which is not done without being agreed to.
	java, logs := m.javaPID(t), m.rolledLogs(t)
	if out, code := m.mcsctl(t, "players op Bob --level 1"); code == 0 {
		t.Errorf("op --level without --yes exits with 0:\n%s", out)
	}
	m.wantPlayers(t, want)
	if got := m.javaPID(t); got != java {
		t.Fatalf("Java was %d and is %d", java, got)
	}
	want["bob"], want["eve"] = standing{listed: true, level: 1}, standing{listed: true, level: level}
	do("op Bob --level 1 --yes --now")
	m.waitRunning(t)
	if got := eve(); got != op {
		t.Errorf("the administrator was %s and is %s", op, got)
	}
	m.must(t, "grep -x white-list=true "+server+"/server.properties")
	m.mustMcsctl(t, `cmd "whitelist off"`)
	if got := m.rolledLogs(t); m.javaPID(t) == java || got != logs+1 {
		t.Errorf("Minecraft started %d times, not once", got-logs)
	}
	// The game writes ops.json from what it holds: the level stays only if it read it.
	want["cal"] = standing{listed: true, level: level}
	do("op Cal")

	// Of two people, only the one who plays can be kicked.
	join := func() *player {
		t.Helper()
		from := m.logLines(t)
		p := m.player(t, "Ana", 60, "stop")
		eventually(t, "Ana joins", time.Minute, func() bool {
			return strings.Contains(m.logSince(t, from), "Ana joined the game")
		})
		return p
	}
	p := join()
	out, code := m.mcsctl(t, "players kick Zed Ana")
	t.Log(out)
	if code == 0 || !strings.Contains(out, en.T("players.did_kick", "Ana")) || !strings.Contains(out, "Zed: ") {
		t.Errorf("kick of somebody who is not there and somebody who is exits with %d", code)
	}
	p.wait(t)

	// A forced stop while the players are warned of the restart for a level.
	join()
	var said bytes.Buffer
	change := exec.Command("docker", "exec", m.name, "timeout", "120", "runuser", "-u", "ana", "--",
		"mcsctl", "players", "op", "Cal", "--level", "3", "--yes")
	change.Stdout, change.Stderr = &said, &said
	if err := change.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- change.Wait() }()
	_, warning, _ := strings.Cut(en.T("cli.players_in", "\x00"), "\x00")
	eventually(t, "the warning of the restart", time.Minute, func() bool {
		out, _ := m.mcsctl(t, "status")
		return strings.Contains(out, warning)
	})
	t.Log(m.mustMcsctl(t, "stop --force --yes"))
	select {
	case err := <-ended:
		t.Log(said.String())
		if err == nil || strings.Contains(strings.ToLower(said.String()), strings.ToLower(en.T("players.did_op", "Cal", "3"))) {
			t.Errorf("the change that the forced stop cut: %v", err)
		}
	case <-time.After(2 * time.Minute):
		t.Fatal("the change did not end in 2 minutes after the forced stop")
	}
	eventually(t, "the forced stop ends", time.Minute, func() bool { return m.status(t).Operation == nil })
	time.Sleep(5 * time.Second) // long enough for a launch to be seen
	if st := m.status(t); st.Phase != "stopped" || m.serverJava(t) != 0 {
		t.Fatalf("after the forced stop it is %s", st.Phase)
	}
	m.wantPlayers(t, want)

	// Stopped, only who is known can be given a level.
	want["bob"] = standing{listed: true, level: 3}
	out, code = m.mcsctl(t, "players op Bob Zed --level 3")
	t.Log(out)
	if code == 0 || !strings.Contains(out, en.T("players.start_first")) {
		t.Errorf("op of somebody unknown with Minecraft stopped exits with %d", code)
	}
	m.wantPlayers(t, want)
	want["cal"] = standing{listed: true}
	do("deop Cal")
	// It was turned on with the whitelist, and the game's command leaves it.
	m.must(t, "runuser -u minecraft -- sed -i 's/^enforce-whitelist=.*/enforce-whitelist=false/' "+server+"/server.properties")
	m.mustMcsctl(t, "start")
	m.waitRunning(t)
	want["dee"] = standing{listed: true}
	do("deop Dee") // written from what the game holds, with what was changed while it was stopped

	want["bob"], want["eve"] = standing{listed: true}, standing{listed: true}
	do("deop Bob,Eve")
	clear(want)
	do("whitelist remove Bob,Cal,Dee,Eve")

	m.offlinePlayers(t)
	m.wantPlayers(t, want)
}

// offlinePlayers is for names that somebody has in Mojang, in a server without accounts:
// Minecraft lets them in, or keeps them out, only by the account that it makes from the name.
func (m *machine) offlinePlayers(t *testing.T) {
	joins := func(name, want string) {
		t.Helper()
		from := m.logLines(t)
		m.player(t, name, 3, "stop")
		eventually(t, name+": "+want, time.Minute, func() bool {
			log := m.logSince(t, from)
			for _, how := range []string{"joined the game", "white-listed", "whitelisted", "banned"} {
				if how != want && strings.Contains(log, how) && !(strings.HasPrefix(want, "white") && strings.HasPrefix(how, "white")) {
					t.Fatalf("%s: %s, want %s\n%s", name, how, want, log)
				}
			}
			return strings.Contains(log, want) || want == "white-listed" && strings.Contains(log, "whitelisted")
		})
		if want == "joined the game" {
			eventually(t, name+" leaves", time.Minute, func() bool { return strings.Contains(m.logSince(t, from), name+" left the game") })
		}
	}
	do := func(args string) { t.Helper(); t.Log(m.mustMcsctl(t, "players "+args)) }

	m.mustMcsctl(t, `cmd "whitelist on"`)
	do("whitelist add Notch")
	if m.loader != "paper" { // which takes the offline account itself
		joins("Notch", "white-listed")
	}
	do("whitelist add Notch --offline")
	joins("Notch", "joined the game")

	// They have joined, so the ban needs no restart.
	java := m.javaPID(t)
	do("ban Notch --offline --yes")
	joins("Notch", "banned")
	do("pardon Notch --offline")
	do("whitelist remove Notch --offline")
	if got := m.javaPID(t); got != java {
		t.Errorf("Java was %d and is %d", java, got)
	}

	m.mustMcsctl(t, `cmd "whitelist off"`)
	if out, code := m.mcsctl(t, "players ban jeb_ --offline"); code == 0 {
		t.Errorf("a ban that needs a restart exits with 0 without --yes:\n%s", out)
	}
	do("ban jeb_ --offline --yes --now")
	m.waitRunning(t)
	joins("jeb_", "banned")
	do("pardon jeb_ --offline --yes --now")
	m.waitRunning(t)
	do("op jeb_ --offline --yes --now")
	m.waitRunning(t)
	joins("jeb_", "joined the game")
	do("deop jeb_ --offline")
	do("whitelist remove jeb_ --offline")
	m.mustMcsctl(t, `cmd "whitelist off"`)
}

// wantPlayers checks that Minecraft's files say want of the players, and mcsctl the same.
// The names of want are in lower case: the game may write one in another case than asked.
func (m *machine) wantPlayers(t *testing.T, want map[string]standing) {
	t.Helper()
	files := map[string]standing{}
	for _, file := range []string{"whitelist.json", "ops.json", "banned-players.json"} {
		var list []struct {
			Name  string
			Level int
		}
		out := m.must(t, "cat "+server+"/"+file)
		if err := json.Unmarshal([]byte(out), &list); err != nil {
			t.Fatalf("%s: %v\n%s", file, err, out)
		}
		for _, e := range list {
			s := files[strings.ToLower(e.Name)]
			switch file {
			case "whitelist.json":
				s.listed = true
			case "ops.json":
				s.level = e.Level
			default:
				s.banned = true
			}
			files[strings.ToLower(e.Name)] = s
		}
	}
	var said api.PlayerList
	out := m.mustMcsctl(t, "players --json")
	if err := json.Unmarshal([]byte(out), &said); err != nil {
		t.Fatalf("players --json: %v\n%s", err, out)
	}
	listed := map[string]standing{}
	for _, p := range said.Players {
		if s := (standing{p.Listed, p.Level, p.Banned}); s != (standing{}) {
			listed[strings.ToLower(p.Name)] = s
		}
	}
	if !maps.Equal(files, want) || !maps.Equal(listed, want) {
		t.Fatalf("the files say %+v and mcsctl %+v, want %+v", files, listed, want)
	}
}

// rolledLogs counts the logs that Minecraft has put away, one more each time it starts.
func (m *machine) rolledLogs(t *testing.T) int {
	t.Helper()
	return len(strings.Fields(m.must(t, "ls "+server+"/logs/*.log.gz")))
}
