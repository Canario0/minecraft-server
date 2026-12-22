// SPDX-License-Identifier: GPL-3.0-only

package fsutil

import (
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
)

// opened lists the descriptors from 3 to 30 that a new process has.
func opened(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("/bin/sh", "-c", "for i in $(seq 3 30); do (: <&$i) 2>/dev/null && echo $i; done; true").Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// A process that starts while a watcher is made gets nothing of it. On macOS
// fsnotify makes a pipe that is inheritable for a moment.
func TestWatcherIsNotInherited(t *testing.T) {
	before := opened(t)
	var stop atomic.Bool
	var making sync.WaitGroup
	making.Go(func() {
		for !stop.Load() {
			if w, err := NewWatcher(); err == nil {
				w.Close()
			}
		}
	})
	defer func() { stop.Store(true); making.Wait() }()
	for range 200 {
		if now := opened(t); now != before {
			t.Fatalf("it has %q, it had %q", now, before)
		}
	}
}
