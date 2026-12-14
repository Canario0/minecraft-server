package cli

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/paths"
)

func info(format string, args ...any) string {
	return "[12:00:00] [Server thread/INFO]: " + fmt.Sprintf(format, args...)
}

func warn(format string, args ...any) string {
	return "[12:00:00] [Server thread/WARN]: " + fmt.Sprintf(format, args...)
}

// write adds lines to a log, or creates it. If it is a .gz it must not exist.
func write(t *testing.T, p paths.Paths, name string, lines ...string) {
	t.Helper()
	path := filepath.Join(p.ServerDir, "logs", name)
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	must(t, err)
	defer f.Close()
	text := strings.Join(lines, "\n") + "\n"
	if strings.HasSuffix(name, ".gz") {
		z := gzip.NewWriter(f)
		defer z.Close()
		_, err = io.WriteString(z, text)
	} else {
		_, err = io.WriteString(f, text)
	}
	must(t, err)
}

func TestLogs(t *testing.T) {
	p := place(t)
	serve(t, p, &fakeBackend{})
	if code, out, errOut := call("logs"); code != 0 || out+errOut != "" {
		t.Errorf("without logs: %d %q %q", code, out, errOut)
	}
	var all []string
	for i := range 1500 {
		all = append(all, info("%d", i))
	}
	write(t, p, "2026-12-13-1.log.gz", all[:900]...)
	write(t, p, "latest.log", all[900:]...)
	for _, tt := range []struct {
		args []string
		n    int
	}{{nil, 50}, {[]string{"-n", "1"}, 1}, {[]string{"-n", "1000"}, 1000}, {[]string{"--lines=700"}, 700}} {
		code, out, errOut := call(append([]string{"logs"}, tt.args...)...)
		if want := strings.Join(all[1500-tt.n:], "\n") + "\n"; code != 0 || out != want || errOut != "" {
			t.Errorf("%v: %d %d bytes, want %d, %q", tt.args, code, len(out), len(want), errOut)
		}
	}
	for _, args := range [][]string{{"-n", "0"}, {"-n", "1001"}, {"-n", "x"}, {"--level", "loud"}, {"--grep", strings.Repeat("x", 2000)}, {"x"}} {
		if code, out, errOut := call(append([]string{"logs"}, args...)...); code != 1 || out != "" || !strings.HasPrefix(errOut, "Error: ") {
			t.Errorf("%.20v: %d %q %q", args, code, out, errOut)
		}
	}
}

// The service sends pages of a limited size.
func TestLogsWithLongLines(t *testing.T) {
	p := place(t)
	serve(t, p, &fakeBackend{})
	long := strings.Repeat("x", 60<<10)
	var all []string
	for i := range 100 {
		all = append(all, fmt.Sprint(i, long))
	}
	write(t, p, "latest.log", all...)
	if code, out, errOut := call("logs", "-n", "90"); code != 0 || out != strings.Join(all[10:], "\n")+"\n" {
		t.Errorf("%d, %d bytes, %q", code, len(out), errOut)
	}
}

