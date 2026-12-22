// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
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
		h.haltAndLeave()
		must(t, syscall.Kill(h.pid(), syscall.SIGTERM))
		h.until(Stopped)
		h.wantRemembered(false)
	})
}

// haltAndLeave is a Halt whose caller does not wait.
func (h *harness) haltAndLeave() {
	h.t.Helper()
	ctx, cancel := context.WithCancel(h.t.Context())
	defer cancel()
	halted := make(chan error, 1)
	go func() { halted <- h.Halt(ctx) }()
	h.remembered(false)
	cancel()
	wantErr(h.t, <-halted, context.Canceled)
}

func TestStopAfterHaltThenShutdown(t *testing.T) {
	h := stuck(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 3 { // the last one wins
		h.haltAndLeave()
		wantErr(t, h.Stop(ctx), context.Canceled)
		h.remembered(true)
	}
	wantErr(t, h.Halt(ctx), context.Canceled) // too late to count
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

// It depends on who does it, and not on whether a Halt waits.
func TestKillDuringHalt(t *testing.T) {
	for _, again := range []bool{false, true} {
		h := stuck(t)
		halted := make(chan error, 1)
		go func() { halted <- h.Halt(t.Context()) }()
		h.remembered(false)
		if k, err := h.KillIf(func(Snapshot) (bool, error) { return again, nil }, nil); err != nil || k.Outcome(t.Context()) != Forced {
			t.Errorf("%+v %v", k, err)
		}
		must(t, <-halted)
		h.wantRemembered(!again)
	}
}

// Who asks for a Halt learns when it is accepted, and only then, before it is waited for.
func TestHaltSaysWhenItIsAccepted(t *testing.T) {
	h := newHarness(t, "ignore-stop")
	h.running()
	var accepted atomic.Int32
	halted := make(chan error, 1)
	go func() { halted <- h.HaltThen(t.Context(), func() { accepted.Add(1) }) }()
	h.until(Stopping)
	eventually(t, "it is accepted", func() bool { return accepted.Load() == 1 })
	go h.Shutdown(context.Background())
	eventually(t, "it shuts down", func() bool { return errors.Is(h.Start(t.Context()), ErrShuttingDown) })
	wantErr(t, h.HaltThen(t.Context(), func() { accepted.Add(1) }), ErrShuttingDown)
	if n := accepted.Load(); n != 1 {
		t.Errorf("accepted %d times", n)
	}
	h.Kill()
	<-halted
}

// Until who asked for a Halt has noted that it was accepted, a Stop is not accepted: what
// they note comes in the order in which it happened.
func TestAStopWaitsUntilTheHaltIsNoted(t *testing.T) {
	h := newHarness(t, "ignore-stop")
	h.running()
	noting, noted := make(chan struct{}), make(chan struct{})
	halted, stopped := make(chan error, 1), make(chan error, 1)
	go func() { halted <- h.HaltThen(t.Context(), func() { close(noting); <-noted }) }()
	<-noting
	go func() { stopped <- h.Stop(t.Context()) }()
	time.Sleep(200 * time.Millisecond)
	if h.store.Get().StoppedOnPurpose {
		t.Error("the stop was accepted before the Halt was noted")
	}
	close(noted)
	eventually(t, "the stop is remembered", func() bool { return h.store.Get().StoppedOnPurpose })
	must(t, h.Kill())
	<-halted
	<-stopped
}

// A force is noted in its order too: after a Halt that was accepted before it, and before
// a Stop that comes after it.
func TestAForceIsNotedInItsOrder(t *testing.T) {
	h := newHarness(t, "ignore-stop")
	h.running()
	var mu sync.Mutex
	var order []string
	note := func(what string) {
		mu.Lock()
		order = append(order, what)
		mu.Unlock()
	}
	noting, noted := make(chan struct{}), make(chan struct{})
	halted, killed, stopped := make(chan error, 1), make(chan error, 1), make(chan error, 1)
	go func() {
		halted <- h.HaltThen(t.Context(), func() { close(noting); <-noted; note("halt") })
	}()
	<-noting
	forcing, forced := make(chan struct{}), make(chan struct{})
	go func() {
		_, err := h.KillIf(func(Snapshot) (bool, error) { return false, nil }, func(k Killing) {
			close(forcing)
			k.Outcome(t.Context())
			<-forced
			note("kill")
		})
		killed <- err
	}()
	time.Sleep(200 * time.Millisecond)
	select {
	case <-forcing:
		t.Error("the force was noted before the Halt that came first")
	default:
	}
	close(noted)
	<-forcing
	go func() { stopped <- h.StopThen(t.Context(), func() { note("stop") }) }()
	time.Sleep(200 * time.Millisecond)
	close(forced)
	must(t, <-killed)
	<-halted
	<-stopped
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(order, []string{"halt", "kill", "stop"}) {
		t.Errorf("noted in this order: %v", order)
	}
}
