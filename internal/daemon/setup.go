// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/loader"
	"github.com/Canario0/minecraft-server/internal/present"
	catalog "github.com/Canario0/minecraft-server/internal/settings"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// versionsKept is how long a list of versions is kept: a setup asks for it on
// every screen, and Paper's takes a request for each game version.
const versionsKept = 5 * time.Minute

// versionLists keeps the lists of versions that the loaders have given, but not
// their failures, so that one can be asked again at once.
type versionLists struct {
	mu   sync.Mutex
	kept map[versionsOf]keptVersions
}

type versionsOf struct {
	loader string
	ch     loader.Channel
}

type keptVersions struct {
	at   time.Time
	list []string
}

func (v *versionLists) get(ctx context.Context, now time.Time, l loader.Loader, ch loader.Channel) ([]string, error) {
	key := versionsOf{l.Name(), ch}
	v.mu.Lock()
	k, ok := v.kept[key]
	v.mu.Unlock()
	if ok && now.Sub(k.at) < versionsKept && now.Sub(k.at) >= 0 {
		return k.list, nil
	}
	list, err := l.Versions(ctx, ch)
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.kept == nil {
		v.kept = map[versionsOf]keptVersions{}
	}
	v.kept[key] = keptVersions{now, list}
	return list, nil
}

func channel(unstable bool) loader.Channel {
	if unstable {
		return loader.Unstable
	}
	return loader.Stable
}

// loader returns the loader called name, or the first one if it is empty.
func (d *daemon) loader(name string) (loader.Loader, error) {
	names := d.o.loaders.Names()
	if name == "" && len(names) > 0 {
		name = names[0]
	}
	if !slices.Contains(names, name) {
		return nil, api.Fail(http.StatusBadRequest, "setup.loader", name, strings.Join(names, ", "))
	}
	return d.o.loaders.Get(name)
}

func (d *daemon) findJava(major int) (string, error) {
	if d.o.findJava != nil {
		return d.o.findJava(major)
	}
	return supervisor.FindJava(major)
}

// setupState says what a setup would find in the folder of the server, as
// Status.Setup, and the manifest if there is a server. err is for a folder that
// cannot be read.
func (d *daemon) setupState() (string, instance.Manifest, error) {
	if err := d.checkFolders().gone; err != nil {
		return "", instance.Manifest{}, err
	}
	return d.foundSetup()
}

// foundSetup is setupState without a look at the folders, for the status.
func (d *daemon) foundSetup() (string, instance.Manifest, error) {
	found, m, err := instance.FoundServer(d.p.ServerDir)
	switch {
	case err != nil:
		return "", m, err
	case found == "new":
		return api.SetupNew, m, nil
	case found == "foreign":
		return d.foreignOrInterrupted(), m, nil
	}
	// A configuration that cannot be read is a problem of its own, in the warnings.
	_, err = os.Stat(d.p.Config)
	switch {
	case found == "server" && errors.Is(err, os.ErrNotExist):
		return api.SetupRecover, m, nil
	case found == "broken" && errors.Is(err, os.ErrNotExist):
		return d.foreignOrInterrupted(), m, nil
	}
	// Our server, perhaps with a broken manifest, which the status gives as the
	// reason: never somebody else's.
	return "", m, nil
}

// foreignOrInterrupted tells the files of a setup that was cut short, perhaps by a
// power cut while it placed them, from any others. Only the first ones can go away.
func (d *daemon) foreignOrInterrupted() string {
	if loader.Interrupted(d.p.ServerDir) {
		return api.SetupInterrupted
	}
	return api.SetupForeign
}

// entries are the first names of what there is in dir that counts, and how many
// there are.
func entries(dir string) (names []string, n int) {
	all, _ := os.ReadDir(dir) // sorted by name
	for _, e := range all {
		if instance.Unused(dir, e) {
			continue
		}
		if n++; len(names) < api.MaxEntries {
			names = append(names, e.Name())
		}
	}
	return names, n
}

