// SPDX-License-Identifier: GPL-3.0-only

package settings

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

func TestCatalog(t *testing.T) {
	var keys []string
	for _, it := range Catalog {
		keys = append(keys, it.Key)
	}
	want := []string{
		"server.memory", "server.stop_timeout", "server.warn_players", "logs.keep_days",
		"backups.every", "backups.keep", "backups.warn_players", "backups.stop_server",
		"updates.auto_mods", "updates.check_every", "updates.window", "updates.start_timeout",
		"max-players", "white-list", "motd", "difficulty", "gamemode", "server-port", "online-mode",
		"view-distance", "simulation-distance",
		"ui.language", "ui.mouse",
	}
	if !slices.Equal(keys, want) {
		t.Errorf("keys %v", keys)
	}
	var groups []string
	for _, it := range Catalog {
		if len(groups) == 0 || groups[len(groups)-1] != it.Group {
			groups = append(groups, it.Group)
		}
	}
	if want := []string{Server, Backups, Updates, Minecraft, Performance, Interface}; !slices.Equal(groups, want) {
		t.Errorf("groups %v, want %v, each one together", groups, want)
	}
	for key, value := range map[string]string{"simulation-distance": "10", "online-mode": "true"} {
		if it, _ := Find(key); it.Default != value || !it.Restart {
			t.Errorf("%s: %+v", key, it)
		}
	}
	if it, _ := Find("online-mode"); it.Kind != Bool {
		t.Errorf("online-mode: %+v", it)
	}
	for _, key := range []string{"hardcore", "allow-flight", "spawn-protection"} {
		if _, ok := Find(key); ok {
			t.Errorf("%s is not for the settings", key)
		}
	}
	for key, limits := range map[string][2]int{"max-players": {1, 1000}, "view-distance": {3, 32}, "simulation-distance": {3, 32}, "server-port": {1024, 65535}} {
		if it, ok := Find(key); !ok || it.Kind != Int || it.Min != limits[0] || it.Max != limits[1] {
			t.Errorf("%s: %+v", key, it)
		}
	}
	for key, choices := range map[string]string{
		"difficulty": "peaceful easy normal hard", "gamemode": "survival creative adventure spectator", "ui.language": "auto en es",
	} {
		if it, _ := Find(key); it.Kind != Choice || strings.Join(it.Choices, " ") != choices {
			t.Errorf("%s: %+v", key, it)
		}
	}
	for _, it := range Catalog {
		properties := it.File == Properties
		if properties == strings.Contains(it.Key, ".") || it.File != Properties && it.File != Config {
			t.Errorf("%s is in %q", it.Key, it.File)
		}
		if err := it.Check(it.Default, 8<<30); properties && err != nil || !properties && it.Default != "" {
			t.Errorf("%s: default %q, %v", it.Key, it.Default, err)
		}
		if it.Restart != (properties || it.Key == "server.memory") {
			t.Errorf("%s: restart %v", it.Key, it.Restart)
		}
		for _, lang := range []string{"en", "es"} {
			p := i18n.New(lang)
			if k := GroupLabel(it.Group); p.T(k) == k {
				t.Errorf("the group of %s has no name in %s", it.Key, lang)
			}
			if p.T(it.Label) == it.Label {
				t.Errorf("%s has no name in %s", it.Key, lang)
			}
			for _, c := range it.Choices {
				if k := it.ChoiceLabel(c); p.T(k) == k {
					t.Errorf("%s=%s has no name in %s", it.Key, c, lang)
				}
			}
		}
	}
	if _, ok := Find("updates.mode"); ok {
		t.Error("a setting of a later version")
	}
	if _, ok := Find("pvp"); ok {
		t.Error("pvp is a game rule")
	}
}

func check(t *testing.T, key, value string) error {
	t.Helper()
	it, ok := Find(key)
	if !ok {
		t.Fatalf("no %s", key)
	}
	return it.Check(value, 8<<30)
}

func TestBackupsGroup(t *testing.T) {
	var groups []string
	for _, it := range Catalog {
		if len(groups) == 0 || groups[len(groups)-1] != it.Group {
			groups = append(groups, it.Group)
		}
	}
	if want := []string{"server", "backups", "updates", "minecraft", "performance", "interface"}; !slices.Equal(groups, want) {
		t.Errorf("groups %v, want %v", groups, want)
	}
	if _, ok := Find("backups.dir"); ok {
		t.Error("backups.dir is not in the catalog")
	}
	for _, key := range []string{"backups.keep"} {
		for v, ok := range map[string]bool{"0": false, "1": true, "100": true, "101": false} {
			if err := check(t, key, v); (err == nil) != ok {
				t.Errorf("%s=%s: %v", key, v, err)
			}
		}
	}
	for _, key := range []string{"backups.every", "backups.warn_players"} {
		if err := check(t, key, "0s"); err != nil {
			t.Errorf("%s=0s: %v", key, err)
		}
		if err := check(t, key, "500ms"); err == nil {
			t.Errorf("%s=500ms accepted", key)
		}
	}
	if err := check(t, "backups.stop_server", "maybe"); err == nil {
		t.Error("maybe accepted")
	}
	for _, it := range Catalog {
		if it.Group == Backups && it.Restart {
			t.Errorf("%s asks for a restart", it.Key)
		}
	}
}

