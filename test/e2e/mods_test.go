// SPDX-License-Identifier: GPL-3.0-only

//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mcout"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/state"
)

// fabricMods turns off a mod that another needs, turns it on again, updates one, and enables one
// that Fabric does not start with: Minecraft stays stopped with it until it is disabled. The first
// jar is of root, as sudo cp leaves it. Then it removes them.
func (m *machine) fabricMods(t *testing.T, game string) {
	lib := m.version("lib", "E2E Lib", 1, game, fabricJar("e2elib", "E2E Lib", "1.0.0", nil))
	needsLib := map[string]any{"depends": map[string]string{"e2elib": "*"}}
	app1 := m.version("app", "E2E App", 1, game, fabricJar("e2eapp", "E2E App", "1.0.0", needsLib))
	app2 := m.version("app", "E2E App", 2, game, fabricJar("e2eapp", "E2E App", "2.0.0", needsLib))
	// The versions of the loader are not known to the plan: only Fabric refuses it.
	bad := m.version("bad", "E2E Bad", 1, game, fabricJar("e2ebad", "E2E Bad", "1.0.0",
		map[string]any{"depends": map[string]string{"fabricloader": ">=99"}}))
	m.putJar(t, lib, lib.File)
	m.putJar(t, app1, app1.File)
	off := bad.File + ".disabled"
	m.putJar(t, bad, off)
	m.fakeModrinth(t, m.mod("mod", 2, game), lib, app1, app2, bad)
	m.waitRunning(t)
	en := i18n.New("en")

	if j, ok := m.modList(t)[lib.File]; !ok || j.Disabled || j.Name != "E2E Lib" {
		t.Fatalf("the jar of root is listed as %+v", j)
	}
	// Without a terminal nor --yes, only the plan.
	out, _ := m.mcsctl(t, "mods disable e2elib")
	t.Log(out)
	if chain := en.T("cli.mods_turned_off_needs", "E2E App", "E2E Lib"); !strings.Contains(out, chain) {
		t.Fatalf("the plan does not say %q", chain)
	}
	m.wantMods(t, lib.File, app1.File, off)

	m.mustMcsctl(t, "mods disable e2elib --yes")
	m.wantMods(t, lib.File+".disabled", app1.File+".disabled", off)
	m.waitRunning(t)
	m.mustMcsctl(t, "mods enable e2elib e2eapp --yes")
	m.wantMods(t, lib.File, app1.File, off)
	if owners := m.must(t, "cd "+m.modDir()+" && stat -c %U:%G "+lib.File+" "+app1.File); owners != "root:root\nroot:root\n" {
		t.Errorf("the jars of root came back as:\n%s", owners)
	}
	m.waitRunning(t)

	out = m.mustMcsctl(t, "mods check e2eapp")
	if hint := en.T("cli.mods_update_hint", app1.File); !strings.Contains(out, hint) {
		t.Errorf("mods check does not say %q", hint)
	}
	m.mustMcsctl(t, "mods update e2eapp --yes")
	m.wantMods(t, lib.File, app2.File, off)
	m.waitRunning(t)

	blamed := en.M(state.Blamed{Name: "E2E Bad", Reason: mcout.Version, Other: "Fabric Loader", Versions: "version 99 or later"}.Message())
	out, code := m.mcsctl(t, "mods enable e2ebad --yes")
	t.Log(out)
	disable := "mcsctl mods disable " + bad.File
	if code == 0 || strings.Count(out, blamed) != 1 || !strings.Contains(out, disable) || !strings.Contains(out, "mcsctl backup restore ") {
		t.Errorf("enable of a mod that Fabric refuses exits with %d, without %q once, %q or the backup to restore", code, blamed, disable)
	}
	if strings.Contains(out, "requires version") || strings.Contains(out, en.T("update.log_tail", "")) { // the culprit says enough
		t.Errorf("enable says what Fabric said, or the end of its log")
	}
	m.wantMods(t, lib.File, app2.File, bad.File)
	eventually(t, "it stays stopped", time.Minute, func() bool {
		st := m.status(t)
		return st.Phase == "stopped" && st.Operation == nil
	})
	for _, args := range []string{"mods", "status"} {
		if out, _ := m.mcsctl(t, args); strings.Count(out, blamed) != 1 || strings.Contains(out, "requires version") {
			t.Errorf("mcsctl %s does not say %q once, alone:\n%s", args, blamed, out)
		}
	}
	m.mustMcsctl(t, "mods disable e2ebad --yes")
	m.wantMods(t, lib.File, app2.File, off)
	m.waitRunning(t)

	m.mustMcsctl(t, "mods remove e2eapp e2elib e2ebad --yes")
	m.wantMods(t)
	m.waitRunning(t)
}

