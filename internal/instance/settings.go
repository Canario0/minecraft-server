package instance

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrNotEmpty means a directory that should be new already has content.
var ErrNotEmpty = errors.New("server directory is not empty")

// baseline is a private server: whitelist, no extra ports, ops get gameplay
// commands only. Minecraft fills in the rest on its first start.
const baseline = `white-list=true
enforce-whitelist=true
enforce-secure-profile=false
enable-rcon=false
enable-query=false
hide-online-players=true
op-permission-level=2
`

// tempPrefix starts the name of the file that becomes server.properties.
const tempPrefix = ".server.properties.mcsctl-"

// Tests replace these to inject failures and to die at exact points.
var (
	link       = os.Link
	renameNew  = renameNoReplace
	syncFile   = (*os.File).Sync
	syncFolder = (*os.File).Sync
	atStep     func(string)
)

func step(name string) {
	if atStep != nil {
		atStep(name)
	}
}

// IsLeftover reports whether e, an entry of a server directory, is what a killed
// ApplyBaseline left there. It is not part of a server.
func IsLeftover(e fs.DirEntry) bool {
	return e.Type().IsRegular() && strings.HasPrefix(e.Name(), tempPrefix)
}

// ApplyBaseline creates server.properties in dir with the baseline settings. It
// fails, wrapping os.ErrExist, if the file is already there. It never leaves a
// partial one, which would start a server without a whitelist.
func ApplyBaseline(dir string) error {
	path := filepath.Join(dir, "server.properties")
	if _, err := os.Lstat(path); err == nil {
		return unwritable(path, os.ErrExist)
	}
	removeLeftovers(dir)
	tmp, err := writeBaseline(dir)
	if err != nil {
		return unwritable(path, err)
	}
	defer os.Remove(tmp) // if it stays it is only a leftover
	step("written")
	err = link(tmp, path)
	if err != nil && !errors.Is(err, os.ErrExist) {
		err = renameNew(tmp, path) // not every filesystem has hard links
	}
	if err != nil {
		var le *os.LinkError
		if errors.As(err, &le) {
			err = le.Err // without the name of the temporary file
		}
		return unwritable(path, err)
	}
	step("placed")
	d, err := os.Open(dir)
	if err != nil {
		return unwritable(path, err)
	}
	defer d.Close()
	if err := syncFolder(d); err != nil {
		return unwritable(path, err)
	}
	return nil
}

func removeLeftovers(dir string) {
	entries, _ := os.ReadDir(dir) // writing will fail too, and explain it
	for _, e := range entries {
		if IsLeftover(e) {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// writeBaseline puts the settings, safe on disk, in a temporary file in dir.
func writeBaseline(dir string) (name string, err error) {
	f, err := os.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return "", err
	}
	step("created")
	_, err = f.WriteString(baseline)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if err == nil {
		err = syncFile(f)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
