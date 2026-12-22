// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	catalog "github.com/Canario0/minecraft-server/internal/settings"
	"github.com/Canario0/minecraft-server/internal/state"
)

// commented is a config.toml written by a person.
const commented = `# My server.

[ui]
mouse = false # the terminal is better without it
language = "en"

[server]
# Plenty.
memory = "1G"
stop_timeout = "1m" # be patient
`

func (r *running) settings() api.Settings {
	r.t.Helper()
	s, err := r.Settings(r.t.Context())
	must(r.t, err)
	return s
}

// set changes a setting from the revisions that there are now.
func (r *running) set(key, value string) error {
	r.t.Helper()
	s := r.settings()
	rev := s.Properties
	if strings.Contains(key, ".") {
		rev = s.Config
	}
	return r.SetSetting(r.t.Context(), api.SettingChange{Key: key, Value: value, Revision: rev})
}

func values(s api.Settings) map[string]string {
	all := map[string]string{}
	for _, it := range s.Items {
		all[it.Key] = it.Value
	}
	return all
}

func pending(s api.Settings) []string {
	var keys []string
	for _, it := range s.Items {
		if it.Pending {
			keys = append(keys, it.Key)
		}
	}
	return keys
}

func (m *machine) properties() string {
	m.t.Helper()
	data, err := os.ReadFile(filepath.Join(m.p.ServerDir, "server.properties"))
	must(m.t, err)
	return string(data)
}

func (m *machine) appendProperties(text string) {
	m.t.Helper()
	f, err := os.OpenFile(filepath.Join(m.p.ServerDir, "server.properties"), os.O_APPEND|os.O_WRONLY, 0)
	must(m.t, err)
	defer f.Close()
	_, err = f.WriteString(text)
	must(m.t, err)
}

func wantCode(t *testing.T, err error, code int, key string) {
	t.Helper()
	var e *api.Error
	if !errors.As(err, &e) || e.Code != code || e.Msgs[0].Key != key {
		t.Errorf("got %v, want %d %s", err, code, key)
	}
}

func TestSettingsAPI(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	m.appendProperties("max-players=20\nmotd=Caf\\u00E9\n")
	m.writeConfig(commented)
	r := m.boot()

	s := r.settings()
	if s.Config == "" || s.Properties == "" {
		t.Errorf("revisions %+v", s)
	}
	for k, v := range map[string]string{
		"server.memory": "1G", "server.stop_timeout": "1m", "server.warn_players": "10s", "ui.language": "en", "ui.mouse": "false",
		"max-players": "20", "motd": "Café", "white-list": "true",
	} {
		if got := values(s)[k]; got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if len(s.Items) != len(catalog.Catalog)+1 || // and backups.dir
		s.Items[0].Key != "server.memory" || pending(s) != nil {
		t.Errorf("%+v", s.Items)
	}

	before := m.properties()
	must(t, r.set("max-players", "10"))
	if got, want := m.properties(), strings.Replace(before, "max-players=20", "max-players=10", 1); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if e := m.state().Get().History[0]; e.User != me(t) || e.Action != "setting" || e.Detail != "max-players=10" {
		t.Errorf("history %+v", e)
	}
	if got := values(r.settings())["max-players"]; got != "10" {
		t.Errorf("max-players = %q", got)
	}

	// The settings of mcsctl keep the comments and the order of their file.
	must(t, r.set("server.stop_timeout", "90s"))
	want := strings.Replace(commented, `stop_timeout = "1m"`, `stop_timeout = "90s"`, 1)
	if got, _ := os.ReadFile(m.p.Config); string(got) != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}

	// Somebody else has changed the file since it was read.
	old := r.settings()
	m.appendProperties("# edited\n")
	m.writeConfig(want + "# edited\n")
	beforeProps, beforeConfig := m.properties(), want+"# edited\n"
	for key, rev := range map[string]string{"motd": old.Properties, "server.memory": old.Config} {
		err := r.SetSetting(t.Context(), api.SettingChange{Key: key, Value: "2G", Revision: rev})
		if err != api.ErrSettingsChanged {
			t.Errorf("%s: %v", key, err)
		}
	}
	if got, _ := os.ReadFile(m.p.Config); m.properties() != beforeProps || string(got) != beforeConfig {
		t.Error("a file changed")
	}

	wantCode(t, r.set("max-players", "0"), 400, "settings.bad_number")
	wantCode(t, r.set("nope", "1"), 400, "settings.unknown")
	wantCode(t, r.set("logs.keep_days", "-1"), 400, "settings.bad_number")
	if m.properties() != beforeProps {
		t.Error("server.properties changed")
	}
}

func TestSettingsFiles(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	m.writeConfig(commented)
	r := m.boot()

	for name, path := range map[string]string{api.SettingsConfig: m.p.Config, api.SettingsProperties: filepath.Join(m.p.ServerDir, "server.properties")} {
		f, err := r.SettingsFile(t.Context(), name)
		must(t, err)
		if data, _ := os.ReadFile(path); f.Name != name || f.Content != string(data) || f.Revision == "" {
			t.Errorf("%s: %+v", name, f)
		}
		edited := f
		edited.Content += "\n# by hand\n"
		must(t, r.SaveSettingsFile(t.Context(), edited))
		if data, _ := os.ReadFile(path); string(data) != edited.Content {
			t.Errorf("%s: %q", name, data)
		}
		if err := r.SaveSettingsFile(t.Context(), f); err != api.ErrSettingsChanged {
			t.Errorf("%s with an old revision: %v", name, err)
		}
	}
	if e := m.state().Get().History[0]; e.User != me(t) || e.Action != "settings_file" {
		t.Errorf("history %+v", e)
	}

	f, err := r.SettingsFile(t.Context(), api.SettingsProperties)
	must(t, err)
	for content, key := range map[string]string{"max-players=lots\n": "settings.bad_number", "motd=\\u12\n": "instance.bad_properties"} {
		wantCode(t, r.SaveSettingsFile(t.Context(), api.SettingsFile{Name: f.Name, Content: content, Revision: f.Revision}), 400, key)
	}
	c, err := r.SettingsFile(t.Context(), api.SettingsConfig)
	must(t, err)
	wantCode(t, r.SaveSettingsFile(t.Context(), api.SettingsFile{Name: c.Name, Content: "[server\n", Revision: c.Revision}), 400, "config.syntax")
	if data, _ := os.ReadFile(m.p.Config); string(data) != c.Content {
		t.Errorf("%q", data)
	}
	_, err = r.SettingsFile(t.Context(), "passwd")
	wantCode(t, err, 400, "settings.bad_file")
}

