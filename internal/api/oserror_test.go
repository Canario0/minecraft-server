package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

func TestErrorsOfTheSystemWithoutAMessageAreTranslated(t *testing.T) {
	tests := []struct {
		err    error
		en, es string
	}{
		{fmt.Errorf("place: %w", &fs.PathError{Op: "mkdir", Path: "/var/lib/mcsctl/minecraft/libraries", Err: syscall.EROFS}),
			"/var/lib/mcsctl/minecraft/libraries: the file system is read-only",
			"/var/lib/mcsctl/minecraft/libraries: el sistema de archivos es de solo lectura"},
		{fmt.Errorf("sync: %w", syscall.ENOSPC), "no space is left on the disk", "no queda espacio en el disco"},
		{errors.New("something else"), "something else", "something else"},
	}
	for _, tt := range tests {
		if got := Text(i18n.New("en"), tt.err); got != tt.en {
			t.Errorf("%v in en: got %q, want %q", tt.err, got, tt.en)
		}
		if got := Text(i18n.New("es"), tt.err); got != tt.es {
			t.Errorf("%v in es: got %q, want %q", tt.err, got, tt.es)
		}
	}
}

// A connection to the service that fails in an unusual way is said in the words of the
// person.
func TestAnUnusualDialErrorIsTranslated(t *testing.T) {
	err := transportError(t.Context(), &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.EAGAIN)})
	msgs := Messages(err)
	if len(msgs) != 1 || msgs[0].Key != "api.cannot_connect" || !i18n.IsReason(msgs[0].Args[0]) {
		t.Fatalf("got %+v", msgs)
	}
	if text := Text(i18n.New("es"), err); strings.Contains(text, "connect:") || strings.Contains(text, "temporarily") {
		t.Errorf("the person would be told %q", text)
	}
}

// The biggest config.toml that is read can be saved: its request is not refused for its
// size, with the quotes and the line ends that JSON escapes.
func TestTheBiggestSettingsFileFitsInARequest(t *testing.T) {
	content := strings.Repeat("a = \"b\"\n", config.MaxFile/8)
	data, err := json.Marshal(SettingsFile{Name: SettingsConfig, Revision: strings.Repeat("0", 64), Content: content})
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > maxBody {
		t.Errorf("a file of %d bytes takes a request of %d, more than %d", len(content), len(data), maxBody)
	}
}
