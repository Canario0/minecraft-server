// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

// stopping is a status in the middle of that operation.
func stopping(phase, name, id, step string, left time.Duration) api.Status {
	st := up(phase, 0)
	st.Operation = &api.Operation{ID: id, Name: name, User: "ana", Step: step, Cancellable: step == api.StepWarning}
	if step == api.StepWarning {
		st.Operation.Until = time.Now().Add(left)
	}
	return st
}

func TestStopShowsTheWarning(t *testing.T) {
	for lang, want := range map[string][]string{
		"en": {"Warning the players: 90 s. Ctrl+C cancels it\n", "Stopping Minecraft; it saves the world first\n", "Minecraft has stopped\n"},
		"es": {"Avisando a los jugadores: 90 s. Ctrl+C lo cancela\n", "Parando Minecraft; antes guarda el mundo\n", "Minecraft se ha parado\n"},
	} {
		var id atomic.Value
		var looks atomic.Int64
		enough := make(chan struct{})
		b := &fakeBackend{}
		b.stops = func(name string, o api.StopOptions) error {
			if name != "stop" || o.ID == "" || o.Now {
				t.Errorf("%s %+v", name, o)
			}
			id.Store(o.ID)
			<-enough
			return nil
		}
		b.status = func() api.Status {
			mine, _ := id.Load().(string)
			if mine == "" {
				return up("running", 0)
			}
			switch n := looks.Add(1); {
			case n == 1: // of somebody else, who was before
				return stopping("running", "restart", "other", api.StepWarning, 50*time.Second)
			case n < 5:
				return stopping("running", "stop", mine, api.StepWarning, 90*time.Second)
			case n == 8:
				close(enough)
			}
			return stopping("stopping", "stop", mine, api.StepStopping, 0)
		}
		serve(t, place(t), b)
		t.Setenv("LC_ALL", lang)
		if code, out, errOut := call("stop"); code != 0 || out != strings.Join(want, "") || errOut != "" {
			t.Errorf("%s: %d %q %q, want %q", lang, code, out, errOut, want)
		}
	}
}

func TestStopNow(t *testing.T) {
	var got []string
	b := &fakeBackend{stops: func(name string, o api.StopOptions) error {
		if o.Now {
			name += " now"
		}
		got = append(got, name)
		return nil
	}}
	serve(t, place(t), b)
	for _, args := range [][]string{{"stop", "--now"}, {"restart", "--now"}, {"restart"}} {
		if code, _, errOut := call(args...); code != 0 {
			t.Errorf("%v: %d %s", args, code, errOut)
		}
	}
	if strings.Join(got, ",") != "stop now,restart now,restart" {
		t.Errorf("%q", got)
	}
}

// interrupting runs mcsctl for somebody who presses Ctrl+C when told to.
func interrupting(press <-chan os.Signal, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	a := newApp("9.9", &out, &errOut)
	a.interrupts = func() (<-chan os.Signal, func()) { return press, func() {} }
	code = a.run(args)
	return code, out.String(), errOut.String()
}

func TestInterruptedStop(t *testing.T) {
	cancelled := &api.Error{Code: 409, Msgs: []i18n.Message{msg("daemon.cancelled", "ana")}}
	missing := api.Fail(404, "api.not_found", "/v1/cancel")
	for name, tt := range map[string]struct {
		answers []error // to each attempt to cancel
		ends    bool    // the stop ends when there are no more
		code    int
		out     string
	}{
		"cancelled":              {[]error{nil}, true, 130, "Cancelled: Minecraft goes on"},
		"before it begins":       {[]error{api.ErrOtherOperation, api.ErrOtherOperation, nil}, true, 130, "Cancelled: Minecraft goes on"},
		"too late":               {[]error{api.ErrTooLate}, false, 130, "It goes on without this command"},
		"unknown to the service": {[]error{missing}, false, 130, "It is not known whether it has been cancelled"},
		"it cannot tell":         {[]error{api.Fail(500, "api.internal")}, false, 130, "It is not known whether it has been cancelled"},
		"it has just finished":   {[]error{api.ErrOtherOperation}, true, 1, ""},
	} {
		t.Run(name, func(t *testing.T) {
			press, ended := make(chan os.Signal, 1), make(chan struct{})
			var id atomic.Value
			n := 0
			b := &fakeBackend{stops: func(_ string, o api.StopOptions) error {
				id.Store(o.ID)
				press <- os.Interrupt
				<-ended
				return cancelled
			}}
			b.cancel = func(got string) error {
				if got != id.Load() {
					t.Errorf("it cancels %q", got)
				}
				err := tt.answers[min(n, len(tt.answers)-1)]
				if n++; n == len(tt.answers) && tt.ends {
					close(ended)
				}
				return err
			}
			stop := serve(t, place(t), b)
			code, out, _ := interrupting(press, "stop")
			if !tt.ends {
				close(ended)
			}
			stop()
			if code != tt.code || !strings.Contains(out, tt.out) || strings.Contains(out, "has stopped") {
				t.Errorf("%d %q", code, out)
			}
		})
	}
}