// SetupOptions does not fail if the versions cannot be listed: it says why, so
// that they can be asked for again, and gives the rest.
func (d *daemon) SetupOptions(ctx context.Context, name string, unstable bool) (api.SetupOptions, error) {
	l, err := d.loader(name)
	if err != nil {
		return api.SetupOptions{}, err
	}
	saved, m, err := d.setupState()
	if err != nil {
		return api.SetupOptions{}, err
	}
	total := machineMemory()
	o := api.SetupOptions{
		State: saved, Dir: d.p.ServerDir, Loaders: d.o.loaders.Names(), Loader: l.Name(),
		Versions: []string{}, MemoryTotal: total, MemoryDefault: defaultMemory(),
	}
	if saved == api.SetupForeign {
		o.Entries, o.EntryCount = entries(d.p.ServerDir)
	}
	if saved == api.SetupRecover {
		world, _ := instance.Property(d.p.ServerDir, "level-name") // the world is not what is asked
		o.Found = &api.Found{Loader: m.Loader, GameVersion: m.GameVersion, World: world}
	}
	versions, err := d.versions.get(ctx, d.o.now(), l, channel(unstable))
	switch {
	case ctx.Err() != nil:
		return api.SetupOptions{}, ctx.Err()
	case err != nil:
		d.log.Printf("cannot list the versions of %s: %s", l.Name(), english(err))
		o.VersionsError = append([]i18n.Message{{Key: "setup.versions_failed", Args: []string{present.Capital(l.Name())}}}, api.Messages(err)...)
	default:
		o.Versions = versions[:min(len(versions), api.MaxVersions)]
		o.MoreVersions = len(versions) > api.MaxVersions
	}
	return o, nil
}

// SetupVersions has all the versions, from the same list as SetupOptions: once that has
// been asked, the loader is not asked again for a while.
func (d *daemon) SetupVersions(ctx context.Context, name string, unstable bool) (api.SetupVersions, error) {
	l, err := d.loader(name)
	if err != nil {
		return api.SetupVersions{}, err
	}
	versions, err := d.versions.get(ctx, d.o.now(), l, channel(unstable))
	if err != nil {
		if ctx.Err() == nil {
			d.log.Printf("cannot list the versions of %s: %s", l.Name(), english(err))
		}
		return api.SetupVersions{}, err
	}
	return api.SetupVersions{Loader: l.Name(), Versions: versions}, nil
}

// SetupPlan finds what a setup would install, as the setup does, and looks for
// its Java.
func (d *daemon) SetupPlan(ctx context.Context, name, version string, unstable bool) (api.SetupPlan, error) {
	l, err := d.loader(name)
	if err != nil {
		return api.SetupPlan{}, err
	}
	if version != "" && !instance.ValidVersion(version) {
		return api.SetupPlan{}, api.Fail(http.StatusBadRequest, "loader.bad_version", version)
	}
	ch := channel(unstable)
	if version == "" {
		versions, err := d.versions.get(ctx, d.o.now(), l, ch)
		if err != nil {
			return api.SetupPlan{}, err
		}
		if len(versions) == 0 { // a loader fails instead
			return api.SetupPlan{}, api.Fail(http.StatusInternalServerError, "api.internal")
		}
		version = versions[0]
	}
	r, err := l.Resolve(ctx, version, ch)
	if err != nil {
		return api.SetupPlan{}, err
	}
	p := api.SetupPlan{Loader: r.Loader, Version: r.Game, Build: r.Build, Unstable: r.Unstable, JavaMajor: r.JavaMajor}
	if _, err := d.findJava(r.JavaMajor); err == nil {
		p.JavaFound = true
	} else {
		p.JavaHint = "sudo apt install openjdk-" + strconv.Itoa(r.JavaMajor) + "-jre-headless"
	}
	return p, nil
}

