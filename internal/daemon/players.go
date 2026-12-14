package daemon

import (
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/ping"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// playerTimes say how often the daemon looks at the players.
type playerTimes struct {
	look   time.Duration // between looks at whether there is something to do
	ping   time.Duration // between pings when nothing happens
	reuse  time.Duration // how long the result of a ping is good for a status
	settle time.Duration // from the line of a player who comes or goes until a ping counts it
	gap    time.Duration // between two lists, at least
}

func usualPlayerTimes() playerTimes {
	return playerTimes{look: time.Second, ping: 10 * time.Second, reuse: time.Second, settle: time.Second, gap: 5 * time.Second}
}

// answerLimit is how long the answer to list can take and still be believed.
const answerLimit = 30 * time.Second

// javaRun identifies the time that one Java has been running. The zero value is none.
type javaRun struct {
	pid   int
	since time.Time
}

func (d *daemon) javaRun() javaRun { return runOf(d.sup.Snapshot()) }

func runOf(s supervisor.Snapshot) javaRun {
	if s.Phase != supervisor.Running || s.PID == 0 {
		return javaRun{}
	}
	return javaRun{s.PID, s.Since}
}

// players is what is known about who is playing. The count comes from pings and
// the names from the list command, which Minecraft writes in its log.
type players struct {
	mu      sync.Mutex
	last    *count
	namesOf javaRun
	names   []string // nil if they are not known
}

// count is a ping, perhaps still in progress.
type count struct {
	of   javaRun
	done chan struct{} // closed when the rest is valid
	at   time.Time
	res  ping.Result
	ok   bool
}

// gameAddress is where the server in dir will listen, or "" if its settings cannot
// be read.
func gameAddress(dir string) string {
	ip, err := instance.Property(dir, "server-ip")
	if err != nil {
		return ""
	}
	port, err := instance.Property(dir, "server-port")
	if err != nil {
		return ""
	}
	if ip = strings.TrimSpace(ip); ip == "" {
		ip = "127.0.0.1"
	}
	if port = strings.TrimSpace(port); port == "" {
		port = "25565"
	} else if _, err := strconv.Atoi(port); err != nil {
		port = "25565" // as Minecraft does
	}
	return net.JoinHostPort(ip, port)
}

// count returns how many players there are, from a ping that ended at most maxAge
// ago. Whoever comes while there is one in progress shares it.
func (d *daemon) count(of javaRun, maxAge time.Duration) (ping.Result, bool) {
	p := &d.players
	p.mu.Lock()
	if c := p.last; c != nil && c.of == of {
		select {
		case <-c.done:
			if time.Since(c.at) < maxAge {
				p.mu.Unlock()
				return c.res, c.ok
			}
		default:
			p.mu.Unlock()
			<-c.done
			return c.res, c.ok
		}
	}
	c := &count{of: of, done: make(chan struct{})}
	p.last = c
	p.mu.Unlock()
	defer func() {
		c.at = time.Now()
		close(c.done)
	}()
	if addr, _ := d.gameAddr.Load().(string); addr != "" {
		res, err := ping.Do(d.ops.base, addr)
		c.res, c.ok = res, err == nil
	}
	return c.res, c.ok
}

func (p *players) setNames(of javaRun, names []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.namesOf, p.names = of, names
}

func (p *players) knownNames(of javaRun) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.namesOf != of {
		return nil
	}
	return p.names
}

// playersNow returns nil if it is not known how many there are.
func (d *daemon) playersNow(of javaRun) *api.Players {
	if of == (javaRun{}) {
		return nil
	}
	res, ok := d.count(of, d.o.players.reuse)
	if !ok || d.javaRun() != of { // another server may have answered
		return nil
	}
	all := &api.Players{Online: res.Online, Max: res.Max}
	if res.Online == 0 {
		all.Names = []string{}
	} else if names := d.players.knownNames(of); len(names) == res.Online {
		all.Names = names
	}
	return all
}

// watchPlayers keeps the names up to date.
func (d *daemon) watchPlayers() {
	d.background("players", func() {
		lines, cancel := d.sup.Subscribe()
		defer cancel()
		l := lister{d: d}
		defer l.release()
		tick := time.NewTicker(d.o.players.look)
		defer tick.Stop()
		for {
			select {
			case <-d.ops.base.Done():
				return
			case line := <-lines:
				l.line(line)
			case <-tick.C:
				l.look()
			}
		}
	})
}