func TestSettingsWithoutServer(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.writeConfig(commented)
	r := m.boot()
	s := r.settings()
	if s.Properties != "" || len(s.Items) != 15 || values(s)["ui.language"] != "en" {
		t.Errorf("%+v", s)
	}
	wantKey(t, r.set("max-players", "10"), "daemon.not_configured")
	_, err := r.SettingsFile(t.Context(), api.SettingsProperties)
	wantKey(t, err, "daemon.not_configured")
	must(t, r.set("ui.language", "es"))
	if got := values(r.settings())["ui.language"]; got != "es" {
		t.Errorf("language %q", got)
	}
	empty(t, m.p.ServerDir)
}

func TestPendingRestart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig(commented)
	r := m.boot()
	r.until("running")
	if st := r.status(); st.Pending != nil {
		t.Errorf("pending %v", st.Pending)
	}
	launched := m.state().Get().Launched
	if launched == nil || launched.Memory != "1G" || launched.Properties["white-list"] != "true" {
		t.Fatalf("launched %+v", launched)
	}

	must(t, r.set("max-players", "10"))
	must(t, r.set("server.memory", "2G"))
	must(t, r.set("server.stop_timeout", "90s"))
	must(t, r.set("ui.mouse", "true"))
	want := []string{"server.memory", "max-players"}
	if st := r.status(); !slices.Equal(st.Pending, want) {
		t.Errorf("pending %v", st.Pending)
	}
	if got := pending(r.settings()); !slices.Equal(got, want) {
		t.Errorf("pending settings %v", got)
	}
	// What is for the next start does not change what is said of this one.
	if got := r.status().MaxHeapBytes; got != 1<<30 {
		t.Errorf("heap %d", got)
	}
	// Back to what it runs with, there is nothing to wait for.
	must(t, r.set("server.memory", "1G"))
	if st := r.status(); !slices.Equal(st.Pending, []string{"max-players"}) {
		t.Errorf("pending %v", st.Pending)
	}

	must(t, r.Restart(t.Context(), api.StopOptions{}))
	if st := r.status(); st.Pending != nil {
		t.Errorf("pending after a restart %v", st.Pending)
	}
	if got := m.state().Get().Launched.Properties["max-players"]; got != "10" {
		t.Errorf("launched with %q", got)
	}

	// It is kept for the next service, which may find Java running.
	must(t, r.set("max-players", "12"))
	saved := m.state().Get().Launched
	r.shutdown()
	if got := m.state().Get().Launched; got == nil || got.Properties["max-players"] != saved.Properties["max-players"] {
		t.Errorf("after the service %+v", got)
	}
	// Without Minecraft nothing waits for it.
	m.saveState(stoppedNow(t))
	r = m.boot()
	if st := r.status(); st.Phase != "stopped" || st.Pending != nil {
		t.Errorf("%s, pending %v", st.Phase, st.Pending)
	}
}

// A change of the settings of mcsctl applies at once.
func TestStopTimeoutAppliesAtOnce(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig(commented)
	m.fake("ignore-stop", "")
	r := m.boot()
	r.until("running")
	must(t, r.set("server.stop_timeout", "1s"))
	start := time.Now()
	wantKey(t, r.Stop(t.Context(), api.StopOptions{Now: true}), "supervisor.stop_timeout")
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("it took %v", took)
	}
	must(t, r.Kill(t.Context(), api.KillOptions{Started: r.status().Started}))
	r.until("stopped")
}

// The next service knows what the Java that it takes was launched with.
func TestReloadKeepsWhatIsPending(t *testing.T) {
	m := newMachine(t)
	m.install()
	m.writeConfig(commented)
	s := m.serveRunning()
	settings, err := s.Settings(t.Context())
	must(t, err)
	must(t, s.SetSetting(t.Context(), api.SettingChange{Key: "max-players", Value: "10", Revision: settings.Properties}))
	if st := s.status(); !slices.Equal(st.Pending, []string{"max-players"}) {
		t.Fatalf("pending %v", st.Pending)
	}
	s.install(program(newVersion))
	s.reload()
	if st := s.status(); st.Version != newVersion || !slices.Equal(st.Pending, []string{"max-players"}) {
		t.Errorf("%s, pending %v", st.Version, st.Pending)
	}
}

// gameWrites does what Minecraft does when a command of the game changes a setting
// of server.properties: it writes the whole file again, with the values that it
// holds, which are held but for changes.
func (m *machine) gameWrites(held string, changes map[string]string) {
	m.t.Helper()
	time.Sleep(20 * time.Millisecond) // after what mcsctl wrote, also for a clock of milliseconds
	lines := strings.Split(strings.TrimSuffix(held, "\n"), "\n")
	for k, v := range changes {
		i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, k+"=") })
		if i < 0 {
			lines = append(lines, k+"="+v)
		} else {
			lines[i] = k + "=" + v
		}
	}
	must(m.t, os.WriteFile(filepath.Join(m.p.ServerDir, "server.properties"), []byte(strings.Join(lines, "\n")+"\n"), 0o644))
}

