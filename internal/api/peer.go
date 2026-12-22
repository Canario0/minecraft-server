// SPDX-License-Identifier: GPL-3.0-only

package api

import (
	"context"
	"errors"
	"net"
	"os/user"
	"strconv"
)

type peerKey struct{}

// peer is who the kernel says that opened a connection.
type peer struct {
	uid uint32
	err error
}

// withPeer is an http.Server.ConnContext. It runs in the loop that accepts
// connections, so it leaves looking up the name for later.
func withPeer(ctx context.Context, c net.Conn) context.Context {
	uid, err := peerUID(c)
	return context.WithValue(ctx, peerKey{}, peer{uid, err})
}

func peerUID(c net.Conn) (uint32, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, errors.New("not a Unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var uid uint32
	var sockErr error
	err = raw.Control(func(fd uintptr) { uid, sockErr = socketPeer(int(fd)) })
	return uid, errors.Join(err, sockErr)
}

// accountName returns the name of an account, or its number if it has none.
func accountName(uid uint32) string {
	id := strconv.FormatUint(uint64(uid), 10)
	if u, err := user.LookupId(id); err == nil && u.Username != "" {
		return u.Username
	}
	return id
}