// The service does not say whether it has cancelled it.
func TestInterruptedTwice(t *testing.T) {
	for _, begun := range []bool{false, true} {
		press, over := make(chan os.Signal, 2), make(chan struct{})
		var id atomic.Value
		var once sync.Once
		b := &fakeBackend{stops: func(_ string, o api.StopOptions) error {
			id.Store(o.ID)
			if !begun {
				press <- os.Interrupt
			}
			<-over
			return nil
		}}
		b.status = func() api.Status {
			mine, _ := id.Load().(string)
			if mine == "" || !begun {
				return up("running", 0)
			}
			return stopping("stopping", "stop", mine, api.StepStopping, 0)
		}
		b.cancel = func(string) error {
			press <- os.Interrupt
			<-over
			return nil
		}
		stop := serve(t, place(t), b)
		a, out := newApp("9.9", nil, io.Discard), &syncBuffer{}
		a.out = writerFunc(func(p []byte) (int, error) {
			if strings.Contains(string(p), "Stopping Minecraft") {
				once.Do(func() { press <- os.Interrupt })
			}
			return out.Write(p)
		})
		a.interrupts = func() (<-chan os.Signal, func()) { return press, func() {} }
		code := a.run([]string{"stop"})
		close(over)
		stop()
		want := map[bool]string{false: "It is not known whether it has been cancelled. To see it: mcsctl status\n", true: "It goes on without this command. To see how: mcsctl status\n"}[begun]
		if code != 130 || !strings.HasSuffix(out.String(), want) {
			t.Errorf("begun %v: %d %q, want %q", begun, code, out, want)
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// Whoever presses Ctrl+C before anything has been asked for wants nothing to be.
func TestInterruptedBeforeTheRequest(t *testing.T) {
	for _, args := range [][]string{{"stop"}, {"stop", "--now"}, {"restart"}, {"restart", "--now"}} {
		for presses := 1; presses <= 2; presses++ {
			for _, slow := range []bool{true, false} { // the service, with the first status
				t.Run(fmt.Sprint(args, presses, slow), func(t *testing.T) {
					press, answer := make(chan os.Signal, 2), make(chan struct{})
					var sent atomic.Int64
					b := &fakeBackend{stops: func(string, api.StopOptions) error { sent.Add(1); return nil }}
					b.cancel = func(string) error { return api.ErrOtherOperation }
					b.status = func() api.Status {
						for range presses {
							select {
							case press <- os.Interrupt:
							default:
							}
						}
						if slow {
							<-answer
						}
						return up("running", 0)
					}
					stop := serve(t, place(t), b)
					type result struct {
						code        int
						out, errOut string
					}
					left := make(chan result, 1)
					go func() {
						code, out, errOut := interrupting(press, args...)
						left <- result{code, out, errOut}
					}()
					var got result
					select {
					case got = <-left:
						close(answer)
					case <-time.After(patience / 10):
						t.Error("it does not leave")
						close(answer)
						got = <-left
					}
					stop()
					if want := (result{130, "Minecraft has been left as it was\n", ""}); got != want {
						t.Errorf("%+v", got)
					}
					if n := sent.Load(); n != 0 {
						t.Errorf("%d requests", n)
					}
				})
			}
		}
	}
}

// Somebody else did it, and the command has not done what it was asked to.
func TestStopCancelledByAnother(t *testing.T) {
	b := &fakeBackend{err: &api.Error{Code: 409, Msgs: []i18n.Message{msg("daemon.cancelled", "luis")}}}
	serve(t, place(t), b)
	if code, out, errOut := call("stop"); code != 1 || errOut != "Error: cancelled by luis: Minecraft goes on\n" || strings.Contains(out, "stopped") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
}

func TestStatusShowsTheWarning(t *testing.T) {
	b := &fakeBackend{}
	serve(t, place(t), b)
	for name, want := range map[string][2]string{
		"stop":    {"It stops in 7 s: the players are being warned\n", "Se para en 7 s: se está avisando a los jugadores\n"},
		"restart": {"It restarts in 7 s: the players are being warned\n", "Se reinicia en 7 s: se está avisando a los jugadores\n"},
		"backup":  {"A backup begins in 7 s: the players are being warned\n", "Un backup empieza en 7 s: se está avisando a los jugadores\n"},
		"restore": {"It stops in 7 s to restore a backup: the players are being warned\n", "Se para en 7 s para restaurar un backup: se está avisando a los jugadores\n"},
		"update":  {"It stops in 7 s to update: the players are being warned\n", "Se para en 7 s para actualizarlo: se está avisando a los jugadores\n"},
		"upgrade": {"It stops in 7 s to change the version of the game: the players are being warned\n", "Se para en 7 s para cambiar la versión del juego: se está avisando a los jugadores\n"},
		"delete":  {"It stops in 7 s to be deleted: the players are being warned\n", "Se para en 7 s para borrarlo: se está avisando a los jugadores\n"},
		"mods":    {"It stops in 7 s to change its mods: the players are being warned\n", "Se para en 7 s para cambiar sus mods: se está avisando a los jugadores\n"},
	} {
		b.status = func() api.Status { return stopping("running", name, "x", api.StepWarning, 6900*time.Millisecond) }
		for i, lang := range []string{"en", "es"} {
			t.Setenv("LC_ALL", lang)
			if code, out, _ := call("status"); code != 0 || !strings.HasSuffix(out, want[i]) || !strings.Contains(out, "  Fabric 26.3") || strings.Contains(out, strings.Repeat(" ", 20)) {
				t.Errorf("%s %s: %d\n%s", lang, name, code, out)
			}
		}
	}
}

func TestStopAndRestartHelp(t *testing.T) {
	place(t)
	for lang, want := range map[string][]string{"en": {"--now", "Ctrl+C", "warn_players", "stop_timeout"}, "es": {"--now", "Ctrl+C", "warn_players", "stop_timeout"}} {
		t.Setenv("LC_ALL", lang)
		for _, name := range []string{"stop", "restart"} {
			_, out, _ := call(name, "--help")
			for _, w := range want {
				if !strings.Contains(out, w) {
					t.Errorf("%s: no %q in %s", lang, w, out)
				}
			}
		}
	}
}

func TestStopHelpShowsTheDefaults(t *testing.T) {
	place(t)
	def := config.Default().Server
	shown := []string{config.FormatDuration(def.WarnPlayers), config.FormatDuration(def.StopTimeout)}
	stale := map[string][]string{"en": {"10 seconds", "a minute"}, "es": {"10 segundos", "un minuto"}}
	for lang, old := range stale {
		t.Setenv("LC_ALL", lang)
		for _, name := range []string{"stop", "restart"} {
			_, out, _ := call(name, "--help")
			for _, w := range shown {
				if !strings.Contains(out, " "+w+" ") {
					t.Errorf("%s %s: no %q in %s", lang, name, w, out)
				}
			}
			for _, w := range old {
				if strings.Contains(out, w) {
					t.Errorf("%s %s: stale %q in %s", lang, name, w, out)
				}
			}
		}
	}
}

// It leaves Minecraft stopped, so it waits until the restart has ended too. What it says
// is the same in every step.
func TestStopForceDuringARestart(t *testing.T) {
	for _, tt := range []struct{ phase, step string }{
		{"running", api.StepWarning}, {"stopping", api.StepStopping}, {"stopped", api.StepStopping}, {"starting", api.StepStarting},
	} {
		n := 0
		b := &fakeBackend{}
		b.status = func() api.Status {
			if b.calls == nil {
				return stopping(tt.phase, "restart", "x", tt.step, time.Minute)
			}
			if n++; n < 3 { // it has not ended yet
				return stopping("stopped", "restart", "x", tt.step, time.Minute)
			}
			return up("stopped", 0)
		}
		serve(t, place(t), b)
		code, out, errOut := call("stop", "--force", "--yes")
		if code != 0 || errOut != "" || !strings.HasSuffix(out, "Minecraft has been ended without saving the world\n") || n < 3 || b.restart != "" {
			t.Errorf("%+v: %d %q %q, %d looks, restart %q", tt, code, out, errOut, n, b.restart)
		}
	}
}

// With --yes there was no question about one Minecraft, so it is whichever there is when
// it gets there.
func TestStopForceWhileARestartLaunches(t *testing.T) {
	b := &fakeBackend{}
	var killed []time.Time
	first, second := stopping("stopped", "restart", "x", api.StepStarting, 0), stopping("starting", "restart", "x", api.StepStarting, 0)
	first.Started = time.Time{}
	b.kill = func(o api.KillOptions) error {
		killed = append(killed, o.Started)
		if !o.Started.Equal(second.Started) {
			return api.Fail(409, "daemon.other_run")
		}
		return nil
	}
	looks := 0
	b.status = func() api.Status {
		switch looks++; {
		case looks == 1:
			return first
		case len(killed) < 2:
			return second
		}
		return up("stopped", 0)
	}
	serve(t, place(t), b)
	// It is said once: with --yes there is no Minecraft in particular.
	if code, out, errOut := call("stop", "--force", "--yes"); code != 0 || errOut != "" || len(killed) != 2 || !killed[0].IsZero() || out != "Forcing Minecraft to stop\nMinecraft has been ended without saving the world\n" {
		t.Errorf("%d %q %q %v", code, out, errOut, killed)
	}
}

func TestStopHelpSaysThatItStaysStopped(t *testing.T) {
	place(t)
	for lang, want := range map[string]string{
		"en": "Minecraft stays stopped, with or without --force, even during a restart.",
		"es": "Minecraft se queda parado, con o sin --force, aunque se esté reiniciando.",
	} {
		t.Setenv("LC_ALL", lang)
		if _, out, _ := call("stop", "--help"); !strings.Contains(strings.Join(strings.Fields(out), " "), want) {
			t.Errorf("%s: %s", lang, out)
		}
	}
}

// inTerminal runs mcsctl in a shell that owns a terminal, so that Ctrl+C is a signal, and
// shows its exit code.
func inTerminal(t *testing.T, args ...string) *screen {
	t.Helper()
	person, program, err := openPTY()
	must(t, err)
	// The shell stays, because with it the terminal would go, and what is in it.
	cmd := exec.Command("/bin/sh", append([]string{"-c", `trap : INT; "$0" "$@"; echo "exit code $?"; read x`, mcsctl}, args...)...)
	s := &screen{t: t, cmd: cmd, keys: person, tty: program, done: make(chan struct{})}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = program, program, program
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	must(t, cmd.Start())
	testutil.Guard(t, -cmd.Process.Pid, filepath.Dir(os.Getenv("MCSCTL_STATE_DIR")))
	go io.Copy(&s.out, person)
	go func() { cmd.Wait(); close(s.done) }()
	t.Cleanup(func() {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-s.done
		program.Close()
		person.Close()
	})
	return s
}

func TestCtrlCDuringTheWarning(t *testing.T) {
	testutil.NotAsRoot(t)
	p := place(t)
	t.Setenv("TERM", "xterm")
	installServer(t, p.ServerDir)
	// Nobody answers there, so it is not known whether anybody plays.
	must(t, os.WriteFile(filepath.Join(p.ServerDir, "server.properties"), []byte("server-ip=127.0.0.1\nserver-port=1\n"), 0o644))
	must(t, os.WriteFile(p.Config, []byte("[server]\nwarn_players = \"60s\"\n"), 0o644))
	t.Setenv("FAKE_MODE", "ignore-stop")
	service := startService(t, p)
	before, err := api.Dial(p.Socket).Status(t.Context())
	must(t, err)
	for _, name := range []string{"stop", "restart"} {
		s := inTerminal(t, name)
		s.shows("Warning the players: 60 s. Ctrl+C cancels it")
		s.shows("Warning the players: 59 s. Ctrl+C cancels it")
		if lines := strings.Count(s.out.String(), "\n"); lines != 0 {
			t.Errorf("%d lines: %q", lines, s.out.String())
		}
		io.WriteString(s.keys, "\x03")
		s.shows("exit code 130")
		if out := s.out.String(); !regexp.MustCompile(`\r\nCancelled: Minecraft goes on`).MatchString(out) || strings.Contains(out, "Error") {
			t.Errorf("%q", out)
		}
		st, err := api.Dial(p.Socket).Status(t.Context())
		must(t, err)
		if st.Phase != "running" || !st.Started.Equal(before.Started) || st.Operation != nil {
			t.Errorf("%+v", st)
		}
	}

	// Once it has begun, Ctrl+C only leaves.
	s := inTerminal(t, "stop", "--now")
	s.shows("Stopping Minecraft")
	io.WriteString(s.keys, "\x03")
	s.shows("exit code 130")
	s.shows("It goes on without this command")
	waitPhase(t, p, "stopping")
	must(t, service.Process.Signal(syscall.SIGTERM))
	must(t, service.Wait())
}
