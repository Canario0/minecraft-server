// SPDX-License-Identifier: GPL-3.0-only

//go:build e2e

// The end to end tests run real servers with mcsctl under a real systemd, in containers,
// and check what the other tests can only imitate: TestLifecycle a server of each loader
// in Debian 13, and TestPackage the package in Debian 13 and Ubuntu 24.04. They need
// Docker and the network, and accept Minecraft's EULA for the servers that they make,
// which are removed at the end with the containers. Run them with make e2e and make
// e2e-package.
package e2e

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/complete"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

const (
	label      = "mcsctl-e2e" // on everything that the test makes in Docker, with the run
	oldVersion = "0.1.0-e2e.1"
	newVersion = "0.1.0-e2e.2"
	data       = "/var/lib/mcsctl" // the folder that systemd gives the service
	server     = data + "/minecraft"
	latestLog  = server + "/logs/latest.log"
	gamePort   = 25565
	// The game version to install with every loader.
	wantedGame = "26.3"
	// What the servers ask for, through setup, as a player would: the least with which
	// every loader passes, so that the machines take no more than they need.
	serverMemory = "512M"
)

// TestLifecycle runs a server of each loader, each in a machine of its own, one after
// the other.
func TestLifecycle(t *testing.T) {
	game, other := gameVersions(t)
	t.Logf("Minecraft %s, and %s for the manifest that does not match", game, other)
	bin := buildAll(t)
	image := build(t, "Dockerfile", ".", "lifecycle")
	for _, loader := range []string{"fabric", "paper", "vanilla"} {
		t.Run(loader, func(t *testing.T) { lifecycle(t, image, loader, game, other, bin) })
	}
}

