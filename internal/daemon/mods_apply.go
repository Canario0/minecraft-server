package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// modsNew is the folder, in the work area, of the new jars of the pending changes, each
// called as its SHA-512. They stay there if the changes are not applied, for the next try.
const modsNew = "mods-new"

// ApplyMods goes on if the client leaves. It moves nothing unless the plan is still the one
// that r names once the new jars have been read.
func (d *daemon) ApplyMods(ctx context.Context, user string, r api.ApplyModsRequest, on func(api.Progress)) error {
	op, err := d.ops.begin(opMods, asker{user: user, id: r.ID})
	if err != nil {
		return err
	}
	d.settleChange() // one whose save failed
	d.ops.progress(op, api.StepChecking, 0, 0)
	d.newsMu.Lock() // until it ends: nobody removes what it downloads
	job, err := d.agreedMods(op, r)
	if err != nil {
		d.newsMu.Unlock()
		return err
	}
	return d.stream(ctx, op, func(emit func(api.Progress)) (api.Progress, error) {
		defer d.newsMu.Unlock()
		return d.change(op, job, user, r.Now, emit)
	}, on)
}

// agreedMods is planMods for op, which it ends if the changes cannot be applied or are not
// those of r.
func (d *daemon) agreedMods(op *operation, r api.ApplyModsRequest) (changeJob, error) {
	job, err := d.planMods(op.ctx)
	if err == nil && len(job.problems) == 0 {
		if job.plan.ID != r.Plan {
			err = api.ErrPlanChanged
		} else {
			job.noBackup = !job.plan.Backup
			if r.Backup != nil {
				job.noBackup = !*r.Backup
			}
			job.before, job.guard, err = d.modsRoom(op.ctx, job.downloads, !job.noBackup)
			if keptInTheWay(err) { // they go, and are downloaded again: the plan stays the same
				d.log.Print("the mods downloaded for the pending changes are removed to make room")
				d.dropNews()
				job.kept = nil
				job.downloads = job.sized()
				job.before, job.guard, err = d.modsRoom(op.ctx, job.downloads, !job.noBackup)
			}
		}
	}
	if err = d.checked(op, job.problems, err); err != nil {
		return changeJob{}, err
	}
	if !job.base.Offline { // else what is of use is not known
		d.sweepNews(job.in)
	}
	job.changeJob.same = func() error { return d.sameMods(job) }
	return job.changeJob, nil
}

// sameMods fails if job, planned with the jars that there are now and what the new ones say,
// is another plan.
func (d *daemon) sameMods(job modsJob) error {
	agreed := job.plan.ID
	path := filepath.Join(d.p.ServerDir, job.addons)
	jars, _, err := d.addonsRead.Scan(path)
	if err != nil {
		return cannotUse(path, err)
	}
	job.jars = jars
	d.buildMods(&job)
	if job.plan.ID != agreed || job.downloads > 0 {
		return api.ErrPlanChanged
	}
	return nil
}

func (d *daemon) newsDir() string { return filepath.Join(d.restoreWork(), modsNew) }

// keptMods is what the downloads that are here say, by SHA-512. Only what is in a file tells
// what it is, never its name.
func (d *daemon) keptMods() map[string]mods.Meta {
	jars, _, err := d.newsRead.Scan(d.newsDir())
	if err != nil {
		d.log.Printf("cannot look at the mods downloaded before: %s", english(cannotUse(d.newsDir(), err)))
	}
	kept := map[string]mods.Meta{}
	for _, j := range jars {
		if j.SHA512 != "" && j.File == j.SHA512+".jar" {
			kept[j.SHA512] = j.Meta
		}
	}
	return kept
}

// sweepNews removes the downloads that no plan of in could use. One that this plan does not
// need stays: without what it says, the plan could be again the one that needs it.
func (d *daemon) sweepNews(in mods.Input) {
	kept, use := d.keptMods(), map[string]bool{}
	for _, versions := range []map[string]mods.Version{in.Latest, in.Deps} {
		for v := range maps.Values(versions) {
			if f, ok := v.Primary(); ok {
				use[f.SHA512+".jar"] = true
			}
		}
	}
	entries, _ := os.ReadDir(d.newsDir()) // what cannot be read fails when it is written
	for _, e := range entries {
		if _, whole := kept[strings.TrimSuffix(e.Name(), ".jar")]; !whole || !use[e.Name()] {
			d.remove(filepath.Join(d.newsDir(), e.Name()))
		}
	}
}

