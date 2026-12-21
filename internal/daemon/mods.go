package daemon

import (
	"cmp"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/loader"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// moddable is installed for a loader that has mods or plugins.
func (d *daemon) moddable() (instance.Manifest, loader.Loader, error) {
	m, l, err := d.installed()
	if err == nil && l.AddonsDir() == "" {
		err = api.Fail(http.StatusConflict, "mods.vanilla")
	}
	return m, l, err
}

// modJars reads the jars of l for the list of mods, only those that changed since the last time.
func (d *daemon) modJars(l loader.Loader) (jars []mods.Jar, cut bool, err error) {
	path := filepath.Join(d.p.ServerDir, l.AddonsDir())
	if jars, cut, err = d.addonsRead.Scan(path); err != nil {
		return nil, false, cannotUse(path, err)
	}
	return jars, cut, nil
}

func (d *daemon) Mods() (api.Mods, error) {
	m, l, err := d.moddable()
	if err != nil {
		return api.Mods{}, err
	}
	jars, cut, err := d.modJars(l)
	if err != nil {
		return api.Mods{}, err
	}
	st := d.state.Get()
	st.Updates.ByChange = offByChange(st)
	var failure *state.Failure
	if f := st.ModsFailed; f != nil {
		failure = &f.Failure
		failure.Blamed = offered(slices.Clone(failure.Blamed), jars, st)
	}
	noUndo := d.whyNoRevert(st, l.AddonsDir(), jars)
	return api.Mods{
		LastFailure: failure, Loader: m.Loader, Game: m.GameVersion, Installed: installedMods(jars, st.Updates), Cut: cut,
		Pending: append([]state.PendingChange{}, st.Pending...), Checked: st.Updates.Checked, Undo: noUndo == nil, NoUndo: api.Messages(noUndo),
	}, nil
}

// modName is how a jar is shown: as its project on Modrinth, or as it names itself.
func modName(known map[string]state.KnownMod, j mods.Jar) string {
	return cmp.Or(known[j.SHA512].Name, j.Label())
}

// installedMods is what is said of jars with what the last look found.
func installedMods(jars []mods.Jar, u state.Updates) []api.Mod {
	out := make([]api.Mod, 0, len(jars))
	refs := make([]api.ModRef, len(jars))
	projects, ids := map[string][]int{}, map[string]int{}
	for i, j := range jars {
		k, looked := u.Known[j.SHA512]
		refs[i] = api.ModRef{Name: modName(u.Known, j), File: j.File}
		out = append(out, api.Mod{
			File: j.File, SHA512: j.SHA512, Name: refs[i].Name, ID: j.Meta.ID, Version: cmp.Or(j.Meta.Version, k.Number),
			Project: k.Project, Own: looked && k.Project == "", Disabled: j.Disabled, Unreadable: !j.Readable(),
			ByChange: turnedOffByChange(u.ByChange, jars, j), Update: updateOf(u.Found, j, k),
		})
		if k.Project != "" {
			projects[k.Project] = append(projects[k.Project], i)
		}
		if j.Meta.ID != "" {
			ids[j.Meta.ID]++
		}
	}
	for i, needs := range mods.Needs(jars) {
		add := func(on int) {
			if on != i && !slices.Contains(out[i].Needs, refs[on]) {
				out[i].Needs = append(out[i].Needs, refs[on])
				out[on].NeededBy = append(out[on].NeededBy, refs[i])
			}
		}
		for _, n := range needs {
			if len(n.Jars) == 0 {
				out[i].Needs = append(out[i].Needs, api.ModRef{Name: n.ID})
			}
			for _, on := range n.Jars {
				add(on)
			}
		}
		for _, project := range u.Known[jars[i].SHA512].Needs {
			for _, on := range inUse(jars, projects[project]) {
				add(on)
			}
		}
		out[i].Copy = len(projects[out[i].Project]) > 1 || ids[out[i].ID] > 1
	}
	return out
}

// inUse are those of the jars at that are active, or all if none is.
func inUse(jars []mods.Jar, at []int) []int {
	active := slices.DeleteFunc(slices.Clone(at), func(i int) bool { return jars[i].Disabled })
	if len(active) == 0 {
		return at
	}
	return active
}

// offByChange are the jars that a change of the game turned off, also one that has started
// and could not be noted yet.
func offByChange(s state.State) []string {
	if c := s.Change; c != nil && c.Phase == changeStarting {
		return c.ByChange
	}
	return s.Updates.ByChange
}

// mayComeBack is list, jars that a change of the game turned off, without the mods that have
// a pending change, whatever it is and on whatever copy, as their owner has yet to decide: a
// plan turns on none but these.
func mayComeBack(list []string, pending []state.PendingChange, jars []mods.Jar, known map[string]state.KnownMod) []string {
	for _, c := range pending {
		j, ok := mods.Find(jars, c.File, c.SHA512)
		if !ok {
			j = mods.Jar{File: c.File, SHA512: c.SHA512, Disabled: strings.HasSuffix(c.File, ".disabled")}
		}
		list = turnedOff(list, basesOf(jars, j, c.Project, known))
	}
	return list
}

// basesOf are the names without .disabled of j and of the other jars of its mod.
func basesOf(jars []mods.Jar, j mods.Jar, project string, known map[string]state.KnownMod) []string {
	bases := []string{j.Base()}
	for _, o := range jars {
		if sameMod(o, j, project, known) {
			bases = append(bases, o.Base())
		}
	}
	return bases
}

// sameMod reports whether o is of the mod of j, by the id that they give themselves or by
// the project; project is that of j if known does not have it.
func sameMod(o, j mods.Jar, project string, known map[string]state.KnownMod) bool {
	project = cmp.Or(known[j.SHA512].Project, project)
	return j.Meta.ID != "" && o.Meta.ID == j.Meta.ID || project != "" && known[o.SHA512].Project == project
}

// turnedOffByChange reports whether j is off because of a change of the game, one of list.
func turnedOffByChange(list []string, jars []mods.Jar, j mods.Jar) bool {
	return j.Disabled && slices.Contains(list, j.Base()) &&
		!slices.ContainsFunc(jars, func(o mods.Jar) bool { return o.File == j.Base() })
}

// updateOf is the newer version found for j, which is k, or nil; one found for another jar
// with its name is not of it.
func updateOf(found *state.Found, j mods.Jar, k state.KnownMod) *state.ModUpdate {
	if found == nil || k.Project == "" {
		return nil
	}
	for _, u := range found.Mods {
		if u.File == j.File && u.Project == k.Project && u.From == k.Number && u.To != u.From {
			return &u
		}
	}
	return nil
}

// What the log says, after "mod_": the actions of package mods and these.
const (
	modKeepOff    = "keep_off" // it was off because of a change, and stays so
	modDiscard    = "discard"
	modDiscardAll = "discard_all"
)

// jarToMark is the jar of r, if it is as it was shown.
func jarToMark(jars []mods.Jar, r api.MarkRequest) (mods.Jar, error) {
	j, err := jarNamed(jars, r.File)
	if err == nil && j.SHA512 != r.SHA512 {
		err = api.Fail(http.StatusConflict, "mods.changed", j.File)
	}
	return j, err
}

// jarNamed is the jar of the folder that Mods shows as file.
func jarNamed(jars []mods.Jar, file string) (mods.Jar, error) {
	i := slices.IndexFunc(jars, func(j mods.Jar) bool { return j.File == file })
	if i < 0 { // JSON changes each byte that is not UTF-8, as string does
		i = slices.IndexFunc(jars, func(j mods.Jar) bool { return string([]rune(j.File)) == file })
	}
	switch {
	case i < 0:
		return mods.Jar{}, api.Fail(http.StatusConflict, "mods.gone", logs.Sanitize(file))
	case !utf8.ValidString(jars[i].File):
		return mods.Jar{}, api.Fail(http.StatusConflict, "mods.bad_name", logs.Sanitize(string([]rune(jars[i].File))))
	}
	return jars[i], nil
}

// MarkMod changes only the list of pending changes, checking it against the folder. Whether
// the change can be done is for the plan.
func (d *daemon) MarkMod(user string, r api.MarkRequest) (api.Mods, error) {
	_, l, err := d.moddable()
	if err != nil {
		return api.Mods{}, err
	}
	action := mods.Action(r.Action)
	if !slices.Contains([]mods.Action{mods.ActionEnable, mods.ActionDisable, mods.ActionRemove, mods.ActionUpdate}, action) {
		return api.Mods{}, api.Fail(http.StatusBadRequest, "mods.unknown_action", logs.Sanitize(r.Action))
	}
	forgotten := d.forgotten.Load() // first: a change may end before the next line
	if err := d.notChanging(); err != nil {
		return api.Mods{}, err
	}
	jars, _, err := d.modJars(l)
	if err != nil {
		return api.Mods{}, err
	}
	j, err := jarToMark(jars, r)
	if err != nil {
		return api.Mods{}, err
	}
	change := state.PendingChange{Action: r.Action, File: j.File, SHA512: j.SHA512, User: user, At: d.o.now().UTC()}
	return d.editPending(user, func(s *state.State) (did, detail string, err error) {
		// What was read is of files that a change has replaced, or is about to.
		if d.forgotten.Load() != forgotten || changesFiles(d.ops.current()) {
			return "", "", api.Fail(http.StatusConflict, "mods.changed", j.File)
		}
		return markPending(s, jars, j, change)
	})
}

// markPending adds change, of j, to the list of s, or takes its opposite off it. did is
// empty if nothing changes.
func markPending(s *state.State, jars []mods.Jar, j mods.Jar, change state.PendingChange) (did, detail string, err error) {
	known := s.Updates.Known
	at, same := pendingOf(s.Pending, known, j)
	var before state.PendingChange
	if same { // the last look may not have seen this jar, which took the place of another
		before = s.Pending[at]
	}
	change.Name, change.Project = cmp.Or(known[j.SHA512].Name, before.Name, j.Label()), cmp.Or(known[j.SHA512].Project, before.Project)
	if at >= 0 && !same {
		if other, there := mods.Find(jars, s.Pending[at].File, s.Pending[at].SHA512); there {
			return "", "", api.Fail(http.StatusConflict, "mods.other_copy", change.Name, other.File)
		}
	}
	keepsOff := !same && change.Action == string(mods.ActionDisable) && turnedOffByChange(offByChange(*s), jars, j)
	so := change.Action == string(mods.ActionEnable) && !j.Disabled || change.Action == string(mods.ActionDisable) && j.Disabled
	switch {
	case same && before.Action == change.Action:
	case same && so && before.Action != string(mods.ActionUpdate):
		s.Pending = slices.Delete(s.Pending, at, at+1)
		did = modDiscard
	case keepsOff:
		did = modKeepOff
	case so && j.Disabled:
		return "", "", api.Fail(http.StatusConflict, "mods.already_off", change.Name)
	case so:
		return "", "", api.Fail(http.StatusConflict, "mods.already_on", change.Name)
	case change.Action == string(mods.ActionEnable) && activeCopy(jars, known, change.Project) != "":
		return "", "", api.Fail(http.StatusConflict, "mods.copy_on", change.Name, activeCopy(jars, known, change.Project))
	case at >= 0:
		s.Pending[at], did = change, change.Action
	case len(s.Pending) >= state.MaxPending:
		return "", "", api.Fail(http.StatusConflict, "mods.too_many", strconv.Itoa(state.MaxPending))
	default:
		s.Pending, did = append(s.Pending, change), change.Action
	}
	if keepsOff {
		dropByChange(s, basesOf(jars, j, change.Project, known))
	}
	return did, change.Name, nil
}

// pendingOf is the place in list of the change of the mod of j, or -1; same is whether it
// was marked on j, and not on another copy.
func pendingOf(list []state.PendingChange, known map[string]state.KnownMod, j mods.Jar) (at int, same bool) {
	if at = slices.IndexFunc(list, func(p state.PendingChange) bool {
		_, ok := mods.Find([]mods.Jar{j}, p.File, p.SHA512)
		return ok
	}); at >= 0 {
		return at, true
	}
	project := known[j.SHA512].Project
	return slices.IndexFunc(list, func(p state.PendingChange) bool {
		return project != "" && cmp.Or(p.Project, known[p.SHA512].Project) == project
	}), false
}

// activeCopy is the file of an active jar of project, or "".
func activeCopy(jars []mods.Jar, known map[string]state.KnownMod, project string) string {
	for _, j := range jars {
		if project != "" && !j.Disabled && known[j.SHA512].Project == project {
			return j.File
		}
	}
	return ""
}

// dropByChange forgets that a change of the game turned bases off: their owner did.
func dropByChange(s *state.State, bases []string) {
	s.Updates.ByChange = turnedOff(s.Updates.ByChange, bases)
	if s.Change != nil { // it takes the place of the former once it is confirmed
		s.Change.ByChange = turnedOff(s.Change.ByChange, bases)
	}
}

func (d *daemon) DiscardMods(user string, r api.DiscardRequest) (api.Mods, error) {
	if _, _, err := d.moddable(); err != nil {
		return api.Mods{}, err
	}
	if err := d.notChanging(); err != nil {
		return api.Mods{}, err
	}
	return d.discard(user, r)
}

func (d *daemon) discard(user string, r api.DiscardRequest) (api.Mods, error) {
	return d.editPending(user, func(s *state.State) (did, detail string, err error) {
		if op := d.ops.current(); changesFiles(op) { // it began meanwhile, with the list as it was
			return "", "", api.Fail(http.StatusConflict, "daemon.busy_"+op)
		}
		if r.All {
			if n := len(s.Pending); n > 0 {
				did, detail = modDiscardAll, strconv.Itoa(n)
			}
			s.Pending = nil
			return did, detail, nil
		}
		at := slices.IndexFunc(s.Pending, func(p state.PendingChange) bool { return p.File == r.File && p.SHA512 == r.SHA512 })
		if at < 0 {
			return "", "", api.Fail(http.StatusConflict, "mods.not_pending", logs.Sanitize(r.File))
		}
		detail = s.Pending[at].Name
		s.Pending = slices.Delete(s.Pending, at, at+1)
		return modDiscard, detail, nil
	})
}

// editPending saves what edit does to the list, and says in the log what it did if it did
// something, and returns the mods as they are then.
func (d *daemon) editPending(user string, edit func(*state.State) (did, detail string, err error)) (api.Mods, error) {
	var did, detail string
	var refused error
	empty := false
	saved := d.state.Update(func(s *state.State) {
		did, detail, refused = edit(s)
		if empty = did != "" && len(s.Pending) == 0; empty && s.ModsFailed != nil && !s.ModsFailed.Down {
			s.ModsFailed = nil
		}
	})
	if refused != nil {
		return api.Mods{}, refused
	}
	if err := d.syncedLater(saved, "the list of changes to mods"); err != nil {
		return api.Mods{}, cannotUse(statePath(d.p), err)
	}
	if did != "" {
		d.logEvent(user, "mod_"+did, detail)
	}
	if empty {
		d.dropUnusedNews()
	}
	return d.Mods()
}
