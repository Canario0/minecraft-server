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
	"github.com/Canario0/minecraft-server/internal/roster"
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
	answer *api.Players // valid once done is closed, as who
	who    []roster.Entry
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
	players, _ := d.playingNow(of)
	return players
}

// playingNow is playersNow with the account of each, or nil if it is not known who they are.
func (d *daemon) playingNow(of javaRun) (*api.Players, []roster.Entry) {
	if of == (javaRun{}) {
		return nil, nil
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
		return nil, nil
	}
	return q.answer, q.who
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
		q.who = []roster.Entry{}
		return
	}
	if q.who, _ = d.list(ctx, q.of); q.who == nil {
		q.answer.Names = nil
		return
	}
	q.answer.Online = len(q.who) // it is newer
	for _, e := range q.who {
		q.answer.Names = append(q.answer.Names, e.Name)
	}
}

// list returns who plays, or nil if they cannot be told apart, and whether Minecraft has
// answered in time. It asks for the accounts too, as without them the names have the prefix of
// their team.
func (d *daemon) list(ctx context.Context, of javaRun) (who []roster.Entry, answered bool) {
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
	line, _ := d.gameCommand("list uuids") // without the manifest, the short name serves too
	lines, leave := d.sup.Subscribe()
	unsent := make(chan struct{}) // closed if Minecraft will never read it
	go func() {                   // it can wait for longer than ctx
		// ErrNotSent wraps ErrNotReading but will never be read.
		if err := d.sup.Send(line); err != nil && (!errors.Is(err, supervisor.ErrNotReading) || errors.Is(err, supervisor.ErrNotSent)) {
			close(unsent)
		}
	}()
	for {
		select {
		case line := <-lines:
			if who, ok := listAnswer(line); ok {
				leave()
				return who, true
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
	withUUID = regexp.MustCompile(` (.+?) \(([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})\)(?:,|$)`)
)

// listAnswer is parsePlayerList for a whole line of the log or the console. Chat begins
// with who writes it, so it never matches.
func listAnswer(line string) (who []roster.Entry, ok bool) {
	l, ok := mcout.Parse(line)
	if !ok || !l.Server() {
		return nil, false
	}
	return parsePlayerList(l.Text)
}

// isListAnswer says whether a line of the console is the answer to list uuids.
func isListAnswer(line string) bool {
	_, ok := listAnswer(line)
	return ok
}

// parsePlayerList reads the answer to list uuids, without the prefix of the log. ok is
// whether it is one: that to list only passes for it when nobody plays. If the players
// cannot be told apart, they are nil. The names are ready to be shown.
func parsePlayerList(line string) (who []roster.Entry, ok bool) {
	m := listLine.FindStringSubmatch(line)
	if m == nil {
		return nil, false
	}
	if m[1] == "0" {
		return []roster.Entry{}, true
	}
	for _, p := range withUUID.FindAllStringSubmatch(m[2], -1) {
		who = append(who, roster.Entry{UUID: p[2], Name: strings.TrimSpace(logs.Sanitize(p[1]))})
	}
	if strconv.Itoa(len(who)) != m[1] || slices.ContainsFunc(who, func(e roster.Entry) bool { return e.Name == "" }) {
		return nil, who != nil
	}
	return who, true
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
