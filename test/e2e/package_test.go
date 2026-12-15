//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/instance"
)

// debsDir is where the packages are in the machine: readable by apt's own user.
const debsDir = "/var/tmp/e2e-debs"

// TestPackage installs the package in Debian 13 and in Ubuntu 24.04, upgrades it three
// times, also while a setup runs and while a player plays, and purges it and installs it
// again. make e2e-package builds the four versions, in order, as MCSCTL_E2E_DEBS/1.deb
// to 4.deb, and the machines have no Java: the package brings it.
func TestPackage(t *testing.T) {
	dir := os.Getenv("MCSCTL_E2E_DEBS")
	if dir == "" {
		t.Fatal("MCSCTL_E2E_DEBS is not set: run it with make e2e-package, which builds the packages")
	}
	var debs []string
	for i := 1; i <= 4; i++ {
		path := filepath.Join(dir, fmt.Sprintf("%d.deb", i))
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
		debs = append(debs, path)
	}
	// A setup of the server without its settings must not install this one over it.
	newest := newestRelease(t)
	if newest == wantedGame {
		t.Fatalf("Minecraft %s is the newest: the test needs a newer one in the manifest", wantedGame)
	}
	t.Logf("Minecraft %s, and %s is the newest", wantedGame, newest)
	bin := buildAll(t)
	for _, distro := range []string{"debian", "ubuntu"} {
		t.Run(distro, func(t *testing.T) { packageLife(t, distro, debs, bin.player) })
	}
}