// validate reports everything that is wrong with a request.
func validate(r api.SetupRequest, loaders []string) error {
	var msgs []i18n.Message
	memory := machineMemory()
	check := func(ok bool, key string, args ...string) {
		if !ok {
			msgs = append(msgs, i18n.Message{Key: key, Args: args})
		}
	}
	if r.Recover {
		check(r.Loader == "" && r.Version == "" && r.Admin == "" && !r.Open && !r.Unstable && !r.Hardcore && r.BackupsEvery == "" && r.BackupsKeep == nil && len(r.Mods) == 0, "setup.recover_only_memory")
	} else {
		check(r.AcceptEULA, "setup.eula")
		check(slices.Contains(loaders, r.Loader), "setup.loader", r.Loader, strings.Join(loaders, ", "))
		check(r.Version == "" || instance.ValidVersion(r.Version), "loader.bad_version", r.Version)
	}
	check(r.Memory == "" || config.ValidMemory(r.Memory), "setup.memory", r.Memory)
	if config.ValidMemory(r.Memory) { // no more than the machine has, as config set says
		if it, ok := catalog.Find("server.memory"); ok {
			msgs = append(msgs, api.Messages(it.Check(r.Memory, memory))...)
		}
	}
	check(r.BackupsEvery == "" || validSetting("backups.every", r.BackupsEvery, memory), "setup.backups_every", r.BackupsEvery)
	check(r.BackupsKeep == nil || validSetting("backups.keep", strconv.Itoa(*r.BackupsKeep), memory), "setup.backups_keep", strconv.Itoa(config.KeepMax))
	check(r.Recover || r.Admin == "" || instance.ValidPlayerName(r.Admin), "setup.admin", r.Admin)
	if msgs != nil {
		return &api.Error{Code: http.StatusBadRequest, Msgs: msgs}
	}
	return nil
}

func validSetting(key, value string, memory uint64) bool {
	it, ok := catalog.Find(key)
	return ok && it.Check(value, memory) == nil
}

// checkNew refuses to set up a server over anything else. Install checks it too,
// but only after the downloads that find the version.
func (d *daemon) checkNew() error {
	dir := d.p.ServerDir
	if err := d.unfinishedDeletion(); err != nil {
		return err
	}
	saved, m, err := d.setupState()
	switch {
	case err != nil:
		return err
	case saved == api.SetupNew, saved == api.SetupInterrupted: // Install removes what it left
		return nil
	case saved == api.SetupRecover:
		return api.Fail(http.StatusConflict, "setup.exists_unconfigured", dir, m.GameVersion)
	case saved == "" && m.GameVersion == "": // its manifest is broken
		return api.Fail(http.StatusConflict, "setup.exists_broken", dir)
	case saved == "":
		return api.Fail(http.StatusConflict, "setup.exists", dir, m.GameVersion)
	}
	return i18n.NewError(instance.ErrNotEmpty, "loader.not_empty", dir)
}

// recoverServer keeps the server that is there, which has no settings, and writes them.
func (d *daemon) recoverServer(user string, r api.SetupRequest, on func(api.Progress)) error {
	return d.operate(opSetup, asker{user: user}, func(op *operation) error {
		d.ops.restarting(op, false)
		if err := d.unfinishedDeletion(); err != nil {
			return err
		}
		found, _, err := d.setupState()
		switch {
		case err != nil:
			return err
		case found == api.SetupNew:
			return api.Fail(http.StatusConflict, "setup.recover_new", d.p.ServerDir)
		case found == api.SetupForeign:
			return api.Fail(http.StatusConflict, "setup.recover_foreign", d.p.ServerDir)
		case found == api.SetupInterrupted:
			return api.Fail(http.StatusConflict, "setup.recover_interrupted", d.p.ServerDir)
		case found == "":
			return api.Fail(http.StatusConflict, "setup.recover_configured", d.p.Config)
		}
		d.record(user, opSetup, "recover")
		if c := d.pendingFor(); c != nil {
			// The setup that placed this server did not write what it chose: that is
			// written now, with the memory asked for here.
			choices := *c
			if r.Memory != "" {
				choices.Memory = r.Memory
			}
			if err := d.writeChoices(&choices); err != nil {
				return err
			}
		} else {
			// A setup that never placed this server has nothing to write to it.
			if err := d.forgetOtherSetup(); err != nil {
				return err
			}
			if err := d.createConfig(&state.Setup{Memory: r.Memory}); err != nil {
				return err
			}
		}
		on(api.Progress{Step: i18n.Message{Key: "setup.step.recovered", Args: []string{d.p.Config}}})
		on(api.Progress{Step: i18n.Message{Key: "setup.step.memory", Args: []string{d.memory()}}})
		return nil
	})
}

