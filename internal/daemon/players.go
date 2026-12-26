// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"errors"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mcout"
	"github.com/Canario0/minecraft-server/internal/ping"
	"github.com/Canario0/minecraft-server/internal/supervisor"
	"github.com/Canario0/minecraft-server/internal/trylock"
)

const (
	playersLimit = 800 * time.Millisecond // for finding out who is playing
	// lateLimit is how long an answer to list can take. By default Minecraft ends
	// itself when it stops for as long as that.
	lateLimit = time.Minute
)

// javaRun identifies the time that one Java has been running. The zero value is none.
type javaRun struct {
	pid   int
	since time.Time
}

func runOf(s supervisor.Snapshot) javaRun {
	if s.Phase != supervisor.Running || s.PID == 0 {
		return javaRun{}
	}
	return javaRun{s.PID, s.Since}
}

// players finds out who is playing when somebody asks, and remembers nothing.
type players struct {
	mu     sync.Mutex
	asking *question // in progress, or nil
	late   javaRun   // which still owes an answer to our list; zero if none
}

// question is shared by everybody who asks while it is in progress.
type question struct {
	of     javaRun
	done   chan struct{}
	answer *api.Players // valid once done is closed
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
	port = strings.TrimSpace(port)
	if _, err := strconv.Atoi(port); err != nil {
		port = "25565" // as Minecraft does
	}
	return net.JoinHostPort(ip, port)
}

// playersNow returns nil if it is not known how many there are.
func (d *daemon) playersNow(of javaRun) *api.Players {
	if of == (javaRun{}) {
		return nil
	}
	p := &d.players
	p.mu.Lock()
	q := p.asking
	if q == nil || q.of != of {
		q = &question{of: of, done: make(chan struct{})}
		p.asking = q
		go d.find(q)
	}
	p.mu.Unlock()
	if d.o.waiting != nil {
		d.o.waiting()
	}
	<-q.done
	if runOf(d.sup.Snapshot()) != of { // another server may have answered
		return nil
	}
	return q.answer
}

// find answers q: the count comes from a ping, which leaves nothing in the log of
// Minecraft, and the names from list, which does, so only if there is somebody.
func (d *daemon) find(q *question) {
	defer d.logPanic("players")
	defer func() {
		d.players.mu.Lock()
		defer d.players.mu.Unlock()
		if d.players.asking == q {
			d.players.asking = nil
		}
		close(q.done)
	}()
	ctx, cancel := context.WithTimeout(d.ops.base, cmp.Or(d.o.playersLimit, playersLimit))
	defer cancel()
	addr, _ := d.gameAddr.Load().(string)
	res, err := ping.Do(ctx, addr)
	if err != nil {
		return
	}
	q.answer = &api.Players{Online: res.Online, Max: res.Max, Names: []string{}}
	if res.Online == 0 {
		return
	}
	names, _ := d.list(ctx, q.of)
	q.answer.Names = shownNames(names)
	if q.answer.Names != nil { // it is newer
		q.answer.Online = len(q.answer.Names)
	}
}

// list returns the names of the players as Minecraft writes them, or nil if they cannot be
// told apart, and whether it has answered in time.
func (d *daemon) list(ctx context.Context, of javaRun) (names []string, answered bool) {
	if d.owesList(of) {
		return nil, false // its answer would pass for the one to another list
	}
	handing := func() error {
		if d.handing.Load() {
			return supervisor.ErrHandingOver // the handoff is waiting for who asks
		}
		return nil
	}
	if trylock.Wait(ctx, d.console.TryLock, handing) != nil {
		return nil, false
	}
	defer d.console.Unlock()
	if runOf(d.sup.Snapshot()) != of { // the wait was long
		return nil, false
	}
	lines, leave := d.sup.Subscribe()
	unsent := make(chan struct{}) // closed if Minecraft will never read it
	go func() {                   // it can wait for longer than ctx
		// ErrNotSent wraps ErrNotReading but will never be read.
		if err := d.sup.Send("list"); err != nil && (!errors.Is(err, supervisor.ErrNotReading) || errors.Is(err, supervisor.ErrNotSent)) {
			close(unsent)
		}
	}()
	for {
		select {
		case line := <-lines:
			if names, ok := listAnswer(line); ok {
				leave()
				return names, true
			}
		case <-unsent:
			leave()
			return nil, false
		case <-ctx.Done():
			d.setLate(of)
			go func() {
				defer leave()
				d.discardLate(of, lines, unsent)
			}()
			return nil, false
		}
	}
}

// discardLate waits for an answer that nobody wants any more.
func (d *daemon) discardLate(of javaRun, lines <-chan string, unsent <-chan struct{}) {
	defer func() {
		d.players.mu.Lock()
		defer d.players.mu.Unlock()
		if d.players.late == of {
			d.players.late = javaRun{}
		}
	}()
	limit := time.After(lateLimit)
	for {
		select {
		case line := <-lines:
			if isListAnswer(line) {
				return
			}
		case <-unsent:
			return
		case <-limit:
			return
		case <-d.ops.base.Done():
			return
		}
	}
}

func (d *daemon) setLate(of javaRun) {
	d.players.mu.Lock()
	defer d.players.mu.Unlock()
	d.players.late = of
}

// owesList reports whether that Java has not answered yet to a list of ours that is
// not waited for any more.
func (d *daemon) owesList(of javaRun) bool {
	d.players.mu.Lock()
	defer d.players.mu.Unlock()
	return of != (javaRun{}) && d.players.late == of
}

var (
	listLine = regexp.MustCompile(`^There are (\d+) of a max of \d+ players online:(.*)$`)
	withUUID = regexp.MustCompile(` \([0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\)$`)
)

// listAnswer is parsePlayerList for a whole line of the log or the console. Chat begins
// with who writes it, so it never matches.
func listAnswer(line string) (names []string, ok bool) {
	l, ok := mcout.Parse(line)
	if !ok || !l.Server() {
		return nil, false
	}
	return parsePlayerList(l.Text)
}

// isListAnswer says whether a line of the console is the answer to list.
func isListAnswer(line string) bool {
	_, ok := listAnswer(line)
	return ok
}

// parsePlayerList reads the answer to list, without the prefix of the log. ok is
// whether it is one. If the names cannot be told apart, because one has a comma,
// they are nil. The names are as they came: see shownNames.
func parsePlayerList(line string) (names []string, ok bool) {
	m := listLine.FindStringSubmatch(line)
	if m == nil || withUUID.MatchString(m[2]) {
		return nil, false
	}
	if m[1] == "0" {
		return []string{}, true
	}
	names = strings.Split(strings.TrimPrefix(m[2], " "), ", ")
	if strconv.Itoa(len(names)) != m[1] {
		return nil, true
	}
	return names, true
}

// kickAnswer reads the answer to a kick: whether somebody was disconnected, if it can be told.
func kickAnswer(lines []string) (some, ok bool) {
	for _, line := range lines {
		l, parsed := mcout.Parse(line)
		if !parsed || !l.Server() {
			continue
		}
		if strings.HasPrefix(l.Text, "Kicked ") {
			return true, true
		}
		ok = ok || l.Text == "No player was found"
	}
	return false, ok
}

// shownNames makes names ready to be shown. They are nil if nothing is left of one.
func shownNames(names []string) []string {
	shown := slices.Clone(names)
	for i, name := range shown {
		if shown[i] = strings.TrimSpace(logs.Sanitize(name)); shown[i] == "" {
			return nil
		}
	}
	return shown
}
