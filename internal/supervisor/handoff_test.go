// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/state"
)

func (h *harness) detach() Parts {
	h.t.Helper()
	parts, err := h.Detach(h.t.Context())
	must(h.t, err)
	return parts
}

// adopt goes on with another supervisor, as another program would, without resuming.
// The old one stays detached for ever.
func (h *harness) adopt(parts Parts) {
	h.t.Helper()
	o := h.o
	next, err := Adopt(o, parts)
	must(h.t, err)
	next.observe = h.observe
	h.Supervisor = next
}

func (h *harness) handOver() {
	h.t.Helper()
	h.adopt(h.detach())
	h.Resume()
}

// wait returns the next line that ends like that.
func wait(t *testing.T, lines <-chan string, end string) string {
	t.Helper()
	timeout := time.After(patience)
	for {
		select {
		case l := <-lines:
			if strings.HasSuffix(l, end) {
				return l
			}
		case <-timeout:
			t.Fatalf("no line ends in %q", end)
		}
	}
}

func TestHandOverRunning(t *testing.T) {
	changes := 0
	h := newHarness(t, "normal", withHook(func(Snapshot) { changes++ }))
	h.running()
	h.drained()
	before := h.Snapshot()
	for i := range 20 {
		h.handOver()
		lines, cancel := h.Subscribe()
		must(t, h.Send(fmt.Sprint("say ", i)))
		wait(t, lines, fmt.Sprint("[Server] ", i))
		cancel()
	}
	if after := h.Snapshot(); after.Phase != Running || after.PID != before.PID || !after.Since.Equal(before.Since) || !after.Started.Equal(before.Started) || after.Started.IsZero() || after.Reason.Key != "" {
		t.Errorf("%+v, it was %+v", after, before)
	}
	h.drained()
	if changes != 2 || h.launches.Load() != 1 {
		t.Errorf("%d changes, %d launches", changes, h.launches.Load())
	}
	must(t, h.Send("crash"))
	wantPhases(t, h.until(Running), Starting, Running)
	if pid := h.pid(); pid == before.PID {
		t.Error("it is the same process")
	}
	must(t, h.Stop(t.Context()))
	if st := h.store.Get(); !st.StoppedOnPurpose || len(st.Crashes) != 1 {
		t.Errorf("%+v", st)
	}
}

func TestHandOverWithoutJava(t *testing.T) {
	h := newHarness(t, "normal")
	h.handOver()
	if s := h.Snapshot(); s.Phase != Stopped || s.PID != 0 {
		t.Errorf("%+v", s)
	}
	h.mode.Store("eula")
	h.start()
	h.until(Failed)
	before := h.Snapshot()
	h.handOver()
	if s := h.Snapshot(); s.Phase != Failed || s.Reason.Key != before.Reason.Key || !s.Since.Equal(before.Since) {
		t.Errorf("%+v", s)
	}
	h.mode.Store("normal")
	h.running()
}

// What only this process knows about a server that failed.
func TestHandOverAfterGivingUp(t *testing.T) {
	crashes := map[string]int{"a shutdown forgets the last": 2}
	for name, end := range map[string]func(h *harness){
		"a start forgets the crashes": func(h *harness) { h.mode.Store("normal"); h.running() },
		"a shutdown forgets the last": func(h *harness) { must(h.t, h.Shutdown(h.t.Context())) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, "normal")
			must(t, h.store.Update(func(s *state.State) { s.Crashes = []time.Time{h.o.Now(), h.o.Now()} }))
			h.running()
			must(t, syscall.Kill(h.pid(), syscall.SIGTERM))
			h.until(Failed)
			must(t, h.store.Update(func(s *state.State) { s.GaveUp = false })) // as if it could not be saved
			h.handOver()
			end(h)
			if n := len(h.store.Get().Crashes); n != crashes[name] {
				t.Errorf("%d crashes", n)
			}
		})
	}
}