// Setup creates a server and waits until it runs. It goes on if the client
// leaves.
func (d *daemon) Setup(ctx context.Context, user string, r api.SetupRequest, on func(api.Progress)) error {
	if err := validate(r, d.o.loaders.Names()); err != nil {
		return err
	}
	if err := d.checkConfig(r); err != nil {
		return err
	}
	if r.Recover {
		return d.recoverServer(user, r, on)
	}
	if l, err := d.o.loaders.Get(r.Loader); err == nil && l.AddonsDir() == "" && len(r.Mods) > 0 {
		return api.Fail(http.StatusBadRequest, "mods.vanilla")
	}
	op, err := d.ops.begin(opSetup, asker{user: user})
	if err != nil {
		return err
	}
	if err := d.checkNew(); err != nil {
		d.ops.end(op)
		return err
	}
	// The files that it places, before its settings, are not another server.
	d.creating.Store(true)

	progress := make(chan api.Progress, 64)
	result := make(chan error, 1)
	d.background(opSetup, func() {
		err := error(api.Fail(http.StatusInternalServerError, "api.internal")) // if it panics
		defer func() {
			d.creating.Store(false) // before the operation ends, so the status never shows neither
			// The panic is in the log before the person is told to look there.
			if v := recover(); v != nil {
				api.LogPanic(d.log, opSetup, v)
			}
			d.ops.end(op)
			result <- err
		}()
		d.record(user, opSetup, strings.TrimSpace(r.Loader+" "+r.Version))
		err = d.outcome(op, d.setup(op, user, r, func(p api.Progress) {
			select {
			case progress <- p:
			default: // nobody reads, and the setup does not wait for anybody
			}
		}))
	})
	for {
		select {
		case p := <-progress:
			on(p)
		case err := <-result:
			for len(progress) > 0 {
				on(<-progress)
			}
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (d *daemon) setup(op *operation, user string, r api.SetupRequest, emit func(api.Progress)) error {
	step := func(key string, args ...string) {
		emit(api.Progress{Step: i18n.Message{Key: key, Args: args}})
	}

	l, err := d.o.loaders.Get(r.Loader)
	if err != nil {
		return err
	}
	if r.Version == "" {
		step("setup.step.latest")
		versions, err := l.Versions(op.ctx, channel(r.Unstable))
		if err != nil {
			return err
		}
		if len(versions) == 0 {
			return api.Fail(http.StatusInternalServerError, "api.internal")
		}
		r.Version = versions[0]
	}
	step("setup.step.version", present.Capital(r.Loader), r.Version)
	release, err := l.Resolve(op.ctx, r.Version, channel(r.Unstable))
	if err != nil {
		return err
	}
	// The launch would find out too, but after all the downloads.
	if _, err := d.findJava(release.JavaMajor); err != nil {
		return err
	}
	by := ""
	if r.Admin != "" {
		by = user
	}
	if err := d.ops.fix(op); err != nil {
		return err
	}
	release.Install = rand.Text()
	choices := &state.Setup{
		Install: release.Install, Open: r.Open, Hardcore: r.Hardcore, Memory: r.Memory,
		BackupsEvery: r.BackupsEvery, BackupsKeep: r.BackupsKeep,
	}
	// What was found and marked for any server before is not of this one.
	d.lastBlamed.Store(nil)
	// Before there is a server, so that a kill or a cut cannot leave one without them:
	// if the service ends before it writes them, it writes them when it begins again.
	if err := d.syncedLater(d.forgetUpdates(func(s *state.State) {
		s.PendingSetup, s.ModsFailed = choices, nil
		s.PendingAdmin, s.PendingAdminBy, s.PendingAdminOf = r.Admin, by, release.Install
	}), "the pending setup"); err != nil {
		return cannotUse(statePath(d.p), err)
	}
	_, err = d.o.loaders.Install(op.ctx, d.p.ServerDir, l, release, func(key string) { step(key) })
	if err != nil {
		if instance.Check(d.p.ServerDir) != nil {
			return errors.Join(err, d.savePendingAdmin("", ""), d.forgetPendingSetup())
		}
		d.log.Printf("the server is installed, with problems: %s", english(err))
		warn(emit, api.Messages(err)...)
	}
	defer d.watchAdmin() // whatever happens now, there is a server

	placed, err := d.installMods(op.ctx, l, release.Game, r.Mods, r.Unstable, emit)
	if err != nil && op.ctx.Err() != nil {
		return err
	}
	if err := d.writeChoices(choices); err != nil {
		return err
	}
	if err != nil { // a half jar stays: never started with
		return d.failFirstStart(op, err)
	}
	step("setup.step.memory", d.memory())
	step("setup.step.start")
	if err := d.launch(op, true, func(m i18n.Message) bool { warn(emit, m); return false }); err != nil {
		if leftStopped(err) { // the server is installed, and the administrator waits for its first start
			if placed > 0 {
				warn(emit, i18n.Message{Key: "mods.unchecked"})
			}
			warn(emit, api.First(err))
			return nil
		}
		if placed > 0 {
			return d.failFirstStart(op, err)
		}
		return err
	}
	if r.Admin == "" {
		return nil
	}
	step("setup.step.admin", r.Admin)
	replies, err := d.applyAdmin(op.ctx)
	for _, line := range replies {
		step("setup.step.reply", line)
	}
	return err
}

// writeChoices writes what a setup chose and that is not in the files of the server:
// the settings first, so that the memory is not lost if the rest fails, then
// server.properties if it is not there. Only then are the choices forgotten.
func (d *daemon) writeChoices(c *state.Setup) error {
	if err := d.createConfig(c); err != nil {
		return err
	}
	if err := ensureProperties(d.p.ServerDir, c.Open, c.Hardcore); err != nil {
		return err
	}
	return d.forgetPendingSetup()
}

// pendingFor is what a setup still has to write, if it is for the server that is in the
// folder now: the one it placed, and not one put there after it.
func (d *daemon) pendingFor() *state.Setup {
	c := d.state.Get().PendingSetup
	if c == nil || c.Install == "" {
		return nil
	}
	m, err := instance.ReadManifest(d.p.ServerDir)
	if err != nil || m.Install != c.Install {
		return nil
	}
	return c
}

// forgetPendingSetup drops the pending setup, if there is one.
func (d *daemon) forgetPendingSetup() error {
	if d.state.Get().PendingSetup == nil {
		return nil
	}
	if err := d.syncedLater(d.state.Update(func(s *state.State) { s.PendingSetup = nil }), "the pending setup"); err != nil {
		return cannotUse(statePath(d.p), err)
	}
	return nil
}

// forgetOtherSetup drops the pending setup, and the administrator it chose, if it is of
// another server than the one that is there.
func (d *daemon) forgetOtherSetup() error {
	if d.state.Get().PendingSetup == nil || d.pendingFor() != nil {
		return nil
	}
	if err := d.savePendingAdmin("", ""); err != nil {
		return err
	}
	return d.forgetPendingSetup()
}

// finishSetup writes what a setup chose, if the service ended after the files of the
// server were in place and before it wrote them. Without the files the choices wait for
// the next setup, which replaces them.
func (d *daemon) finishSetup() {
	c := d.state.Get().PendingSetup
	if c == nil || instance.Check(d.p.ServerDir) != nil {
		return
	}
	if d.pendingFor() == nil {
		d.log.Printf("the settings of a setup that did not finish are not for the server that is there now; forgetting them")
		if err := d.forgetOtherSetup(); err != nil {
			d.log.Printf("cannot forget them: %s", english(err))
		}
		return
	}
	d.log.Printf("a setup ended before writing its settings; writing them now")
	if err := d.writeChoices(c); err != nil {
		d.log.Printf("cannot write the settings of the setup: %s", english(err))
	}
}

// createConfig writes the configuration with what a setup chose. If there is one
// already, what was chosen replaces what it has, and the rest of it stays.
func (d *daemon) createConfig(c *state.Setup) error {
	cfg := config.Default()
	cfg.Server.Memory = cmp.Or(c.Memory, defaultMemory())
	if every, err := time.ParseDuration(c.BackupsEvery); err == nil {
		cfg.Backups.Every = every
	}
	if c.BackupsKeep != nil {
		cfg.Backups.Keep = *c.BackupsKeep
	}
	err := os.MkdirAll(filepath.Dir(d.p.Config), 0o770)
	if err == nil {
		err = config.Create(d.p.Config, cfg)
	}
	wrote := true
	if errors.Is(err, os.ErrExist) {
		wrote, err = d.writeChosen(c)
	}
	if errors.Is(err, fsutil.ErrNotDurable) {
		d.log.Printf("the settings are saved, but %v", err)
		err = nil
	}
	if err != nil {
		return errors.Join(api.Fail(http.StatusInternalServerError, "setup.config_failed", d.p.Config), err)
	}
	if !wrote {
		return nil
	}
	d.openSettings(d.p) // the next launch needs it, before the watch notices
	return nil
}

// writeChosen writes what a setup chose in the configuration that there is: it reads
// and writes the file as one change, as a save of the settings does.
func (d *daemon) writeChosen(c *state.Setup) (wrote bool, err error) {
	if !chosen(c.Memory, c.BackupsEvery, c.BackupsKeep) {
		return false, nil
	}
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	cur, rev, err := config.Load(d.p.Config)
	if err != nil {
		return false, err
	}
	changes := map[string]string{}
	if c.Memory != "" && c.Memory != cur.Server.Memory {
		changes["server.memory"] = c.Memory
	}
	if every, err := time.ParseDuration(c.BackupsEvery); err == nil && every != cur.Backups.Every {
		changes["backups.every"] = config.FormatDuration(every)
	}
	if c.BackupsKeep != nil && *c.BackupsKeep != cur.Backups.Keep {
		changes["backups.keep"] = strconv.Itoa(*c.BackupsKeep)
	}
	if len(changes) == 0 {
		return false, nil
	}
	w, err := config.Prepare(d.p.Config, rev, changes)
	if err != nil {
		return false, err
	}
	return true, fsutil.WriteAtomic(w.Path, w.Data, w.Mode)
}

func chosen(memory, every string, keep *int) bool {
	return memory != "" || every != "" || keep != nil
}

// checkConfig refuses a setup whose choices could not be saved in the configuration
// that there is, before it downloads or changes anything.
func (d *daemon) checkConfig(r api.SetupRequest) error {
	if !chosen(r.Memory, r.BackupsEvery, r.BackupsKeep) {
		return nil
	}
	_, _, err := config.Load(d.p.Config)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return errors.Join(api.Fail(http.StatusConflict, "setup.config_unreadable", d.p.Config), err)
}
