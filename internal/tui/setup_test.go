package tui

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

// newSetupService is a service without a server.
func newSetupService() *service {
	s := newService()
	s.st = api.Status{Phase: "stopped", Since: time.Now(), Setup: api.SetupNew, Version: "1.0.0"}
	return s
}

func (r *rig) step(n, of int) {
	r.t.Helper()
	r.shows(fmt.Sprintf("Step %d of %d", n, of))
}

// toStart takes the focus to the first field of the step: ↑ stops there.
func (r *rig) toStart() {
	for range 20 {
		r.keys("up")
	}
}

// toEnd takes the focus to the last field of the step: ↓ stops there.
func (r *rig) toEnd() {
	for range 20 {
		r.keys("down")
	}
}

// toSummary goes through every step with what each has chosen.
func (r *rig) toSummary() {
	r.t.Helper()
	r.step(1, 5)
	r.keys("enter")
	r.step(2, 5)
	r.shows("Recommended. The latest stable.")
	r.keys("enter")
	r.step(3, 5)
	r.keys("enter")
	r.step(4, 5)
	r.keys("enter")
	r.step(5, 5)
	r.shows("already installed")
}

func (s *service) setupCalls() int { return s.called("setup") }

// setups is how many installations were asked for. One is asked for in the moment its
// progress begins to be shown, so there is nothing to wait for to know that none was.
func (r *rig) setups(s *service) int {
	n := s.setupCalls()
	if n == 0 && r.m.ob != nil && r.m.ob.run != nil {
		n = 1 // asked for, and on its way
	}
	return n
}

var usualRequest = api.SetupRequest{Loader: "fabric", Version: "26.3", Memory: "14G", AcceptEULA: true}

func TestOnboardingSteps(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.shows("mcsctl  Let's set up your server", "● ○ ○ ○ ○   Step 1 of 5", "Server type", "● Fabric", "Recommended.", "○ Paper", "○ Vanilla",
		"It cannot be changed once the world is created.")
	r.toSummary()
	r.shows("✓ ✓ ✓ ✓ ●", "Fabric 26.3, 14 GB of memory", "Only invited", "25, already installed", "☐ I accept the Minecraft EULA",
		"aka.ms/MinecraftEULA", "Nothing has been downloaded or created yet.", "Back", "Install")
	r.keys("tab", "enter")
	r.shows("accept the EULA first")
	if n := r.setups(s); n != 0 {
		t.Fatalf("%d setups without the EULA", n)
	}
	r.keys("esc", "space", "tab")
	r.pass(time.Second)
	r.keys("enter")
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
	if got := s.requests(); len(got) != 1 || got[0] != usualRequest {
		t.Errorf("%+v", got)
	}
}

func TestNothingBeforeInstall(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.toSummary()
	r.keys("space", "tab", "tab")
	r.keys("ctrl+c")
	r.until("it leaves", func() bool { return r.quit })
	if n := r.setups(s); n != 0 {
		t.Errorf("%d setups", n)
	}
	for _, c := range s.all() {
		if !strings.HasPrefix(c, "status") && !strings.HasPrefix(c, "options") && !strings.HasPrefix(c, "plan") {
			t.Errorf("%q before the setup was confirmed: %v", c, s.all())
		}
	}
}

func TestNoLetterInstalls(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.toSummary()
	if f := r.m.ob.focused(r.m); f.kind != fieldEULA {
		t.Errorf("the focus begins on %v", f.kind)
	}
	r.keys("space")
	r.shows("☑ I accept")
	r.keys("y", "s", "i", "Y", "S", "I", "q", "1", "2")
	r.keys("tab")
	r.keys("y", "s", "i")
	if n := r.setups(s); n != 0 || r.quit {
		t.Errorf("%d setups, quit %v", n, r.quit)
	}
}