func (d *daemon) dropNews() { d.remove(d.newsDir()) }

// keptInTheWay reports whether err is a lack of room that the kept downloads take part of.
func keptInTheWay(err error) bool {
	return slices.ContainsFunc(api.Messages(err), func(m i18n.Message) bool { return m.Key == "mods.kept_space" })
}

// dropUnusedNews removes the downloads if there are no pending changes for them, once no
// apply uses them.
func (d *daemon) dropUnusedNews() {
	if !d.newsMu.TryLock() { // the apply that uses them removes what is of no use
		return
	}
	defer d.newsMu.Unlock()
	if len(d.state.Get().Pending) == 0 {
		d.dropNews()
	}
}

// keptSize is how many bytes the downloads that are kept take.
func (d *daemon) keptSize() (n int64) {
	entries, _ := os.ReadDir(d.newsDir())
	for _, e := range entries {
		if info, err := e.Info(); err == nil {
			n += info.Size()
		}
	}
	return n
}

// marked is moves with what tells the jars that cannot be read.
func (d *daemon) marked(moves []state.Move) []state.Move {
	for i, m := range moves {
		if m.SHA512 == "" {
			moves[i].Mark = markOf(filepath.Join(d.p.ServerDir, m.From))
		}
	}
	return moves
}

// folderAfter is state.ModsBefore.Folder for the jars of the folder addons once moves are done.
func folderAfter(addons string, jars []mods.Jar, moves []state.Move) string {
	files := map[string]string{}
	for _, j := range jars {
		files[j.File] = j.SHA512
	}
	for _, m := range moves {
		if filepath.Dir(m.From) == addons {
			delete(files, filepath.Base(m.From))
		}
		if filepath.Dir(m.To) == addons {
			files[filepath.Base(m.To)] = m.SHA512
		}
	}
	return folderOf(files)
}

// folderOf tells a set of jars, their SHA-512 by file name, from any other.
func folderOf(files map[string]string) string {
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		h.Write([]byte(name + "\x00" + files[name] + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ownersOff is list, the jars that a change of the game turned off, once job is done: what
// job turns off, on or away is so because its owner wants it.
func ownersOff(list []string, job changeJob) []string {
	p := job.mods
	var theirs []string
	for _, o := range slices.Concat(p.Off, p.Removed) {
		theirs = append(theirs, strings.TrimSuffix(o.File, ".disabled"))
	}
	for _, on := range p.Enabled {
		theirs = append(theirs, strings.TrimSuffix(on.File, ".disabled"))
	}
	for _, c := range job.applied {
		if j, ok := mods.Find(job.jars, c.File, c.SHA512); ok && c.Action != string(mods.ActionUpdate) {
			theirs = append(theirs, basesOf(job.jars, j, c.Project, job.known)...)
		}
	}
	list = turnedOff(list, theirs)
	p.Off = nil
	return byChange(list, p)
}

func namesOf(changes []state.PendingChange) string {
	var names []string
	for _, c := range changes {
		names = append(names, c.Name)
	}
	return strings.Join(names, ", ")
}

// modsApplied notes in s that its change to mods is in place: what it carried out leaves the
// list, and it is the one that can be undone. former is the ID of the one that could be.
func modsApplied(s *state.State) (former string) {
	c := s.Change
	s.Pending = slices.DeleteFunc(s.Pending, func(p state.PendingChange) bool {
		return slices.ContainsFunc(c.Applied, func(a state.PendingChange) bool {
			return a.File == p.File && a.SHA512 == p.SHA512 && a.Action == p.Action && a.At.Equal(p.At)
		})
	})
	if s.ModsBefore != nil && s.ModsBefore.ID != c.ID {
		former = s.ModsBefore.ID
	}
	s.ModsFailed = nil
	s.ModsBefore = &state.ModsBefore{ID: c.ID, User: c.User, At: c.At, Moves: slices.Clone(c.Moves), Folder: c.Folder}
	return former
}

// missing reports whether path is not there.
func missing(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}
