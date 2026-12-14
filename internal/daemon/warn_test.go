package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// told is something that the players read, or the stop that came to the console.
type told struct {
	at   time.Time
	text string
}

// told returns what got to the console of Minecraft, in order, also from earlier runs.
func (m *machine) told() (all []told) {
	m.t.Helper()
	data, err := os.ReadFile(filepath.Join(m.p.ServerDir, "told.txt"))
	if os.IsNotExist(err) {
		return nil
	}
	must(m.t, err)
	for line := range strings.Lines(string(data)) {
		at, text, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		ms, err := strconv.ParseInt(at, 10, 64)
		must(m.t, err)
		all = append(all, told{time.UnixMilli(ms), text})
	}
	return all
}

func (m *machine) wantTold(want ...string) {
	m.t.Helper()
	var got []string
	for _, e := range m.told() {
		got = append(got, e.text)
	}
	if !slices.Equal(got, want) {
		m.t.Errorf("told %q, want %q", got, want)
	}
}

// warned boots a server where those play, with that time for the warning.
func warned(t *testing.T, warn string, names ...string) (*machine, *running) {
	t.Helper()
	m := newMachine(t)
	return m, m.warned(warn, names...)
}

func (m *machine) warned(warn string, names ...string) *running {
	m.t.Helper()
	newGame(m.t, m, names...)
	m.writeConfig(fmt.Sprintf("[server]\nwarn_players = %q\nstop_timeout = \"30s\"\n[ui]\nlanguage = \"en\"\n", warn))
	r := m.boot()
	r.until("running")
	return r
}

const forEver = "1000s" // much longer than any test

type waiter interface{ status() api.Status }

// warning waits for the countdown.
func warning(t *testing.T, r waiter) api.Operation {
	t.Helper()
	var op api.Operation
	eventually(t, "the warning", func() bool {
		if now := r.status().Operation; now != nil {
			op = *now
		}
		return op.Step == api.StepWarning
	})
	return op
}

// asks begins a stop or a restart in the background.
func (r *running) asks(name string, o api.StopOptions) <-chan error {
	done := make(chan error, 1)
	do := r.Stop
	if name == opRestart {
		do = r.Restart
	}
	go func() { done <- do(r.t.Context(), o) }()
	return done
}

func (r *running) free() {
	r.t.Helper()
	eventually(r.t, "the operation ends", func() bool { return r.status().Operation == nil })
}

func TestPlayersAreWarned(t *testing.T) {
	for _, tt := range []struct {
		lang, name, warn string
		want             []string
	}{
		{"en", opStop, "4s", []string{
			"[Server] The server will stop in 4 seconds", "[Server] The server will stop in 3 seconds",
			"[Server] The server will stop in 2 seconds", "[Server] The server will stop in 1 second", "stop"}},
		{"es", opRestart, "2s", []string{
			"[Servidor] El servidor se reiniciará en 2 segundos", "[Servidor] El servidor se reiniciará en 1 segundo", "stop"}},
	} {
		t.Run(tt.lang, func(t *testing.T) {
			m := newMachine(t)
			g := newGame(t, m, "Ana", "Luis")
			// The limit is shorter than the warning, which does not count.
			m.writeConfig(fmt.Sprintf("[server]\nwarn_players = %q\nstop_timeout = \"1s\"\n[ui]\nlanguage = %q\n", tt.warn, tt.lang))
			r := m.boot()
			pid := func() int { return r.d.sup.Snapshot().PID }
			r.until("running")
			before := pid()
			begun := time.Now()
			done := r.asks(tt.name, api.StopOptions{})
			op := warning(t, r)
			length, err := time.ParseDuration(tt.warn)
			must(t, err)
			if left := op.Until.Sub(begun); left < length || left > length+patience {
				t.Errorf("it ends %v after it began", left)
			}
			if st := r.status(); op.Name != tt.name || op.User != me(t) || op.ID == "" || op.Since.Before(begun) || !op.Cancellable || st.Phase != "running" || st.StopOverdue {
				t.Errorf("%+v %+v", op, st)
			}
			g.wantLists(0)
			must(t, <-done)
			m.wantTold(tt.want...)
			all := m.told()
			for i, e := range all[1:] {
				left := time.Duration(len(all)-2-i) * time.Second
				if at := op.Until.Add(-left); e.at.Before(at.Add(-2 * time.Millisecond)) {
					t.Errorf("%q came %v early", e.text, at.Sub(e.at))
				}
			}
			if tt.name == opRestart && (pid() == before || r.status().Phase != "running") || tt.name == opStop && r.status().Phase != "stopped" {
				t.Errorf("%+v", r.status())
			}
			r.free()
			if strings.Contains(m.logsOfMinecraft(), "econd") {
				t.Errorf("the warnings are in the log:\n%s", m.logsOfMinecraft())
			}
		})
	}
}

