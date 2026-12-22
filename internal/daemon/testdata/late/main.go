// SPDX-License-Identifier: GPL-3.0-only

// Command late is a mcsctl that takes its time to start after a handoff: it creates the
// file LATE_BEGUN and, once there is a LATE_GO, it becomes the program LATE_REAL. In a
// check it becomes it at once. So the tests can do things while nobody is in charge.
package main

import (
	"fmt"
	"os"
	"slices"
	"syscall"
	"time"
)

func main() {
	if !slices.Contains(os.Args, "--check") {
		if err := os.WriteFile(os.Getenv("LATE_BEGUN"), nil, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "late:", err)
		}
		for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(time.Millisecond) {
			if _, err := os.Stat(os.Getenv("LATE_GO")); err == nil {
				break
			}
		}
	}
	// With its own name, so that the next handoff looks in the same place.
	err := syscall.Exec(os.Getenv("LATE_REAL"), os.Args, os.Environ())
	fmt.Fprintln(os.Stderr, "late:", err)
	os.Exit(1)
}
