package api

import (
	"context"
	"net"
	"net/http"
	"time"
)

// arrivalLimit is how long Drain waits for the request of who has connected.
const arrivalLimit = 500 * time.Millisecond

// Drain ends a server of NewServer that does not accept connections any more, like its
// Shutdown and, when ctx ends, its Close. But Shutdown drops the request of who has
// connected and not been read yet, and this answers it.
func Drain(ctx context.Context, srv *http.Server) error {
	h := srv.Handler.(*handler)
	for end := time.Now().Add(arrivalLimit); !h.allArrived() && time.Now().Before(end) && ctx.Err() == nil; {
		time.Sleep(time.Millisecond)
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
