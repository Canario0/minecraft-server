package instance

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

func TestBaseline(t *testing.T) {
	dir := t.TempDir()
	if err := ApplyBaseline(dir); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"white-list": "true", "enforce-whitelist": "true", "enable-rcon": "false",
		"enable-query": "false", "hide-online-players": "true",
		"enforce-secure-profile": "false", "op-permission-level": "2",
	}
	for k, v := range want {
		if got, err := Property(dir, k); err != nil || got != v {
			t.Errorf("%s = %q, %v; want %q", k, got, err, v)
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, "server.properties"))
	if n := len(parseMust(t, data)); n != len(want) {
		t.Errorf("%d keys, want only the %d of the baseline", n, len(want))
	}
}

func TestBaselineKeepsExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.properties")
	os.WriteFile(path, []byte("motd=mine\n"), 0o644)
	if err := ApplyBaseline(dir); !errors.Is(err, os.ErrExist) {
		t.Fatalf("err = %v, want ErrExist", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "motd=mine\n" {
		t.Errorf("file changed: %q", data)
	}
}

func parseMust(t *testing.T, data []byte) map[string]string {
	t.Helper()
	p, err := parseProperties(data)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBaselineErrorsAreTranslatable(t *testing.T) {
	err := ApplyBaseline(filepath.Join(t.TempDir(), "missing"))
	var m interface{ Message() i18n.Message }
	if !errors.As(err, &m) || m.Message().Key != "instance.cannot_write" {
		t.Fatalf("err = %T %v", err, err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Error("cause lost")
	}
}
