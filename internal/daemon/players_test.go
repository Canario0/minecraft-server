// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

func TestParsePlayerList(t *testing.T) {
	t.Parallel()
	const one, two = "069a79f4-44e9-4726-a5be-fca90e38aaf5", "b5818402-8af5-3f8b-8787-f636ab2dc42f"
	ana, luis := roster.Entry{UUID: one, Name: "Ana"}, roster.Entry{UUID: two, Name: "Luis"}
	for _, tt := range []struct {
		line string
		who  []roster.Entry
		ok   bool
	}{
		{"There are 2 of a max of 20 players online: Ana (" + one + "), Luis (" + two + ")", []roster.Entry{ana, luis}, true},
		{"There are 0 of a max of 20 players online:", []roster.Entry{}, true},
		{"There are 0 of a max of 20 players online: ", []roster.Entry{}, true},
		{"There are 2 of a max of 20 players online: A\x1b[2Jna‮ (" + one + "), Lu\x07is (" + two + ")", []roster.Entry{ana, luis}, true},
		// What an offline server lets in is one person each.
		{"There are 2 of a max of 20 players online: x, y (" + one + "), (b), (" + two + ")", []roster.Entry{{UUID: one, Name: "x, y"}, {UUID: two, Name: "(b),"}}, true},
		// It is the list, but they cannot be told apart.
		{"There are 3 of a max of 20 players online: Ana (" + one + "), Luis (" + two + ")", nil, true},
		{"There are 2 of a max of 20 players online: Ana (" + one + "), Luis", nil, true},
		{"There are 2 of a max of 20 players online: Ana (" + one + "), \x1b[2J (" + two + ")", nil, true},
		{"There are 99999999999999999999 of a max of 20 players online: Ana (" + one + ")", nil, true},
		// The answer to a plain list, which somebody else sent.
		{"There are 1 of a max of 20 players online: Ana", nil, false},
		{"There are 1 of a max of 20 players online: [Adm] Ana", nil, false},
		{"<Ana> There are 1 of a max of 20 players online: Bob (" + one + ")", nil, false},
		{"There are 1 of a max of 20 players", nil, false},
		{"Saved the game", nil, false},
		{"", nil, false},
	} {
		who, ok := parsePlayerList(tt.line)
		if ok != tt.ok || !slices.Equal(who, tt.who) || (who == nil) != (tt.who == nil) {
			t.Errorf("%q: %q %v", tt.line, who, ok)
		}
	}
}

func TestKickAnswer(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		lines    string
		some, ok bool
	}{
		{"[12:00:01] [Server thread/INFO]: System chat: No player was found", false, true},
		{"[12:00:01] [Server thread/INFO]: No player was found", false, true},
		{"[12:00:01 INFO]: System chat: Kicked [Fri] Bob: new disk", true, true},
		{"a line of a plugin\n[12:00:01 INFO]: Kicked @a: new disk\n[12:00:01 INFO]: Kicked Bob: new disk", true, true},
		{"[12:00:01] [Server thread/INFO]: <Bob> No player was found", false, false},
		{"[12:00:01] [Worker/INFO]: No player was found", false, false},
		{"[12:00:01] [Server thread/INFO]: Unknown or incomplete command. See below for error", false, false},
		{"", false, false},
	} {
		if some, ok := kickAnswer(strings.Split(tt.lines, "\n")); some != tt.some || ok != tt.ok {
			t.Errorf("%q: %v %v", tt.lines, some, ok)
		}
	}
}

// game is where the fake Minecraft says how many players it has.
type game struct {
	t      *testing.T
	m      *machine
	addr   string
	online atomic.Int64 // negative to say nothing
	pings  atomic.Int64
	// late, if set, runs in each ping after looking at the count and before
	// answering with it. n is the number of the ping.
	late atomic.Pointer[func(n int64)]
}

func newGame(t *testing.T, m *machine, names ...string) *game {
	t.Helper()
	m.install()
	m.game.have(names...)
	return m.game
}

