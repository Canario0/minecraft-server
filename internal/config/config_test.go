package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

const fullExample = `[backups]
every = "24h"
keep = 3
warn_players = "30s"
stop_server = false
dir = "/var/lib/mcsctl/backups"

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
	if c.Backups.Keep != 3 || c.Backups.Every != 24*time.Hour || c.Backups.Dir != "/var/lib/mcsctl/backups" {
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
		{"negative keep", "[backups]\nkeep = -1\n", "backups.keep"},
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

func TestUnknownKeysAreIgnored(t *testing.T) {
	tests := []struct {
		name, body, memory string
		ignored            []string
	}{
		{"misspelt key", "[logs]\nkepe_days = 1\n[server]\nmemory = \"3G\"\n", "3G", []string{"logs.kepe_days"}},
		{"unknown table", "[nope]\nx = 1\n", "", []string{"nope"}},
		{"old keep keys are ignored", "[backups]\nkeep_automatic = 5\nkeep_before_change = 7\n", "", []string{"backups.keep_automatic", "backups.keep_before_change"}},
		{"case variant is ignored", "[server]\nMemory = \"64G\"\n", "", []string{"server.Memory"}},
		{"case variant of a table", "[Server]\nmemory = \"64G\"\n", "", []string{"Server"}},
		{"empty unknown table", "[logz]\n", "", []string{"logz"}},
		{"unknown top-level key", "foo = 1\n", "", []string{"foo"}},
		{"unknown nested table", "[server.sub]\nx = 1\n", "", []string{"server.sub"}},
		{"sorted", "nope = 1\n[logs]\nkepe_days = 1\n", "", []string{"logs.kepe_days", "nope"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, ignored, err := parse([]byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			if c.Server.Memory != tt.memory {
				t.Errorf("memory %q, want %q", c.Server.Memory, tt.memory)
			}
			if !slices.Equal(ignored, tt.ignored) {
				t.Errorf("ignored %q, want %q", ignored, tt.ignored)
			}
		})
	}
	_, _, err := parse([]byte("[server]\nmemory = \"0G\"\n"))
	var pe *ProblemError
	if !errors.As(err, &pe) || pe.Msg.Key != "config.bad_memory" {
		t.Errorf("a bad value of a known key: got %v", err)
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
	if err := set(p, rev, "logs.keep_days", "7"); err != nil {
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
	if err := set(p, rev, "updates.mode", "auto"); err != nil {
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
	if err := set(p, rev, "logs.keep_days", "5"); err != nil {
		t.Fatal(err)
	}
	_, rev, _ = Load(p)
	if err := set(p, rev, "server.memory", "4G"); err != nil {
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
	if err := setKnown(p, rev, "ui.mouse", "false"); err != nil {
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
	err := set(p, rev, "logs.keep_days", "7")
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
		if err := setKnown(p, rev, tt.key, tt.value); err == nil {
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
	for _, table := range []string{"[updates]", "[logs]"} {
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

func TestBackupSettingsCanBeSet(t *testing.T) {
	p := write(t, fullExample)
	_, rev, _ := Load(p)
	for _, tt := range []struct{ key, value string }{{"backups.every", "12h"}, {"backups.keep", "5"}, {"backups.stop_server", "true"}, {"backups.dir", "/otra/ruta"}} {
		if err := Check(tt.key, tt.value); err != nil {
			t.Fatalf("check %s: %v", tt.key, err)
		}
		if err := setKnown(p, rev, tt.key, tt.value); err != nil {
			t.Fatalf("%s: %v", tt.key, err)
		}
		_, rev, _ = Load(p)
	}
	c, _, err := Load(p)
	if err != nil || c.Backups.Every != 12*time.Hour || c.Backups.Keep != 5 || !c.Backups.StopServer || c.Backups.Dir != "/otra/ruta" {
		t.Errorf("%+v %v", c.Backups, err)
	}
}

func TestEveryZeroIsOff(t *testing.T) {
	c, _, err := Load(write(t, "[backups]\nevery = \"0s\"\n"))
	if err != nil || c.Backups.Every != 0 {
		t.Fatalf("%v %v", c.Backups.Every, err)
	}
	_, _, err = parse([]byte("[backups]\nevery = \"500ms\"\n"))
	var pe *ProblemError
	if !errors.As(err, &pe) || pe.Msg.Key != "config.bad_duration" {
		t.Errorf("got %v", err)
	}
}

func TestKeepAtLeastOne(t *testing.T) {
	for _, key := range []string{"keep"} {
		_, _, err := parse([]byte("[backups]\n" + key + " = 101\n"))
		var pe *ProblemError
		if !errors.As(err, &pe) || pe.Msg.Key != "config.bad_range" || pe.Msg.Args[0] != "backups."+key || pe.Msg.Args[1] != "1" || pe.Msg.Args[2] != "100" {
			t.Errorf("%s 101: %v", key, err)
		}
		if _, _, err := parse([]byte("[backups]\n" + key + " = 100\n")); err != nil {
			t.Errorf("%s 100: %v", key, err)
		}
		_, _, err = parse([]byte("[backups]\n" + key + " = 0\n"))
		if !errors.As(err, &pe) || pe.Msg.Key != "config.bad_range" || pe.Msg.Args[0] != "backups."+key || pe.Msg.Args[1] != "1" || pe.Msg.Args[2] != "100" {
			t.Errorf("%s 0: %v", key, err)
		}
	}
}

func TestCreatedFileShowsAChangedDir(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	c := Default()
	c.Backups.Dir = "/srv/my backups"
	if err := Create(p, c); err != nil {
		t.Fatal(err)
	}
	got, _, err := Load(p)
	if err != nil || got.Backups.Dir != "/srv/my backups" {
		t.Fatalf("%q %v", got.Backups.Dir, err)
	}
	body, _ := os.ReadFile(p)
	if !strings.Contains(string(body), "\ndir = \"/srv/my backups\"\n") || strings.Contains(string(body), "# dir =") {
		t.Errorf("dir:\n%s", body)
	}
}

func TestCreatedFileHasBackups(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := Create(p, Default()); err != nil {
		t.Fatal(err)
	}
	c, _, err := Load(p)
	b := c.Backups
	if err != nil || b.Every != 24*time.Hour || b.Keep != 3 || b.WarnPlayers != 30*time.Second || b.StopServer {
		t.Fatalf("%+v %v", b, err)
	}
	body, _ := os.ReadFile(p)
	for _, want := range []string{"[backups]\n#", "# dir = \"/var/lib/mcsctl/backups\"", "sudo"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("no %q:\n%s", want, body)
		}
	}
}

func TestKeepDaysZeroDisablesCleanup(t *testing.T) {
	c, _, err := Load(write(t, "[logs]\nkeep_days = 0\n"))
	if err != nil || c.Logs.KeepDays != 0 {
		t.Fatalf("Load: %+v %v", c.Logs, err)
	}
	p := write(t, fullExample)
	_, rev, _ := Load(p)
	if err := set(p, rev, "logs.keep_days", "0"); err != nil {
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
	_, _, err := parse([]byte("[server]\nmemory = \"lots\"\n"))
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

func TestFutureKeysAreRefused(t *testing.T) {
	p := write(t, fullExample) // it has [backups] and the rest, and loads
	_, rev, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"updates.mode", "logs.keep_days"} {
		err := setKnown(p, rev, key, "12h")
		var pe *ProblemError
		if !errors.As(err, &pe) || pe.Msg.Key != "config.not_yet" || pe.Msg.Args[0] != key {
			t.Errorf("%s: %v", key, err)
		}
		if err := Check(key, "12h"); !errors.As(err, &pe) || pe.Msg.Key != "config.not_yet" {
			t.Errorf("check %s: %v", key, err)
		}
	}
	if got, _ := os.ReadFile(p); string(got) != fullExample {
		t.Errorf("changed:\n%s", got)
	}
	if err := setKnown(p, rev, "server.stop_timeout", "90s"); err != nil {
		t.Fatal(err)
	}
	if c, _, err := Load(p); err != nil || c.Server.StopTimeout != 90*time.Second || c.Backups.Every != 24*time.Hour {
		t.Errorf("%+v %v", c, err)
	}
}

func TestCheck(t *testing.T) {
	for _, tt := range []struct{ key, value, problem string }{
		{"server.memory", "6G", ""},
		{"server.memory", "lots", "config.bad_memory"},
		{"server.stop_timeout", "2m", ""},
		{"server.stop_timeout", "2h", "config.too_long"},
		{"server.warn_players", "0s", ""},
		{"server.warn_players", "soon", "config.bad_duration"},
		{"ui.language", "es", ""},
		{"ui.language", "fr", "config.bad_choice"},
		{"ui.mouse", "false", ""},
		{"nope.nope", "1", "config.unknown_setting"},
	} {
		err := Check(tt.key, tt.value)
		var pe *ProblemError
		switch {
		case tt.problem == "" && err != nil:
			t.Errorf("%s=%s: %v", tt.key, tt.value, err)
		case tt.problem != "" && (!errors.As(err, &pe) || pe.Msg.Key != tt.problem):
			t.Errorf("%s=%s: got %v, want %s", tt.key, tt.value, err, tt.problem)
		}
	}
}

func TestReplace(t *testing.T) {
	p := write(t, fullExample)
	if err := os.Chmod(p, 0o664); err != nil {
		t.Fatal(err)
	}
	_, rev, _ := Load(p)
	if err := Replace(p, rev, []byte("[server]\nmemory = \"lots\"\n")); err == nil {
		t.Error("an invalid file was saved")
	}
	if err := Replace(p, rev, []byte("[server\n")); err == nil {
		t.Error("a broken file was saved")
	}
	if err := Replace(p, "other", []byte("[server]\nmemory = \"2G\"\n")); !errors.Is(err, ErrChanged) {
		t.Errorf("got %v", err)
	}
	if got, _ := os.ReadFile(p); string(got) != fullExample {
		t.Fatalf("changed:\n%s", got)
	}
	edited := "# mine\n[server]\nmemory = \"2G\"\n"
	if err := Replace(p, rev, []byte(edited)); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); string(got) != edited {
		t.Errorf("%q", got)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o664 {
		t.Errorf("mode %v", st.Mode())
	}
}

// Only the line of the setting changes: a person wrote the rest.
func TestSetChangesOneLine(t *testing.T) {
	body := "# mine\r\n\r\n[server]\r\n# plenty\r\nmemory   =  \"1G\"\t# what it has\r\nstop_timeout=\"1m\"\r\n[ui]\r\n  mouse = true\r\n"
	for _, tt := range []struct{ key, value, from, to string }{
		{"server.memory", "2G", "\"1G\"", "\"2G\""},
		{"server.stop_timeout", "90s", `stop_timeout="1m"`, `stop_timeout="90s"`},
		{"ui.mouse", "false", "mouse = true", "mouse = false"},
	} {
		p := write(t, body)
		if err := setKnown(p, revisionOf(t, p), tt.key, tt.value); err != nil {
			t.Fatal(err)
		}
		if got, want := readString(t, p), strings.Replace(body, tt.from, tt.to, 1); got != want {
			t.Errorf("%s:\n%q\nwant\n%q", tt.key, got, want)
		}
	}
	// A value in more than one line is left to the formatter.
	p := write(t, "[server]\nmemory = \"\"\"\n1G\"\"\"\n")
	if err := setKnown(p, revisionOf(t, p), "server.memory", "2G"); err != nil {
		t.Fatal(err)
	}
	if c, _, err := Load(p); err != nil || c.Server.Memory != "2G" {
		t.Errorf("%+v %v", c.Server, err)
	}
}

func readString(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Prepare makes what Set would write for several settings, without writing it.
func TestPrepare(t *testing.T) {
	p := write(t, fullExample)
	must(t, os.Chmod(p, 0o664))
	_, rev, _ := Load(p)
	w, err := Prepare(p, rev, map[string]string{"server.memory": "4G", "ui.mouse": "false"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); string(got) != fullExample || string(w.Old) != fullExample || w.Path != p || w.Mode != 0o664 {
		t.Fatalf("written, or not as it was: %+v", w)
	}
	c, _, err := parse(w.Data)
	if err != nil || c.Server.Memory != "4G" || c.UI.Mouse {
		t.Fatalf("%+v %v\n%s", c, err, w.Data)
	}
	if _, err := Prepare(p, rev, map[string]string{"server.memory": "4G", "updates.mode": "auto"}); err == nil {
		t.Error("a setting that cannot be changed yet")
	}
	if _, err := Prepare(p, "old", map[string]string{"server.memory": "4G"}); !errors.Is(err, ErrChanged) {
		t.Errorf("%v", err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestMemoryBytes(t *testing.T) {
	for s, want := range map[string]struct {
		n  uint64
		ok bool
	}{
		"512M": {512 << 20, true}, "6G": {6 << 30, true}, "": {0, false}, "0G": {0, false}, "lots": {0, false},
		"17179869183G": {17179869183 << 30, true}, "17179869184G": {0, false}, "99999999999999999999G": {0, false},
	} {
		if n, ok := MemoryBytes(s); n != want.n || ok != want.ok {
			t.Errorf("%q: %d %v, want %d %v", s, n, ok, want.n, want.ok)
		}
	}
}

// What is saved can always be read again: a file bigger than what is read is refused,
// in words, before anything is written.
func TestReplaceRefusesWhatCannotBeReadAgain(t *testing.T) {
	p := write(t, fullExample)
	_, rev, _ := Load(p)
	big := "[server]\nmemory = \"2G\"\n" + strings.Repeat("# a comment of the person\n", MaxFile/26+1)
	err := Replace(p, rev, []byte(big))
	var m interface{ Message() i18n.Message }
	if !errors.As(err, &m) || m.Message().Key != "config.too_big" {
		t.Fatalf("got %v", err)
	}
	if got, _ := os.ReadFile(p); string(got) != fullExample {
		t.Fatal("changed")
	}
}

func TestBackupsDirLineIgnoresPathSpelling(t *testing.T) {
	for _, dir := range []string{"/var/lib/mcsctl/backups/", "/var/lib//mcsctl/backups", "/var/lib/mcsctl/x/../backups"} {
		if got := backupsDir(dir); !strings.HasPrefix(got, "# dir") {
			t.Errorf("%q: %q", dir, got)
		}
	}
}

// set writes one setting without checking that the key is a known one.
func set(path string, base Revision, key, value string) error {
	w, err := prepare(path, base, map[string]string{key: value})
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, w.Data, w.Mode)
}

// setKnown writes one setting as the owner can: only a known key is accepted.
func setKnown(path string, base Revision, key, value string) error {
	w, err := Prepare(path, base, map[string]string{key: value})
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, w.Data, w.Mode)
}

func TestOldKeepKeysLoadWithTheDefault(t *testing.T) {
	c, ignored, err := parse([]byte("[backups]\nkeep_automatic = 5\nkeep_before_change = 7\n"))
	if err != nil || c.Backups.Keep != 3 || !slices.Equal(ignored, []string{"backups.keep_automatic", "backups.keep_before_change"}) {
		t.Fatalf("%d %q %v", c.Backups.Keep, ignored, err)
	}
}