func TestHandOverHalfALine(t *testing.T) {
	long := strings.Repeat("x", maxLine)
	for _, tt := range []struct {
		command, pending string
		cut              bool
		want             []string // beginnings
	}{
		{"half one ", "one ", false, []string{"one [", "["}},
		{"long 100000", "", true, []string{"["}}, // the rest of that line is dropped with "one", which ends it
		{"long 65535", long[:maxLine-1], false, []string{long[:maxLine-1] + "[", "["}},
	} {
		h := newHarness(t, "normal")
		h.running()
		old, cancel := h.Subscribe()
		must(t, h.Send("say go"))
		wait(t, old, "go")
		must(t, h.Send(tt.command))
		if tt.cut {
			if l := <-old; l != long {
				t.Errorf("%s: got %.50q", tt.command, l)
			}
		}
		var parts Parts
		read := func() bool {
			if parts = h.detach(); string(parts.Pending) == tt.pending && parts.Cut == tt.cut {
				return true
			}
			h.Resume()
			return false
		}
		for end := time.Now().Add(patience); !read(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: %d bytes are pending, cut %v", tt.command, len(parts.Pending), parts.Cut)
			}
		}
		cancel()
		h.adopt(parts)
		lines, cancel := h.Subscribe() // before Resume, so nothing can be missed
		defer cancel()
		h.Resume()
		must(t, h.Send("log one"))
		must(t, h.Send("log two"))
		var got []string
		for len(got) == 0 || !strings.HasSuffix(got[len(got)-1], "two") {
			select {
			case l := <-lines:
				got = append(got, l)
			case <-time.After(patience):
				t.Fatalf("%s: no more lines after %d", tt.command, len(got))
			}
		}
		if len(got) != len(tt.want) {
			t.Errorf("%s: %d lines, want %d", tt.command, len(got), len(tt.want))
		}
		for i, want := range tt.want {
			if i >= len(got) || !strings.HasPrefix(got[i], want) {
				t.Errorf("%s: line %d of %d is not like %.20q", tt.command, i, len(got), want)
			}
		}
	}
}

// Detach and Resume at any moment must not lose, repeat or break a line or a command.
func TestDetachAndResumeLoseNothing(t *testing.T) {
	const total = 3000
	h := newHarness(t, "normal")
	h.running()
	lines, cancel := h.Subscribe()
	defer cancel()
	var sending sync.WaitGroup
	turns := make(chan struct{}, 100) // a subscriber that is far behind loses lines
	sending.Go(func() {
		for i := 0; i < total; {
			turns <- struct{}{}
			switch err := h.Send(fmt.Sprint("log n", i)); err {
			case nil:
				i++
			case ErrHandingOver:
				<-turns
				time.Sleep(time.Millisecond)
			default:
				t.Error(err)
				return
			}
		}
	})
	done := make(chan struct{})
	go func() { sending.Wait(); close(done) }()
	received := make(chan struct{})
	go func() {
		defer close(received)
		for i := range total {
			select {
			case l := <-lines:
				<-turns
				if !strings.HasSuffix(l, fmt.Sprint(": n", i)) {
					t.Errorf("line %d is %.80q", i, l)
				}
			case <-time.After(patience):
				t.Errorf("no line %d", i)
				for range cap(turns) { // so that the sender ends
					select {
					case <-turns:
					default:
					}
				}
				return
			}
		}
	}()
	cycles := 0
	for running := true; running; cycles++ {
		select {
		case <-done:
			running = false
		default:
		}
		h.detach()
		h.Resume()
		time.Sleep(100 * time.Microsecond)
	}
	<-received
	t.Logf("%d cycles", cycles)
}

// A command that is halfway is finished first, or there is no handoff.
func TestDetachWithAHalfWrittenCommand(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	h.freeze()
	long := "say " + strings.Repeat("y", 50_000)
	for h.Send(long) == nil {
	}
	h.proc.stdin.mu.Lock()
	halfway := len(h.proc.stdin.unsent)
	h.proc.stdin.mu.Unlock()
	if halfway == 0 {
		t.Fatal("nothing is halfway")
	}
	begin := time.Now()
	if _, err := h.Detach(t.Context()); err != ErrNotReading {
		t.Errorf("got %v", err)
	}
	// It gives up after sendTimeout; a Minecraft that is frozen would keep it for ever.
	if took := time.Since(begin); took > sendTimeout+10*time.Second {
		t.Errorf("it took %v", took)
	}
	pid := h.pid()
	time.AfterFunc(300*time.Millisecond, func() { syscall.Kill(pid, syscall.SIGCONT) })
	h.handOver() // it waits for that
	after, cancelAfter := h.Subscribe()
	defer cancelAfter()
	must(t, h.Send("say the end"))
	for {
		l := ""
		select {
		case l = <-after:
		case <-time.After(patience):
			t.Fatal("no answer")
		}
		if strings.HasSuffix(l, "[Server] the end") {
			break
		}
		if strings.Contains(l, "say") || strings.Contains(l, "Unknown") {
			t.Fatalf("broken command: %.80q", l)
		}
	}
}

