// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"path/filepath"
	"slices"

	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// aroundRestore are the jars that a restore, already in place, brought, and those that there
// were, which are in aside.
func (d *daemon) aroundRestore(aside string) (now, old []mods.Jar) {
	dir := d.addonsDir()
	if dir == "" {
		return nil, nil
	}
	path := filepath.Join(d.p.ServerDir, dir)
	now, _, err := mods.Scan(path)
	if err != nil {
		d.log.Printf("cannot look at the mods of the restored server: %s", english(cannotUse(path, err)))
		return nil, nil
	}
	old, _, _ = mods.Scan(filepath.Join(aside, dir)) // what cannot be read has no version to look for
	return now, old
}

// restoredByChange is what a change had turned off in a restored server: list, that of its
// backup, without the mods that were off before the restore, in old, and not in then, what
// a change had turned off by then. Those are off because their owner wants it.
func restoredByChange(list, then []string, now, old []mods.Jar, known map[string]state.KnownMod) []string {
	return slices.DeleteFunc(slices.Clone(list), func(base string) bool {
		j := mods.Jar{File: base}
		if i := slices.IndexFunc(now, func(o mods.Jar) bool { return o.File == base+".disabled" }); i >= 0 {
			j = now[i]
		}
		off := false
		for _, o := range old {
			if o.Base() != base && !sameMod(o, j, "", known) {
				continue
			}
			if !o.Disabled || slices.Contains(then, o.Base()) {
				return false
			}
			off = true
		}
		return off
	})
}

// addonsDir is the folder of mods or plugins of the server that there is, or "".
func (d *daemon) addonsDir() string {
	m, err := instance.ReadManifest(d.p.ServerDir)
	if err != nil {
		return ""
	}
	l, err := d.o.loaders.Get(m.Loader)
	if err != nil {
		return ""
	}
	return l.AddonsDir()
}