func lifecycle(t *testing.T, image, loader, game, other string, bin binaries) {
	m := start(t, image, loader, loader)
	m.install(t, bin)

	step := func(name string, f func(t *testing.T)) {
		if !t.Run(name, f) {
			m.dump(t)
			t.FailNow()
		}
	}

	step("setup", func(t *testing.T) {
		out := m.must(t, "runuser -u ana -- mcsctl setup --accept-eula --loader "+loader+" --version "+game+" --memory "+serverMemory+
			" --backups-every 0s") // an automatic backup has the console for itself, and would refuse the commands
		t.Log(out)
		// Which build of the loader came: the newest, which the service always takes.
		t.Logf("the manifest:\n%s", m.must(t, "cat "+server+"/mcsctl.json"))
		out, code := m.mcsctl(t, "status")
		if st := m.status(t); code != 0 || st.Loader != loader || st.GameVersion != game || !strings.Contains(out, game) {
			t.Fatalf("status exits with %d, %+v:\n%s", code, st, out)
		}
	})

	step("an empty server", func(t *testing.T) {
		out, code := m.mcsctl(t, `cmd "list"`)
		if code != 0 || !regexp.MustCompile(`There are 0 of a max of \d+ players online`).MatchString(out) {
			t.Fatalf("cmd list exits with %d:\n%s", code, out)
		}
	})

	step("the world is where it should be", func(t *testing.T) {
		dir := t.TempDir()
		files := []string{"mcsctl.json", "server.properties", "world/level.dat"}
		switch loader {
		case "fabric":
			files = append(files, "fabric-server-launch.jar", ".fabric/server")
		case "paper":
			files = append(files, "paper.jar", "cache/mojang_"+game+".jar")
		case "vanilla":
			files = append(files, "server.jar")
		}
		m.copyOut(t, server, dir, files...)
		if err := instance.Check(dir); err != nil {
			t.Fatal(err)
		}
		if v, err := instance.WorldVersion(dir); err != nil || v != game {
			t.Fatalf("the world is of %q, %v", v, err)
		}
	})

	if loader == "paper" {
		step("paper has what it needs", func(t *testing.T) {
			if out, code := m.run(t, "test -d "+server+"/plugins"); code != 0 {
				t.Errorf("no plugins folder: %s", out)
			}
			// The jars that it would download are there already.
			if out, _ := m.run(t, "grep -i downloading "+latestLog); out != "" {
				t.Errorf("it downloaded something when it started:\n%s", out)
			}
		})
	}

	step("the commands are learnt", func(t *testing.T) {
		m.waitForCommands(t, game)
	})

	step("live update while the commands are learnt", func(t *testing.T) {
		// Learnt again, and the update comes while the generator runs: frozen, so that it is
		// still running then however quick it is.
		m.must(t, "rm "+completionPath(game))
		m.must(t, "runuser -u ana -- mcsctl restart")
		gen := m.freezeJava(t, "--reports")
		t.Logf("the generator is %s", gen)
		mainPID, java := m.mainPID(t), m.javaPID(t)
		m.copyIn(t, bin.newer, "/usr/bin/.mcsctl.new")
		// What runs in the unit while it changes: the check, the guard, the new program.
		watch := m.watchUnit(t)
		// As the package will: replace the file by renaming, and reload.
		m.must(t, "chmod 755 /usr/bin/.mcsctl.new && mv -f /usr/bin/.mcsctl.new /usr/bin/mcsctl && systemctl reload mcsctl")
		eventually(t, "the new version", time.Minute, func() bool { return m.status(t).Version == newVersion })
		seen := watch()
		t.Logf("in the unit during the update:\n%s", strings.Join(seen, "\n"))
		if got := m.mainPID(t); got != mainPID {
			t.Errorf("the main PID was %d and is %d", mainPID, got)
		}
		if got := m.javaPID(t); got != java {
			t.Errorf("Java was %d and is %d", java, got)
		}
		if st := m.status(t); st.Phase != "running" || st.Started.IsZero() {
			t.Errorf("after the update: %+v", st)
		}
		if got := m.unit(t, "ActiveState") + " " + m.unit(t, "NRestarts"); got != "active 0" {
			t.Errorf("the unit: %q", got)
		}
		if journal := m.journal(t); !strings.Contains(journal, "mcsctl "+newVersion+" goes on from "+oldVersion) {
			t.Errorf("the journal does not say that it went on:\n%s", journal)
		}
		// The guard lives too short a time to be seen every time: the new service says in
		// the journal that it ended it, and it must be gone. Where it was seen, it was that
		// one, and ran as the service like everything else.
		_, after, _ := strings.Cut(m.journal(t), "mcsctl "+newVersion+" goes on from "+oldVersion)
		guard := regexp.MustCompile(`the guard of the change has ended \(PID (\d+)\)`).FindStringSubmatch(after)
		if guard == nil {
			t.Errorf("the journal does not say that the guard ended:\n%s", after)
		} else if out, code := m.run(t, "cat /proc/"+guard[1]+"/status"); code == 0 {
			t.Errorf("the guard is still there:\n%s", out)
		}
		for _, p := range seen {
			pid, cmd, _ := strings.Cut(p, " ")
			if guard != nil && strings.Contains(cmd, `read answer; [ "$answer" = ok ]`) && pid != guard[1] {
				t.Errorf("a guard %s was seen, and the journal says %s", pid, guard[1])
			}
			// What systemd has forked to set up the sandbox of a command, before it runs it.
			if strings.HasPrefix(cmd, "(") || strings.HasPrefix(cmd, "/usr/lib/systemd/systemd-executor ") {
				continue
			}
			if !strings.Contains(p, "Uid: "+m.uid+" ") || !strings.Contains(p, "NoNewPrivs: 1") {
				t.Errorf("not as the service: %s", p)
			}
		}
		// The service before ended its generator and waited for it: not running in the
		// new one, which does not know it, nor left there to be collected. The unit may
		// show two generators during the update: that one, frozen, and the one that the
		// new service starts to learn them again, which ends by itself below.
		if out, code := m.run(t, "cat /proc/"+gen+"/status"); code == 0 {
			t.Errorf("the generator is still there:\n%s", out)
		}
		// And the new one learns them.
		m.waitForCommands(t, game)
		_, after, _ = strings.Cut(m.journal(t), "goes on from "+oldVersion)
		if !strings.Contains(after, "learnt the commands of Minecraft "+game) {
			t.Errorf("the new service did not learn the commands:\n%s", after)
		}
	})

	step("the restrictions of the unit", func(t *testing.T) {
		procs := strings.Fields(m.must(t, "cat /sys/fs/cgroup$(systemctl show -p ControlGroup --value mcsctl)/cgroup.procs"))
		if len(procs) != 2 {
			t.Errorf("the unit has %d processes, %v: the service and Java", len(procs), procs)
		}
		for _, pid := range procs {
			status := m.must(t, "cat /proc/"+pid+"/status")
			name := field(status, "Name")
			if uid := field(status, "Uid"); strings.Fields(uid)[0] != m.uid || strings.Contains(" "+uid+" ", " 0 ") {
				t.Errorf("%s %s runs as %s", pid, name, uid)
			}
			if nnp := field(status, "NoNewPrivs"); nnp != "1" {
				t.Errorf("%s %s: NoNewPrivs %s", pid, name, nnp)
			}
			// No capability can be had, not even by a program that has it in its file.
			if caps := field(status, "CapBnd"); caps != "0000000000000000" {
				t.Errorf("%s %s: CapBnd %s", pid, name, caps)
			}
			mounts := mountsOf(m.must(t, "cat /proc/"+pid+"/mountinfo"))
			for path, want := range map[string]string{"/": "ro", data: "rw", "/etc/mcsctl": "rw", "/home": "ro", "/tmp": "rw",
				"/proc/sys": "ro", "/sys/fs/cgroup": "ro"} {
				if got := mounts[path].mode; got != want {
					t.Errorf("%s %s sees %s %q, want %s", pid, name, path, got, want)
				}
			}
			// The /tmp of the unit is a folder of its own in that of the machine.
			if root := mounts["/tmp"].root; !strings.Contains(root, "/systemd-private-") || !strings.Contains(root, "-mcsctl.service-") {
				t.Errorf("%s %s has /tmp from %q", pid, name, root)
			}
		}
		// What cannot be seen from inside a container, whose own filter of system calls
		// and /proc/sys hide it, is at least what systemd took.
		sandbox := m.must(t, "systemctl show -p SystemCallArchitectures,RestrictAddressFamilies,RestrictNamespaces,LockPersonality,"+
			"RestrictRealtime,RestrictSUIDSGID,PrivateDevices,ProtectClock,ProtectHostname,ProtectKernelTunables,ProtectKernelModules,"+
			"ProtectKernelLogs,ProtectControlGroups,MemoryDenyWriteExecute mcsctl")
		for _, want := range []string{"SystemCallArchitectures=native", "RestrictAddressFamilies=AF_INET AF_INET6 AF_NETLINK AF_UNIX", // as systemd sorts them
			"RestrictNamespaces=yes", "LockPersonality=yes", "RestrictRealtime=yes", "RestrictSUIDSGID=yes", "PrivateDevices=yes",
			"ProtectClock=yes", "ProtectHostname=yes", "ProtectKernelTunables=yes", "ProtectKernelModules=yes", "ProtectKernelLogs=yes",
			"ProtectControlGroups=yes", "MemoryDenyWriteExecute=no"} { // Java writes the code that it runs
			if !strings.Contains("\n"+sandbox, "\n"+want+"\n") {
				t.Errorf("the unit does not have %s:\n%s", want, sandbox)
			}
		}
		ports := m.must(t, "ss -Hlntu")
		listening := regexp.MustCompile(`(?m)^\S+\s+\S+\s+\d+\s+\d+\s+(\S+):(\d+)\s`).FindAllStringSubmatch(ports, -1)
		if len(listening) == 0 {
			t.Errorf("nothing listens:\n%s", ports)
		}
		for _, l := range listening {
			if l[2] != strconv.Itoa(gamePort) {
				t.Errorf("%s:%s is open as well:\n%s", l[1], l[2], ports)
			}
		}
		if got := m.must(t, "stat -c '%U %G %a' /run/minecraft /run/minecraft/mcsctl.sock"); !strings.HasPrefix(got, "minecraft minecraft 750\n") {
			t.Errorf("the socket and its folder: %q", got)
		}
	})

	step("the group without logging in again", func(t *testing.T) {
		// ana is in the group, but this process does not have it, as after usermod.
		asAna := "setpriv --reuid ana --regid ana --clear-groups env HOME=/home/ana "
		out, code := m.run(t, asAna+"env MCSCTL_SG=1 mcsctl status")
		if code != 4 || !strings.Contains(out, "minecraft group") {
			t.Fatalf("without sg: exit %d\n%s", code, out)
		}
		out, code = m.run(t, asAna+"mcsctl status")
		if code != 0 || !strings.Contains(out, game) {
			t.Fatalf("with sg: exit %d\n%s", code, out)
		}
	})

	step("stop with a player", func(t *testing.T) {
		m.letPlayersIn(t, game)
		m.must(t, `runuser -u minecraft -- sed -i -E '/^\[server\]/,/^\[/ s/^warn_players = .*/warn_players = "5s"/' /etc/mcsctl/config.toml`)
		if got := m.must(t, "grep -c '^warn_players = \"5s\"' /etc/mcsctl/config.toml"); got != "1\n" {
			t.Fatalf("warn_players is 5s in %s places", got)
		}
		m.must(t, "runuser -u ana -- mcsctl restart")
		from := m.logLines(t)
		p := m.player(t, "Ana", 60, "will stop")
		eventually(t, "Ana joins", time.Minute, func() bool {
			return strings.Contains(m.logSince(t, from), "Ana joined the game")
		})
		// The service sees a login in what this Minecraft prints, also if the words change.
		if !slices.ContainsFunc(strings.Split(m.logSince(t, from), "\n"), supervisor.IsLogin) {
			t.Errorf("the service does not see Ana log in:\n%s", m.logSince(t, from))
		}
		out := m.must(t, "runuser -u ana -- mcsctl stop")
		t.Log(out)
		said := p.wait(t)
		t.Logf("the player:\n%s", said)
		told := regexp.MustCompile(`The server will stop in (\d+ seconds?)`).FindAllStringSubmatch(said, -1)
		var counted []string
		for _, c := range told {
			counted = append(counted, c[1])
		}
		if want := []string{"5 seconds", "3 seconds", "2 seconds", "1 second"}; !slices.Equal(counted, want) {
			t.Errorf("the player was told %q, want %q", counted, want)
		}
		// Not a keep-alive that took too long, nor anything else. Paper says it in words.
		shutdown := "multiplayer.disconnect.server_shutdown"
		if loader == "paper" {
			shutdown = "Server closed"
		}
		if !strings.Contains(said, "left: told") || !strings.Contains(said, shutdown) {
			t.Error("the player was not disconnected by the stop")
		}
		log := m.logSince(t, from)
		t.Logf("the log of Minecraft:\n%s", log)
		lines := strings.Split(strings.TrimSpace(log), "\n")
		saving, saved := lastLine(lines, "Saving worlds"), lastLine(lines, "Saving chunks for level")
		written := saved == len(lines)-1
		if loader == "paper" {
			// Paper goes on to say how it saved them, and that its files are written.
			written = saved < lastLine(lines, "All RegionFile I/O tasks to complete")
		}
		if saving < 0 || saving < lastLine(lines, "Ana lost connection") || saved < saving || !written {
			t.Error("the log does not end with the world saved")
		}
		if st := m.status(t); st.Phase != "stopped" {
			t.Errorf("after the stop: %s", st.Phase)
		}
		m.must(t, "runuser -u ana -- mcsctl start")
	})

	if loader == "vanilla" { // the game is the same in all of them
		step("the values of the commands are the game's", func(t *testing.T) { m.gameValues(t, game) })
	}

	step("players", m.players)
	step("maintenance", m.maintenance)

	step("systemctl stop saves the world", func(t *testing.T) {
		m.must(t, `runuser -u ana -- mcsctl cmd "time set 15000"`)
		before := m.must(t, "stat -c %Y.%y "+server+"/world/level.dat")
		m.must(t, "systemctl stop mcsctl")
		if got := m.unit(t, "Result"); got != "success" {
			t.Errorf("the unit ended with %q", got)
		}
		if after := m.must(t, "stat -c %Y.%y "+server+"/world/level.dat"); after == before {
			t.Error("level.dat was not written when it stopped")
		}
		// Not stopped on purpose: it starts with the service.
		m.must(t, "systemctl start mcsctl")
		eventually(t, "it runs", 3*time.Minute, func() bool { return m.status(t).Phase == "running" })
		out := m.must(t, `runuser -u ana -- mcsctl cmd "time query day"`)
		day := regexp.MustCompile(`is at (\d+) tick`).FindStringSubmatch(out)
		if day == nil {
			t.Fatalf("the time of day is not known:\n%s", out)
		}
		if n, _ := strconv.Atoi(day[1]); n < 15000 {
			t.Errorf("the time of day is %d: what was played before the stop is lost", n)
		}
	})

	step("a slow stop is waited for", func(t *testing.T) {
		// systemd would end everything after 15 s. The service asks for the 5 minutes that
		// Minecraft may need to save, and Java is frozen meanwhile.
		m.must(t, `mkdir -p /etc/systemd/system/mcsctl.service.d && printf '[Service]\nTimeoutStopSec=15s\n' >/etc/systemd/system/mcsctl.service.d/e2e-timeout.conf && systemctl daemon-reload`)
		defer m.must(t, "rm -f /etc/systemd/system/mcsctl.service.d/e2e-timeout.conf && systemctl daemon-reload")
		java := strconv.Itoa(m.javaPID(t))
		// With debug, systemd logs what the service tells it.
		level := strings.TrimSpace(m.must(t, "systemd-analyze log-level"))
		m.must(t, "systemd-analyze log-level debug")
		defer m.must(t, "systemd-analyze log-level "+level)
		began := time.Now()
		// After the SIGTERM and the SIGCONT of systemd, which would wake it up.
		m.must(t, `systemctl stop --no-block mcsctl
			for i in $(seq 3000); do
				[ "$(systemctl show -p SubState --value mcsctl)" = stop-sigterm ] && break
				sleep 0.01
			done
			[ "$(systemctl show -p SubState --value mcsctl)" = stop-sigterm ] || { echo "the stop did not begin in 30 s"; exit 1; }
			kill -STOP `+java)
		time.Sleep(25*time.Second - time.Since(began))
		if got := m.unit(t, "ActiveState") + " " + m.unit(t, "SubState"); got != "deactivating stop-sigterm" {
			t.Errorf("after 25 s the unit is %q", got)
		}
		if got := m.must(t, "ps -o stat= -p "+java); !strings.HasPrefix(got, "T") {
			t.Errorf("Java is %q", got)
		}
		notes := m.must(t, "journalctl _PID=1 --no-pager -o cat | grep 'mcsctl.service: Got notification message' || true")
		extend := regexp.MustCompile(`EXTEND_TIMEOUT_USEC=(\d+)`).FindAllStringSubmatch(notes, -1)
		if len(extend) == 0 {
			t.Errorf("no EXTEND_TIMEOUT_USEC:\n%s", notes)
		} else if us, _ := strconv.ParseInt(extend[len(extend)-1][1], 10, 64); time.Duration(us)*time.Microsecond < 5*time.Minute {
			t.Errorf("it asked for %v", time.Duration(us)*time.Microsecond)
		} else {
			t.Logf("it asked for %v", time.Duration(us)*time.Microsecond)
		}
		m.must(t, "kill -CONT "+java)
		eventually(t, "it stops", time.Minute, func() bool {
			return m.unit(t, "ActiveState") == "inactive"
		})
		if got := m.unit(t, "Result"); got != "success" {
			t.Errorf("the unit ended with %q", got)
		}
		m.must(t, "systemctl start mcsctl")
		eventually(t, "it runs", 3*time.Minute, func() bool { return m.status(t).Phase == "running" })
	})

	step("a unit with another user", func(t *testing.T) {
		m.must(t, "runuser -u ana -- mcsctl stop") // the server cannot write as ana
		m.must(t, `printf '[Service]\nUser=ana\n' >/etc/systemd/system/mcsctl.service.d/e2e-user.conf && systemctl daemon-reload && systemctl restart mcsctl`)
		out, _ := m.mcsctl(t, "status")
		m.must(t, "rm /etc/systemd/system/mcsctl.service.d/e2e-user.conf && systemctl daemon-reload && systemctl restart mcsctl")
		if !strings.Contains(out, "the service does not run as the user minecraft") {
			t.Errorf("no warning:\n%s", out)
		}
		if out, _ := m.mcsctl(t, "status"); strings.Contains(out, "does not run as") {
			t.Errorf("the warning stays:\n%s", out)
		}
	})

	step("a manifest of another version", func(t *testing.T) {
		manifest := server + "/" + "mcsctl.json"
		m.must(t, "runuser -u minecraft -- cp -p "+manifest+" "+manifest+".e2e")
		m.must(t, `runuser -u minecraft -- sed -i -E 's/("game_version": *")[^"]*"/\1`+other+`"/' `+manifest)
		out, code := m.mcsctl(t, "start")
		t.Log(out)
		if code == 0 {
			t.Error("it started")
		}
		if out, _ := m.run(t, "pgrep -a -x java"); out != "" {
			t.Errorf("Java was launched: %s", out)
		}
		out, code = m.mcsctl(t, "status")
		if code != 4 || !strings.Contains(out, other) || !strings.Contains(out, "the installed game is "+game+" and the world is "+game) {
			t.Errorf("status exits with %d:\n%s", code, out)
		}
		m.must(t, "runuser -u minecraft -- mv "+manifest+".e2e "+manifest)
		m.must(t, "runuser -u ana -- mcsctl start")
	})

	var made backup.Info
	step("a backup with a player", func(t *testing.T) {
		eventually(t, "it runs", 3*time.Minute, func() bool { return m.status(t).Phase == "running" })
		m.must(t, `runuser -u ana -- mcsctl cmd "whitelist add Ana"`)
		from := m.logLines(t)
		p := m.player(t, "Ana", 600, "backup")
		eventually(t, "Ana joins", time.Minute, func() bool {
			return strings.Contains(m.logSince(t, from), "Ana joined the game")
		})
		out, code := m.mcsctl(t, "backup create --now")
		t.Log(out)
		if code != 0 {
			t.Fatalf("backup create exits with %d", code)
		}
		m.must(t, `runuser -u ana -- mcsctl cmd "kick Ana"`)
		t.Logf("the player:\n%s", p.wait(t))
		log := strings.Split(m.logSince(t, from), "\n")
		if off, on := lastLine(log, "Automatic saving is now disabled"), lastLine(log, "Automatic saving is now enabled"); off < 0 || on < off {
			t.Errorf("the log of Minecraft does not turn saving off and on again:\n%s", strings.Join(log, "\n"))
		}
		made = m.manual(t)
		m.must(t, "runuser -u ana -- mcsctl backup rename "+made.ID+" 'Before the wedding'")
		if name := m.manual(t).Name; name != "Before the wedding" {
			t.Errorf("the name is %q", name)
		}
		got := m.must(t, "cd "+data+"/backups && stat -c %s "+made.ID+".tar.gz && sha256sum "+made.ID+".tar.gz")
		if want := fmt.Sprintf("%d\n%s  %s.tar.gz\n", made.Size, made.SHA256, made.ID); got != want {
			t.Errorf("the archive is:\n%s\nand its ficha says:\n%s", got, want)
		}
	})

	step("restore it", func(t *testing.T) {
		m.must(t, `runuser -u ana -- mcsctl cmd "whitelist remove Ana"`)
		if m.whitelisted(t, "Ana") {
			t.Fatal("Ana is still on the whitelist")
		}
		first := m.must(t, "head -n 3 "+latestLog)
		java := m.javaPID(t)
		out, code := m.mcsctl(t, "backup restore "+made.ID+" --yes --now --backup-first")
		t.Log(out)
		if code != 0 {
			t.Fatalf("backup restore exits with %d", code)
		}
		eventually(t, "it runs", 3*time.Minute, func() bool { return m.status(t).Phase == "running" })
		if !m.whitelisted(t, "Ana") {
			t.Error("Ana is not on the whitelist")
		}
		if got := m.javaPID(t); got == java {
			t.Errorf("Java is still %d", got)
		}
		// Minecraft rolls latest.log when it starts: the old one is still in logs/.
		if logs := m.must(t, "zcat -f "+server+"/logs/*"); !strings.Contains(logs, first) {
			t.Errorf("logs/ lost the start of the log before:\n%s", first)
		}
		if !slices.ContainsFunc(m.backups(t), func(i backup.Info) bool { return i.Kind == backup.BeforeRestore }) {
			t.Errorf("no before-restore backup: %+v", m.backups(t))
		}
		m.must(t, "runuser -u ana -- mcsctl config set backups.every 24h")
		if left := time.Until(m.status(t).NextBackup); left < 23*time.Hour || left > 25*time.Hour {
			t.Errorf("the next automatic backup is in %s, not a day after the restore", left)
		}
	})

	step("restore it without a backup first", func(t *testing.T) {
		m.must(t, `runuser -u ana -- mcsctl cmd "whitelist remove Ana"`)
		if m.whitelisted(t, "Ana") {
			t.Fatal("Ana is still on the whitelist")
		}
		before := m.backups(t)
		out, code := m.mcsctl(t, "backup restore "+made.ID+" --yes --now")
		t.Log(out)
		if code != 0 || !strings.Contains(out, i18n.New("en").T("cli.restore_loses")) {
			t.Fatalf("backup restore exits with %d", code)
		}
		eventually(t, "it runs", 3*time.Minute, func() bool { return m.status(t).Phase == "running" })
		if !m.whitelisted(t, "Ana") {
			t.Error("Ana is not on the whitelist")
		}
		if got := m.backups(t); len(got) != len(before) {
			t.Errorf("the backups were %+v and are %+v", before, got)
		}
		if left := m.must(t, "ls "+server+"/.mcsctl"); strings.Contains(left, "restore-") {
			t.Errorf("left in .mcsctl: %s", left)
		}
	})

	step("a backup of another version", func(t *testing.T) {
		m.must(t, "cat >/tmp/e2e-other.sh <<'EOF'\n"+otherBackup+"EOF")
		id := strings.TrimSpace(m.must(t, "runuser -u minecraft -- bash /tmp/e2e-other.sh "+made.ID+" "+other))
		if !backup.ValidID(id) {
			t.Fatalf("the new ID %q", id)
		}
		if got := m.must(t, "cd "+data+"/backups && stat -c '%a %U %G' "+id+".tar.gz "+id+".json"); got != strings.Repeat("640 minecraft minecraft\n", 2) {
			t.Errorf("its files: %q", got)
		}
		list := m.must(t, "runuser -u ana -- mcsctl backup list --json")
		if !slices.ContainsFunc(m.backups(t), func(i backup.Info) bool { return i.ID == id && i.GameVersion == other }) {
			t.Fatalf("not listed:\n%s", list)
		}
		java := m.javaPID(t)
		out, code := m.mcsctl(t, "backup restore "+id+" --yes")
		t.Log(out)
		en := i18n.New("en")
		if code != 1 || !strings.Contains(out, en.T("cli.restore_needs_confirm", other, id)) ||
			strings.Contains(out, en.T("backup.corrupt", id+".tar.gz")) || strings.Contains(out, en.T("backup.not_found", id)) {
			t.Errorf("backup restore exits with %d", code)
		}
		if !m.whitelisted(t, "Ana") {
			t.Error("Ana is not on the whitelist")
		}
		if got := m.javaPID(t); got != java {
			t.Errorf("Java was %d and is %d", java, got)
		}
		if got := m.must(t, "runuser -u ana -- mcsctl backup list --json"); got != list {
			t.Errorf("the backups were:\n%s\nand are:\n%s", list, got)
		}
	})

	if loader != "vanilla" { // Vanilla has no mods
		step("a mod update", func(t *testing.T) { m.modUpdate(t, game) })
		if loader == "fabric" {
			step("mods: a chain, an update and a set that does not start", func(t *testing.T) { m.fabricMods(t, game) })
		} else {
			step("plugins: one that does not load", func(t *testing.T) { m.paperPlugins(t, game) })
		}
		step("the lines of starts that fail", m.failedStarts)
		step("mods: search, add, change version, own jars and one of root", func(t *testing.T) { m.addMods(t, game) })
	}

	step("a version change and back", func(t *testing.T) { m.versionChange(t, game) })

	var kept backup.Info
	step("delete the server", func(t *testing.T) {
		// The restore restarted the automatic backup clock: only an operation can still be running.
		eventually(t, "no operation", 3*time.Minute, func() bool { return m.status(t).Operation == nil })
		out, code := m.mcsctl(t, "delete-server --confirm confirm --now")
		t.Log(out)
		if code != 0 {
			t.Fatalf("delete-server exits with %d", code)
		}
		if out, _ := m.mcsctl(t, "status"); !strings.Contains(out, "mcsctl setup") {
			t.Errorf("status:\n%s", out)
		}
		list := m.backups(t)
		i := slices.IndexFunc(list, func(i backup.Info) bool { return i.Kind == backup.BeforeDelete })
		if i < 0 || !list[i].Permanent {
			t.Fatalf("no permanent before-delete backup: %+v", list)
		}
		kept = list[i]
		m.must(t, "ls "+server+".logs-*/logs/latest.log")
	})

	step("restore it without a server", func(t *testing.T) {
		from := len(m.journal(t))
		out, code := m.mcsctl(t, "backup restore "+kept.ID+" --yes")
		t.Log(out)
		if code != 0 {
			t.Fatalf("backup restore exits with %d", code)
		}
		eventually(t, "it runs", 3*time.Minute, func() bool { return m.status(t).Phase == "running" })
		if out, code := m.mcsctl(t, "status"); code != 0 {
			t.Errorf("status exits with %d:\n%s", code, out)
		}
		if !m.whitelisted(t, "Ana") {
			t.Error("Ana is not on the whitelist")
		}
		if journal := m.journal(t)[from:]; strings.Contains(strings.ToLower(journal), "download") {
			t.Errorf("the service downloaded something:\n%s", journal)
		}
		if out, _ := m.run(t, "grep -i download "+latestLog); out != "" {
			t.Errorf("Minecraft downloaded something:\n%s", out)
		}
	})

	if loader != "vanilla" { // the quickest to set up again
		step("a setup with mods on a new machine", func(t *testing.T) {
			m.must(t, "systemctl stop mcsctl") // one server at a time
			setupMods(t, image, loader, game, bin)
		})
		return
	}

	// As the owner did to start over, with the service running.
	step("the server folder removed while Minecraft runs", func(t *testing.T) {
		m.must(t, "rm -rf "+server)
		eventually(t, "the warning", time.Minute, func() bool {
			return slices.ContainsFunc(m.status(t).Warnings, func(w struct{ Key string }) bool { return w.Key == "daemon.server_folder_gone" })
		})
		out, _ := m.mcsctl(t, "status")
		if !strings.Contains(out, "mcsctl stop") {
			t.Errorf("status does not say what to do:\n%s", out)
		}
		m.mcsctl(t, "stop") // it saves where nobody sees it any more
		var last status
		defer func() {
			if t.Failed() {
				out, _ := m.run(t, "ls -la "+server)
				t.Logf("the last status: %+v\n%s", last, out)
			}
		}()
		eventually(t, "a new folder", time.Minute, func() bool {
			last = m.status(t)
			_, code := m.run(t, "test -d "+server)
			return last.Setup == "new" && code == 0
		})
		if got := m.must(t, "stat -c '%U %G %a' "+server); got != "minecraft minecraft 750\n" {
			t.Errorf("the new folder is %q", got)
		}
		m.must(t, "runuser -u ana -- mcsctl setup --accept-eula --loader "+loader+" --version "+game+" --memory "+serverMemory)
		if st := m.status(t); st.Phase != "running" || st.GameVersion != game {
			t.Fatalf("after a new setup: %+v", st)
		}
	})

	step("the folder of the service removed while Minecraft runs", func(t *testing.T) {
		restarts := m.unit(t, "NRestarts")
		// Minecraft can write in it meanwhile, and rm then finds a folder that is not empty.
		m.must(t, "for i in $(seq 20); do rm -rf "+data+" && exit; done; exit 1")
		eventually(t, "the status says it", time.Minute, func() bool { return m.status(t).Reason.Key == "daemon.folder_gone" })
		out, _ := m.mcsctl(t, "status")
		if !strings.Contains(out, "sudo systemctl restart mcsctl") {
			t.Errorf("status does not say what to do:\n%s", out)
		}
		// Once nothing runs, the service starts again by itself, and systemd makes the
		// folder.
		m.mcsctl(t, "stop")
		eventually(t, "the service starts again", 2*time.Minute, func() bool {
			return m.unit(t, "NRestarts") != restarts && m.unit(t, "ActiveState") == "active"
		})
		eventually(t, "it answers", time.Minute, func() bool { return m.status(t).Setup == "new" })
		if journal := m.journal(t); !strings.Contains(journal, "so that systemd starts it again") {
			t.Errorf("the journal does not say why it ended:\n%s", journal)
		}
		m.must(t, "runuser -u ana -- mcsctl setup --accept-eula --loader "+loader+" --version "+game+" --memory "+serverMemory)
		if st := m.status(t); st.Phase != "running" || st.GameVersion != game {
			t.Fatalf("after a new setup: %+v", st)
		}
	})
}