// play answers the pings to a server that still has to be told to listen there.
func (m *machine) play() *game {
	t := m.t
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	g := &game{t: t, m: m, addr: l.Addr().String()}
	var all sync.WaitGroup
	all.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			ping := g.pings.Add(1)
			all.Go(func() { defer c.Close(); g.answer(c, ping) })
		}
	})
	t.Cleanup(func() { l.Close(); all.Wait() })
	return g
}

func (g *game) answer(c net.Conn, ping int64) {
	n := g.online.Load()
	if late := g.late.Load(); late != nil {
		(*late)(ping)
	}
	if n >= 0 {
		json := fmt.Sprintf(`{"version": {"name": "26.3"}, "players": {"online": %d, "max": 20}}`, n)
		body := append(binary.AppendUvarint([]byte{0}, uint64(len(json))), json...)
		c.Write(append(binary.AppendUvarint(nil, uint64(len(body))), body...))
	}
	c.(*net.TCPConn).CloseWrite()
	if n < 0 {
		c.SetReadDeadline(time.Now().Add(patience))
	}
	io.Copy(io.Discard, c)
}

// have changes the players and says nothing in the log.
func (g *game) have(names ...string) {
	g.t.Helper()
	must(g.t, os.WriteFile(filepath.Join(g.m.p.ServerDir, "players.txt"), []byte(strings.Join(names, "\n")), 0o644))
	g.online.Store(int64(len(names)))
}

// lists is how many times Minecraft has answered to list since it started.
func (g *game) lists() int {
	g.t.Helper()
	data, err := os.ReadFile(filepath.Join(g.m.p.ServerDir, "logs", "latest.log"))
	must(g.t, err)
	return strings.Count(string(data), "INFO]: System chat: There are ")
}

func (r *running) log(text string) {
	r.t.Helper()
	must(r.t, r.d.sup.Send("log "+text))
}

// players asks for the players once.
func (r *running) players() *api.Players {
	r.t.Helper()
	st, err := r.StatusWithPlayers(r.t.Context())
	must(r.t, err)
	if !st.PlayersAsked {
		r.t.Error("it does not say that the players were asked for")
	}
	return st.Players
}

// want compares what one request says. No names at all is that they are unknown.
func (r *running) want(online int, names ...string) {
	r.t.Helper()
	p := r.players()
	if p == nil || p.Online != online || p.Max != 20 || !slices.Equal(p.Names, names) || online == 0 && p.Names == nil {
		r.t.Errorf("%+v, want %d %q", p, online, names)
	}
}

func (g *game) wantLists(n int) {
	g.t.Helper()
	if got := g.lists(); got != n {
		g.t.Errorf("%d lists, want %d", got, n)
	}
}

// slow makes Minecraft write those lines and wait before it answers to list. It
// returns what ends that.
func (g *game) slow(lines ...string) (end func()) {
	g.t.Helper()
	path := filepath.Join(g.m.p.ServerDir, "late.txt")
	must(g.t, os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644))
	return func() { g.t.Helper(); must(g.t, os.Remove(path)) }
}

