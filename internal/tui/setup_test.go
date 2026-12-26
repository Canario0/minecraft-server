// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"fmt"
	"reflect"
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
	s.fake().item("server.memory").Value = "14G" // no config.toml yet: the default of the machine
	return s
}

func (r *rig) stepOf(n, of int) {
	r.t.Helper()
	r.shows(fmt.Sprintf("Step %d of %d", n, of))
}

// toStart takes the focus to the first field of the step, where it stays: the ↑ that are
// left scroll the text above it.
func (r *rig) toStart() {
	for range 20 {
		r.keys("up")
	}
}

// toEnd takes the focus to the last field of the step, where it stays: the ↓ that are left
// scroll the text below it.
func (r *rig) toEnd() {
	for range 20 {
		r.keys("down")
	}
}

// toSummary goes through every step with what each has chosen.
func (r *rig) toSummary() {
	r.t.Helper()
	r.stepOf(1, 7)
	r.keys("enter")
	r.stepOf(2, 7)
	r.shows("Recommended. The latest stable.")
	r.keys("enter")
	r.pastMods()
	r.keys("enter")
	r.stepOf(5, 7)
	r.keys("enter")
	r.stepOf(6, 7)
	r.keys("enter")
	r.stepOf(7, 7)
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

var usualRequest = api.SetupRequest{Loader: "fabric", Version: "26.3", AcceptEULA: true}

func TestOnboardingSteps(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.shows("mcsctl  Let's set up your server", "● ○ ○ ○ ○ ○ ○   Step 1 of 7", "Server type", "● Fabric", "Recommended.", "○ Paper", "○ Vanilla",
		"It cannot be changed once the world is created.")
	r.toSummary()
	r.shows("✓ ✓ ✓ ✓ ●", "Fabric 26.3, 14 GB of memory", "Only invited", "25, already installed", "☐ I accept the Minecraft EULA",
		"aka.ms/MinecraftEULA", "Nothing has been downloaded or created yet.", "Back", "Install")
	r.keys("tab", "enter")
	r.shows("accept the EULA first")
	if n := r.setups(s); n != 0 {
		t.Fatalf("%d setups without the EULA", n)
	}
	r.keys("shift+tab", "space", "tab")
	r.pass(time.Second)
	r.keys("enter")
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
	if got := s.requests(); len(got) != 1 || !reflect.DeepEqual(got[0], usualRequest) {
		t.Errorf("%+v", got)
	}
}

func TestNothingBeforeInstall(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.toSummary()
	r.keys("space", "tab")
	r.keys("ctrl+c")
	r.until("it leaves", func() bool { return r.quit })
	if n := r.setups(s); n != 0 {
		t.Errorf("%d setups", n)
	}
	for _, c := range s.all() {
		if !strings.HasPrefix(c, "status") && !strings.HasPrefix(c, "options") && !strings.HasPrefix(c, "settings") && !strings.HasPrefix(c, "plan") && !strings.HasPrefix(c, "setup mods") {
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
	r.stepOf(1, 7)
	r.keys("esc")
	r.stepOf(1, 7)
	if r.quit || r.m.screen != onboarding {
		t.Fatal("Esc left the first step")
	}
	r.keys("enter")
	r.shows("26.2")
	r.keys("down", "enter")
	r.stepOf(3, 7)
	r.keys("esc")
	r.stepOf(2, 7)
	r.shows("● 26.2")
	r.keys("esc")
	r.stepOf(1, 7)
	r.keys("esc", "esc")
	r.stepOf(1, 7)
	if r.quit {
		t.Error("Esc left")
	}
}

// A version that the loader does not have says why, and another one can be chosen.
func TestVersionWithoutLoader(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.plan = func(loader, version string, unstable bool) (api.SetupPlan, error) {
		if version == "26.1" {
			return api.SetupPlan{}, api.Fail(409, "fetch.http_status", "https://meta.fabricmc.net/v2/versions/loader/26.1", "404")
		}
		return api.SetupPlan{Loader: loader, Version: version, JavaMajor: 25, JavaFound: true}, nil
	}
	r := newRig(t, s, "en", 80, 24)
	r.stepOf(1, 7)
	r.keys("enter")
	r.shows("26.1")
	r.keys("down", "down", "enter")
	r.shows("404")
	r.stepOf(2, 7)
	if s.called("plan fabric 26.1 false") != 1 {
		t.Errorf("%v", s.all())
	}
	r.keys("up", "enter")
	r.pastMods()
	r.keys("enter", "enter", "enter")
	r.stepOf(7, 7)
	r.shows("Fabric 26.2")
}

func TestAdminValidation(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.stepOf(1, 7)
	r.keys("enter")
	r.shows("Recommended. The latest stable.")
	r.keys("enter")
	r.pastMods()
	r.keys("enter")
	r.stepOf(5, 7)
	r.shows("Whoever is in the minecraft group controls the whole server.", "Hardcore mode")
	r.keys("down", "down") // past the two options, to the name
	r.types("a b")
	r.keys("enter")
	r.shows("3 to 16 letters")
	r.stepOf(5, 7)
	r.keys("backspace", "backspace", "backspace")
	r.keys("enter")
	r.stepOf(6, 7)
	r.keys("enter")
	r.stepOf(7, 7)
	r.keys("esc", "esc")
	r.stepOf(5, 7)
	r.keys("down", "down")
	r.types("Pepe_1")
	r.keys("down", "enter", "up", "enter") // Enter marks the box, as Space does; on the name it goes on
	r.stepOf(6, 7)
	r.keys("enter")
	r.stepOf(7, 7)
	r.shows("admin: Pepe_1", "Yes: whoever dies")
	r.keys("space", "tab", "enter")
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
	want := usualRequest
	want.Admin, want.Hardcore = "Pepe_1", true
	if got := s.requests(); !reflect.DeepEqual(got[0], want) {
		t.Errorf("%+v", got[0])
	}
}

func TestOnboardingMouse(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.shows("○ Paper")
	r.click("Paper") // as the focus and Enter: it is chosen and it goes on
	r.stepOf(2, 7)
	r.shows("Recommended")
	r.keys("enter")
	r.pastMods()
	r.keys("enter", "enter", "enter")
	r.stepOf(7, 7)
	r.shows("Paper 26.3")
	r.click("Install")
	if n := r.setups(s); n != 0 {
		t.Fatalf("%d setups without the EULA", n)
	}
	r.click("I accept")
	r.shows("☑ I accept")
	r.click(" Back ") // Backups is in the summary too
	r.stepOf(6, 7)
	// Without the mouse, the keys do it all.
	r.keys("ctrl+t")
	if r.m.mouse {
		t.Fatal("the mouse is still on")
	}
	r.keys("enter")
	r.stepOf(7, 7)
	r.keys("tab", "enter")
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
	want := usualRequest
	want.Loader = "paper"
	if got := s.requests(); !reflect.DeepEqual(got[0], want) {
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
				msg("setup.versions_failed", "Fabric"), msg("fetch.http_status", "https://meta.fabricmc.net/v2/versions/game", "503"),
			}
		}
		return o, nil
	}
	r := newRig(t, s, "en", 80, 24)
	r.stepOf(1, 7)
	r.keys("enter")
	r.shows("✗ The versions of Fabric could not be listed", "503", "Try again")
	r.stepOf(2, 7)
	asked := s.called("options fabric false")
	r.keys("enter")
	r.until("asked again", func() bool { return s.called("options fabric false") > asked && r.m.ob.list() != nil })
	r.shows("Try again")
	r.stepOf(2, 7)
	down.Store(false)
	r.keys("enter")
	r.shows("● 26.3", "Recommended. The latest stable.")
	r.keys("enter")
	r.pastMods()
	if n := s.setupCalls(); n != 0 {
		t.Error("a setup")
	}
}

func TestOnboardingUnstableNeedsConfirm(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.stepOf(1, 7)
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
	r.stepOf(2, 7)
	r.pass(time.Second)
	r.keys("enter")
	r.shows("Use it")
	r.keys("esc")
	r.hides("Use it")
	r.stepOf(2, 7)
	r.pass(time.Second)
	r.keys("enter")
	r.shows("Use it")
	r.keys("right")
	r.pass(time.Second)
	r.keys("enter")
	r.stepOf(3, 7)
	r.pass(time.Second) // the Enter of the pop-up does not go on to the next step
	r.modsKnown()
	r.keys("enter", "enter", "enter", "enter")
	r.stepOf(7, 7)
	r.shows("Fabric 26.4-rc-1, 14 GB of memory · test version")
	r.keys("space", "tab", "enter")
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
	want := usualRequest
	want.Version, want.Unstable = "26.4-rc-1", true
	if got := s.requests(); !reflect.DeepEqual(got[0], want) {
		t.Errorf("%+v", got[0])
	}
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
			r.keys("space", "tab", "enter")
			r.shows("Installing", "✓ Creating a Fabric server for Minecraft 26.3", "✓ Downloading the Fabric launcher",
				"✓ Downloading the Minecraft server", "! the disk is almost full", "◐ Putting the files in place",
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
				r.shows("1 Summ.", "● Running")
				return
			}
			r.shows("✗ Putting the files in place", "✗ The installation has failed", "Port 25565", "Ctrl+C quit")
			r.keys("enter")
			r.stepOf(7, 7)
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
	r.keys("space", "tab", "enter")
	r.shows("◐ Creating a Fabric server")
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
	if again.says("Step 1 of 7") || again.says("There is already a server") {
		t.Errorf("%s", again.text())
	}
	other.change(func() { other.st.Operation, other.st.Setup = nil, "" })
	again.shows("✓ The server is ready", "Go to the Summary")
	again.keys("enter")
	again.shows("1 Summ.")
}

// Nothing panics in a small terminal, and what is not seen cannot be pressed. At 40x10
// all of it is seen.
func TestOnboardingSmallTerminal(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.stepOf(1, 7)
	r.fits(80, 24)
	r.keys("enter")
	r.shows("Recommended. The latest stable.")
	r.fits(80, 24)
	r.keys("enter")
	r.pastMods()
	r.fits(80, 24)
	r.keys("enter")
	r.stepOf(5, 7)
	r.fits(80, 24)
	r.keys("enter")
	r.stepOf(6, 7)
	r.keys("enter")
	r.stepOf(7, 7)
	r.fits(80, 24)
	x, y := r.find("Install")
	r.keys("space", "tab")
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
	r.shows("Step 1 of 7")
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
	r.pastMods()
	r.shows("[●]")
	check()
	r.keys("enter")
	r.stepOf(5, 7)
	check()
	r.keys("enter")
	r.stepOf(6, 7)
	r.keys("enter")
	r.stepOf(7, 7)
	r.shows("[☐ I accept the Minecraft EULA]")
	check()
	r.keys("tab")
	r.shows("[ Install ]")
	check()
	r.keys("tab")
	r.shows("[ Back ]")
	check()
}

func TestOnboardingSpanish(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "es", 80, 24)
	r.shows("mcsctl  Vamos a preparar tu servidor", "Paso 1 de 7", "Tipo de servidor", "¿Qué servidor quieres?",
		"● Fabric", "Recomendado. Para añadir mods y mejorar el rendimiento.", "Para usar plugins. No admite mods de Fabric.",
		"El juego original, sin añadidos.", "No se podrá cambiar después con el mundo ya creado.", "salir sin cambios")
	r.keys("enter")
	r.shows("Paso 2 de 7", "¿Qué versión de Minecraft?", "Recomendada. La última estable.",
		"Los jugadores tienen que usar la misma versión.", "mcsctl nunca la cambiará sin que lo pidas.", "Incluir versiones de prueba")
	r.keys("enter")
	r.shows("Paso 3 de 7", "Mods", "¿Qué mods quieres? Se instalan antes del primer arranque.", "Ninguno por ahora.", "Buscar más…",
		"Después se pueden añadir, quitar, activar o desactivar en la pestaña Mods.")
	r.keys("enter")
	r.shows("Paso 4 de 7", "¿Cuánta memoria puede usar el servidor?", "Tu máquina tiene 16 GB. Dejamos 2 GB para el sistema.")
	r.keys("enter")
	r.shows("Paso 5 de 7", "¿Quién puede entrar?", "Solo quien yo invite", "(whitelist)", "Cualquiera que tenga la dirección",
		"Tu nombre en Minecraft, para ser administrador", "Modo extremo (hardcore)", "Quien esté en el grupo minecraft controla el servidor entero.")
	r.keys("enter")
	r.shows("Paso 6 de 7", "¿Cada cuánto se copia el mundo?", "Hacer un backup cada", "‹ 24 h ›", "Temporales guardados", "‹ 3 ›")
	r.keys("enter")
	r.shows("Paso 7 de 7", "Esto es lo que vamos a hacer:", "Fabric 26.3, 14 GB de memoria", "Acepto la EULA de Minecraft",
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
	r.shows("Folder in use", "/var/lib/mcsctl/minecraft has files that mcsctl did not install:", "server.jar, world and 3 more",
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
	r.shows("Step 1 of 7")

	s = newSetupService()
	s.st = newService().st // it runs without its settings
	s.st.Setup = api.SetupRecover
	s.options = func(loader string, unstable bool) (api.SetupOptions, error) {
		o := usualOptions(loader, unstable)
		o.State, o.Found = api.SetupRecover, &api.Found{Loader: "fabric", GameVersion: "26.3", World: "mundo"}
		return o, nil
	}
	r = newRig(t, s, "en", 80, 24)
	r.stepOf(1, 2)
	r.shows("How much memory")
	r.keys("left", "enter")
	r.stepOf(2, 2)
	r.shows("Fabric 26.3, world mundo: it stays as it is", "13 GB", "This server has no settings", "mcsctl setup --recover", "Recover")
	if r.says("EULA") {
		t.Errorf("an EULA to recover:\n%s", r.text())
	}
	r.keys("enter") // nothing to mark: the focus is on Recover
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
	if got := s.requests(); !reflect.DeepEqual(got[0], api.SetupRequest{Recover: true, Memory: "13G"}) {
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
	r.shows("An installation was interrupted", "left some of its files in /var/lib/mcsctl/minecraft", "and nothing else", "Start again")
	if r.says("did not install") {
		t.Errorf("%s", r.text())
	}
	r.keys("enter")
	r.pass(time.Second) // the Enter that started again was held
	r.toSummary()
	r.shows("First it removes what the interrupted installation left, and nothing else.")
	r.keys("space", "tab", "enter")
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
}

// With a server, the onboarding says so and leads to the summary.
func TestOnboardingWithAServer(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.shows("1 Summ.", "● Running")
	if r.m.screen != summary {
		t.Fatal("not in the summary")
	}
	s = newService()
	r = newRigWith(t, s, "en", 80, 24, Options{Setup: true})
	r.shows("There is already a server: Fabric 26.3.", "Go to the Summary")
	r.keys("enter")
	r.shows("1 Summ.", "● Running")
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
		r.keys("tab")
		sees("Back", "Enter back")
		r.keys("shift+tab", "shift+tab") // from the buttons, back to the step
		sees("☐ I", "Space mark")
		r.keys("esc", "esc") // two steps before
		if r.m.ob.step != 4 {
			t.Fatalf("%dx%d: on step %d", w, h, r.m.ob.step+1)
		}
		r.keys("down", "down", "down") // one more would scroll past it, to what is below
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
		"en": {"Step 7 of 7", "Enter install", "Ctrl+C quit"},
		"es": {"Paso 7 de 7", "Enter instalar", "Ctrl+C salir"},
	} {
		s := newSetupService()
		r := newRig(t, s, lang, 40, 10)
		for step := 1; step <= 6; step++ {
			r.shows(stepText(lang, step))
			r.fits(40, 10)
			r.pass(time.Second)
			r.onward(step)
		}
		r.shows(want[0])
		r.keys("enter", "tab") // Enter marks the EULA, and Tab goes to Install
		r.shows(want[1:]...)
		r.fits(40, 10)
		r.pass(time.Second)
		r.keys("enter")
		r.until("the setup", func() bool { return s.setupCalls() == 1 })
		if got := s.requests(); !reflect.DeepEqual(got[0], usualRequest) {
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
	r.keys("esc", "esc")
	r.stepOf(5, 7)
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

// Where something takes the focus, PgUp and PgDn move it a page, as in the settings: the
// step scrolls to it, and never away from it. Nothing is chosen on the way.
func TestPageMovesTheFocus(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 40, 10)
	r.stepOf(1, 7)
	r.keys("enter")
	r.stepOf(2, 7)
	choice := r.m.ob.choice
	for range 2 { // three fields down, of two a page
		r.keys("pgdown")
	}
	if f := r.m.ob.focused(r.m); f.kind != fieldTests || r.m.ob.hidden || r.m.ob.free {
		t.Errorf("on %+v, hidden %v", f, r.m.ob.hidden)
	}
	r.shows("Include test versions")
	for range 2 {
		r.keys("pgup")
	}
	if f := r.m.ob.focused(r.m); f.kind != fieldList || f.option != 0 || r.m.ob.choice != choice || r.m.ob.free {
		t.Errorf("on %+v, choice %d", f, r.m.ob.choice)
	}
	r.shows("26.3")
}

// On the box of the test versions, Tab and Enter go on with the version chosen.
func TestOnWithTheChosenVersion(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		for _, size := range [][2]int{{80, 24}, {40, 10}} {
			s := newSetupService()
			r := newRig(t, s, lang, size[0], size[1])
			at := func(n int) {
				t.Helper()
				r.until(fmt.Sprint("step ", n), func() bool { return r.m.ob != nil && r.m.ob.base != nil && r.m.ob.step == n-1 })
			}
			at(1)
			r.keys("enter")
			at(2)
			r.keys("down", "enter") // 26.2
			at(2)                   // it is chosen: Enter goes on only once the plan is known
			r.until("the plan", func() bool { return r.m.ob.planning == nil })
			at(3)
			r.keys("esc")
			at(2)
			r.keys("down", "down") // the box, under 26.1
			rows := strings.Split(r.text(), "\n")
			bar := strings.Join(strings.Fields(rows[len(rows)-1]), " ")
			if way := map[string]string{"en": "Tab", "es": "Tab"}[lang]; !strings.Contains(bar, way+" ") || !strings.Contains(bar, map[string]string{"en": "Next", "es": "Seguir"}[lang]) {
				t.Errorf("%s %v: no way on in %q", lang, size, bar)
			}
			r.keys("tab")
			r.pass(time.Second)
			r.keys("enter")
			at(3)
			if v := r.m.ob.version(); v != "26.2" {
				t.Errorf("%s %v: it went on with %q", lang, size, v)
			}
		}
	}
}

// Once it is installed, how it ended is seen at any size, with the button that Enter
// presses: a click does the same.
func TestInstalledAt40x10(t *testing.T) {
	t.Parallel()
	for _, click := range []bool{false, true} {
		s := newSetupService()
		r := newRig(t, s, "en", 40, 10)
		for step := 1; step <= 6; step++ {
			r.shows(stepText("en", step))
			r.pass(time.Second)
			r.onward(step)
		}
		r.shows(stepText("en", 7))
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

// The two rows of buttons go the same way: Tab enters on the first, the one that goes on,
// and goes to the next; Shift+Tab goes back the same way, to where the focus came from.
func TestButtonRowsGoTheSameWay(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.toSummary()
	r.keys("tab")
	if f := r.m.ob.focused(r.m); f.kind != fieldInstall {
		t.Errorf("Tab enters on %v", f.kind)
	}
	r.keys("tab", "tab")
	if f := r.m.ob.focused(r.m); f.kind != fieldBack {
		t.Errorf("Tab goes on to %v", f.kind)
	}
	r.keys("shift+tab")
	if f := r.m.ob.focused(r.m); f.kind != fieldInstall {
		t.Errorf("Shift+Tab goes back to %v", f.kind)
	}
	r.keys("shift+tab")
	if f := r.m.ob.focused(r.m); f.kind != fieldEULA {
		t.Errorf("Shift+Tab leaves for %v", f.kind)
	}

	st := inSettings(t, newService(), "en", 80, 24)
	st.toSetting("difficulty")
	st.keys("right", "tab")
	if b := st.m.settings.button; b != saveButton {
		t.Errorf("Tab enters on %d", b)
	}
	st.keys("tab", "tab")
	if b := st.m.settings.button; b != discardButton {
		t.Errorf("Tab goes on to %d", b)
	}
	st.keys("shift+tab")
	if b := st.m.settings.button; b != saveButton {
		t.Errorf("Shift+Tab goes back to %d", b)
	}
	st.keys("shift+tab")
	if b := st.m.settings.button; b != noButton || st.m.settings.focus != "difficulty" {
		t.Errorf("Shift+Tab leaves for %d %s", b, st.m.settings.focus)
	}
}

// While the versions are read, the box below them has the focus for now; once they come
// the focus is on the version chosen, not left on the box.
func TestFocusWaitsForTheList(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	hold := make(chan struct{})
	s.options = func(loader string, unstable bool) (api.SetupOptions, error) {
		if loader == "paper" {
			select {
			case <-hold:
			case <-t.Context().Done():
			}
		}
		return usualOptions(loader, unstable), nil
	}
	r := newRig(t, s, "en", 80, 24)
	r.stepOf(1, 7)
	r.keys("down", "enter") // Paper, whose versions are not known yet
	r.stepOf(2, 7)
	if r.m.ob.list() != nil {
		t.Fatal("the versions are there already")
	}
	if f := r.m.ob.focused(r.m); f.kind != fieldTests {
		t.Errorf("while it reads, on %v", f.kind)
	}
	close(hold)
	r.until("the versions", func() bool { return r.m.ob.list() != nil })
	if f := r.m.ob.focused(r.m); f.kind != fieldList || f.option != r.m.ob.choice {
		t.Errorf("on %+v, the choice is %d", f, r.m.ob.choice)
	}
}

// Past the first or the last that takes the focus, ↑↓ and PgUp/PgDn scroll the rest of
// the text: at 40x10 the plan above the EULA can be read again before Install. Any other
// key first brings back the focus, if it was not seen.
func TestScrollPastTheFocus(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"up", "pgup"} {
		s := newSetupService()
		r := newRig(t, s, "en", 80, 24)
		r.toSummary()
		r.send(tea.WindowSizeMsg{Width: 40, Height: 10})
		r.hides("Server")
		for range 10 {
			r.keys(key)
		}
		r.shows("This is what we are going to do", "Server")
		if !r.m.ob.hidden {
			t.Errorf("%s: the EULA is still seen\n%s", key, r.text())
		}
		r.keys("space") // only brings the focus back
		if r.text(); r.m.ob.eula || r.m.ob.hidden {
			t.Errorf("%s: marked %v, hidden %v", key, r.m.ob.eula, r.m.ob.hidden)
		}
		r.shows("☐ I accept")
		for range 10 {
			r.keys(map[string]string{"up": "down", "pgup": "pgdown"}[key])
		}
		r.shows("Nothing has been downloaded")
		for range 10 {
			r.keys(map[string]string{"up": "up", "pgup": "pgup"}[key])
		}
		r.shows("Server")
		for range 20 {
			r.keys(map[string]string{"up": "down", "pgup": "pgdown"}[key])
		}
		r.shows("Nothing has been downloaded")
		r.keys("space", "space") // the first brings the focus back, if it is not seen
		if !r.m.ob.eula {
			t.Errorf("%s: not marked after the focus came back", key)
		}
	}
}

// The interrupted view at 40x10: its first lines are read with ↑, as its button is the
// first and the last that takes the focus, and Enter on it brings it back first.
func TestInterruptedScrolls(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.st.Setup = api.SetupInterrupted
	r := newRig(t, s, "en", 40, 10)
	r.shows("Start again")
	r.hides("/var/lib/mcsctl/minecraft")
	for range 10 {
		r.keys("up")
	}
	r.shows("/var/lib/mcsctl/minecraft")
	r.keys("enter") // only brings back the button
	r.shows("Start again")
	if r.m.popup != nil || r.m.ob.again || r.m.ob.free {
		t.Errorf("Enter acted on a button not seen")
	}
}

// While the text is scrolled away from the focus the bar says how it scrolls, and names
// neither Esc nor ↑↓ move, which only bring the focus back then.
func TestBarWhileScrolledAway(t *testing.T) {
	t.Parallel()
	bar := func(r *rig) string {
		rows := strings.Split(r.plain(), "\n")
		return strings.Join(strings.Fields(rows[len(rows)-1]), " ")
	}
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.toSummary()
	r.send(tea.WindowSizeMsg{Width: 40, Height: 10})
	for range 10 {
		r.keys("up")
	}
	if got := bar(r); !strings.Contains(got, "scroll") || strings.Contains(got, "Esc") || strings.Contains(got, "move") {
		t.Errorf("step 7: %q", got)
	}
	r.keys("esc") // only brings the focus back
	if r.m.ob.step != 6 {
		t.Errorf("Esc went to step %d", r.m.ob.step+1)
	}

	r = newRig(t, newSetupService(), "en", 40, 10)
	r.stepOf(1, 7)
	for range 10 {
		r.keys("down")
	}
	if got := bar(r); strings.Contains(got, "move") || !strings.Contains(got, "scroll") {
		t.Errorf("step 1: %q", got)
	}
}

// On the last step Tab goes first to Install. On Back, Enter is "back" and Esc the step
// before: the bar never says "volver" twice.
func TestBackSaysItOnce(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "es", 80, 24)
	for n := range 6 {
		r.until(fmt.Sprint("step ", n+1), func() bool {
			return r.m.ob != nil && r.m.ob.base != nil && r.m.ob.step == n && r.m.ob.list() != nil && r.m.ob.planning == nil
		})
		r.onward(n + 1)
	}
	r.until("step 7", func() bool { return r.m.ob.step == 6 })
	r.keys("tab")
	r.shows("Enter instalar", "Esc paso anterior")
	r.keys("tab")
	r.shows("Enter atrás", "Esc paso anterior")
	r.hides("volver")
	r.keys("esc") // from the buttons too, the step before
	if r.m.ob.step != 5 {
		t.Errorf("on step %d", r.m.ob.step+1)
	}
}

// The name of the administrator takes what is typed; Esc first undoes it, and then goes
// to the step before. ↑↓, Tab and Shift+Tab leave it.
func TestNameNeverTraps(t *testing.T) {
	t.Parallel()
	r := newRig(t, newSetupService(), "en", 80, 24)
	r.toSummary()
	r.keys("esc", "esc", "down", "down")
	r.types("steve")
	r.keys("home", "x")
	if v := r.m.ob.admin.Value(); v != "xsteve" {
		t.Errorf("Home is not the start of the name: %q", v)
	}
	for _, key := range []string{"down", "up", "tab"} {
		r.keys(key)
		if f := r.m.ob.focused(r.m); f.kind == fieldAdmin {
			t.Errorf("%s stays in the name", key)
		}
		if key == "tab" {
			r.keys("shift+tab") // back from the buttons
		}
		r.keys("up", "up", "up", "up") // up to the first field
		r.keys("down", "down")         // the name again
		if f := r.m.ob.focused(r.m); f.kind != fieldAdmin {
			t.Fatalf("after %s, not back in the name: %+v", key, f)
		}
	}
	// Nothing comes before the step: Shift+Tab does nothing, and is not written.
	r.keys("shift+tab")
	if f := r.m.ob.focused(r.m); f.kind != fieldAdmin || r.m.ob.admin.Value() != "xsteve" {
		t.Errorf("Shift+Tab: on %+v, %q", f, r.m.ob.admin.Value())
	}
	r.keys("esc")
	if r.m.ob.admin.Value() != "" || r.m.ob.step != 4 {
		t.Errorf("Esc: %q, step %d", r.m.ob.admin.Value(), r.m.ob.step+1)
	}
	r.keys("esc")
	if r.m.ob.step != 3 {
		t.Errorf("the second Esc: step %d", r.m.ob.step+1)
	}
}

// What the service says to install Java is shown without what would control the
// terminal: an APC goes through the renderer as it is.
func TestJavaHintCannotControlTheTerminal(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.plan = func(loader, version string, unstable bool) (api.SetupPlan, error) {
		return api.SetupPlan{Loader: loader, Version: version, JavaMajor: 25, JavaHint: "sudo apt install \x1b_evil\x1b\\openjdk-25-jre-headless"}, nil
	}
	r := newRig(t, s, "en", 100, 30)
	r.stepOf(1, 7)
	r.keys("enter", "enter")
	r.pastMods()
	r.keys("enter")
	r.stepOf(5, 7)
	r.keys("enter")
	r.stepOf(6, 7)
	r.keys("enter")
	r.stepOf(7, 7)
	r.shows("install it with: sudo apt install openjdk-25-jre-headless")
	if strings.Contains(r.raw(), "\x1b_") {
		t.Errorf("an APC reaches the terminal: %q", r.raw())
	}
}

// toBackups goes through the steps before the one of the backups.
func (r *rig) toBackups() {
	r.t.Helper()
	r.until("the settings", func() bool { return r.m.ob != nil && r.m.ob.memNow != "" })
	for step := 1; step <= 5; step++ {
		r.stepOf(step, 7)
		r.pass(time.Second)
		r.onward(step)
	}
	r.stepOf(6, 7)
}

func TestOnboardingBackupsStep(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{80, 24}, {40, 10}} {
		w, h := size[0], size[1]
		s := newSetupService()
		r := newRig(t, s, "en", w, h)
		r.toBackups()
		r.shows("Make a backup every", "‹ 24 h ›")
		r.fits(w, h)
		r.keys("right")
		r.shows("‹ 2 d ›")
		r.keys("left", "left")
		r.shows("‹ 12 h ›")
		r.keys("left", "left", "left") // not past the first
		r.shows("‹ 6 h ›")
		r.keys("down")
		r.shows("Temporary kept", "‹ 3 ›")
		r.keys("left", "left", "left") // not below 1
		r.shows("‹ 1 ›")
		r.keys("up", "right", "right", "right", "right") // 2 d, then never
		r.shows("‹ Never ›", "Temporary kept", "‹ 1 ›")  // those of before a change count too
		r.fits(w, h)
		r.keys("enter")
		r.stepOf(7, 7)
		r.shows("temporary kept")
		if w == 80 { // in less it is cut into rows
			r.shows("Only when you ask, 1 temporary kept")
		}
		r.keys("esc", "esc")
		r.shows("Who can join?")
		r.keys("enter", "enter")
		r.stepOf(7, 7)
		r.keys("space", "tab")
		r.pass(time.Second)
		r.keys("enter")
		r.until("the setup", func() bool { return s.setupCalls() == 1 })
		want := usualRequest
		want.BackupsEvery, want.BackupsKeep = "0s", new(1)
		if got := s.requests(); !reflect.DeepEqual(got[0], want) {
			t.Errorf("%dx%d: %+v", w, h, got[0])
		}
	}
}

func TestOnboardingBackupsChoices(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	r := newRig(t, s, "en", 80, 24)
	r.toBackups()
	r.keys("left", "down", "right", "right", "right", "right") // 12 h, and 7
	r.keys("enter")
	r.shows("Backups", "Every 12 h, 7 kept")
	r.keys("space", "tab")
	r.pass(time.Second)
	r.keys("enter")
	r.until("the setup", func() bool { return s.setupCalls() == 1 })
	got := s.requests()[0]
	if got.BackupsEvery != "12h" || got.BackupsKeep == nil || *got.BackupsKeep != 7 {
		t.Errorf("%+v", got)
	}
}

// The steps of memory and backups begin with what config.toml has, and what is not
// changed is not asked.
func TestOnboardingStartsFromTheConfig(t *testing.T) {
	t.Parallel()
	for _, change := range []bool{false, true} {
		s := newSetupService()
		s.settings(func(f *settingsFake) {
			f.item("server.memory").Value, f.item("backups.every").Value, f.item("backups.keep").Value = "6G", "12h", "7"
		})
		r := newRig(t, s, "en", 80, 24)
		r.until("the settings", func() bool { return r.m.ob != nil && r.m.ob.memNow == "6G" })
		r.stepOf(1, 7)
		r.keys("enter")
		r.keys("enter")
		r.pastMods()
		r.shows("6 GB")
		r.keys("enter", "enter")
		r.stepOf(6, 7)
		r.shows("‹ 12 h ›", "‹ 7 ›")
		if change {
			r.keys("right")
			r.shows("‹ 24 h ›")
		}
		r.keys("enter")
		r.shows("6 GB")
		r.keys("space", "tab")
		r.pass(time.Second)
		r.keys("enter")
		r.until("the setup", func() bool { return s.setupCalls() == 1 })
		want := api.SetupRequest{Loader: "fabric", Version: "26.3", AcceptEULA: true}
		if change {
			want.BackupsEvery = "24h"
		}
		if got := s.requests(); !reflect.DeepEqual(got[0], want) {
			t.Errorf("changed %v: %+v", change, got[0])
		}
	}
}

// A time that config.toml has and the arrows do not go through is one of the choices.
func TestOnboardingKeepsAnOddConfig(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.settings(func(f *settingsFake) {
		f.item("backups.every").Value, f.item("backups.keep").Value = "5h", "50"
	})
	r := newRig(t, s, "en", 80, 24)
	r.until("the settings", func() bool { return r.m.ob != nil && r.m.ob.backups.everyNow == 5*time.Hour })
	r.toBackups()
	r.shows("‹ 5 h ›", "‹ 50 ›")
	r.keys("right")
	r.shows("‹ 6 h ›")
	r.keys("left", "left")
	r.shows("‹ 5 h ›")
	r.keys("down", "right")
	r.shows("‹ 50 ›")
}

func TestSetupReadEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := &setupRun{news: make(chan setupMsg)}
	done := make(chan tea.Msg, 1)
	go func() { done <- r.read(ctx)() }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("read outlives its context")
	}
}

