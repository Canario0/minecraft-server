// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

func TestIsDone(t *testing.T) {
	for line, want := range map[string]bool{
		`[21:49:28] [Server thread/INFO]: Done (1.419s)! For help, type "help"`:                     true,
		`[21:49:28] [Server thread/INFO]: <Bob> Done (1.419s)! For help, type "help"`:               false,
		`[21:49:28] [Server thread/INFO]: [Server] Done (1.419s)! For help, type "help"`:            false,
		`[21:49:28] [Server thread/INFO]: * Bob Done (1.419s)! For help, type "help"`:               false,
		`[21:49:28] [Server thread/INFO]: Done (3 recipes loaded)`:                                  false,
		`[21:49:28] [Worker-Main-2/INFO]: Done (1.419s)! For help, type "help"`:                     false,
		`[21:49:28] [Server thread/WARN]: Done (1.419s)! For help, type "help"`:                     false,
		`Done (1.419s)! For help, type "help"`:                                                      false,
		`x [21:49:28] [Server thread/INFO]: Done (1.419s)! For help, type "help"`:                   false,
		`[21:49:28] [Server thread/INFO]: Done (1.419s)! For help, type "help" [extra]`:             true,
		`[21:49:28] [Server thread/INFO]: [21:49:28] [Server thread/INFO]: Done (1.419s)! For help`: false,
	} {
		if got := IsDone(line); got != want {
			t.Errorf("%q: got %v", line, got)
		}
	}
}

const (
	starting = "[22:27:34] [Server thread/INFO]: Starting Minecraft server on *:25566\n"
	bind     = "[22:27:34] [Server thread/WARN]: **** FAILED TO BIND TO PORT!\n"
)

