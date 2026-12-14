package cli

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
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
		"cancelled":            {[]error{nil}, true, 130, "Cancelled: Minecraft goes on"},
		"before it begins":     {[]error{api.ErrOtherOperation, api.ErrOtherOperation, nil}, true, 130, "Cancelled: Minecraft goes on"},
		"too late":             {[]error{api.ErrTooLate}, false, 130, "It goes on without this command"},
		"older service":        {[]error{missing}, false, 130, "It goes on without this command"},
		"it has just finished": {[]error{api.ErrOtherOperation}, true, 1, ""},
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

// A forced stop during a restart is how the restart gets done, also before it begins to
// stop Minecraft.
func TestStopForceDuringTheWarningOfARestart(t *testing.T) {
	n := 0
	b := &fakeBackend{}
	b.status = func() api.Status {
		if b.calls == nil {
			return stopping("running", "restart", "x", api.StepWarning, time.Minute)
		}
		if n++; n < 3 {
			return stopping("stopped", "restart", "x", api.StepStopping, 0)
		}
		return stopping("starting", "restart", "x", api.StepStarting, 0)
	}
	serve(t, place(t), b)
	if code, out, errOut := call("stop", "--force", "--yes"); code != 0 || errOut != "" || strings.Contains(out, "has stopped") || !strings.Contains(out, "starting again") {
		t.Errorf("%d %q %q", code, out, errOut)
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
	notAsRoot(t)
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