func TestCheck(t *testing.T) {
	for _, tt := range []struct{ key, value string }{
		{"max-players", "0"}, {"max-players", "1001"}, {"max-players", "ten"}, {"max-players", " 5"},
		{"max-players", "+5"}, {"max-players", "05"}, {"motd", "caf\xe9"}, {"motd", strings.Repeat("x", 121)},
		{"server-port", "80"}, {"server-port", "65536"}, {"view-distance", "2"},
		{"motd", "a\nb"}, {"motd", "a\x1bb"}, {"motd", strings.Repeat("é", 121)},
		{"difficulty", "extreme"}, {"gamemode", "Creative"},
		{"white-list", "yes"}, {"ui.mouse", "maybe"},
		{"server.memory", "lots"}, {"server.memory", ""},
		{"server.stop_timeout", "soon"}, {"server.stop_timeout", "2h"},
		{"ui.language", "fr"},
	} {
		err := check(t, tt.key, tt.value)
		var m interface{ Message() i18n.Message }
		if err == nil || !errors.As(err, &m) || !strings.Contains(i18n.New("en").M(m.Message()), tt.key) {
			t.Errorf("%s=%q: %v", tt.key, tt.value, err)
		}
	}
	for _, tt := range []struct{ key, value string }{
		{"max-players", "1"}, {"max-players", "1000"}, {"server-port", "25565"}, {"view-distance", "32"},
		{"motd", "Café ☕ " + strings.Repeat("x", 113)}, {"motd", ""},
		{"difficulty", "hard"}, {"gamemode", "spectator"}, {"white-list", "false"}, {"ui.mouse", "true"},
		{"server.memory", "6G"}, {"server.memory", "8G"}, {"server.stop_timeout", "90s"}, {"server.warn_players", "0s"},
		{"ui.language", "es"},
	} {
		if err := check(t, tt.key, tt.value); err != nil {
			t.Errorf("%s=%q: %v", tt.key, tt.value, err)
		}
	}
}

func TestTooMuchMemory(t *testing.T) {
	it, _ := Find("server.memory")
	err := it.Check("8G", 4<<30)
	var m interface{ Message() i18n.Message }
	if !errors.As(err, &m) || m.Message().Key != "settings.too_much_memory" || !strings.Contains(err.Error(), "4 GB") {
		t.Errorf("more than the machine: %v", err)
	}
	if err := it.Check("8G", 0); err != nil {
		t.Errorf("without knowing the machine: %v", err)
	}
}

func TestUnknownSetting(t *testing.T) {
	err := Unknown("nope")
	text := err.Error()
	for _, it := range Catalog {
		if !strings.Contains(text, it.Key) {
			t.Errorf("%q does not list %s", text, it.Key)
		}
	}
}

func TestOpens(t *testing.T) {
	for _, c := range []struct{ key, value, want string }{
		{"online-mode", "false", "settings.opens.online-mode"},
		{"white-list", "false", "settings.opens.white-list"},
		{"online-mode", "true", ""},
		{"white-list", "true", ""},
		{"motd", "false", ""},
	} {
		if got := Opens(c.key, c.value); got != c.want {
			t.Errorf("Opens(%s, %s) = %q, want %q", c.key, c.value, got, c.want)
		}
	}
	got := Opened(map[string]string{"online-mode": "true", "white-list": "false"}, map[string]string{"online-mode": "false", "white-list": "false"})
	if len(got) != 1 || got[0] != "settings.opens.online-mode" {
		t.Errorf("only what turns off: %q", got)
	}
	if got := Opened(map[string]string{"white-list": "true"}, map[string]string{}); got != nil {
		t.Errorf("a setting that is not there: %q", got)
	}
}

func TestTooMuchMemoryNeverShowsTheRefusedValue(t *testing.T) {
	it, _ := Find("server.memory")
	err := it.Check("8G", 8<<30-1<<20)
	var m interface{ Message() i18n.Message }
	if !errors.As(err, &m) {
		t.Fatalf("not refused: %v", err)
	}
	for _, lang := range []string{"en", "es"} {
		if text := i18n.New(lang).M(m.Message()); strings.Contains(text, "tiene 8 GB") || strings.Contains(text, "has 8 GB") {
			t.Errorf("%s: %q", lang, text)
		}
	}
}

func TestUpdatesInTheCatalog(t *testing.T) {
	var keys []string
	for _, it := range Catalog {
		if it.Group == Updates {
			keys = append(keys, it.Key)
		}
	}
	want := []string{"updates.auto_mods", "updates.check_every", "updates.window", "updates.start_timeout"}
	if !slices.Equal(keys, want) {
		t.Errorf("keys %v", keys)
	}
	kinds := []Kind{Bool, Duration, Text, Duration}
	for i, k := range want {
		if it, _ := Find(k); it.Kind != kinds[i] || it.File != Config {
			t.Errorf("%s: %+v", k, it)
		}
	}
	it, _ := Find("updates.window")
	var pe interface{ Message() i18n.Message }
	if err := it.Check("4-6", 0); !errors.As(err, &pe) || pe.Message().Key != "config.bad_window" {
		t.Errorf("%v", err)
	}
	if err := it.Check("04:00-06:00", 0); err != nil {
		t.Error(err)
	}
}
