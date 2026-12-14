package cli

import (
	"context"
	"encoding/base64"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/tui"
)

// screen is a program in a terminal of its own, of 80x24.
type screen struct {
	t      *testing.T
	cmd    *exec.Cmd
	keys   *os.File // to write to
	tty    *os.File // the side of the program
	before unix.Termios
	out    syncBuffer
	done   chan struct{}
}

func show(t *testing.T, cmd *exec.Cmd) *screen {
	t.Helper()
	person, program, err := openPTY()
	must(t, err)
	s := &screen{t: t, cmd: cmd, keys: person, tty: program, done: make(chan struct{})}
	must(t, unix.IoctlSetWinsize(int(program.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 24, Col: 80}))
	s.before = s.termios()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = program, program, program
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // macOS takes the terminal away when its owner ends
	must(t, cmd.Start())
	go io.Copy(&s.out, person)
	go func() { cmd.Wait(); close(s.done) }()
	t.Cleanup(func() {
		cmd.Process.Kill()
		<-s.done
		program.Close()
		person.Close()
	})
	return s
}

func (s *screen) termios() unix.Termios {
	s.t.Helper()
	got, err := unix.IoctlGetTermios(int(s.keys.Fd()), getTermios)
	must(s.t, err)
	return *got
}

func (s *screen) shows(text string) {
	s.t.Helper()
	for end := time.Now().Add(patience); !strings.Contains(s.out.String(), text); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			s.t.Fatalf("no %q in %q", text, s.out.String())
		}
	}
}

// ends waits for it and checks that the terminal is as it was.
func (s *screen) ends(code int) {
	s.t.Helper()
	select {
	case <-s.done:
	case <-time.After(patience):
		s.t.Fatal("it does not end")
	}
	if got := s.cmd.ProcessState.ExitCode(); got != code {
		s.t.Errorf("exit code %d, want %d: %q", got, code, s.out.String())
	}
	s.shows(leaveScreen)
	out := s.out.String()
	for on, off := range map[string]string{enterScreen: leaveScreen, "\x1b[?25l": "\x1b[?25h", "\x1b[?1002h": "\x1b[?1002l"} {
		if strings.LastIndex(out, on) > strings.LastIndex(out, off) {
			s.t.Errorf("%q is not undone in %q", on, out)
		}
	}
	if got := s.termios(); !reflect.DeepEqual(got, s.before) {
		s.t.Errorf("the terminal was %+v and is %+v", s.before, got)
	}
}

const enterScreen, leaveScreen = "\x1b[?1049h", "\x1b[?1049l"

var colours = regexp.MustCompile(`\x1b\[([0-9;]*;)?(3[0-8]|4[0-8]|9[0-7])(;[0-9;]*)?m`)

func TestTUI(t *testing.T) {
	p := place(t)
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("NO_COLOR", "")
	serve(t, p, &fakeBackend{status: func() api.Status { return up("running", time.Hour) }})
	for name, leave := range map[string]func(*screen){
		"q":       func(s *screen) { io.WriteString(s.keys, "q") },
		"ctrl+c":  func(s *screen) { io.WriteString(s.keys, "\x03") },
		"SIGTERM": func(s *screen) { s.cmd.Process.Signal(syscall.SIGTERM) },
		"SIGINT":  func(s *screen) { s.cmd.Process.Signal(syscall.SIGINT) },
		"SIGHUP":  func(s *screen) { s.cmd.Process.Signal(syscall.SIGHUP) },
		"SIGQUIT": func(s *screen) { s.cmd.Process.Signal(syscall.SIGQUIT) },
	} {
		t.Run(name, func(t *testing.T) {
			s := show(t, exec.Command(mcsctl))
			s.shows(enterScreen)
			s.shows("● Running")
			if !colours.MatchString(s.out.String()) {
				t.Error("no colours")
			}
			leave(s)
			s.ends(0)
		})
	}
}

func TestTUISettings(t *testing.T) {
	p := place(t)
	t.Setenv("TERM", "xterm-256color")
	serve(t, p, &fakeBackend{status: func() api.Status { return up("running", time.Hour) }})
	must(t, os.WriteFile(p.Config, []byte("[ui]\nlanguage = \"es\"\nmouse = false\n"), 0o644))
	t.Setenv("NO_COLOR", "yes")
	s := show(t, exec.Command(mcsctl))
	s.shows("● En marcha")
	s.shows("Fabric 26.3")
	io.WriteString(s.keys, "2")
	s.shows("Consola ·")
	io.WriteString(s.keys, "\x03")
	s.ends(0)
	if c := colours.FindString(s.out.String()); c != "" {
		t.Errorf("a colour, %q, with NO_COLOR", c)
	}
	if strings.Contains(s.out.String(), "\x1b[?1002h") {
		t.Error("it uses the mouse")
	}
}

