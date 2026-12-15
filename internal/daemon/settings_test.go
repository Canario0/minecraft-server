package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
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
	if len(s.Items) != 12 || s.Items[0].Key != "server.memory" || pending(s) != nil {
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
	wantCode(t, r.set("backups.every", "1h"), 400, "config.not_yet")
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
	if s.Properties != "" || len(s.Items) != 5 || values(s)["ui.language"] != "en" {
		t.Errorf("%+v", s)
	}
	wantKey(t, r.set("max-players", "10"), "daemon.not_configured")
	_, err := r.SettingsFile(t.Context(), api.SettingsProperties)
	wantKey(t, err, "daemon.not_configured")
	must(t, r.set("ui.language", "es"))
	if got := values(r.settings())["ui.language"]; got != "es" {
		t.Errorf("language %q", got)
	}
	if _, err := os.Stat(m.p.ServerDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the server folder: %v", err)
	}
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
