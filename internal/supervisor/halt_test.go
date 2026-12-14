package supervisor

import (
	"context"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestHalt(t *testing.T) {
	h := newHarness(t, "normal")
	must(t, h.Halt(t.Context())) // nothing to do
	h.running()
	must(t, h.Halt(t.Context()))
	if s := h.Snapshot(); s.Phase != Stopped || s.PID != 0 {
		t.Errorf("%+v", s)
	}
	if h.store.Get().StoppedOnPurpose || !h.AutoStart() {
		t.Error("it was remembered")
	}
	must(t, h.Stop(t.Context()))
	if !h.store.Get().StoppedOnPurpose {
		t.Error("the stop was not remembered")
	}
	must(t, h.Halt(t.Context())) // the last one wins, also with nothing to stop
	if h.store.Get().StoppedOnPurpose {
		t.Error("the stop was not withdrawn")
	}
	if s := h.Snapshot(); s.Phase != Stopped || s.Reason.Key != "" {
		t.Errorf("%+v", s)
	}
}

func TestStopAfterHaltIsRememberedAtOnce(t *testing.T) {
	h := newHarness(t, "ignore-stop")
	h.running()
	halted, stopped := make(chan error, 1), make(chan error, 1)
	go func() { halted <- h.Halt(t.Context()) }()
	h.until(Stopping)
	go func() { stopped <- h.Stop(t.Context()) }()
	eventually(t, "the stop is remembered", func() bool { return h.store.Get().StoppedOnPurpose })
	if h.Snapshot().Phase != Stopping {
		t.Errorf("%+v", h.Snapshot())
	}
	must(t, h.Kill())
	must(t, <-halted)
	must(t, <-stopped)
}

// stuck is a server that does not obey the console, only SIGTERM, with a stop that
// timed out. From then on there is time.
func stuck(t *testing.T) *harness {
	t.Helper()
	var patient atomic.Bool
	h := newHarness(t, "ignore-stop", func(o *Options) {
		o.StopTimeout = func() time.Duration {
			if patient.Load() {
				return patience
			}
			return 10 * time.Millisecond
		}
	})
	h.running()
	wantErr(t, h.Stop(t.Context()), ErrStopTimeout)
	h.remembered(true)
	patient.Store(true)
	return h
}

// remembered waits until the state says that the server is stopped on purpose, or
// that it is not.
func (h *harness) remembered(want bool) {
	h.t.Helper()
	eventually(h.t, "the request is saved", func() bool { return h.store.Get().StoppedOnPurpose == want })
}

func (h *harness) wantRemembered(want bool) {
	h.t.Helper()
	if got := h.store.Get().StoppedOnPurpose; got != want || h.AutoStart() == want {
		h.t.Errorf("stopped on purpose %v, want %v; starts by itself: %v", got, want, h.AutoStart())
	}
}

func TestHaltWithdrawsAPendingStop(t *testing.T) {
	t.Run("then shutdown", func(t *testing.T) {
		h := stuck(t)
		halted := make(chan error, 1)
		go func() { halted <- h.Halt(t.Context()) }()
		h.remembered(false) // before Minecraft ends
		must(t, h.Shutdown(t.Context()))
		must(t, <-halted)
		h.wantRemembered(false)
	})
	t.Run("then it ends later", func(t *testing.T) {
		h := stuck(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel() // the one who asked does not wait
		wantErr(t, h.Halt(ctx), context.Canceled)
		must(t, syscall.Kill(h.pid(), syscall.SIGTERM))
		h.until(Stopped)
		h.wantRemembered(false)
	})
}

func TestStopAfterHaltThenShutdown(t *testing.T) {
	h := stuck(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 3 { // the last one wins
		wantErr(t, h.Halt(ctx), context.Canceled)
		wantErr(t, h.Stop(ctx), context.Canceled)
	}
	must(t, h.Shutdown(t.Context()))
	h.wantRemembered(true)
}

func TestHaltThatCannotBeSaved(t *testing.T) {
	h := stuck(t)
	h.breakState()
	halted := make(chan error, 1)
	go func() { halted <- h.Halt(t.Context()) }()
	must(t, syscall.Kill(h.pid(), syscall.SIGTERM))
	err := <-halted
	if err == nil {
		t.Fatal("no error")
	}
	wantReason(t, reasonOf(err), "the server was not started because the state could not be saved", "no se ha arrancado")
	h.until(Stopped)
	if got := h.Snapshot().Reason.Key; got != "supervisor.start_unsaved" {
		t.Errorf("reason %q", got)
	}
	must(t, os.Mkdir(h.stateDir, 0o755))
}

func TestKillDuringHaltIsNotAStop(t *testing.T) {
	h := stuck(t)
	halted := make(chan error, 1)
	go func() { halted <- h.Halt(t.Context()) }()
	h.remembered(false)
	must(t, h.Kill())
	must(t, <-halted)
	h.wantRemembered(false)
}

// Nobody is restarting any more, so it is a request of its own.
func TestKillAfterHaltGaveUpIsAStop(t *testing.T) {
	h := stuck(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	wantErr(t, h.Halt(ctx), context.Canceled)
	must(t, h.Kill())
	h.until(Stopped)
	h.wantRemembered(true)
}