// otherBackup makes, from the backup $1, one of the game version $2, as anyone in the
// group could, and prints its ID.
const otherBackup = `set -euo pipefail
dir=` + data + `/backups
now=$(date -u +%s)
id=$(date -u -d "@$now" +%Y%m%d-%H%M%S)-OTHER
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
tar -xzf "$dir/$1.tar.gz" -C "$work"
cd "$work"
for f in mcsctl-backup.json mcsctl.json; do
	jq --arg v "$2" '.game_version = $v' "$f" >"$f.new"
	mv "$f.new" "$f"
done
mapfile -t names < <(ls -A | grep -vxF mcsctl-backup.json)
tar -czf "$dir/$id.tar.gz" "${names[@]}" mcsctl-backup.json
jq --arg id "$id" --arg at "$(date -u -d "@$now" +%Y-%m-%dT%H:%M:%SZ)" --arg v "$2" \
	--argjson size "$(stat -c %s "$dir/$id.tar.gz")" --arg sum "$(sha256sum "$dir/$id.tar.gz" | cut -d " " -f 1)" \
	'.id = $id | .created = $at | .game_version = $v | .size = $size | .sha256 = $sum' "$dir/$1.json" >"$dir/$id.json"
chmod 640 "$dir/$id.tar.gz" "$dir/$id.json"
echo "$id"
`

