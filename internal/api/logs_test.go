// SPDX-License-Identifier: GPL-3.0-only

package api

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/logs"
)

const patience = 30 * time.Second

func (b *fakeBackend) Logs(ctx context.Context, before *logs.Cursor, q logs.Query, limit int) (logs.Page, error) {
	return b.logs(ctx, before, q, limit)
}

func (b *fakeBackend) Follow(ctx context.Context, from logs.Cursor, emit func(logs.Line) error) error {
	b.called("follow %+v", from)
	return b.follow(ctx, emit)
}

func (b *fakeBackend) SearchLogs(ctx context.Context, q logs.Query, emit func(logs.Line) error) error {
	b.called("search %+v", q)
	return b.follow(ctx, emit)
}

var oddLine = logs.Line{
	Text: "a\x1b[2J\x00\u2028<&>\ufffd \"ñ\"", Level: "WARN", By: "ana",
	At: logs.Cursor{File: "2026-12-13-1.log.gz", Offset: 1 << 40, ID: "5-x &=?"},
}

func TestLogs(t *testing.T) {
	var before *logs.Cursor
	var query logs.Query
	var limit int
	want := logs.Page{Lines: []logs.Line{oddLine}, Prev: &oddLine.At, Next: logs.Cursor{File: "latest.log"}}
	b := &fakeBackend{logs: func(_ context.Context, c *logs.Cursor, q logs.Query, n int) (logs.Page, error) {
		before, query, limit = c, q, n
		return want, nil
	}}
	c := Dial(serve(t, b).socket)
	for _, ask := range []*logs.Cursor{nil, {}, {File: "latest.log"}, &oddLine.At} {
		got, err := c.Logs(t.Context(), ask, 7)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, %v", got, err)
		}
		if !reflect.DeepEqual(before, ask) || query != (logs.Query{}) || limit != 7 {
			t.Errorf("asked for %+v, %+v, %d; want %+v", before, query, limit, ask)
		}
	}
	q := logs.Query{Text: "a&b=ñ", Level: "warn"}
	got, err := c.LogsMatching(t.Context(), &oddLine.At, q, 8)
	if err != nil || !reflect.DeepEqual(got, want) || *before != oddLine.At || query != q || limit != 8 {
		t.Errorf("got %+v, %v; asked for %+v, %+v, %d", got, err, before, query, limit)
	}
	if _, err := c.LogsMatching(t.Context(), nil, logs.Query{Level: "x"}, 9); err == nil || limit == 9 {
		t.Errorf("a bad query: %v", err)
	}
	b.logs = func(context.Context, *logs.Cursor, logs.Query, int) (logs.Page, error) {
		return logs.Page{}, logs.ErrStale
	}
	if _, err := c.Logs(t.Context(), nil, 1); err != logs.ErrStale {
		t.Errorf("got %v", err)
	}
}

func TestLogsBadRequests(t *testing.T) {
	b := &fakeBackend{
		logs: func(context.Context, *logs.Cursor, logs.Query, int) (logs.Page, error) {
			return logs.Page{}, errors.New("it got there")
		},
		follow: func(context.Context, func(logs.Line) error) error { return errors.New("it got there") },
	}
	s := serve(t, b)
	for path, want := range map[string]int{
		"/v1/logs?limit=x": 400, "/v1/logs": 400, "/v1/logs?limit=5&file=latest.log&offset=x": 400,
		"/v1/logs?limit=5&file=latest.log": 400, "/v1/logs/follow": 400, "/v1/logs/follow?file=latest.log&offset=1e3": 400,
		"/v1/logs?limit=5&file=latest.log&offset=0&id=%zz": 400,
	} {
		if resp, body := s.raw(t, "GET", path, "", nil); resp.StatusCode != want || !strings.Contains(body, "api.bad_request") {
			t.Errorf("%s: %d %s", path, resp.StatusCode, body)
		}
	}
}

// streams are the two methods that receive lines one by one.
var streams = map[string]func(*Client, context.Context, func(logs.Line) error) error{
	"follow": func(c *Client, ctx context.Context, emit func(logs.Line) error) error {
		return c.Follow(ctx, oddLine.At, emit)
	},
	"search": func(c *Client, ctx context.Context, emit func(logs.Line) error) error {
		return c.SearchLogs(ctx, logs.Query{Text: "a&b=ñ", Level: "warn"}, emit)
	},
}

