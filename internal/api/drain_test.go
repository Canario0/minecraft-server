// SPDX-License-Identifier: GPL-3.0-only

package api

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// Whoever has connected gets an answer, also if the request comes later.
func TestDrainAnswersWhoHasConnected(t *testing.T) {
	s := serve(t, &fakeBackend{})
	var conns []net.Conn
	for range 20 {
		c, err := net.Dial("unix", s.socket)
		must(t, err)
		defer c.Close()
		conns = append(conns, c)
	}
	h := s.srv.Handler.(*handler)
	for end := time.Now().Add(patience); ; time.Sleep(time.Millisecond) {
		h.mu.Lock()
		n := len(h.conns)
		h.mu.Unlock()
		if n == len(conns) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("they are not accepted")
		}
	}
	drained := make(chan error, 1)
	go func() { drained <- Drain(t.Context(), s.srv) }()
	for i, c := range conns {
		time.Sleep(5 * time.Millisecond)
		fmt.Fprintf(c, "GET /v1/status HTTP/1.1\r\nHost: x\r\nConnection: close\r\n%s: %d\r\n\r\n", protocolHeader, Protocol)
		c.SetReadDeadline(time.Now().Add(patience))
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		if _, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != 200 {
			t.Errorf("%d: %d %v", i, resp.StatusCode, err)
		}
	}
	must(t, <-drained)
}

func TestDrainDoesNotWaitForSilentClients(t *testing.T) {
	s := serve(t, &fakeBackend{})
	c, err := net.Dial("unix", s.socket)
	must(t, err)
	defer c.Close()
	for _, answered := range []net.Conn{dialRaw(t, s, "/v1/status"), dialRaw(t, s, "/v1/logs/follow")} {
		answered.SetReadDeadline(time.Now().Add(patience))
		if _, err := answered.Read(make([]byte, 1)); err != nil && err != io.EOF {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	begin := time.Now()
	Drain(ctx, s.srv)
	// It gives up with ctx; the clients would keep it for ever.
	if took := time.Since(begin); took > 10*time.Second {
		t.Errorf("it took %v", took)
	}
}

func TestDrainWithAnUnexpectedHandler(t *testing.T) {
	srv := &http.Server{Handler: http.NotFoundHandler()}
	if err := Drain(t.Context(), srv); err == nil {
		t.Error("it did not fail")
	}
}