// modUpdate puts version 1 of a mod, or a plugin with Paper, in the server, and
// updates it to version 2 from a local Modrinth. Neither has any class: a Fabric mod
// without entrypoints needs none, and Paper says that the plugin cannot load and goes
// on.
func (m *machine) modUpdate(t *testing.T, game string) {
	dir := m.modDir()
	v1, v2 := m.mod("mod", 1, game), m.mod("mod", 2, game)
	m.putJar(t, v1, v1.File)
	m.fakeModrinth(t, v1, v2)
	eventually(t, "it runs", 3*time.Minute, func() bool { return m.status(t).Phase == "running" })

	en := i18n.New("en")
	out, code := m.mcsctl(t, "updates check")
	t.Log(out)
	if want := en.T("cli.update_mod", v1.Title, v1.Number, v2.Number); code != 0 || !strings.Contains(out, want) {
		t.Fatalf("updates check exits with %d, without %q", code, want)
	}
	out, code = m.mcsctl(t, "updates apply --yes")
	t.Log(out)
	if code != 0 {
		t.Fatalf("updates apply exits with %d", code)
	}
	if got := m.must(t, "ls "+dir); !strings.Contains(got, v2.File) || strings.Contains(got, v1.File) {
		t.Errorf("%s has:\n%s", dir, got)
	}
	if out, code := m.mcsctl(t, "status"); code != 0 {
		t.Errorf("status exits with %d:\n%s", code, out)
	}
	if !slices.ContainsFunc(m.backups(t), func(i backup.Info) bool { return i.Kind == backup.BeforeChange }) {
		t.Errorf("no before-change backup: %+v", m.backups(t))
	}
	out, code = m.mcsctl(t, `cmd "list"`)
	if code != 0 || !regexp.MustCompile(`There are 0 of a max of \d+ players online`).MatchString(out) {
		t.Errorf("cmd list exits with %d:\n%s", code, out)
	}
	// What Minecraft said of it, to be seen, not checked: its words are not ours.
	said, _ := m.run(t, "grep -i -A2 e2emod "+latestLog)
	t.Logf("the log of Minecraft on the mod:\n%s", said)
}