func TestStreams(t *testing.T) {
	for name, ask := range streams {
		t.Run(name, func(t *testing.T) {
			b := &fakeBackend{}
			c := Dial(serve(t, b).socket)
			long := logs.Line{Text: strings.Repeat("\x01", 64<<10)} // the biggest in JSON
			sent := []logs.Line{oddLine, long, {Text: ""}}
			complete := map[string]error{"follow": ErrInterrupted}[name] // following has no end
			for _, tt := range []struct{ end, want error }{
				{nil, complete}, {logs.ErrStale, logs.ErrStale}, {logs.ErrBusy, &Error{Code: 200, Msgs: Messages(logs.ErrBusy)}},
				{errors.Join(logs.ErrBusy, errors.New("x")), &Error{Code: 200, Msgs: Messages(errors.Join(logs.ErrBusy, errors.New("x")))}},
			} {
				b.follow = func(_ context.Context, emit func(logs.Line) error) error {
					for _, l := range sent {
						if err := emit(l); err != nil {
							return err
						}
					}
					return tt.end
				}
				var got []logs.Line
				err := ask(c, t.Context(), func(l logs.Line) error { got = append(got, l); return nil })
				if !reflect.DeepEqual(err, tt.want) || !reflect.DeepEqual(got, sent) {
					t.Errorf("ending with %v: %d lines, %v", tt.end, len(got), err)
				}
			}
		})
	}
	b := &fakeBackend{follow: func(context.Context, func(logs.Line) error) error { return nil }}
	c := Dial(serve(t, b).socket)
	for _, ask := range streams {
		ask(c, t.Context(), nil)
	}
	want := map[string]bool{fmt.Sprintf("follow %+v", oddLine.At): true, "search {Text:a&b=ñ Level:warn}": true}
	for _, call := range b.seen() {
		if !want[call] {
			t.Errorf("got %s", call)
		}
	}
	if err := c.SearchLogs(t.Context(), logs.Query{Level: "x"}, nil); err == nil || len(b.seen()) != 2 {
		t.Errorf("a bad query: %v", err)
	}
}

func TestStreamEndsWhenTheClientStops(t *testing.T) {
	for name, ask := range streams {
		t.Run(name, func(t *testing.T) {
			ended := make(chan error, 1)
			b := &fakeBackend{follow: func(ctx context.Context, emit func(logs.Line) error) error {
				emit(oddLine)
				<-ctx.Done() // nothing else happens
				ended <- ctx.Err()
				return ctx.Err()
			}}
			c := Dial(serve(t, b).socket)
			enough := errors.New("enough")
			if err := ask(c, t.Context(), func(logs.Line) error { return enough }); err != enough {
				t.Errorf("got %v", err)
			}
			soon(t, ended)
			ctx, cancel := context.WithCancel(t.Context())
			if err := ask(c, ctx, func(logs.Line) error { cancel(); return nil }); err != context.Canceled {
				t.Errorf("got %v", err)
			}
			soon(t, ended)
		})
	}
}

// Looking for a page can take long too.
func TestPageEndsWhenTheClientStopsOrTheServerDoes(t *testing.T) {
	asked, ended := make(chan struct{}, 1), make(chan error, 1)
	b := &fakeBackend{logs: func(ctx context.Context, _ *logs.Cursor, _ logs.Query, _ int) (logs.Page, error) {
		asked <- struct{}{}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
		ended <- ctx.Err()
		return logs.Page{}, ctx.Err()
	}}
	s := serve(t, b)
	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-asked; cancel() }()
	if _, err := Dial(s.socket).Logs(ctx, nil, 1); err != context.Canceled {
		t.Errorf("got %v", err)
	}
	if err := soon(t, ended); err == nil {
		t.Error("it goes on without the client")
	}
	lost := make(chan error, 1)
	go func() { _, err := Dial(s.socket).Logs(context.Background(), nil, 1); lost <- err }()
	soon(t, asked)
	must(t, s.srv.Shutdown(t.Context()))
	if err := soon(t, ended); err == nil {
		t.Error("it goes on during the shutdown")
	}
	if err := soon(t, lost); err != ErrInterrupted { // so that it can ask again
		t.Errorf("the client gets %v", err)
	}
	if s.log.String() != "" {
		t.Errorf("log %q", s.log)
	}
}

func soon[T any](t *testing.T, c <-chan T) (v T) {
	t.Helper()
	select {
	case v = <-c:
	case <-time.After(patience):
		t.Fatal("it does not happen")
	}
	return v
}

// A client must know that it is connected although there are no lines.
func TestStreamAnswersAtOnce(t *testing.T) {
	b := &fakeBackend{follow: func(ctx context.Context, _ func(logs.Line) error) error { <-ctx.Done(); return ctx.Err() }}
	s := serve(t, b)
	conn := dialRaw(t, s, "/v1/logs/follow?file=&offset=0")
	conn.SetReadDeadline(time.Now().Add(patience))
	buf := make([]byte, 15)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "HTTP/1.1 200 OK" {
		t.Errorf("%q, %v", buf, err)
	}
}

// dialRaw sends a GET and does not read the answer.
func dialRaw(t *testing.T, s *service, path string) net.Conn {
	t.Helper()
	conn, err := net.Dial("unix", s.socket)
	must(t, err)
	t.Cleanup(func() { conn.Close() })
	_, err = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: x\r\n%s: %d\r\n\r\n", path, protocolHeader, Protocol)
	must(t, err)
	return conn
}

