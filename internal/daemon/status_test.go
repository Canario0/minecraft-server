package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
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

func TestStatusDoesNotWaitForASettingsSave(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig(commented)
	r := m.boot()
	r.until("running")
	must(t, r.set("max-players", "10"))
	want := []string{"max-players"}
	if st := r.status(); !slices.Equal(st.Pending, want) {
		t.Fatalf("pending %v", st.Pending)
	}
	r.d.settings.edit.Lock()
	defer r.d.settings.edit.Unlock()
	got := make(chan []string, 1)
	go func() { got <- r.d.Status(false).Pending }()
	select {
	case p := <-got:
		if !slices.Equal(p, want) {
			t.Errorf("pending %v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Status waits for the settings lock")
	}
}

func TestStatusForgetsThePendingListWhenMinecraftStops(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.writeConfig(commented)
	r := m.boot()
	r.until("running")
	must(t, r.set("max-players", "10"))
	if st := r.status(); !slices.Equal(st.Pending, []string{"max-players"}) {
		t.Fatalf("pending %v", st.Pending)
	}
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	if st := r.status(); st.Pending != nil {
		t.Fatalf("pending while stopped %v", st.Pending)
	}
	if last := r.d.settings.pending.Load(); last != nil {
		t.Errorf("cached %v", *last)
	}
}
