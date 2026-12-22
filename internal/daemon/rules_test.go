// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// PID 0 is not a process: a signal to it goes to every process of the group.
func TestAbandonWithoutMinecraft(t *testing.T) {
	var log bytes.Buffer
	abandon(newLog(&log), 0, nil, time.Second)
	if log.Len() != 0 {
		t.Errorf("%q", log.String())
	}
}

// Only the operation that was named is cancelled, and only while it can be.
func TestCancelOne(t *testing.T) {
	for _, tt := range []struct {
		name, id     string
		by           asker
		late, closed bool
		want         error
	}{
		{opRestart, "a", asker{id: "a"}, false, false, nil},
		{opRestart, "b", asker{id: "a"}, false, false, api.ErrOtherOperation},
		{opRestart, "", asker{id: "a"}, false, false, api.ErrOtherOperation},
		{opRestart, "a", asker{id: "a"}, true, false, api.ErrTooLate},
		{opStop, "a", asker{id: "a", sure: true}, false, false, api.ErrTooLate},
		{opStart, "a", asker{id: "a"}, false, false, api.ErrTooLate},
		{opRestart, "a", asker{id: "a"}, false, true, supervisor.ErrShuttingDown},
	} {
		o := newOperations()
		op, err := o.begin(tt.name, tt.by)
		must(t, err)
		o.closed = tt.closed
		why := errors.New("why")
		ended, err := o.cancelOne(tt.id, tt.late, why)
		if !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) || (ended != nil) != (tt.want == nil) {
			t.Errorf("%+v: %v", tt, err)
		}
		if got := context.Cause(op.ctx); (got == why) != (tt.want == nil) || (got != nil) != (tt.want == nil) {
			t.Errorf("%+v: cancelled because of %v", tt, got)
		}
		o.end(op)
	}
	if _, err := newOperations().cancelOne("", false, nil); !errors.Is(err, api.ErrOtherOperation) {
		t.Errorf("nothing in progress: %v", err)
	}
}

func TestRecoverTakesOnlyTheMemory(t *testing.T) {
	keep := 3
	for name, change := range map[string]func(*api.SetupRequest){
		"loader": func(r *api.SetupRequest) { r.Loader = "fabric" }, "version": func(r *api.SetupRequest) { r.Version = "26.3" },
		"admin": func(r *api.SetupRequest) { r.Admin = "Ana" }, "open": func(r *api.SetupRequest) { r.Open = true },
		"unstable": func(r *api.SetupRequest) { r.Unstable = true }, "hardcore": func(r *api.SetupRequest) { r.Hardcore = true },
		"backups": func(r *api.SetupRequest) { r.BackupsEvery = "12h" }, "keep": func(r *api.SetupRequest) { r.BackupsKeep = &keep },
	} {
		r := api.SetupRequest{Recover: true}
		if err := validate(r, nil); err != nil {
			t.Fatal(err)
		}
		change(&r)
		t.Run(name, func(t *testing.T) { wantKey(t, validate(r, nil), "setup.recover_only_memory") })
	}
}

// What a jar says is only taken from one that is what its name promises.
func TestDownloadedJarsAreNamedByTheirSum(t *testing.T) {
	m := newMachine(t)
	d := m.boot().d
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "one.jar"), []byte("one"), 0o644))
	jars, _, err := mods.Scan(dir)
	if err != nil || len(jars) != 1 {
		t.Fatalf("%v %v", jars, err)
	}
	if got := d.downloaded(dir); len(got) != 0 {
		t.Errorf("a jar with a name of its own: %v", got)
	}
	must(t, os.Rename(filepath.Join(dir, "one.jar"), filepath.Join(dir, jars[0].SHA512+".jar")))
	must(t, os.WriteFile(filepath.Join(dir, "two.jar"), []byte("two"), 0o644))
	if got := d.downloaded(dir); len(got) != 1 {
		t.Errorf("%v", got)
	}
	if got := d.downloaded(filepath.Join(dir, "none")); len(got) != 0 {
		t.Errorf("no folder: %v", got)
	}
}

// What the new jars said does not grow for ever.
func TestWhatJarsSaidIsBounded(t *testing.T) {
	d := &daemon{}
	many := map[string]mods.Meta{}
	for i := range maxSaid {
		many[strconv.Itoa(i)] = mods.Meta{}
	}
	if got := d.remember(many); len(got) != maxSaid {
		t.Errorf("%d kept, want %d", len(got), maxSaid)
	}
	if got := d.remember(map[string]mods.Meta{"one more": {}}); len(got) != 1 || len(d.saidBefore()) != 1 {
		t.Errorf("%d kept after one more", len(got))
	}
}

