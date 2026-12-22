// SPDX-License-Identifier: GPL-3.0-only

package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// within fails the test if f takes long: what it reads must never block.
func within(t *testing.T, f func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("it blocks")
		return nil
	}
}

func wantProblem(t *testing.T, err error, key string) {
	t.Helper()
	var pe *ProblemError
	if !errors.As(err, &pe) || pe.Msg.Key != key {
		t.Errorf("got %v, want %s", err, key)
	}
}

// Whoever can write in the folder of the settings must not be able to make a
// reader of them hang or fill its memory: root reads them too, while a package
// is installed.
func TestLoadReadsOnlyARegularFile(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo.toml")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	zero := filepath.Join(dir, "zero.toml")
	if err := os.Symlink("/dev/zero", zero); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.toml")
	if err := os.Symlink(write(t, fullExample), link); err != nil {
		t.Fatal(err)
	}
	big := write(t, "# "+strings.Repeat("x", MaxFile)+"\n")
	for path, key := range map[string]string{
		fifo: "config.not_regular", "/dev/zero": "config.not_regular",
		zero: "config.symlink", link: "config.symlink", big: "config.too_big",
	} {
		err := within(t, func() error { _, _, err := Load(path); return err })
		wantProblem(t, err, key)
		if !strings.Contains(err.Error(), path) {
			t.Errorf("%s: %q does not say which file", path, err)
		}
		err = within(t, func() error { return setKnown(path, "", "server.memory", "2G") })
		wantProblem(t, err, key)

		s := Open(path, "")
		wantProblem(t, s.Problem(), key)
		if s.Current() != Default() {
			t.Errorf("%s: %+v", path, s.Current())
		}
	}

	folder := t.TempDir()
	_, _, err := Load(folder)
	if !errors.Is(err, syscall.EISDIR) {
		t.Errorf("a folder: %v", err)
	}
	if _, _, err := Load(write(t, fullExample)); err != nil {
		t.Errorf("a regular file: %v", err)
	}
}