func TestEscGoesBack(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.step(1, 5)
	r.keys("esc")
	r.step(1, 5)
	if r.quit || r.m.screen != onboarding {
		t.Fatal("Esc left the first step")
	}
	r.keys("enter")
	r.shows("26.2")
	r.keys("down", "enter")
	r.step(3, 5)
	r.keys("esc")
	r.step(2, 5)
	r.shows("● 26.2")
	r.keys("esc")
	r.step(1, 5)
	r.keys("esc", "esc")
	r.step(1, 5)
	if r.quit {
		t.Error("Esc left")
	}
}

func TestOtherVersion(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.plan = func(loader, version string, unstable bool) (api.SetupPlan, error) {
		if version == "26.1" {
			return api.SetupPlan{}, api.Fail(409, "loader.http_status", "https://meta.fabricmc.net/v2/versions/loader/26.1", "404")
		}
		return api.SetupPlan{Loader: loader, Version: version, JavaMajor: 25, JavaFound: true}, nil
	}
	r := newRig(t, s, "en", 80, 24)
	r.step(1, 5)
	r.keys("enter")
	r.shows("Other…")
	r.keys("down", "down")
	r.keys("enter")
	r.shows("Write a version")
	r.types("26.1")
	r.shows("› 26.1")
	r.keys("enter")
	r.shows("404")
	r.step(2, 5)
	if s.called("plan fabric 26.1 false") != 1 {
		t.Errorf("%v", s.all())
	}
	r.keys("backspace")
	r.types("5")
	r.keys("enter")
	r.step(3, 5)
	r.keys("enter", "enter")
	r.step(5, 5)
	r.shows("Fabric 26.5")
}

func TestAdminValidation(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.step(1, 5)
	r.keys("enter")
	r.shows("Recommended. The latest stable.")
	r.keys("enter")
	r.step(3, 5)
	r.keys("enter")
	r.step(4, 5)
	r.shows("Whoever is in the minecraft group controls the whole server.", "Hardcore mode")
	r.keys("down", "down") // past the two options, to the name
	r.types("a b")
	r.keys("enter")
	r.shows("3 to 16 letters")
	r.step(4, 5)
	r.keys("backspace", "backspace", "backspace")
	r.keys("enter")
	r.step(5, 5)
	r.keys("esc")
	r.step(4, 5)
	r.keys("down", "down")
	r.types("Pepe_1")
	r.keys("down", "enter", "up", "enter") // Enter marks the box, as Space does; on the name it goes on
	r.step(5, 5)
	r.shows("admin: Pepe_1", "Yes: whoever dies")
	r.keys("space", "tab", "enter")
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
	want := usualRequest
	want.Admin, want.Hardcore = "Pepe_1", true
	if got := s.requests(); got[0] != want {
		t.Errorf("%+v", got[0])
	}
}

func TestOnboardingMouse(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.shows("○ Paper")
	r.click("Paper") // as the focus and Enter: it is chosen and it goes on
	r.step(2, 5)
	r.shows("Recommended")
	r.keys("enter")
	r.step(3, 5)
	r.keys("enter", "enter")
	r.step(5, 5)
	r.shows("Paper 26.3")
	r.click("Install")
	if n := r.setups(s); n != 0 {
		t.Fatalf("%d setups without the EULA", n)
	}
	r.click("I accept")
	r.shows("☑ I accept")
	r.click("Back")
	r.step(4, 5)
	// Without the mouse, the keys do it all.
	r.keys("ctrl+t")
	if r.m.mouse {
		t.Fatal("the mouse is still on")
	}
	r.keys("enter")
	r.step(5, 5)
	r.keys("tab", "tab", "enter")
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
	want := usualRequest
	want.Loader = "paper"
	if got := s.requests(); got[0] != want {
		t.Errorf("%+v", got[0])
	}
}

