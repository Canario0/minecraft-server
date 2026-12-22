// SPDX-License-Identifier: GPL-3.0-only

package instance

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Canario0/minecraft-server/internal/fsutil"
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
	renameNew  = fsutil.RenameNew
	syncFile   = (*os.File).Sync
	syncFolder = fsutil.SyncDir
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

// openBaseline is the baseline without a whitelist: anybody who has the address of the
// server can join.
const openBaseline = `white-list=false
enforce-whitelist=false
enforce-secure-profile=false
enable-rcon=false
enable-query=false
hide-online-players=true
op-permission-level=2
`

// ApplyBaseline creates server.properties in dir with the baseline settings,
// or with open ones if open: the same but without a whitelist. hardcore adds
// hardcore=true, which Minecraft only reads when it creates the world. It fails,
// wrapping os.ErrExist, if the file is already there. It never leaves a partial
// one, which would start a server without a whitelist.
func ApplyBaseline(dir string, open, hardcore bool) error {
	path := filepath.Join(dir, "server.properties")
	if _, err := os.Lstat(path); err == nil {
		return unwritable(path, os.ErrExist)
	}
	removeLeftovers(dir)
	tmp, err := writeBaseline(dir, open, hardcore)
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
	if err := syncFolder(dir); err != nil {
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
func writeBaseline(dir string, open, hardcore bool) (name string, err error) {
	f, err := os.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return "", err
	}
	step("created")
	text := baseline
	if open {
		text = openBaseline
	}
	if hardcore {
		text += "hardcore=true\n"
	}
	_, err = f.WriteString(text)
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

// Unused reports whether e, an entry of dir, leaves dir as good as empty for a
// new server: the .mcsctl folder and the leftovers of a killed setup, and a
// lost+found folder, which a disk mounted on dir has, as long as it is empty or
// is not ours to read (fsck makes it for root). None of them is ever removed.
func Unused(dir string, e fs.DirEntry) bool {
	switch {
	case e.Name() == ".mcsctl" && e.IsDir(), IsLeftover(e):
		return true
	case e.Name() != "lost+found" || !e.IsDir():
		return false
	}
	entries, err := os.ReadDir(filepath.Join(dir, e.Name()))
	return errors.Is(err, os.ErrPermission) || err == nil && len(entries) == 0
}

// FoundServer says what there is in dir: "new" when there is nothing that
// counts (see Unused), "server" when there is a server of mcsctl, whose valid
// manifest is m, "broken" when there is a manifest of mcsctl that is not valid,
// and "foreign" when there is anything else. err is for a dir that cannot be
// read.
func FoundServer(dir string) (state string, m Manifest, err error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "new", m, nil
	}
	if err != nil {
		return "", m, unreadable(dir, err)
	}
	m, err = ReadManifest(dir)
	switch {
	case err == nil:
		return "server", m, nil
	case !errors.Is(err, os.ErrNotExist):
		return "broken", Manifest{}, nil
	}
	for _, e := range entries {
		if !Unused(dir, e) {
			return "foreign", m, nil
		}
	}
	return "new", m, nil
}