// The texts marked as real were captured from Minecraft 26.3 with Fabric Loader
// 0.20.1.
func TestDiagnose(t *testing.T) {
	for _, tt := range []struct {
		name, output string
		want         string // key, empty if there is no known cause
		mentions     []string
	}{
		{"port in use, real", starting + bind +
			"[22:27:34] [Server thread/WARN]: The exception was: io.netty.channel.unix.Errors$NativeIoException: bind(..) failed with error(-98): Address already in use\n" +
			"[22:27:34] [Server thread/ERROR]: Encountered an unexpected exception\njava.lang.IllegalStateException: Failed to initialize server",
			"supervisor.port_in_use", []string{"25566"}},
		{"bind without details", starting + bind, "supervisor.port_in_use", []string{"25566"}},
		{"address not ours", "[22:27:34] [Server thread/INFO]: Starting Minecraft server on 10.0.0.9:25565\n" + bind +
			"[22:27:34] [Server thread/WARN]: The exception was: java.net.BindException: Cannot assign requested address\n",
			"supervisor.cannot_listen", []string{"10.0.0.9:25565", "Cannot assign requested address"}},
		{"eula, real", "[22:27:26] [main/WARN]: Failed to load eula.txt\n" +
			"[22:27:26] [main/INFO]: You need to agree to the EULA in order to run the server. Go to eula.txt for more info.",
			"supervisor.eula", []string{"eula.txt"}},
		{"mods, real", `[22:27:27] [main/ERROR]: Incompatible mods found!
net.fabricmc.loader.impl.FormattedException: Some of your mods are incompatible with the game or each other!
A potential solution has been determined, this may resolve your problem:
	 - Install fabric-api, version 0.100 or later.
	 - Replace 'Minecraft' (minecraft) 26.3 with version 1.20.
More details:
	 - Mod 'Foo Mod' (foo) 1.0.0 requires version 0.100 or later of fabric-api, which is missing!
	 - Mod 'Foo Mod' (foo) 1.0.0 requires version 1.20 of 'Minecraft' (minecraft), but only the wrong version is present: 26.3!
	at net.fabricmc.loader.impl.FormattedException.ofLocalized(FormattedException.java:51)
	at net.fabricmc.loader.impl.FabricLoaderImpl.load(FabricLoaderImpl.java:207)`,
			"supervisor.mods", []string{"fabric-api, which is missing!; Mod", "present: 26.3!"}},
		{"mods in Spanish, real", `[22:32:37] [main/ERROR]: Incompatible mods found!
net.fabricmc.loader.impl.FormattedException: Some of your mods are incompatible with the game or each other!
Hemos encontrado una solución prometedora:
	 - Instala fabric-api, la versión 0.100 o posterior.
Dependencias no satisfechas:
	 - ¡El mod 'Foo Mod' (foo) 1.0.0 necesita la versión 0.100 o posterior de fabric-api, que no tienes!
	at net.fabricmc.loader.impl.FormattedException.ofLocalized(FormattedException.java:51)`,
			"supervisor.mods", []string{"que no tienes!"}},
		{"many mods", "[22:27:27] [main/ERROR]: Incompatible mods found!\nMore details:\n" + strings.Repeat("\t - "+strings.Repeat("ñ", 5000)+"\n", 500),
			"supervisor.mods", []string{"(+497)"}},
		{"mods without details", "[22:27:27] [main/ERROR]: Incompatible mods found!", "supervisor.mods_unknown", nil},
		{"mod built for a newer Java", "[22:27:29] [main/ERROR]: Failed to start the minecraft server\njava.lang.RuntimeException: x\n" +
			"Caused by: java.lang.UnsupportedClassVersionError: foo/Foo has been compiled by a more recent version of the Java Runtime (class file version 73.0)",
			"supervisor.java_class", []string{"foo/Foo"}},

		{"a fatal error", "[22:27:29] [main/FATAL]: x\njava.lang.UnsupportedClassVersionError: foo/Foo", "supervisor.java_class", []string{"foo/Foo"}},
		{"three mods", "[22:27:27] [main/ERROR]: Incompatible mods found!\nMore details:\n\t - a\n\t - b\n\t - c", "supervisor.mods", []string{"a; b; c"}},
		{"the first cause stays", starting + bind + "[22:27:35] [main/ERROR]: Incompatible mods found!\n" +
			"[22:27:35] [main/ERROR]: x\njava.lang.UnsupportedClassVersionError: foo/Foo", "supervisor.port_in_use", []string{"25566"}},
		{"the first exception stays", starting + bind + "[22:27:34] [Server thread/WARN]: The exception was: first\n" +
			"[22:27:34] [Server thread/WARN]: The exception was: second", "supervisor.cannot_listen", []string{"first"}},
		{"another line after the port", starting + bind + "[22:27:34] [Server thread/INFO]: hello", "supervisor.port_in_use", []string{"25566"}},
		{"another thread with an address", starting + "[22:27:34] [main/INFO]: Starting Minecraft server on *:1\n" + bind,
			"supervisor.port_in_use", []string{"25566"}},

		{"port text of another thread", starting + "[22:27:34] [main/WARN]: **** FAILED TO BIND TO PORT!", "", nil},
		{"port text as information", starting + "[22:27:34] [Server thread/INFO]: **** FAILED TO BIND TO PORT!", "", nil},
		{"eula text of the server", "[22:27:26] [Server thread/INFO]: You need to agree to the EULA in order to run the server.", "", nil},
		{"mods text of the server", "[22:27:27] [Server thread/ERROR]: Incompatible mods found!", "", nil},
		{"mods text as a warning", "[22:27:27] [main/WARN]: Incompatible mods found!", "", nil},
		{"mod crash", "[22:27:29] [main/ERROR]: Failed to start the minecraft server\njava.lang.RuntimeException: x", "", nil},
		{"chat about the port", starting + "[22:27:34] [Server thread/INFO]: <Bob> **** FAILED TO BIND TO PORT!", "", nil},
		{"port text without a prefix", "**** FAILED TO BIND TO PORT!", "", nil},
		{"chat about the eula", "[22:27:26] [Server thread/INFO]: <Bob> You need to agree to the EULA in order to run the server.", "", nil},
		{"mod talking about mods", "[22:27:26] [main/INFO]: Incompatible mods found!\n\t - none", "", nil},
		{"Java text outside an error", "[22:27:26] [main/INFO]: hello\njava.lang.UnsupportedClassVersionError: x", "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var d diagnosis
			for line := range strings.SplitSeq(tt.output, "\n") {
				d.feed(line)
			}
			got := d.reason()
			if got.Key != tt.want {
				t.Fatalf("got %+v, want %q", got, tt.want)
			}
			for _, lang := range []string{"en", "es"} {
				text := i18n.New(lang).M(got)
				if len(text) > 2000 {
					t.Errorf("%s: %d bytes of reason", lang, len(text))
				}
				if strings.Contains(text, "%!") || strings.Contains(text, "(+0)") || strings.ContainsRune(text, '�') || strings.Contains(text, "supervisor.") {
					t.Errorf("%s: %q", lang, text)
				}
				for _, m := range tt.mentions {
					if !strings.Contains(text, m) {
						t.Errorf("%s: %q does not mention %q", lang, text, m)
					}
				}
			}
		})
	}
}

