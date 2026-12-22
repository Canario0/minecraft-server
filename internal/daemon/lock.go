// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"errors"
	"net/http"
	"os"
	"syscall"

	"github.com/Canario0/minecraft-server/internal/api"
)

// lock takes the lock that makes this the only service with that state. It lasts
// as long as the file is open. The file is never deleted: somebody could be
// waiting on the old one while another process locks a new one.
func lock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, cannotUse(path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, api.Fail(http.StatusConflict, "daemon.locked", path)
		}
		return nil, cannotUse(path, err)
	}
	return f, nil
}