// modDir is where the server keeps its mods, or its plugins with Paper.
func (m *machine) modDir() string {
	if m.loader == "paper" {
		return server + "/plugins"
	}
	return server + "/mods"
}

// mod returns version n of the mod e2e-name, as Modrinth has it for games.
func (m *machine) mod(name string, n int, games ...string) modrinthtest.Version {
	jar := modrinthtest.FabricJar
	if m.loader == "paper" {
		jar = modrinthtest.PluginJar
	}
	number := fmt.Sprintf("%d.0.0", n)
	return modrinthtest.Version{ID: fmt.Sprintf("e2e%s%d", name, n), Project: "e2e" + name, Title: "E2E " + strings.ToUpper(name[:1]) + name[1:],
		Number: number, Published: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, n), Games: games, Loaders: []string{m.loader},
		Jar: jar("e2e"+name, number), File: "e2e-" + name + "-" + number + ".jar"}
}

// putJar puts the jar of v among the mods of the server as file, as its owner would with sudo
// cp: the jar is of root, and the service has to move it all the same.
func (m *machine) putJar(t *testing.T, v modrinthtest.Version, file string) {
	t.Helper()
	local := filepath.Join(t.TempDir(), file)
	if err := os.WriteFile(local, v.Jar, 0o644); err != nil {
		t.Fatal(err)
	}
	m.copyIn(t, local, "/root/"+file) // /tmp is a tmpfs that docker cp does not see
	dir := m.modDir()
	m.must(t, "runuser -u minecraft -- mkdir -p "+dir+" && install -o root -g root -m 644 /root/"+file+" "+dir+"/"+file)
}

// versionChange changes the game to another version and back. A mod that only has a
// version for game is turned off there, and can be turned on again back in game.
// Minecraft may refuse an older version with a newer world: then the change is undone,
// and either outcome is right.
func (m *machine) versionChange(t *testing.T, game string) {
	to, newer := m.changeTarget(t, game)
	t.Logf("from %s to %s, newer: %v", game, to, newer)
	mods := m.loader != "vanilla" // Vanilla has no mods
	var old modrinthtest.Version
	if mods {
		old = m.mod("old", 1, game)
		m.putJar(t, old, old.File)
		m.fakeModrinth(t, m.mod("mod", 2, game, to), old)
		eventually(t, "it runs", 3*time.Minute, func() bool { return m.status(t).Phase == "running" })
	}

	en := i18n.New("en")
	out, code := m.mcsctl(t, "upgrade --check "+to)
	t.Log(out)
	if code != 0 {
		t.Fatalf("upgrade --check exits with %d", code)
	}
	if off := en.T("cli.update_off", old.Title, en.T("cli.why.no_version")); mods && !strings.Contains(out, off) {
		t.Errorf("upgrade --check does not say %q", off)
	}
	if _, changed := m.changeGame(t, game, to, newer); !changed {
		t.Logf("Minecraft %s did not start with the world of %s: the server is back as it was", to, game)
		return
	}
	if mods {
		if got := m.must(t, "ls "+m.modDir()); !strings.Contains(got, old.File+".disabled\n") {
			t.Errorf("%s is not turned off:\n%s", old.File, got)
		}
	}
	out, code = m.mcsctl(t, "restart")
	t.Log(out)
	eventually(t, "it runs", 3*time.Minute, func() bool { return m.status(t).Phase == "running" })
	if out, scode := m.mcsctl(t, "status"); code != 0 || scode != 0 {
		t.Fatalf("restart exits with %d, and status with %d:\n%s", code, scode, out)
	}

	back, changed := m.changeGame(t, to, game, false)
	if !changed {
		t.Logf("back: Minecraft %s did not start with the world of %s: the server stays in %s", game, to, to)
		return
	}
	t.Logf("back: the server is in %s again", game)
	// The change back turns on again what the change there turned off.
	if mods {
		if on := en.T("cli.update_reenable", old.Title, old.Number, old.Number); !strings.Contains(back, on) {
			t.Errorf("upgrade does not say %q", on)
		}
		if got := m.must(t, "ls "+m.modDir()); !strings.Contains(got, old.File+"\n") {
			t.Errorf("%s is not turned on:\n%s", old.File, got)
		}
	}
}

// changeTarget returns the version to change game to: the first listed that is newer,
// or else the first other one, which is older.
func (m *machine) changeTarget(t *testing.T, game string) (to string, newer bool) {
	t.Helper()
	out, code := m.mcsctl(t, "upgrade --list")
	if code != 0 {
		t.Fatalf("upgrade --list exits with %d:\n%s", code, out)
	}
	mark := "  " + i18n.New("en").T("cli.upgrade_installed")
	var versions []string
	installed := -1
	for i, line := range strings.Split(strings.TrimSpace(out), "\n") {
		v, ok := strings.CutSuffix(line, mark)
		if ok && v == game {
			installed = i
		}
		versions = append(versions, v)
	}
	if installed < 0 || len(versions) < 2 {
		t.Fatalf("upgrade --list does not mark %s as installed, or has nothing else:\n%s", game, out)
	}
	if installed > 0 {
		return versions[0], true
	}
	return versions[1], false
}