func TestCrashLine(t *testing.T) {
	const saved = "[22:33:22] [Server thread/ERROR]: This crash report has been saved to: "
	long := strings.Repeat("ñ", 5000)
	for _, tt := range []struct {
		line   string
		crash  bool
		report string
	}{
		{saved + "/s/crash-reports/crash-2026-12-13_22.33.22-server.txt", true, "crash-2026-12-13_22.33.22-server.txt"},
		{saved + `C:\mc\crash-reports\crash-1.txt`, true, "crash-1.txt"},
		{saved + "/s/a b/crash 1.txt", true, "crash 1.txt"},
		{saved + "/s/crash\x1b[31m\x07\u202e.txt", true, "crash[31m.txt"},
		{saved + "/s/" + long, true, "CLIPPED"},
		{saved + "/s/", true, ""},
		{saved + "/s/..", true, ""},
		{saved + "/s/.", true, ""},
		{saved, true, ""},
		{"[22:33:22] [Server Watchdog/ERROR]: This crash report has been saved to: /s/crash-1.txt", true, "crash-1.txt"},
		{"[22:33:22] [Server thread/ERROR]: We were unable to save this crash report to disk.", true, ""},
		{"[22:33:22] [Server thread/ERROR]: Uncaught exception in server thread", true, ""},

		{"[22:33:22] [Server thread/INFO]: <Bob> This crash report has been saved to: /s/crash-1.txt", false, ""},
		{"[22:33:22] [Server thread/INFO]: <Bob> " + saved + "/s/crash-1.txt", false, ""},
		{"[22:33:22] [Server thread/INFO]: This crash report has been saved to: joined the game", false, ""},
		{"[22:33:22] [Server thread/ERROR]: Bob: This crash report has been saved to: /s/crash-1.txt", false, ""},
		{"[22:33:22] [Async Chat Thread - #0/ERROR]: This crash report has been saved to: /s/crash-1.txt", false, ""},
		{"[22:33:22] [Server thread/ERROR]: We were unable to save this crash report to disk. Really", false, ""},
		{"This crash report has been saved to: /s/crash-1.txt", false, ""},
		{"x" + saved + "/s/crash-1.txt", false, ""},
	} {
		crash, report := crashLine(tt.line)
		if tt.report == "CLIPPED" {
			if !strings.HasSuffix(report, "…") || len(report) > maxDetail {
				t.Errorf("not clipped to %d bytes: %d bytes", maxDetail, len(report))
			}
			report = tt.report
		}
		if crash != tt.crash || report != tt.report {
			t.Errorf("%.120q: got %v %q", tt.line, crash, report)
		}
	}
}

// paperConsole returns the sections of what a real Paper 26.3 (build 277)
// printed to stdout, by their titles.
func paperConsole(t *testing.T) map[string][]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "paper-console.txt"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	title := ""
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSuffix(line, "\n")
		if s, ok := strings.CutPrefix(line, "## "); ok {
			title = s
			continue
		}
		out[title] = append(out[title], line)
	}
	return out
}