// What is dragged over goes to the clipboard of the terminal, clean.
func TestTUICopies(t *testing.T) {
	p := place(t)
	t.Setenv("TERM", "xterm-256color")
	write(t, p, "latest.log", info("<Ana> hola\x1b[2J\x07 家"))
	serve(t, p, &fakeBackend{status: func() api.Status { return up("running", time.Hour) }})
	s := show(t, exec.Command(mcsctl))
	s.shows("● Running")
	io.WriteString(s.keys, "2")
	s.shows("hola")
	// The first row of the log, from the first column of the text to past its end.
	io.WriteString(s.keys, "\x1b[<0;4;4M\x1b[<32;30;4M\x1b[<32;60;4M\x1b[<0;60;4m")
	s.shows("\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("12:00:00 <Ana> hola 家")) + "\x07")
	s.shows("Sent to the clipboard")
	io.WriteString(s.keys, "\x03")
	s.ends(0)
}

// What was not sent is said in the terminal of always.
func TestTUISaysWhatWasNotSent(t *testing.T) {
	p := place(t)
	t.Setenv("TERM", "xterm-256color")
	write(t, p, "latest.log", info("hello there"))
	b := &fakeBackend{status: func() api.Status { return up("running", time.Hour) }, hold: make(chan struct{})}
	serve(t, p, b)
	defer close(b.hold)
	s := show(t, exec.Command(mcsctl))
	s.shows("● Running")
	io.WriteString(s.keys, "2")
	s.shows("hello there")
	io.WriteString(s.keys, "first\rsecond\rthird\r")
	s.shows("Waiting to be sent")
	io.WriteString(s.keys, "\x03")
	s.shows("Sending what you had entered")
	s.ends(0) // by itself, after a few seconds
	_, after, _ := strings.Cut(s.out.String(), leaveScreen)
	if !strings.Contains(after, "may have been done or not: first\r\nThese commands were not sent: second · third\r\n") {
		t.Errorf("%q", after)
	}
}

// What a panic leaves behind is a terminal that works.
func TestTUIPanic(t *testing.T) {
	place(t)
	t.Setenv("TERM", "xterm-256color")
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), helperVar+"=panic")
	s := show(t, cmd)
	s.shows("on purpose")
	s.ends(1)
}

type panics struct{ tui.Backend }

func (panics) Status(context.Context) (api.Status, error) {
	time.Sleep(300 * time.Millisecond)
	panic("on purpose")
}

func panicInTUI() int {
	if err := tui.Run(context.Background(), panics{}, i18n.New("en"), true, os.Stderr); err != nil {
		return 1
	}
	return 0
}

// There is no shell to come back from, so it must not wait for one.
func TestTUISuspendWithoutShell(t *testing.T) {
	p := place(t)
	t.Setenv("TERM", "xterm-256color")
	write(t, p, "latest.log", info("hello there"))
	serve(t, p, &fakeBackend{status: func() api.Status { return up("running", time.Hour) }})
	s := show(t, exec.Command(mcsctl))
	s.shows("● Running")
	io.WriteString(s.keys, "\x1a")
	s.shows(leaveScreen)
	for end := time.Now().Add(patience); strings.Count(s.out.String(), enterScreen) < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it does not come back")
		}
	}
	io.WriteString(s.keys, "2")
	s.shows("hello there")
	io.WriteString(s.keys, "\x03")
	s.ends(0)
}

func TestNoTUIWithoutTerminal(t *testing.T) {
	place(t)
	t.Setenv("TERM", "xterm-256color")
	_, tty, err := openPTY()
	must(t, err)
	for name, prepare := range map[string]func(*exec.Cmd){
		"cron":             func(*exec.Cmd) {},
		"keys in a pipe":   func(c *exec.Cmd) { c.Stdin = strings.NewReader("q") },
		"output to a pipe": func(c *exec.Cmd) { c.Stdin = tty },
	} {
		cmd := exec.Command(mcsctl)
		prepare(cmd)
		ctx, cancel := context.WithTimeout(t.Context(), patience)
		defer cancel()
		kill := context.AfterFunc(ctx, func() { cmd.Process.Kill() })
		out, err := cmd.CombinedOutput()
		kill()
		if err != nil || !strings.Contains(string(out), "Usage:") || strings.Contains(string(out), "\x1b") {
			t.Errorf("%s: %v %q", name, err, out)
		}
	}

	t.Setenv("TERM", "dumb")
	s := show(t, exec.Command(mcsctl))
	s.shows("Usage:")
	<-s.done
	if strings.Contains(s.out.String(), "\x1b") {
		t.Errorf("%q", s.out.String())
	}
}

// Somebody who has just been added to the group gets the interface, too.
func TestTUIRelaunch(t *testing.T) {
	p := place(t)
	t.Setenv("TERM", "xterm-256color")
	closed(t, p)
	bin := t.TempDir()
	script := "#!/bin/sh\necho \"relaunched $1 $2\"\nexit 7\n"
	must(t, os.WriteFile(filepath.Join(bin, "sg"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	run := func(groups, sg string) *screen {
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), helperVar+"="+groups, "MCSCTL_SG="+sg)
		return show(t, cmd)
	}
	s := run("print", "")
	s.shows("relaunched minecraft -c")
	<-s.done
	if code := s.cmd.ProcessState.ExitCode(); code != 7 || !reflect.DeepEqual(s.termios(), s.before) {
		t.Errorf("exit code %d, or the terminal is not as it was", code)
	}
	for _, tt := range [][2]string{{"outsider", ""}, {"useless", "1"}} {
		s := run(tt[0], tt[1])
		s.shows("usermod -aG minecraft $USER")
		io.WriteString(s.keys, "q")
		s.ends(0)
		if strings.Contains(s.out.String(), "relaunched") {
			t.Errorf("%v: %q", tt, s.out.String())
		}
	}
}

// An old service is a warning, as in status.
func TestTUIBackend(t *testing.T) {
	st := up("running", 0)
	st.Version = "1.0.0"
	serve(t, place(t), &fakeBackend{status: func() api.Status { return st }})
	a := newApp("1.2.3", io.Discard, io.Discard)
	b := a.backend(func(error) {})
	for _, ask := range []func(context.Context) (api.Status, error){b.Status, b.StatusWithPlayers} {
		got, err := ask(t.Context())
		if err != nil || len(got.Warnings) != 1 || got.Warnings[0].Key != "cli.old_service" {
			t.Errorf("%+v %v", got.Warnings, err)
		}
	}
	if _, err := b.Logs(t.Context(), nil, logs.MaxLimit); err != nil {
		t.Error(err)
	}
}
