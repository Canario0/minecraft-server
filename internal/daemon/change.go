package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/loader"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// changeJob is a change that has passed what can be checked before anything stops.
type changeJob struct {
	kind, from, to string
	release        *loader.Release // nil: the loader and the game jars stay
	mods           mods.Plan
	downloads      int64
	before         backupPlan
	guard          *roomGuard // the server disk: downloads + extraction for a rollback
	combination    string
}

// planChange checks a change before anything stops, downloading nothing. kind is
// opUpdate, with to the hotfix accepted or "", or opUpgrade, with to the game version.
// err means there is no plan; problems block the change.
func (d *daemon) planChange(ctx context.Context, kind, to string, unstable, disableMissing bool) (changeJob, api.ChangePlan, []error, error) {
	return d.planning(ctx, kind, to, false, unstable, disableMissing)
}

// planning is planChange; with anyHotfix, an update takes the hotfix found now, if any.
func (d *daemon) planning(ctx context.Context, kind, to string, anyHotfix, unstable, disableMissing bool) (job changeJob, plan api.ChangePlan, problems []error, err error) {
	m, l, err := d.installed()
	if err != nil {
		return job, plan, nil, err
	}
	plan = api.ChangePlan{Kind: kind, From: m.GameVersion, To: m.GameVersion, Loader: m.Loader, LoaderFrom: m.LoaderVersion, LoaderTo: m.LoaderVersion}
	job.kind, job.from = kind, m.GameVersion
	if d.state.Get().Change != nil {
		problems = append(problems, api.Fail(http.StatusConflict, "update.unfinished"))
	}
	if err := d.unfinishedRestore(); err != nil {
		problems = append(problems, err)
	}
	hotfix := ""
	if kind == opUpgrade {
		if !instance.ValidVersion(to) {
			return job, plan, nil, api.Fail(http.StatusBadRequest, "loader.bad_version", to)
		}
		plan.To, plan.Confirm = to, to
		if to == m.GameVersion {
			return job, plan, append(problems, api.Fail(http.StatusConflict, "update.same_version", to)), nil
		}
		offered, err := l.Versions(ctx, channel(unstable || m.Unstable)) // a test version finds itself
		if err != nil {
			return job, plan, nil, err
		}
		down := loader.Older(m.GameVersion, to, offered)
		plan.Down = down || !slices.Contains(offered, m.GameVersion) // D12: from an unlisted one, warned all the same
		r, err := d.o.loaders.ResolveChange(ctx, l, m, to, channel(unstable), down)
		if err != nil {
			return job, plan, nil, err
		}
		job.release = &r
	} else {
		if hotfix, err = hotfixOf(ctx, l, m); err != nil {
			return job, plan, nil, err
		}
		if anyHotfix {
			to = hotfix
		}
		switch {
		case to == "":
			r, newer, err := d.o.loaders.LoaderUpdate(ctx, l, m)
			if err != nil {
				return job, plan, nil, err
			}
			if newer {
				job.release = &r
			}
		case to != hotfix: // the game never changes but to the hotfix found now
			return job, plan, nil, api.Fail(http.StatusConflict, "update.not_the_hotfix", to)
		default:
			r, err := d.o.loaders.ResolveChange(ctx, l, m, to, channel(m.Unstable), false)
			if err != nil {
				return job, plan, nil, err
			}
			job.release, plan.To = &r, to
		}
	}
	job.to = plan.To

	jars, cut, err := d.addons(l)
	if err != nil {
		return job, plan, nil, err
	}
	plan.Cut = cut
	if hotfix != "" {
		plan.Hotfix = &state.Hotfix{Version: hotfix}
	}
	if len(jars) > 0 {
		games := []string{job.to}
		if hotfix != "" && hotfix != job.to {
			games = append(games, hotfix)
		}
		modsUnstable := m.Unstable
		if kind == opUpgrade {
			modsUnstable = unstable
		}
		ins, err := d.modInputs(ctx, m, jars, games, modsUnstable)
		if err != nil {
			return job, plan, nil, err
		}
		job.mods = mods.Build(ins[0])
		plan.Mods, plan.Off = modUpdates(job.mods), offJars(job.mods.Off)
		plan.Unchecked, plan.Conflicts = unchecked(ins[0], job.mods.Unchecked), job.mods.Conflicts
		if hotfix != "" {
			in, p := ins[0], job.mods
			if len(ins) > 1 {
				in, p = ins[1], mods.Build(ins[1])
			}
			plan.Hotfix.Missing, plan.Hotfix.Unchecked = offJars(p.Off), unchecked(in, p.Unchecked)
		}
	}
	if kind == opUpdate && job.to != job.from && len(plan.Off) > 0 && !disableMissing {
		var names []string
		for _, o := range plan.Off {
			names = append(names, o.Name)
		}
		problems = append(problems, api.Fail(http.StatusConflict, "update.hotfix_missing", strings.Join(names, ", ")))
		plan.Off = nil
	}

	plan.JavaMajor = m.JavaMajor
	if r := job.release; r != nil {
		plan.LoaderTo, plan.Unstable, plan.JavaMajor = r.Build, r.Unstable, r.JavaMajor
		for _, f := range r.Files {
			job.downloads += max(f.Size, f.Max)
		}
	}
	if _, err := d.findJava(plan.JavaMajor); err == nil {
		plan.JavaFound = true
	} else {
		plan.JavaHint = "sudo apt install openjdk-" + strconv.Itoa(plan.JavaMajor) + "-jre-headless"
		problems = append(problems, api.Fail(http.StatusConflict, "update.java", strconv.Itoa(plan.JavaMajor), plan.JavaHint))
	}
	if kind == opUpdate && job.to == job.from && job.release == nil && job.mods.Empty() {
		problems = append(problems, api.Fail(http.StatusConflict, "update.nothing"))
	}

	for _, u := range job.mods.Updates {
		job.downloads += u.To.Size
	}
	job.combination = combination(job.to, plan.LoaderTo, job.mods.Updates, staying(jars, job.mods))
	plan.FailedBefore = slices.Contains(d.state.Get().Updates.Failed, job.combination)
	if err := d.changeRoom(ctx, &job); err != nil {
		problems = append(problems, err)
	}
	return job, plan, problems, nil
}

