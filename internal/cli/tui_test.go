// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/testutil"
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
	s.until(fmt.Sprintf("%q", text), func(out string) bool { return strings.Contains(out, text) })
}

// press writes keys, and waits until the program has drawn text after them.
func (s *screen) press(keys, text string) {
	s.t.Helper()
	from := len(s.out.String())
	io.WriteString(s.keys, keys)
	s.until(fmt.Sprintf("%q after %q", text, keys), func(out string) bool { return strings.Contains(out[from:], text) })
}

// typed waits until the program can read n bytes of what was typed, and reports
// whether it can. Unlike until, it can be called outside the test's goroutine.
func (s *screen) typed(n int) bool {
	for end := time.Now().Add(patience); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if queued, err := unix.IoctlGetInt(int(s.tty.Fd()), inputQueued); err == nil && queued >= n {
			return true
		}
	}
	return false
}

// answerable waits until a pop-up takes Enter: it refuses it for 700 ms after it opens
// and 100 ms after its focus moves, so that a key meant for what was there before does
// not answer it. Nothing on the screen says when that is over, unless Enter is pressed
// too soon, which makes it longer: this is the one wait that is a time, the one of the
// program itself.
func (s *screen) answerable() { time.Sleep(time.Second) }

// until waits until what the program wrote is so.
func (s *screen) until(what string, ok func(out string) bool) {
	s.t.Helper()
	for end := time.Now().Add(patience); !ok(s.out.String()); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			s.t.Fatalf("never %s in %q", what, s.out.String())
		}
	}
}