func TestLogsAreSanitized(t *testing.T) {
	p := place(t)
	serve(t, p, &fakeBackend{})
	write(t, p, "latest.log", info("<Bob> \x1b]0;x\x07a\x1b[2J\u202eb"), "\tat x")
	code, out, _ := call("logs")
	if want := info("<Bob> ab") + "\n    at x\n"; code != 0 || out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestLogsSaysWhatIsDamaged(t *testing.T) {
	p := place(t)
	serve(t, p, &fakeBackend{})
	write(t, p, "2026-12-12-1.log.gz", info("old"))
	write(t, p, "2026-12-13-1.log", "x")
	bad := filepath.Join(p.ServerDir, "logs", "2026-12-13-1.log")
	must(t, os.Rename(bad, bad+".gz"))
	write(t, p, "latest.log", info("new"))
	for _, args := range [][]string{{"logs"}, {"logs", "--level", "info"}} {
		code, out, errOut := call(args...)
		if code != 0 || out != info("old")+"\n"+info("new")+"\n" || !strings.Contains(errOut, "2026-12-13-1.log.gz") {
			t.Errorf("%v: %d %q %q", args, code, out, errOut)
		}
	}
}

func TestLogsFilters(t *testing.T) {
	p := place(t)
	serve(t, p, &fakeBackend{})
	write(t, p, "2026-12-12-1.log.gz", warn("a1"), info("a2"), warn("a3"))
	write(t, p, "2026-12-13-1.log.gz", info("b1"), warn("b2"), "\tat b3", info("B4"))
	write(t, p, "latest.log", info("c1"), warn("c2"))
	for _, tt := range []struct {
		args string
		want []string
	}{
		{"--level warn", []string{warn("a1"), warn("a3"), warn("b2"), "    at b3", warn("c2")}},
		{"--level warn -n 4", []string{warn("a3"), warn("b2"), "    at b3", warn("c2")}},
		{"--level warn -n 2", []string{"    at b3", warn("c2")}},
		{"--level warn -n 1", []string{warn("c2")}},
		{"--grep B", []string{info("b1"), warn("b2"), "    at b3", info("B4")}},
		{"--grep B --level warn -n 1", []string{"    at b3"}},
		{"--grep nothing", nil},
	} {
		code, out, errOut := call(append([]string{"logs"}, strings.Fields(tt.args)...)...)
		if want := strings.Join(append(tt.want, ""), "\n"); code != 0 || out != want || errOut != "" {
			t.Errorf("%s: %d %q %q", tt.args, code, out, errOut)
		}
	}
}

// program is the real mcsctl in another process.
type program struct {
	t     *testing.T
	cmd   *exec.Cmd
	in    io.WriteCloser
	lines chan string // of its output; closed at the end
	err   syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func launch(t *testing.T, args ...string) *program {
	t.Helper()
	p := &program{t: t, cmd: exec.Command(mcsctl, args...), lines: make(chan string, 10000)}
	p.cmd.Stderr = &p.err
	in, err := p.cmd.StdinPipe()
	must(t, err)
	p.in = in
	out, err := p.cmd.StdoutPipe()
	must(t, err)
	must(t, p.cmd.Start())
	go func() {
		defer close(p.lines)
		for s := bufio.NewScanner(out); s.Scan(); {
			p.lines <- s.Text()
		}
	}()
	t.Cleanup(func() {
		p.cmd.Process.Kill()
		for range p.lines {
		}
		p.cmd.Wait()
	})
	return p
}

func (p *program) want(lines ...string) {
	p.t.Helper()
	for _, want := range lines {
		select {
		case got, ok := <-p.lines:
			if !ok || got != want {
				p.t.Fatalf("got %q (%v), want %q; %s", got, ok, want, p.err.String())
			}
		case <-time.After(patience):
			p.t.Fatalf("no %q; %s", want, p.err.String())
		}
	}
}

func (p *program) says(text string) {
	p.t.Helper()
	for end := time.Now().Add(patience); !strings.Contains(p.err.String(), text); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			p.t.Fatalf("no %q in %q", text, p.err.String())
		}
	}
}

// ends waits for it and returns its exit code, with nothing else in its output.
func (p *program) ends() int {
	p.t.Helper()
	select {
	case l, ok := <-p.lines:
		if ok {
			p.t.Errorf("got %q", l)
		}
	case <-time.After(patience):
		p.t.Fatal("it does not end")
	}
	p.cmd.Wait()
	return p.cmd.ProcessState.ExitCode()
}

// rotate is what a start of Minecraft does.
func rotate(t *testing.T, p paths.Paths, n int) {
	t.Helper()
	dir := filepath.Join(p.ServerDir, "logs")
	must(t, os.Rename(filepath.Join(dir, "latest.log"), filepath.Join(dir, fmt.Sprintf("2026-12-13-%d.log", n))))
}

func TestLogsFollow(t *testing.T) {
	p := place(t)
	b := &fakeBackend{live: make(chan logs.Line, 1)}
	stop := serve(t, p, b)
	write(t, p, "latest.log", info("1"), info("2"), info("3"))
	f := launch(t, "logs", "-f", "-n", "2")
	f.want(info("2"), info("3"))
	write(t, p, "latest.log", info("4"))
	f.want(info("4"))
	rotate(t, p, 1)
	write(t, p, "latest.log", info("5"))
	f.want(info("5"))

	// The service restarts, and Minecraft writes meanwhile.
	stop()
	f.says("trying again")
	write(t, p, "latest.log", info("6"))
	rotate(t, p, 2)
	write(t, p, "latest.log", info("7"))
	b.live <- logs.Line{By: "ana\x1b[2J", Text: "say\x1b[2J hi", At: logs.Cursor{}}
	serve(t, p, b)
	f.want("ana sent: say hi", info("6"), info("7"))
	f.says("connected again")
}

func TestLogsFollowWithFilters(t *testing.T) {
	p := place(t)
	serve(t, p, &fakeBackend{})
	write(t, p, "2026-12-12-1.log.gz", warn("1"), warn("2"))
	write(t, p, "latest.log", info("x"), warn("3"), info("x"))
	for _, filter := range []string{"--level=warn", "--grep=/warn]"} {
		f := launch(t, "logs", "-f", "-n", "2", filter)
		f.want(warn("2"), warn("3"))
		write(t, p, "latest.log", info("x"), warn("4"), info("x"))
		f.want(warn("4"))
		f.cmd.Process.Kill()
		f.ends()
		must(t, os.Remove(filepath.Join(p.ServerDir, "logs", "latest.log")))
		write(t, p, "latest.log", info("x"), warn("3"), info("x"))
	}
	// Nothing yet.
	f := launch(t, "logs", "-f", "--grep", "special")
	rotate(t, p, 1)
	write(t, p, "latest.log", info("x"), info("special"))
	f.want(info("special"))
}

