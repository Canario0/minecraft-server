// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mcout"
	"github.com/Canario0/minecraft-server/internal/state"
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

// A service that did not hear the failed start of a change to mods names its culprit from
// state.json while Minecraft stays stopped, in the warning too.
func TestStatusNamesTheCulpritOfAFailedChange(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	blamed := []state.Blamed{{File: "foo.jar", Name: "foo", Reason: mcout.Crashed, Offer: true}}
	m.saveState(func(s *state.State) {
		stoppedNow(t)(s)
		s.ModsFailed = &state.ModsFailure{Failure: state.Failure{Reason: []i18n.Message{{Key: "update.failed"}}, Blamed: blamed}, Down: true}
	})
	r := m.boot()
	st := r.until("stopped")
	en := i18n.New("en")
	down := slices.ContainsFunc(st.Warnings, func(w i18n.Message) bool {
		return w.Key == "mods.blamed_failed" && strings.Contains(en.M(w), en.M(blamed[0].Message()))
	})
	if !slices.Equal(st.Blamed, blamed) || !down {
		t.Errorf("status %+v %+v", st.Blamed, st.Warnings)
	}
	must(t, r.d.state.Update(func(s *state.State) { s.ModsFailed = nil }))
	if st := r.status(); st.Blamed != nil || hasWarning(st, "mods.blamed_failed") {
		t.Errorf("once it runs: %+v %+v", st.Blamed, st.Warnings)
	}
}
