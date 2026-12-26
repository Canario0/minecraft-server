// SPDX-License-Identifier: GPL-3.0-only

//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

const savedWhitelist = server + "/.mcsctl/maintenance.json"

// maintenance closes the server, with people playing, and opens it again: with a whitelist
// that was off, and then with one that is on and enforced, which disconnects administrators
// too. It needs a server that lets in a player without an account, with its lists empty and
// the whitelist off, and leaves it running and the same.
func (m *machine) maintenance(t *testing.T) {
	en := i18n.New("en")
	const reason = "Disco nuevo, mañana"
	do := func(args string) string {
		t.Helper()
		out := m.mustMcsctl(t, args)
		t.Logf("$ mcsctl %s\n%s", args, out)
		return out
	}
	kick := func(p *player) { t.Helper(); do(`cmd "kick ` + p.name + `"`); p.wait(t) }

	// Cal stops being an administrator later. A command takes the name of the last one for everybody.
	ana, bob, cal, odd := m.joins(t, "Ana"), m.joins(t, "Bob"), m.joins(t, "Cal"), m.joins(t, "@a")
	do("players op Ana Cal")
	do("players whitelist add Bob")
	do(`cmd "op Eve"`)

	// list gives the names with the prefix of their team, and mcsctl without it.
	for team, name := range map[string]string{"adm": "Ana", "fri": "Bob"} {
		do("cmd 'team add " + team + "'")
		do("cmd 'team modify " + team + ` prefix {"text":"[` + team + `] "}'`)
		do("cmd 'team join " + team + " " + name + "'")
	}
	if out := do("cmd list"); !strings.Contains(out, "[adm] Ana") || !strings.Contains(out, "[fri] Bob") {
		t.Error("the teams have no prefix")
	}
	if out := do("players"); strings.Contains(out, "[adm]") || !regexp.MustCompile(`(?m)^ +Ana +playing +administrator`).MatchString(out) {
		t.Error("Ana is not one administrator who plays")
	}
	t.Logf("Minecraft says:\n%s", m.must(t, "grep 'players online' "+latestLog+" | tail -n 1"))

	from := m.logLines(t)
	do("maintenance on --warn 2s " + reason)
	for _, p := range []*player{bob, odd} {
		said := p.wait(t)
		t.Logf("%s:\n%s", p.name, said)
		if !strings.Contains(said, en.T("game.maintenance", "2 seconds", ": "+reason)) || !strings.Contains(said, "left: told "+reason) {
			t.Errorf("%s was not told of the maintenance, or why they were disconnected", p.name)
		}
	}
	log := m.logSince(t, from)
	t.Logf("the log of Minecraft:\n%s", log)
	if strings.Contains(log, "Ana lost connection") || strings.Contains(log, "Cal lost connection") {
		t.Error("an administrator was disconnected")
	}
	m.wantClosed(t, reason, "ana", "cal", "eve")
	m.refused(t, "Bob")
	m.refused(t, "@a")
	kick(ana)
	ana = m.joins(t, "Ana")

	// Whitelist changes with mcsctl are for the end, and those in the game for now.
	do("players whitelist add Dee --offline")
	from = m.logLines(t)
	do("players deop Cal")
	cal.wait(t)
	if log := m.logSince(t, from); strings.Contains(log, "Ana lost connection") {
		t.Errorf("Ana was disconnected with Cal:\n%s", log)
	}
	m.refused(t, "Cal")
	do(`cmd "whitelist add Cal"`)
	m.joins(t, "Cal")
	m.wantClosed(t, reason, "ana", "cal", "eve")

	do("backup create --now")
	made := m.manual(t).ID
	archive := "tar -xzOf " + data + "/backups/" + made + ".tar.gz "
	if got := names(t, m.must(t, archive+"whitelist.json")); !slices.Equal(got, []string{"bob", "cal", "dee"}) {
		t.Errorf("the backup has %v in the whitelist", got)
	}
	m.must(t, archive+"server.properties | grep -x white-list=false")
	do("backup delete " + made + " --yes")

	do(`cmd "whitelist off"`)
	if st := m.status(t).Maintenance; st == nil || !st.Open {
		t.Errorf("after /whitelist off: %+v", st)
	}
	if out := do("status"); !strings.Contains(out, en.T("cli.maintenance_open")) {
		t.Error("status does not say that the server is open")
	}
	do("maintenance on --now")
	m.wantClosed(t, reason, "ana", "cal", "eve")

	// Eve was put there by mcsctl, so once she is no administrator the next start takes her out.
	do(`cmd "deop Eve"`)
	do(`cmd "whitelist add Eve"`)
	m.wantClosed(t, reason, "ana", "cal", "eve")
	// Minecraft reads enforce-whitelist only when it starts.
	do("stop --now")
	m.must(t, "runuser -u minecraft -- sed -i 's/^enforce-whitelist=.*/enforce-whitelist=true/' "+server+"/server.properties")
	do("start")
	m.waitRunning(t)
	m.wantClosed(t, reason, "ana", "cal")
	m.refused(t, "Bob")
	ana = m.joins(t, "Ana")

	from = m.logLines(t)
	do("maintenance off")
	m.wantOpen(t, false)
	bob = m.joins(t, "Bob")
	if log := m.logSince(t, from); strings.Contains(log, "Ana lost connection") {
		t.Errorf("the end disconnected Ana:\n%s", log)
	}

	// Ana is not in the whitelist: with it on she can join, but Minecraft disconnects her when it
	// changes. Paper does not disconnect administrators.
	leaves := func() {
		t.Helper()
		if m.loader == "paper" {
			kick(ana)
		} else {
			ana.wait(t)
		}
	}
	do(`cmd "whitelist on"`)
	leaves()
	ana = m.joins(t, "Ana")
	from = m.logLines(t)
	do("maintenance on --now " + reason)
	if said := bob.wait(t); !strings.Contains(said, "left: told "+reason) {
		t.Errorf("Bob was not told why:\n%s", said)
	}
	m.wantClosed(t, reason, "ana")
	if log := m.logSince(t, from); strings.Contains(log, "Ana lost connection") {
		t.Errorf("closing disconnected Ana:\n%s", log)
	}
	out, code := m.mcsctl(t, "maintenance off")
	t.Log(out)
	if code == 0 || !strings.Contains(out, en.T("maintenance.admins_out", "Ana")) {
		t.Errorf("maintenance off, which disconnects Ana, exits with %d", code)
	}
	m.wantClosed(t, reason, "ana")
	do("maintenance off --yes")
	leaves()
	do("cmd 'team remove adm'")
	do("cmd 'team remove fri'")
	m.wantOpen(t, true)
	bob = m.joins(t, "Bob")

	// The service dies while it closes.
	java := m.javaPID(t)
	killer := m.background(t, fmt.Sprintf(`for i in $(seq 6000); do
			grep -q '"phase": "closing"' %s 2>/dev/null && kill -9 %d && exit
			sleep 0.01
		done
		exit 1`, savedWhitelist, m.mainPID(t)))
	out, code = m.mcsctl(t, "maintenance on --warn 1s "+reason)
	t.Log(out)
	if said, err := killer.wait(t); err != nil || code == 0 {
		t.Fatalf("the service was not killed, %v, and maintenance on exits with %d\n%s", err, code, said)
	}
	t.Logf("cut at:\n%s", m.must(t, "grep phase "+savedWhitelist+"; grep ^white-list= "+server+"/server.properties; jq -c '[.[].name]' "+server+"/whitelist.json"))
	m.must(t, "systemctl restart mcsctl") // which would do it by itself in 10 s
	eventually(t, "the service answers", time.Minute, func() bool { _, code := m.mcsctl(t, "status"); return code == 0 })
	m.waitRunning(t)
	if got := m.javaPID(t); got == java {
		t.Errorf("Java is still %d", got)
	}
	do("status")
	m.wantClosed(t, reason, "ana")
	m.refused(t, "Bob")
	ana = m.joins(t, "Ana")
	kick(ana)
	do("maintenance off") // nobody to disconnect, so it does not ask
	m.wantOpen(t, true)
	bob = m.joins(t, "Bob")

	kick(bob)
	do(`cmd "whitelist off"`)
	do("players deop Ana")
	do("players whitelist remove Bob Cal Dee --offline")
	m.wantPlayers(t, map[string]standing{})
}