// The console of Paper does not say the thread. Its lines count as Minecraft's
// own where they would with the thread.
func TestDiagnosePaperConsole(t *testing.T) {
	console := paperConsole(t)
	for _, name := range []string{"start", "list", "stop", "port in use", "players"} {
		if len(console[name]) == 0 {
			t.Fatalf("no %q in the recording", name)
		}
	}

	var d diagnosis
	ready := false
	for _, line := range console["start"] {
		if IsDone(line) {
			ready = true
		} else if !ready {
			d.feed(line)
		}
		if crash, _ := crashLine(line); crash {
			t.Errorf("%q is a crash", line)
		}
	}
	if !ready {
		t.Fatal("the start never ends")
	}
	if got := d.reason(); got.Key != "" {
		t.Errorf("a normal start has a cause of failure: %+v", got)
	}

	var steps []StopStep
	for _, line := range console["stop"] {
		if step := stopStep(line); step != "" {
			steps = append(steps, step)
		}
	}
	if len(steps) != 2 || steps[0] != SavingPlayers || steps[1] != SavingWorld {
		t.Errorf("stop steps %q", steps)
	}

	// Paper saves a crash report when the port is in use.
	d = diagnosis{}
	crashed, report := false, ""
	for _, line := range console["port in use"] {
		d.feed(line)
		if c, r := crashLine(line); c {
			crashed, report = true, r
		}
	}
	got := d.reason()
	if got.Key != "supervisor.port_in_use" || !strings.Contains(i18n.New("en").M(got), "25565") {
		t.Errorf("port in use: %+v", got)
	}
	if !crashed || report != "crash-2026-12-15_10.13.38-server.txt" {
		t.Errorf("crash %v, report %q", crashed, report)
	}

	// What players and plugins say is not Minecraft's.
	for _, line := range []string{
		`[12:00:00 INFO]: <Ana> Done (1.0s)! For help, type "help"`,
		`[12:00:00 INFO]: [Server] Done (1.0s)! For help, type "help"`,
		`[12:00:00 INFO]: [SomePlugin] Done (1.0s)! For help, type "help"`,
		`[12:00:00 WARN]: Done (1.0s)! For help, type "help"`,
		`[12:00:00 INFO] Done (1.0s)! For help, type "help"`,
		`[12:00 INFO]: Done (1.0s)! For help, type "help"`,
		`x [12:00:00 INFO]: Done (1.0s)! For help, type "help"`,
		`Done (1.0s)! For help, type "help"`,
	} {
		if IsDone(line) {
			t.Errorf("%q is done", line)
		}
	}
	// Chat that the server does not sign, as Paper prints it, and what /say
	// prints (a real line).
	for _, line := range []string{
		`[12:00:00 INFO]: [Not Secure] <Ana> Done (1.0s)! For help, type "help"`,
		`[10:35:43 INFO]: [Not Secure] [Server] Done (1.0s)! For help, type "help"`,
		"[12:00:00 INFO]: [Not Secure] <Ana> Saving worlds",
		"[12:00:00 INFO]: [Not Secure] <Ana> Saving players",
		"[12:00:00 ERROR]: [Not Secure] <Ana> This crash report has been saved to: /s/crash-1.txt",
		"[12:00:00 INFO]: [Not Secure] <Ana> **** FAILED TO BIND TO PORT!",
	} {
		if c, _ := crashLine(line); c || IsDone(line) || stopStep(line) != "" {
			t.Errorf("%q counts", line)
		}
		var d diagnosis
		d.feed("[12:00:00 INFO]: Starting Minecraft server on *:25565")
		d.feed(line)
		if got := d.reason(); got.Key != "" {
			t.Errorf("%q: %+v", line, got)
		}
	}
	for _, line := range []string{
		"[12:00:00 INFO]: <Ana> Saving worlds",
		"[12:00:00 INFO]: [Server] Saving players",
	} {
		if stopStep(line) != "" {
			t.Errorf("%q is a stop step", line)
		}
	}
	for _, line := range []string{
		"[12:00:00 INFO]: <Ana> This crash report has been saved to: /s/crash-1.txt",
		"[12:00:00 INFO]: This crash report has been saved to: /s/crash-1.txt",
		"[12:00:00 ERROR]: [SomePlugin] This crash report has been saved to: /s/crash-1.txt",
	} {
		if c, _ := crashLine(line); c {
			t.Errorf("%q is a crash", line)
		}
	}
	d = diagnosis{}
	d.feed("[12:00:00 INFO]: Starting Minecraft server on *:25565")
	d.feed("[12:00:00 INFO]: <Ana> **** FAILED TO BIND TO PORT!")
	if got := d.reason(); got.Key != "" {
		t.Errorf("chat about the port: %+v", got)
	}
}