// Without the network, the version step says what failed, and lets the
// person ask again or write a version. It cannot go on without one.
func TestOnboardingOffline(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	var down atomic.Bool // the options are asked for outside the lock of the service
	down.Store(true)
	s.options = func(loader string, unstable bool) (api.SetupOptions, error) {
		o := usualOptions(loader, unstable)
		if down.Load() {
			o.Versions, o.VersionsError = []string{}, []i18n.Message{
				msg("setup.versions_failed", "Fabric"), msg("loader.http_status", "https://meta.fabricmc.net/v2/versions/game", "503"),
			}
		}
		return o, nil
	}
	r := newRig(t, s, "en", 80, 24)
	r.step(1, 5)
	r.keys("enter")
	r.shows("✗ The versions of Fabric could not be listed", "503", "● Try again", "○ Other…")
	r.step(2, 5)
	asked := s.called("options fabric false")
	r.keys("enter")
	r.until("asked again", func() bool { return s.called("options fabric false") > asked && r.m.ob.list() != nil })
	r.shows("● Try again")
	r.keys("down", "enter")
	r.shows("Write a version")
	r.step(2, 5)
	r.keys("up")
	down.Store(false)
	r.keys("enter")
	r.shows("● 26.3", "Recommended. The latest stable.")
	r.keys("enter")
	r.step(3, 5)
	if n := s.setupCalls(); n != 0 {
		t.Error("a setup")
	}
}

func TestOnboardingUnstableNeedsConfirm(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.step(1, 5)
	r.keys("enter")
	r.shows("☐ Include test versions")
	r.toEnd()
	r.keys("space")
	r.shows("☑ Include test versions", "26.4-rc-1", "test version")
	r.toStart()
	r.keys("enter") // the first of the list, which is the newest test version
	r.shows("Test versions can have bugs", "Cancel", "Use it")
	if p := r.m.popup; p == nil || p.focus != 0 {
		t.Fatal("the focus is not on Cancel")
	}
	if text := r.m.popup.dialog.sheet(r.m).text[0].text; text != "Test versions can have bugs that damage the world, and a world opened with one may not open again with a normal version." {
		t.Errorf("%q", text)
	}
	r.pass(time.Second)
	r.keys("enter") // Cancel
	r.hides("Test versions can have bugs")
	r.step(2, 5)
	r.pass(time.Second)
	r.keys("enter")
	r.shows("Use it")
	r.keys("esc")
	r.hides("Use it")
	r.step(2, 5)
	r.pass(time.Second)
	r.keys("enter")
	r.shows("Use it")
	r.keys("right")
	r.pass(time.Second)
	r.keys("enter")
	r.step(3, 5)
	r.pass(time.Second) // the Enter of the pop-up does not go on to the next step
	r.keys("enter", "enter")
	r.step(5, 5)
	r.shows("Fabric 26.4-rc-1, 14 GB of memory · test version")
	r.keys("space", "tab", "tab", "enter")
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
	want := usualRequest
	want.Version, want.Unstable = "26.4-rc-1", true
	if got := s.requests(); got[0] != want {
		t.Errorf("%+v", got[0])
	}
}

// A test version that is written needs the box: the service would refuse it.
func TestOnboardingTestVersionWritten(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.step(1, 5)
	r.keys("enter")
	r.shows("Other…")
	r.keys("down", "down")
	r.types("26.4-rc-2") // moving over it does not choose it: nothing is written
	r.hides("26.4-rc-2")
	r.keys("space")
	r.types("26.4-rc-2")
	r.keys("enter")
	r.shows("26.4-rc-2 is a test version; to choose it, mark “Include test versions”.")
	r.step(2, 5)
}