// runningGame is a Minecraft that runs, and the server.properties that it holds.
func runningGame(t *testing.T) (*machine, *running, string) {
	t.Helper()
	m := newMachine(t)
	m.install()
	m.writeConfig(commented)
	r := m.boot()
	r.until("running")
	return m, r, m.properties()
}

// failure is the detail of a setting_failed event in English, as the TUI shows it.
func failure(detail string) string {
	i := strings.LastIndex(detail, ": "+i18n.EmbedMark)
	if i < 0 {
		return "no embedded why in " + detail
	}
	setting, why := detail[:i], detail[i+2:]
	return setting + ": " + i18n.New("en").M(i18n.Message{Key: "error.other", Args: []string{why}})
}

func lastEvent(m *machine) (e state.Event) {
	m.t.Helper()
	if h := m.state().Get().History; len(h) > 0 {
		e = h[0]
	}
	return e
}

func (r *running) value(key string) string {
	r.t.Helper()
	return values(r.settings())[key]
}

// What a person changes from the game is a change like any other.
func TestGameChangesAreKept(t *testing.T) {
	t.Parallel()
	m, r, held := runningGame(t)
	m.gameWrites(held, map[string]string{"white-list": "false"}) // /whitelist off
	if v, s := r.value("white-list"), r.settings(); v != "false" || pending(s) != nil || r.status().Pending != nil {
		t.Errorf("white-list %q, pending %v", v, pending(s))
	}
	if e := lastEvent(m); e.User != "" || e.Action != "setting_game" || e.Detail != "white-list=false" {
		t.Errorf("history %+v", e)
	}
	r.status() // it is said once
	if n := strings.Count(m.logged(), "white-list=false"); n != 1 {
		t.Errorf("logged %d times", n)
	}
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	if got := m.state().Get().Launched.Properties["white-list"]; got != "false" || !strings.Contains(m.properties(), "white-list=false\n") {
		t.Errorf("launched with %q", got)
	}
}

// A change of mcsctl that the game writes over is applied again before the next start.
func TestPendingChangesSurviveTheGame(t *testing.T) {
	t.Parallel()
	m, r, held := runningGame(t)
	must(t, r.set("motd", "New"))
	if req := m.state().Get().Requested["motd"]; req.Value != "New" || req.User != me(t) {
		t.Errorf("requested %+v", req)
	}
	m.gameWrites(held, nil) // /setidletimeout
	if strings.Contains(m.properties(), "motd=New") {
		t.Fatal("the game did not write over it")
	}
	if v := r.value("motd"); v != "New" || !slices.Equal(r.status().Pending, []string{"motd"}) {
		t.Errorf("motd %q, pending %v", v, r.status().Pending)
	}
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	st := m.state().Get()
	if !strings.Contains(m.properties(), "motd=New\n") || st.Launched.Properties["motd"] != "New" || len(st.Requested) != 0 {
		t.Errorf("after the restart: %+v\n%s", st, m.properties())
	}
	if p := r.status().Pending; p != nil {
		t.Errorf("pending %v", p)
	}
}

// When both change the same setting, the later one wins, and the history says what
// was dropped.
func TestGameAndMcsctlOnTheSameSetting(t *testing.T) {
	t.Parallel()
	t.Run("mcsctl first", func(t *testing.T) {
		t.Parallel()
		m, r, held := runningGame(t)
		must(t, r.set("max-players", "10"))
		m.gameWrites(held, map[string]string{"max-players": "30"})
		if v, p := r.value("max-players"), r.status().Pending; v != "30" || p != nil {
			t.Errorf("max-players %q, pending %v", v, p)
		}
		if e := lastEvent(m); e.User != "" || e.Action != "setting_game" || e.Detail != "max-players=30; dropped: 10 by "+me(t) {
			t.Errorf("history %+v", e)
		}
		must(t, r.Restart(t.Context(), api.StopOptions{}))
		if !strings.Contains(m.properties(), "max-players=30\n") {
			t.Errorf("%s", m.properties())
		}
	})
	t.Run("game first", func(t *testing.T) {
		t.Parallel()
		m, r, held := runningGame(t)
		m.gameWrites(held, map[string]string{"max-players": "30"})
		must(t, r.set("max-players", "10"))
		if v, p := r.value("max-players"), r.status().Pending; v != "10" || !slices.Equal(p, []string{"max-players"}) {
			t.Errorf("max-players %q, pending %v", v, p)
		}
		h := m.state().Get().History
		if len(h) < 2 {
			t.Fatalf("history %+v", h)
		}
		if h[0].User != me(t) || h[0].Detail != "max-players=10; dropped: 30 changed outside mcsctl" || h[1].Action != "setting_game" || h[1].Detail != "max-players=30" {
			t.Errorf("history %+v", h[:2])
		}
		m.gameWrites(held, map[string]string{"max-players": "30"}) // the game writes what it holds
		must(t, r.Restart(t.Context(), api.StopOptions{}))
		if !strings.Contains(m.properties(), "max-players=10\n") {
			t.Errorf("%s", m.properties())
		}
	})
}