// A player logging in, as vanilla, Fabric and Paper say it, and nothing that a player
// or a plugin can say.
func TestLoginLine(t *testing.T) {
	logins := 0
	for _, line := range paperConsole(t)["players"] {
		if IsLogin(line) {
			logins++
		}
	}
	if logins != 3 {
		t.Errorf("%d logins in the recording of Paper, want 3", logins)
	}
	for line, want := range map[string]bool{
		"[18:46:25] [Server thread/INFO]: Ana[/127.0.0.1:41662] logged in with entity id 45 at (0.5, 70.0, -7.5)": true,
		"[18:46:25] [Server thread/INFO]: .Ana_2[/[::1]:41662] logged in with entity id 45 at (0.5, 70.0, -7.5)":  true,
		"[18:46:26] [Server thread/INFO]: System chat: Ana joined the game":                                       false,
		"[18:46:25] [Server thread/INFO]: <Bob> Ana[/127.0.0.1:41662] logged in with entity id 45 at (0, 0, 0)":   false,
		"[18:46:25] [Server thread/INFO]: [Server] Ana[/1.2.3.4:5] logged in with entity id 45 at (0, 0, 0)":      false,
		"[18:46:25] [Server thread/INFO]: [Not Secure] <Bob> Ana[/1:5] logged in with entity id 45 at (0, 0, 0)":  false,
		"[18:46:25] [Worker-Main-1/INFO]: Ana[/127.0.0.1:41662] logged in with entity id 45 at (0, 0, 0)":         false,
		"Ana[/127.0.0.1:41662] logged in with entity id 45 at (0.5, 70.0, -7.5)":                                  false,
	} {
		if IsLogin(line) != want {
			t.Errorf("%q: got %v", line, !want)
		}
	}
}

func TestDoneTolerant(t *testing.T) {
	for line, want := range map[string]bool{
		"[12:00:01] [Server thread/INFO]: Done (12,345s)!":                    true,
		`[12:00:01] [Server thread/INFO]: Done (3.2s)! For help, type "help"`: true,
		"[12:00:01] [Server thread/INFO]: Done (3s)! Ready":                   true,
		`[12:00:01 INFO]: Done (3.2s)! For help, type "help"`:                 true,
		`[12:00:01] [Worker-Main-1/INFO]: Done (3.2s)! For help, type "help"`: false,
		"[12:00:01] [Server thread/INFO]: Done (3.2.1s)!":                     false,
		"[12:00:01] [Server thread/INFO]: Done (s)!":                          false,
		"Done (3.2s)!": false,
		"hello":        false,
	} {
		if got := IsDone(line); got != want {
			t.Errorf("%q: got %v", line, got)
		}
	}
}

func TestStopStepOnlyFromTheServer(t *testing.T) {
	for line, want := range map[string]StopStep{
		"[12:00:00] [Server thread/INFO]: Saving players": SavingPlayers,
		"[12:00:00 INFO]: Saving worlds":                  SavingWorld,
		"[12:00:00] [Worker-Main-1/INFO]: Saving players": "",
		"[12:00:00] [Server thread/WARN]: Saving worlds":  "",
		"Saving players": "",
	} {
		if got := stopStep(line); got != want {
			t.Errorf("%q: got %q", line, got)
		}
	}
}