func TestOnboardingProgress(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprint(fails), func(t *testing.T) {
			t.Parallel()
			s := newSetupService()
			step := func(key string, args ...string) api.Progress { return api.Progress{Step: msg(key, args...)} }
			s.progress = []api.Progress{
				step("setup.step.version", "Fabric", "26.3"), step("fabric.step.launcher"), step("loader.step.game"),
				{Warning: msg("error.other", "the disk is almost full")}, step("loader.step.install"),
			}
			wait := make(chan struct{})
			s.waits["setup"] = wait
			if fails {
				s.fails["setup"] = api.Fail(409, "supervisor.port_in_use", "25565")
			}
			r := newRig(t, s, "en", 80, 24)
			r.toSummary()
			r.keys("space", "tab", "tab", "enter")
			r.shows("Installing", "✓ Creating a Fabric server for Minecraft 26.3", "✓ Downloading the Fabric launcher",
				"✓ Downloading the Minecraft server", "! the disk is almost full", "● Putting the files in place",
				"It goes on in the service even if you close this.")
			view := r.text()
			if strings.Index(view, "Creating a Fabric") > strings.Index(view, "Downloading the Fabric") ||
				strings.Index(view, "Downloading the Minecraft") > strings.Index(view, "Putting the files") {
				t.Errorf("out of order:\n%s", view)
			}
			close(wait)
			r.pass(time.Second) // the Enter of Install no longer counts
			if !fails {
				r.shows("✓ Putting the files in place", "✓ The server is ready", "Only the players in the whitelist can join")
				s.change(func() { s.st = newService().st })
				r.keys("enter")
				r.shows("1 Summary", "● Running")
				return
			}
			r.shows("✗ Putting the files in place", "✗ The installation has failed", "Port 25565", "Ctrl+C quit")
			r.keys("enter")
			r.step(5, 5)
			r.shows("Install")
			r.keys("ctrl+c")
			r.until("it leaves", func() bool { return r.quit })
		})
	}
}

// Leaving while it installs cancels nothing, and whoever opens the
// interface then sees that it is being installed.
func TestOnboardingSurvivesLeaving(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.progress = []api.Progress{{Step: msg("setup.step.version", "Fabric", "26.3")}}
	s.waits["setup"] = make(chan struct{})
	r := newRig(t, s, "en", 80, 24)
	r.toSummary()
	r.keys("space", "tab", "tab", "enter")
	r.shows("● Creating a Fabric server")
	r.keys("ctrl+c")
	r.until("it leaves", func() bool { return r.quit })
	if bye := r.m.goodbye(); !strings.Contains(bye, "The installation goes on in the service; see how it goes with: mcsctl status") {
		t.Errorf("%q", bye)
	}
	// Leaving is at once: whatever would cancel would have to be asked before it.
	if n := s.called("cancel"); n != 0 || r.m.popup != nil {
		t.Errorf("%d cancels, pop-up %v", n, r.m.popup != nil)
	}

	// Another interface, later. Halfway, the status may say that there is a server
	// and that a setup would find a new folder: what is being done goes first.
	other := newSetupService()
	other.st.Operation = &api.Operation{ID: "x", Name: "setup", User: "pepe", Since: time.Now().Add(-12 * time.Second)}
	other.st.Configured, other.st.Loader, other.st.GameVersion = true, "fabric", "26.3"
	again := newRig(t, other, "en", 80, 24)
	again.shows("Installing, asked by pepe", "It goes on in the service even if you close this.")
	if again.says("Step 1 of 5") || again.says("There is already a server") {
		t.Errorf("%s", again.text())
	}
	other.change(func() { other.st.Operation, other.st.Setup = nil, "" })
	again.shows("✓ The server is ready", "Go to the Summary")
	again.keys("enter")
	again.shows("1 Summary")
}

