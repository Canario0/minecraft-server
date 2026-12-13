package supervisor

import (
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
		`[21:49:28] [Server thread/INFO]: Done (1.419s)! For help, type "help" [extra]`:             false,
		`[21:49:28] [Server thread/INFO]: [21:49:28] [Server thread/INFO]: Done (1.419s)! For help`: false,
	} {
		if got := isDone(line); got != want {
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
				if strings.Contains(text, "%!") || strings.ContainsRune(text, '�') || strings.Contains(text, "supervisor.") {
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