// logsOfMinecraft is the newest one.
func (m *machine) logsOfMinecraft() string {
	m.t.Helper()
	data, err := os.ReadFile(filepath.Join(m.p.ServerDir, "logs", "latest.log"))
	must(m.t, err)
	return string(data)
}

func TestNobodyIsWarnedWithoutAReason(t *testing.T) {
	t.Run("nobody plays", func(t *testing.T) {
		m, r := warned(t, forEver)
		must(t, r.Restart(t.Context(), api.StopOptions{}))
		must(t, r.Restart(t.Context(), api.StopOptions{Now: true}))
		must(t, r.Stop(t.Context(), api.StopOptions{}))
		m.wantTold("stop", "stop", "stop")
		if log := m.logsOfMinecraft(); strings.Contains(log, "No player") {
			t.Errorf("somebody was looked for:\n%s", log)
		}
	})
	t.Run("turned off", func(t *testing.T) {
		m, r := warned(t, "0s", "Ana")
		must(t, r.Restart(t.Context(), api.StopOptions{}))
		must(t, r.Stop(t.Context(), api.StopOptions{Now: true}))
		m.wantTold("stop", "stop")
		if n := m.game.pings.Load(); n != 0 {
			t.Errorf("%d pings", n)
		}
	})
	t.Run("it does not run", func(t *testing.T) {
		m, r := warned(t, forEver, "Ana")
		must(t, r.Kill(t.Context(), r.status().Started))
		r.until("stopped")
		must(t, r.Stop(t.Context(), api.StopOptions{}))
		m.wantTold()
	})
	t.Run("it is starting", func(t *testing.T) {
		m, r := warned(t, forEver, "Ana")
		must(t, r.Kill(t.Context(), r.status().Started))
		r.until("stopped")
		t.Setenv("FAKE_MODE", "slow")
		t.Setenv("FAKE_DELAY", "300ms")
		go r.Start(t.Context())
		eventually(t, "there is a Java", func() bool { st := r.status(); return st.Phase == "starting" && !st.Started.IsZero() })
		must(t, r.Stop(t.Context(), api.StopOptions{}))
		m.wantTold("stop")
	})
}

func TestUnknownPlayersAreWarned(t *testing.T) {
	for name, lost := range map[string]func(g *game){
		"no answer":      func(g *game) { g.online.Store(-1) },
		"nobody listens": func(g *game) { g.m.gameAt("127.0.0.1:1") },
	} {
		t.Run(name, func(t *testing.T) {
			m := newMachine(t)
			g := newGame(t, m, "Ana")
			lost(g)
			m.writeConfig("[server]\nwarn_players = \"1s\"\n")
			r := m.boot()
			r.until("running")
			done := r.asks(opStop, api.StopOptions{})
			warning(t, r)
			must(t, <-done)
			if all := m.told(); len(all) != 2 || all[1].at.Sub(all[0].at) < 900*time.Millisecond {
				t.Errorf("%v", all)
			}
		})
	}
}

func TestEverybodyLeavesDuringTheWarning(t *testing.T) {
	m, r := warned(t, forEver, "Ana")
	done := r.asks(opStop, api.StopOptions{})
	warning(t, r)
	m.game.online.Store(-1) // not knowing is not the same
	time.Sleep(50 * time.Millisecond)
	if op := r.status().Operation; op == nil || op.Step != api.StepWarning {
		t.Errorf("%+v", op)
	}
	m.game.have()
	must(t, <-done)
	m.wantTold("[Server] The server will stop in 1000 seconds", "stop")
}

func TestStopNow(t *testing.T) {
	for name, want := range map[string]string{opStop: "The server is stopping now", opRestart: "The server is restarting now: you can come back in a moment"} {
		t.Run(name, func(t *testing.T) {
			m, r := warned(t, forEver, "Ana")
			must(t, <-r.asks(name, api.StopOptions{Now: true}))
			m.wantTold("[Server] "+want, "stop")
		})
	}
}