// paperPlugins enables two plugins, of which Paper does not load one but starts: the change
// stays, and the answer and the status name that one. Then it removes them.
func (m *machine) paperPlugins(t *testing.T, game string) {
	good := m.version("good", "E2EGood", 1, game, pluginJar("plugin.yml", "E2EGood", loads, nil))
	broken := m.version("broken", "E2EBroken", 1, game, pluginJar("plugin.yml", "E2EBroken", noClass, nil))
	m.putJar(t, good, good.File+".disabled")
	m.putJar(t, broken, broken.File+".disabled")
	m.fakeModrinth(t, m.mod("mod", 2, game), good, broken)
	m.waitRunning(t)
	en := i18n.New("en")

	out, code := m.mcsctl(t, "mods enable E2EGood E2EBroken --yes")
	t.Log(out)
	notLoaded := en.M(state.Blamed{Name: "E2EBroken", Reason: mcout.NotLoaded}.Message())
	if code != 0 || !strings.Contains(out, notLoaded) {
		t.Errorf("enable exits with %d, without %q", code, notLoaded)
	}
	m.wantMods(t, good.File, broken.File)
	if out, code := m.run(t, "grep -F 'Enabling E2EGood v1.0.0' "+latestLog); code != 0 { // the log of this start
		t.Errorf("E2EGood did not load: %s", out)
	}
	out, _ = m.mcsctl(t, "status")
	hint := en.T("cli.mods_disable_hint", broken.File)
	if !strings.Contains(out, notLoaded) || !strings.Contains(out, hint) {
		t.Errorf("status does not say %q and %q:\n%s", notLoaded, hint, out)
	}

	m.mustMcsctl(t, "mods remove E2EGood E2EBroken --yes")
	m.wantMods(t)
	m.waitRunning(t)
}