// changeGame changes the game from one version to another, and returns what upgrade
// said and whether it changed.
// If it must not, the other outcome is also right: Minecraft did not start, and the
// server is back as it was, from a new before-change backup.
func (m *machine) changeGame(t *testing.T, from, to string, must bool) (string, bool) {
	t.Helper()
	before := m.backups(t)
	out, code := m.mcsctl(t, "upgrade "+to+" --confirm "+to)
	t.Log(out)
	eventually(t, "the change ends", 5*time.Minute, func() bool {
		st := m.status(t)
		return st.Operation == nil && st.Phase == "running"
	})
	if st, scode := m.mcsctl(t, "status"); scode != 0 {
		t.Fatalf("status exits with %d:\n%s", scode, st)
	}
	game := m.status(t).GameVersion
	if game == to {
		if code != 0 {
			t.Fatalf("upgrade exits with %d, and the server is in %s", code, to)
		}
		// The world is saved once Minecraft has started, and the change is forgotten.
		eventually(t, "the change is settled", 2*time.Minute, func() bool {
			_, code := m.run(t, "jq -e '.change == null' "+data+"/state.json")
			return code == 0
		})
		if v := m.worldVersion(t); v != to {
			t.Errorf("the world is of %q, not %s", v, to)
		}
		return out, true
	}
	if must || game != from || code == 0 {
		t.Fatalf("upgrade exits with %d, and the server is in %s", code, game)
	}
	i := slices.IndexFunc(m.backups(t), func(b backup.Info) bool {
		return b.Kind == backup.BeforeChange && !slices.ContainsFunc(before, func(o backup.Info) bool { return o.ID == b.ID })
	})
	if i < 0 {
		t.Fatalf("no new before-change backup: %+v", m.backups(t))
	}
	en := i18n.New("en")
	failed, _, _ := strings.Cut(en.T("update.failed", "\x00"), "\x00")
	if back := en.T("update.put_back", m.backups(t)[i].ID); !strings.Contains(out, failed) || !strings.Contains(out, back) {
		t.Errorf("upgrade does not say %q and %q", failed, back)
	}
	if v := m.worldVersion(t); v != from {
		t.Errorf("the world is of %q, not %s", v, from)
	}
	return out, false
}

// worldVersion returns the game version that the world was last saved with.
func (m *machine) worldVersion(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	m.copyOut(t, server, dir, "server.properties", "world/level.dat")
	v, err := instance.WorldVersion(dir)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// backups returns what backup list --json says, newest first.
func (m *machine) backups(t *testing.T) []backup.Info {
	t.Helper()
	var list []backup.Info
	for line := range strings.Lines(m.must(t, "runuser -u ana -- mcsctl backup list --json")) {
		var i backup.Info
		if err := json.Unmarshal([]byte(line), &i); err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		list = append(list, i)
	}
	return list
}

// manual returns the only manual backup.
func (m *machine) manual(t *testing.T) backup.Info {
	t.Helper()
	var found []backup.Info
	for _, i := range m.backups(t) {
		if i.Kind == backup.Manual {
			found = append(found, i)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the manual backups: %+v", found)
	}
	return found[0]
}

// whitelisted reports whether name is in whitelist.json.
func (m *machine) whitelisted(t *testing.T, name string) bool {
	t.Helper()
	out := m.must(t, `jq --arg n `+name+` 'any(.[]; .name == $n)' `+server+`/whitelist.json`)
	return out == "true\n"
}

// gameVersions returns the version to install, and another real one.
func gameVersions(t *testing.T) (game, other string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://meta.fabricmc.net/v2/versions/game", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var versions []struct {
		Version string
		Stable  bool
	}
	if err := json.NewDecoder(resp.Body).Decode(&versions); err != nil {
		t.Fatal(err)
	}
	var stable []string
	for _, v := range versions {
		if v.Stable {
			stable = append(stable, v.Version)
		}
	}
	if len(stable) < 2 {
		t.Fatalf("Fabric offers %v", stable)
	}
	// Always the same one, so that a new release does not change what is tested.
	if !slices.Contains(stable, wantedGame) {
		t.Fatalf("Fabric does not offer Minecraft %s any more: %v", wantedGame, stable)
	}
	game = wantedGame
	for _, v := range stable {
		if v != game {
			return game, v
		}
	}
	panic("unreachable")
}

type binaries struct{ older, newer, player, modrinth string }

// buildAll builds mcsctl twice, with two versions, the player and the fake Modrinth, for
// the machine of Docker.
func buildAll(t *testing.T) binaries {
	t.Helper()
	arch := strings.TrimSpace(docker(t, "version", "--format", "{{.Server.Arch}}"))
	dir := t.TempDir()
	build := func(out, pkg string, flags ...string) string {
		path := filepath.Join(dir, out)
		cmd := exec.Command("go", append(append([]string{"build", "-trimpath"}, flags...), "-o", path, pkg)...)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", pkg, err, out)
		}
		return path
	}
	return binaries{
		older:    build("mcsctl-old", "../../cmd/mcsctl", "-ldflags", "-X main.version="+oldVersion),
		newer:    build("mcsctl-new", "../../cmd/mcsctl", "-ldflags", "-X main.version="+newVersion),
		player:   build("player", "./player"),
		modrinth: build("modrinth", "./modrinth"),
	}
}

// docker runs docker and returns its output, or fails.
func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// machine is the container, with systemd as its first process.
type machine struct {
	name   string
	loader string // of the server that it has, which says what its Java runs
	uid    string // of minecraft
}

// runID returns the ID of this run, which make e2e chooses to remove what is left if it
// is interrupted.
func runID() string {
	if run := os.Getenv("MCSCTL_E2E_RUN"); run != "" {
		return run
	}
	idOnce.Do(func() {
		id := make([]byte, 4)
		rand.Read(id)
		randomID = hex.EncodeToString(id)
	})
	return randomID
}

var (
	idOnce   sync.Once
	randomID string
)

// build builds the image of dockerfile, with what is in dir, and returns its name, which
// ends in what. It is removed at the end, whatever happens, and so is the image that it
// starts from if this run brought it.
func build(t *testing.T, dockerfile, dir, what string) string {
	t.Helper()
	run := runID()
	name := label + "-" + run + "-" + what
	base := baseImage(t, dockerfile)
	_, err := exec.Command("docker", "image", "inspect", base).Output()
	pulled := err != nil
	t.Cleanup(func() {
		exec.Command("docker", "image", "rm", "--force", name).Run()
		if pulled { // only if this run brought it
			exec.Command("docker", "image", "rm", base).Run()
		}
	})
	docker(t, "build", "--quiet", "--label", label+"="+run, "--tag", name, "--file", dockerfile, dir)
	return name
}

// start runs a container of image, called after what, for a server of loader. It is
// removed at the end, whatever happens. It is not privileged and nothing of it is
// published: it has its own cgroups, and CAP_SYS_ADMIN for systemd and the namespaces of
// the unit.
func start(t *testing.T, image, what, loader string) *machine {
	t.Helper()
	run := runID()
	name := label + "-" + run + "-" + what
	t.Cleanup(func() { exec.Command("docker", "rm", "--force", "--volumes", name).Run() })
	args := []string{"run", "--detach", "--name", name, "--label", label + "=" + run, "--hostname", what,
		"--cgroupns=private", "--tmpfs", "/run", "--tmpfs", "/run/lock", "--cap-add", "SYS_ADMIN"}
	// AppArmor, where there is, does not let systemd mount anything.
	if strings.Contains(docker(t, "info", "--format", "{{json .SecurityOptions}}"), "apparmor") {
		args = append(args, "--security-opt", "apparmor=unconfined")
	}
	docker(t, append(args, image)...)
	m := &machine{name: name, loader: loader}
	// How much memory the machine and the service took at most, to know what the tests
	// need. Before the container is removed; t.Context has ended by then.
	t.Cleanup(func() {
		out, _ := exec.Command("docker", "exec", name, "sh", "-c",
			`s=$(systemctl show -P MemoryPeak mcsctl.service); case $s in "" | *[!0-9]*) s=0 ;; esac
			echo "$(($(cat /sys/fs/cgroup/memory.peak) >> 20)) MiB, the service $((s >> 20)) MiB"`).CombinedOutput()
		t.Logf("the most memory used by the machine: %s", strings.TrimSpace(string(out)))
	})
	eventually(t, "systemd", 2*time.Minute, func() bool {
		out, _ := m.run(t, "systemctl is-system-running")
		return out == "running\n" || out == "degraded\n"
	})
	if out, _ := m.run(t, "systemctl --failed --no-legend"); out != "" {
		t.Logf("units that failed:\n%s", out)
	}
	return m
}

