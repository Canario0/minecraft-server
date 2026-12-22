// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/state"
)

// While the administrator cannot be added for the same reason, the log says it once.
func TestAdminFailureIsLoggedOnce(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(func(s *state.State) { stoppedNow(t)(s); s.PendingAdmin, s.PendingAdminBy = "Ana", "bob" })
	r := m.boot()
	r.d.handing.Store(true) // no command can begin
	go r.d.sup.Start(t.Context())
	r.until("running")
	const failed = "cannot add the administrator yet"
	eventually(t, "the failure", func() bool { return strings.Contains(m.logged(), failed) })
	time.Sleep(50 * 10 * m.o.poll) // fifty more attempts
	if n := strings.Count(m.logged(), failed); n != 1 {
		t.Errorf("logged %d times:\n%s", n, m.logged())
	}
	r.d.handing.Store(false)
	eventually(t, "nothing is pending", func() bool { return m.state().Get().PendingAdmin == "" })
}

// A backup can hold the console for long: asking and adding the pending administrator give up when their context ends.
func TestAdminGivesUpWhileABackupHoldsTheConsole(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	r := m.boot()
	go r.d.sup.Start(t.Context())
	r.until("running")
	r.d.console.Lock()
	defer r.d.console.Unlock()
	if err := r.d.savePendingAdmin("Steve", "bob"); err != nil {
		t.Fatal(err)
	}
	giveUp := func(name string, f func(context.Context) error) {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- f(ctx) }()
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: err = %v, want deadline exceeded", name, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s waits for the console", name)
		}
	}
	giveUp("ask", func(ctx context.Context) error { _, err := r.d.ask(ctx, "", "list"); return err })
	giveUp("applyAdmin", func(ctx context.Context) error { _, err := r.d.applyAdmin(ctx); return err })
	if got := m.state().Get().PendingAdmin; got != "Steve" {
		t.Errorf("PendingAdmin = %q, want Steve", got)
	}
}

// An empty answer is no answer: the administrator stays pending.
func TestAdminStaysPendingWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	m.fake("silent-admin", "0s")
	r := m.boot()
	go r.d.sup.Start(t.Context())
	r.until("running")
	if err := r.d.savePendingAdmin("Steve", "bob"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err := r.d.applyAdmin(ctx)
	var e *api.Error
	if !errors.As(err, &e) || e.Code != http.StatusBadGateway || e.Msgs[0].Key != "daemon.admin_no_answer" || e.Msgs[0].Args[0] != "whitelist add Steve" {
		t.Errorf("err = %v, want daemon.admin_no_answer for whitelist add Steve", err)
	}
	if got := m.state().Get().PendingAdmin; got != "Steve" {
		t.Errorf("PendingAdmin = %q, want Steve", got)
	}
}

// Whatever Minecraft answers, the administrator is done.
func TestAdminDoneWithAnyAnswer(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	r := m.boot()
	go r.d.sup.Start(t.Context())
	r.until("running")
	if err := r.d.savePendingAdmin("Steve", "bob"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := r.d.applyAdmin(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.state().Get().PendingAdmin; got != "" {
		t.Errorf("PendingAdmin = %q, want nobody", got)
	}
}