// staying are the active jars that p neither replaces nor turns off.
func staying(jars []mods.Jar, p mods.Plan) []mods.Jar {
	var out []mods.Jar
	for _, j := range jars {
		replaced := slices.ContainsFunc(p.Updates, func(u mods.Update) bool { return u.Jar == j.File })
		off := slices.ContainsFunc(p.Off, func(o mods.Off) bool { return o.File == j.File })
		if !j.Disabled && !replaced && !off {
			out = append(out, j)
		}
	}
	return out
}

// changeRoom plans the backup before, and checks the room for a rollback: its extraction
// and the downloads on the server disk, and the backup too if both are on one disk. Old
// backups that would make room are offered.
func (d *daemon) changeRoom(ctx context.Context, job *changeJob) error {
	var err error
	if job.before, err = d.planBackup(ctx); err != nil {
		return err
	}
	dir, need := d.p.ServerDir, job.before.size+job.downloads
	var offer *backup.Store
	if store := job.before.store; sameDisk(store.Dir, d.p.ServerDir) {
		dir, need, offer = store.Dir, need+job.before.size+backup.Margin, &store
	}
	job.guard, err = d.room(dir, need, offer)
	return err
}

// combination tells one set of game, loader build and active mods from another: the
// SHA-256 of them, the mods as sorted pairs of project and version, or the SHA-512 of a
// jar that stays as it is.
func combination(game, build string, updates []mods.Update, jars []mods.Jar) string {
	var active []string
	for _, u := range updates {
		if !u.Disabled {
			active = append(active, u.Project+" "+u.Version)
		}
	}
	for _, j := range jars {
		active = append(active, "jar "+j.SHA512+" "+j.File)
	}
	slices.Sort(active)
	sum := sha256.Sum256([]byte(strings.Join(append([]string{game, build}, active...), "\n")))
	return hex.EncodeToString(sum[:])
}

// UpdatePlan is what applying the updates would do, with the hotfix found now if asked.
func (d *daemon) UpdatePlan(ctx context.Context, hotfix, disableMissing bool) (api.ChangePlan, error) {
	return d.changePlan(ctx, opUpdate, "", hotfix, false, disableMissing)
}

// UpgradePlan is what changing the game to version would do.
func (d *daemon) UpgradePlan(ctx context.Context, version string, unstable bool) (api.ChangePlan, error) {
	return d.changePlan(ctx, opUpgrade, version, false, unstable, false)
}

func (d *daemon) changePlan(ctx context.Context, kind, to string, anyHotfix, unstable, disableMissing bool) (api.ChangePlan, error) {
	if err := d.notChanging(); err != nil {
		return api.ChangePlan{}, err
	}
	_, plan, problems, err := d.planning(ctx, kind, to, anyHotfix, unstable, disableMissing)
	if err != nil {
		return api.ChangePlan{}, err
	}
	plan.Players = d.playersNow(runOf(d.sup.Snapshot()))
	plan.Problems, plan.Free = blocking(problems)
	return plan, nil
}
