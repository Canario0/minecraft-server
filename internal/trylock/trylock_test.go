// SPDX-License-Identifier: GPL-3.0-only

package trylock

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWaitTakesTheLockLater(t *testing.T) {
	calls := 0
	try := func() bool { calls++; return calls == 3 }
	if err := Wait(t.Context(), try, nil); err != nil {
		t.Fatalf("Wait = %v, want nil", err)
	}
	if calls != 3 {
		t.Errorf("try called %d times, want 3", calls)
	}
}

func TestWaitStops(t *testing.T) {
	errX := errors.New("x")
	calls := 0
	stop := func() error {
		if calls == 2 {
			return errX
		}
		return nil
	}
	try := func() bool { calls++; return false }
	if err := Wait(t.Context(), try, stop); !errors.Is(err, errX) {
		t.Errorf("Wait = %v, want %v", err, errX)
	}
}

func TestWaitStopsBeforeTrying(t *testing.T) {
	errX := errors.New("x")
	tried := false
	try := func() bool { tried = true; return true }
	if err := Wait(t.Context(), try, func() error { return errX }); !errors.Is(err, errX) {
		t.Errorf("Wait = %v, want %v", err, errX)
	}
	if tried {
		t.Error("try was called after stop refused")
	}
}

func TestWaitEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	try := func() bool {
		if calls++; calls == 2 {
			cancel()
		}
		return false
	}
	if err := Wait(ctx, try, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("Wait = %v, want %v", err, context.Canceled)
	}
}

func TestWaitDoesNotSpin(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	calls := 0
	if err := Wait(ctx, func() bool { calls++; return false }, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait = %v, want %v", err, context.DeadlineExceeded)
	}
	if calls > 12 {
		t.Errorf("try called %d times in 100 ms, want at most 12", calls)
	}
}
