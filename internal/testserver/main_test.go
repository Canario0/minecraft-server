package main

import (
	"os"
	"testing"
	"time"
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