// sendCommand sends a person's command and returns, once Minecraft has been sent it,
// where its answer comes.
func sendCommand(t *testing.T, c *api.Client, line string) <-chan []string {
	t.Helper()
	p, err := c.Logs(t.Context(), nil, 2)
	must(t, err)
	if len(p.Lines) != 2 {
		t.Fatalf("the log has %d lines", len(p.Lines))
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	seen := make(chan logs.Line)
	go c.Follow(ctx, p.Lines[0].At, func(l logs.Line) error {
		select {
		case seen <- l:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	next := func() logs.Line {
		t.Helper()
		select {
		case l := <-seen:
			return l
		case <-time.After(patience):
			t.Fatalf("%q is not sent", line)
			return logs.Line{}
		}
	}
	next() // the last line again: it follows
	answer := make(chan []string, 1)
	go func() { got, _ := c.Command(t.Context(), line); answer <- got }()
	for l := next(); l.By == "" || l.Text != line; l = next() {
	}
	return answer
}

func TestNothingHappensIfNobodyAsksForThePlayers(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	g := newGame(t, m)
	r := m.boot()
	r.until("running")
	for range 5 {
		g.have("Ana")
		r.log("System chat: Ana joined the game")
		if st := r.status(); st.Players != nil || st.PlayersAsked {
			t.Errorf("%+v", st)
		}
		g.have()
		r.log("System chat: Ana left the game")
	}
	g.have("Ana")
	time.Sleep(200 * time.Millisecond)
	g.wantLists(0) // each start begins another log
	if n := g.pings.Load(); n != 0 {
		t.Errorf("%d pings", n)
	}
	g.have() // a stop does ask for the count, but not for the names
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	must(t, r.Start(t.Context()))
	g.wantLists(0)
}

func TestPlayersAreAskedForEachTime(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	g := newGame(t, m)
	r := m.boot()
	r.until("running")
	r.want(0)
	g.wantLists(0)
	g.have("Ana", "Luis")
	r.want(2, "Ana", "Luis")
	r.want(2, "Ana", "Luis")
	g.wantLists(2)
	g.have("Ana", "Pepe")
	r.want(2, "Ana", "Pepe")
	g.wantLists(3)
	g.have()
	r.want(0)
	g.wantLists(3)
}

func TestConcurrentRequestsShareTheList(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	g := newGame(t, m, "Ana", "Luis")
	var waiting atomic.Int64
	m.o.waiting = func() { waiting.Add(1) }
	m.o.playersLimit = time.Hour // the ping is held until all of them wait
	r := m.boot()
	r.until("running")
	hold := make(chan struct{})
	late := func(int64) { <-hold }
	g.late.Store(&late)
	var all sync.WaitGroup
	for range 50 {
		all.Go(func() { r.want(2, "Ana", "Luis") })
	}
	eventually(t, "all of them wait", func() bool { return waiting.Load() == 50 })
	close(hold)
	all.Wait()
	g.wantLists(1)
	if n := g.pings.Load(); n != 1 {
		t.Errorf("%d pings", n)
	}
}

// The last player leaves just after the ping.
func TestEverybodyLeavesBeforeTheList(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	g := newGame(t, m, "Ana")
	r := m.boot()
	r.until("running")
	late := func(int64) { g.have() }
	g.late.Store(&late)
	r.want(0)
	g.wantLists(1)
}

// In series: it measures how long an answer takes.
func TestLateListIsNotUsed(t *testing.T) {
	m := newMachine(t)
	g := newGame(t, m, "Ana")
	end := g.slow()
	r := m.boot()
	r.until("running")
	for range 3 {
		start := time.Now()
		r.want(1)
		// It gives up on the list after playersLimit. Waiting for it would be for
		// ever: until end, below.
		if took := time.Since(start); took > playersLimit+5*time.Second {
			t.Errorf("it took %v", took)
		}
	}
	// A person gets only the answer to what they send.
	lines := sendCommand(t, r.Client, "say hi")
	end()
	if got := <-lines; len(got) != 1 || !strings.Contains(got[0], "hi") {
		t.Errorf("the command got %q", got)
	}
	g.wantLists(1)
	g.have("Luis")
	r.want(1, "Luis")
	g.wantLists(2)
}

// What a person gets from list when Minecraft still owes an answer to ours.
func TestPersonAlwaysGetsTheirList(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	g := newGame(t, m, "Ana")
	r := m.boot()
	r.until("running")
	for line, want := range map[string]string{"list": ": Ana", "/list ": ": Ana", "list uuids": ": Ana ("} {
		r.d.setLate(runOf(r.d.sup.Snapshot())) // and it never comes
		if got, err := r.Command(t.Context(), line); err != nil || len(got) != 1 || !strings.Contains(got[0], want) {
			t.Errorf("%q got %q %v", line, got, err)
		}
	}
	r.d.setLate(javaRun{})

	end := g.slow()
	r.want(1)
	lines := sendCommand(t, r.Client, "list")
	end()
	if got := <-lines; len(got) != 1 || !strings.HasSuffix(got[0], ": Ana") {
		t.Errorf("with both answers it got %q", got)
	}
	g.wantLists(5)
}

// freeze stops Java in a way that it cannot notice. A helper kills it if this
// process dies, as no cleanup would run.
func (r *running) freeze() (thaw func()) {
	r.t.Helper()
	pid := r.d.sup.Snapshot().PID
	if pid <= 0 {
		r.t.Fatal("no Minecraft to freeze")
	}
	testutil.Guard(r.t, pid, "")
	kill(r.t, pid, syscall.SIGSTOP)
	eventually(r.t, "it stops", func() bool { return stopped(pid) })
	return func() { r.t.Helper(); kill(r.t, pid, syscall.SIGCONT) }
}

// Nothing is owed for a list that did not get to Minecraft.
func TestListThatIsNotSentOwesNothing(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m, "Ana")
	r := m.boot()
	r.until("running")
	of := runOf(r.d.sup.Snapshot())
	thaw := r.freeze()
	for r.d.sup.Send("say "+strings.Repeat("x", 4000)) == nil {
	}
	for r.d.sup.Send("fill") == nil { // until there is no room for four letters
	}
	r.want(1)
	if !r.d.owesList(of) {
		t.Error("it may still be sent, so an answer may come")
	}
	eventually(t, "nothing is owed", func() bool { return !r.d.owesList(of) })
	thaw()
	eventually(t, "the names", func() bool { p := r.players(); return p != nil && slices.Equal(p.Names, []string{"Ana"}) })
}

// The wait for the console can outlive Java.
func TestListIsNotSentToAnotherJava(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	g := newGame(t, m, "Ana")
	m.writeConfig("[server]\nwarn_players = \"1s\"\n") // Ana is warned, for less than the 10 s
	r := m.boot()
	r.until("running")
	old := runOf(r.d.sup.Snapshot())
	must(t, r.Restart(t.Context(), api.StopOptions{}))
	ctx, cancel := context.WithTimeout(t.Context(), playersLimit)
	defer cancel()
	if names, answered := r.d.list(ctx, old); answered {
		t.Errorf("%q", names)
	}
	g.wantLists(0)
}

func TestChatDoesNotChangeTheNames(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	g := newGame(t, m, "Ana", "Luis")
	const list = "There are 1 of a max of 20 players online: Eva (069a79f4-44e9-4726-a5be-fca90e38aaf5)"
	end := g.slow("<Ana> "+list, "[Not Secure] <Ana> "+list, "* Ana "+list, "System chat: Ana "+list)
	r := m.boot()
	r.until("running")
	late := func(int64) { time.AfterFunc(150*time.Millisecond, end) }
	g.late.Store(&late)
	r.want(2, "Ana", "Luis")
	g.wantLists(1)
}

func TestHostileNames(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m, "A\x1b]0;x\x07na", "\u202eLuis\u009b2J")
	r := m.boot()
	r.until("running")
	r.want(2, "Ana", "Luis")
}

func TestNamesWithCommas(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m, "Ana, the Great", "Luis")
	r := m.boot()
	r.until("running")
	r.want(2, "Ana, the Great", "Luis")
}

// A plain list that somebody sent, whose answer comes late, does not pass for ours.
func TestTheirListIsNotOurs(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	g := newGame(t, m, "Ana")
	end := g.slow("System chat: There are 1 of a max of 20 players online: [Adm] Eva")
	r := m.boot()
	r.until("running")
	late := func(int64) { time.AfterFunc(150*time.Millisecond, end) }
	g.late.Store(&late)
	r.want(1, "Ana")
}

// A mod may replace list where Minecraft's own cannot be asked for.
func TestAnotherListSaysNoNames(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	newGame(t, m, "Ana")
	m.fake("other-list", "0s")
	r := m.boot()
	r.until("running")
	r.want(1)
}

func TestPlayersUnknown(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	g := newGame(t, m, "Ana")
	g.online.Store(-1)
	m.writeConfig("[server]\nwarn_players = \"1s\"\n") // whoever may play, for less than the 10 s
	r := m.boot()
	r.until("running")
	if p := r.players(); p != nil {
		t.Errorf("%+v", p)
	}
	g.wantLists(0)
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	g.have("Ana")
	if p := r.players(); p != nil { // although something answers there
		t.Errorf("stopped: %+v", p)
	}
}

// Something listens on the port and never answers.
// In series: it measures how long an answer takes.
func TestStatusFast(t *testing.T) {
	m := newMachine(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer l.Close()
	m.install()
	m.gameAt(l.Addr().String())
	// What it must not wait for is the answer to a command, which takes maxReply: far
	// from what the ping and playersLimit take, half a second and less than one.
	m.o.maxReply = time.Hour
	r := m.boot()
	r.until("running")
	start := time.Now()
	p := r.players()
	if took := time.Since(start); took > 10*time.Second || p != nil {
		t.Errorf("%v %+v", took, p)
	}
}

// The answer to our list must not be in the answer to what a person sends.
func TestCommandsAreNotMixedWithOurList(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.quiet = 50 * time.Millisecond
	g := newGame(t, m, "Ana")
	r := m.boot()
	r.until("running")
	var asking sync.WaitGroup
	end := make(chan struct{})
	asking.Go(func() {
		for {
			select {
			case <-end:
				return
			default:
				r.StatusWithPlayers(t.Context())
			}
		}
	})
	for range 20 {
		lines, err := r.Command(t.Context(), "say hi")
		if err != nil || len(lines) != 1 || !strings.Contains(lines[0], "hi") {
			t.Errorf("%q %v", lines, err)
		}
	}
	close(end)
	asking.Wait()
	if g.lists() == 0 {
		t.Error("no lists")
	}
}

func TestGameAddress(t *testing.T) {
	t.Parallel()
	for properties, want := range map[string]string{
		"":                                  "127.0.0.1:25565",
		"server-ip=\nserver-port=25570":     "127.0.0.1:25570",
		"server-ip= 10.0.0.2 ":              "10.0.0.2:25565",
		"server-ip=\\:\\:1\nserver-port=99": "[::1]:99",
		"server-port=x":                     "127.0.0.1:25565",
		"server-port=\\u12":                 "", // not readable
	} {
		dir := t.TempDir()
		must(t, os.WriteFile(filepath.Join(dir, "server.properties"), []byte(properties), 0o644))
		if got := gameAddress(dir); got != want {
			t.Errorf("%q: %q, want %q", properties, got, want)
		}
	}
}

func warningKeys(st api.Status) []string {
	var keys []string
	for _, w := range st.Warnings {
		keys = append(keys, w.Key)
	}
	return keys
}

func TestUnreadableConfigSaysHowToFixIt(t *testing.T) {
	t.Parallel()
	testutil.NotAsRoot(t)
	for name, tt := range map[string]struct {
		spoil func(m *machine) (undo func() error)
		want  func(m *machine) string
	}{
		"file": {
			func(m *machine) func() error {
				must(t, os.Chmod(m.p.Config, 0))
				return func() error { return os.Chmod(m.p.Config, 0o644) }
			},
			func(m *machine) string {
				return "sudo chown -h " + me(t) + ": " + m.p.Config + " && sudo -u " + me(t) + " chmod u+rw " + m.p.Config
			},
		},
		"folder": {
			func(m *machine) func() error {
				dir := filepath.Dir(m.p.Config)
				must(t, os.Chmod(dir, 0))
				return func() error { return os.Chmod(dir, 0o755) }
			},
			func(m *machine) string { return "sudo chmod a+rx " + filepath.Dir(m.p.Config) },
		},
		"not a file": {
			func(m *machine) func() error {
				must(t, os.Remove(m.p.Config))
				must(t, os.Mkdir(m.p.Config, 0o755))
				return func() error { return nil }
			},
			func(m *machine) string { return "sudo mv -T " + m.p.Config + " " + m.p.Config + ".old" },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.writeConfig("[server]\nmemory = \"3G\"\n")
			undo := tt.spoil(m)
			defer undo()
			var texts []string
			for _, w := range m.boot().status().Warnings {
				texts = append(texts, i18n.New("en").M(w))
			}
			if len(texts) != 2 || !strings.HasSuffix(texts[1], tt.want(m)) || name != "not a file" && !strings.Contains(texts[1], me(t)) {
				t.Errorf("%q, want one that ends in %q", texts, tt.want(m))
			}
		})
	}
}

func TestForeignFilesWarning(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.account.uid++
	m.o.scanEvery = 5 * time.Millisecond
	must(t, os.Mkdir(m.p.ServerDir, 0o755))
	outside := t.TempDir()
	must(t, os.WriteFile(filepath.Join(outside, "one"), nil, 0o644))
	must(t, os.Symlink(outside, filepath.Join(m.p.ServerDir, "link")))
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "two"), nil, 0o644))
	r := m.boot()
	var st api.Status
	eventually(t, "a warning", func() bool { st = r.status(); return len(st.Warnings) > 0 })
	if keys := warningKeys(st); !slices.Equal(keys, []string{"daemon.foreign_files"}) {
		t.Fatalf("%v", keys)
	}
	text := i18n.New("en").M(st.Warnings[0])
	dir, err := filepath.EvalSymlinks(m.p.ServerDir)
	must(t, err)
	if !strings.HasPrefix(text, "3 ") || !strings.Contains(text, "sudo chown -R ") || !strings.HasSuffix(text, dir) {
		t.Errorf("%q", text)
	}
	if n, _ := countForeign(t.Context(), m.p.ServerDir, "", os.Getuid()); n != 0 {
		t.Errorf("%d foreign files", n)
	}
	// The server folder can be a link itself.
	link := filepath.Join(outside, "server")
	must(t, os.Symlink(m.p.ServerDir, link))
	if n, _ := countForeign(t.Context(), link, "", os.Getuid()+1); n != 3 {
		t.Errorf("%d through a link", n)
	}
	if n, _ := countForeign(t.Context(), filepath.Join(outside, "none"), "", 0); n != 0 {
		t.Errorf("%d where there is nothing", n)
	}
}