// Nothing panics in a small terminal, and what is not seen cannot be pressed. At 40x10
// all of it is seen.
func TestOnboardingSmallTerminal(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.step(1, 5)
	r.fits(80, 24)
	r.keys("enter")
	r.shows("Recommended. The latest stable.")
	r.fits(80, 24)
	r.keys("enter")
	r.step(3, 5)
	r.fits(80, 24)
	r.keys("enter")
	r.step(4, 5)
	r.fits(80, 24)
	r.keys("enter")
	r.step(5, 5)
	r.fits(80, 24)
	x, y := r.find("Install")
	r.keys("space", "tab", "tab")
	for _, size := range [][2]int{{40, 10}, {1, 1}, {0, 0}, {20, 8}, {79, 15}} {
		r.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		r.text()
		r.fits(max(size[0], 1), size[1])
	}
	// Where it was at 80x24 there is something else at 40x10, where it is seen too.
	r.send(tea.WindowSizeMsg{Width: 40, Height: 10})
	r.shows("Install", "Enter install")
	r.down(x, y)
	r.up(x, y)
	if n := r.setups(s); n != 0 {
		t.Errorf("%d setups by a click where Install is not", n)
	}
	// Where nothing can be drawn, nothing is pressed.
	r.send(tea.WindowSizeMsg{Width: minWidth - 1, Height: 10})
	r.text()
	r.keys("enter")
	if n := r.setups(s); n != 0 {
		t.Errorf("%d setups with Install out of sight", n)
	}
	r.send(tea.WindowSizeMsg{Width: 40, Height: 10})
	r.text()
	r.pass(time.Second)
	r.keys("enter")
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
	for _, size := range [][2]int{{40, 10}, {1, 1}, {0, 0}, {80, 24}} {
		r.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		r.text()
	}
	r.fits(80, 24)
}

var colour = regexp.MustCompile(`\x1b\[[0-9;]*(3[0-8]|4[0-8]|9[0-7]|10[0-7])[;m]`)

func TestOnboardingNoColor(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.shows("Step 1 of 5")
	if !colour.MatchString(r.raw()) {
		t.Fatal("there are no colours to take away")
	}
	r.send(tea.ColorProfileMsg{Profile: colorprofile.ASCII})
	check := func() {
		t.Helper()
		if c := colour.FindString(r.raw()); c != "" {
			t.Errorf("%q in %q", c, r.raw())
		}
		if n := strings.Count(r.text(), "["); n > 1 {
			t.Errorf("%d brackets:\n%s", n, r.text())
		}
	}
	r.shows("● ○ ○ ○ ○", "[● Fabric ")
	check()
	r.keys("enter")
	r.shows("Recommended. The latest stable.", "✓ ● ○ ○ ○")
	check()
	r.toEnd()
	r.shows("[☐ Include test versions]")
	check()
	r.toStart()
	r.keys("enter")
	r.step(3, 5)
	r.shows("[●]")
	check()
	r.keys("enter")
	r.step(4, 5)
	check()
	r.keys("enter")
	r.step(5, 5)
	r.shows("[☐ I accept the Minecraft EULA]")
	check()
	r.keys("tab")
	r.shows("[ Install ]")
	check()
	r.keys("shift+tab")
	r.shows("[ Back ]")
	check()
}

func TestOnboardingSpanish(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "es", 80, 24)
	r.shows("mcsctl  Vamos a preparar tu servidor", "Paso 1 de 5", "Tipo de servidor", "¿Qué servidor quieres?",
		"● Fabric", "Recomendado. Para añadir mods y mejorar el rendimiento.", "Para usar plugins. No admite mods de Fabric.",
		"El juego original, sin añadidos.", "No se podrá cambiar después con el mundo ya creado.", "salir sin cambios")
	r.keys("enter")
	r.shows("Paso 2 de 5", "¿Qué versión de Minecraft?", "Recomendada. La última estable.", "Otra…",
		"Los jugadores tienen que usar la misma versión.", "mcsctl nunca la cambiará sin que lo pidas.", "Incluir versiones de prueba")
	r.keys("enter")
	r.shows("Paso 3 de 5", "¿Cuánta memoria puede usar el servidor?", "Tu máquina tiene 16 GB. Dejamos 2 GB para el sistema.")
	r.keys("enter")
	r.shows("Paso 4 de 5", "¿Quién puede entrar?", "Solo quien yo invite", "(whitelist)", "Cualquiera que tenga la dirección",
		"Tu nombre en Minecraft, para ser administrador", "Modo extremo (hardcore)", "Quien esté en el grupo minecraft controla el servidor entero.")
	r.keys("enter")
	r.shows("Paso 5 de 5", "Esto es lo que vamos a hacer:", "Fabric 26.3, 14 GB de memoria", "Acepto la EULA de Minecraft",
		"Hasta aquí no se ha descargado ni creado nada.", "Atrás", "Instalar")
}

