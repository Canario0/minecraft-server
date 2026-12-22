// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"syscall"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
)

// stuck is a service whose Minecraft only obeys SIGTERM, after a stop that timed
// out.
func stuck(t *testing.T) (*machine, *running) {
	t.Helper()
	m := newMachine(t)
	m.install()
	m.writeConfig("[server]\nstop_timeout = \"1s\"\n")
	m.fake("ignore-stop", "")
	r := m.boot()
	r.until("running")
	wantKey(t, r.Stop(t.Context(), api.StopOptions{}), "supervisor.stop_timeout")
	return m, r
}

// next starts another service and tells whether it starts Minecraft.
func (m *machine) next(want bool) {
	m.t.Helper()
	m.fake("", "")
	r := m.boot()
	if want {
		r.until("running")
	} else if st := r.status(); st.Phase != "stopped" || r.d.ops.current() != "" {
		m.t.Errorf("%+v", st)
	}
}

func TestRestartAfterATimedOutStop(t *testing.T) {
	t.Parallel()
	t.Run("shutdown before the second half", func(t *testing.T) {
		m, r := stuck(t)
		restarted := make(chan error, 1)
		go func() { restarted <- r.Restart(t.Context(), api.StopOptions{}) }()
		eventually(t, "the restart", func() bool { return r.d.ops.current() == opRestart })
		eventually(t, "the stop is withdrawn", func() bool { return !m.state().Get().StoppedOnPurpose })
		r.shutdown()
		<-restarted
		m.next(true)
	})
	t.Run("the restart takes too long too", func(t *testing.T) {
		m, r := stuck(t)
		wantKey(t, r.Restart(t.Context(), api.StopOptions{}), "daemon.restart_late")
		r.shutdown()
		m.next(true)
	})
	t.Run("and then another stop", func(t *testing.T) {
		m, r := stuck(t)
		restarted, stopped := make(chan error, 1), make(chan error, 1)
		go func() { restarted <- r.Restart(t.Context(), api.StopOptions{}) }()
		eventually(t, "the stop is withdrawn", func() bool { return !m.state().Get().StoppedOnPurpose })
		go func() { stopped <- r.Stop(t.Context(), api.StopOptions{}) }()
		wantKey(t, <-restarted, "daemon.replaced")
		eventually(t, "the stop is remembered", func() bool { return m.state().Get().StoppedOnPurpose })
		r.shutdown()
		<-stopped
		m.next(false)
	})
}

// Whoever waits is told that it is late, and the restart goes on.
func TestLateRestartStillRestarts(t *testing.T) {
	t.Parallel()
	m, r := stuck(t)
	before := r.d.sup.Snapshot().PID
	wantKey(t, r.Restart(t.Context(), api.StopOptions{}), "daemon.restart_late")
	if st := r.status(); st.Phase != "stopping" || !st.StopOverdue {
		t.Errorf("%+v", st)
	}
	wantKey(t, r.Restart(t.Context(), api.StopOptions{}), "daemon.busy_restart")
	kill(t, before, syscall.SIGTERM)
	r.until("running")
	if s := r.d.sup.Snapshot(); s.PID == before {
		t.Errorf("%+v", s)
	}
	eventually(t, "the restart ends", func() bool { return r.d.ops.current() == "" })
	if st := m.state().Get(); st.StoppedOnPurpose || len(st.Crashes) != 0 {
		t.Errorf("%+v", st)
	}
}

func TestStopAfterALateRestart(t *testing.T) {
	t.Parallel()
	m, r := stuck(t)
	wantKey(t, r.Restart(t.Context(), api.StopOptions{}), "daemon.restart_late")
	stopped := make(chan error, 1)
	go func() { stopped <- r.Stop(t.Context(), api.StopOptions{}) }()
	eventually(t, "the stop is remembered", func() bool { return m.state().Get().StoppedOnPurpose })
	kill(t, r.d.sup.Snapshot().PID, syscall.SIGTERM)
	must(t, <-stopped)
	if st := r.status(); st.Phase != "stopped" || r.d.ops.current() != "" {
		t.Errorf("%+v", st)
	}
}

func TestKillHelpsARestart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.fake("ignore-stop", "")
	r := m.boot()
	r.until("running")
	before := r.d.sup.Snapshot().PID
	restarted := make(chan error, 1)
	go func() { restarted <- r.Restart(t.Context(), api.StopOptions{ID: "mine"}) }()
	r.until("stopping")
	must(t, r.Kill(t.Context(), api.KillOptions{Started: r.status().Started, Restart: "mine"}))
	must(t, <-restarted)
	if s := r.d.sup.Snapshot(); s.PID == before || r.status().Phase != "running" {
		t.Errorf("%+v", s)
	}
	if m.state().Get().StoppedOnPurpose {
		t.Error("remembered as a stop")
	}
}