func TestShutdownEndsStreams(t *testing.T) {
	for name, idle := range map[string]bool{"idle": true, "stalled": false} {
		t.Run(name, func(t *testing.T) {
			following, ended := make(chan struct{}), make(chan error, 1)
			b := &fakeBackend{follow: func(ctx context.Context, emit func(logs.Line) error) (err error) {
				close(following)
				for !idle && err == nil {
					err = emit(logs.Line{Text: strings.Repeat("x", 60<<10)})
				}
				<-ctx.Done()
				ended <- err
				return ctx.Err()
			}}
			s := serve(t, b)
			lost := make(chan error, 1)
			if idle {
				go func() { lost <- Dial(s.socket).Follow(context.Background(), logs.Cursor{}, nil) }()
			} else {
				dialRaw(t, s, "/v1/logs/follow?file=&offset=0")
			}
			soon(t, following)
			if !idle {
				time.Sleep(100 * time.Millisecond) // until the socket is full; sooner is also valid
			}
			start := time.Now()
			ctx, cancel := context.WithTimeout(t.Context(), patience)
			defer cancel()
			if err := s.srv.Shutdown(ctx); err != nil || time.Since(start) > 3*time.Second {
				t.Errorf("%v after %v", err, time.Since(start))
			}
			soon(t, ended)
			if idle {
				if err := soon(t, lost); err != ErrInterrupted {
					t.Errorf("the client gets %v", err)
				}
			}
		})
	}
}

func TestPanicInAStream(t *testing.T) {
	b := &fakeBackend{follow: func(_ context.Context, emit func(logs.Line) error) error { emit(oddLine); panic("boom") }}
	s := serve(t, b)
	n := 0
	err := Dial(s.socket).Follow(t.Context(), logs.Cursor{}, func(logs.Line) error { n++; return nil })
	if err != ErrInterrupted || n != 1 || !strings.Contains(s.log.String(), "boom") {
		t.Errorf("%d lines, %v, log %q", n, err, s.log)
	}
}

// Someone who does not read costs the service no memory, and misses nothing.
func TestSlowFollower(t *testing.T) {
	dir := shortDir(t)
	must(t, os.Mkdir(filepath.Join(dir, "logs"), 0o755))
	f, err := os.Create(filepath.Join(dir, "logs", "latest.log"))
	must(t, err)
	defer f.Close()
	b := &fakeBackend{follow: func(ctx context.Context, emit func(logs.Line) error) error {
		return logs.FollowUntil(ctx, nil, dir, logs.Cursor{}, emit)
	}}
	c := Dial(serve(t, b).socket)
	const chunks, perChunk = 60, 1000 // 1 MB each
	write := func() {
		text := strings.Repeat(strings.Repeat("x", 999)+"\n", perChunk)
		for range chunks {
			_, err := io.WriteString(f, text)
			must(t, err)
		}
	}
	heap := func() int64 {
		runtime.GC()
		var s runtime.MemStats
		runtime.ReadMemStats(&s)
		return int64(s.HeapAlloc)
	}
	_, err = io.WriteString(f, "first\n")
	must(t, err)
	before := heap()
	n := 0
	err = c.Follow(t.Context(), logs.Cursor{}, func(l logs.Line) error {
		if n == 0 {
			write()
			for range 10 {
				time.Sleep(20 * time.Millisecond)
				if grown := heap() - before; grown > 10<<20 {
					t.Errorf("it uses %d bytes", grown)
				}
			}
		}
		if n++; n == chunks*perChunk+1 {
			return io.EOF
		}
		return nil
	})
	if err != io.EOF {
		t.Errorf("%d lines, %v", n, err)
	}
}

// When the service goes away a line can be left halfway.
func TestHalfALineIsAnInterruption(t *testing.T) {
	ask := map[string]func(*Client, context.Context, func(logs.Line) error) error{
		"setup": func(c *Client, ctx context.Context, emit func(logs.Line) error) error {
			return c.Setup(ctx, SetupRequest{}, func(Progress) { emit(logs.Line{}) })
		},
	}
	maps.Copy(ask, streams)
	whole := map[string]string{"setup": `{"step":{"key":"x"}}`}
	for name, ask := range ask {
		for _, declared := range []int{0, 1000} { // whether it can be told that something is missing
			socket := filepath.Join(shortDir(t), "s")
			l, err := net.Listen("unix", socket)
			must(t, err)
			defer l.Close()
			go func() {
				c, err := l.Accept()
				if err != nil {
					return
				}
				defer c.Close()
				http.ReadRequest(bufio.NewReader(c))
				fmt.Fprintf(c, "HTTP/1.1 200 OK\r\n%s: %d\r\n", protocolHeader, Protocol)
				if declared > 0 {
					fmt.Fprintf(c, "Content-Length: %d\r\n", declared)
				}
				fmt.Fprintf(c, "\r\n%s\n{\"li", cmp.Or(whole[name], `{"line":{}}`))
			}()
			n := 0
			err = ask(Dial(socket), t.Context(), func(logs.Line) error { n++; return nil })
			if err != ErrInterrupted || n != 1 {
				t.Errorf("%s %d: %d lines and %v", name, declared, n, err)
			}
		}
	}
}