// addMods searches the fake Modrinth, adds a mod with its dependency, takes it back a version,
// adds jars of the owner's, one of which replaces another, and one copied as root. Then it
// removes them.
func (m *machine) addMods(t *testing.T, game string) {
	lib, app1, app2 := m.appAndLib(game)
	client := m.version("client", "E2E Client", 1, game, m.jarOf("e2eclient", "E2E Client", "1.0.0"))
	client.ServerSide = "unsupported"
	m.fakeModrinth(t, m.mod("mod", 2, game), lib, app1, app2, client)
	m.waitRunning(t)
	en := i18n.New("en")

	out := m.mustMcsctl(t, "mods search e2e")
	t.Log(out)
	if !strings.Contains(out, "E2E App") || !strings.Contains(out, "E2E Lib") || strings.Contains(out, "E2E Client") {
		t.Errorf("mods search does not list E2E App and E2E Lib, or lists the client-only E2E Client")
	}

	t.Log(m.mustMcsctl(t, "mods add e2eapp --yes"))
	m.wantMods(t, lib.File, app2.File)
	m.waitRunning(t)
	m.wantLoaded(t, "e2eapp", "E2EApp", app2.Number)
	if mark := "    " + app2.Number + "  " + en.T("cli.upgrade_installed"); !strings.Contains(m.mustMcsctl(t, "mods show e2eapp"), mark) {
		t.Errorf("mods show does not mark %s installed", app2.Number)
	}

	before := m.backups(t)
	out = m.mustMcsctl(t, "mods update e2eapp --version "+app1.Number+" --yes")
	t.Log(out)
	if warning := en.T("mods.downgrade"); !strings.Contains(out, warning) {
		t.Errorf("the plan does not say %q", warning)
	}
	if !slices.ContainsFunc(m.backups(t), func(b backup.Info) bool {
		return b.Kind == backup.BeforeChange && !slices.ContainsFunc(before, func(o backup.Info) bool { return o.ID == b.ID })
	}) {
		t.Errorf("no new before-change backup: %+v", m.backups(t))
	}
	m.wantMods(t, lib.File, app1.File)
	m.waitRunning(t)
	m.wantLoaded(t, "e2eapp", "E2EApp", app1.Number)

	own1, own2 := "e2e-own-1.0.0.jar", "e2e-own-2.0.0.jar"
	m.ownJar(t, own1, m.jarOf("e2eown", "E2E Own", "1.0.0"))
	m.ownJar(t, own2, m.jarOf("e2eown", "E2E Own", "2.0.0"))
	m.mustMcsctlIn(t, "/home/ana", "mods add ./"+own1+" --yes")
	m.wantMods(t, lib.File, app1.File, own1)
	// Own comes from the look for updates that runs after the change has ended.
	eventually(t, "the jar of the owner is listed as own", time.Minute, func() bool { return m.modList(t)[own1].Own })
	m.waitRunning(t)
	out = m.mustMcsctlIn(t, "/home/ana", "mods add ./"+own2+" --yes")
	t.Log(out)
	if replaces := en.T("cli.mods_up_replaces", m.nameOf("E2E Own"), own1); !strings.Contains(out, replaces) {
		t.Errorf("mods add does not say %q", replaces)
	}
	m.wantMods(t, lib.File, app1.File, own2)
	m.waitRunning(t)
	m.wantLoaded(t, "e2eown", "E2EOwn", "2.0.0")

	root := m.version("root", "E2E Root", 1, game, m.jarOf("e2eroot", "E2E Root", "1.0.0"))
	m.putJar(t, root, root.File)
	m.mustMcsctl(t, "restart")
	m.waitRunning(t)
	if out, _ := m.mcsctl(t, "status"); !strings.Contains(out, en.T("cli.status_root_jars", root.File)) {
		t.Errorf("status does not say how to add %s:\n%s", root.File, out)
	}
	m.wantLoaded(t, "e2eroot", "E2ERoot", "1.0.0")

	m.mustMcsctl(t, "mods remove e2eapp e2elib e2eown e2eroot --yes")
	m.wantMods(t)
	m.waitRunning(t)
}

// setupMods sets up a server with a mod on a machine of its own, with the fake Modrinth: the
// mod and its dependency are there before the first start. With Fabric, the server is deleted
// and set up again with a mod that it refuses: it stays stopped and status names the mod.
func setupMods(t *testing.T, image, loader, game string, bin binaries) {
	m := start(t, image, loader+"-mods", loader)
	defer func() {
		if t.Failed() {
			m.dump(t)
		}
	}()
	m.install(t, bin)
	lib, _, app := m.appAndLib(game)
	// The versions of the loader are not known to the plan: only Fabric refuses it.
	bad := m.version("bad", "E2E Bad", 1, game, fabricJar("e2ebad", "E2E Bad", "1.0.0",
		map[string]any{"depends": map[string]string{"fabricloader": ">=99"}}))
	versions := []modrinthtest.Version{lib, app}
	if loader == "fabric" {
		versions = append(versions, bad)
	}
	m.fakeModrinth(t, versions...)
	en := i18n.New("en")
	setup := "setup --accept-eula --loader " + loader + " --version " + game + " --memory " + serverMemory + " --backups-every 0s --mods "

	out := m.mustMcsctl(t, setup+"e2eapp")
	t.Log(out)
	for _, v := range []modrinthtest.Version{app, lib} {
		if step := en.T("setup.step.mod", v.Title, v.Number); !strings.Contains(out, step) {
			t.Errorf("setup does not say %q", step)
		}
	}
	m.wantMods(t, lib.File, app.File)
	m.waitRunning(t)
	// Minecraft rolls latest.log when it starts again: with no rolled log, it is that of the first start.
	if rolled := m.must(t, "ls "+server+"/logs | grep '\\.gz$' || true"); rolled != "" {
		t.Errorf("Minecraft started more than once:\n%s", rolled)
	}
	m.wantLoaded(t, "e2eapp", "E2EApp", app.Number)

	if loader != "fabric" { // Paper starts whatever its plugins do
		return
	}
	eventually(t, "no operation", 3*time.Minute, func() bool { return m.status(t).Operation == nil })
	m.mustMcsctl(t, "delete-server --confirm confirm --now")
	out, code := m.mcsctl(t, setup+"e2ebad")
	t.Log(out)
	blamed := en.M(state.Blamed{Name: "E2E Bad", Reason: mcout.Version, Other: "Fabric Loader", Versions: "version 99 or later"}.Message())
	if code == 0 || !strings.Contains(out, blamed) {
		t.Errorf("a setup with a mod that Fabric refuses exits with %d, without %q", code, blamed)
	}
	m.wantMods(t, bad.File)
	eventually(t, "it stays stopped", time.Minute, func() bool {
		st := m.status(t)
		return st.Phase == "stopped" && st.Operation == nil
	})
	if out, _ := m.mcsctl(t, "status"); !strings.Contains(out, blamed) {
		t.Errorf("status does not say %q:\n%s", blamed, out)
	}
}