// suggested are Lithium and FerriteCore for Fabric, with a version for game; nothing for Paper.
func suggested(loader, game string) (api.SetupMods, error) {
	if loader != "fabric" {
		return api.SetupMods{}, nil
	}
	return api.SetupMods{Offered: []api.SetupMod{
		{ModHit: api.ModHit{Project: "gvQqBUqZ", Slug: "lithium", Title: "Lithium", Author: "CaffeineMC"}, Version: api.ModVersion{ID: "l-" + game, Number: "0.21.2"}, Ticked: true},
		{ModHit: api.ModHit{Project: "uXXizFIs", Slug: "ferrite-core", Title: "FerriteCore", Author: "malte0811"}, Version: api.ModVersion{ID: "f-" + game, Number: "8.0.0"}, Ticked: true},
	}}, nil
}

// pastMods goes on from the Mods step to the memory, once what it suggests is known.
func (r *rig) pastMods() {
	r.t.Helper()
	r.stepOf(3, 7)
	r.modsKnown()
	r.keys("enter")
	r.stepOf(4, 7)
}

// modsKnown waits for what the Mods step suggests, or for why it cannot be known.
func (r *rig) modsKnown() {
	r.t.Helper()
	r.until("the suggested mods", func() bool { return r.m.ob != nil && !r.m.ob.modsAsking })
}