// Minecraft can replace its own folder with a link to one of root, which no command of the
// warning may give it.
func TestForeignFilesBehindALinkOfTheServiceHaveNoCommand(t *testing.T) {
	t.Parallel()
	testutil.NotAsRoot(t)
	m := newMachine(t)
	m.o.account.uid++
	must(t, os.Symlink(t.TempDir(), m.p.ServerDir))
	r := m.boot()
	var st api.Status
	eventually(t, "a warning", func() bool { st = r.status(); return len(st.Warnings) > 0 })
	if text := i18n.New("en").M(st.Warnings[0]); st.Warnings[0].Key != "daemon.foreign_link" || strings.Contains(text, "sudo") {
		t.Errorf("%q", text)
	}
}

// Whoever runs the command must not see the warning for another hour.
func TestForeignFilesAreLookedAtAgainOnceFixed(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.account.uid++
	m.o.recheck = 5 * time.Millisecond
	must(t, os.Mkdir(m.p.ServerDir, 0o755))
	file := filepath.Join(m.p.ServerDir, "file")
	must(t, os.WriteFile(file, nil, 0o644))
	r := m.boot()
	first := func() string {
		if st := r.status(); len(st.Warnings) > 0 {
			return st.Warnings[0].Key
		}
		return ""
	}
	eventually(t, "two files", func() bool { return first() == "daemon.foreign_files" })
	must(t, os.Remove(file)) // only root could change its owner
	eventually(t, "one file", func() bool { return first() == "daemon.foreign_file" })
}