func TestCancel(t *testing.T) {
	const length = 3
	for _, name := range []string{opStop, opRestart} {
		for second := range length {
			t.Run(fmt.Sprint(name, second), func(t *testing.T) {
				m, r := warned(t, fmt.Sprint(length, "s"), "Ana")
				before := r.d.sup.Snapshot()
				id := api.NewID()
				done := r.asks(name, api.StopOptions{ID: id})
				op := warning(t, r)
				if op.ID != id {
					t.Errorf("%+v", op)
				}
				eventually(t, "the messages", func() bool { return len(m.told()) > second })
				must(t, r.Cancel(t.Context(), id))
				if st := r.status(); st.Operation != nil || st.Phase != "running" {
					t.Errorf("it has not ended: %+v", st)
				}
				wantKey(t, <-done, "daemon.cancelled")
				if err := r.Cancel(t.Context(), id); err != api.ErrOtherOperation {
					t.Errorf("again: %v", err)
				}
				time.Sleep(time.Until(op.Until.Add(100 * time.Millisecond)))
				if s := r.d.sup.Snapshot(); s.PID != before.PID || s.Phase != supervisor.Running {
					t.Errorf("%+v, it was %+v", s, before)
				}
				all := m.told()
				if want := "[Server] Cancelled: the server will not " + name; len(all) != second+2 || all[len(all)-1].text != want {
					t.Errorf("%v", all)
				}
				st := m.state().Get()
				if st.StoppedOnPurpose || len(st.History) != 1 || st.History[0].Action != "cancel" || st.History[0].Detail != name || st.History[0].User != me(t) {
					t.Errorf("%+v", st)
				}
				m.game.have()
				must(t, r.Stop(t.Context(), api.StopOptions{}))
			})
		}
	}
}

// Whoever cancels means one operation, and not the one that came after it.
func TestCancelIsForOneOperation(t *testing.T) {
	m, r := warned(t, forEver, "Ana")
	first, second := api.NewID(), api.NewID()
	if err := r.Cancel(t.Context(), first); err != api.ErrOtherOperation {
		t.Errorf("nothing to cancel: %v", err)
	}
	restarted := r.asks(opRestart, api.StopOptions{ID: first})
	warning(t, r)
	wantKey(t, <-r.asks(opRestart, api.StopOptions{ID: second}), "daemon.busy_restart")
	if err := r.Cancel(t.Context(), second); err != api.ErrOtherOperation {
		t.Errorf("the one that did not begin: %v", err)
	}
	stopped := r.asks(opStop, api.StopOptions{ID: second}) // it takes over
	wantKey(t, <-restarted, "daemon.replaced")
	eventually(t, "the other warning", func() bool {
		op := r.status().Operation
		return op != nil && op.ID == second && op.Step == api.StepWarning
	})
	for _, id := range []string{first, ""} {
		if err := r.Cancel(t.Context(), id); err != api.ErrOtherOperation {
			t.Errorf("%q: %v", id, err)
		}
	}
	if op := r.status().Operation; op == nil || op.ID != second {
		t.Errorf("%+v", op)
	}
	must(t, r.Cancel(t.Context(), second))
	wantKey(t, <-stopped, "daemon.cancelled")
	m.wantTold("[Server] The server will restart in 1000 seconds", "[Server] The server will stop in 1000 seconds", "[Server] Cancelled: the server will not stop")
}

func TestTooLateToCancel(t *testing.T) {
	m := newMachine(t)
	newGame(t, m, "Ana", "Luis")
	m.writeConfig("[server]\nwarn_players = \"1s\"\n")
	t.Setenv("FAKE_MODE", "slow-stop")
	t.Setenv("FAKE_DELAY", "1s")
	r := m.boot()
	r.until("running")
	id := api.NewID()
	done := r.asks(opRestart, api.StopOptions{ID: id})
	warning(t, r)
	r.until("stopping")
	op := r.status().Operation
	if op == nil || op.ID != id || op.Step != api.StepStopping || op.Cancellable || !op.Until.IsZero() {
		t.Errorf("%+v", op)
	}
	if err := r.Cancel(t.Context(), id); err != api.ErrTooLate {
		t.Errorf("got %v", err)
	}
	for _, step := range []string{"players", "world"} {
		eventually(t, step, func() bool { return r.status().StopStep == step })
	}
	eventually(t, "it starts", func() bool { op := r.status().Operation; return op != nil && op.Step == api.StepStarting })
	must(t, <-done)
}