// lister decides when to send list, which has a cost: a line in the log of
// Minecraft. It does it when the count changes or somebody comes or goes, and never
// because a client asks something. It belongs to one goroutine.
type lister struct {
	d       *daemon
	of      javaRun
	settled int       // the last count that needs nothing more
	moved   time.Time // when somebody came or went, if list has not been sent since
	sent    time.Time // the last list
	waiting bool      // for its answer
	holding bool      // the console, so that the answer does not mix with others
}

func (l *lister) release() {
	if l.holding {
		l.holding = false
		l.d.console.Unlock()
	}
}

// line takes a line of Minecraft. They come in order, so the answer to list already
// counts whoever came or went in the lines before it.
func (l *lister) line(line string) {
	text, system, ok := serverText(line)
	if !ok {
		return
	}
	if l.waiting {
		if names, ok := parsePlayerList(text); ok {
			l.waiting, l.moved = false, time.Time{}
			l.release()
			l.d.players.setNames(l.of, names)
			return
		}
	}
	if comesOrGoes(text, system) {
		l.d.players.setNames(l.of, nil)
		if l.moved.IsZero() {
			l.moved = time.Now()
		}
	}
}

func (l *lister) look() {
	o := l.d.o
	if of := l.d.javaRun(); of != l.of {
		l.release()
		*l = lister{d: l.d, of: of}
	}
	if l.of == (javaRun{}) {
		return
	}
	if l.waiting {
		waited := time.Since(l.sent)
		if waited > o.maxReply {
			l.release()
		}
		if waited < answerLimit {
			return
		}
		l.waiting = false
	}
	moved := !l.moved.IsZero() && time.Since(l.moved) >= o.players.settle
	maxAge := o.players.ping
	if moved {
		maxAge = 0
	}
	res, ok := l.d.count(l.of, maxAge)
	if !ok {
		return
	}
	if res.Online == 0 {
		l.settled = 0
		l.d.players.setNames(l.of, nil)
		if moved {
			l.moved = time.Time{}
		}
		return
	}
	if !moved && (res.Online == l.settled || res.Online == len(l.d.players.knownNames(l.of))) {
		l.settled = res.Online
		return
	}
	if !l.sent.IsZero() && time.Since(l.sent) < o.players.gap || !l.d.console.TryLock() {
		return // at another look
	}
	l.holding = true
	// If it fails it does not insist until something changes: Minecraft does not
	// read, and may do it later.
	l.settled, l.moved, l.sent = res.Online, time.Time{}, time.Now()
	if err := l.d.sup.Send("list"); err != nil {
		l.release()
		return
	}
	l.waiting = true
}

var (
	serverLine = regexp.MustCompile(`^\[\d{2}:\d{2}:\d{2}\] \[Server thread/INFO\]: (System chat: )?(.*)$`)
	listLine   = regexp.MustCompile(`^There are (\d+) of a max of \d+ players online:(.*)$`)
	withUUID   = regexp.MustCompile(` \([0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\)$`)
)

// serverText returns what the game said in a line of its log. system is whether it
// is marked as not being chat, which older versions do not do.
func serverText(line string) (text string, system, ok bool) {
	m := serverLine.FindStringSubmatch(line)
	if m == nil {
		return "", false, false
	}
	return m[2], m[1] != "", true
}

// parsePlayerList reads the answer to list, without the prefix of the log. ok is
// whether it is one. If the names cannot be told apart, because one has a comma,
// they are nil. The names are ready to be shown.
func parsePlayerList(line string) (names []string, ok bool) {
	m := listLine.FindStringSubmatch(line)
	if m == nil || withUUID.MatchString(m[2]) {
		return nil, false
	}
	names = strings.Split(strings.TrimPrefix(m[2], " "), ", ")
	if strconv.Itoa(len(names)) != m[1] {
		return nil, true
	}
	for i, name := range names {
		if names[i] = strings.TrimSpace(logs.Sanitize(name)); names[i] == "" {
			return nil, true
		}
	}
	return names, true
}

// comesOrGoes reports whether a text of the game says that a player joined or left.
// The worst that one who imitates it gets is another list.
func comesOrGoes(text string, system bool) bool {
	if !system && strings.ContainsAny(text[:min(1, len(text))], "<[*") { // chat
		return false
	}
	return strings.HasSuffix(text, " joined the game") || strings.HasSuffix(text, " left the game")
}