// So does a change made by editing the whole file through mcsctl.
func TestEditedFileSurvivesTheGame(t *testing.T) {
	t.Parallel()
	m, r, held := runningGame(t)
	f, err := r.SettingsFile(t.Context(), api.SettingsProperties)
	must(t, err)
	f.Content += "view-distance=20\n"
	must(t, r.SaveSettingsFile(t.Context(), f))
	if req := m.state().Get().Requested; len(req) != 1 || req["view-distance"].Value != "20" {
		t.Errorf("requested %+v", req)
	}
	m.gameWrites(held, map[string]string{"white-list": "false"})
	if v, w := r.value("view-distance"), r.value("white-list"); v != "20" || w != "false" {
		t.Errorf("view-distance %q, white-list %q", v, w)
	}
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	if p := m.properties(); !strings.Contains(p, "view-distance=20\n") || !strings.Contains(p, "white-list=false\n") {
		t.Errorf("%s", p)
	}
}

// A server.properties in Latin-1, as Minecraft accepts, is edited as text and keeps
// its bytes.
func TestSettingsFileInLatin1(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	path := filepath.Join(m.p.ServerDir, "server.properties")
	before := []byte(m.properties() + "motd=Caf\xe9 \xa7aRed\n")
	must(t, os.WriteFile(path, before, 0o644))
	r := m.boot()
	f, err := r.SettingsFile(t.Context(), api.SettingsProperties)
	must(t, err)
	if !strings.HasSuffix(f.Content, "motd=Café §aRed\n") || f.Encoding != "latin1" {
		t.Fatalf("%q %q", f.Content, f.Encoding)
	}
	f.Content += "max-players=5\n"
	must(t, r.SaveSettingsFile(t.Context(), f))
	if got, _ := os.ReadFile(path); string(got) != string(before)+"max-players=5\n" {
		t.Errorf("%q", got)
	}
	if got := r.value("motd"); got != "Café §aRed" {
		t.Errorf("motd %q", got)
	}
}

// Turning on the whitelist from mcsctl also enforces it, and /whitelist on in the
// game, which writes enforce-whitelist as Minecraft holds it, does not undo that.
func TestWhitelistOnFromBothSides(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	path := filepath.Join(m.p.ServerDir, "server.properties")
	off := strings.NewReplacer("white-list=true", "white-list=false", "enforce-whitelist=true", "enforce-whitelist=false").Replace(m.properties())
	must(t, os.WriteFile(path, []byte(off), 0o644))
	m.writeConfig(commented)
	r := m.boot()
	r.until("running")
	held := m.properties()

	must(t, r.set("white-list", "true"))
	if req := m.state().Get().Requested; req["white-list"].Value != "true" || req["enforce-whitelist"].Value != "true" {
		t.Errorf("requested %+v", req)
	}
	m.gameWrites(held, map[string]string{"white-list": "true"}) // /whitelist on
	if p := m.properties(); !strings.Contains(p, "enforce-whitelist=false\n") {
		t.Fatalf("the game did not write over it:\n%s", p)
	}
	if v, p := r.value("white-list"), r.status().Pending; v != "true" || p != nil {
		t.Errorf("white-list %q, pending %v", v, p)
	}
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	if p := m.properties(); !strings.Contains(p, "white-list=true\n") || !strings.Contains(p, "enforce-whitelist=true\n") {
		t.Errorf("after the restart:\n%s", p)
	}
	if st := m.state().Get(); len(st.Requested) != 0 || st.Launched.Properties["enforce-whitelist"] != "true" {
		t.Errorf("%+v %+v", st.Requested, st.Launched)
	}
}

// A change that cannot be applied again before a start stays, is said, and is tried
// again at the next start.
func TestReapplyThatFails(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig(commented)
	var failing atomic.Bool
	m.o.setProperty = func(dir string, base instance.Revision, changes map[string]string) error {
		if failing.Load() {
			return &fs.PathError{Op: "write", Path: "server.properties", Err: syscall.ENOSPC}
		}
		return instance.SetProperties(dir, base, changes)
	}
	r := m.boot()
	r.until("running")
	held := m.properties()
	must(t, r.set("motd", "Hi: all"))
	m.gameWrites(held, nil)
	failing.Store(true)
	must(t, r.Restart(t.Context(), api.StopOptions{}))

	// Why, in the words of the person, in each language.
	const why = "motd=Hi: all could not be applied before Minecraft started (server.properties: no space is left on the disk); it is tried again at the next start"
	st := r.status()
	if !slices.Equal(st.Pending, []string{"motd"}) || !slices.ContainsFunc(st.Warnings, func(w i18n.Message) bool {
		return w.Key == "settings.not_applied" && i18n.New("en").M(w) == why &&
			strings.Contains(i18n.New("es").M(w), "server.properties: no queda espacio en el disco")
	}) {
		t.Errorf("pending %v, warnings %v", st.Pending, st.Warnings)
	}
	s := r.settings()
	i := slices.IndexFunc(s.Items, func(it api.Setting) bool { return it.Key == "motd" })
	if it := s.Items[i]; it.Value != "Hi: all" || !it.Pending || it.Error.Key != "settings.not_applied" || i18n.New("en").M(it.Error) != why {
		t.Errorf("%+v", it)
	}
	if e := lastEvent(m); e.Action != "setting_failed" || failure(e.Detail) != "motd=Hi: all: server.properties: no space is left on the disk" {
		t.Errorf("history %+v", e)
	}

	failing.Store(false)
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	if st := r.status(); st.Pending != nil || slices.ContainsFunc(st.Warnings, func(w i18n.Message) bool { return w.Key == "settings.not_applied" }) {
		t.Errorf("pending %v, warnings %v", st.Pending, st.Warnings)
	}
	if !strings.Contains(m.properties(), "motd=Hi\\: all\n") {
		t.Errorf("%s", m.properties())
	}
}

