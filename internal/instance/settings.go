package instance

import (
	"errors"
	"os"
	"path/filepath"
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

// ApplyBaseline creates server.properties in dir with the baseline settings. It
// fails, wrapping os.ErrExist, if the file is already there.
func ApplyBaseline(dir string) error {
	path := filepath.Join(dir, "server.properties")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return unwritable(path, err)
	}
	if _, err := f.WriteString(baseline); err != nil {
		f.Close()
		os.Remove(path)
		return unwritable(path, err)
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return unwritable(path, err)
	}
	return nil
}
