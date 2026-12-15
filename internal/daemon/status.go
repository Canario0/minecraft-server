package daemon

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// Status never waits for an operation, and less than a second for Minecraft.
func (d *daemon) Status(players bool) api.Status {
	op := d.ops.show() // first, so that one that has ended is not seen without its result
	snap := d.sup.Snapshot()
	st := api.Status{
		Phase: string(snap.Phase), Since: snap.Since, Started: snap.Started, Reason: snap.Reason, RSSBytes: snap.RSSBytes,
		MaxHeapBytes: memoryBytes(d.memory()), Version: d.version,
		Warnings: d.warnings(), History: d.state.Get().History, PlayersAsked: players,
		Operation: op, StopStep: string(snap.StopStep), Pending: d.pendingNow(),
	}
	if since := d.overdue.Load(); since != nil {
		st.StopOverdue = snap.Phase == supervisor.Stopping && snap.Since.Equal(*since)
	}
	if players {
		st.Players = d.playersNow(runOf(snap))
	}
	if snap.PID != 0 {
		st.MaxHeapBytes = d.heap.Load()
		if d.javaUpdated(snap.PID) {
			st.Warnings = append(st.Warnings, i18n.Message{Key: "daemon.java_updated"})
		}
	}
	// Halfway, the files of a setup would look like another server, or one without
	// settings, or a broken manifest. It is what it found when it began, with the
	// operation shown.
	creating := d.creating.Load()
	m, err := instance.ReadManifest(d.p.ServerDir)
	switch {
	case err == nil:
		st.Configured, st.Loader, st.GameVersion = true, m.Loader, m.GameVersion
	case !errors.Is(err, os.ErrNotExist) && st.Reason.Key == "" && !creating:
		st.Reason = api.Messages(err)[0]
	}
	setup, _, err := d.setupState()
	switch {
	case creating:
		st.Setup = api.SetupNew
	case err != nil && st.Reason.Key == "":
		st.Setup, st.Reason = setup, api.Messages(err)[0]
	default:
		st.Setup = setup
	}
	return st
}

func (d *daemon) warnings() []i18n.Message {
	problem := d.settings.get().Problem()
	warnings := api.Messages(problem)
	var invalid *config.ProblemError
	if errors.As(problem, &invalid) {
		warnings = append(warnings, configFix(d.p.Config, invalid)...)
	}
	if d.reloadWaits.Load() {
		warnings = append(warnings, i18n.Message{Key: "daemon.reload_waiting"})
	} else if msgs := d.notReplaced.Load(); msgs != nil {
		warnings = append(warnings, *msgs...)
	}
	if d.recovered {
		warnings = append(warnings, d.recoveredMessage())
	}
	requested := d.state.Get().Requested
	for _, k := range slices.Sorted(maps.Keys(requested)) {
		if requested[k].Failed != "" {
			warnings = append(warnings, notApplied(k, requested[k]))
		}
	}
	if d.o.account.changed {
		warnings = append(warnings, i18n.Message{Key: "daemon.wrong_user", Args: []string{serviceUser, serviceUser}})
	}
	if n := d.foreign.Load(); n > 0 {
		warnings = append(warnings, d.foreignMessage(n))
	}
	return warnings
}

func (d *daemon) recoveredMessage() i18n.Message {
	return i18n.Message{Key: "daemon.state_recovered", Args: []string{statePath(d.p) + ".bad"}}
}

// configFix says how to fix a problem with the file at path, if that is known.
func configFix(path string, problem *config.ProblemError) []i18n.Message {
	say := func(key string, args ...string) []i18n.Message { return []i18n.Message{{Key: key, Args: args}} }
	switch {
	case problem.Msg.Key != "config.unreadable":
		return say("daemon.fix_config", shellQuote(path))
	case errors.Is(problem, syscall.EISDIR):
		return say("daemon.config_folder", path, shellQuote(path), shellQuote(path+".old"))
	case !errors.Is(problem, os.ErrPermission):
		return nil
	}
	// Either the file cannot be read or one of its folders cannot be entered: the
	// first one in which nothing can be found.
	user := userName(os.Getuid())
	target, permission := path, "a+r"
	for {
		if _, err := os.Stat(target); !errors.Is(err, os.ErrPermission) {
			break
		}
		target, permission = filepath.Dir(target), "a+rx" // r to follow its changes
	}
	return say("daemon.config_access", user, path, permission, shellQuote(target))
}
