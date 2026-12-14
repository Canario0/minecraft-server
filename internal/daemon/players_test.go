package daemon

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

func TestParsePlayerList(t *testing.T) {
	for _, tt := range []struct {
		line  string
		names []string
		ok    bool
	}{
		{"There are 3 of a max of 20 players online: Ana, Luis, Pepe", []string{"Ana", "Luis", "Pepe"}, true},
		{"There are 1 of a max of 20 players online: [Admin] Ana", []string{"[Admin] Ana"}, true},
		{"There are 0 of a max of 20 players online:", nil, true},
		{"There are 0 of a max of 20 players online: ", nil, true},
		{"There are 2 of a max of 20 players online: A\x1b[2Jna‮, Lu\x07is", []string{"Ana", "Luis"}, true},
		// It is the list, but the names cannot be told apart.
		{"There are 1 of a max of 20 players online: Ana, the Great", nil, true},
		{"There are 3 of a max of 20 players online: Ana, Luis", nil, true},
		{"There are 2 of a max of 20 players online: Ana, \x1b[2J", nil, true},
		{"There are 99999999999999999999 of a max of 20 players online: Ana", nil, true},
		// The answer to "list uuids", which somebody else sent.
		{"There are 1 of a max of 20 players online: Ana (069a79f4-44e9-4726-a5be-fca90e38aaf5)", nil, false},
		{"<Ana> There are 1 of a max of 20 players online: Bob", nil, false},
		{"There are 1 of a max of 20 players", nil, false},
		{"Saved the game", nil, false},
		{"", nil, false},
	} {
		if names, ok := parsePlayerList(tt.line); ok != tt.ok || !slices.Equal(names, tt.names) {
			t.Errorf("%q: %q %v", tt.line, names, ok)
		}
	}
}

func TestPlayerLines(t *testing.T) {
	const prefix = "[12:00:00] [Server thread/INFO]: "
	for line, want := range map[string]bool{
		prefix + "System chat: Ana joined the game":                         true,
		prefix + "System chat: [Admin] Ana left the game":                   true,
		prefix + "System chat: Ana (formerly known as Eva) joined the game": true,
		prefix + "Ana left the game":                                        true, // before 26.3
		prefix + "<Ana> Bob joined the game":                                false,
		prefix + "[Not Secure] <Ana> Bob left the game":                     false,
		prefix + "* Ana left the game":                                      false,
		"[12:00:00] [Render/INFO]: System chat: Ana joined the game":        false,
		"System chat: Ana joined the game":                                  false,
		prefix + "System chat: Ana died":                                    false,
	} {
		text, system, _ := serverText(line)
		if got := comesOrGoes(text, system); got != want {
			t.Errorf("%q: %v", line, got)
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
}

func newGame(t *testing.T, m *machine, names ...string) *game {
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
			g.pings.Add(1)
			all.Go(func() { defer c.Close(); g.answer(c) })
		}
	})
	t.Cleanup(func() { l.Close(); all.Wait() })
	m.install()
	m.gameAt(g.addr)
	g.have(names...)
	return g
}