// onward goes on from step with Enter: from the Mods step once its mods are known.
func (r *rig) onward(step int) {
	r.t.Helper()
	if step == 3 {
		r.modsKnown()
	}
	r.keys("enter")
}

// toMods chooses the loader in the place at of the first step and the newest version.
func (r *rig) toMods(at int) {
	r.t.Helper()
	r.stepOf(1, 7)
	for range at {
		r.keys("down")
	}
	r.keys("enter")
	r.stepOf(2, 7)
	r.shows("Recommended. The latest stable.")
	r.keys("enter")
	r.stepOf(3, 7)
}

// Fabric suggests Lithium and FerriteCore ticked; what is unticked is not installed, and
// another version asks again.
func TestOnboardingModsFabric(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.suggest = suggested
	r := newRig(t, s, "en", 80, 24)
	r.toMods(0)
	r.shows("Mods", "☑ Lithium", "0.21.2", "☑ FerriteCore", "8.0.0", "Search for more…")
	if n := s.called("setup mods fabric 26.3 false"); n != 1 {
		t.Fatalf("asked %d times: %v", n, s.all())
	}
	r.keys("shift+tab")
	if f := r.m.ob.focused(r.m); f.kind != fieldMod || f.option != 0 {
		t.Fatalf("Shift+Tab goes to %+v", f)
	}
	r.keys("down", "space")
	r.shows("☐ FerriteCore")
	r.keys("tab", "enter")
	r.stepOf(4, 7)
	r.keys("enter", "enter", "enter")
	r.stepOf(7, 7)
	r.shows("Lithium 0.21.2")
	if r.says("FerriteCore") {
		t.Errorf("an unticked mod in the summary\n%s", r.text())
	}
	if got := r.m.ob.request(r.m).Mods; !reflect.DeepEqual(got, []api.ModPick{{Project: "gvQqBUqZ", Version: "l-26.3"}}) {
		t.Errorf("%+v", got)
	}
	for range 5 {
		r.keys("esc")
	}
	r.stepOf(2, 7)
	r.keys("down", "enter")
	r.stepOf(3, 7)
	r.shows("☑ FerriteCore")
	if n := s.called("setup mods fabric 26.2 false"); n != 1 {
		t.Fatalf("asked %d times for 26.2: %v", n, s.all())
	}
	r.until("both for 26.2", func() bool {
		got := r.m.ob.request(r.m).Mods
		return len(got) == 2 && got[0].Version == "l-26.2" && got[1].Version == "f-26.2"
	})
}

