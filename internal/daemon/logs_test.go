// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// follow follows the log from now on, or from the start if there is none, until
// the test ends. ended gets why it does.
func (r *running) follow() (lines <-chan logs.Line, ended <-chan error) {
	r.t.Helper()
	p, err := r.Logs(r.t.Context(), nil, 1)
	must(r.t, err)
	ch, end := make(chan logs.Line, 1000), make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	r.t.Cleanup(cancel)
	before := r.d.sent.count()
	go func() { end <- r.Follow(ctx, p.Next, func(l logs.Line) error { ch <- l; return nil }) }()
	eventually(r.t, "it follows", func() bool { return r.d.sent.count() > before })
	return ch, end
}

// until returns the lines up to one that contains text.
func until(t *testing.T, lines <-chan logs.Line, text string) (all []logs.Line) {
	t.Helper()
	timeout := time.After(patience)
	for {
		select {
		case l := <-lines:
			if all = append(all, l); strings.Contains(l.Text, text) {
				return all
			}
		case <-timeout:
			t.Fatalf("no %q in %+v", text, all)
		}
	}
}

func sentTexts(ls []logs.Line) (sent []string) {
	for _, l := range ls {
		if l.By != "" {
			sent = append(sent, l.By+": "+l.Text)
		}
	}
	return sent
}

func TestSentByIsLiveOnly(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	first, _ := r.follow()
	second, _ := r.follow()
	_, err := r.Command(t.Context(), "say one")
	must(t, err)
	if _, err := r.Command(t.Context(), "say\x01"); err == nil {
		t.Error("a bad command is accepted")
	}
	_, err = r.d.ask(t.Context(), "", "say by itself")
	must(t, err)
	_, err = r.Command(t.Context(), "say two")
	must(t, err)
	for _, lines := range []<-chan logs.Line{first, second} {
		// The line of a command can come before or after its effect.
		got := until(t, lines, "[Server] two")
		for len(sentTexts(got)) < 2 {
			got = append(got, until(t, lines, "")...)
		}
		if want := []string{me(t) + ": say one", me(t) + ": say two"}; !slices.Equal(sentTexts(got), want) {
			t.Errorf("got %q, want %q", sentTexts(got), want)
		}
		for i, l := range got[1:] {
			if l.By != "" && l.At != got[i].At {
				t.Errorf("%+v is not where the one before is: %+v", l, got[i])
			}
			if l.Text == "say by itself" {
				t.Error("a command of the service is shown")
			}
		}
	}
	p, err := r.Logs(t.Context(), nil, logs.MaxLimit)
	must(t, err)
	found := p.Lines
	must(t, r.SearchLogs(t.Context(), logs.Query{}, func(l logs.Line) error { found = append(found, l); return nil }))
	if n := len(p.Lines); n == 0 || len(found) != 2*n {
		t.Errorf("%d lines in the page, %d in both", n, len(found))
	}
	for _, l := range found {
		if l.By != "" || l.Text == "say one" {
			t.Errorf("it was kept: %+v", l)
		}
	}
}

func TestCommandThatIsNotSentIsNotShown(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	r := m.boot()
	lines, _ := r.follow()
	_, err := r.Command(t.Context(), "say one")
	wantKey(t, err, "supervisor.not_running")
	if _, err := r.d.ask(t.Context(), "ana", "say one"); err != supervisor.ErrNotRunning {
		t.Errorf("got %v", err)
	}
	must(t, r.Start(t.Context()))
	if sent := sentTexts(until(t, lines, "Done (")); sent != nil {
		t.Errorf("got %q", sent)
	}
}

func TestFollowAcrossARestart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	lines, _ := r.follow()
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	_, err := r.Command(t.Context(), "say after")
	must(t, err)
	var got []string
	for _, l := range until(t, lines, "[Server] after") {
		if l.By == "" {
			got = append(got, l.Text)
		}
	}
	var want []string
	p, err := r.Logs(t.Context(), nil, logs.MaxLimit)
	must(t, err)
	for _, l := range p.Lines {
		want = append(want, l.Text)
	}
	// Everything after the first start.
	i := slices.IndexFunc(want, func(s string) bool { return strings.Contains(s, "Done (") }) + 1
	if !slices.Equal(got, want[i:]) || !strings.Contains(strings.Join(got, "\n"), "Stopping server") {
		t.Errorf("got %q\nwant %q", got, want[i:])
	}
}

func TestSetupShowsItsCommands(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.boot()
	lines, _ := r.follow()
	_, err := r.setup(api.SetupRequest{Loader: "fabric", Version: "26.3", AcceptEULA: true, Admin: "Ana"})
	must(t, err)
	got := until(t, lines, "Made Ana a server operator")
	for len(sentTexts(got)) < 2 {
		got = append(got, until(t, lines, "")...)
	}
	if want := []string{me(t) + ": whitelist add Ana", me(t) + ": op Ana"}; !slices.Equal(sentTexts(got), want) {
		t.Errorf("got %q, want %q", sentTexts(got), want)
	}
}

// The service remembers who asked for the administrator that is still pending.
func TestPendingAdminIsShownWithItsAccount(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(func(s *state.State) { stoppedNow(t)(s); s.PendingAdmin, s.PendingAdminBy = "Ana", "bob" })
	r := m.boot()
	lines, _ := r.follow()
	must(t, r.Start(t.Context()))
	got := until(t, lines, "Made Ana a server operator")
	for len(sentTexts(got)) < 2 {
		got = append(got, until(t, lines, "")...)
	}
	if want := []string{"bob: whitelist add Ana", "bob: op Ana"}; !slices.Equal(sentTexts(got), want) {
		t.Errorf("got %q, want %q", sentTexts(got), want)
	}
	eventually(t, "nothing is pending", func() bool { s := m.state().Get(); return s.PendingAdmin+s.PendingAdminBy == "" })
}

