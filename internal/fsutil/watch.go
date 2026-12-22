// SPDX-License-Identifier: GPL-3.0-only

package fsutil

import (
	"syscall"

	"github.com/fsnotify/fsnotify"
)

// NewWatcher is fsnotify.NewWatcher without a process starting meanwhile. On macOS it
// makes a pipe and only then marks it close-on-exec, so a process started in between
// would keep that pipe.
func NewWatcher() (*fsnotify.Watcher, error) {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return fsnotify.NewWatcher()
}
