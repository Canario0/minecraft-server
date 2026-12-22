// SPDX-License-Identifier: GPL-3.0-only

package testutil

import (
	"os"
	"runtime/pprof"
	"syscall"
	"testing"
	"time"
)

// Stuck fails the test for something that does not end, and leaves evidence:
// the stacks of every goroutine of the test, and those of the Go children among
// pids, which are sent a SIGQUIT. Any pid that is not a child of the test is skipped.
func Stuck(t testing.TB, what string, pids ...int) {
	t.Helper()
	pprof.Lookup("goroutine").WriteTo(os.Stderr, 2)
	quit := false
	for _, pid := range pids {
		if pid > 1 && ours(pid) && syscall.Kill(pid, syscall.SIGQUIT) == nil {
			quit = true
		}
	}
	if quit {
		time.Sleep(time.Second)
	}
	t.Fatalf("%s did not end", what)
}