// whitelistOff runs a server whose whitelist is off and not enforced.
func whitelistOff(t *testing.T) (*machine, *running) {
	m := newMachine(t)
	m.install()
	path := filepath.Join(m.p.ServerDir, "server.properties")
	off := strings.NewReplacer("white-list=true", "white-list=false", "enforce-whitelist=true", "enforce-whitelist=false").Replace(m.properties())
	must(t, os.WriteFile(path, []byte(off), 0o644))
	m.writeConfig(commented)
	r := m.boot()
	r.until("running")
	return m, r
}

// saveProperties saves server.properties through the service, with replacements.
func (r *running) saveProperties(t *testing.T, oldnew ...string) {
	t.Helper()
	f, err := r.SettingsFile(t.Context(), api.SettingsProperties)
	must(t, err)
	f.Content = strings.NewReplacer(oldnew...).Replace(f.Content)
	must(t, r.SaveSettingsFile(t.Context(), f))
}

// Turning the whitelist on enforces it, and says so; but never in the place of an
// enforce-whitelist that the person has given.
func TestWhitelistEnforcedUnlessAsked(t *testing.T) {
	t.Parallel()
	enforced := func(t *testing.T, m *machine, r *running, want string) {
		t.Helper()
		must(t, r.Restart(t.Context(), api.StopOptions{}))
		if p := m.properties(); !strings.Contains(p, "white-list=true\n") || !strings.Contains(p, "enforce-whitelist="+want+"\n") {
			t.Errorf("after the restart:\n%s", p)
		}
		note := "settings.enforced"
		if want == "false" {
			note = "settings.not_enforced"
		}
		s := r.settings()
		i := slices.IndexFunc(s.Items, func(it api.Setting) bool { return it.Key == "white-list" })
		if it := s.Items[i]; it.Note.Key != note {
			t.Errorf("%+v", it)
		}
	}
	t.Run("set", func(t *testing.T) {
		t.Parallel()
		m, r := whitelistOff(t)
		must(t, r.set("white-list", "true"))
		if e := lastEvent(m); e.Detail != "white-list=true; enforce-whitelist=true" {
			t.Errorf("history %+v", e)
		}
		enforced(t, m, r, "true")
	})
	t.Run("both in one save", func(t *testing.T) {
		t.Parallel()
		m, r := whitelistOff(t)
		r.saveProperties(t, "white-list=false", "white-list=true")
		enforced(t, m, r, "false")
	})
	t.Run("set, then saved as not enforced", func(t *testing.T) {
		t.Parallel()
		m, r := whitelistOff(t)
		must(t, r.set("white-list", "true"))
		r.saveProperties(t, "enforce-whitelist=true", "enforce-whitelist=false")
		enforced(t, m, r, "false")
	})
	t.Run("saved as not enforced, then set", func(t *testing.T) {
		t.Parallel()
		m, r := whitelistOff(t)
		r.saveProperties(t, "enforce-whitelist=false", "enforce-whitelist=true")
		r.saveProperties(t, "enforce-whitelist=true", "enforce-whitelist=false")
		must(t, r.set("white-list", "true"))
		if e := lastEvent(m); !strings.HasPrefix(e.Detail, "white-list=true; enforce-whitelist=false kept, as asked by ") {
			t.Errorf("history %+v", e)
		}
		enforced(t, m, r, "false")
	})
}

// A failure that comes back at every start is said once in the history, with how
// many times, so that it does not push the rest out.
func TestReapplyThatFailsAgain(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig(commented)
	var failing atomic.Bool
	m.o.setProperty = func(dir string, base instance.Revision, changes map[string]string) error {
		if failing.Load() {
			return errors.New("disk full")
		}
		return instance.SetProperties(dir, base, changes)
	}
	r := m.boot()
	r.until("running")
	held := m.properties()
	must(t, r.set("motd", "New"))
	m.gameWrites(held, nil)
	failing.Store(true)
	for range 3 {
		must(t, r.Restart(t.Context(), api.StopOptions{}))
	}
	var failed []state.Event
	for _, e := range m.state().Get().History {
		if e.Action == "setting_failed" {
			failed = append(failed, e)
		}
	}
	if len(failed) != 1 || failed[0].Count != 3 || failure(failed[0].Detail) != "motd=New: disk full" {
		t.Errorf("%+v", failed)
	}
}

// Two keys that fail at every start are two events in the history, each with how
// many times.
func TestReapplyTwoThatFailAgain(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig(commented)
	var failing atomic.Bool
	m.o.setProperty = func(dir string, base instance.Revision, changes map[string]string) error {
		if failing.Load() {
			return errors.New("disk full")
		}
		return instance.SetProperties(dir, base, changes)
	}
	r := m.boot()
	r.until("running")
	held := m.properties()
	must(t, r.set("motd", "New"))
	must(t, r.set("max-players", "9"))
	m.gameWrites(held, nil)
	failing.Store(true)
	for range 3 {
		must(t, r.Restart(t.Context(), api.StopOptions{}))
	}
	var failed []string
	for _, e := range m.state().Get().History {
		if e.Action == "setting_failed" {
			failed = append(failed, fmt.Sprintf("%s ×%d", failure(e.Detail), e.Count))
		}
	}
	slices.Sort(failed)
	want := []string{"max-players=9: disk full ×3", "motd=New: disk full ×3"}
	if !slices.Equal(failed, want) {
		t.Errorf("failures %q, want %q", failed, want)
	}
}

// setAll changes several settings at once, from the revisions that there are now.
func (r *running) setAll(values map[string]string) error {
	r.t.Helper()
	s := r.settings()
	return r.SetSettings(r.t.Context(), api.SettingsChanges{Values: values, Config: s.Config, Properties: s.Properties})
}

