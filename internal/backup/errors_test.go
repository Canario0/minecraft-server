// SPDX-License-Identifier: GPL-3.0-only

package backup_test

import (
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

// The errors of backup say what the system said in the words of the person, never as it
// is. This test is outside the package because api will import backup.
func TestErrorsSayNoSystemText(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	_, writeErr := backup.Write(t.Context(), io.Discard, backup.Source{Dir: missing}, backup.Info{}, nil, nil)
	_, measureErr := backup.Measure(t.Context(), backup.Source{Dir: missing})
	_, checkErr := backup.Check(t.Context(), filepath.Join(missing, "x.tar.gz"), backup.Info{}, nil)
	extractErr := backup.ExtractWith(t.Context(), filepath.Join(missing, "x.tar.gz"), missing, -1, nil, backup.Disk{})
	for name, err := range map[string]error{"Write": writeErr, "Measure": measureErr, "Check": checkErr, "ExtractWith": extractErr} {
		if err == nil {
			t.Fatalf("%s: no error", name)
		}
		msgs := api.Messages(err)
		if len(msgs) == 0 {
			t.Fatalf("%s: no messages", name)
		}
		for _, m := range msgs {
			if !strings.HasPrefix(m.Key, "backup.") && m.Key != "error.path" {
				t.Errorf("%s: message %s %q", name, m.Key, m.Args)
			}
			if m.Key == "error.path" && (len(m.Args) != 2 || !i18n.IsReason(m.Args[1])) {
				t.Errorf("%s: error.path with %q", name, m.Args)
			}
			for _, lang := range []string{"en", "es"} {
				if text := i18n.New(lang).M(m); strings.Contains(text, "no such file") || strings.Contains(text, m.Key) {
					t.Errorf("%s: %s says %q", name, lang, text)
				}
			}
		}
	}
}
