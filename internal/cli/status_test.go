// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

// up is a server in that phase for as long as it says.
func up(phase string, since time.Duration) api.Status {
	st := api.Status{
		Phase: phase, Configured: true, Loader: "fabric", GameVersion: "26.3", Version: "9.9",
		Since: time.Now().Add(-since - 300*time.Millisecond), MaxHeapBytes: 6 << 30,
	}
	if phase != "stopped" && phase != "failed" {
		st.Started = st.Since.Add(-time.Second)
	}
	return st
}

func statuses() map[string]struct {
	st   api.Status
	code int
} {
	type expected = struct {
		st   api.Status
		code int
	}
	running := up("running", 76*time.Hour+59*time.Minute)
	running.RSSBytes = 31 * (1 << 30) / 10
	running.Players = &api.Players{Online: 3, Max: 20, Names: []string{"Ana", "Luis", "Pepe"}}
	running.LastBackup = &api.BackupBrief{At: time.Now().Add(-5*time.Hour - 300*time.Millisecond)}
	running.NextBackup = time.Now().Add(19*time.Hour + time.Second)
	unknown := up("running", 12*time.Minute+30*time.Second)
	unknown.MaxHeapBytes = 1500 << 20
	empty := up("running", 45*time.Second)
	empty.RSSBytes = 512 << 20
	empty.Players = &api.Players{Max: 20, Names: []string{}}
	failed := up("failed", time.Hour)
	failed.Reason = msg("supervisor.port_in_use", "25565")
	failed.LastBackup = &api.BackupBrief{At: time.Now().Add(-3*time.Hour - 300*time.Millisecond)}
	recover := running // it starts without its settings
	recover.Setup = api.SetupRecover
	restarting := up("starting", 3*time.Second)
	restarting.Reason = msg("supervisor.crashed", "1")
	return map[string]expected{
		"running":      {running, 0},
		"unknown":      {unknown, 0},
		"empty":        {empty, 0},
		"stopped":      {up("stopped", 2*time.Hour+5*time.Minute), 3},
		"failed":       {failed, 4},
		"restarting":   {restarting, 3},
		"unconfigured": {api.Status{Phase: "stopped", Since: time.Now(), MaxHeapBytes: 1}, 3},
		"recover":      {recover, 0},
		"foreign":      {api.Status{Phase: "stopped", Since: time.Now(), MaxHeapBytes: 1, Setup: api.SetupForeign}, 3},
		"interrupted":  {api.Status{Phase: "stopped", Since: time.Now(), MaxHeapBytes: 1, Setup: api.SetupInterrupted}, 3},
		"broken": {api.Status{
			Phase: "stopped", Since: time.Now(), Reason: msg("instance.bad_manifest", "/var/lib/mcsctl/minecraft/mcsctl.json", "loader"),
		}, 4},
	}
}

func golden(t *testing.T, name, lang string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "status", name+"."+lang+".txt"))
	must(t, err)
	return string(data)
}

func TestStatusOutput(t *testing.T) {
	p := place(t)
	for _, lang := range []string{"en", "es"} {
		t.Setenv("LC_ALL", lang)
		if code, out, errOut := call("status"); code != 4 || out != "" || errOut != golden(t, "noservice", lang) {
			t.Errorf("no service: %d %q %q", code, out, errOut)
		}
	}
	b := &fakeBackend{}
	serve(t, p, b)
	for name, tt := range statuses() {
		for _, lang := range []string{"en", "es"} {
			t.Setenv("LC_ALL", lang)
			b.status = func() api.Status { return tt.st }
			code, out, errOut := call("status")
			if want := golden(t, name, lang); out != want || errOut != "" || code != tt.code {
				t.Errorf("%s: %d, want %d %s\n%swant\n%s", name, code, tt.code, errOut, out, want)
			}
		}
	}
}