func TestTwoClientsDuringTheWarning(t *testing.T) {
	_, r := warned(t, forEver, "Ana")
	other := &running{Client: api.Dial(r.d.p.Socket), t: t, d: r.d}
	done := r.asks(opStop, api.StopOptions{})
	op := warning(t, other)
	if again := warning(t, r); !again.Until.Equal(op.Until) || again.ID != op.ID {
		t.Errorf("%+v and %+v", op, again)
	}
	wantKey(t, other.Stop(t.Context(), api.StopOptions{}), "daemon.busy_stop")
	wantKey(t, other.Start(t.Context()), "daemon.busy_stop")
	if _, err := other.Command(t.Context(), "list"); err != nil {
		t.Errorf("a command: %v", err)
	}
	both := make(chan error, 2)
	for _, c := range []*running{r, other} {
		go func() { both <- c.Cancel(t.Context(), op.ID) }()
	}
	if a, b := <-both, <-both; a != nil && b != nil || a != nil && a != api.ErrOtherOperation || b != nil && b != api.ErrOtherOperation {
		t.Errorf("%v, %v", a, b)
	}
	wantKey(t, <-done, "daemon.cancelled")
	if n := len(r.status().History); n != 2 { // with the list
		t.Errorf("%+v", r.status().History)
	}
}

// Whatever ends Minecraft, what was asked for is done at once.
func TestMinecraftEndsDuringTheWarning(t *testing.T) {
	for end, crashes := range map[string]int{"stop": 0, "crash": 1, "crash-report": 1, "kill": 0} {
		for _, name := range []string{opStop, opRestart} {
			if end == "kill" && name == opRestart {
				continue // see TestForceDuringARestart
			}
			t.Run(end+" during a "+name, func(t *testing.T) {
				m, r := warned(t, forEver, "Ana")
				before := r.d.sup.Snapshot().PID
				done := r.asks(name, api.StopOptions{})
				warning(t, r)
				if end == "kill" {
					must(t, r.Kill(t.Context(), r.status().Started))
				} else {
					must(t, r.d.sup.Send(end))
				}
				must(t, <-done)
				s := r.d.sup.Snapshot()
				if name == opRestart && (s.Phase != supervisor.Running || s.PID == before) || name == opStop && s.Phase != supervisor.Stopped {
					t.Errorf("%+v", s)
				}
				st := m.state().Get()
				if len(st.Crashes) != crashes || st.StoppedOnPurpose != (name == opStop) {
					t.Errorf("%+v", st)
				}
				for _, e := range m.told()[1:] {
					if e.text != "stop" {
						t.Errorf("the players were told %q", e.text)
					}
				}
			})
		}
	}
}

// While the players are counted nobody has been told anything, so there is nothing to
// take back.
func TestEndedWhileAsking(t *testing.T) {
	for end, want := range map[string]string{"cancel": "daemon.cancelled", "shutdown": "supervisor.shutting_down", "replace": "daemon.replaced", "kill": "daemon.replaced"} {
		for _, now := range []bool{false, true} {
			t.Run(fmt.Sprint(end, now), func(t *testing.T) {
				m, r := warned(t, forEver, "Ana")
				answer := make(chan struct{})
				slow := func(int64) { <-answer }
				m.game.late.Store(&slow)
				t.Cleanup(func() { close(answer) })
				id := api.NewID()
				done := r.asks(opRestart, api.StopOptions{ID: id, Now: now})
				eventually(t, "the count", func() bool { return m.game.pings.Load() > 0 })
				if op := r.status().Operation; op == nil || op.Step != api.StepAsking || !op.Cancellable {
					t.Errorf("%+v", op)
				}
				var told []string
				switch end {
				case "cancel":
					must(t, r.Cancel(t.Context(), id))
				case "shutdown":
					r.shutdown()
				case "kill":
					must(t, r.Kill(t.Context(), r.status().Started))
				case "replace":
					told = []string{"[Server] The server is stopping now", "stop"}
					must(t, r.Stop(t.Context(), api.StopOptions{Now: true}))
				}
				wantKey(t, <-done, want)
				m.wantTold(told...)
				if end == "cancel" {
					if st := r.status(); st.Phase != "running" || st.Operation != nil || len(st.History) != 1 || st.History[0].Action != "cancel" {
						t.Errorf("%+v", st)
					}
				}
			})
		}
	}
}