func TestForeignAndRecover(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.st.Setup = api.SetupForeign
	s.options = func(loader string, unstable bool) (api.SetupOptions, error) {
		o := usualOptions(loader, unstable)
		o.State, o.Entries, o.EntryCount = api.SetupForeign, []string{"server.jar", "world"}, 5
		return o, nil
	}
	r := newRig(t, s, "en", 80, 24)
	r.shows("Folder in use", "/opt/minecraft has files that mcsctl did not install:", "server.jar, world and 3 more",
		"never creates a server over them", "move them to another folder")
	for _, word := range []string{"Install", "Step 1", "EULA"} {
		if r.says(word) {
			t.Errorf("%q in\n%s", word, r.text())
		}
	}
	r.keys("enter", "space", "tab", "enter")
	if n := r.setups(s); n != 0 {
		t.Errorf("%d setups", n)
	}
	// Once the files are gone, it goes on by itself.
	s.change(func() { s.st.Setup = api.SetupNew })
	r.shows("Step 1 of 5")

	s = newSetupService()
	s.st = newService().st // it runs without its settings
	s.st.Setup = api.SetupRecover
	s.options = func(loader string, unstable bool) (api.SetupOptions, error) {
		o := usualOptions(loader, unstable)
		o.State, o.Found = api.SetupRecover, &api.Found{Loader: "fabric", GameVersion: "26.3", World: "mundo"}
		return o, nil
	}
	r = newRig(t, s, "en", 80, 24)
	r.step(1, 2)
	r.shows("How much memory")
	r.keys("left", "enter")
	r.step(2, 2)
	r.shows("Fabric 26.3, world mundo: it stays as it is", "13 GB", "This server has no settings", "mcsctl setup --recover", "Recover")
	if r.says("EULA") {
		t.Errorf("an EULA to recover:\n%s", r.text())
	}
	r.keys("tab", "enter")
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
	if got := s.requests(); got[0] != (api.SetupRequest{Recover: true, Memory: "13G"}) {
		t.Errorf("%+v", got[0])
	}
}

// What an interrupted installation left is said as such, and starting again goes
// through the steps; the service removes it only once the new one is confirmed.
func TestOnboardingInterrupted(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.st.Setup = api.SetupInterrupted
	r := newRig(t, s, "en", 80, 24)
	r.shows("An installation was interrupted", "left some of its files in /opt/minecraft", "and nothing else", "Start again")
	if r.says("did not install") {
		t.Errorf("%s", r.text())
	}
	r.keys("enter")
	r.pass(time.Second) // the Enter that started again was held
	r.toSummary()
	r.shows("First it removes what the interrupted installation left, and nothing else.")
	r.keys("space", "tab", "tab", "enter")
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
}

// With a server, the onboarding says so and leads to the summary.
func TestOnboardingWithAServer(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.shows("1 Summary", "● Running")
	if r.m.screen != summary {
		t.Fatal("not in the summary")
	}
	s = newService()
	r = newRigWith(t, s, "en", 80, 24, Options{Setup: true})
	r.shows("There is already a server: Fabric 26.3.", "Go to the Summary")
	r.keys("enter")
	r.shows("1 Summary", "● Running")
}

// Enter on the box of the EULA marks it and unmarks it, as on any box: the focus stays,
// and only Install installs.
func TestEnterOnTheEULA(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.toSummary()
	for _, want := range []bool{true, false, true} {
		r.keys("enter")
		if f := r.m.ob.focused(r.m); f.kind != fieldEULA || r.m.ob.eula != want {
			t.Fatalf("on %v, marked %v", f.kind, r.m.ob.eula)
		}
	}
	if n := r.setups(s); n != 0 {
		t.Fatalf("%d setups", n)
	}
	r.keys("tab")
	r.pass(time.Second)
	r.keys("enter")
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
}

