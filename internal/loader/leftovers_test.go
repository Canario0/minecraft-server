// SPDX-License-Identifier: GPL-3.0-only

package loader

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/Canario0/minecraft-server/internal/instance"
)

// snapshot links every file of dir into a new folder, so that the copy keeps which
// files are the same: it is what the disk has if the power goes now.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	to := filepath.Join(t.TempDir(), "server")
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if e.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o755)
		}
		return os.Link(path, filepath.Join(to, rel))
	})
	if err != nil {
		t.Fatal(err)
	}
	return to
}

// tree is every entry of dir with its content.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	all := map[string]string{}
	filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(dir, path)
		if e.IsDir() {
			all[rel] = "/"
			return nil
		}
		data, _ := os.ReadFile(path)
		all[rel] = string(data)
		return nil
	})
	return all
}

// cutAt is an install that loses power as it places the file called name: what was
// on disk then.
func cutAt(t *testing.T, f *fake, l Loader, name string, links bool) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "server")
	var cut string
	linkHook(t, func(src, dst string) error {
		if filepath.Base(dst) == name && cut == "" {
			cut = snapshot(t, dir)
		}
		if !links {
			return &os.LinkError{Op: "link", Old: src, New: dst, Err: syscall.EPERM}
		}
		return os.Link(src, dst)
	})
	c := f.client()
	r, err := l.Resolve(context.Background(), "26.3", Stable)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Install(context.Background(), dir, l, r, nil); err != nil {
		t.Fatal(err)
	}
	link = os.Link
	if cut == "" {
		t.Fatalf("%s was never placed", name)
	}
	return cut
}

// What an install leaves when it is cut while it places its files is recognised as
// its own, and the next install removes it, and nothing else, before it begins.
func TestInstallAfterAnInterruptedOne(t *testing.T) {
	f := newFake(t)
	for name, l := range map[string]Loader{"fabric": f.fabric(t), "paper": f.paperLoader(t), "vanilla": f.vanilla(t)} {
		jars := []string{instance.LaunchJar(instance.Manifest{Loader: name}), "eula.txt", "mcsctl.json"}
		for _, at := range jars {
			for _, links := range []bool{true, false} {
				cut := cutAt(t, f, l, at, links)
				if !Interrupted(cut) {
					t.Errorf("%s cut at %s (links %v): not recognised\n%v", name, at, links, slices.Sorted(maps.Keys(tree(t, cut))))
					continue
				}
				state, _, _ := instance.FoundServer(cut)
				var steps []string
				c := f.client()
				r, _ := l.Resolve(context.Background(), "26.3", Stable)
				if _, err := c.Install(context.Background(), cut, l, r, func(s string) { steps = append(steps, s) }); err != nil {
					t.Errorf("%s cut at %s: %v", name, at, err)
					continue
				}
				if err := instance.Check(cut); err != nil {
					t.Errorf("%s cut at %s: %v", name, at, err)
				}
				if cleared := slices.Contains(steps, "loader.step.cleared"); cleared != (state != "new") {
					t.Errorf("%s cut at %s, which was %s: steps %v", name, at, state, steps)
				}
			}
		}
	}
}

// Anything that the install did not place makes the folder another one's, and the
// next install leaves all of it as it is.
func TestInterruptedInstallWithSomethingElse(t *testing.T) {
	f := newFake(t)
	for name, change := range map[string]func(dir string){
		"a world":           func(dir string) { put(t, filepath.Join(dir, "world", "level.dat"), "WORLD") },
		"an empty folder":   func(dir string) { os.Mkdir(filepath.Join(dir, "mine"), 0o755) },
		"a file beside":     func(dir string) { put(t, filepath.Join(dir, ".fabric", "server", "mine"), "MINE") },
		"another eula":      func(dir string) { put(t, filepath.Join(dir, "eula.txt"), "eula=false\n") },
		"another launcher":  func(dir string) { replace(t, filepath.Join(dir, "fabric-server-launch.jar"), "OTHER") },
		"a link to the jar": func(dir string) { relink(t, filepath.Join(dir, "fabric-server-launch.jar")) },
		"no manifest in the stage": func(dir string) {
			os.Remove(filepath.Join(dir, ".mcsctl", "stage", "mcsctl.json"))
		},
		"a stage that is a link": func(dir string) {
			stage := filepath.Join(dir, ".mcsctl")
			os.Rename(stage, stage+".real")
			os.Symlink(".mcsctl.real", stage)
		},
		"a link in the stage": func(dir string) {
			staged := filepath.Join(dir, ".mcsctl", "stage", "fabric-server-launch.jar")
			os.Remove(staged)
			os.Symlink("../../fabric-server-launch.jar", staged)
		},
		"a link to what is staged": func(dir string) {
			placed := filepath.Join(dir, "fabric-server-launch.jar")
			data, _ := os.ReadFile(placed)
			os.WriteFile(filepath.Join(dir, ".mcsctl", "stage", "fabric-server-launch.jar"), data, 0o644)
			os.Remove(placed)
			os.Symlink(".mcsctl/stage/fabric-server-launch.jar", placed)
		},
		"a manifest that is not the staged one": func(dir string) {
			put(t, filepath.Join(dir, "mcsctl.json"), "{}")
		},
	} {
		cut := cutAt(t, f, f.fabric(t), "mcsctl.json", true)
		change(cut)
		if Interrupted(cut) {
			t.Errorf("%s: taken for an interrupted install", name)
			continue
		}
		before := tree(t, cut)
		r := f.release(t)
		_, err := f.install(context.Background(), t, cut, r, nil)
		if !errors.Is(err, instance.ErrNotEmpty) {
			t.Errorf("%s: %v", name, err)
		}
		after := tree(t, cut)
		if !maps.Equal(before, after) {
			t.Errorf("%s: it changed\n%v\n%v", name, before, after)
		}
	}
}

// A copy that was cut short, where there are no hard links, is the beginning of the
// staged file; a finished server is never leftovers.
func TestInterruptedCopy(t *testing.T) {
	f := newFake(t)
	cut := cutAt(t, f, f.fabric(t), "mcsctl.json", false)
	staged, err := os.ReadFile(filepath.Join(cut, ".mcsctl", "stage", "mcsctl.json"))
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(cut, "mcsctl.json"), string(staged[:len(staged)/2]))
	if !Interrupted(cut) {
		t.Error("half a manifest is not recognised")
	}
	put(t, filepath.Join(cut, "mcsctl.json"), string(staged[:len(staged)/2])+"x")
	if Interrupted(cut) {
		t.Error("a manifest that is not the staged one is taken for it")
	}
	put(t, filepath.Join(cut, "mcsctl.json"), string(staged))
	if Interrupted(cut) {
		t.Error("a finished server is taken for leftovers")
	}
}

func replace(t *testing.T, path, content string) {
	t.Helper()
	os.Remove(path)
	put(t, path, content)
}

func relink(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(t.TempDir(), "real.jar")
	put(t, real, string(data))
	os.Remove(path)
	if err := os.Symlink(real, path); err != nil {
		t.Fatal(err)
	}
}
