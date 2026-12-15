package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

const fullExample = `[backups]
every = "24h"
keep_automatic = 3
keep_before_change = 3
warn_players = "30s"
stop_server = false
dir = "/opt/minecraft-backups"

[server]
memory = "6G"
stop_timeout = "60s"
warn_players = "10s"

[updates]
mode = "notify"        # notify, auto, off
check_every = "12h"
window = "04:00-06:00" # local time
loader = false

[logs]
keep_days = 14

[ui]
language = "auto"      # auto, en, es
mouse = true
`

func write(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadFullExample(t *testing.T) {
	c, rev, err := Load(write(t, fullExample))
	if err != nil {
		t.Fatal(err)
	}
	if rev == "" {
		t.Error("empty revision")
	}
	if c.Server.Memory != "6G" || c.Server.StopTimeout != time.Minute || c.Server.WarnPlayers != 10*time.Second {
		t.Errorf("server: %+v", c.Server)
	}
	if c.Backups.KeepAutomatic != 3 || c.Backups.Every != 24*time.Hour || c.Backups.Dir != "/opt/minecraft-backups" {
		t.Errorf("backups: %+v", c.Backups)
	}
	if c.Updates.Mode != "notify" || c.Updates.CheckEvery != 12*time.Hour {
		t.Errorf("updates: %+v", c.Updates)
	}
	if c.Logs.KeepDays != 14 || !c.UI.Mouse {
		t.Errorf("logs/ui: %+v %+v", c.Logs, c.UI)
	}
}

func TestDefaults(t *testing.T) {
	c, _, err := Load(write(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	want := Default()
	if c != want {
		t.Fatalf("got %+v, want %+v", c, want)
	}
	if c.Server.Memory != "" {
		t.Errorf("memory must be left for setup, got %q", c.Server.Memory)
	}
	full, _, _ := Load(write(t, fullExample))
	full.Server.Memory = ""
	if full != c {
		t.Errorf("defaults differ from the documented example:\n%+v\n%+v", c, full)
	}
}

func TestLoadErrors(t *testing.T) {
	tests := []struct {
		name, body, want string
	}{
		{"unknown key", "[logs]\nkepe_days = 1\n", "kepe_days"},
		{"wrong type", "[logs]\nkeep_days = \"x\"\n", "logs.keep_days"},
		{"syntax", "[backups]\nevery = 24h\n", "line 2"},
		{"bad memory", "[server]\nmemory = \"lots\"\n", "server.memory"},
		{"bad mode", "[updates]\nmode = \"sometimes\"\n", "updates.mode"},
		{"bare number as duration", "[backups]\nevery = 24\n", "backups.every"},
		{"bad duration", "[server]\nstop_timeout = \"soon\"\n", "server.stop_timeout"},
		{"bad warning", "[server]\nwarn_players = \"soon\"\n", "server.warn_players"},
		{"negative warning", "[server]\nwarn_players = \"-5s\"\n", "server.warn_players"},
		{"tiny warning", "[server]\nwarn_players = \"10ms\"\n", "server.warn_players"},
		{"bare number as warning", "[server]\nwarn_players = 10\n", "server.warn_players"},
		{"bad window", "[updates]\nwindow = \"night\"\n", "updates.window"},
		{"bad language", "[ui]\nlanguage = \"fr\"\n", "ui.language"},
		{"negative keep", "[backups]\nkeep_automatic = -1\n", "backups.keep_automatic"},
		{"negative keep days", "[logs]\nkeep_days = -1\n", "logs.keep_days"},
		{"stop timeout too long", "[server]\nstop_timeout = \"61m\"\n", "server.stop_timeout can be at most 1h"},
		{"huge stop timeout", "[server]\nstop_timeout = \"2562047h\"\n", "server.stop_timeout can be at most 1h"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := Load(write(t, tt.body))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want it to contain %q", err, tt.want)
			}
			var pe *ProblemError
			if !errors.As(err, &pe) || pe.Msg.Key == "" {
				t.Errorf("error should carry a translatable message, got %T", err)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	_, _, err := Load(filepath.Join(t.TempDir(), "nope.toml"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("got %v, want ErrNotExist", err)
	}
}

func TestSetKeepsCommentsAndCase(t *testing.T) {
	p := write(t, "# edited by hand\n\n"+fullExample+"\n# end of file\n")
	_, rev, _ := Load(p)
	if err := Set(p, rev, "logs.keep_days", "7"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	// The formatter may normalise spacing before trailing comments, nothing else.
	for _, keep := range []string{"# notify, auto, off", "# local time", "# auto, en, es", "# edited by hand", "# end of file", "keep_days = 7", `stop_timeout = "60s"`, `warn_players = "10s"`} {
		if !strings.Contains(string(got), keep) {
			t.Fatalf("lost %q:\n%s", keep, got)
		}
	}
	c, _, err := Load(p)
	if err != nil || c.Logs.KeepDays != 7 || c.Server.Memory != "6G" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestSetKeepsTrailingComment(t *testing.T) {
	p := write(t, fullExample)
	_, rev, _ := Load(p)
	if err := Set(p, rev, "updates.mode", "auto"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if !strings.Contains(string(got), `mode = "auto"`) || !strings.Contains(string(got), "# notify, auto, off") {
		t.Fatalf("unexpected file:\n%s", got)
	}
}

func TestSetAddsMissingKeyAndTable(t *testing.T) {
	p := write(t, "# mine\n[logs]\n")
	_, rev, _ := Load(p)
	if err := Set(p, rev, "logs.keep_days", "5"); err != nil {
		t.Fatal(err)
	}
	_, rev, _ = Load(p)
	if err := Set(p, rev, "server.memory", "4G"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if !strings.Contains(string(got), "# mine") {
		t.Errorf("comment lost:\n%s", got)
	}
	c, _, err := Load(p)
	if err != nil || c.Logs.KeepDays != 5 || c.Server.Memory != "4G" {
		t.Fatalf("%+v %v\n%s", c, err, got)
	}
}

func TestSetKeepsFileMode(t *testing.T) {
	p := write(t, fullExample)
	if err := os.Chmod(p, 0o664); err != nil {
		t.Fatal(err)
	}
	_, rev, _ := Load(p)
	if err := Set(p, rev, "ui.mouse", "false"); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o664 {
		t.Fatalf("mode %v", st.Mode().Perm())
	}
}

func TestSetDetectsExternalChange(t *testing.T) {
	p := write(t, fullExample)
	_, rev, _ := Load(p)
	edited := fullExample + "# someone was here\n"
	if err := os.WriteFile(p, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	err := Set(p, rev, "logs.keep_days", "7")
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("got %v, want ErrChanged", err)
	}
	if got, _ := os.ReadFile(p); string(got) != edited {
		t.Fatalf("file was modified:\n%s", got)
	}
}

func TestSetRejectsInvalid(t *testing.T) {
	for _, tt := range []struct{ key, value string }{
		{"logs.keep_days", "abc"},
		{"logs.keep_days", "-1"},
		{"server.memory", "lots"},
		{"updates.mode", "sometimes"},
		{"ui.mouse", "maybe"},
		{"backups.every", "soon"},
		{"logs.nope", "1"},
	} {
		p := write(t, fullExample)
		_, rev, _ := Load(p)
		if err := Set(p, rev, tt.key, tt.value); err == nil {
			t.Errorf("%s=%s: expected an error", tt.key, tt.value)
		}
		if got, _ := os.ReadFile(p); string(got) != fullExample {
			t.Errorf("%s=%s: file was modified", tt.key, tt.value)
		}
	}
}

func TestCreate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	want := Default()
	want.Server.Memory = "6G"
	want.Server.StopTimeout = 90 * time.Second
	want.Server.WarnPlayers = 0
	want.UI.Language = "es"
	want.UI.Mouse = false
	if err := Create(p, want); err != nil {
		t.Fatal(err)
	}
	got, _, err := Load(p)
	if err != nil || got != want {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
	body, _ := os.ReadFile(p)
	if !strings.Contains(string(body), "#") {
		t.Error("created file has no comments")
	}
	// Only the settings that do something so far; the rest come from Default.
	for _, table := range []string{"[backups]", "[updates]", "[logs]"} {
		if strings.Contains(string(body), table) {
			t.Errorf("created file has %s:\n%s", table, body)
		}
	}
	if err := Create(p, Default()); !errors.Is(err, os.ErrExist) {
		t.Fatalf("got %v, want ErrExist", err)
	}
	if again, _ := os.ReadFile(p); string(again) != string(body) {
		t.Error("existing file was overwritten")
	}
}

func TestKeepDaysZeroDisablesCleanup(t *testing.T) {
	c, _, err := Load(write(t, "[logs]\nkeep_days = 0\n"))
	if err != nil || c.Logs.KeepDays != 0 {
		t.Fatalf("Load: %+v %v", c.Logs, err)
	}
	p := write(t, fullExample)
	_, rev, _ := Load(p)
	if err := Set(p, rev, "logs.keep_days", "0"); err != nil {
		t.Fatal(err)
	}
	c, _, err = Load(p)
	if err != nil || c.Logs.KeepDays != 0 {
		t.Fatalf("after Set: %+v %v", c.Logs, err)
	}
}

func TestValidMemory(t *testing.T) {
	for v, want := range map[string]bool{"512M": true, "6G": true, "": false, "0G": false, "06G": false, "6g": false, "6GB": false, "6": false, "-1G": false, "6G\n": false} {
		if got := ValidMemory(v); got != want {
			t.Errorf("%q: %v", v, got)
		}
	}
}

func TestProblemIsTranslatable(t *testing.T) {
	_, err := parse([]byte("[server]\nmemory = \"lots\"\n"))
	var m interface{ Message() i18n.Message }
	if !errors.As(err, &m) || m.Message().Key != "config.bad_memory" {
		t.Errorf("got %#v", err)
	}
}

func TestLongestStopTimeout(t *testing.T) {
	c, _, err := Load(write(t, "[server]\nstop_timeout = \"1h\"\n"))
	if err != nil || c.Server.StopTimeout != time.Hour {
		t.Errorf("%v %v", c.Server.StopTimeout, err)
	}
}