// In any terminal where the onboarding is drawn, what has the focus is seen: the step
// scrolls to it, and the bar has its key first and how to leave last.
func TestOnboardingFocusInSight(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{80, 24}, {40, 10}, {40, 8}, {30, 9}, {minWidth, minHeight}} {
		w, h := size[0], size[1]
		s := newSetupService()
		r := newRig(t, s, "en", 80, 24)
		r.toSummary()
		r.send(tea.WindowSizeMsg{Width: w, Height: h})
		sees := func(what, key string) {
			t.Helper()
			rows := strings.Split(r.text(), "\n")
			end := slices.IndexFunc(rows, func(row string) bool { return strings.HasPrefix(strings.TrimSpace(row), "└") })
			bar := strings.Join(strings.Fields(strings.Join(rows[end+1:], " ")), " ") // in two rows where it is so narrow
			if r.m.ob.hidden || !r.says(what) || !strings.HasPrefix(bar, key) || !strings.HasSuffix(bar, "Ctrl+C quit") && !strings.HasSuffix(bar, "Ctrl+C quit without changes") {
				t.Errorf("%dx%d: %q is not seen, or the bar is %q\n%s", w, h, what, bar, r.text())
			}
			r.fits(w, h)
		}
		sees("☐ I", "Space mark")
		r.keys("tab")
		sees("Install", "Enter install")
		r.keys("shift+tab")
		sees("Back", "Enter back")
		r.keys("esc") // from the buttons, back to the step
		sees("☐ I", "Space mark")
		r.keys("esc") // the step before
		if r.m.ob.step != 3 {
			t.Fatalf("%dx%d: on step %d", w, h, r.m.ob.step+1)
		}
		for range 5 {
			r.keys("down")
		}
		sees("Hardcore", "Space mark")
		if n := r.setups(s); n != 0 {
			t.Errorf("%dx%d: %d setups", w, h, n)
		}
	}
	// The same where the button of a screen is the focus.
	s := newSetupService()
	s.st.Setup = api.SetupInterrupted
	r := newRig(t, s, "en", 40, 10)
	r.shows("Start again", "Enter start again")
	r.fits(40, 10)
}

// At 40x10, in both languages, the whole onboarding is done with the keys, and each step
// fits.
func TestOnboardingAt40x10(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string][]string{
		"en": {"Step 5 of 5", "Enter install", "Ctrl+C quit"},
		"es": {"Paso 5 de 5", "Enter instalar", "Ctrl+C salir"},
	} {
		s := newSetupService()
		r := newRig(t, s, lang, 40, 10)
		for step := 1; step <= 4; step++ {
			r.shows(stepText(lang, step))
			r.fits(40, 10)
			r.pass(time.Second)
			r.keys("enter")
		}
		r.shows(want[0])
		r.keys("enter", "tab") // Enter marks the EULA, and Tab goes to Install
		r.shows(want[1:]...)
		r.fits(40, 10)
		r.pass(time.Second)
		r.keys("enter")
		r.until("the setup", func() bool { return s.setupCalls() == 1 })
		if got := s.requests(); got[0] != usualRequest {
			t.Errorf("%s: %+v", lang, got[0])
		}
	}
}

// Where the terminal is too small for the onboarding to be drawn at all, no key acts on
// it, whatever had the focus before.
func TestOnboardingTooSmall(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.toSummary()
	r.shows("☐ I accept") // the focus is on it, and it is seen
	for _, size := range [][2]int{{19, 8}, {40, 7}, {0, 0}} {
		r.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		r.text()
		r.keys("space", "enter", "tab", "space", "enter")
		r.types("abc")
		if r.m.ob.eula || r.setups(s) != 0 {
			t.Errorf("%v: EULA %v, %d setups", size, r.m.ob.eula, r.setups(s))
		}
	}
	r.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	r.shows("☐ I accept")
	// On the step of the name, nothing is written either.
	r.keys("esc")
	r.step(4, 5)
	r.keys("down", "down")
	r.send(tea.WindowSizeMsg{Width: 10, Height: 5})
	r.text()
	r.types("Pepe")
	r.keys("left", "right")
	r.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	if v := r.m.ob.admin.Value(); v != "" {
		t.Errorf("written out of sight: %q", v)
	}
}