func TestSentByWithAStalledFollower(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	must(t, os.MkdirAll(filepath.Join(m.p.ServerDir, "logs"), 0o755))
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "logs", "latest.log"), []byte("one\n"), 0o644))
	r := m.boot()
	stalled, free := make(chan struct{}), make(chan struct{})
	ended := make(chan error, 1)
	n := 0
	go func() {
		ended <- r.d.Follow(t.Context(), logs.Cursor{}, func(l logs.Line) error {
			if l.By == "" {
				close(stalled)
				<-free
			} else if n++; l.Text == "last" {
				return io.EOF
			}
			return nil
		})
	}()
	<-stalled
	for i := range 10000 {
		r.d.sent.add("ana", fmt.Sprint(i)) // it does not wait
	}
	close(free)
	eventually(t, "it catches up", func() bool {
		r.d.sent.add("ana", "last")
		select {
		case err := <-ended:
			return errors.Is(err, io.EOF)
		default:
			return false
		}
	})
	if n > 1000 {
		t.Errorf("it kept %d lines", n)
	}
	if n := r.d.sent.count(); n != 0 {
		t.Errorf("%d followers are left", n)
	}
}

// They go through the socket, so this is also what a client gets.
// In series: it measures how long the shutdown takes.
func TestShutdownShowsTheEndAndLeaves(t *testing.T) {
	m := newMachine(t)
	m.install()
	r := m.boot()
	r.until("running")
	var all []<-chan logs.Line
	var ends []<-chan error
	for range 5 {
		lines, ended := r.follow()
		all, ends = append(all, lines), append(ends, ended)
	}
	start := time.Now()
	r.shutdown()
	if took := time.Since(start); took > grace {
		t.Errorf("it takes %v", took)
	}
	for i, ended := range ends {
		select {
		case err := <-ended:
			if err != api.ErrInterrupted {
				t.Errorf("got %v", err)
			}
		case <-time.After(patience):
			t.Fatal("it goes on")
		}
		var got []string
		for len(all[i]) > 0 {
			got = append(got, (<-all[i]).Text)
		}
		if len(got) != 3 || !strings.HasSuffix(got[2], "]: Saving worlds") {
			t.Errorf("the last lines are %q", got)
		}
	}
}

// One that is behind gets the end too.
func TestShutdownWaitsForFollowers(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	must(t, os.MkdirAll(filepath.Join(m.p.ServerDir, "logs"), 0o755))
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "logs", "latest.log"), []byte(strings.Repeat("old\n", 20000)), 0o644))
	// Whether it waits, not how long: that is TestShutdownWithAStalledFollower.
	m.o.drain = time.Hour
	r := m.boot()
	r.until("running")
	var n atomic.Int64
	var last string
	first, ended := make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- r.Follow(context.Background(), logs.Cursor{}, func(l logs.Line) error {
			if n.Add(1) == 1 {
				close(first)
				for end := time.Now().Add(patience); !strings.Contains(m.logged(), "shutting down") && time.Now().Before(end); {
					time.Sleep(time.Millisecond)
				}
			}
			last = l.Text
			return nil
		})
	}()
	<-first
	r.stop()
	err := whileItGoesOn(t, "the follower", &n, ended)
	r.shutdown()
	if n := n.Load(); err != api.ErrInterrupted || n < 20000 || !strings.HasSuffix(last, "]: Saving worlds") {
		t.Errorf("%d lines until %q, %v", n, last, err)
	}
}

// A client that does not read delays a shutdown very little.
// In series: it measures how long the shutdown takes.
func TestShutdownWithAStalledFollower(t *testing.T) {
	m := newMachine(t)
	must(t, os.MkdirAll(filepath.Join(m.p.ServerDir, "logs"), 0o755))
	text := strings.Repeat(strings.Repeat("x", 999)+"\n", 5000)
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "logs", "latest.log"), []byte(text), 0o644))
	r := m.boot()
	stalled, free := make(chan struct{}), make(chan struct{})
	defer close(free)
	go r.Follow(context.Background(), logs.Cursor{}, func(logs.Line) error {
		select {
		case <-stalled:
		default:
			close(stalled)
		}
		<-free
		return nil
	})
	<-stalled
	start := time.Now()
	r.shutdown()
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("it takes %v", took)
	}
}

func TestPagesEndWithTheirContext(t *testing.T) {
	t.Parallel()
	r := newMachine(t).boot()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, q := range []logs.Query{{}, {Text: "x"}} {
		if _, err := r.d.Logs(ctx, nil, q, 1); err != context.Canceled {
			t.Errorf("%+v: got %v", q, err)
		}
	}
}

func TestPanicWhileFollowing(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.boot()
	ended := make(chan error, 1)
	go func() { ended <- r.d.Follow(t.Context(), logs.Cursor{}, func(logs.Line) error { panic("boom") }) }()
	eventually(t, "it follows", func() bool { return r.d.sent.count() == 1 })
	r.d.sent.add("ana", "x")
	select {
	case err := <-ended:
		if err == nil {
			t.Error("no error")
		}
	case <-time.After(patience):
		t.Fatal("it goes on")
	}
	if !strings.Contains(m.logged(), "boom") {
		t.Errorf("log %q", m.logged())
	}
}