func TestServiceAccount(t *testing.T) {
	t.Parallel()
	lookup := func(name string) (int, bool) { return 990, name == "minecraft" }
	nobody := func(string) (int, bool) { return 0, false }
	for _, tt := range []struct {
		name    string
		uid     int
		systemd string
		lookup  func(string) (int, bool)
		want    account
	}{
		{"as installed", 990, "7", lookup, account{uid: 990}},
		{"the unit has another user", 1000, "7", lookup, account{uid: 990, changed: true}},
		{"by hand", 1000, "", lookup, account{uid: 1000}},
		{"by hand, from something of systemd", 1000, "6", lookup, account{uid: 1000}},
		{"there is no such user", 1000, "7", nobody, account{uid: 1000}},
	} {
		if got := serviceAccount(tt.uid, 7, tt.systemd, tt.lookup); got != tt.want {
			t.Errorf("%s: %+v", tt.name, got)
		}
	}
	m := newMachine(t)
	m.o.account.changed = true
	st := m.boot().status()
	if keys := warningKeys(st); !slices.Equal(keys, []string{"daemon.wrong_user"}) || !strings.Contains(i18n.New("en").M(st.Warnings[0]), "sudo systemctl edit mcsctl") {
		t.Errorf("%+v", st.Warnings)
	}
}