// Several settings are saved at once, in both files, or none of them.
func TestSettingsAtOnce(t *testing.T) {
	t.Parallel()
	m, r := whitelistOff(t)
	held := m.properties()
	must(t, r.setAll(map[string]string{"server.stop_timeout": "90s", "motd": "New", "white-list": "true", "ui.mouse": "true"}))
	want := strings.Replace(strings.Replace(commented, `stop_timeout = "1m"`, `stop_timeout = "90s"`, 1), "mouse = false", "mouse = true", 1)
	if got, _ := os.ReadFile(m.p.Config); string(got) != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	p := m.properties()
	if !strings.Contains(p, "motd=New\n") || !strings.Contains(p, "white-list=true\n") || !strings.Contains(p, "enforce-whitelist=true\n") {
		t.Errorf("server.properties:\n%s", p)
	}
	// One entry of the history for each, by the same person at the same time.
	h := m.state().Get().History
	var got []string
	for _, e := range h[:4] {
		if e.User != me(t) || e.Action != "setting" || !e.At.Equal(h[0].At) {
			t.Errorf("history %+v", e)
		}
		got = append(got, e.Detail)
	}
	if want := []string{"ui.mouse=true", "motd=New", "white-list=true; enforce-whitelist=true", "server.stop_timeout=90s"}; !slices.Equal(got, want) {
		t.Errorf("history %q, want %q", got, want)
	}
	if req := m.state().Get().Requested; req["motd"].Value != "New" || req["white-list"].Value != "true" || !req["enforce-whitelist"].Auto {
		t.Errorf("requested %+v", req)
	}
	if v := r.value("server.stop_timeout"); v != "1m30s" && v != "90s" {
		t.Errorf("stop_timeout %q", v)
	}
	if p := r.status().Pending; !slices.Contains(p, "motd") || !slices.Contains(p, "white-list") {
		t.Errorf("pending %v", p)
	}
	m.gameWrites(held, nil) // what the game writes over is applied again, as for one
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	if p := m.properties(); !strings.Contains(p, "motd=New\n") || !strings.Contains(p, "enforce-whitelist=true\n") {
		t.Errorf("after the restart:\n%s", p)
	}

	// One value that is not valid: nothing is saved, and it says which.
	config, props := func() string { b, _ := os.ReadFile(m.p.Config); return string(b) }(), m.properties()
	err := r.setAll(map[string]string{"motd": "Other", "max-players": "0", "server.memory": "lots", "ui.language": "es"})
	var bad *api.Error
	if !errors.As(err, &bad) || bad.Code != 400 || !slices.Equal(bad.Keys, []string{"server.memory", "max-players"}) || len(bad.Msgs) != 2 {
		t.Fatalf("got %#v", err)
	}
	if b, _ := os.ReadFile(m.p.Config); string(b) != config || m.properties() != props {
		t.Error("a file changed")
	}
	wantCode(t, r.setAll(map[string]string{"motd": "x", "nope": "1"}), 400, "settings.unknown")

	// A file changed since it was read: nothing is saved.
	old := r.settings()
	m.writeConfig(config + "# edited\n")
	err = r.SetSettings(t.Context(), api.SettingsChanges{Values: map[string]string{"motd": "Other", "ui.language": "es"}, Config: old.Config, Properties: old.Properties})
	if err != api.ErrSettingsChanged || m.properties() != props {
		t.Errorf("%v\n%s", err, m.properties())
	}
	// A file that does not change can have changed.
	must(t, r.SetSettings(t.Context(), api.SettingsChanges{Values: map[string]string{"motd": "Other"}, Properties: old.Properties}))
}

// When server.properties cannot be put in place, config.toml is as it was.
func TestSettingsAtOnceHalfway(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig(commented)
	m.o.rename = func(from, to string) error {
		if filepath.Base(to) == "server.properties" {
			return errors.New("the disk is full")
		}
		return os.Rename(from, to)
	}
	r := m.boot()
	props := m.properties()
	err := r.setAll(map[string]string{"server.stop_timeout": "90s", "motd": "New"})
	var e *api.Error
	if !errors.As(err, &e) || len(e.Msgs) != 1 || e.Msgs[0].Key != "instance.cannot_write" ||
		!slices.Equal(e.Msgs[0].Args, []string{filepath.Join(m.p.ServerDir, "server.properties"), "the disk is full"}) {
		t.Fatalf("%#v", err)
	}
	if got, _ := os.ReadFile(m.p.Config); string(got) != commented || m.properties() != props {
		t.Errorf("config.toml:\n%s\nserver.properties:\n%s", got, m.properties())
	}
	if e := lastEvent(m); e.Action == "setting" {
		t.Errorf("history %+v", e)
	}
	if v := r.value("server.stop_timeout"); v != "1m" {
		t.Errorf("stop_timeout %q", v)
	}
}

