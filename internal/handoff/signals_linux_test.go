// SPDX-License-Identifier: GPL-3.0-only

package handoff

import (
	"os"
	"regexp"
	"strconv"
	"syscall"
	"testing"
)

// caught says whether this process has a handler for sig.
func caught(t *testing.T, sig syscall.Signal) bool {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	require(t, err == nil, "%v", err)
	m := regexp.MustCompile(`(?m)^SigCgt:\s*([0-9a-f]+)$`).FindSubmatch(status)
	require(t, m != nil, "no SigCgt in %s", status)
	set, err := strconv.ParseUint(string(m[1]), 16, 64)
	require(t, err == nil, "%v", err)
	return set&(1<<(sig-1)) != 0
}

// A handler could take the signal in a thread that exec ends, and it would be lost.
func TestNoHandlerDuringExec(t *testing.T) {
	s := Watch()
	for range 2 {
		require(t, s.suspend() == nil, "told to exit")
		for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
			require(t, !caught(t, sig), "%v has a handler", sig)
		}
		s.resume()
		for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
			require(t, caught(t, sig), "%v has no handler any more", sig)
		}
	}
	require(t, syscall.Kill(os.Getpid(), syscall.SIGTERM) == nil, "kill")
	<-s.Context().Done()
}