// baseImage returns the image that a Dockerfile starts from.
func baseImage(t *testing.T, dockerfile string) string {
	t.Helper()
	data, err := os.ReadFile(dockerfile)
	if err != nil {
		t.Fatal(err)
	}
	from := regexp.MustCompile(`(?m)^FROM\s+(\S+)`).FindSubmatch(data)
	if from == nil {
		t.Fatalf("%s has no FROM", dockerfile)
	}
	return string(from[1])
}

// install puts mcsctl and its unit in place and starts it, as the package will do.
func (m *machine) install(t *testing.T, bin binaries) {
	t.Helper()
	m.copyIn(t, bin.older, "/usr/bin/mcsctl")
	m.copyIn(t, bin.player, "/usr/local/bin/player")
	m.copyIn(t, bin.modrinth, "/usr/local/bin/modrinth")
	m.copyIn(t, "../../packaging/mcsctl.service", "/etc/systemd/system/mcsctl.service")
	m.must(t, `set -e
		chmod 755 /usr/bin/mcsctl /usr/local/bin/player /usr/local/bin/modrinth
		chmod 644 /etc/systemd/system/mcsctl.service
		useradd --system --user-group --home-dir /nonexistent --shell /usr/sbin/nologin minecraft
		install -d -o minecraft -g minecraft /etc/mcsctl
		useradd --create-home --groups minecraft ana
		systemctl daemon-reload
		systemctl enable --now mcsctl`)
	m.uid = strings.TrimSpace(m.must(t, "id -u minecraft"))
	out, code := m.mcsctl(t, "status")
	if code != 3 || !strings.Contains(out, "mcsctl setup") {
		t.Fatalf("before setup, status exits with %d:\n%s", code, out)
	}
}

// fakeModrinth serves versions from a fake Modrinth in the machine, and restarts the
// service to ask it instead of the real one.
func (m *machine) fakeModrinth(t *testing.T, versions ...modrinthtest.Version) {
	t.Helper()
	const dir = "/srv/modrinth"
	local := t.TempDir()
	type entry struct {
		modrinthtest.Version
		Path string
	}
	var index []entry
	for _, v := range versions {
		name := v.ID + ".jar"
		if err := os.WriteFile(filepath.Join(local, name), v.Jar, 0o644); err != nil {
			t.Fatal(err)
		}
		v.Jar = nil
		index = append(index, entry{v, dir + "/" + name})
	}
	data, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "index.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	m.must(t, "mkdir -p "+dir)
	docker(t, "cp", local+"/.", m.name+":"+dir)
	m.must(t, `set -e
		chown -R root:root `+dir+`
		systemctl stop e2e-modrinth 2>/dev/null || true
		systemd-run --unit e2e-modrinth -p User=nobody /usr/local/bin/modrinth -addr 127.0.0.1:8090 -index `+dir+`/index.json
		for i in $(seq 100); do
			(exec 3<>/dev/tcp/127.0.0.1/8090) 2>/dev/null && break
			sleep 0.1
		done
		(exec 3<>/dev/tcp/127.0.0.1/8090) 2>/dev/null || { systemctl status e2e-modrinth --no-pager; echo "the fake Modrinth does not answer in 10 s"; exit 1; }
		mkdir -p /etc/systemd/system/mcsctl.service.d
		printf '[Service]\nEnvironment=MCSCTL_MODRINTH=http://127.0.0.1:8090/v2\n' >/etc/systemd/system/mcsctl.service.d/e2e-modrinth.conf
		systemctl daemon-reload
		systemctl restart mcsctl`)
}

// run runs a script as root in the machine and returns what it wrote and its exit code.
func (m *machine) run(t *testing.T, script string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "exec", m.name, "bash", "-c", script).CombinedOutput()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return string(out), exit.ExitCode()
	case err != nil:
		t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return string(out), 0
}

// must is run for scripts that have to work.
func (m *machine) must(t *testing.T, script string) string {
	t.Helper()
	out, code := m.run(t, script)
	if code != 0 {
		t.Fatalf("%s\nexit %d:\n%s", script, code, out)
	}
	return out
}

// mcsctl runs mcsctl as ana, who is in the minecraft group.
func (m *machine) mcsctl(t *testing.T, args string) (string, int) {
	t.Helper()
	return m.run(t, "runuser -u ana -- mcsctl "+args)
}

type status struct {
	Phase       string
	Loader      string
	GameVersion string `json:"game_version"`
	Configured  bool
	Setup       string
	Operation   *struct{ Name string }
	Reason      struct{ Key string }
	Warnings    []struct{ Key string }
	Version     string
	Started     time.Time
	NextBackup  time.Time `json:"next_backup"`
	Maintenance *struct {
		Reason string
		Open   bool
	}
}

func (m *machine) status(t *testing.T) status {
	t.Helper()
	out, _ := m.mcsctl(t, "status --json")
	var st status
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("status --json: %v\n%s", err, out)
	}
	return st
}

// unit returns a property of the unit.
func (m *machine) unit(t *testing.T, property string) string {
	t.Helper()
	return strings.TrimSpace(m.must(t, "systemctl show --value -p "+property+" mcsctl"))
}

func (m *machine) mainPID(t *testing.T) int {
	t.Helper()
	pid, err := strconv.Atoi(m.unit(t, "MainPID"))
	if err != nil || pid == 0 {
		t.Fatalf("main PID: %d, %v", pid, err)
	}
	return pid
}

// javaPID returns the PID of the Java of the server. There can be another Java in the
// unit: the one that learns the commands of the game, after the server starts.
func (m *machine) javaPID(t *testing.T) int {
	t.Helper()
	pid := m.serverJava(t)
	if pid == 0 {
		t.Fatal("the Java of the server is not running")
	}
	return pid
}

// serverJava returns the PID of the Java of the server, or 0 if it is not running: a
// child of the service that runs the jar of the loader, as the service starts it. The
// Java that learns the commands runs Mojang's jar with --reports instead.
func (m *machine) serverJava(t *testing.T) int {
	t.Helper()
	out := m.must(t, `echo "$(systemctl show -p MainPID --value mcsctl)"
		for p in $(pgrep -x java); do
			read -r _ _ _ ppid _ </proc/$p/stat 2>/dev/null || continue
			args=$(tr '\0' '\t' </proc/$p/cmdline 2>/dev/null) || continue
			echo "$p $ppid $args"
		done`)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	main := strings.TrimSpace(lines[0])
	jar := instance.LaunchJar(instance.Manifest{Loader: m.loader})
	var found []string
	for _, l := range lines[1:] {
		f := strings.SplitN(l, " ", 3)
		if len(f) == 3 && f[1] == main && runsJar(strings.Split(f[2], "\t"), jar) {
			found = append(found, f[0])
		}
	}
	switch len(found) {
	case 0:
		return 0
	case 1:
		pid, _ := strconv.Atoi(found[0])
		return pid
	}
	t.Fatalf("more than one Java of the server, with the service %s:\n%s", main, out)
	return 0
}

// runsJar reports whether the command line args runs jar as the server: java ... -jar
// jar nogui.
func runsJar(args []string, jar string) bool {
	for i := 0; i+2 < len(args); i++ {
		if args[i] == "-jar" && args[i+1] == jar && args[i+2] == "nogui" {
			return true
		}
	}
	return false
}

// completionPath is where the service keeps the commands of a version of the game.
func completionPath(game string) string { return "/var/lib/mcsctl/completion/" + game + ".json" }

// waitForCommands waits until the service has learnt the commands of game, and its
// generator has ended.
func (m *machine) waitForCommands(t *testing.T, game string) {
	t.Helper()
	path := completionPath(game)
	eventually(t, "the commands of "+game, 5*time.Minute, func() bool {
		_, code := m.run(t, "test -s "+path)
		return code == 0
	})
	var data complete.Data
	if err := json.Unmarshal([]byte(m.must(t, "cat "+path)), &data); err != nil || data.Root == nil {
		t.Fatalf("%s: %v, root %v", path, err, data.Root)
	}
	whitelist := false
	for _, c := range data.Root.Children {
		whitelist = whitelist || c.Literal && c.Name == "whitelist"
	}
	if data.Game != game || !whitelist {
		t.Errorf("%s is for %q, and has whitelist: %v", path, data.Game, whitelist)
	}
	eventually(t, "the generator ends", time.Minute, func() bool { return m.generators(t) == "" })
}

