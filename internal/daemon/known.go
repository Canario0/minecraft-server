// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"path/filepath"
	"slices"

	"github.com/Canario0/minecraft-server/internal/roster"
)

// KnownPlayers returns the names in the whitelist and in the cache of the players that
// the server has seen, sorted, each once. A file that cannot be read gives none.
func (d *daemon) KnownPlayers() []string {
	var names []string
	whitelist := func(string) ([]roster.Entry, error) {
		kept, _, _, err := d.whitelists()
		return kept, err
	}
	for _, list := range []struct {
		file string
		read func(dir string) ([]roster.Entry, error)
	}{{roster.WhitelistFile, whitelist}, {roster.KnownFile, roster.Known}} {
		path := filepath.Join(d.p.ServerDir, list.file)
		found, err := list.read(d.p.ServerDir)
		why := ""
		if err != nil {
			why = err.Error()
		}
		if before, _ := d.namesSaid.Swap(path, why); why != "" && before != why {
			d.log.Printf("cannot read the names in %s, so they are not completed: %v", path, err)
		}
		for _, e := range found {
			names = append(names, e.Name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}
