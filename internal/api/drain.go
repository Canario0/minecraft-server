// SPDX-License-Identifier: GPL-3.0-only

package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

// arrivalLimit is how long Drain waits for the request of who has connected.
const arrivalLimit = 500 * time.Millisecond

var errUnexpectedHandler = errors.New("api: server was not made by NewServer")

// Drain ends a server of NewServer that does not accept connections any more, like its
// Shutdown and, when ctx ends, its Close. But Shutdown drops the request of who has
// connected and not been read yet, and this answers it.
func Drain(ctx context.Context, srv *http.Server) error {
	h, ok := srv.Handler.(*handler)
	if !ok {
		return errUnexpectedHandler
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	arrival := time.NewTimer(arrivalLimit)
	defer arrival.Stop()
wait:
	for !h.allArrived() {
		select {
		case <-tick.C:
		case <-arrival.C:
			break wait
		case <-ctx.Done():
			break wait
		}
	}
	err := srv.Shutdown(ctx)
	if err != nil {
		srv.Close()
	}
	return err
}

// allArrived reports whether the request of every connection is being answered.
func (h *handler) allArrived() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	// One that has finished is active for a moment, so this can be false then.
	for _, st := range h.conns {
		if st == http.StateNew {
			return false
		}
	}
	return len(h.conns) == h.running
}

// connState is the http.Server.ConnState.
func (h *handler) connState(c net.Conn, st http.ConnState) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch st {
	case http.StateNew, http.StateActive:
		h.conns[c] = st
	default:
		delete(h.conns, c)
	}
}