// Until a restart begins to stop Minecraft, a forced stop replaces it like any stop. Then
// it only helps it, unless another stop has replaced it.
func TestForceDuringARestart(t *testing.T) {
	stays := func(t *testing.T, m *machine, r *running) {
		t.Helper()
		r.until("stopped")
		r.free()
		time.Sleep(100 * time.Millisecond)
		if st := r.status(); st.Phase != "stopped" || !m.state().Get().StoppedOnPurpose || st.History[0].Action != "kill" {
			t.Errorf("%+v", st)
		}
	}
	t.Run("during the warning", func(t *testing.T) {
		m, r := warned(t, forEver, "Ana")
		done := r.asks(opRestart, api.StopOptions{})
		warning(t, r)
		wantKey(t, r.Kill(t.Context(), r.status().Since), "daemon.other_run")
		time.Sleep(50 * time.Millisecond)
		if op := r.status().Operation; op == nil || op.Step != api.StepWarning {
			t.Errorf("what did nothing ended the restart: %+v", op)
		}
		must(t, r.Kill(t.Context(), r.status().Started))
		wantKey(t, <-done, "daemon.replaced")
		stays(t, m, r)
		m.wantTold("[Server] The server will restart in 1000 seconds")
	})
	t.Run("after another stop", func(t *testing.T) {
		m := newMachine(t)
		t.Setenv("FAKE_MODE", "ignore-stop")
		r := m.warned(forEver)
		restarted := r.asks(opRestart, api.StopOptions{})
		r.until("stopping")
		stopped := r.asks(opStop, api.StopOptions{})
		wantKey(t, <-restarted, "daemon.replaced")
		eventually(t, "the stop is remembered", func() bool { return m.state().Get().StoppedOnPurpose })
		must(t, r.Kill(t.Context(), r.status().Started))
		must(t, <-stopped)
		stays(t, m, r)
	})
}

// Somebody types stop in the game. Java still has to save, but there is nothing to wait
// for nor to cancel.
func TestStopFromTheGameDuringTheWarning(t *testing.T) {
	for _, name := range []string{opStop, opRestart} {
		t.Run(name, func(t *testing.T) {
			m := newMachine(t)
			t.Setenv("FAKE_MODE", "slow-stop")
			t.Setenv("FAKE_DELAY", "3s")
			r := m.warned(forEver, "Ana")
			before := r.d.sup.Snapshot().PID
			id := api.NewID()
			done := r.asks(name, api.StopOptions{ID: id})
			warning(t, r)
			must(t, r.d.sup.Send("stop"))
			r.until("stopping")
			if s := r.d.sup.Snapshot(); s.PID != before || s.StopStep == "" {
				t.Errorf("it waited until Java ended: %+v", s)
			}
			if err := r.Cancel(t.Context(), id); err != api.ErrTooLate {
				t.Errorf("cancel: %v", err)
			}
			must(t, <-done)
			s := r.d.sup.Snapshot()
			if name == opRestart && (s.Phase != supervisor.Running || s.PID == before) || name == opStop && s.Phase != supervisor.Stopped {
				t.Errorf("%+v", s)
			}
			if st := m.state().Get(); len(st.Crashes) != 0 || st.StoppedOnPurpose != (name == opStop) {
				t.Errorf("%+v", st)
			}
		})
	}
}

