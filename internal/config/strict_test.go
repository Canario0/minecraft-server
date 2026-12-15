package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadStrict(t *testing.T) {
	tests := []struct{ name, body, want string }{
		{"wrong case key", "[logs]\nKeep_Days = 3\n", "logs.Keep_Days"},
		{"wrong case table", "[Logs]\nkeep_days = 3\n", "Logs"},
		{"empty unknown table", "[logz]\n", "logz"},
		{"unknown top-level key", "foo = 1\n", "foo"},
		{"unknown nested table", "[logs.sub]\n", "logs.sub"},
		{"fractional integer", "[logs]\nkeep_days = 0.5\n", "logs.keep_days"},
		{"fractional keep", "[backups]\nkeep_automatic = 2.5\n", "backups.keep_automatic"},
		{"bare number duration", "[server]\nstop_timeout = 300\n", "server.stop_timeout"},
		{"duration without unit", "[server]\nstop_timeout = \"300\"\n", "server.stop_timeout"},
		{"relative backup dir", "[backups]\ndir = \"backups\"\n", "backups.dir"},
		{"empty backup dir", "[backups]\ndir = \"\"\n", "backups.dir"},
		{"zero memory", "[server]\nmemory = \"0G\"\n", "server.memory"},
		{"zero padded memory", "[server]\nmemory = \"00M\"\n", "server.memory"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := Load(write(t, tt.body))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestSetCaseVariantKeyFails(t *testing.T) {
	// Without strict key names Set would add a second, lowercase key that
	// Load ignores in favour of the first.
	body := "[logs]\nKeep_Days = 3\n"
	p := write(t, body)
	err := Set(p, revisionOf(t, p), "logs.keep_days", "5")
	if err == nil {
		t.Fatal("expected an error")
	}
	if got, _ := os.ReadFile(p); string(got) != body {
		t.Fatalf("file was modified:\n%s", got)
	}
}

func TestSetOnInlineTable(t *testing.T) {
	body := "server = { memory = \"4G\" }\n"
	p := write(t, body)
	err := Set(p, revisionOf(t, p), "server.stop_timeout", "60s")
	if err == nil {
		t.Fatal("expected a clear error for an inline table")
	}
	if !strings.Contains(err.Error(), "server") || !strings.Contains(err.Error(), "inline") {
		t.Errorf("unclear error: %v", err)
	}
	if got, _ := os.ReadFile(p); string(got) != body {
		t.Fatalf("file was modified:\n%s", got)
	}
}

func TestCreateValidates(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	c := Default()
	c.Server.Memory = "lots"
	if err := Create(p, c); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("file was written: %v", err)
	}
}

func TestCreateQuotesStrings(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	c := Default()
	c.Backups.Dir = "/srv/\"odd\" \\dir/é\ttab"
	if err := Create(p, c); err != nil {
		t.Fatal(err)
	}
	got, _, err := Load(p)
	if err != nil || got != c {
		t.Fatalf("got %+v, %v; want %+v", got, err, c)
	}
}

func TestSetQuotesStrings(t *testing.T) {
	p := write(t, fullExample)
	dir := "/srv/\"odd\" \\dir/é\x01"
	if err := Set(p, revisionOf(t, p), "backups.dir", dir); err != nil {
		t.Fatal(err)
	}
	c, _, err := Load(p)
	if err != nil || c.Backups.Dir != dir {
		t.Fatalf("got %q, %v", c.Backups.Dir, err)
	}
}

func revisionOf(t *testing.T, p string) Revision {
	t.Helper()
	_, rev, _ := Load(p) // the revision is returned even when the content is invalid
	return rev
}