// When config.toml cannot get its old content back either, it keeps the new values, and
// so does what is in use; where the old content is is said, and the history has them.
func TestSettingsAtOnceCannotPutBack(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig(commented)
	m.o.rename = func(from, to string) error {
		if filepath.Base(to) == "server.properties" || strings.Contains(from, ".saving-old-") {
			return errors.New("the disk is full")
		}
		return os.Rename(from, to)
	}
	r := m.boot()
	props := m.properties()
	err := r.setAll(map[string]string{"server.stop_timeout": "90s", "motd": "New"})
	var e *api.Error
	if !errors.As(err, &e) || len(e.Msgs) != 2 || e.Msgs[0].Key != "instance.cannot_write" || e.Msgs[1].Key != "settings.not_put_back" ||
		e.Msgs[1].Args[0] != m.p.Config {
		t.Fatalf("%#v", err)
	}
	if old, err := os.ReadFile(e.Msgs[1].Args[1]); err != nil || string(old) != commented {
		t.Errorf("the old content: %q %v", old, err)
	}
	for _, lang := range []string{"en", "es"} {
		if text := api.Text(i18n.New(lang), err); strings.Contains(text, "error.") || !strings.Contains(text, e.Msgs[1].Args[1]) {
			t.Errorf("%s: %s", lang, text)
		}
	}
	if got, _ := os.ReadFile(m.p.Config); !strings.Contains(string(got), `stop_timeout = "90s"`) || m.properties() != props {
		t.Errorf("config.toml:\n%s\nserver.properties:\n%s", got, m.properties())
	}
	if c := r.d.settings.current(); c.Server.StopTimeout != 90*time.Second {
		t.Errorf("in use: %v", c.Server.StopTimeout)
	}
	if e := lastEvent(m); e.Action != "setting" || e.Detail != "server.stop_timeout=90s" {
		t.Errorf("history %+v", e)
	}
	if strings.Contains(m.properties(), "motd=New") {
		t.Error("server.properties was written")
	}

	// It is still there after a restart.
	kept := e.Msgs[1].Args[1]
	if !strings.Contains(filepath.Base(kept), ".kept-") {
		t.Errorf("kept in %s", kept)
	}
	r.shutdown()
	m.o.rename = nil
	m.boot()
	if old, err := os.ReadFile(kept); err != nil || string(old) != commented {
		t.Errorf("after a restart: %q %v", old, err)
	}
}

