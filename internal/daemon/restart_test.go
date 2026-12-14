package daemon

import (
	"syscall"
	"testing"
)

// stuck is a service whose Minecraft only obeys SIGTERM, after a stop that timed
// out.
func stuck(t *testing.T) (*machine, *running) {
	t.Helper()
	m := newMachine(t)
	m.install()
	m.writeConfig("[server]\nstop_timeout = \"1s\"\n")
	t.Setenv("FAKE_MODE", "ignore-stop")
	r := m.boot()
	r.until("running")
	wantKey(t, r.Stop(t.Context()), "supervisor.stop_timeout")
	return m, r
}

// next starts another service and tells whether it starts Minecraft.
func (m *machine) next(want bool) {
	m.t.Helper()
	m.t.Setenv("FAKE_MODE", "")
	r := m.boot()
	if want {
		r.until("running")
	} else if st := r.status(); st.Phase != "stopped" || r.d.ops.current() != "" {
		m.t.Errorf("%+v", st)
	}
}

func TestRestartAfterATimedOutStop(t *testing.T) {
	t.Run("shutdown before the second half", func(t *testing.T) {
		m, r := stuck(t)
		restarted := make(chan error, 1)
		go func() { restarted <- r.Restart(t.Context()) }()
		eventually(t, "the restart", func() bool { return r.d.ops.current() == opRestart })
		eventually(t, "the stop is withdrawn", func() bool { return !m.state().Get().StoppedOnPurpose })
		r.shutdown()
		<-restarted
		m.next(true)
	})
	t.Run("the restart times out too", func(t *testing.T) {
		m, r := stuck(t)
		wantKey(t, r.Restart(t.Context()), "supervisor.stop_timeout")
		must(t, syscall.Kill(r.d.sup.Snapshot().PID, syscall.SIGTERM))
		r.until("stopped")
		r.shutdown()
		m.next(true)
	})
	t.Run("and then another stop", func(t *testing.T) {
		m, r := stuck(t)
		restarted, stopped := make(chan error, 1), make(chan error, 1)
		go func() { restarted <- r.Restart(t.Context()) }()
		eventually(t, "the stop is withdrawn", func() bool { return !m.state().Get().StoppedOnPurpose })
		go func() { stopped <- r.Stop(t.Context()) }()
		wantKey(t, <-restarted, "daemon.replaced")
		eventually(t, "the stop is remembered", func() bool { return m.state().Get().StoppedOnPurpose })
		r.shutdown()
		<-stopped
		m.next(false)
	})
}

func TestKillHelpsARestart(t *testing.T) {
	m := newMachine(t)
	m.install()
	m.writeConfig("[server]\nstop_timeout = \"1s\"\n")
	t.Setenv("FAKE_MODE", "ignore-stop")
	r := m.boot()
	r.until("running")
	before := r.d.sup.Snapshot().PID
	wantKey(t, r.Stop(t.Context()), "supervisor.stop_timeout") // only then can a person force it
	m.writeConfig("[server]\nstop_timeout = \"1000s\"\n")
	restarted := make(chan error, 1)
	go func() { restarted <- r.Restart(t.Context()) }()
	eventually(t, "the stop is withdrawn", func() bool { return !m.state().Get().StoppedOnPurpose })
	must(t, r.Kill(t.Context(), r.status().Since))
	must(t, <-restarted)
	if s := r.d.sup.Snapshot(); s.PID == before || r.status().Phase != "running" {
		t.Errorf("%+v", s)
	}
	if m.state().Get().StoppedOnPurpose {
		t.Error("remembered as a stop")
	}
}
