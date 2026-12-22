// SPDX-License-Identifier: GPL-3.0-only

package loader

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/Canario0/minecraft-server/internal/checksum"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// leftover is something that an interrupted install placed, as it was when it was
// found.
type leftover struct {
	path string
	info os.FileInfo
}

// Interrupted reports whether dir holds only what an install that never finished
// left there: the files that it was placing, all of them the ones of its stage, and
// nothing else that counts. That happens when the machine loses power, or the
// service is killed, while the files are moved in.
func Interrupted(dir string) bool {
	_, ok := leftovers(dir)
	return ok
}

// leftovers returns what an interrupted install placed in dir, the files before the
// folders that hold them, or false if there is anything else.
func leftovers(dir string) (list []leftover, ok bool) {
	stage := filepath.Join(dir, ".mcsctl", "stage")
	for _, d := range []string{filepath.Dir(stage), stage} {
		if info, err := os.Lstat(d); err != nil || !info.IsDir() {
			return nil, false
		}
	}
	m, err := instance.ReadManifest(stage)
	if err != nil {
		return nil, false
	}
	if _, err := instance.ReadManifest(dir); err == nil { // it finished: this is a server
		return nil, false
	}
	files := expected(m)
	folders := map[string]bool{}
	for rel := range files {
		for d := filepath.Dir(rel); d != "."; d = filepath.Dir(d) {
			folders[d] = true
		}
	}
	var walk func(rel string) bool
	walk = func(rel string) bool {
		entries, err := os.ReadDir(filepath.Join(dir, rel))
		if err != nil {
			return false
		}
		for _, e := range entries {
			name := filepath.Join(rel, e.Name())
			path := filepath.Join(dir, name)
			if rel == "" && instance.Unused(dir, e) {
				continue
			}
			info, err := os.Lstat(path)
			if err != nil {
				return false
			}
			switch check, file := files[name]; {
			case file && info.Mode().IsRegular() && placed(path, filepath.Join(stage, name), info, check):
			case folders[name] && info.IsDir() && walk(name):
			default:
				return false
			}
			list = append(list, leftover{path, info})
		}
		return true
	}
	if !walk("") {
		return nil, false
	}
	return list, true
}

// content says whether a file that is no longer in the stage is the one that was.
type content func(path string) bool

// expected are the files that an install of m places, relative to its folder.
func expected(m instance.Manifest) map[string]content {
	game := filepath.Clean(instance.GameJar("", m))
	files := map[string]content{
		"eula.txt": func(path string) bool {
			data, err := os.ReadFile(path)
			return err == nil && string(data) == "eula=true\n"
		},
		"mcsctl.json": func(string) bool { return false }, // it is in the stage while it is not in place
		game:          sum("sha1", m.GameJarSHA1),
	}
	if launch := instance.LaunchJar(m); launch != game {
		files[launch] = sum("sha256", m.LauncherSHA256)
	}
	return files
}

// placed reports whether the file at path is the one at staged, or a copy of it that
// was cut short, or, if staged is gone, the one that was moved from there.
func placed(path, staged string, info os.FileInfo, moved content) bool {
	s, err := os.Lstat(staged)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return moved(path)
	case err != nil || !s.Mode().IsRegular():
		return false
	case os.SameFile(info, s):
		return true
	}
	return info.Size() <= s.Size() && prefix(path, staged)
}

// prefix reports whether the file at a is the beginning of the one at b.
func prefix(a, b string) bool {
	fa, err := os.Open(a)
	if err != nil {
		return false
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false
	}
	defer fb.Close()
	bufA, bufB := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		n, err := io.ReadFull(fa, bufA)
		if n > 0 {
			if _, errB := io.ReadFull(fb, bufB[:n]); errB != nil || !bytes.Equal(bufA[:n], bufB[:n]) {
				return false
			}
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return true
		}
		if err != nil {
			return false
		}
	}
}

// sums keeps what files have been found to hold, because the status asks often and
// a jar takes a while.
var sums struct {
	sync.Mutex
	kept map[sumOf]string
}

type sumOf struct {
	path      string
	size, mod int64
	digest    string
}

func sum(algo, want string) content {
	return func(path string) bool {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
		key := sumOf{path, info.Size(), info.ModTime().UnixNano(), want}
		sums.Lock()
		got, ok := sums.kept[key]
		sums.Unlock()
		if !ok {
			f, err := os.Open(path)
			if err != nil {
				return false
			}
			h := checksum.New(algo)
			_, err = io.Copy(h, f)
			f.Close()
			if err != nil {
				return false
			}
			got = hex.EncodeToString(h.Sum(nil))
			sums.Lock()
			if sums.kept == nil || len(sums.kept) > 16 {
				sums.kept = map[sumOf]string{}
			}
			sums.kept[key] = got
			sums.Unlock()
		}
		return got == want
	}
}

// clearLeftovers removes what an interrupted install placed in dir, and nothing
// else: each entry only if it is still the one that was found, and a folder only if
// it is empty. It fails with ErrNotEmpty if dir has anything else.
func clearLeftovers(dir string) error {
	list, ok := leftovers(dir)
	if !ok {
		return i18n.NewError(instance.ErrNotEmpty, "loader.not_empty", dir)
	}
	for _, l := range list {
		now, err := os.Lstat(l.path)
		if err != nil || !os.SameFile(now, l.info) {
			return i18n.NewError(instance.ErrNotEmpty, "loader.not_empty", dir)
		}
		if err := os.Remove(l.path); err != nil {
			return exists(l.path, err)
		}
	}
	return nil
}