// Minecraft writes and rotates while the first lines are being looked for.
func TestLogsFollowWhileWriting(t *testing.T) {
	p := place(t)
	serve(t, p, &fakeBackend{})
	var all []string
	say := func(n int) {
		var some []string
		for range n {
			all = append(all, warn("%d", len(all)))
			some = append(some, all[len(all)-1], info("x"))
		}
		write(t, p, "latest.log", some...)
	}
	say(50)
	for i, args := range [][]string{{}, {"--level", "warn"}, {"--grep", "/warn]"}, {"--level", "warn"}, {}} {
		f := launch(t, append([]string{"logs", "-f"}, args...)...)
		for range 40 {
			say(5)
			time.Sleep(time.Millisecond)
		}
		rotate(t, p, i+1)
		say(1)
		last := all[len(all)-1]
		var got []string
		for len(got) == 0 || got[len(got)-1] != last {
			select {
			case l := <-f.lines:
				if l != info("x") {
					got = append(got, l)
				}
			case <-time.After(patience):
				t.Fatalf("%v: %d lines; %s", args, len(got), f.err.String())
			}
		}
		if want := all[len(all)-len(got):]; len(got) < 25 || !slices.Equal(got, want) {
			t.Errorf("%v: got %d lines with gaps or repeated", args, len(got))
		}
	}
}

func TestLogsToAClosedPipe(t *testing.T) {
	p := place(t)
	serve(t, p, &fakeBackend{})
	write(t, p, "latest.log", strings.Split(strings.Repeat(info("%0500d", 1)+"\n", 999), "\n")...)
	for _, args := range []string{"", "-f", "--level info"} {
		cmd := exec.Command("sh", "-c", mcsctl+" logs -n 1000 "+args+" | head -n 1")
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		must(t, cmd.Run())
		if out.String() != info("%0500d", 1)+"\n" || errOut.Len() > 0 {
			t.Errorf("%q: %.50q %q", args, out.String(), errOut.String())
		}
	}
}

func TestConsole(t *testing.T) {
	p := place(t)
	b := &fakeBackend{}
	stop := serve(t, p, b)
	write(t, p, "latest.log", info("1"))
	c := launch(t, "console")
	c.want(info("1"))
	io.WriteString(c.in, "\n  \nsay hi\r\n")
	write(t, p, "latest.log", info("2"))
	c.want(info("2"))
	io.WriteString(c.in, strings.Repeat("x", 100<<10)+"\n")
	c.says("too big")

	stop()
	c.says("trying again")
	io.WriteString(c.in, "say lost\n")
	c.says("is not running")
	write(t, p, "latest.log", info("3"))
	after := &fakeBackend{err: &api.Error{Code: 409, Msgs: []i18n.Message{msg("supervisor.not_running")}}}
	serve(t, p, after)
	c.want(info("3"))
	io.WriteString(c.in, "say again\nlist")
	c.in.Close()
	if code := c.ends(); code != 0 {
		t.Errorf("exit code %d, %s", code, c.err.String())
	}
	if n := strings.Count(c.err.String(), "Error: the server is not running\n"); n != 2 {
		t.Errorf("%d errors in %q", n, c.err.String())
	}
	if want := []string{"command say hi"}; !slices.Equal(b.calls, want) {
		t.Errorf("got %q", b.calls)
	}
	if want := []string{"command say again", "command list"}; !slices.Equal(after.calls, want) {
		t.Errorf("got %q", after.calls)
	}
}

func TestConsoleLeavesWithCtrlC(t *testing.T) {
	p := place(t)
	b := &fakeBackend{}
	serve(t, p, b)
	write(t, p, "latest.log", info("1"))
	c := launch(t, "console")
	c.want(info("1"))
	must(t, c.cmd.Process.Signal(syscall.SIGINT))
	if code := c.ends(); code != 0 || b.calls != nil || strings.Contains(c.err.String(), "Error") {
		t.Errorf("%d %q %q", code, c.err.String(), b.calls)
	}
}

func TestConsoleNeedsTheService(t *testing.T) {
	place(t)
	for _, name := range []string{"console", "logs"} {
		if code, out, errOut := call(name); code != 1 || out != "" || !strings.Contains(errOut, "systemctl start") {
			t.Errorf("%s: %d %q %q", name, code, out, errOut)
		}
	}
}

