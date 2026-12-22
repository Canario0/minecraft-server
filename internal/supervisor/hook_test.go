// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

func withHook(f func(Snapshot)) tweak { return func(o *Options) { o.OnChange = f } }

// logged is what the supervisor writes to its log.
type logged struct {
	mu    sync.Mutex
	lines strings.Builder
}

func (l *logged) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.Write(p)
}

func (l *logged) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.String()
}

func withLog(l *logged) tweak { return func(o *Options) { o.Log = log.New(l, "", 0) } }

func (h *harness) drained() {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(h.t.Context(), patience)
	defer cancel()
	must(h.t, h.WaitForHook(ctx))
}

func TestHookSeesEveryChangeInOrder(t *testing.T) {
	var got []string // only the hook writes, until it is drained
	h := newHarness(t, "normal", withHook(func(s Snapshot) {
		if s.Since.IsZero() {
			t.Error("no time")
		}
		got = append(got, fmt.Sprintf("%s %d %s", s.Phase, s.PID, s.Reason.Key))
	}))
	h.running()
	first := h.pid()
	must(t, h.Send("crash"))
	h.until(Running)
	second := h.pid()
	must(t, h.Stop(t.Context()))
	must(t, h.Stop(t.Context())) // changes nothing
	h.drained()
	want := []string{
		"starting 0 ", fmt.Sprintf("running %d ", first), "starting 0 supervisor.crashed",
		fmt.Sprintf("running %d ", second), fmt.Sprintf("stopping %d ", second), "stopped 0 ",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestHookCanUseTheSupervisor(t *testing.T) {
	var h *harness
	ready, seen := make(chan struct{}), make(chan Phase, 100)
	h = newHarness(t, "normal", withHook(func(Snapshot) {
		<-ready
		seen <- h.Snapshot().Phase // it would deadlock with the lock held
	}))
	close(ready)
	h.running()
	h.drained()
	if len(seen) != 2 {
		t.Errorf("%d calls", len(seen))
	}
}

func TestBlockedHookDelaysNothing(t *testing.T) {
	release := make(chan struct{})
	var got []Phase
	h := newHarness(t, "normal", withHook(func(s Snapshot) {
		<-release
		got = append(got, s.Phase)
	}))
	h.running()
	must(t, h.Send("crash"))
	h.until(Running)
	must(t, h.Stop(t.Context()))
	must(t, h.Shutdown(t.Context()))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if err := h.WaitForHook(ctx); err != context.DeadlineExceeded {
		t.Errorf("the wait for a blocked hook ended with %v", err)
	}
	close(release)
	h.drained()
	if want := []Phase{Starting, Running, Starting, Running, Stopping, Stopped}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestPanickingHookIsHarmless(t *testing.T) {
	calls := 0
	var l logged
	h := newHarness(t, "normal", withLog(&l), withHook(func(Snapshot) { calls++; panic("boom") }))
	h.running()
	must(t, h.Stop(t.Context()))
	h.drained()
	if calls != 4 {
		t.Errorf("%d calls, want 4", calls)
	}
	if n := strings.Count(l.String(), "boom"); n != 4 {
		t.Errorf("the log has %d panics, want 4:\n%s", n, l.String())
	}
}

func TestWaitWithoutHook(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	h.drained()
}

func TestPanicInCommand(t *testing.T) {
	h := newHarness(t, "normal", func(o *Options) {
		good, calls := o.Command, 0
		o.Command = func() (string, []string, error) {
			if calls++; calls == 1 {
				panic("boom")
			}
			return good()
		}
	})
	err := h.Start(t.Context())
	if err == nil || h.Snapshot().Phase != Failed {
		t.Fatalf("%v, %+v", err, h.Snapshot())
	}
	wantReason(t, h.Snapshot().Reason, "boom", "boom")
	h.running()
}

// Whoever subscribes once the server runs gets only what comes after.
func TestRunningComesAfterItsLine(t *testing.T) {
	h := newHarness(t, "normal")
	p := &process{}
	lines, cancel := h.Subscribe()
	defer cancel()
	var early bool
	h.observe = func(phase Phase, _ i18n.Message) { early = phase == Running && len(lines) == 0 }
	h.mu.Lock()
	h.phase = Starting
	h.mu.Unlock()
	h.line(p, `[12:00:00] [Server thread/INFO]: Done (1.234s)! For help, type "help"`)
	h.mu.Lock()
	h.phase = Stopped
	h.mu.Unlock()
	if !p.ready || early {
		t.Errorf("ready %v; running before its line: %v", p.ready, early)
	}
}