// appAndLib are E2E Lib 1, and versions 1 and 2 of E2E App, which needs it on Modrinth and
// in its jar.
func (m *machine) appAndLib(game string) (lib, app1, app2 modrinthtest.Version) {
	app := func(n int) modrinthtest.Version {
		number := fmt.Sprintf("%d.0.0", n)
		jar := fabricJar("e2eapp", "E2E App", number, map[string]any{"depends": map[string]string{"e2elib": "*"}})
		if m.loader == "paper" {
			jar = pluginJar("plugin.yml", "E2EApp", loads, map[string]any{"version": number, "depend": []string{"E2ELib"}})
		}
		v := m.version("app", "E2E App", n, game, jar)
		v.Deps = []mods.Dep{{Project: "e2elib", Required: true}}
		return v
	}
	return m.version("lib", "E2E Lib", 1, game, m.jarOf("e2elib", "E2E Lib", "1.0.0")), app(1), app(2)
}

// jarOf is a jar of the loader of m that loads and needs nothing: a Fabric mod id called
// title, or a plugin called as nameOf says.
func (m *machine) jarOf(id, title, version string) []byte {
	if m.loader == "paper" {
		return pluginJar("plugin.yml", m.nameOf(title), loads, map[string]any{"version": version})
	}
	return fabricJar(id, title, version, nil)
}

// nameOf is the name that a jar of jarOf called title gives itself: plugins have no spaces.
func (m *machine) nameOf(title string) string {
	if m.loader == "paper" {
		return strings.ReplaceAll(title, " ", "")
	}
	return title
}

// ownJar leaves jar in the home of ana as file, for her to add.
func (m *machine) ownJar(t *testing.T, file string, jar []byte) {
	t.Helper()
	local := filepath.Join(t.TempDir(), file)
	if err := os.WriteFile(local, jar, 0o644); err != nil {
		t.Fatal(err)
	}
	m.copyIn(t, local, "/home/ana/"+file)
	m.must(t, "chown ana:ana /home/ana/"+file)
}

// mustMcsctlIn runs mcsctl with args in dir, which has to work, and returns what it wrote.
func (m *machine) mustMcsctlIn(t *testing.T, dir, args string) string {
	t.Helper()
	out, code := m.run(t, "cd "+dir+" && runuser -u ana -- mcsctl "+args)
	if code != 0 {
		t.Fatalf("mcsctl %s exits with %d:\n%s", args, code, out)
	}
	return out
}

// wantLoaded checks that the last start loaded the mod id, or the plugin name with Paper, at
// version, as the loader's log says it.
func (m *machine) wantLoaded(t *testing.T, id, name, version string) {
	t.Helper()
	line := "- " + id + " " + version // in Fabric's list of mods
	if m.loader == "paper" {
		line = "Enabling " + name + " v" + version
	}
	if out, code := m.run(t, "grep -F -- '"+line+"' "+latestLog); code != 0 {
		t.Errorf("the log of the start does not say %q: %s", line, out)
	}
}