// TestJavaEndsDuringAHandoff ends Java at each step, in every way that matters. The
// result must be the same as without a handoff.
func TestJavaEndsDuringAHandoff(t *testing.T) {
	write := func(line string) func(*harness, Parts) {
		return func(h *harness, p Parts) { p.Stdin.WriteString(line + "\n") }
	}
	kill := func(sig syscall.Signal) func(*harness, Parts) {
		return func(h *harness, p Parts) {
			// 0 would send it to the whole group, go test too.
			if p.PID <= 0 {
				h.t.Fatalf("no Java to send %v to: PID %d", sig, p.PID)
			}
			syscall.Kill(p.PID, sig)
		}
	}
	ways := map[string]struct {
		before  string // a command
		end     func(*harness, Parts)
		phase   Phase
		reason  string
		purpose bool
		crashes int
	}{
		"stopped in the game": {"", write("stop"), Stopped, "", true, 0},
		"exit status 1":       {"", write("crash"), Starting, "supervisor.crashed", false, 1},
		"crash of the game":   {"", write("crash-report"), Starting, "supervisor.game_crashed", false, 1},
		// What it said before would be lost, and the status 0 would look like a stop.
		"crash already announced": {"crashing", write("stop"), Starting, "supervisor.game_crashed", false, 1},
		"out of memory":           {"", kill(syscall.SIGKILL), Starting, "supervisor.oom", false, 1},
		"SIGTERM":                 {"", kill(syscall.SIGTERM), Starting, "supervisor.crashed", false, 1},
	}
	zombie := func(h *harness, pid int) {
		waitExit(pid) // and nobody has collected it
		if !alive(pid) {
			h.t.Error("the exit status is lost")
		}
	}
	steps := map[string]func(h *harness, end func(*harness, Parts)){
		"before Adopt": func(h *harness, end func(*harness, Parts)) {
			p := h.detach()
			end(h, p)
			zombie(h, p.PID)
			h.adopt(p)
			h.Resume()
		},
		"before Resume": func(h *harness, end func(*harness, Parts)) {
			p := h.detach()
			h.adopt(p)
			end(h, p)
			zombie(h, p.PID)
			h.Resume()
		},
		"after": func(h *harness, end func(*harness, Parts)) {
			p := h.detach()
			h.adopt(p)
			h.Resume()
			end(h, p)
		},
		"without a handoff in the end": func(h *harness, end func(*harness, Parts)) {
			p := h.detach()
			end(h, p)
			zombie(h, p.PID)
			h.Resume()
		},
		"at any moment": func(h *harness, end func(*harness, Parts)) {
			p := h.detach()
			h.Resume()
			ended := make(chan struct{})
			go func() { waitExit(p.PID); close(ended) }()
			end(h, p)
			for h.Snapshot().Phase == Running {
				select {
				case <-ended:
					// Each handover leaves a Supervisor behind, and the one that has Java
					// may notice its end only after any number of them.
					return
				default:
				}
				if p, err := h.Detach(h.t.Context()); err == nil {
					h.adopt(p)
					h.Resume()
				} else if err != ErrUnsteady {
					h.t.Error(err)
				}
			}
		},
	}
	for step, run := range steps {
		for name, way := range ways {
			t.Run(step+"/"+name, func(t *testing.T) {
				t.Parallel()
				h := newHarness(t, "normal", func(o *Options) { o.RestartDelay = time.Hour })
				h.running()
				if way.before != "" {
					lines, cancel := h.Subscribe()
					must(t, h.Send(way.before))
					wait(t, lines, "-server.txt")
					cancel()
				}
				run(h, way.end)
				h.until(way.phase)
				s, st := h.Snapshot(), h.store.Get()
				if s.Reason.Key != way.reason || s.PID != 0 || st.StoppedOnPurpose != way.purpose || len(st.Crashes) != way.crashes {
					t.Errorf("%+v %+v", s, st)
				}
				if way.phase == Starting {
					if name == "SIGTERM" { // so it can still be forgotten
						must(t, h.Shutdown(t.Context()))
						if n := len(h.store.Get().Crashes); n != 0 {
							t.Errorf("%d crashes after the shutdown", n)
						}
					}
				}
			})
		}
	}
}