func packageLife(t *testing.T, distro string, debs []string, player string) {
	const game = wantedGame
	image := build(t, "package/Dockerfile."+distro, "package", "package-"+distro)
	m := start(t, image, "package-"+distro, "vanilla")
	m.must(t, "mkdir -m 755 "+debsDir)
	for i, deb := range debs {
		m.copyIn(t, deb, fmt.Sprintf("%s/%d.deb", debsDir, i+1))
	}
	m.copyIn(t, player, "/usr/local/bin/player")
	m.must(t, "chmod 644 "+debsDir+"/*.deb && chmod 755 /usr/local/bin/player")
	versions := make([]string, len(debs)+1) // what mcsctl says it is, after installing n.deb

	step := func(name string, f func(t *testing.T)) {
		if !t.Run(name, f) {
			m.dump(t)
			t.FailNow()
		}
	}
	// install installs n.deb and returns what apt said.
	install := func(t *testing.T, n int) string {
		t.Helper()
		out := m.apt(t, fmt.Sprintf("install -y %s/%d.deb", debsDir, n))
		t.Logf("apt:\n%s", out)
		v, ok := strings.CutPrefix(strings.TrimSpace(m.must(t, "/usr/bin/mcsctl --version")), "mcsctl ")
		if !ok || v == versions[n-1] {
			t.Fatalf("after %d.deb, mcsctl is %q, and before it was %q", n, v, versions[n-1])
		}
		versions[n] = v
		return out
	}
	taken := func(n int) string { return "mcsctl " + versions[n] + " is running now, and nothing was stopped." }
	notTaken := func(n int) string { return "The service does not use mcsctl " + versions[n] + " yet" }

	step("install", func(t *testing.T) {
		if out, code := m.run(t, "command -v java"); code == 0 {
			t.Fatalf("there is Java before the package: %s", out)
		}
		m.must(t, "apt-get update")
		out := install(t, 1)
		if got := m.must(t, "java -version 2>&1"); !strings.Contains(got, `version "25`) {
			t.Errorf("the Java of the dependency:\n%s", got)
		}
		for _, text := range []string{"User minecraft created, without root access", "sudo usermod -aG minecraft $USER", "Then type mcsctl to create your server."} {
			if !strings.Contains(out, text) {
				t.Errorf("apt does not say %q", text)
			}
		}
		// A system user, without a home or a shell.
		account := strings.Split(strings.TrimSpace(m.must(t, "getent passwd minecraft")), ":")
		if uid, err := strconv.Atoi(account[2]); len(account) != 7 || err != nil || uid >= 1000 || account[5] != "/nonexistent" || account[6] != "/usr/sbin/nologin" {
			t.Errorf("the user minecraft: %q", account)
		}
		got := m.must(t, "stat -c '%n %U %G %a' /opt/minecraft /opt/minecraft-backups /etc/mcsctl; ls -A /etc/mcsctl")
		if want := "/opt/minecraft minecraft minecraft 750\n/opt/minecraft-backups minecraft minecraft 750\n/etc/mcsctl root minecraft 2770\n"; got != want {
			t.Errorf("the folders:\n%s\nwant:\n%s", got, want)
		}
		if got := m.must(t, "systemctl is-active mcsctl"); got != "active\n" {
			t.Errorf("the service is %q", got)
		}
		m.must(t, "useradd --create-home --groups minecraft ana")
		m.uid = strings.TrimSpace(m.must(t, "id -u minecraft"))
		out, code := m.mcsctl(t, "status")
		if code != 3 || !strings.Contains(out, "mcsctl setup") {
			t.Errorf("status exits with %d:\n%s", code, out)
		}
		if st := m.status(t); st.Version != versions[1] {
			t.Errorf("the service is %q", st.Version)
		}
	})

	step("upgrade during setup", func(t *testing.T) {
		// Without a server: the new one takes over at once.
		out := install(t, 2)
		if !strings.Contains(out, taken(2)) {
			t.Errorf("apt does not say %q", taken(2))
		}
		if st := m.status(t); st.Version != versions[2] || st.Configured || st.Setup != "new" {
			t.Errorf("after the upgrade: %+v", st)
		}

		// The setup downloads in a few seconds, and then waits for Minecraft to start. Its
		// Java is frozen as soon as it is there, so that the setup goes on for as long as
		// the upgrade takes.
		setup := m.background(t, "runuser -u ana -- mcsctl setup --accept-eula --loader vanilla --version "+game+" --memory 2G")
		java := strings.TrimSpace(m.must(t, `main=$(systemctl show -p MainPID --value mcsctl)
			for i in $(seq 6000); do
				for p in $(pgrep -P "$main" -x java); do
					if tr '\0' '\n' </proc/$p/cmdline 2>/dev/null | grep -qx -- server.jar; then
						kill -STOP "$p" && echo "$p" && exit 0
					fi
				done
				sleep 0.05
			done
			echo "no Java in 5 minutes"
			exit 1`))
		if said := setup.out.String(); setup.ended() || !strings.Contains(said, "Downloading") {
			t.Fatalf("the setup:\n%s", said)
		}
		if st := m.status(t); st.Operation == nil || st.Operation.Name != "setup" || st.Version != versions[2] {
			t.Fatalf("before the upgrade: %+v", st)
		}
		from := len(m.journal(t))
		began := time.Now()
		out = install(t, 3)
		took := time.Since(began)
		t.Logf("apt took %v", took.Round(time.Second))
		if !strings.Contains(out, notTaken(3)) || took < time.Minute {
			t.Errorf("after %v, apt does not say %q", took, notTaken(3))
		}
		// It waits for the setup, which goes on.
		if st := m.status(t); setup.ended() || st.Operation == nil || st.Operation.Name != "setup" || st.Version != versions[2] {
			t.Errorf("after the upgrade: %+v", st)
		}
		if journal := m.journal(t)[from:]; !strings.Contains(journal, "waiting for what is in progress") {
			t.Errorf("the update does not wait for the setup:\n%s", journal)
		}
		m.must(t, "kill -CONT "+java)
		said, err := setup.wait(t)
		t.Logf("the setup:\n%s", said)
		if err != nil {
			t.Fatalf("the setup: %v", err)
		}
		eventually(t, "the new version", 2*time.Minute, func() bool { return m.status(t).Version == versions[3] })
		if got := m.javaPID(t); strconv.Itoa(got) != java {
			t.Errorf("Java was %s and is %d", java, got)
		}
		if st := m.status(t); st.Phase != "running" || !st.Configured || st.Loader != "vanilla" || st.GameVersion != game {
			t.Errorf("after the setup: %+v", st)
		}
	})

	step("upgrade with a player", func(t *testing.T) {
		m.letPlayersIn(t, game)
		m.must(t, "runuser -u ana -- mcsctl restart")
		eventually(t, "it runs", 3*time.Minute, func() bool { return m.status(t).Phase == "running" })
		from := m.logLines(t)
		p := m.player(t, "Ana", 90, "stop")
		eventually(t, "Ana joins", time.Minute, func() bool {
			return strings.Contains(m.logSince(t, from), "Ana joined the game")
		})
		java, mainPID := m.javaPID(t), m.mainPID(t)
		out := install(t, 4)
		if !strings.Contains(out, taken(4)) {
			t.Errorf("apt does not say %q", taken(4))
		}
		if st := m.status(t); st.Version != versions[4] || st.Phase != "running" {
			t.Errorf("after the upgrade: %+v", st)
		}
		if got := m.javaPID(t); got != java {
			t.Errorf("Java was %d and is %d", java, got)
		}
		if got := m.mainPID(t); got != mainPID {
			t.Errorf("the main PID was %d and is %d", mainPID, got)
		}
		select {
		case err := <-p.done:
			t.Fatalf("the player left during the upgrade, %v:\n%s", err, p.out.String())
		default:
		}
		said := p.wait(t)
		t.Logf("the player:\n%s", said)
		if !strings.Contains(said, "left: it was time") {
			t.Error("the player did not stay until it left by itself")
		}
	})

	if distro == "ubuntu" {
		step("java is updated", func(t *testing.T) {
			m.apt(t, "install -y needrestart")
			java, mainPID := m.javaPID(t), m.mainPID(t)
			out := m.must(t, "DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=a apt-get install --reinstall -y openjdk-25-jre-headless 2>&1")
			t.Logf("apt:\n%s", out)
			// What needrestart sees now, for whoever reads the log.
			nr, _ := m.run(t, "needrestart -b -r l 2>&1")
			t.Logf("needrestart -b:\n%s", nr)
			if got := m.javaPID(t); got != java {
				t.Errorf("Java was %d and is %d", java, got)
			}
			if got := m.mainPID(t); got != mainPID {
				t.Errorf("the main PID was %d and is %d", mainPID, got)
			}
			st := m.status(t)
			warned := false
			for _, w := range st.Warnings {
				warned = warned || w.Key == "daemon.java_updated"
			}
			if !warned || st.Phase != "running" {
				t.Errorf("after Java was updated: %+v", st)
			}
		})
	}

	level := ""
	step("purge", func(t *testing.T) {
		level = strings.TrimSpace(m.must(t, "sed -n 's/^level-name=//p' "+server+"/server.properties"))
		out := m.apt(t, "purge -y mcsctl")
		t.Logf("apt:\n%s", out)
		if want := "The server and its world are still in /opt/minecraft, and the backups in /opt/minecraft-backups."; !strings.Contains(out, want) {
			t.Errorf("apt does not say %q", want)
		}
		if out, code := m.run(t, "test -f "+server+"/"+level+"/level.dat && test -d /opt/minecraft-backups"); code != 0 {
			t.Errorf("the world or the backups are gone: %s", out)
		}
		if out, code := m.run(t, "ls -d /etc/mcsctl /var/lib/mcsctl"); code == 0 {
			t.Errorf("still there:\n%s", out)
		}
		if out, code := m.run(t, "getent passwd minecraft"); code != 0 {
			t.Errorf("the user minecraft is gone: %s", out)
		}
		if out, _ := m.run(t, "pgrep -a -x java"); out != "" {
			t.Errorf("Java runs: %s", out)
		}
	})

	step("install again after the purge", func(t *testing.T) {
		files := "cat " + server + "/mcsctl.json && sha256sum " + server + "/server.jar"
		before := m.must(t, files)
		install(t, 4)
		// The server is there, with its manifest, and without its settings.
		if st := m.status(t); st.Setup != "recover" || !st.Configured {
			t.Errorf("after the install: %+v", st)
		}
		dir := t.TempDir()
		m.copyOut(t, server, dir, "mcsctl.json", "server.properties", level+"/level.dat")
		if man, err := instance.ReadManifest(dir); err != nil || man.GameVersion != game {
			t.Errorf("the manifest is of %q, %v", man.GameVersion, err)
		}
		if v, err := instance.WorldVersion(dir); err != nil || v != game {
			t.Errorf("the world is of %q, %v", v, err)
		}

		// A setup does not put another server over it, not even of the newest version.
		out, code := m.mcsctl(t, "setup --accept-eula")
		if code == 0 || !strings.Contains(out, "without its settings") {
			t.Errorf("setup exits with %d:\n%s", code, out)
		}
		answer := m.must(t, `runuser -u ana -- curl -sS -o /dev/null -w '%{http_code}' --unix-socket /run/minecraft/mcsctl.sock \
			-H 'Mcsctl-Protocol: 1' -H 'Content-Type: application/json' -d '{"accept_eula": true, "loader": "vanilla"}' http://mcsctl/v1/setup`)
		if answer != "409" {
			t.Errorf("the service answers a setup with %s", answer)
		}
		if after := m.must(t, files); after != before {
			t.Errorf("the server was:\n%s\nand is:\n%s", before, after)
		}
		if out, code := m.run(t, "ls -A /etc/mcsctl"); code != 0 || out != "" {
			t.Errorf("/etc/mcsctl has %q", out)
		}
		if st := m.status(t); st.Setup != "recover" {
			t.Errorf("after the setups: %+v", st)
		}

		out = m.must(t, "runuser -u ana -- mcsctl setup --recover --memory 2G")
		t.Log(out)
		if got := m.must(t, "grep -E '^memory *=' /etc/mcsctl/config.toml"); !strings.Contains(got, `"2G"`) {
			t.Errorf("config.toml has %q", got)
		}
		eventually(t, "it runs", 3*time.Minute, func() bool { return m.status(t).Phase == "running" })
		if st := m.status(t); !st.Configured || st.Setup != "" || st.Loader != "vanilla" || st.GameVersion != game {
			t.Errorf("after the recover: %+v", st)
		}
		// The log is new: Java did not run after the purge.
		m.javaPID(t)
		if log := m.must(t, "cat "+latestLog); !strings.Contains(log, "Starting minecraft server version "+game) {
			t.Errorf("Minecraft did not start with %s:\n%s", game, log)
		}
	})
}