// A save that ended between its two files is undone at the next start, and said.
func TestSettingsSaveInterrupted(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	edited := strings.Replace(commented, `stop_timeout = "1m"`, `stop_timeout = "90s"`, 1)
	m.writeConfig(edited)
	props := m.properties()
	token := "0123456789abcdef"
	write := func(path, text string) { must(t, os.WriteFile(path, []byte(text), 0o640)) }
	dir, name := filepath.Split(m.p.Config)
	sum := sha256.Sum256([]byte(edited))
	write(filepath.Join(dir, "."+name+".saving-placed-"+token), hex.EncodeToString(sum[:]))
	write(filepath.Join(dir, "."+name+".saving-old-"+token), commented)
	write(filepath.Join(m.p.ServerDir, ".server.properties.saving-new-"+token), props+"motd=New\n")
	write(filepath.Join(m.p.ServerDir, ".server.properties.saving-old-"+token), props)
	for _, name := range []string{".server.properties.tmp-123", ".mcsctl.json.tmp-9", ".other.tmp-1"} {
		write(filepath.Join(m.p.ServerDir, name), "x")
	}
	r := m.boot()
	if got, _ := os.ReadFile(m.p.Config); string(got) != commented || m.properties() != props {
		t.Errorf("config.toml:\n%s", got)
	}
	if v := r.value("server.stop_timeout"); v != "1m" {
		t.Errorf("stop_timeout %q", v)
	}
	if e := lastEvent(m); e.Action != "settings_undone" || e.Detail != "config.toml" {
		t.Errorf("history %+v", e)
	}
	if !strings.Contains(m.logged(), "interrupted") {
		t.Error("not logged")
	}
	for _, name := range []string{".server.properties.tmp-123", ".mcsctl.json.tmp-9", ".other.tmp-1"} {
		if _, err := os.Stat(filepath.Join(m.p.ServerDir, name)); (err == nil) != (name == ".other.tmp-1") {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, d := range []string{dir, m.p.ServerDir} {
		if left, _ := filepath.Glob(filepath.Join(d, ".*.saving-*")); len(left) > 0 {
			t.Errorf("left %v", left)
		}
	}
}

// A file edited by hand after a save that was interrupted is left as it is.
func TestSettingsSaveInterruptedThenEdited(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig(commented)
	props := m.properties()
	token := "0123456789abcdef"
	write := func(path, text string) { must(t, os.WriteFile(path, []byte(text), 0o640)) }
	dir, name := filepath.Split(m.p.Config)
	write(filepath.Join(dir, "."+name+".saving-placed-"+token), "what the save wrote")
	write(filepath.Join(dir, "."+name+".saving-old-"+token), "before the save")
	write(filepath.Join(m.p.ServerDir, ".server.properties.saving-new-"+token), props+"motd=New\n")
	m.boot()
	if got, _ := os.ReadFile(m.p.Config); string(got) != commented {
		t.Errorf("the edit is lost:\n%s", got)
	}
	kept := filepath.Join(dir, "."+name+".kept-"+token)
	if got, _ := os.ReadFile(kept); string(got) != "before the save" {
		t.Errorf("kept %q", got)
	}
	if e := lastEvent(m); e.Action != "settings_kept" || e.Detail != kept {
		t.Errorf("history %+v", e)
	}
}

// backups.dir is not in the Catalog, but config get and config set handle it.
func TestBackupsDirIsSetAndRead(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.writeConfig(commented)
	r := m.boot()
	if got := r.value("backups.dir"); got != "/var/lib/mcsctl/backups" {
		t.Errorf("backups.dir = %q", got)
	}
	must(t, r.set("backups.dir", "/srv/backups"))
	if got := r.value("backups.dir"); got != "/srv/backups" {
		t.Errorf("after set: %q", got)
	}
	if e := m.state().Get().History[0]; e.Action != "setting" || e.Detail != "backups.dir=/srv/backups" {
		t.Errorf("history %+v", e)
	}
	before, _ := os.ReadFile(m.p.Config)
	wantCode(t, r.set("backups.dir", "relative/path"), 400, "config.bad_path")
	wantCode(t, r.set("backups.keep", "101"), 400, "settings.bad_number")
	if after, _ := os.ReadFile(m.p.Config); string(after) != string(before) {
		t.Errorf("a refused value changed the file:\n%s", after)
	}
}

func TestRetiredSettingIsSaid(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ file, key, now string }{
		{"[backups]\nkeep_automatic = 5\n", "backups.keep_automatic", "backups.keep"},
		{"[updates]\nauto_hotfix = true\n", "updates.auto_hotfix", "mcsctl upgrade VERSION"},
		{"[updates]\nauto_hotfix = false\n", "updates.auto_hotfix", "mcsctl upgrade VERSION"},
	} {
		m := newMachine(t)
		m.install()
		m.writeConfig(tt.file)
		r := m.boot()
		want := i18n.Message{Key: "config.retired_setting", Args: []string{tt.key, m.p.Config, tt.now}}
		said := 0
		for _, got := range r.status().Warnings {
			if sameMessage(got, want) {
				said++
			}
		}
		if said != 1 {
			t.Errorf("%s: warnings %v", tt.key, r.status().Warnings)
		}
		r.d.settings.get().Reload()
		if n := strings.Count(m.logged(), tt.key); n != 1 {
			t.Errorf("%s is %d times in the log:\n%s", tt.key, n, m.logged())
		}
		for lang, text := range map[string]string{"en": "; use " + tt.now + " instead", "es": "; usa " + tt.now} {
			if got := i18n.New(lang).M(want); !strings.HasSuffix(got, text) {
				t.Errorf("%s: %s", lang, got)
			}
		}
		all, err := r.Settings(t.Context())
		must(t, err)
		if slices.ContainsFunc(all.Items, func(s api.Setting) bool { return s.Key == tt.key }) {
			t.Errorf("%s is shown", tt.key)
		}
		err = r.set(tt.key, "true")
		wantCode(t, err, 400, "config.retired")
		if got := api.Messages(err)[0].Args; !slices.Equal(got, []string{tt.key, tt.now}) {
			t.Errorf("setting it says %q", got)
		}
	}
}

func TestIgnoredSettingIsWarned(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig("[logs]\nkepe_days = 1\n[server]\nmemory = \"3G\"\n")
	r := m.boot()

	want := i18n.Message{Key: "config.ignored_setting", Args: []string{"logs.kepe_days", m.p.Config}}
	if w := r.status().Warnings; !slices.ContainsFunc(w, func(got i18n.Message) bool {
		return got.Key == want.Key && slices.Equal(got.Args, want.Args)
	}) {
		t.Errorf("warnings %v", w)
	}
	if got := r.d.settings.current().Server.Memory; got != "3G" {
		t.Errorf("memory %q", got)
	}
	r.d.settings.get().Reload()
	r.d.settings.get().Reload()
	if n := strings.Count(m.logged(), "logs.kepe_days"); n != 1 {
		t.Errorf("the ignored key is %d times in the log:\n%s", n, m.logged())
	}
}

func TestOutsideChangeLogNamesNoEmptyUser(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.d.record("", actionChanged, "/old")
	logged, err := os.ReadFile(m.log)
	must(t, err)
	if strings.Contains(string(logged), "by :") || strings.Contains(string(logged), "by \"") || !strings.Contains(string(logged), actionChanged+`: "/old"`) {
		t.Errorf("log:\n%s", logged)
	}
}

// A value of before that is too short is raised, with a warning, and the rest stands.
func TestShortCheckEveryIsRaised(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.writeConfig("[backups]\nkeep = 10\n[updates]\ncheck_every = \"30m\"\n")
	r := m.boot()
	want := i18n.Message{Key: "config.raised", Args: []string{"updates.check_every", m.p.Config, "30m", "1h"}}
	if st := r.status(); !slices.ContainsFunc(st.Warnings, func(w i18n.Message) bool { return sameMessage(w, want) }) {
		t.Errorf("warnings %+v", st.Warnings)
	}
	if c := r.d.settings.current(); c.Backups.Keep != 10 || c.Updates.CheckEvery != time.Hour {
		t.Errorf("%+v", c)
	}
	if !strings.Contains(m.logged(), "updates.check_every in") {
		t.Error("not in the log")
	}
	// The value shown is that of the file, so that 1h is a change that can be saved.
	st, err := r.d.Settings()
	must(t, err)
	if i := slices.IndexFunc(st.Items, func(s api.Setting) bool { return s.Key == "updates.check_every" }); st.Items[i].Value != "30m" {
		t.Errorf("shown as %s", st.Items[i].Value)
	}
	must(t, r.d.SetSettings("ana", api.SettingsChanges{Values: map[string]string{"updates.check_every": "1h"}, Config: st.Config}))
	if got := r.status().Warnings; slices.ContainsFunc(got, func(w i18n.Message) bool { return w.Key == "config.raised" }) {
		t.Errorf("warnings %+v", got)
	}
}

// With the defaults in use because the file cannot be read, no backup goes for a
// backups.keep that nobody chose.
func TestNothingIsPrunedWithTheDefaults(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	m.writeConfig("[backups]\nkeep = \"ten\"\n")
	r := m.stoppedServer()
	for range 5 {
		c.tick()
		r.made(api.BackupRequest{Temp: true})
	}
	if n := len(r.automatic()); n != 5 {
		t.Fatalf("%d backups are left", n)
	}
	m.writeConfig("[backups]\nkeep = 4\n")
	eventually(t, "the settings", func() bool { return r.d.settings.current().Backups.Keep == 4 })
	c.tick()
	r.made(api.BackupRequest{Temp: true})
	if n := len(r.automatic()); n != 4 {
		t.Errorf("%d backups are left with keep = 4", n)
	}
}
