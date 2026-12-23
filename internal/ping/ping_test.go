// SPDX-License-Identifier: GPL-3.0-only

package ping

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"
)

// server answers the first connection with what talk does.
func server(t *testing.T, network, addr string, talk func(net.Conn)) string {
	t.Helper()
	l, err := net.Listen(network, addr)
	if err != nil {
		t.Skip("cannot listen:", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		talk(c)
	}()
	t.Cleanup(func() { l.Close(); <-done })
	return l.Addr().String()
}

func varint(n uint64) []byte { return binary.AppendUvarint(nil, n) }

// packet is a whole status response.
func packet(json string) []byte {
	body := append([]byte{0}, varint(uint64(len(json)))...)
	body = append(body, json...)
	return append(varint(uint64(len(body))), body...)
}

// send ignores the request, sends data and keeps the connection open until the
// client leaves.
func send(data []byte) func(net.Conn) {
	return func(c net.Conn) {
		c.Write(data)
		io.Copy(io.Discard, c)
	}
}

func TestPing(t *testing.T) {
	const answer = `{"version":{"name":"26.3","protocol":1},"players":{"max":20,"online":3},"description":"hi"}`
	for _, tt := range [][2]string{{"tcp4", "127.0.0.1:0"}, {"tcp6", "[::1]:0"}} {
		t.Run(tt[0], func(t *testing.T) {
			var asked []byte
			done := make(chan struct{})
			addr := server(t, tt[0], tt[1], func(c net.Conn) {
				defer close(done)
				size := make([]byte, 1)
				for range 2 { // handshake and request
					io.ReadFull(c, size)
					body := make([]byte, size[0])
					io.ReadFull(c, body)
					asked = append(append(asked, size...), body...)
				}
				for _, b := range packet(answer) { // in as many pieces as possible
					c.Write([]byte{b})
				}
			})
			got, err := Do(t.Context(), addr)
			if want := (Result{Online: 3, Max: 20}); err != nil || got != want {
				t.Fatalf("%+v %v", got, err)
			}
			<-done
			host, port, _ := net.SplitHostPort(addr)
			var n uint16
			fmt.Sscan(port, &n)
			want := []byte{0, 0xff, 0xff, 0xff, 0xff, 0x0f, byte(len(host))}
			want = binary.BigEndian.AppendUint16(append(want, host...), n)
			want = append(append([]byte{byte(len(want) + 1)}, want...), 1, 1, 0)
			if !bytes.Equal(asked, want) {
				t.Errorf("asked % x, want % x", asked, want)
			}
		})
	}
}

func TestPingHostile(t *testing.T) {
	good := packet(`{"players":{"max":20,"online":3}}`)
	// It would take a minute: much longer than the limit below.
	slow := packet(`{"players":{"max":20,"online":3},"description":"` + strings.Repeat("x", 1200) + `"}`)
	for name, talk := range map[string]func(net.Conn){
		"2 GiB":            send(append(varint(2<<30), 0)),
		"too big":          send(varint(maxResponse + 1)),
		"endless length":   send(bytes.Repeat([]byte{0xff}, 100)),
		"cut":              func(c net.Conn) { io.ReadFull(c, make([]byte, 10)); c.Write(good[:len(good)-3]) },
		"stalled":          send(good[:len(good)-3]),
		"silent":           send(nil),
		"closed":           func(net.Conn) {},
		"empty packet":     send([]byte{0}),
		"other packet":     send([]byte{2, 1, 0}),
		"long string":      send([]byte{4, 0, 50, '{', '}'}),
		"2 GiB string":     send(append(append([]byte{6, 0}, varint(2<<30)...), 0)),
		"not JSON":         send(packet("hello")),
		"null":             send(packet("null")),
		"no players":       send(packet("{}")),
		"empty":            send(varint(0)),
		"good, but other":  send(append([]byte{good[0], 1}, good[2:]...)),
		"short string":     send(append([]byte{good[0], 0, good[2] - 1}, good[3:]...)),
		"no maximum":       send(packet(`{"players":{"online":3}}`)),
		"no count":         send(packet(`{"players":{"max":20}}`)),
		"negative":         send(packet(`{"players":{"max":20,"online":-1}}`)),
		"negative max":     send(packet(`{"players":{"max":-20,"online":1}}`)),
		"huge":             send(packet(`{"players":{"max":20,"online":99999999999}}`)),
		"wrong type":       send(packet(`{"players":{"max":20,"online":"3"}}`)),
		"one byte at time": func(c net.Conn) { trickle(c, slow[:len(slow)-1]) },
	} {
		t.Run(name, func(t *testing.T) {
			addr := server(t, "tcp", "127.0.0.1:0", talk)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			start := time.Now()
			got, err := Do(t.Context(), addr)
			took := time.Since(start)
			runtime.ReadMemStats(&after)
			if err == nil || got != (Result{}) {
				t.Errorf("%+v %v", got, err)
			}
			// Ten times the limit, which a loaded machine can take; what never ends
			// goes on for longer.
			if took > 10*timeout {
				t.Errorf("it took %v", took)
			}
			if n := after.TotalAlloc - before.TotalAlloc; n > 8<<20 {
				t.Errorf("it allocated %d bytes", n)
			}
		})
	}
}

func trickle(c net.Conn, data []byte) {
	for _, b := range data {
		if _, err := c.Write([]byte{b}); err != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestPingLargestAnswer(t *testing.T) {
	json := `{"players":{"max":1,"online":1},"favicon":"`
	json += strings.Repeat("x", maxResponse-len(json)-2-4) + `"}`
	if _, err := Do(t.Context(), server(t, "tcp", "127.0.0.1:0", send(packet(json)))); err != nil {
		t.Error(err)
	}
}

func TestPingCancelled(t *testing.T) {
	defer func(d time.Duration) { timeout = d }(timeout)
	timeout = time.Minute // so that only the cancel can end it soon
	ctx, cancel := context.WithCancel(t.Context())
	addr := server(t, "tcp", "127.0.0.1:0", func(c net.Conn) { cancel(); io.Copy(io.Discard, c) })
	start := time.Now()
	if _, err := Do(ctx, addr); err == nil {
		t.Error("no error")
	}
	if took := time.Since(start); took > timeout/2 {
		t.Errorf("it took %v", took)
	}
}

func TestPingNobody(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	for _, addr := range []string{l.Addr().String(), "", "127.0.0.1", "127.0.0.1:x", "127.0.0.1:99999"} {
		if _, err := Do(t.Context(), addr); err == nil {
			t.Errorf("%q: no error", addr)
		}
	}
}
