// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/instance"
)

func TestWaitForLateEnds(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("late.txt", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := waitForLate(50 * time.Millisecond); err == nil {
		t.Fatal("waitForLate returned nil with late.txt still there")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("waitForLate took %v", took)
	}
}

func TestWaitForLateSeesTheFileGo(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("late.txt", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(20*time.Millisecond, func() { os.Remove("late.txt") })
	if err := waitForLate(5 * time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestFakeGameSaves(t *testing.T) {
	t.Chdir(t.TempDir())
	var b strings.Builder
	output = &b
	t.Cleanup(func() { output = os.Stdout })

	saveAll()
	if v, err := instance.WorldVersion("."); err != nil || v != "" {
		t.Fatalf("without FAKE_GAME: %q, %v", v, err)
	}
	t.Setenv("FAKE_GAME", "26.4")
	saveAll()
	if v, err := instance.WorldVersion("."); err != nil || v != "26.4" {
		t.Fatalf("got %q, %v", v, err)
	}
	if !strings.HasSuffix(b.String(), "Saved the game\n") {
		t.Errorf("output %q", b.String())
	}
}