// failedStarts starts the server by hand, as the service starts it, with mods or plugins that
// fail, and checks that mcout blames them in what Java writes. What it writes, but its INFO
// lines and stack frames, is logged: the fixtures of internal/mcout come from there.
func (m *machine) failedStarts(t *testing.T) {
	type start struct {
		name, option string // option is one more for Java
		jars         map[string][]byte
		want         []mcout.Culprit
	}
	var starts []start
	if m.loader == "fabric" {
		starts = []start{{"resolution", "", map[string][]byte{
			"e2e-lib.jar":     fabricJar("e2elib", "E2E Lib", "1.0.0", nil),
			"e2e-missing.jar": fabricJar("e2emissing", "E2E Missing", "1.0.0", map[string]any{"depends": map[string]string{"e2eabsent": ">=1.0.0"}}),
			"e2e-wrong.jar":   fabricJar("e2ewrong", "E2E Wrong", "1.0.0", map[string]any{"depends": map[string]string{"e2elib": ">=2.0.0"}}),
			"e2e-breaks.jar":  fabricJar("e2ebreaks", "E2E Breaks", "1.0.0", map[string]any{"breaks": map[string]string{"e2elib": "*"}}),
			"e2e-java.jar":    fabricJar("e2ejava", "E2E Java", "1.0.0", map[string]any{"depends": map[string]string{"java": ">=99"}}),
			"e2e-loader.jar":  fabricJar("e2eloader", "E2E Loader", "1.0.0", map[string]any{"depends": map[string]string{"fabricloader": ">=99"}}),
		}, []mcout.Culprit{
			{ID: "e2emissing", Reason: mcout.Needs, Other: "e2eabsent", Versions: "version 1.0.0 or later"},
			{ID: "e2ewrong", Reason: mcout.Version, Other: "E2E Lib", Versions: "version 2.0.0 or later"},
			{ID: "e2ebreaks", Reason: mcout.Breaks, Other: "E2E Lib"},
			{ID: "e2ejava", Reason: mcout.Java, Other: "version 99 or later"},
			{ID: "e2eloader", Reason: mcout.Version, Other: "Fabric Loader", Versions: "version 99 or later"},
		}}, {"crash", "", map[string][]byte{
			"e2e-crash.jar": fabricJar("e2ecrash", "E2E Crash", "1.0.0", map[string]any{"entrypoints": map[string][]string{"main": {"e2e.NoSuchClass"}}}),
		}, []mcout.Culprit{{ID: "e2ecrash", Reason: mcout.Crashed}}}}
	} else {
		plugins := map[string][]byte{
			"E2EGood.jar":    pluginJar("plugin.yml", "E2EGood", loads, nil),
			"E2ENoClass.jar": pluginJar("plugin.yml", "E2ENoClass", noClass, nil),
			"E2ENeeds.jar":   pluginJar("plugin.yml", "E2ENeeds", loads, map[string]any{"depend": []string{"E2EAbsent"}}),
			"E2EFails.jar":   pluginJar("plugin.yml", "E2EFails", failsOn, nil),
			"E2EModern.jar":  pluginJar("paper-plugin.yml", "E2EModern", noClass, nil),
		}
		want := []mcout.Culprit{
			{Name: "E2ENeeds", Reason: mcout.Needs, Other: "E2EAbsent"},
			{Name: "E2EFails", Reason: mcout.Crashed},
			{File: "E2ENoClass.jar", Reason: mcout.NotLoaded},
			{File: "E2ENeeds.jar", Reason: mcout.NotLoaded},
			{File: "E2EModern.jar", Reason: mcout.NotLoaded},
		}
		// Paper loads plugins in the legacy way if asked to.
		starts = []start{{"plugins", "", plugins, want}, {"legacy", "-Dpaper.useLegacyPluginLoading=true", plugins, want}}
	}
	for _, s := range starts {
		lines := m.startByHand(t, s.option, s.jars)
		for _, l := range lines {
			if p, ok := mcout.Parse(l); ok && p.Level == "INFO" || strings.HasPrefix(l, "\tat ") || strings.HasPrefix(l, "\t... ") {
				continue
			}
			t.Logf("%s: %s", s.name, l)
		}
		got := mcout.Blame(lines)
		for _, c := range s.want {
			if !slices.Contains(got, c) {
				t.Errorf("%s: mcout does not blame %+v; it blames %+v", s.name, c, got)
			}
		}
	}
}