func TestShellQuote(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"/var/lib/mcsctl/minecraft": "/var/lib/mcsctl/minecraft", "/a b": "'/a b'", "/it's": `'/it'\''s'`, "": "''", "/ñ;x": "'/ñ;x'",
		"/a[b": "'/a[b'", "/a{b}": "'/a{b}'", "/`id`": "'/`id`'", "/$(id)": "'/$(id)'", "azAZ09._-:@+,": "azAZ09._-:@+,",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("%q: %s", in, got)
		}
	}
}

// A disk of its own mounted on the folder has a lost+found that root owns, which
// nobody has to give to the service.
func TestForeignFilesSkipLostAndFound(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(dir, "lost+found", "#12"), 0o755))
	must(t, os.MkdirAll(filepath.Join(dir, "world", "lost+found"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "server.jar"), nil, 0o644))
	me := os.Getuid()
	// As if this account were root, and the service another one.
	if n, last := countForeignOf(t.Context(), dir, "", me+1, me); n != 4 || strings.Contains(last, "#12") {
		t.Errorf("%d foreign files, the last %s", n, last)
	}
	// One that the service owns is looked at like any other folder.
	if n, _ := countForeignOf(t.Context(), dir, "", me+1, me+2); n != 6 {
		t.Errorf("%d foreign files when root does not own it", n)
	}
}

