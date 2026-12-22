// SPDX-License-Identifier: GPL-3.0-only

package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLoadStrict(t *testing.T) {
	tests := []struct{ name, body, want string }{
		{"fractional integer", "[logs]\nkeep_days = 0.5\n", "logs.keep_days"},
		{"fractional keep", "[backups]\nkeep = 2.5\n", "backups.keep"},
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

func TestSetBesideCaseVariantKey(t *testing.T) {
	// The case variant is ignored, so the lowercase key that Set adds is the one
	// that applies.
	p := write(t, "[logs]\nKeep_Days = 3\n")
	if err := set(p, revisionOf(t, p), "logs.keep_days", "5"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	c, ignored, err := parse(data)
	if err != nil || c.Logs.KeepDays != 5 || !slices.Equal(ignored, []string{"logs.Keep_Days"}) {
		t.Fatalf("%d %q %v:\n%s", c.Logs.KeepDays, ignored, err, data)
	}
}

func TestSetOnInlineTable(t *testing.T) {
	body := "server = { memory = \"4G\" }\n"
	p := write(t, body)
	err := setKnown(p, revisionOf(t, p), "server.stop_timeout", "60s")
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

func TestSetQuotesStrings(t *testing.T) {
	p := write(t, fullExample)
	dir := "/srv/\"odd\" \\dir/é"
	if err := set(p, revisionOf(t, p), "backups.dir", dir); err != nil {
		t.Fatal(err)
	}
	c, _, err := Load(p)
	if err != nil || c.Backups.Dir != dir {
		t.Fatalf("got %q, %v", c.Backups.Dir, err)
	}
	// It would put lines of its own in the texts that name the folder.
	if err := set(p, revisionOf(t, p), "backups.dir", "/srv/b\nExecStart=/x"); err == nil {
		t.Error("a line break in backups.dir")
	}
}

func revisionOf(t *testing.T, p string) Revision {
	t.Helper()
	_, rev, _ := Load(p) // the revision is returned even when the content is invalid
	return rev
}
