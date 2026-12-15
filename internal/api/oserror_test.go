package api

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall"
	"testing"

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