func TestStatusExitCode(t *testing.T) {
	p := place(t)
	b := &fakeBackend{}
	stop := serve(t, p, b)
	broken := up("running", 0)
	broken.Configured, broken.Reason = false, msg("instance.bad_manifest", "x", "y")
	for _, tt := range []struct {
		st   api.Status
		code int
	}{
		{up("running", 0), 0}, {broken, 0}, {up("stopped", 0), 3}, {up("starting", 0), 3}, {up("stopping", 0), 3}, {up("failed", 0), 4},
		{api.Status{Phase: "something new"}, 4},
	} {
		b.status = func() api.Status { return tt.st }
		for _, args := range [][]string{{"status"}, {"status", "--json"}} {
			if code, _, errOut := call(args...); code != tt.code || errOut != "" {
				t.Errorf("%v %s: %d %q, want %d", args, tt.st.Phase, code, errOut, tt.code)
			}
		}
	}
	for _, args := range [][]string{{"status", "now"}, {"status", "--what"}} { // not about the server
		if code, _, _ := call(args...); code != 1 {
			t.Errorf("%v: %d", args, code)
		}
	}
	stop()
	if code, out, errOut := call("status", "--json"); code != 4 || out != "" || !strings.Contains(errOut, "systemctl start") {
		t.Errorf("no service: %d %q %q", code, out, errOut)
	}
	closed(t, p)
	if code, _, errOut := call("status"); code != 4 || !strings.Contains(errOut, "usermod") {
		t.Errorf("no permission: %d %q", code, errOut)
	}
}

// The service accepts the connection and says nothing.
func TestStatusOfServiceThatHangs(t *testing.T) {
	p := place(t)
	l, err := net.Listen("unix", p.Socket)
	must(t, err)
	defer l.Close()
	start := time.Now()
	code, out, errOut := call("status")
	if code != 4 || out != "" || !strings.Contains(errOut, "does not answer") || !strings.Contains(errOut, "journalctl -u mcsctl") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	// The service would keep it for ever.
	if took := time.Since(start); took > statusTimeout+10*time.Second {
		t.Errorf("it took %v", took)
	}
}