// ends waits for it and checks that the terminal is as it was.
func (s *screen) ends(code int) {
	s.t.Helper()
	select {
	case <-s.done:
	case <-time.After(patience):
		s.t.Cleanup(func() { s.t.Logf("screen:\n%q", s.out.String()) })
		testutil.Stuck(s.t, "the screen", s.cmd.Process.Pid)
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

// mcsctl console is the same interface, in the other tab.
func TestConsole(t *testing.T) {
	p := place(t)
	t.Setenv("TERM", "xterm-256color")
	write(t, p, "latest.log", info("hello there"))
	b := &fakeBackend{status: func() api.Status { return up("running", time.Hour) }}
	serve(t, p, b)
	s := show(t, exec.Command(mcsctl, "console"))
	// If the status comes after the first frame, only the word after the title is drawn
	// again, so the title is live once its last state word is.
	s.until("the console is live", func(out string) bool {
		live := strings.LastIndex(out, "live")
		return live > strings.LastIndex(out, "Console ·") && live > strings.LastIndex(out, "offline") && live > strings.LastIndex(out, "history")
	})
	s.shows("hello there")
	if strings.Contains(s.out.String(), "1 Summary") {
		t.Error("it goes through the summary")
	}
	io.WriteString(s.keys, "say hi\r")
	write(t, p, "latest.log", info("[Server] hi"))
	s.shows("[Server] hi")
	io.WriteString(s.keys, "\x1b[Z")
	s.shows("[2 Console]")
	io.WriteString(s.keys, "1")
	s.shows("Fabric 26.3")
	io.WriteString(s.keys, "\x03")
	s.ends(0)
	if want := []string{"mods", "command say hi"}; !slices.Equal(b.calls, want) { // the mods are read for the summary
		t.Errorf("got %q", b.calls)
	}
	for _, args := range [][]string{{"console", "now"}, {"console", "--fast"}} {
		if code, out, errOut := call(args...); code != 1 || out != "" || !strings.HasPrefix(errOut, "Error: ") {
			t.Errorf("%q: %d %q %q", args, code, out, errOut)
		}
	}
}

// Ctrl+S stops the output of a terminal in its usual mode. Here it is a key like the others,
// and the terminal gets that mode back.
func TestTUIServerMenu(t *testing.T) {
	p := place(t)
	t.Setenv("TERM", "xterm-256color")
	write(t, p, "latest.log", info("hello there"))
	asked := make(chan string, 10)
	st := up("running", time.Hour)
	serve(t, p, &fakeBackend{
		status: func() api.Status { return st },
		stops:  func(name string, _ api.StopOptions) error { asked <- name; return nil },
	})
	s := show(t, exec.Command(mcsctl, "console"))
	s.shows("hello there")
	if s.before.Iflag&unix.IXON == 0 {
		t.Error("the terminal did not have flow control, so this proves nothing")
	}
	if s.termios().Iflag&unix.IXON != 0 {
		t.Error("the terminal still takes Ctrl+S")
	}
	// All at once, as in a paste without marks: down, Enter, Tab, Enter.
	s.press("draft\x13\x1b[B\r\t\r\r", "Too soon") // the Enters are refused
	// The keys come in order, so once Esc has closed the menu, every key of the paste has
	// been handled, and none of them asked for anything.
	s.press("\x1b", "server")
	s.press("\x13", "Restart")
	s.press("\x1b[B\x1b[B", "Stop") // past Close and Restart
	if len(asked) != 0 {
		t.Fatal(<-asked)
	}
	s.answerable()
	s.press("\r", "Stop Minecraft?")
	s.answerable() // a Tab that soon would be taken for a part of what was typed
	// To Stop, which is then drawn bold and in reverse.
	s.press("\t", "1;7m  Stop  ")
	s.answerable()
	io.WriteString(s.keys, "\r")
	select {
	case name := <-asked:
		if name != "stop" || len(asked) != 0 {
			t.Errorf("%s, and %d more", name, len(asked))
		}
	case <-time.After(patience):
		t.Error("it does not stop")
	}
	s.press("\x1b", "server") // the pop-up of the stop is answered first: Esc hides it
	io.WriteString(s.keys, "\x03")
	s.ends(0)
}

// Without a terminal for it there is nothing to open, whether there is a service or not.
func TestConsoleWithoutTerminal(t *testing.T) {
	p := place(t)
	t.Setenv("TERM", "xterm-256color")
	_, tty, err := openPTY()
	must(t, err)
	check := func(name string, code int, out string) {
		t.Helper()
		if code != 1 || !strings.Contains(out, "mcsctl logs -f") || !strings.Contains(out, "mcsctl cmd \"") || strings.Contains(out, "\x1b") {
			t.Errorf("%s: %d %q", name, code, out)
		}
	}
	for _, service := range []bool{false, true} {
		if service {
			serve(t, p, &fakeBackend{})
		}
		for _, lang := range []string{"en", "es"} {
			t.Setenv("LC_ALL", lang)
			for name, stdin := range map[string]io.Reader{"cron": nil, "keys in a pipe": strings.NewReader("say hi\n"), "output to a pipe": tty} {
				ctx, cancel := context.WithTimeout(t.Context(), patience)
				cmd := exec.CommandContext(ctx, mcsctl, "console")
				cmd.Stdin = stdin
				out, _ := cmd.CombinedOutput()
				cancel()
				check(name, cmd.ProcessState.ExitCode(), string(out))
			}
		}
	}
	t.Setenv("LC_ALL", "en")
	for _, kind := range []string{"dumb", ""} {
		t.Setenv("TERM", kind)
		s := show(t, exec.Command(mcsctl, "console"))
		s.shows("mcsctl cmd")
		<-s.done
		check("TERM="+kind, s.cmd.ProcessState.ExitCode(), s.out.String())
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

// Reverse video is what shows the selection, and it is not a colour.
func TestTUISelectionWithoutColours(t *testing.T) {
	p := place(t)
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("NO_COLOR", "1")
	write(t, p, "latest.log", info("<Ana> hola"))
	serve(t, p, &fakeBackend{status: func() api.Status { return up("running", time.Hour) }})
	s := show(t, exec.Command(mcsctl, "console"))
	s.shows("hola")
	before := len(s.out.String())
	io.WriteString(s.keys, "\x1b[<0;19;4M\x1b[<32;22;4M\x1b[<0;22;4m")
	s.shows("Sent to the clipboard")
	if out := s.out.String()[before:]; !regexp.MustCompile(`\x1b\[(0;)?7mhola`).MatchString(out) {
		t.Errorf("it is not reversed in %q", out)
	}
	io.WriteString(s.keys, "\x03")
	s.ends(0)
	if c := colours.FindString(s.out.String()); c != "" {
		t.Errorf("a colour, %q", c)
	}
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
	time.Sleep(time.Second) // what comes right after the 2 is taken for a part of a word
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
	now := filepath.Join(t.TempDir(), "now")
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), helperVar+"=panic", panicVar+"="+now)
	s := show(t, cmd)
	s.shows(enterScreen)
	must(t, os.WriteFile(now, nil, 0o644))
	s.shows("on purpose")
	s.ends(1)
}

// panicVar is the file whose arrival makes the Status of panics panic.
const panicVar = "CLI_TEST_PANIC_NOW"

type panics struct{ tui.Backend }

func (panics) Status(context.Context) (api.Status, error) {
	for end := time.Now().Add(patience); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(os.Getenv(panicVar)); err == nil {
			break
		}
	}
	panic("on purpose")
}

func panicInTUI() int {
	if err := tui.Run(context.Background(), panics{}, i18n.New("en"), tui.Options{Mouse: true}, os.Stderr); err != nil {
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
	script := "#!/bin/sh\necho \"relaunched $1 $2 ${3##* }\"\nexit 7\n"
	must(t, os.WriteFile(filepath.Join(bin, "sg"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	run := func(groups, sg string, args ...string) *screen {
		cmd := exec.Command(os.Args[0], args...)
		cmd.Env = append(os.Environ(), helperVar+"="+groups, "MCSCTL_SG="+sg)
		return show(t, cmd)
	}
	for _, args := range [][]string{nil, {"console"}} {
		s := run("print", "", args...)
		s.shows("relaunched minecraft -c '" + strings.Join(args, ""))
		<-s.done
		if code := s.cmd.ProcessState.ExitCode(); code != 7 || !reflect.DeepEqual(s.termios(), s.before) {
			t.Errorf("%q: exit code %d, or the terminal is not as it was", args, code)
		}
	}
	for _, tt := range [][2]string{{"outsider", ""}, {"useless", "1"}} {
		s := run(tt[0], tt[1])
		s.shows("usermod -aG minecraft $USER")
		io.WriteString(s.keys, "\x03")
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

// stepRow is a row of step marks and its "Step 1 of N".
var stepRow = regexp.MustCompile(`●((?:[^\r]*?○)*)[^\r]*?Step 1 of (\d+)`)

// firstOfAllSteps reports whether out shows the first step of as many as it has marks.
func firstOfAllSteps(out string) bool {
	m := stepRow.FindStringSubmatch(out)
	return m != nil && strconv.Itoa(1+strings.Count(m[1], "○")) == m[2]
}

// Without a server, mcsctl begins by setting one up, and so does mcsctl setup without
// options. Without a terminal, setup says what it needs.
func TestBareMcsctlOpensOnboarding(t *testing.T) {
	p := place(t)
	t.Setenv("TERM", "xterm-256color")
	var server atomic.Bool
	b := &fakeBackend{status: func() api.Status {
		if server.Load() {
			return up("running", time.Hour)
		}
		return api.Status{Phase: "stopped", Setup: api.SetupNew}
	}}
	serve(t, p, b)
	for _, args := range [][]string{nil, {"setup"}} {
		s := show(t, exec.Command(mcsctl, args...))
		s.shows("Let's set up your server")
		s.until("step 1 of as many steps as marks", firstOfAllSteps)
		io.WriteString(s.keys, "\x03")
		s.ends(0)
	}
	if !reflect.DeepEqual(b.setup, api.SetupRequest{}) {
		t.Errorf("a setup: %+v", b.setup)
	}
	pty, tty, err := openPTY()
	must(t, err)
	t.Cleanup(func() { pty.Close(); tty.Close() })
	for _, lang := range []string{"en", "es"} {
		t.Setenv("LC_ALL", lang)
		ctx, cancel := context.WithTimeout(t.Context(), patience)
		cmd := exec.CommandContext(ctx, mcsctl, "setup")
		cmd.Stdout = tty
		var errs strings.Builder
		cmd.Stderr = &errs
		cmd.Run()
		cancel()
		out := errs.String()
		for _, option := range []string{"--accept-eula", "--loader", "--version", "--memory", "--admin", "--no-whitelist", "--hardcore", "--recover"} {
			if !strings.Contains(out, option) {
				t.Errorf("%s: no %s in %q", lang, option, out)
			}
		}
		if code := cmd.ProcessState.ExitCode(); code != 1 {
			t.Errorf("%s: %d", lang, code)
		}
	}
	// With a server, mcsctl shows it.
	server.Store(true)
	t.Setenv("LC_ALL", "en")
	s := show(t, exec.Command(mcsctl))
	s.shows("● Running")
	io.WriteString(s.keys, "\x03")
	s.ends(0)
	if strings.Contains(s.out.String(), "Let's set up") {
		t.Error("the onboarding with a server")
	}
}