// Jars copied in by root keep their owner: the service only has to read them, in the folder of
// mods or plugins or put aside by a change. The service is this process, and root this account.
func TestForeignFilesLeaveOutJarsTheServiceReads(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads all")
	}
	dir := t.TempDir()
	for rel, mode := range map[string]os.FileMode{
		"mods/a.jar": 0o644, "mods/b.jar.disabled": 0o644, "mods/c.jar": 0o600, "mods/f.jar": 0, "mods/notes.txt": 0o644,
		"mods/x/y.jar": 0o644, "plugins/p.jar": 0o644, ".mcsctl/change-1/old/mods/d.jar": 0o644, ".mcsctl/change-1/old/mods/e.jar": 0,
	} {
		path := filepath.Join(dir, rel)
		must(t, os.MkdirAll(filepath.Dir(path), 0o755))
		must(t, os.WriteFile(path, nil, mode))
		must(t, os.Chmod(path, mode))
	}
	must(t, os.Symlink("a.jar", filepath.Join(dir, "mods", "link.jar")))
	me := os.Getuid()
	// dir, mods, f.jar, notes.txt, x, y.jar, link.jar, plugins, p.jar, .mcsctl, change-1 and e.jar.
	if n, _ := countForeignOf(t.Context(), dir, "mods", me+1, me); n != 12 {
		t.Errorf("%d foreign files with mods", n)
	}
	// With plugins, a.jar, b.jar.disabled and c.jar count, and p.jar does not.
	if n, _ := countForeignOf(t.Context(), dir, "plugins", me+1, me); n != 14 {
		t.Errorf("%d foreign files with plugins", n)
	}
	// Those of an account that is not root all count, readable or not: it could rewrite them.
	if n, _ := countForeignOf(t.Context(), dir, "mods", me+1, me+2); n != 18 {
		t.Errorf("%d foreign files of another account", n)
	}
}