// Paper begins with no plugin, and offers the search.
func TestOnboardingModsPaper(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.suggest = suggested
	r := newRig(t, s, "en", 80, 24)
	r.toMods(1)
	r.shows("Plugins", "None for now.", "Search for more…")
	if f := r.m.ob.focused(r.m); f.kind != fieldInstall {
		t.Errorf("the focus is on %v", f.kind)
	}
	r.keys("shift+tab")
	if f := r.m.ob.focused(r.m); f.kind != fieldSearch {
		t.Errorf("Shift+Tab goes to %v", f.kind)
	}
	if got := r.m.ob.request(r.m).Mods; len(got) != 0 {
		t.Errorf("%+v", got)
	}
}

func TestOnboardingNoModsStepVanilla(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.suggest = suggested
	r := newRig(t, s, "en", 80, 24)
	r.stepOf(1, 7)
	r.keys("down", "down", "enter")
	r.stepOf(2, 6)
	r.shows("Recommended. The latest stable.")
	r.keys("enter")
	r.stepOf(3, 6)
	r.shows("How much memory")
	for _, c := range s.all() {
		if strings.HasPrefix(c, "setup mods") {
			t.Errorf("%q with Vanilla", c)
		}
	}
}

// «Search for more…» searches for the loader and game chosen, and a version added from a
// card is in the list, ticked.
func TestOnboardingSearchAdds(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.suggest = suggested
	f := s.catalogOf()
	f.search = func(q api.ModQuery) api.ModResults {
		return api.ModResults{Total: 1, Hits: []api.ModHit{sodium().ModHit}}
	}
	f.cards[sodium().Project] = sodium()
	r := newRig(t, s, "en", 80, 24)
	r.toMods(0)
	r.shows("☑ FerriteCore")
	r.click("Search for more…")
	r.until("the search", func() bool { _, ok := r.m.popup.dialog.(*modSearch); return r.m.popup != nil && ok })
	r.searchFor("sodium")
	if got := s.searches(); len(got) != 1 || got[0].Loader != "fabric" || got[0].Game != "26.3" {
		t.Fatalf("searches %+v", got)
	}
	r.openCard()
	r.shows("0.6.13")
	if r.says("0.7.0-beta.1") {
		t.Fatalf("a beta with the selector off\n%s", r.text())
	}
	r.keys("enter")
	r.until("back in the search", func() bool { _, ok := r.m.popup.dialog.(*modSearch); return r.m.popup != nil && ok })
	r.shows("✓ marked")
	r.keys("esc")
	r.until("closed", func() bool { return r.m.popup == nil })
	r.shows("☑ Sodium", "0.6.13")
	want := []api.ModPick{{Project: "gvQqBUqZ", Version: "l-26.3"}, {Project: "uXXizFIs", Version: "f-26.3"}, {Project: "AANobbMI", Version: "s3"}}
	if got := r.m.ob.request(r.m).Mods; !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}