// newestRelease returns the newest release of Minecraft, as Mojang says.
func newestRelease(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var manifest struct{ Latest struct{ Release string } }
	if err := json.NewDecoder(resp.Body).Decode(&manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Latest.Release == "" {
		t.Fatal("Mojang has no newest release")
	}
	return manifest.Latest.Release
}

// apt runs apt-get with args, without questions, and returns what it said.
func (m *machine) apt(t *testing.T, args string) string {
	t.Helper()
	return m.must(t, "DEBIAN_FRONTEND=noninteractive apt-get "+args+" 2>&1")
}

// background is a script that runs in the machine while the test goes on.
type background struct {
	cmd  *exec.Cmd
	out  *syncBuffer
	done chan struct{}
	err  error
}

// background runs a script as root in the machine, in the background.
func (m *machine) background(t *testing.T, script string) *background {
	t.Helper()
	b := &background{out: new(syncBuffer), done: make(chan struct{})}
	b.cmd = exec.Command("docker", "exec", m.name, "bash", "-c", script)
	b.cmd.Stdout, b.cmd.Stderr = b.out, b.out
	if err := b.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		b.err = b.cmd.Wait()
		close(b.done)
	}()
	t.Cleanup(func() {
		b.cmd.Process.Kill()
		<-b.done
	})
	return b
}

func (b *background) ended() bool {
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

// wait waits for the script to end, and returns what it said and how it ended.
func (b *background) wait(t *testing.T) (string, error) {
	t.Helper()
	select {
	case <-b.done:
	case <-time.After(10 * time.Minute):
		t.Fatalf("it has not ended:\n%s", b.out.String())
	}
	return b.out.String(), b.err
}
