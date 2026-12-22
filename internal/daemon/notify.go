// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"net"
	"os"
)

// notify tells systemd about a change in this service, if it is listening.
func notify(state string) error {
	name := os.Getenv("NOTIFY_SOCKET")
	if name == "" {
		return nil
	}
	// Package net understands the leading @ of abstract names.
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: name, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.Write([]byte(state))
	return err
}