func TestNothingChangesWhileDetached(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	pid := h.pid()
	h.detach()
	for name, err := range map[string]error{
		"start": h.Start(t.Context()), "stop": h.Stop(t.Context()), "halt": h.Halt(t.Context()),
		"kill": h.Kill(), "send": h.Send("stop"),
		"detach": func() error { _, err := h.Detach(t.Context()); return err }(),
	} {
		if err != ErrHandingOver {
			t.Errorf("%s: %v", name, err)
		}
	}
	if s := h.Snapshot(); s.Phase != Running || s.PID != pid {
		t.Errorf("%+v", s)
	}
	h.Resume()
	h.Resume() // harmless
	must(t, h.Stop(t.Context()))
	h.detach()
	if err := h.Start(t.Context()); err != ErrHandingOver {
		t.Errorf("start: %v", err)
	}
	h.Resume()
	h.running()
}

func TestShutdownWhileDetached(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	h.detach()
	must(t, h.Shutdown(t.Context()))
	if s := h.Snapshot(); s.Phase != Stopped || len(h.store.Get().Crashes) != 0 {
		t.Errorf("%+v", s)
	}
	if _, err := h.Detach(t.Context()); err != ErrShuttingDown {
		t.Errorf("got %v", err)
	}
}

// Once Java has ended, it is not passed on: else handoffs could pass it on for ever,
// each before the one that got it collects it.
func TestNoDetachOnceJavaHasEnded(t *testing.T) {
	ended, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	h := newHarness(t, "normal", func(o *Options) {
		o.Exited = func(known bool) {
			if known {
				once.Do(func() { close(ended); <-release })
			}
		}
	})
	h.running()
	must(t, h.Send("crash"))
	<-ended // and it has not been collected
	_, err := h.Detach(t.Context())
	close(release)
	if err != ErrUnsteady {
		t.Fatalf("got %v", err)
	}
	h.until(Starting)
}

// There is too much to pass on while something is happening.
func TestDetachOnlyWhenNothingHappens(t *testing.T) {
	unsteady := func(h *harness) {
		h.t.Helper()
		if _, err := h.Detach(h.t.Context()); err != ErrUnsteady {
			h.t.Errorf("%s: %v", h.Snapshot().Phase, err)
		}
	}
	var h *harness
	h = newHarness(t, "slow", slowFor(&h, 300*time.Millisecond))
	h.start()
	unsteady(h)
	h.until(Running)
	h.detach()
	h.Resume()

	h = newHarness(t, "normal", func(o *Options) { o.RestartDelay = time.Hour })
	h.running()
	must(t, h.Send("crash"))
	h.until(Starting)
	unsteady(h)

	h = newHarness(t, "ignore-stop")
	h.running()
	ctx, cancel := context.WithCancel(t.Context())
	go h.Stop(ctx)
	h.until(Stopping)
	cancel()
	unsteady(h)
	must(t, h.Kill())
	h.until(Stopped)
	h.detach()
	h.Resume()
}

func TestAdoptRefusesNonsense(t *testing.T) {
	h := newHarness(t, "normal")
	for _, parts := range []Parts{
		{}, {Snapshot: Snapshot{Phase: Running}}, {PID: 1, Snapshot: Snapshot{Phase: Stopped}}, {PID: 1, Snapshot: Snapshot{Phase: Running}},
		{PID: 1, Snapshot: Snapshot{Phase: Running}, Stdin: os.Stdin}, {PID: 1, Snapshot: Snapshot{Phase: Running}, Stdout: os.Stdout},
		{PID: 1, Snapshot: Snapshot{Phase: Stopped}, Stdin: os.Stdin, Stdout: os.Stdout},
	} {
		if _, err := Adopt(h.o, parts); err == nil {
			t.Errorf("%+v is accepted", parts)
		}
	}
}

func TestHandOverLeaksNothing(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	h.detach()
	h.Resume()
	files := openFiles(t)
	for range 20 {
		h.detach()
		h.Resume()
	}
	if n := openFiles(t); n > files {
		t.Errorf("%d open files, there were %d", n, files)
	}
}

// The version before may not say when Java was launched. It must still be told from
// the next one, and keep the same answer through other handoffs.
func TestAdoptWithoutStarted(t *testing.T) {
	h := newHarness(t, "normal")
	h.running()
	parts := h.detach()
	parts.Snapshot.Started = time.Time{}
	h.adopt(parts)
	h.Resume()
	first := h.Snapshot()
	if first.Started.IsZero() {
		t.Fatal("it is not known which one it is")
	}
	h.handOver()
	if s := h.Snapshot(); !s.Started.Equal(first.Started) {
		t.Errorf("%v, it was %v", s.Started, first.Started)
	}
	must(t, h.Stop(t.Context()))
}
