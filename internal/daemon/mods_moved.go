package daemon

import (
	"path/filepath"
	"slices"

	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// movePending puts in the pending changes the jars that took the place of theirs. It is for
// the update of the state that notes that the files are in place. Of two for one jar, one
// of them marked before that was noted, the last stays.
func movePending(s *state.State, moved []state.Moved) {
	for i := range s.Pending {
		p := &s.Pending[i]
		for _, m := range moved {
			if p.File == m.File && p.SHA512 == m.SHA512 {
				p.File, p.SHA512 = m.ToFile, m.ToSHA512
				break
			}
		}
	}
	all := slices.Clone(s.Pending)
	s.Pending = slices.DeleteFunc(s.Pending, func(p state.PendingChange) bool {
		return slices.ContainsFunc(all, func(o state.PendingChange) bool {
			return o.File == p.File && o.SHA512 == p.SHA512 && o.At.After(p.At)
		})
	})
}

// movedBy says where the jars of the pending changes go when p, a plan of jars, is done. A
// removal does not follow a new version if the mod has more copies: it is only of that file.
func movedBy(p mods.Plan, jars []mods.Jar, known map[string]state.KnownMod, pending []state.PendingChange) []state.Moved {
	var moved []state.Moved
	for _, c := range pending {
		j, ok := mods.Find(jars, c.File, c.SHA512)
		if !ok {
			continue
		}
		to := state.Moved{File: c.File, SHA512: c.SHA512, ToFile: j.File, ToSHA512: j.SHA512}
		for _, u := range p.Updates {
			if u.Jar == j.File {
				to.ToFile = j.Base() // enabled again as it is
				if u.To.Name != "" {
					to.ToFile, to.ToSHA512 = u.To.Name, u.To.SHA512
				}
				if u.Disabled {
					to.ToFile += ".disabled"
				}
			}
		}
		if slices.ContainsFunc(p.Off, func(o mods.Off) bool { return o.File == j.File }) {
			to.ToFile += ".disabled"
		}
		if to.ToSHA512 != j.SHA512 && c.Action == string(mods.ActionRemove) && len(copiesOf(jars, j, c.Project, known)) > 1 {
			continue
		}
		if to.ToFile != c.File || to.ToSHA512 != c.SHA512 {
			moved = append(moved, to)
		}
	}
	return moved
}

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

// movedByRestore finds the jars of now that took the place of those of the pending changes,
// which are in old: the same ones, or another version of their mod.
func movedByRestore(s state.State, now, old []mods.Jar) []state.Moved {
	var moved []state.Moved
	for _, c := range s.Pending {
		j, ok := mods.Find(now, c.File, c.SHA512)
		if !ok {
			j, ok = otherVersion(now, old, c, s.Updates.Known)
		}
		if ok && (j.File != c.File || j.SHA512 != c.SHA512) {
			moved = append(moved, state.Moved{File: c.File, SHA512: c.SHA512, ToFile: j.File, ToSHA512: j.SHA512})
		}
	}
	return moved
}

// otherVersion is the jar of now that has the mod of c, a jar of old. With several copies of
// the mod it is only the one with the same file name, as another may not be the one marked,
// and none for a removal.
func otherVersion(now, old []mods.Jar, c state.PendingChange, known map[string]state.KnownMod) (mods.Jar, bool) {
	was, ok := mods.Find(old, c.File, c.SHA512)
	if !ok {
		return mods.Jar{}, false
	}
	next := copiesOf(now, was, c.Project, known)
	if len(next) == 1 && len(copiesOf(old, was, c.Project, known)) == 1 {
		return next[0], true
	}
	i := slices.IndexFunc(next, func(j mods.Jar) bool { return j.Base() == was.Base() })
	if i < 0 || c.Action == string(mods.ActionRemove) {
		return mods.Jar{}, false
	}
	return next[i], true
}

// copiesOf are those of jars that are of the mod of j, as in sameMod.
func copiesOf(jars []mods.Jar, j mods.Jar, project string, known map[string]state.KnownMod) (same []mods.Jar) {
	for _, o := range jars {
		if sameMod(o, j, project, known) {
			same = append(same, o)
		}
	}
	return same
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
