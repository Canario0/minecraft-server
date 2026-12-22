// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// maxNamesFile is the most of a file of names that is read. The whitelist and the
// cache of a big server are far smaller.
const maxNamesFile = 4 << 20

// KnownPlayers returns the names in the whitelist and in the cache of the players that
// the server has seen, sorted, each once. A file that cannot be read gives none. The
// files are in the server folder, where Minecraft and its mods write: a named pipe or
// a link there is not read.
func (d *daemon) KnownPlayers() []string {
	var names []string
	for _, file := range []string{"whitelist.json", "usercache.json"} {
		path := filepath.Join(d.p.ServerDir, file)
		found, err := namesIn(path)
		why := ""
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			why = err.Error()
		}
		if before, _ := d.namesSaid.Swap(path, why); why != "" && before != why {
			d.log.Printf("cannot read the names in %s, so they are not completed: %v", path, err)
		}
		names = append(names, found...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func namesIn(path string) ([]string, error) {
	raw, err := fsutil.ReadRegular(path, maxNamesFile)
	if err != nil {
		return nil, err
	}
	var entries []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if instance.ValidPlayerName(e.Name) { // and nothing that a terminal would act on
			names = append(names, e.Name)
		}
	}
	return names, nil
}