func TestStatusJSON(t *testing.T) {
	want := up("running", time.Minute)
	want.Since, want.Started = want.Since.Round(0), want.Started.Round(0)
	want.Players = &api.Players{Online: 1, Max: 20, Names: []string{"A\u009b2J‮\x1b[2Jña"}}
	want.Warnings = []i18n.Message{msg("daemon.fix_config", "/x")}
	want.History = []state.Event{{At: want.Since, User: "ana", Action: "stop"}}
	want.LastBackup = &api.BackupBrief{ID: "20261216-103000-AAAAA", At: time.Date(2026, 12, 16, 10, 30, 0, 0, time.UTC), Kind: backup.Manual, Size: 1 << 20}
	want.NextBackup = time.Date(2026, 12, 17, 10, 30, 0, 0, time.UTC)
	serve(t, place(t), &fakeBackend{status: func() api.Status { return want }})
	code, out, errOut := call("status", "--json")
	if code != 0 || errOut != "" || !strings.HasSuffix(out, "}\n") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	if strings.ContainsAny(out, "\u009b‮\x1b") || !strings.Contains(out, "ña") {
		t.Errorf("%q", out)
	}
	var got api.Status
	must(t, json.Unmarshal([]byte(out), &got))
	if !got.Since.Equal(want.Since) || !got.Started.Equal(want.Started) || !got.History[0].At.Equal(want.Since) {
		t.Errorf("times %v", got)
	}
	got.Since, got.Started, got.History[0].At = want.Since, want.Started, want.Since
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestStatusWarnings(t *testing.T) {
	st := up("running", 0)
	st.Version = "1.9.0"
	st.Warnings = []i18n.Message{
		msg("config.bad_memory", "server.memory"), msg("daemon.fix_config", "/etc/mcsctl/config.toml"),
		msg("daemon.foreign_files", "3", "minecraft", "minecraft:", "/var/lib/mcsctl/minecraft"),
	}
	serve(t, place(t), &fakeBackend{status: func() api.Status { return st }})
	var buf bytes.Buffer
	code := newApp("v1.10.0", &buf, io.Discard).run([]string{"status"})
	out := buf.String()
	const want = `! server.memory must be a size like 512M or 6G
! fix the settings with: sudoedit /etc/mcsctl/config.toml
! 3 files do not belong to the user minecraft. Fix it with: sudo chown -R minecraft: /var/lib/mcsctl/minecraft
! the service is still mcsctl 1.9.0 and this one is v1.10.0. To change it, with Minecraft running: sudo systemctl reload mcsctl
`
	if code != 0 || !strings.HasSuffix(out, "\n"+want) {
		t.Errorf("%d\n%s", code, out)
	}
}

func TestStatusIsSanitized(t *testing.T) {
	st := up("running", 0)
	st.GameVersion, st.Loader = "26.3\x1b[2J", "\x1b]0;x\x07fabric"
	st.Players = &api.Players{Online: 1, Max: 2, Names: []string{"A\x1b[31mna\nroot‮"}}
	st.Warnings = []i18n.Message{msg("error.other", "a\x1b[2Jb\nc")}
	serve(t, place(t), &fakeBackend{status: func() api.Status { return st }})
	_, out, _ := call("status")
	if strings.ContainsAny(out, "\x1b\x07‮") || !strings.Contains(out, "Fabric 26.3 ") || !strings.Contains(out, "1/2   Anaroot\n") || !strings.Contains(out, "! abc\n") {
		t.Errorf("%q", out)
	}
}

func TestStatusOfUnknownPhase(t *testing.T) {
	serve(t, place(t), &fakeBackend{status: func() api.Status { return up("dreaming", 0) }})
	if code, out, _ := call("status"); code != 4 || !strings.HasPrefix(out, "○ dreaming ") {
		t.Errorf("%d %q", code, out)
	}
}

func TestStatusHelpExplainsExitCodes(t *testing.T) {
	place(t)
	for lang, want := range map[string]string{"en": "Exit status:", "es": "Código de salida:"} {
		t.Setenv("LC_ALL", lang)
		_, out, _ := call("status", "--help")
		if !strings.Contains(out, want) || !strings.Contains(out, "\n  3  ") || !strings.Contains(out, "--json") {
			t.Errorf("%s", out)
		}
	}
}

// The command against the real program.
func TestStatusOfRealService(t *testing.T) {
	testutil.NotAsRoot(t)
	p := place(t)
	installServer(t, p.ServerDir)
	must(t, os.WriteFile(filepath.Join(p.ServerDir, "server.properties"), []byte("server-port=1\n"), 0o644))
	must(t, os.WriteFile(p.Config, []byte("[server]\nmemory = \"1G\"\n"), 0o644))
	startService(t, p)
	code, out, errOut := call("status")
	if code != 0 || errOut != "" || !strings.HasPrefix(out, "● Running    Fabric 26.3   ") || !strings.Contains(out, "\nPlayers      unknown\n") || !strings.HasSuffix(out, "/ 1 GB\nBackup       none yet\n") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
}

// What is not known is not a zero.
func TestStatusUnknownMaximum(t *testing.T) {
	for rss, want := range map[uint64]string{0: "unknown", 1 << 30: "1 GB"} {
		st := up("running", 0)
		st.MaxHeapBytes, st.RSSBytes = 0, rss
		serve(t, place(t), &fakeBackend{status: func() api.Status { return st }})
		_, out, _ := call("status")
		if !strings.Contains(out, want+"\n") || strings.Contains(out, "/") {
			t.Errorf("%d: %q", rss, out)
		}
	}
}

func TestStatusSkipsAnEmptyWarning(t *testing.T) {
	st := up("running", 0)
	st.Warnings = []i18n.Message{{}, msg("daemon.java_updated")}
	serve(t, place(t), &fakeBackend{status: func() api.Status { return st }})
	_, out, _ := call("status")
	if strings.Contains(out, "! \n") || strings.Count(out, "!") != 1 {
		t.Errorf("%q", out)
	}
}

func TestStatusRootJars(t *testing.T) {
	b := &fakeBackend{}
	serve(t, place(t), b)
	for i := range 7 {
		b.modList.Installed = append(b.modList.Installed, api.Mod{File: fmt.Sprintf("m%d.jar", i), Root: i != 3})
	}
	b.modList.Installed = append(b.modList.Installed, api.Mod{File: "ok.jar"})
	st := up("running", 0)
	b.status = func() api.Status { return st }
	t.Setenv("LC_ALL", "es")
	_, out, _ := call("status")
	const want = "Hay jars copiados como root: m0.jar, m1.jar, m2.jar, m4.jar, m5.jar y 1 más. Para que el servicio los gestione, muévelos con sudo -u minecraft mv de la carpeta mods a /tmp y añádelos con «mcsctl mods add /tmp/FICHERO.jar»\n"
	if !strings.HasSuffix(out, want) {
		t.Errorf("%s", out)
	}
	t.Setenv("LC_ALL", "en")
	if _, out, _ = call("status"); !strings.Contains(out, "m5.jar and 1 more. For the service to manage them, move them with sudo -u minecraft mv from the mods folder to /tmp and add them with \"mcsctl mods add /tmp/FILE.jar\"\n") {
		t.Errorf("%s", out)
	}
	st.Loader = "vanilla"
	b.calls = nil
	if _, out, _ = call("status"); strings.Contains(out, "root") || slices.Contains(b.calls, "mods") {
		t.Errorf("%s %v", out, b.calls)
	}
}