// startByHand stops the server, puts jars in its folder of mods, runs its Java as the service
// does, with option if not empty, and a pipe for its output, until it ends or is ready, and
// returns what it wrote. Then it takes the jars away again and starts the server.
func (m *machine) startByHand(t *testing.T, option string, jars map[string][]byte) []string {
	t.Helper()
	m.must(t, fmt.Sprintf(`set -e
		mapfile -d '' args </proc/%d/cmdline
		printf '%%q ' "${args[0]}" %s "${args[@]:1}" >/root/java-args`, m.javaPID(t), option))
	m.mustMcsctl(t, "stop --now")
	dir := m.modDir()
	// If it fails half way, the server is put back for the steps after it; t's context has
	// ended by then.
	done := false
	t.Cleanup(func() {
		if done {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, "docker", "exec", m.name, "bash", "-c",
			"cd /root/e2e-jars && for f in *; do rm -f "+dir+"/\"$f\"; done; runuser -u ana -- mcsctl start").CombinedOutput()
		t.Logf("the server put back: %v\n%s", err, out)
	})
	local := t.TempDir()
	for name, jar := range jars {
		if err := os.WriteFile(filepath.Join(local, name), jar, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m.must(t, "rm -rf /root/e2e-jars")
	docker(t, "cp", local+"/.", m.name+":/root/e2e-jars")
	// Paper starts and waits for commands: it is told to stop once it is ready.
	out := m.must(t, `set -e
		cd /root/e2e-jars
		for f in *; do install -o minecraft -g minecraft -m 644 "$f" `+dir+`/"$f"; done
		rm -f /root/e2e-start /root/e2e-in
		mkfifo /root/e2e-in
		cd `+server+`
		eval "runuser -u minecraft -- timeout 300 $(cat /root/java-args)" </root/e2e-in >/root/e2e-start 2>/dev/null &
		java=$!
		exec 3>/root/e2e-in
		for i in $(seq 280); do
			kill -0 $java 2>/dev/null || break
			if grep -q "Done (" /root/e2e-start 2>/dev/null; then echo stop >&3; break; fi
			sleep 1
		done
		wait $java || true
		exec 3>&-
		cd /root/e2e-jars
		for f in *; do rm -f `+dir+`/"$f"; done
		cat /root/e2e-start`)
	m.mustMcsctl(t, "start")
	m.waitRunning(t)
	done = true
	return strings.Split(strings.TrimRight(out, "\n"), "\n")
}

// version is version n of the mod e2e-name, called title, as Modrinth has it for game.
func (m *machine) version(name, title string, n int, game string, jar []byte) modrinthtest.Version {
	v := m.mod(name, n, game)
	v.Title, v.Jar = title, jar
	return v
}

// listed is a jar as mcsctl mods --json says it.
type listed struct {
	File, Name          string
	Disabled, Own, Root bool
}

// modList is what mcsctl mods --json lists, by file.
func (m *machine) modList(t *testing.T) map[string]listed {
	t.Helper()
	var list struct{ Installed []listed }
	out := m.mustMcsctl(t, "mods --json")
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("mods --json: %v\n%s", err, out)
	}
	byFile := map[string]listed{}
	for _, j := range list.Installed {
		byFile[j.File] = j
	}
	return byFile
}

// wantMods checks that the jars of the test in the folder of mods are files, and only those.
func (m *machine) wantMods(t *testing.T, files ...string) {
	t.Helper()
	got := strings.Fields(m.must(t, "cd "+m.modDir()+" && ls -A | grep '^e2e-' | grep -v '^e2e-mod-' || true"))
	slices.Sort(files)
	if !slices.Equal(got, files) {
		t.Errorf("%s has %q, not %q", m.modDir(), got, files)
	}
}

// mustMcsctl runs mcsctl with args, which has to work, and returns what it wrote.
func (m *machine) mustMcsctl(t *testing.T, args string) string {
	t.Helper()
	out, code := m.mcsctl(t, args)
	if code != 0 {
		t.Fatalf("mcsctl %s exits with %d:\n%s", args, code, out)
	}
	return out
}

func (m *machine) waitRunning(t *testing.T) {
	t.Helper()
	eventually(t, "it runs", 3*time.Minute, func() bool {
		st := m.status(t)
		return st.Phase == "running" && st.Operation == nil
	})
}

// fabricJar is a Fabric mod with only its fabric.mod.json, and more of it.
func fabricJar(id, name, version string, more map[string]any) []byte {
	info := map[string]any{"schemaVersion": 1, "id": id, "name": name, "version": version, "environment": "*"}
	for k, v := range more {
		info[k] = v
	}
	data, err := json.Marshal(info)
	if err != nil {
		panic(err)
	}
	return modrinthtest.Zip(map[string][]byte{"fabric.mod.json": data})
}

// What the class of a plugin does.
type plugin int

const (
	noClass plugin = iota // there is none
	loads                 // nothing: it loads
	failsOn               // its onEnable throws
)

// pluginJar is the plugin name 1.0.0, described in file, plugin.yml or paper-plugin.yml, with
// more in it.
func pluginJar(file, name string, class plugin, more map[string]any) []byte {
	info := map[string]any{"name": name, "version": "1.0.0", "main": "e2e." + name, "api-version": "1.21"}
	for k, v := range more {
		info[k] = v
	}
	data, err := yaml.Marshal(info)
	if err != nil {
		panic(err)
	}
	files := map[string][]byte{file: data}
	if class != noClass {
		files["e2e/"+name+".class"] = pluginClass("e2e/"+name, class == failsOn)
	}
	return modrinthtest.Zip(files)
}

// pluginClass is the class file of a JavaPlugin called name, with slashes, whose onEnable
// throws if fail.
func pluginClass(name string, fail bool) []byte {
	var pool bytes.Buffer
	count := uint16(1)
	entry := func(tag byte, data ...any) uint16 {
		pool.WriteByte(tag)
		for _, d := range data {
			binary.Write(&pool, binary.BigEndian, d)
		}
		count++
		return count - 1
	}
	utf8 := func(s string) uint16 { return entry(1, uint16(len(s)), []byte(s)) }
	class := func(s string) uint16 { return entry(7, utf8(s)) }
	this, super := class(name), class("org/bukkit/plugin/java/JavaPlugin")
	initName, void, code := utf8("<init>"), utf8("()V"), utf8("Code")
	superInit := entry(10, super, entry(12, initName, void))
	onEnable := utf8("onEnable")

	type method struct {
		name uint16
		code []byte
	}
	methods := []method{{initName, []byte{0x2a, 0xb7, byte(superInit >> 8), byte(superInit), 0xb1}}} // aload_0, invokespecial, return
	if fail {
		methods = append(methods, method{onEnable, []byte{0x01, 0xbf}}) // aconst_null, athrow
	}
	var out bytes.Buffer
	w := func(data ...any) {
		for _, d := range data {
			binary.Write(&out, binary.BigEndian, d)
		}
	}
	w(uint32(0xCAFEBABE), uint16(0), uint16(52), count, pool.Bytes())
	w(uint16(0x21), this, super, uint16(0), uint16(0), uint16(len(methods)))
	for _, m := range methods {
		// public, ()V, one attribute: its Code, with a stack and locals of 1, no exceptions and no attributes.
		w(uint16(1), m.name, void, uint16(1), code, uint32(12+len(m.code)), uint16(1), uint16(1), uint32(len(m.code)), m.code, uint16(0), uint16(0))
	}
	w(uint16(0))
	return out.Bytes()
}
