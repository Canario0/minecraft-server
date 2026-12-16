package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

// RCON opens a port with a password that mcsctl does not need, so the status says so.
func TestRconIsWarned(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		properties string
		warned     bool
	}{
		"on":      {"enable-rcon=true\n", true},
		"upper":   {"enable-rcon=TRUE\n", true},
		"off":     {"enable-rcon=false\n", false},
		"missing": {"motd=hello\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.install()
			r := m.boot()
			r.until("running")
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "server.properties"), []byte(tt.properties), 0o600))
			st := r.status()
			got := false
			for _, w := range st.Warnings {
				got = got || w.Key == "daemon.rcon_on"
			}
			if got != tt.warned {
				t.Errorf("warnings %v, want rcon %v", st.Warnings, tt.warned)
			}
		})
	}
}