// Without Modrinth the step says so, and goes on without mods.
func TestOnboardingModsOffline(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.suggest = func(string, string) (api.SetupMods, error) {
		return api.SetupMods{}, &api.Error{Msgs: []i18n.Message{msg("mods.modrinth_down")}}
	}
	r := newRig(t, s, "es", 80, 24)
	r.shows("Paso 1 de 7")
	r.keys("enter")
	r.shows("Paso 2 de 7", "Recomendada. La última estable.")
	r.keys("enter")
	r.shows("Paso 3 de 7", "No se puede mirar Modrinth ahora; puedes seguir sin mods y añadirlos luego", "Buscar más…")
	r.keys("enter")
	r.shows("Paso 4 de 7")
	if got := r.m.ob.request(r.m).Mods; len(got) != 0 {
		t.Errorf("%+v", got)
	}
}

// The step fits, with long titles and some suggested mods that have no version, and the
// focus is seen on each of its rows.
func TestOnboardingModsAt80x24(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{80, 24}, {60, 16}, {40, 10}} {
		w, h := size[0], size[1]
		for _, lang := range []string{"es", "en"} {
			s := newSetupService()
			s.suggest = func(loader, game string) (api.SetupMods, error) {
				o, _ := suggested(loader, game)
				for i := range o.Offered {
					o.Offered[i].Title = strings.Repeat("ñ", 64)
					o.Offered[i].Version.Number = strings.Repeat("9", 64)
				}
				o.Offered[1].Title = strings.Repeat("模組", 32) // two columns each
				o.Missing = []string{strings.Repeat("m", 64), "Other"}
				return o, nil
			}
			r := newRig(t, s, lang, 80, 24)
			r.until("the loaders", func() bool { return r.m.ob != nil && r.m.ob.base != nil })
			r.keys("enter")
			r.until("the versions", func() bool { return r.m.ob.list() != nil })
			r.keys("enter")
			r.until("the mods", func() bool { return len(r.m.ob.mods) == 2 })
			if !r.says("Other") {
				t.Errorf("%s: the missing ones are not named\n%s", lang, r.text())
			}
			r.send(tea.WindowSizeMsg{Width: w, Height: h})
			r.focusSeen(w, h, "")
			r.keys("shift+tab")
			r.focusSeen(w, h, "ññ")
			r.keys("down")
			r.focusSeen(w, h, "模組")
			r.keys("down")
			r.focusSeen(w, h, "…")
		}
	}
}