// What does not fit is reached with the keys that the bar names: ↑↓ and PgUp/PgDn where
// nothing has the focus, as in the summary or a folder in use at 40x10.
func TestScrollWhereNothingHasTheFocus(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		more, above := map[string]string{"en": "↓ more below", "es": "↓ hay más abajo"}[lang], map[string]string{"en": "↑ more above", "es": "↑ hay más arriba"}[lang]
		s := newService()
		s.st.Warnings = []i18n.Message{msg("error.other", "the disk is almost full, and this warning is long"), msg("error.other", "the last warning")}
		r := newRig(t, s, lang, 40, 10)
		r.shows(more)
		r.keys("down", "down")
		r.shows(above, more)
		r.keys("pgdown", "pgdown")
		r.shows("the last warning")
		r.hides(more)
		r.keys("pgup", "pgup")
		r.hides(above)
		r.keys("pgdown", "up")
		r.shows(above)
		if r.m.screen != summary || !r.m.tabbing || r.m.chosen != summary {
			t.Errorf("%s: the keys moved the focus: %v %v", lang, r.m.screen, r.m.chosen)
		}

		s = newSetupService()
		s.st.Setup = api.SetupForeign
		s.options = func(loader string, unstable bool) (api.SetupOptions, error) {
			o := usualOptions(loader, unstable)
			o.State, o.Entries, o.EntryCount = api.SetupForeign, []string{"server.jar", "world"}, 5
			return o, nil
		}
		r = newRig(t, s, lang, 40, 10)
		r.shows(more, "PgUp/PgDn")
		for range 10 {
			r.keys("down")
		}
		r.hides(more)
		r.shows(above)
		for range 10 {
			r.keys("up")
		}
		r.hides(above)
		r.keys("pgdown")
		r.hides(more)
	}
}

// PgUp and PgDn move the step away from the focus. The next key that moves the focus
// brings it back, and does nothing else: what it would act on was not seen.
func TestPageAwayFromTheFocus(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 40, 10)
	r.step(1, 5)
	r.keys("enter")
	r.step(2, 5)
	r.shows("● 26.3")
	at, choice := r.m.ob.at, r.m.ob.choice
	r.keys("pgdown", "pgdown")
	r.shows("mcsctl will never change it")
	r.hides("26.3")
	r.hides("Enter next")
	r.keys("down")
	r.shows("26.3")
	if r.m.ob.at != at || r.m.ob.choice != choice {
		t.Errorf("the key acted: %+v %d", r.m.ob.at, r.m.ob.choice)
	}
	r.keys("pgdown", "enter")
	r.step(2, 5)
	if r.m.ob.choice != choice {
		t.Errorf("Enter chose what was not seen: %d", r.m.ob.choice)
	}
}

// Once it is installed, how it ended is seen at any size, with the button that Enter
// presses: a click does the same.
func TestInstalledAt40x10(t *testing.T) {
	t.Parallel()
	for _, click := range []bool{false, true} {
		s := newSetupService()
		r := newRig(t, s, "en", 40, 10)
		for step := 1; step <= 4; step++ {
			r.shows(stepText("en", step))
			r.pass(time.Second)
			r.keys("enter")
		}
		r.shows(stepText("en", 5))
		r.keys("space", "tab")
		r.pass(time.Second)
		r.keys("enter")
		r.shows("✓ The server is ready")
		r.shows("Go to the Summary")
		r.fits(40, 10)
		s.change(func() { s.st = newService().st })
		r.pass(time.Second)
		if click {
			r.click("Go to the Summary")
		} else {
			r.keys("enter")
		}
		r.until("the summary", func() bool { return r.m.screen == summary })
	}
}