// kill sends sig to the process pid. Never 0 or less, as when Minecraft is not running:
// those send it to the whole group, go test too, and SIGSTOP would stop all of it.
func kill(t *testing.T, pid int, sig syscall.Signal) {
	t.Helper()
	if pid <= 0 {
		t.Fatalf("no process to send %v to: PID %d", sig, pid)
	}
	must(t, syscall.Kill(pid, sig))
}

// stopped reports whether every thread of pid has stopped. A SIGSTOP only asks for it:
// the threads stop when they next run, and meanwhile they still read.
func stopped(pid int) bool {
	tasks, err := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	if err != nil { // no /proc: ps says it for the whole process
		out, err := exec.Command("ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
		return err == nil && strings.HasPrefix(strings.TrimSpace(string(out)), "T")
	}
	for _, task := range tasks {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%s/stat", pid, task.Name()))
		// The state follows the name, which is in parentheses and may have spaces.
		i := strings.LastIndexByte(string(stat), ')')
		if err != nil || i < 0 || i+2 >= len(stat) || stat[i+2] != 'T' {
			return false
		}
	}
	return true
}

// The names that a line can complete are those of the whitelist and of the players
// that the server has seen, each once, and only names that Minecraft takes.
func TestKnownPlayers(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	if names, err := r.KnownPlayers(t.Context()); err != nil || len(names) != 0 {
		t.Errorf("without files: %q, %v", names, err)
	}
	write := func(name, text string) {
		must(t, os.WriteFile(filepath.Join(m.p.ServerDir, name), []byte(text), 0o644))
	}
	write("whitelist.json", `[{"uuid": "1", "name": "Ana"}, {"uuid": "2", "name": "Pepe_2"}]`)
	write("usercache.json", `[{"name": "Luis", "uuid": "3", "expiresOn": "2027-01-15 10:00:00 +0000"},
		{"name": "Ana", "uuid": "1"}, {"name": "x\u001b[2Jy"}, {"name": "far_too_long_a_name"}, {"name": ""}, {"name": "a b"}]`)
	names, err := r.KnownPlayers(t.Context())
	if err != nil || !slices.Equal(names, []string{"Ana", "Luis", "Pepe_2"}) {
		t.Errorf("got %q, %v", names, err)
	}
	// What cannot be read is left out.
	write("usercache.json", `{"not": "a list"`)
	if names, err := r.KnownPlayers(t.Context()); err != nil || !slices.Equal(names, []string{"Ana", "Pepe_2"}) {
		t.Errorf("got %q, %v", names, err)
	}
	write("whitelist.json", strings.Repeat(" ", 5<<20)+`[{"name": "Big"}]`)
	if names, err := r.KnownPlayers(t.Context()); err != nil || len(names) != 0 {
		t.Errorf("got %q, %v", names, err)
	}
	// A named pipe is not waited for, and a link is not followed. Why a file gives no
	// names is said once, until it changes.
	whitelist, cache := filepath.Join(m.p.ServerDir, "whitelist.json"), filepath.Join(m.p.ServerDir, "usercache.json")
	must(t, os.Remove(whitelist))
	must(t, syscall.Mkfifo(whitelist, 0o644))
	elsewhere := filepath.Join(t.TempDir(), "cache.json")
	must(t, os.WriteFile(elsewhere, []byte(`[{"name": "Linked"}]`), 0o644))
	must(t, os.Remove(cache))
	must(t, os.Symlink(elsewhere, cache))
	logged := len(m.logged())
	for range 3 {
		if names, err := r.KnownPlayers(t.Context()); err != nil || len(names) != 0 {
			t.Errorf("fifo and link: %q, %v", names, err)
		}
	}
	for _, file := range []string{whitelist, cache} {
		if n := strings.Count(m.logged()[logged:], "cannot read the names in "+file); n != 1 {
			t.Errorf("%s: said %d times in\n%s", file, n, m.logged())
		}
	}
}
