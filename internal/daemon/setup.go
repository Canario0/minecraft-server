package daemon

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/loader"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

var playerName = regexp.MustCompile(`^[A-Za-z0-9_]{3,16}$`)

// validate reports everything that is wrong with a request.
func validate(r api.SetupRequest) error {
	var msgs []i18n.Message
	check := func(ok bool, key string, args ...string) {
		if !ok {
			msgs = append(msgs, i18n.Message{Key: key, Args: args})
		}
	}
	check(r.AcceptEULA, "setup.eula")
	check(r.Loader == "fabric", "setup.loader", r.Loader)
	check(r.Version == "" || instance.ValidVersion(r.Version), "loader.bad_version", r.Version)
	check(r.Memory == "" || config.ValidMemory(r.Memory), "setup.memory", r.Memory)
	check(r.Admin == "" || playerName.MatchString(r.Admin), "setup.admin", r.Admin)
	if msgs != nil {
		return &api.Error{Code: http.StatusBadRequest, Msgs: msgs}
	}
	return nil
}

// checkNew refuses to set up a server over anything else. Install checks it too,
// but only after the downloads that find the version.
func checkNew(dir string) error {
	if m, err := instance.ReadManifest(dir); err == nil {
		return api.Fail(http.StatusConflict, "setup.exists", dir, m.GameVersion)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil // it does not exist, or Install will explain it
	}
	for _, e := range entries {
		// Those are what a killed setup leaves.
		if !(e.Name() == ".mcsctl" && e.IsDir()) && !instance.IsLeftover(e) {
			return &loader.Error{Msg: i18n.Message{Key: "loader.not_empty", Args: []string{dir}}, Err: instance.ErrNotEmpty}
		}
	}
	return nil
}

// Setup creates a server and waits until it runs. It goes on if the client
// leaves.
func (d *daemon) Setup(ctx context.Context, user string, r api.SetupRequest, on func(api.Progress)) error {
	if err := validate(r); err != nil {
		return err
	}
	op, err := d.ops.begin(opSetup, asker{user: user})
	if err != nil {
		return err
	}
	if err := checkNew(d.p.ServerDir); err != nil {
		d.ops.end(op)
		return err
	}

	progress := make(chan api.Progress, 64)
	result := make(chan error, 1)
	d.background(opSetup, func() {
		err := error(api.Fail(http.StatusInternalServerError, "api.internal")) // if it panics
		defer func() {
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
	warn := func(msgs ...i18n.Message) {
		for _, m := range msgs {
			emit(api.Progress{Warning: m})
		}
	}

	l, err := d.o.loaders.Get(r.Loader)
	if err != nil {
		return err
	}
	if r.Version == "" {
		step("setup.step.latest")
		versions, err := l.Versions(op.ctx, loader.Stable)
		if err != nil {
			return err
		}
		if len(versions) == 0 {
			return api.Fail(http.StatusInternalServerError, "api.internal")
		}
		r.Version = versions[0]
	}
	step("setup.step.version", r.Version)
	release, err := l.Resolve(op.ctx, r.Version, loader.Stable)
	if err != nil {
		return err
	}
	// The launch would find out too, but after all the downloads.
	if _, err := supervisor.FindJava(release.JavaMajor); err != nil {
		return err
	}
	by := ""
	if r.Admin != "" {
		by = user
	}
	// Before there is a server, so that a kill cannot leave one without it.
	if err := d.savePendingAdmin(r.Admin, by); err != nil {
		return err
	}
	_, err = d.o.loaders.Install(op.ctx, d.p.ServerDir, l, release, func(key string) { step(key) })
	if err != nil {
		if instance.Check(d.p.ServerDir) != nil {
			return errors.Join(err, d.savePendingAdmin("", ""))
		}
		d.log.Printf("the server is installed, with problems: %s", english(err))
		warn(api.Messages(err)...)
	}
	defer d.watchAdmin() // whatever happens now, there is a server

	// First, so that the memory is not lost if the rest fails.
	if err := d.createConfig(r.Memory, warn); err != nil {
		return err
	}
	if err := ensureProperties(d.p.ServerDir); err != nil {
		return err
	}
	step("setup.step.memory", d.memory())
	step("setup.step.start")
	if err := d.launch(op, true, func(m i18n.Message) { warn(m) }); err != nil {
		return err
	}
	if r.Admin == "" {
		return nil
	}
	step("setup.step.admin", r.Admin)
	replies, err := d.applyAdmin()
	for _, line := range replies {
		step("setup.step.reply", line)
	}
	return err
}

// createConfig writes the configuration, or keeps the one that there is. memory
// may be empty.
func (d *daemon) createConfig(memory string, warn func(...i18n.Message)) error {
	c := config.Default()
	if c.Server.Memory = memory; memory == "" {
		c.Server.Memory = defaultMemory()
	}
	err := os.MkdirAll(filepath.Dir(d.p.Config), 0o770)
	if err == nil {
		err = config.Create(d.p.Config, c)
	}
	switch {
	case errors.Is(err, os.ErrExist):
		if current := d.memory(); memory != "" && memory != current {
			warn(i18n.Message{Key: "setup.config_kept", Args: []string{d.p.Config, current}})
		}
		return nil
	case err != nil:
		return errors.Join(api.Fail(http.StatusInternalServerError, "setup.config_failed", d.p.Config), err)
	}
	return d.openSettings(d.p) // the next launch needs it, before the watch notices
}
