// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
)

// sent are the commands that the service got, in order.
func (s *service) sent() (all []string) {
	for _, c := range s.all() {
		if c, ok := strings.CutPrefix(c, "command "); ok {
			all = append(all, c)
		}
	}
	return all
}

// busyConsole has one command on its way and two waiting.
func busyConsole(t *testing.T) (*rig, chan struct{}) {
	t.Helper()
	s := newService()
	s.say(info("hello there"))
	answer := make(chan struct{})
	s.waits["command one"] = answer
	r := newRig(t, s, "en", 80, 24)
	r.keys("2")
	r.shows("hello there")
	for _, c := range []string{"one", "two", "three"} {
		r.types(c)
		r.keys("enter")
	}
	r.until("sends the first one", func() bool { return len(s.sent()) == 1 })
	return r, answer
}

func TestWaitingCommandsAreShown(t *testing.T) {
	t.Parallel()
	r, answer := busyConsole(t)
	r.shows("Waiting to be sent: two · three")
	close(answer)
	r.hides("Waiting to be sent")
}

// Leaving sends first what was entered, each command once.
func TestLeavingSendsWhatWaits(t *testing.T) {
	t.Parallel()
	for _, back := range []bool{false, true} {
		r, answer := busyConsole(t)
		if back {
			r.leaves()
			r.keys("q", "ctrl+c") // a letter does nothing
		} else {
			r.keys("ctrl+c")
		}
		r.polled() // that it does not quit while a command has no answer: a poll that comes after
		if r.quit {
			t.Fatal("it does not wait")
		}
		r.shows("Sending what you had entered")
		r.keys("s", "2", "x", "enter") // too late for anything else
		close(answer)
		r.until("leaves", func() bool { return r.quit })
		if got := r.s.sent(); !slices.Equal(got, []string{"one", "two", "three"}) {
			t.Errorf("sent %q", got)
		}
		if text := r.m.goodbye(); text != "" {
			t.Errorf("%q", text)
		}
	}
}

// If there is no time it says what was not sent, and what may have been.
func TestLeavingDoesNotWaitForEver(t *testing.T) {
	t.Parallel()
	for name, again := range map[string]bool{"the time is over": false, "a second Ctrl+C": true} {
		r, answer := busyConsole(t)
		r.m.t.leave = 50 * time.Millisecond
		if again {
			r.m.t.leave = time.Hour
		}
		r.keys("ctrl+c")
		if again {
			r.keys("ctrl+c")
		}
		r.until(name, func() bool { return r.quit })
		want := "No answer came to this command, so it may have been done or not: one\nThese commands were not sent: two · three\n"
		if got := r.m.goodbye(); got != want {
			t.Errorf("%s: %q", name, got)
		}
		close(answer)
		r.polled() // that nothing else is sent after leaving: a poll that comes after
		if got := r.s.sent(); !slices.Equal(got, []string{"one"}) {
			t.Errorf("%s: sent %q after leaving", name, got)
		}
	}
}

func TestLeavingTellsWhatFailed(t *testing.T) {
	t.Parallel()
	r, answer := busyConsole(t)
	r.s.change(func() { r.s.fails["command two"] = api.Fail(409, "supervisor.not_running") })
	r.keys("ctrl+c")
	close(answer)
	r.until("leaves", func() bool { return r.quit })
	if got, want := r.m.goodbye(), "two: the server is not running\n"; got != want {
		t.Errorf("%q", got)
	}
}
