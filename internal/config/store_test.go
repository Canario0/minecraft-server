package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStoreKeepsLastValid(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	last := filepath.Join(dir, "state", "last-valid.toml")
	os.Mkdir(filepath.Dir(last), 0o755)
	if err := os.WriteFile(p, []byte(fullExample), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := Open(p, last)
	if err != nil {
		t.Fatal(err)
	}
	if s.Current().Server.Memory != "6G" || s.Problem() != nil {
		t.Fatalf("%+v %v", s.Current(), s.Problem())
	}

	broken := strings.Replace(fullExample, "keep_days = 14", "keep_days = \"x\"", 1)
	if err := os.WriteFile(p, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	changed := make(chan Config, 4)
	done := make(chan error, 1)
	wctx, stop := context.WithCancel(t.Context())
	go func() { done <- s.Watch(wctx, func(c Config) { changed <- c }) }()
	waitFor(t, func() bool { return s.Problem() != nil })
	stop()
	<-done
	if s.Current().Logs.KeepDays != 14 {
		t.Errorf("current changed to %+v", s.Current())
	}
	if len(changed) != 0 {
		t.Error("onChange fired for a broken file")
	}

	// A new store with the file still broken starts from the saved copy.
	s2, err := Open(p, last)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Current().Server.Memory != "6G" || s2.Problem() == nil {
		t.Fatalf("%+v %v", s2.Current(), s2.Problem())
	}
}

func TestStoreMissingFile(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "config.toml"), filepath.Join(dir, "last.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Current() != Default() || s.Problem() != nil {
		t.Fatalf("%+v %v", s.Current(), s.Problem())
	}
}

func TestStoreIgnored(t *testing.T) {
	p := write(t, "nope = 1\n")
	s, err := Open(p, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Ignored(); !slices.Equal(got, []string{"nope"}) {
		t.Fatalf("ignored %q", got)
	}
	// An invalid file keeps those of the last valid one.
	if err := os.WriteFile(p, []byte("nope = 1\nother = 1\n[server]\nmemory = 5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.Reload()
	if got := s.Ignored(); s.Problem() == nil || !slices.Equal(got, []string{"nope"}) {
		t.Fatalf("ignored %q, problem %v", got, s.Problem())
	}
	// Without a file there is nothing to ignore.
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	s.Reload()
	if got := s.Ignored(); got != nil {
		t.Fatalf("ignored %q", got)
	}
}

func TestWatchSeesRenameSave(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(p, []byte(fullExample), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Open(p, filepath.Join(dir, "last.toml"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	changed := make(chan Config, 8)
	done := make(chan error, 1)
	ready := make(chan struct{})
	s.watching = func() { close(ready) }
	go func() { done <- s.Watch(ctx, func(c Config) { changed <- c }) }()
	<-ready // kqueue (macOS) cannot report a rename that happens before this

	// Save the way vim does: write a new file, rename it over the old one.
	tmp := filepath.Join(dir, ".config.toml.swp")
	body := strings.Replace(fullExample, "keep_days = 14", "keep_days = 3", 1)
	if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, p); err != nil {
		t.Fatal(err)
	}

	select {
	case c := <-changed:
		if c.Logs.KeepDays != 3 {
			t.Fatalf("got %+v", c.Logs)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no change seen")
	}
	select {
	case <-changed:
		t.Fatal("onChange fired twice")
	case <-time.After(600 * time.Millisecond):
	}
	if s.Current().Logs.KeepDays != 3 {
		t.Errorf("current: %+v", s.Current().Logs)
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestWatchRecoversAfterFix(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(p, []byte("[logs]\nkeep_days = \"x\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Open(p, filepath.Join(dir, "last.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Problem() == nil {
		t.Fatal("expected a problem")
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	changed := make(chan Config, 8)
	watched := make(chan struct{})
	go func() { defer close(watched); s.Watch(ctx, func(c Config) { changed <- c }) }()
	defer func() { stop(); <-watched }() // it may still be writing in the temp dir

	if err := os.WriteFile(p, []byte("[logs]\nkeep_days = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-changed:
		if c.Logs.KeepDays != 2 {
			t.Fatalf("got %+v", c.Logs)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no change seen")
	}
	if s.Problem() != nil {
		t.Errorf("problem not cleared: %v", s.Problem())
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func TestStoreReportsUnsavedLastValid(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	last := filepath.Join(dir, "state", "last.toml") // directory does not exist yet
	if err := os.WriteFile(p, []byte(fullExample), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Open(p, last)
	if err != nil {
		t.Fatal(err)
	}
	if s.Current().Server.Memory != "6G" {
		t.Errorf("settings not applied: %+v", s.Current())
	}
	var se *SaveError
	if err := s.Problem(); !errors.As(err, &se) {
		t.Fatalf("got %v, want a SaveError", err)
	}
	var pe *ProblemError
	if errors.As(s.Problem(), &pe) {
		t.Error("a save failure must not look like an ignored file")
	}

	// Once the copy can be written, the warning clears without any edit.
	if err := os.Mkdir(filepath.Dir(last), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	watched := make(chan struct{})
	go func() { defer close(watched); s.Watch(ctx, func(Config) {}) }()
	defer func() { stop(); <-watched }()
	waitFor(t, func() bool { return s.Problem() == nil })
	if _, _, err := Load(last); err != nil {
		t.Errorf("copy not written: %v", err)
	}
}

func TestProblemKeepsBothKinds(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	last := filepath.Join(dir, "state", "last.toml")
	os.WriteFile(p, []byte(fullExample), 0o644)
	s, _ := Open(p, last)
	os.WriteFile(p, []byte("[logs]\nkeep_days = \"x\"\n"), 0o644)
	s.reload()
	var se *SaveError
	var pe *ProblemError
	if err := s.Problem(); !errors.As(err, &se) || !errors.As(err, &pe) {
		t.Fatalf("got %v, want both kinds", err)
	}
}