// Enter through the step keeps what is suggested and goes on, as on the other steps.
func TestOnboardingModsEnterKeeps(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.suggest = suggested
	r := newRig(t, s, "en", 80, 24)
	r.toMods(0)
	r.shows("☑ FerriteCore")
	if f := r.m.ob.focused(r.m); f.kind != fieldInstall {
		t.Fatalf("it arrives on %+v", f)
	}
	r.keys("enter")
	r.stepOf(4, 7)
	r.keys("enter", "enter", "enter")
	r.stepOf(7, 7)
	r.shows("Lithium 0.21.2, FerriteCore 8.0.0")
	want := []api.ModPick{{Project: "gvQqBUqZ", Version: "l-26.3"}, {Project: "uXXizFIs", Version: "f-26.3"}}
	if got := r.m.ob.request(r.m).Mods; !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}

// Next waits for what the step suggests: what the summary says is what is installed.
func TestOnboardingModsWaitForTheAnswer(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	answer := make(chan struct{})
	s.suggest = func(loader, game string) (api.SetupMods, error) {
		<-answer
		return suggested(loader, game)
	}
	r := newRig(t, s, "en", 80, 24)
	r.toMods(0)
	r.shows("Asking Modrinth…")
	r.pass(time.Second)
	r.keys("enter")
	r.stepOf(3, 7)
	close(answer)
	r.shows("☑ FerriteCore")
	r.keys("enter")
	r.stepOf(4, 7)
}