// wantClosed checks that the server is in maintenance, whole, and that Minecraft has only
// those in its whitelist.
func (m *machine) wantClosed(t *testing.T, reason string, in ...string) {
	t.Helper()
	st := m.status(t)
	if st.Maintenance == nil || st.Maintenance.Open || st.Maintenance.Reason != reason || len(st.Warnings) != 0 {
		t.Errorf("the maintenance is %+v, with %+v", st.Maintenance, st.Warnings)
	}
	m.must(t, `grep -q '"phase": "closed"' `+savedWhitelist)
	m.wantWhitelist(t, true, in...)
}

// wantOpen checks that the maintenance has ended, and that the whitelist is the true one.
func (m *machine) wantOpen(t *testing.T, on bool) {
	t.Helper()
	if st := m.status(t); st.Maintenance != nil {
		t.Errorf("the maintenance goes on: %+v", st.Maintenance)
	}
	m.must(t, "! test -e "+savedWhitelist)
	m.wantWhitelist(t, on, "bob", "cal", "dee")
}

func (m *machine) wantWhitelist(t *testing.T, on bool, want ...string) {
	t.Helper()
	m.must(t, fmt.Sprintf("grep -x white-list=%t %s/server.properties", on, server))
	if got := names(t, m.must(t, "cat "+server+"/whitelist.json")); !slices.Equal(got, want) {
		t.Errorf("the whitelist has %v, want %v", got, want)
	}
}

// names are those of a list of Minecraft, in lower case and in order.
func names(t *testing.T, list string) []string {
	t.Helper()
	var entries []struct{ Name string }
	if err := json.Unmarshal([]byte(list), &entries); err != nil {
		t.Fatalf("%v:\n%s", err, list)
	}
	var out []string
	for _, e := range entries {
		out = append(out, strings.ToLower(e.Name))
	}
	slices.Sort(out)
	return out
}

// joins connects a player who stays until they are disconnected.
func (m *machine) joins(t *testing.T, name string) *player {
	t.Helper()
	from := m.logLines(t)
	p := m.player(t, name, 600, "aintenance")
	eventually(t, name+" joins", time.Minute, func() bool {
		return strings.Contains(m.logSince(t, from), name+" joined the game")
	})
	return p
}

// refused checks that a player cannot join, for not being in the whitelist.
func (m *machine) refused(t *testing.T, name string) {
	t.Helper()
	p := m.player(t, name, 3, "stop")
	select {
	case <-p.done:
	case <-time.After(time.Minute):
		t.Fatalf("%s is still there", name)
	}
	if said := p.out.String(); !strings.Contains(said, "left: refused: ") || !strings.Contains(said, "whitelisted") {
		t.Errorf("%s was not refused:\n%s", name, said)
	}
}
