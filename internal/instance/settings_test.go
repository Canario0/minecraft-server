// SPDX-License-Identifier: GPL-3.0-only

package instance

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

func TestBaseline(t *testing.T) {
	dir := t.TempDir()
	if err := ApplyBaseline(dir, false, false); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"white-list": "true", "enforce-whitelist": "true", "enable-rcon": "false",
		"enable-query": "false", "hide-online-players": "true",
		"enforce-secure-profile": "false", "op-permission-level": "2",
	}
	for k, v := range want {
		if got, err := Property(dir, k); err != nil || got != v {
			t.Errorf("%s = %q, %v; want %q", k, got, err, v)
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, "server.properties"))
	if n := len(parseMust(t, data)); n != len(want) {
		t.Errorf("%d keys, want only the %d of the baseline", n, len(want))
	}
}

func TestBaselineKeepsExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.properties")
	os.WriteFile(path, []byte("motd=mine\n"), 0o644)
	if err := ApplyBaseline(dir, false, false); !errors.Is(err, os.ErrExist) {
		t.Fatalf("err = %v, want ErrExist", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "motd=mine\n" {
		t.Errorf("file changed: %q", data)
	}
}

func parseMust(t *testing.T, data []byte) map[string]string {
	t.Helper()
	p, err := parseProperties(data)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBaselineErrorsAreTranslatable(t *testing.T) {
	err := ApplyBaseline(filepath.Join(t.TempDir(), "missing"), false, false)
	var m interface{ Message() i18n.Message }
	if !errors.As(err, &m) || m.Message().Key != "instance.cannot_write" {
		t.Fatalf("err = %T %v", err, err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Error("cause lost")
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, e := range entries {
		all = append(all, e.Name())
	}
	return all
}

func wantBaseline(t *testing.T, dir string) {
	t.Helper()
	if data, err := os.ReadFile(filepath.Join(dir, "server.properties")); err != nil || string(data) != baseline {
		t.Errorf("server.properties is %q, %v", data, err)
	}
	if got := names(t, dir); len(got) != 1 {
		t.Errorf("the folder has %q", got)
	}
}

// TestBaselineVictim is the process that TestBaselineKilled kills.
func TestBaselineVictim(t *testing.T) {
	stage, dir := os.Getenv("BASELINE_STAGE"), os.Getenv("BASELINE_DIR")
	if stage == "" {
		t.Skip("only for TestBaselineKilled")
	}
	atStep = func(s string) {
		if s == stage {
			syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
	}
	t.Fatalf("not killed: %v", ApplyBaseline(dir, false, false))
}

func TestBaselineKilled(t *testing.T) {
	for stage, placed := range map[string]bool{"created": false, "written": false, "placed": true} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			cmd := exec.Command(os.Args[0], "-test.run=^TestBaselineVictim$")
			cmd.Env = append(os.Environ(), "BASELINE_STAGE="+stage, "BASELINE_DIR="+dir)
			out, _ := cmd.CombinedOutput()
			if ws := cmd.ProcessState.Sys().(syscall.WaitStatus); ws.Signal() != syscall.SIGKILL {
				t.Fatalf("it was not killed: %v\n%s", cmd.ProcessState, out)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			leftovers := 0
			for _, e := range entries {
				if IsLeftover(e) {
					leftovers++
				} else if e.Name() != "server.properties" {
					t.Errorf("unexpected %s", e.Name())
				}
			}
			if leftovers != 1 {
				t.Errorf("%d leftovers in %q", leftovers, names(t, dir))
			}
			data, err := os.ReadFile(filepath.Join(dir, "server.properties"))
			if placed {
				if err != nil || string(data) != baseline {
					t.Errorf("%q, %v", data, err)
				}
				return
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("server.properties is there: %q, %v", data, err)
			}
			if err := ApplyBaseline(dir, false, false); err != nil {
				t.Fatal(err)
			}
			wantBaseline(t, dir)
		})
	}
}

func TestBaselineWithoutHardLinks(t *testing.T) {
	noLink := func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.EPERM} }
	defer func(l, r func(string, string) error) { link, renameNew = l, r }(link, renameNew)
	link = noLink

	dir := t.TempDir()
	if err := ApplyBaseline(dir, false, false); err != nil {
		t.Fatal(err)
	}
	wantBaseline(t, dir)

	// The file appears at the last moment.
	dir = t.TempDir()
	path := filepath.Join(dir, "server.properties")
	link = func(a, b string) error {
		os.WriteFile(path, []byte("motd=mine\n"), 0o644)
		return noLink(a, b)
	}
	if err := ApplyBaseline(dir, false, false); !errors.Is(err, os.ErrExist) {
		t.Errorf("err = %v, want ErrExist", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "motd=mine\n" || len(names(t, dir)) != 1 {
		t.Errorf("%q in %q", data, names(t, dir))
	}

	// Nothing works: there must be no file rather than a doubtful one.
	link, renameNew = noLink, noLink
	dir = t.TempDir()
	if err := ApplyBaseline(dir, false, false); !errors.Is(err, syscall.EPERM) {
		t.Errorf("err = %v", err)
	}
	if got := names(t, dir); len(got) != 0 {
		t.Errorf("left %q", got)
	}
}

func TestBaselineAppearsAtTheLastMoment(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.properties")
	atStep = func(s string) {
		if s == "written" {
			os.WriteFile(path, []byte("motd=mine\n"), 0o644)
		}
	}
	defer func() { atStep = nil }()
	if err := ApplyBaseline(dir, false, false); !errors.Is(err, os.ErrExist) {
		t.Errorf("err = %v, want ErrExist", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "motd=mine\n" || len(names(t, dir)) != 1 {
		t.Errorf("%q in %q", data, names(t, dir))
	}
}

func TestBaselineKeepsADanglingLink(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("nowhere", filepath.Join(dir, "server.properties")); err != nil {
		t.Fatal(err)
	}
	if err := ApplyBaseline(dir, false, false); !errors.Is(err, os.ErrExist) {
		t.Errorf("err = %v, want ErrExist", err)
	}
}

func TestBaselineIsOnDisk(t *testing.T) {
	dir := t.TempDir()
	var steps []string
	defer func(f func(*os.File) error, d func(string) error) { syncFile, syncFolder, atStep = f, d, nil }(syncFile, syncFolder)
	syncFile = func(f *os.File) error { steps = append(steps, "sync file"); return f.Sync() }
	syncFolder = func(dir string) error { steps = append(steps, "sync folder"); return fsutil.SyncDir(dir) }
	atStep = func(s string) { steps = append(steps, s) }
	if err := ApplyBaseline(dir, false, false); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(steps, ", "), "created, sync file, written, placed, sync folder"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestBaselineAtTheSameTime(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { ApplyBaseline(dir, false, false) })
	}
	wg.Wait()
	wantBaseline(t, dir)
}

func TestIsLeftover(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"server.properties", "server.properties.tmp", ".server.properties", "world"} {
		os.WriteFile(filepath.Join(dir, name), nil, 0o644)
	}
	os.Mkdir(filepath.Join(dir, tempPrefix+"1"), 0o755) // not a file, so not ours
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if IsLeftover(e) {
			t.Errorf("%s", e.Name())
		}
	}
}

// An open server lets in anybody who has its address; the rest stays private.
func TestBaselineOpen(t *testing.T) {
	dir := t.TempDir()
	if err := ApplyBaseline(dir, true, false); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"white-list": "false", "enforce-whitelist": "false", "enable-rcon": "false",
		"enable-query": "false", "hide-online-players": "true",
		"enforce-secure-profile": "false", "op-permission-level": "2",
	}
	for k, v := range want {
		if got, err := Property(dir, k); err != nil || got != v {
			t.Errorf("%s = %q, %v; want %q", k, got, err, v)
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, "server.properties"))
	if n := len(parseMust(t, data)); n != len(want) {
		t.Errorf("%d keys, want %d", n, len(want))
	}
}

// A hardcore server says so before Minecraft creates its world; the rest stays as it is.
func TestBaselineHardcore(t *testing.T) {
	for _, open := range []bool{false, true} {
		dir := t.TempDir()
		if err := ApplyBaseline(dir, open, true); err != nil {
			t.Fatal(err)
		}
		plain := t.TempDir()
		if err := ApplyBaseline(plain, open, false); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(filepath.Join(dir, "server.properties"))
		want, _ := os.ReadFile(filepath.Join(plain, "server.properties"))
		if string(got) != string(want)+"hardcore=true\n" {
			t.Errorf("open %v: %q", open, got)
		}
		if v, err := Property(plain, "hardcore"); err != nil || v != "" {
			t.Errorf("without it: %q, %v", v, err)
		}
	}
}

func TestFoundServer(t *testing.T) {
	server, m := newServer(t, "26.3", "26.3", "")
	broken := t.TempDir()
	write(t, filepath.Join(broken, "mcsctl.json"), []byte("{"))
	for _, tt := range []struct {
		name, dir, want string
		manifest        Manifest
	}{
		{"missing", filepath.Join(t.TempDir(), "server"), "new", Manifest{}},
		{"empty", t.TempDir(), "new", Manifest{}},
		{"what a killed setup leaves", func() string {
			dir := t.TempDir()
			os.Mkdir(filepath.Join(dir, ".mcsctl"), 0o755)
			write(t, filepath.Join(dir, tempPrefix+"1"), []byte("white-li"))
			return dir
		}(), "new", Manifest{}},
		{"a server of mcsctl", server, "server", m},
		// mcsctl's, with a problem: the caller decides with its settings.
		{"a broken manifest", broken, "broken", Manifest{}},
		// An ext4 disk mounted on the folder has one, which only root can read.
		{"an empty lost+found", func() string {
			dir := t.TempDir()
			os.Mkdir(filepath.Join(dir, "lost+found"), 0o700)
			return dir
		}(), "new", Manifest{}},
		{"a lost+found with something", func() string {
			dir := t.TempDir()
			write(t, filepath.Join(dir, "lost+found", "#1234"), []byte("x"))
			return dir
		}(), "foreign", Manifest{}},
		{"a lost+found that is a file", func() string {
			dir := t.TempDir()
			write(t, filepath.Join(dir, "lost+found"), nil)
			return dir
		}(), "foreign", Manifest{}},
		{"lost+found deeper down", func() string {
			dir := t.TempDir()
			os.MkdirAll(filepath.Join(dir, "world", "lost+found"), 0o755)
			return dir
		}(), "foreign", Manifest{}},
		{"a hidden file of an operating system", func() string {
			dir := t.TempDir()
			write(t, filepath.Join(dir, ".DS_Store"), nil)
			return dir
		}(), "foreign", Manifest{}},
		{"any file", func() string {
			dir := t.TempDir()
			write(t, filepath.Join(dir, "notes.txt"), nil)
			return dir
		}(), "foreign", Manifest{}},
		{".mcsctl that is a file", func() string {
			dir := t.TempDir()
			write(t, filepath.Join(dir, ".mcsctl"), nil)
			return dir
		}(), "foreign", Manifest{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, manifest, err := FoundServer(tt.dir)
			if err != nil || got != tt.want || manifest != tt.manifest {
				t.Errorf("%q, %+v, %v; want %q, %+v", got, manifest, err, tt.want, tt.manifest)
			}
		})
	}
	file := filepath.Join(t.TempDir(), "file")
	write(t, file, nil)
	if got, _, err := FoundServer(file); err == nil {
		t.Errorf("a file: %q", got)
	}
}

// A lost+found that cannot be read is root's, as on a disk of its own; nothing
// of a server is in it, and it is left as it is.
func TestFoundServerUnreadableLostAndFound(t *testing.T) {
	testutil.NotAsRoot(t)
	dir := t.TempDir()
	lost := filepath.Join(dir, "lost+found")
	write(t, filepath.Join(lost, "#1234"), []byte("x"))
	if err := os.Chmod(lost, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(lost, 0o700) })
	if got, _, err := FoundServer(dir); err != nil || got != "new" {
		t.Errorf("%q, %v", got, err)
	}
	info, err := os.Stat(lost)
	if err != nil || info.Mode().Perm() != 0 {
		t.Errorf("it changed: %v, %v", info, err)
	}
}
