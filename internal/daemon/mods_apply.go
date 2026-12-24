// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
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

// ApplyMods goes on if the client leaves. It moves nothing unless the plan of r.Changes is
// still the one that r names once the new jars have been read.
func (d *daemon) ApplyMods(ctx context.Context, user string, r api.ApplyModsRequest, on func(api.Progress)) error {
	op, err := d.ops.begin(opMods, asker{user: user, id: r.ID})
	if err != nil {
		return err
	}
	d.settleChange() // one whose save failed
	d.ops.progress(op, api.StepChecking, 0, 0)
	job, err := d.agreedMods(op, r)
	if err != nil {
		return err
	}
	return d.stream(ctx, op, func(emit func(api.Progress)) (api.Progress, error) {
		if job.mods.Empty() { // it only keeps off what a change of the game turned off
			return d.keepOff(user, job)
		}
		return d.change(op, job, user, r.Now, emit)
	}, on)
}

// agreedMods is planMods for op, which it ends if the changes cannot be applied or are not
// those of r.
func (d *daemon) agreedMods(op *operation, r api.ApplyModsRequest) (changeJob, error) {
	job, err := d.planMods(op.ctx, r.Changes)
	if err == nil && len(job.problems) == 0 {
		if job.plan.ID != r.Plan {
			err = api.ErrPlanChanged
		} else if !job.mods.Empty() { // else it only keeps mods off: no backup, no room
			job.noBackup = r.Backup != nil && !*r.Backup
			job.before, job.guard, err = d.modsRoom(op.ctx, job.downloads, !job.noBackup)
		}
	}
	if err = d.checked(op, job.problems, err); err != nil {
		return changeJob{}, err
	}
	job.changeJob.same = func(news string) error { return d.sameMods(job, news) }
	return job.changeJob, nil
}

// sameMods fails if job, planned with the jars that there are now and what the new ones in
// news say, is another plan.
func (d *daemon) sameMods(job modsJob, news string) error {
	agreed := job.plan.ID
	path := filepath.Join(d.p.ServerDir, job.addons)
	jars, _, err := d.addonsRead.Scan(path)
	if err != nil {
		return cannotUse(path, err)
	}
	job.jars, job.kept = jars, d.downloaded(news)
	d.buildMods(&job, d.remember(job.kept))
	if job.plan.ID != agreed || job.downloads > 0 {
		return api.ErrPlanChanged
	}
	return nil
}

// downloaded is what the new jars in news say, by SHA-512. Only what is in a file tells what
// it is, never its name.
func (d *daemon) downloaded(news string) map[string]mods.Meta {
	jars, _, err := mods.Scan(news)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		d.log.Printf("cannot look at the new mods: %s", english(cannotUse(news, err)))
	}
	read := map[string]mods.Meta{}
	for _, j := range jars {
		if j.SHA512 != "" && j.File == j.SHA512+".jar" {
			read[j.SHA512] = j.Meta
		}
	}
	return read
}

// maxSaid is how many new jars remember keeps what they say of, at most.
const maxSaid = 1000

// saidBefore is what the new jars of earlier applies said.
func (d *daemon) saidBefore() map[string]mods.Meta {
	if said := d.said.Load(); said != nil {
		return *said
	}
	return nil
}

// remember keeps what read says with what was said before, for the next plans: a plan made
// without it would not be the one that the apply makes once it has the new jars.
func (d *daemon) remember(read map[string]mods.Meta) map[string]mods.Meta {
	said := maps.Clone(d.saidBefore())
	if said == nil {
		said = map[string]mods.Meta{}
	}
	maps.Copy(said, read)
	if len(said) > maxSaid {
		said = read
	}
	d.said.Store(&said)
	return said
}

// keepOff notes that the owner keeps off the jars of job that a change of the game turned
// off. No file moves.
func (d *daemon) keepOff(user string, job changeJob) (api.Progress, error) {
	names := namesOf(job.applied)
	saved := d.state.Update(func(s *state.State) {
		for _, c := range job.applied {
			if j, ok := mods.Find(job.jars, c.File, c.SHA512); ok {
				dropByChange(s, basesOf(job.jars, j, c.Project, job.known))
			}
		}
	})
	if err := d.syncedLater(saved, "the mods that are kept off"); err != nil {
		return api.Progress{}, cannotUse(statePath(d.p), err)
	}
	d.logEvent(user, "mod_"+modKeepOff, names)
	return api.Progress{Step: i18n.Message{Key: "mods.kept_off", Args: []string{names}}}, nil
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

// ownersOff is list, the jars that a change of the game turned off, once job is done: what
// job turns off, on, away or updates is so because its owner wants it.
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
		if j, ok := mods.Find(job.jars, c.File, c.SHA512); ok {
			theirs = append(theirs, basesOf(job.jars, j, c.Project, job.known)...)
		}
	}
	list = turnedOff(list, theirs)
	p.Off = nil
	return byChange(list, p)
}

// ownAdded are the SHA-512s of the jars sent that updates put in place and that Modrinth
// said it does not know.
func (d *daemon) ownAdded(updates []mods.Update) (own []string) {
	d.uploadMu.Lock()
	defer d.uploadMu.Unlock()
	for _, u := range updates {
		if u.Added && u.Project == "" && d.unknownUploads[u.To.SHA512] {
			own = append(own, u.To.SHA512)
		}
	}
	return own
}

// withOwn is known with the jars own as the owner's, until a look for updates says otherwise.
func withOwn(known map[string]state.KnownMod, own []string) map[string]state.KnownMod {
	if len(own) == 0 {
		return known
	}
	known = maps.Clone(known)
	if known == nil {
		known = map[string]state.KnownMod{}
	}
	for _, sha := range own {
		if _, ok := known[sha]; !ok {
			known[sha] = state.KnownMod{}
		}
	}
	return known
}

func namesOf(changes []state.ModChange) string {
	var names []string
	for _, c := range changes {
		names = append(names, c.Name)
	}
	return strings.Join(names, ", ")
}

// missing reports whether path is not there.
func missing(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}