// An empty folder is not something that Minecraft wrote.
func TestSetAsideOnlyWhatWasWritten(t *testing.T) {
	m := newMachine(t)
	d := m.boot().d
	aside := func() int {
		all, err := filepath.Glob(d.p.ServerDir + ".written-after-removal-*")
		must(t, err)
		return len(all)
	}
	must(t, os.MkdirAll(d.p.ServerDir, 0o750))
	empty(t, d.p.ServerDir)
	d.setAside()
	if _, err := os.Stat(d.p.ServerDir); err != nil || aside() != 0 {
		t.Errorf("an empty folder was moved: %v", err)
	}
	must(t, os.WriteFile(filepath.Join(d.p.ServerDir, "level.dat"), nil, 0o644))
	d.setAside()
	if _, err := os.Stat(d.p.ServerDir); !os.IsNotExist(err) || aside() != 1 {
		t.Errorf("what was written stays: %v", err)
	}
}

// Who asked for the administrator is kept too: the history says it.
func TestPendingAdminKeepsWhoAsked(t *testing.T) {
	m := newMachine(t)
	d := m.boot().d
	for _, who := range [][2]string{{"Ana", "one"}, {"Ana", "two"}, {"Bob", "two"}, {"", ""}} {
		must(t, d.savePendingAdmin(who[0], who[1]))
		if s := d.state.Get(); s.PendingAdmin != who[0] || s.PendingAdminBy != who[1] {
			t.Errorf("%v: %q by %q", who, s.PendingAdmin, s.PendingAdminBy)
		}
	}
}

// A manifest that cannot be read is there: only a folder without one is not a server.
func TestHasManifest(t *testing.T) {
	dir := t.TempDir()
	if hasManifest(dir) || hasManifest(filepath.Join(dir, "none")) {
		t.Error("there is none")
	}
	must(t, os.WriteFile(filepath.Join(dir, "mcsctl.json"), []byte("{"), 0o644))
	if !hasManifest(dir) {
		t.Error("it is there")
	}
	loop := filepath.Join(dir, "loop")
	must(t, os.Symlink("loop", loop))
	if !hasManifest(loop) {
		t.Error("a folder that cannot be looked at is taken for one without a server")
	}
}

// Only the game that the person agreed to is put in place, whatever the archive has inside.
func TestSameGame(t *testing.T) {
	m := newMachine(t)
	m.install()
	is, err := instance.ReadManifest(m.p.ServerDir)
	must(t, err)
	for _, tt := range []struct {
		dir, loader, version string
		same                 bool
	}{
		{m.p.ServerDir, is.Loader, is.GameVersion, true},
		{m.p.ServerDir, "other", is.GameVersion, false},
		{m.p.ServerDir, is.Loader, "1.0", false},
		{t.TempDir(), "", "", false}, // no manifest is no game, not one without a name
	} {
		err := sameGame(tt.dir, backup.Info{ID: "x", Loader: tt.loader, GameVersion: tt.version})
		if tt.same {
			must(t, err)
		} else {
			wantKey(t, err, "backup.corrupt")
		}
	}
}

// What was due may no longer be once the operation that it waited for has ended.
func TestTaskIsLookedAtAgainAfterItWaits(t *testing.T) {
	m := newMachine(t)
	d := m.boot().d
	for _, tt := range []struct {
		name         string
		on, can      bool
		at           time.Duration
		refused, ran int
	}{
		{"due", true, true, 0, 0, 1},
		{"turned off", false, true, 0, 0, 0},
		{"later", true, true, time.Hour, 0, 0},
		{"nothing to do", true, false, 0, 0, 0},
		{"another one was first", true, true, 0, 1, 2},
	} {
		op, err := d.ops.begin(opBackup, asker{})
		must(t, err)
		ran, waited := 0, false
		d.runTask(t.Context(), task{
			name: tt.name,
			due: func(now time.Time, _ state.State, _ config.Config) (time.Time, bool) {
				return now.Add(tt.at), tt.on
			},
			can: func() bool {
				if !waited { // the first look, before it waits
					waited = true
					d.ops.end(op)
					return true
				}
				return tt.can
			},
			run: func(context.Context) error {
				if ran++; ran <= tt.refused {
					return api.Fail(409, "daemon.busy_backup")
				}
				return nil
			},
		})
		if ran != tt.ran {
			t.Errorf("%s: it ran %d times, want %d", tt.name, ran, tt.ran)
		}
	}
}