// What is unticked stays so when the step is seen again for the same game.
func TestOnboardingModsUntickKept(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.suggest = suggested
	r := newRig(t, s, "en", 80, 24)
	r.toMods(0)
	r.shows("☑ FerriteCore")
	r.keys("shift+tab", "down", "space")
	r.shows("☐ FerriteCore")
	r.keys("tab", "enter")
	r.stepOf(4, 7)
	r.keys("esc")
	r.stepOf(3, 7)
	r.shows("☐ FerriteCore", "☑ Lithium")
	if n := s.called("setup mods fabric 26.3 false"); n != 1 {
		t.Errorf("asked %d times", n)
	}
	if got := r.m.ob.request(r.m).Mods; len(got) != 1 || got[0].Project != "gvQqBUqZ" {
		t.Errorf("%+v", got)
	}
}

// With «Also beta» on in the card, a beta is added ticked, with its id.
func TestOnboardingSearchAddsBeta(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	f := s.catalogOf()
	f.search = func(q api.ModQuery) api.ModResults {
		return api.ModResults{Total: 1, Hits: []api.ModHit{sodium().ModHit}}
	}
	f.cards[sodium().Project] = sodium()
	r := newRig(t, s, "en", 80, 24)
	r.toMods(1)
	r.shows("None for now.")
	r.keys("shift+tab", "enter")
	r.until("the search", func() bool { _, ok := r.m.popup.dialog.(*modSearch); return r.m.popup != nil && ok })
	r.searchFor("sodium")
	r.openCard()
	r.keys("b")
	r.shows("0.7.0-beta.1")
	r.keys("up") // the focus stays on the version it had: the beta is above it
	r.pass(time.Second)
	r.keys("enter")
	r.until("back in the search", func() bool { _, ok := r.m.popup.dialog.(*modSearch); return r.m.popup != nil && ok })
	r.keys("esc")
	r.until("closed", func() bool { return r.m.popup == nil })
	r.shows("☑ Sodium", "0.7.0-beta.1 (beta)")
	if got := r.m.ob.request(r.m).Mods; !reflect.DeepEqual(got, []api.ModPick{{Project: "AANobbMI", Version: "s4"}}) {
		t.Errorf("%+v", got)
	}
}

// An installation during which somebody forced a stop does not say that the server is ready.
func TestSetupThatStaysStopped(t *testing.T) {
	t.Parallel()
	s := newSetupService()
	s.progress = []api.Progress{{Step: msg("loader.step.install")}, {Warning: msg("daemon.stays_forced")}}
	r := newRig(t, s, "en", 80, 24)
	r.toSummary()
	r.keys("space", "tab", "enter")
	r.shows("✓ The server is installed", "! Minecraft stays stopped, because it was forced to stop")
	if strings.Contains(r.text(), "is ready") {
		t.Error(r.text())
	}
}