// What was being read may have been deleted.
func TestFollowAfterTheLogWasDeleted(t *testing.T) {
	p := place(t)
	serve(t, p, &fakeBackend{})
	write(t, p, "latest.log", info("1"))
	f := launch(t, "logs", "-f")
	f.want(info("1"))
	must(t, os.Remove(filepath.Join(p.ServerDir, "logs", "latest.log")))
	f.says("some lines may be missing")
	write(t, p, "latest.log", info("2"))
	f.want(info("2"))
	must(t, os.Remove(filepath.Join(p.ServerDir, "logs", "latest.log")))
	for start := time.Now(); strings.Count(f.err.String(), "some lines may be missing") != 2; time.Sleep(5 * time.Millisecond) {
		if time.Since(start) > patience {
			t.Fatalf("it does not say it again: %q", f.err.String())
		}
	}
}

// In this process, so that the race detector sees it.
func TestConsoleInput(t *testing.T) {
	p := place(t)
	b := &fakeBackend{err: api.Fail(409, "supervisor.not_running")}
	serve(t, p, b)
	write(t, p, "latest.log", info("1"))
	var out, errOut syncBuffer
	a := newApp("9.9", &out, &errOut)
	in, typing := io.Pipe()
	a.in = in
	ended := make(chan int, 1)
	go func() { ended <- a.run([]string{"console"}) }()
	for i := range 20 {
		write(t, p, "latest.log", info("more"))
		fmt.Fprintln(typing, "say", i)
	}
	typing.Close()
	select {
	case code := <-ended:
		if code != 0 || len(b.calls) != 20 || !strings.HasPrefix(out.String(), info("1")+"\n") || strings.Count(errOut.String(), "is not running") != 20 {
			t.Errorf("%d %q %q %q", code, b.calls, out.String(), errOut.String())
		}
	case <-time.After(patience):
		t.Fatal("it does not end")
	}
}

// Minecraft wrote the same in both files.
func TestFollowALogLikeAnother(t *testing.T) {
	for _, name := range []string{"logs", "console"} {
		p := place(t)
		serve(t, p, &fakeBackend{})
		write(t, p, "2026-12-13-1.log.gz", info("same"))
		write(t, p, "latest.log", info("same"))
		args := []string{name}
		if name == "logs" {
			args = append(args, "-f")
		}
		f := launch(t, args...)
		f.want(info("same"), info("same"))
		for i := range 20 {
			write(t, p, "latest.log", info("%d", i))
			f.want(info("%d", i))
		}
		if strings.Contains(f.err.String(), "Warning") {
			t.Errorf("%s: it says %q", name, f.err.String())
		}
	}
}

func TestStaleAgainAndAgain(t *testing.T) {
	p := place(t)
	var follows, pages atomic.Int32
	b := &fakeBackend{
		page:   func() (logs.Page, error) { pages.Add(1); return logs.Page{}, nil },
		follow: func() error { follows.Add(1); return logs.ErrStale },
	}
	serve(t, p, b)
	f := launch(t, "logs", "-f")
	f.says("some lines may be missing")
	time.Sleep(3 * time.Second)
	if n := strings.Count(f.err.String(), "some lines may be missing"); n != 1 {
		t.Errorf("%d warnings", n)
	}
	if follows, pages := follows.Load(), pages.Load(); follows < 2 || follows > 5 || pages > 6 {
		t.Errorf("it asks %d and %d times", follows, pages)
	}
}

func TestLogsFailsAfterStale(t *testing.T) {
	p := place(t)
	var pages atomic.Int32
	serve(t, p, &fakeBackend{
		page: func() (logs.Page, error) {
			if pages.Add(1) == 1 {
				return logs.Page{}, nil
			}
			return logs.Page{}, logs.ErrBusy
		},
		follow: func() error { return logs.ErrStale },
	})
	f := launch(t, "logs", "-f")
	if code := f.ends(); code != 1 || !strings.Contains(f.err.String(), "Error: ") {
		t.Errorf("%d %q", code, f.err.String())
	}
}

// What is near the end is found without reading the rest.
func TestLogsFiltersFromTheEnd(t *testing.T) {
	p := place(t)
	serve(t, p, &fakeBackend{})
	write(t, p, "2026-12-13-1.log", strings.Repeat(info("x")+"\n", 3_000_000))
	write(t, p, "latest.log", warn("1"), warn("2"))
	start := time.Now()
	code, out, errOut := call("logs", "--level", "warn", "-n", "2")
	if code != 0 || out != warn("1")+"\n"+warn("2")+"\n" || errOut != "" {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Errorf("it takes %v", took)
	}
}