// The same just before the operation finds out.
func TestStopFromTheGameIsSeenAtOnce(t *testing.T) {
	begin := func(t *testing.T) (*machine, *running) {
		m := newMachine(t)
		t.Setenv("FAKE_MODE", "slow-stop")
		t.Setenv("FAKE_DELAY", "2s")
		m.o.poll = time.Second
		return m, m.warned(forEver, "Ana")
	}
	stops := func(r *running) {
		must(r.t, r.d.sup.Send("stop"))
		eventually(r.t, "Minecraft says it", func() bool { return r.d.sup.Snapshot().Closing })
	}
	t.Run("cancelled", func(t *testing.T) {
		_, r := begin(t)
		id := api.NewID()
		done := r.asks(opStop, api.StopOptions{ID: id})
		warning(t, r)
		stops(r)
		if op := r.status().Operation; op == nil || op.Step != api.StepWarning {
			t.Skip("too slow to see it") // it has found out
		}
		if err := r.Cancel(t.Context(), id); err != api.ErrTooLate {
			t.Errorf("got %v", err)
		}
		must(t, <-done)
	})
	t.Run("asking", func(t *testing.T) {
		m, r := begin(t)
		answer := make(chan struct{})
		slow := func(int64) { <-answer }
		m.game.late.Store(&slow)
		t.Cleanup(func() { close(answer) })
		done := r.asks(opStop, api.StopOptions{})
		eventually(t, "the count", func() bool { return m.game.pings.Load() > 0 })
		stops(r)
		must(t, <-done)
		m.wantTold("stop")
		if strings.Contains(m.logged(), "warning the players") { // it does not read its console any more
			t.Error("it tried to warn the players")
		}
	})
}

// With a SIGTERM nobody is told anything, and nothing waits.
func TestShutdownDuringTheWarning(t *testing.T) {
	for _, name := range []string{opStop, opRestart} {
		m, r := warned(t, forEver, "Ana")
		done := r.asks(name, api.StopOptions{})
		warning(t, r)
		r.shutdown()
		wantKey(t, <-done, "supervisor.shutting_down")
		m.wantTold("[Server] The server will " + name + " in 1000 seconds")
		if _, err := os.Stat(filepath.Join(m.p.ServerDir, "saved.txt")); err != nil {
			t.Errorf("Minecraft did not save: %v", err)
		}
		m.boot().until("running") // it had not been stopped yet
	}
}

// A Minecraft that reads nothing does not hold the stop.
func TestWarningThatCannotBeSent(t *testing.T) {
	_, r := warned(t, "4s", "Ana")
	thaw := r.freeze()
	for r.d.sup.Send("say "+strings.Repeat("x", 4000)) == nil {
	}
	begun := time.Now()
	done := r.asks(opStop, api.StopOptions{})
	op := warning(t, r)
	r.until("stopping")
	if late := time.Since(op.Until); late > 2*time.Second {
		t.Errorf("%v late, %v after it began", late, time.Since(begun))
	}
	thaw()
	must(t, <-done)
}

func TestReloadDuringTheWarning(t *testing.T) {
	m := newMachine(t)
	newGame(t, m, "Ana")
	m.writeConfig("[server]\nwarn_players = \"" + forEver + "\"\n")
	s := m.serveRunning()
	java := s.java()
	s.install(program(newVersion))
	id := api.NewID()
	stopped := make(chan error, 1)
	go func() { stopped <- s.Stop(t.Context(), api.StopOptions{ID: id}) }()
	warning(t, s)
	s.signal(syscall.SIGHUP)
	eventually(t, "it waits", func() bool { return strings.Contains(m.logged(), "waiting for what is in progress") })
	time.Sleep(300 * time.Millisecond)
	if st := s.status(); st.Version != oldVersion || st.Operation == nil || st.Operation.ID != id {
		t.Errorf("it did not wait: %+v", st)
	}
	must(t, s.Cancel(t.Context(), id))
	wantKey(t, <-stopped, "daemon.cancelled")
	eventually(t, "the handoff", func() bool { st, err := s.Status(t.Context()); return err == nil && st.Version == newVersion })
	if st := s.status(); st.Phase != "running" || s.java() != java {
		t.Errorf("%+v", st)
	}

	// The same, but what it waits for goes on until the end.
	m.writeConfig("[server]\nwarn_players = \"2s\"\n")
	eventually(t, "the settings", func() bool { return strings.Contains(m.logged(), "the settings have changed") })
	s.install(program(oldVersion))
	go func() { stopped <- s.Restart(t.Context(), api.StopOptions{}) }()
	warning(t, s)
	s.signal(syscall.SIGHUP)
	must(t, <-stopped)
	eventually(t, "the handoff back", func() bool { st, err := s.Status(t.Context()); return err == nil && st.Version == oldVersion })
	if st := s.status(); st.Phase != "running" || s.java() == java {
		t.Errorf("%+v", st)
	}
	s.stopAndCheck()
}