// generators returns the PIDs of the Javas that generate the reports of the game, one a
// line, or "".
func (m *machine) generators(t *testing.T) string {
	t.Helper()
	return m.must(t, `for p in $(pgrep -x java); do
			if tr '\0' '\n' </proc/$p/cmdline 2>/dev/null | grep -qx -- --reports; then echo "$p"; fi
		done`)
}

// freezeJava waits for a Java of the service with arg among its arguments, stops it
// with SIGSTOP as soon as it is there, and returns its PID. It is sent SIGCONT at the end
// of the test, so that a test that fails never leaves it frozen for whoever looks.
func (m *machine) freezeJava(t *testing.T, arg string) string {
	t.Helper()
	pid := strings.TrimSpace(m.must(t, `main=$(systemctl show -p MainPID --value mcsctl)
		for i in $(seq 6000); do
			for p in $(pgrep -P "$main" -x java); do
				if tr '\0' '\n' </proc/$p/cmdline 2>/dev/null | grep -qxF -- '`+arg+`'; then
					kill -STOP "$p" && echo "$p" && exit 0
				fi
			done
			sleep 0.05
		done
		echo "no Java with `+arg+` in 5 minutes"
		exit 1`))
	// Not m.run: the context of the test has ended by then.
	t.Cleanup(func() { exec.Command("docker", "exec", m.name, "kill", "-CONT", pid).Run() })
	return pid
}

// letPlayersIn lets in a player without an account: nothing is compressed, so that the
// client stays small. It also writes the numbers of the packets of game, from its jar,
// for the player. Minecraft takes it when it starts again.
func (m *machine) letPlayersIn(t *testing.T, game string) {
	t.Helper()
	m.must(t, `cd `+server+` && runuser -u minecraft -- sed -i -E \
		-e 's/^(online-mode|white-list|enforce-whitelist|enforce-secure-profile)=.*/\1=false/' \
		-e 's/^(network-compression-threshold)=.*/\1=-1/' server.properties`)
	jar := instance.GameJar(server, instance.Manifest{Loader: m.loader, GameVersion: game})
	m.must(t, "mkdir -p /tmp/e2e-reports && cd /tmp/e2e-reports && java -DbundlerMainClass=net.minecraft.data.Main -jar "+jar+" --reports >/dev/null")
}

// gameValues runs the test that compares the values written in mcsctl with those of the
// jar of game, which the generator of letPlayersIn left.
func (m *machine) gameValues(t *testing.T, game string) {
	t.Helper()
	dir, jar := t.TempDir(), "versions/"+game+"/server-"+game+".jar"
	m.copyOut(t, "/tmp/e2e-reports", dir, jar)
	const test = "TestValuesAreTheGames"
	cmd := exec.CommandContext(t.Context(), "go", "test", "-count=1", "-v", "-run", "^"+test+"$", "../../internal/complete")
	cmd.Env = append(os.Environ(), "MCSCTL_REAL_GAME_JAR="+filepath.Join(dir, jar))
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS: "+test) {
		t.Errorf("%v:\n%s", err, out)
	}
}

func (m *machine) journal(t *testing.T) string {
	t.Helper()
	return m.must(t, "journalctl -u mcsctl --no-pager -o cat")
}

// watchUnit notes every process in the unit, with its user and NoNewPrivs, until the
// function that it returns is called, which returns them.
func (m *machine) watchUnit(t *testing.T) func() []string {
	t.Helper()
	m.must(t, `rm -f /tmp/e2e-seen /tmp/e2e-end
		cg=/sys/fs/cgroup$(systemctl show -p ControlGroup --value mcsctl)
		nohup sh -c '
			while [ ! -e /tmp/e2e-end ]; do
				for p in $(cat '$cg'/cgroup.procs); do
					cmd=$(tr "\0" " " </proc/$p/cmdline 2>/dev/null) || continue
					ids=$(grep -E "^(Uid|NoNewPrivs):" /proc/$p/status 2>/dev/null | tr -s "\t\n" "  ") || continue
					[ -n "$cmd" ] && [ -n "$ids" ] && echo "$p $cmd| $ids"
				done
			done | sort -u >/tmp/e2e-seen' >/dev/null 2>&1 &
		echo $! >/tmp/e2e-watch`)
	return func() []string {
		out := m.must(t, `touch /tmp/e2e-end
			for i in $(seq 300); do
				kill -0 $(cat /tmp/e2e-watch) 2>/dev/null || break
				sleep 0.1
			done
			! kill -0 $(cat /tmp/e2e-watch) 2>/dev/null || { echo "the watch of the unit did not end in 30 s"; exit 1; }
			cat /tmp/e2e-seen`)
		return strings.Split(strings.TrimSpace(out), "\n")
	}
}

// copyIn copies a file of this computer to path in the machine, owned by root.
func (m *machine) copyIn(t *testing.T, file, path string) {
	t.Helper()
	docker(t, "cp", file, m.name+":"+path)
	m.must(t, "chown root:root "+path)
}

// copyOut copies those paths of dir in the machine to the folder to.
func (m *machine) copyOut(t *testing.T, dir, to string, paths ...string) {
	t.Helper()
	cmd := exec.Command("docker", append([]string{"exec", m.name, "tar", "-C", dir, "-c"}, paths...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r := tar.NewReader(out)
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(to, filepath.FromSlash(h.Name))
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(path, 0o755)
		case tar.TypeReg:
			var data []byte
			if data, err = io.ReadAll(r); err == nil {
				os.MkdirAll(filepath.Dir(path), 0o755)
				err = os.WriteFile(path, data, 0o644)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("tar: %v\n%s", err, &stderr)
	}
}

// logLines returns how many lines the log of Minecraft has now.
func (m *machine) logLines(t *testing.T) int {
	t.Helper()
	n, err := strconv.Atoi(strings.TrimSpace(m.must(t, "wc -l <"+latestLog)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// logSince returns the log of Minecraft after its first n lines.
func (m *machine) logSince(t *testing.T, n int) string {
	t.Helper()
	return m.must(t, fmt.Sprintf("tail -n +%d %s", n+1, latestLog))
}

// dump shows what may explain a failure.
func (m *machine) dump(t *testing.T) {
	out, _ := m.run(t, "systemctl status mcsctl --no-pager; journalctl -u mcsctl --no-pager -n 60; tail -n 40 "+latestLog)
	t.Logf("the machine:\n%s", out)
}

type player struct {
	name string
	cmd  *exec.Cmd
	out  *syncBuffer
	done chan error
}

// player connects a player called name for some seconds, and notes what it hears with
// text in it.
func (m *machine) player(t *testing.T, name string, seconds int, text string) *player {
	t.Helper()
	p := &player{name: name, out: new(syncBuffer), done: make(chan error, 1)}
	p.cmd = exec.Command("docker", "exec", m.name, "player", "/tmp/e2e-reports/generated/reports/packets.json",
		fmt.Sprintf("127.0.0.1:%d", gamePort), name, strconv.Itoa(seconds), text)
	p.cmd.Stdout, p.cmd.Stderr = p.out, p.out
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.done <- p.cmd.Wait() }()
	t.Cleanup(func() { p.cmd.Process.Kill() })
	return p
}

// wait waits for the player to leave and returns what it said.
func (p *player) wait(t *testing.T) string {
	t.Helper()
	select {
	case err := <-p.done:
		if err != nil {
			t.Errorf("the player: %v", err)
		}
	case <-time.After(2 * time.Minute):
		t.Error("the player is still there")
	}
	return p.out.String()
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func eventually(t *testing.T, what string, limit time.Duration, f func() bool) {
	t.Helper()
	end := time.Now().Add(limit)
	for !f() {
		if time.Now().After(end) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// field returns a field of /proc/PID/status.
func field(status, name string) string {
	for line := range strings.Lines(status) {
		if v, ok := strings.CutPrefix(line, name+":"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

type mount struct{ root, mode string }

// mountsOf returns, for each mount point of a mountinfo, the last mount there: the folder
// that it shows and whether it is ro or rw.
func mountsOf(mountinfo string) map[string]mount {
	mounts := make(map[string]mount)
	for line := range strings.Lines(mountinfo) {
		f := strings.Fields(line)
		if len(f) > 5 {
			mounts[f[4]] = mount{root: f[3], mode: strings.Split(f[5], ",")[0]}
		}
	}
	return mounts
}

// lastLine returns the index of the last line with text in it, or -1.
func lastLine(lines []string, text string) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], text) {
			return i
		}
	}
	return -1
}
