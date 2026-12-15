package fsutil

import (
	"syscall"

	"github.com/fsnotify/fsnotify"
)

// NewWatcher is fsnotify.NewWatcher, but a process that starts meanwhile gets
// nothing of it: on macOS it makes a pipe that can be inherited until it is marked
// close-on-exec.
func NewWatcher() (*fsnotify.Watcher, error) {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return fsnotify.NewWatcher()
}