func (g *game) answer(c net.Conn) {
	n := g.online.Load()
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

func (r *running) untilNames(names ...string) {
	r.t.Helper()
	var last *api.Players
	eventually(r.t, fmt.Sprintf("%q", names), func() bool {
		last = r.status().Players
		return last != nil && last.Online == len(names) && slices.Equal(last.Names, names)
	})
}

// looks waits until the daemon has looked at the players a few times.
func (g *game) looks() {
	g.t.Helper()
	n := g.pings.Load()
	eventually(g.t, "more pings", func() bool { return g.pings.Load() > n+5 })
}

func TestStatusNeverListsWhenEmpty(t *testing.T) {
	m := newMachine(t)
	g := newGame(t, m)
	r := m.boot()
	r.until("running")
	r.log("System chat: Ana left the game")
	r.log("System chat: Ana joined the game")
	eventually(t, "a ping", func() bool { return r.status().Players != nil })
	g.looks()
	if st := r.status(); st.Players == nil || st.Players.Online != 0 || st.Players.Max != 20 || st.Players.Names == nil {
		t.Errorf("%+v", st.Players)
	}
	if n := g.lists(); n != 0 {
		t.Errorf("%d lists", n)
	}
}

// Nobody has to ask for the status for the names to be known.
func TestNamesAreListedOnce(t *testing.T) {
	m := newMachine(t)
	g := newGame(t, m, "Ana", "Luis")
	r := m.boot()
	r.until("running")
	eventually(t, "a list", func() bool { return g.lists() == 1 })
	r.untilNames("Ana", "Luis")
	for range 100 {
		r.status()
	}
	g.looks()
	if n := g.lists(); n != 1 {
		t.Errorf("%d lists", n)
	}

	g.have("Ana", "Luis", "Pepe")
	r.untilNames("Ana", "Luis", "Pepe")
	g.looks()
	if n := g.lists(); n != 2 {
		t.Errorf("%d lists after the count changed", n)
	}
	g.have()
	r.untilNames()
	g.looks()
	if n := g.lists(); n != 2 {
		t.Errorf("%d lists after everybody left", n)
	}
}

// One player leaves and another joins between two pings.
func TestSamePlayersCountWithOthers(t *testing.T) {
	m := newMachine(t)
	g := newGame(t, m, "Ana", "Luis")
	r := m.boot()
	r.until("running")
	r.untilNames("Ana", "Luis")
	g.have("Ana", "Pepe")
	r.log("System chat: Luis left the game")
	r.log("System chat: Pepe joined the game")
	r.untilNames("Ana", "Pepe")
}

func TestChatDoesNotChangeTheNames(t *testing.T) {
	m := newMachine(t)
	g := newGame(t, m, "Ana", "Luis")
	r := m.boot()
	r.until("running")
	r.untilNames("Ana", "Luis")
	const list = "There are 2 of a max of 20 players online: Eva, Eve"
	flood := func() {
		for _, text := range []string{"<Ana> " + list, "[Not Secure] <Ana> " + list, "* Ana " + list, "System chat: Ana " + list, "<Ana> Luis left the game"} {
			r.log(text)
		}
	}
	flood()
	r.log("System chat: " + list) // even the real text, as nobody asked for it
	g.looks()
	r.untilNames("Ana", "Luis")
	if n := g.lists(); n != 2 { // with the one above
		t.Errorf("%d lists", n)
	}
	// While the daemon waits for the answer.
	g.have("Ana", "Pepe")
	for range 20 {
		flood()
		r.log("System chat: Luis left the game")
		if p := r.status().Players; p != nil && slices.Contains(p.Names, "Eva") {
			t.Fatalf("%+v", p)
		}
	}
	r.untilNames("Ana", "Pepe")
}

func TestHostileNames(t *testing.T) {
	m := newMachine(t)
	newGame(t, m, "A\x1b]0;x\x07na", "‮Luis\u009b2J")
	r := m.boot()
	r.until("running")
	r.untilNames("Ana", "Luis")
}

// Without names that can be told apart there is only the count, and it does not
// insist.
func TestNamesWithCommas(t *testing.T) {
	m := newMachine(t)
	g := newGame(t, m, "Ana, the Great", "Luis")
	r := m.boot()
	r.until("running")
	eventually(t, "a list", func() bool { return g.lists() == 1 })
	g.looks()
	if p := r.status().Players; p == nil || p.Online != 2 || p.Names != nil {
		t.Errorf("%+v", p)
	}
	if n := g.lists(); n != 1 {
		t.Errorf("%d lists", n)
	}
}

func TestPlayersUnknown(t *testing.T) {
	m := newMachine(t)
	g := newGame(t, m, "Ana")
	r := m.boot()
	r.until("running")
	r.untilNames("Ana")
	g.online.Store(-1)
	eventually(t, "unknown", func() bool { return r.status().Players == nil })
	if n := g.lists(); n != 1 {
		t.Errorf("%d lists", n)
	}
	g.have("Ana")
	r.untilNames("Ana")
	must(t, r.Stop(t.Context()))
	if p := r.status().Players; p != nil { // although something answers there
		t.Errorf("stopped: %+v", p)
	}
}

func TestRestartDropsTheNames(t *testing.T) {
	m := newMachine(t)
	g := newGame(t, m, "Ana", "Luis")
	r := m.boot()
	r.until("running")
	r.untilNames("Ana", "Luis")
	g.have("Eva", "Pepe") // as many as before
	must(t, r.Restart(t.Context()))
	if p := r.status().Players; p != nil && slices.Contains(p.Names, "Ana") {
		t.Errorf("%+v", p)
	}
	r.untilNames("Eva", "Pepe")
}

func TestStatusRequestsShareAPing(t *testing.T) {
	m := newMachine(t)
	m.o.players = playerTimes{look: time.Hour, ping: time.Hour, reuse: time.Hour, settle: time.Hour, gap: time.Hour}
	g := newGame(t, m, "Ana")
	r := m.boot()
	r.until("running")
	var all sync.WaitGroup
	for range 50 {
		all.Go(func() {
			if st, err := r.Status(t.Context()); err != nil || st.Players == nil || st.Players.Online != 1 {
				t.Errorf("%+v %v", st.Players, err)
			}
		})
	}
	all.Wait()
	if n := g.pings.Load(); n != 1 {
		t.Errorf("%d pings", n)
	}
}

// Something listens on the port and never answers.
func TestStatusFast(t *testing.T) {
	m := newMachine(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer l.Close()
	m.install()
	m.gameAt(l.Addr().String())
	r := m.boot()
	r.until("running")
	for range 3 {
		start := time.Now()
		st := r.status()
		if took := time.Since(start); took > 900*time.Millisecond || st.Players != nil {
			t.Errorf("%v %+v", took, st.Players)
		}
	}
}

// The answer to our list must not be in the answer to what a person sends.
func TestCommandsAreNotMixedWithOurList(t *testing.T) {
	m := newMachine(t)
	m.o.quiet = 50 * time.Millisecond
	g := newGame(t, m, "Ana")
	r := m.boot()
	r.until("running")
	for i := range 20 {
		g.have([]string{"Ana", "Luis", "Pepe"}[:i%3+1]...)
		lines, err := r.Command(t.Context(), "say hi")
		if err != nil || len(lines) != 1 || !strings.Contains(lines[0], "hi") {
			t.Errorf("%q %v", lines, err)
		}
	}
	if g.lists() == 0 {
		t.Error("no lists")
	}
}

func TestGameAddress(t *testing.T) {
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

func TestForeignFilesWarning(t *testing.T) {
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
	if n, _ := countForeign(t.Context(), m.p.ServerDir, os.Getuid()); n != 0 {
		t.Errorf("%d foreign files", n)
	}
	// The server folder can be a link itself.
	link := filepath.Join(outside, "server")
	must(t, os.Symlink(m.p.ServerDir, link))
	if n, _ := countForeign(t.Context(), link, os.Getuid()+1); n != 3 {
		t.Errorf("%d through a link", n)
	}
	if n, _ := countForeign(t.Context(), filepath.Join(outside, "none"), 0); n != 0 {
		t.Errorf("%d where there is nothing", n)
	}
}

// Whoever runs the command must not see the warning for another hour.
func TestForeignFilesAreLookedAtAgainOnceFixed(t *testing.T) {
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
	for in, want := range map[string]string{
		"/opt/minecraft": "/opt/minecraft", "/a b": "'/a b'", "/it's": `'/it'\''s'`, "": "''", "/ñ;x": "'/ñ;x'",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("%q: %s", in, got)
		}
	}
}
