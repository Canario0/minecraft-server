// SPDX-License-Identifier: GPL-3.0-only

package instance

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Minecraft can leave a named pipe or a link to a device in place of any of its files: that is
// an error, and nobody waits for it. A link to a regular file works.
func TestFilesThatAreNotRegular(t *testing.T) {
	dir, m := newServer(t, "26.3", "26.3", "26.3")
	properties := PropertiesPath(dir)
	write(t, properties, []byte("motd=hi\n"))
	check := func() error { return Check(dir) }
	property := func() error { _, err := Property(dir, "motd"); return err }
	content := func() error { _, _, err := PropertiesFile(dir); return err }
	set := func() error { return SetProperties(dir, "x", map[string]string{"motd": "a"}) }
	for path, reads := range map[string][]func() error{
		manifestPath(dir):                        {check},
		GameJar(dir, m):                          {check},
		filepath.Join(dir, "world", "level.dat"): {check},
		properties:                               {property, content, set},
	} {
		kept := filepath.Join(t.TempDir(), "kept")
		if err := os.Rename(path, kept); err != nil {
			t.Fatal(err)
		}
		for name, leave := range map[string]func() error{
			"pipe":   func() error { return syscall.Mkfifo(path, 0o644) },
			"device": func() error { return os.Symlink(os.DevNull, path) },
		} {
			if err := leave(); err != nil {
				t.Fatal(err)
			}
			for i, read := range reads {
				done := make(chan error, 1)
				go func() { done <- read() }()
				select {
				case err := <-done:
					if err == nil {
						t.Errorf("%s: %s: %d: no error", path, name, i)
					}
				case <-time.After(10 * time.Second):
					t.Fatalf("%s: %s: %d: it waits", path, name, i)
				}
			}
			os.Remove(path)
		}
		if err := os.Symlink(kept, path); err != nil {
			t.Fatal(err)
		}
		if err := reads[0](); err != nil {
			t.Errorf("%s: a link: %v", path, err)
		}
	}
}
