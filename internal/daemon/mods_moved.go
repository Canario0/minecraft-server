package daemon

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// movePending puts in the pending changes the jars that took the place of theirs. It is for
// the update of the state that notes that the files are in place.
func movePending(s *state.State, moved []state.Moved) {
	for i := range s.Pending {
		p := &s.Pending[i]
		for _, m := range moved {
			if p.File == m.File && p.SHA512 == m.SHA512 {
				p.File, p.SHA512 = m.ToFile, m.ToSHA512
				break
			}
		}
		if p.Action == string(mods.ActionDisable) { // its owner wants it off, so nothing turns it on again
			dropByChange(s, strings.TrimSuffix(p.File, ".disabled"))
		}
	}
}

// movedBy says where the jars of the pending changes go when p, a plan of jars, is done.
func movedBy(p mods.Plan, jars []mods.Jar, pending []state.PendingChange) []state.Moved {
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
		if to.ToFile != c.File || to.ToSHA512 != c.SHA512 {
			moved = append(moved, to)
		}
	}
	return moved
}

// movedByRestore finds the jars that a restore, already in place, put where those of the
// pending changes were, which are in aside: the same ones, or another version of their mod.
func (d *daemon) movedByRestore(aside string) []state.Moved {
	st := d.state.Get()
	dir := d.addonsDir()
	if len(st.Pending) == 0 || dir == "" {
		return nil
	}
	path := filepath.Join(d.p.ServerDir, dir)
	now, _, err := mods.Scan(path)
	if err != nil {
		d.log.Printf("cannot look for the mods with pending changes: %s", english(cannotUse(path, err)))
		return nil
	}
	old, _, _ := mods.Scan(filepath.Join(aside, dir)) // what cannot be read has no version to look for
	var moved []state.Moved
	for _, c := range st.Pending {
		j, ok := mods.Find(now, c.File, c.SHA512)
		if !ok {
			j, ok = otherVersion(now, old, c, st.Updates.Known)
		}
		if ok && (j.File != c.File || j.SHA512 != c.SHA512) {
			moved = append(moved, state.Moved{File: c.File, SHA512: c.SHA512, ToFile: j.File, ToSHA512: j.SHA512})
		}
	}
	return moved
}

// otherVersion is the jar of now that has the mod of c, a jar of old. With several copies of
// the mod it is only the one with the same file name: another may not be the one marked.
func otherVersion(now, old []mods.Jar, c state.PendingChange, known map[string]state.KnownMod) (mods.Jar, bool) {
	was, ok := mods.Find(old, c.File, c.SHA512)
	if !ok {
		return mods.Jar{}, false
	}
	of := func(jars []mods.Jar) (same []mods.Jar) {
		for _, j := range jars {
			if was.Meta.ID != "" && j.Meta.ID == was.Meta.ID || c.Project != "" && known[j.SHA512].Project == c.Project {
				same = append(same, j)
			}
		}
		return same
	}
	next := of(now)
	if len(next) == 1 && len(of(old)) == 1 {
		return next[0], true
	}
	i := slices.IndexFunc(next, func(j mods.Jar) bool { return j.Base() == was.Base() })
	if i < 0 {
		return mods.Jar{}, false
	}
	return next[i], true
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
