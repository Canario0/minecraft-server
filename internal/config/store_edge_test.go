package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/fsnotify/fsnotify"
)

func skipIfRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("file permissions do not apply to root")
	}
}

func openIn(t *testing.T, body string) (*Store, string, string) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	last := filepath.Join(dir, "last.toml")
	s, err := Open(p, last)
	if err != nil {
		t.Fatal(err)
	}
	return s, p, last
}

func TestReadErrorClearsWhenReadable(t *testing.T) {
	skipIfRoot(t)
	s, p, _ := openIn(t, fullExample)
	if err := os.Chmod(p, 0o000); err != nil {
		t.Fatal(err)
	}
	s.reload()
	var pe *ProblemError
	if err := s.Problem(); !errors.As(err, &pe) || pe.Msg.Key != "config.unreadable" {
		t.Fatalf("got %v, want a translatable read problem", err)
	}
	if s.Current().Server.Memory != "6G" {
		t.Error("settings changed on a read error")
	}
	// Same content again once readable: must not be skipped as "seen".
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	s.reload()
	if err := s.Problem(); err != nil {
		t.Fatalf("problem not cleared: %v", err)
	}
}

func TestWatchReloadsOnChmodWhileUnreadable(t *testing.T) {
	skipIfRoot(t)
	s, p, _ := openIn(t, fullExample)
	os.Chmod(p, 0o000)
	s.reload()
	os.Chmod(p, 0o644)

	events := make(chan fsnotify.Event, 1)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.watchLoop(ctx, events, make(chan error), func(Config) {}) }()
	defer func() { stop(); <-done }() // the loop may still be writing in the temp dir
	events <- fsnotify.Event{Name: p, Op: fsnotify.Chmod}
	waitFor(t, func() bool { return s.Problem() == nil })
}

func TestWatchLoopSurvivesOverflow(t *testing.T) {
	s, p, _ := openIn(t, fullExample)
	errs := make(chan error, 1)
	changed := make(chan Config, 1)
	done := make(chan error, 1)
	ctx, stop := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		done <- s.watchLoop(ctx, make(chan fsnotify.Event), errs, func(c Config) { changed <- c })
	}()
	defer func() { stop(); wg.Wait() }()

	body := strings.Replace(fullExample, "keep_days = 14", "keep_days = 2", 1)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	errs <- fsnotify.ErrEventOverflow
	if c := <-changed; c.Logs.KeepDays != 2 {
		t.Fatalf("got %+v", c.Logs)
	}
	select {
	case err := <-done:
		t.Fatalf("watch ended: %v", err)
	default:
	}
}

func TestWatchLoopReturnsOtherErrors(t *testing.T) {
	s, _, _ := openIn(t, fullExample)
	errs := make(chan error, 1)
	boom := errors.New("boom")
	errs <- boom
	err := s.watchLoop(t.Context(), make(chan fsnotify.Event), errs, func(Config) {})
	if !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}

func TestOpenReportsUnusableLastValid(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml") // missing
	last := filepath.Join(dir, "last.toml")
	os.WriteFile(last, []byte("[logs]\nkeep_days = \"x\"\n"), 0o644)
	s, err := Open(p, last)
	if err != nil {
		t.Fatal(err)
	}
	var le *LastValidError
	if err := s.Problem(); !errors.As(err, &le) {
		t.Fatalf("got %v, want a LastValidError", err)
	}
	if s.Current() != Default() {
		t.Errorf("expected defaults, got %+v", s.Current())
	}

	// A valid file replaces the settings and the copy, which clears the report.
	os.WriteFile(p, []byte(fullExample), 0o644)
	s.reload()
	if err := s.Problem(); err != nil {
		t.Fatalf("not cleared: %v", err)
	}
}

func TestMissingLastValidIsNotAProblem(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(filepath.Join(dir, "c.toml"), filepath.Join(dir, "none.toml"))
	if s.Problem() != nil {
		t.Fatalf("got %v", s.Problem())
	}
}

func TestPendingSaveRetriedWhileFileMissing(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	last := filepath.Join(dir, "state", "last.toml")
	os.WriteFile(p, []byte(fullExample), 0o644)
	s, _ := Open(p, last)
	var se *SaveError
	if !errors.As(s.Problem(), &se) {
		t.Fatalf("got %v", s.Problem())
	}
	os.Remove(p)
	os.Mkdir(filepath.Dir(last), 0o755)
	s.reload()
	if err := s.Problem(); err != nil {
		t.Fatalf("not retried: %v", err)
	}
}

func TestSaveErrorTextMatchesCatalogue(t *testing.T) {
	for _, e := range []error{
		saveFailed("/x", errors.New("disk full")),
		lastValidUnusable("/x", errors.New("bad")),
	} {
		var m interface{ Message() i18n.Message }
		if !errors.As(e, &m) || strings.Contains(e.Error(), "%!") || !strings.Contains(e.Error(), "/x") || m.Message().Key == e.Error() {
			t.Errorf("%q, %v", e, m)
		}
	}
}

func TestStoreConcurrentFinalState(t *testing.T) {
	s, p, _ := openIn(t, fullExample)
	ctx, stop := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); s.Watch(ctx, func(Config) {}) }()

	var readers sync.WaitGroup
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for j := 0; j < 200; j++ {
				_ = s.Current()
				_ = s.Problem()
			}
		}()
	}
	for i := 1; i <= 8; i++ {
		body := strings.Replace(fullExample, "keep_days = 14", "keep_days = "+string(rune('0'+i)), 1)
		os.WriteFile(p, []byte(body), 0o644)
	}
	final := strings.Replace(fullExample, "keep_days = 14", "keep_days = 99", 1)
	if err := os.WriteFile(p, []byte(final), 0o644); err != nil {
		t.Fatal(err)
	}
	readers.Wait()
	waitFor(t, func() bool { return s.Current().Logs.KeepDays == 99 && s.Problem() == nil })
	stop()
	wg.Wait()
}
