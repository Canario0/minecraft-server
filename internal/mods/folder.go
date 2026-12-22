// SPDX-License-Identifier: GPL-3.0-only

package mods

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
)

// Folder scans a folder again and again, reading only the jars that changed since the last
// time. What it returns is shared, so it must not be modified.
type Folder struct {
	mu   sync.Mutex
	seen map[string]seen // of the last scan, by path
}

type seen struct {
	stamp
	jar Jar
}

// stamp tells a file from another with its name, or from itself before it was written.
type stamp struct {
	size, mtime, sec, nsec int64 // sec and nsec, and inode, are 0 where the system does not say them
	inode                  uint64
}

func stampOf(info fs.FileInfo) stamp {
	s := stamp{size: info.Size(), mtime: info.ModTime().UnixNano()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		s.inode = uint64(st.Ino)
		s.sec, s.nsec = changedAt(st)
	}
	return s
}

// isRoot is replaced by tests, which cannot chown.
var isRoot = ownedByRoot

// Scan is as the function Scan.
func (f *Folder) Scan(dir string) (jars []Jar, cut bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	last := f.seen
	f.seen = map[string]seen{}
	return scan(dir, func(e fs.DirEntry, disabled bool) Jar {
		path := dir + string(os.PathSeparator) + e.Name()
		info, err := e.Info()
		if err != nil {
			return read(dir, e, disabled)
		}
		s, ok := last[path]
		if now := stampOf(info); !ok || s.stamp != now {
			s = seen{now, read(dir, e, disabled)}
		}
		if s.jar.SHA512 != "" && s.jar.Size == s.size { // one that could not be read may be next time
			f.seen[path] = s
		}
		s.jar.Root = isRoot(info)
		return s.jar
	})
}

// Readable reports whether what the jar says of itself could be read, also if it says nothing.
func (j Jar) Readable() bool { return j.SHA512 != "" && (j.Meta.ID != "" || j.Meta.Plain) }

// Need is an id that a jar requires, and the jars that have it, by their place in the list.
type Need struct {
	ID   string
	Jars []int // the active ones or, if there is none, the disabled ones
}

// Needs are, for each of jars, what it says that it requires from others.
func Needs(jars []Jar) [][]Need {
	have := map[string][]int{}
	for _, disabled := range []bool{false, true} {
		for i, j := range jars {
			if j.Disabled != disabled || !j.Meta.loads() {
				continue
			}
			for id := range j.Meta.provides() {
				if has := have[id]; len(has) == 0 || jars[has[0]].Disabled == disabled && has[len(has)-1] != i {
					have[id] = append(has, i)
				}
			}
		}
	}
	needs := make([][]Need, len(jars))
	for i, j := range jars {
		if !j.Meta.loads() {
			continue
		}
		itself := map[string]bool{}
		for id := range j.Meta.provides() {
			itself[id] = true
		}
		for _, id := range sortedKeys(j.Meta.Requires) {
			if !itself[id] && !slices.Contains(loaderIDs, id) {
				needs[i] = append(needs[i], Need{id, have[id]})
			}
		}
	}
	return needs
}

// Find is the jar with that name and content or, if there is none, the same one with
// .disabled if file has not, or without it if it has.
func Find(jars []Jar, file, sha512 string) (found Jar, ok bool) {
	for _, j := range jars {
		switch {
		case j.SHA512 != sha512:
		case j.File == file:
			return j, true
		case j.Base() == strings.TrimSuffix(file, ".disabled"):
			found, ok = j, true
		}
	}
	return found, ok
}
