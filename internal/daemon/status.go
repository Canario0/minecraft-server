// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// Status never waits for an operation, and less than a second for Minecraft.
func (d *daemon) Status(players bool) api.Status {
	op := d.ops.show() // first, so that one that has ended is not seen without its result
	if name, until, ok := d.eta(); op != nil && ok && name == op.Name {
		op.Ends = until
	}
	snap := d.sup.Snapshot()
	saved := d.state.Get()
	st := api.Status{
		Phase: string(snap.Phase), Since: snap.Since, Started: snap.Started, Reason: snap.Reason, RSSBytes: snap.RSSBytes,
		MaxHeapBytes: memoryBytes(d.memory()), Version: d.version,
		Warnings: d.warnings(saved), History: saved.History, PlayersAsked: players,
		Operation: op, StopStep: string(snap.StopStep), Pending: d.pendingNow(saved),
	}
	blamed, note, at := d.blamedNow()
	st.Blamed, st.BlamedNote = blamed, note
	if f := saved.ModsFailed; f != nil && f.Down && (st.Blamed == nil || at.Before(f.At)) { // not heard, or before it
		st.Blamed, st.BlamedNote = f.Blamed, i18n.Message{}
	}
	folders := d.foldersNow()
	if folders.server != nil {
		st.Warnings = append(st.Warnings, *folders.server)
	}
	problem, last := d.backupsNow()
	st.Warnings, st.LastBackup = append(st.Warnings, problem...), last
	st.Warnings = append(st.Warnings, d.restoreWarnings(snap)...)
	changed := d.changeWarnings(saved, snap.Phase, op == nil, st.Blamed)
	if slices.ContainsFunc(changed, func(w i18n.Message) bool { return w.Key == "mods.blamed_failed" }) {
		st.BlamedNote = i18n.Message{} // the warning names them
	}
	st.Warnings = append(st.Warnings, changed...)
	if f := saved.AutomaticFailed; f != nil {
		st.Warnings = append(st.Warnings, automaticFailed(f.Reason))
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
	// While a setup runs or after one was interrupted, its state replaces manifest errors.
	creating := d.creating.Load()
	setup, _, setupErr := d.foundSetup()
	if folders.gone != nil {
		setup, setupErr = "", folders.gone
	}
	m, err := instance.ReadManifest(d.p.ServerDir)
	switch {
	case err == nil:
		st.Configured, st.Loader, st.GameVersion = true, m.Loader, m.GameVersion
	case errors.Is(err, os.ErrNotExist), creating, setup == api.SetupInterrupted:
	case st.Reason.Key == "":
		st.Reason = api.First(err)
	default: // Minecraft has its own reason, and this one must be seen too
		if msg := api.First(err); msg.Key != st.Reason.Key || !slices.Equal(msg.Args, st.Reason.Args) {
			st.Warnings = append(st.Warnings, msg)
		}
	}
	if next, on := d.dueBackup(d.o.now(), saved, d.settings.current()); on && st.Configured {
		st.NextBackup = next
	}
	if st.Configured {
		st.Updates = updatesBrief(saved.Updates)
	}
	switch {
	case creating:
		st.Setup = api.SetupNew
	case setupErr != nil && st.Reason.Key == "":
		st.Setup, st.Reason = setup, api.First(setupErr)
	case setupErr != nil: // Minecraft has its own reason
		st.Setup, st.Warnings = setup, append(st.Warnings, api.First(setupErr))
	default:
		st.Setup = setup
	}
	return st
}

func (d *daemon) warnings(saved state.State) []i18n.Message {
	store := d.settings.get()
	problem := store.Problem()
	warnings := api.Messages(problem)
	var invalid *config.ProblemError
	if errors.As(problem, &invalid) {
		warnings = append(warnings, configFix(d.p.Config, invalid)...)
	}
	warnings = append(warnings, d.settingNotes(store)...)
	if d.reloadWaits.Load() {
		warnings = append(warnings, i18n.Message{Key: "daemon.reload_waiting"})
	} else if msgs := d.notReplaced.Load(); msgs != nil {
		warnings = append(warnings, *msgs...)
	}
	if d.recovered {
		warnings = append(warnings, d.recoveredMessage())
	}
	requested := saved.Requested
	for _, k := range slices.Sorted(maps.Keys(requested)) {
		if requested[k].Failed != "" {
			warnings = append(warnings, notApplied(k, requested[k]))
		}
	}
	if k := saved.KeepAdmins; k != nil && len(k.Failed) > 0 {
		warnings = append(warnings, adminsLeftOut(k.Failed))
	}
	if d.o.account.changed {
		warnings = append(warnings, i18n.Message{Key: "daemon.wrong_user", Args: []string{serviceUser, serviceUser}})
	}
	if n := d.foreign.Load(); n > 0 {
		warnings = append(warnings, d.foreignMessage(n))
	}
	if v, err := instance.Property(d.p.ServerDir, "enable-rcon"); err == nil && strings.EqualFold(v, "true") {
		warnings = append(warnings, i18n.Message{Key: "daemon.rcon_on"})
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
	target, permission := path, ""
	for {
		if _, err := os.Stat(target); !errors.Is(err, os.ErrPermission) {
			break
		}
		target, permission = filepath.Dir(target), "a+rx" // r to follow its changes
	}
	if target == path { // others can replace it, so no command of root may follow it
		return say("daemon.config_owner", user, path, shellQuote(target))
	}
	return say("daemon.config_access", user, path, permission, shellQuote(target))
}

// automaticFailed is what the status says of the last automatic backup, which failed for
// reason: how much room it lacked, if that was why.
func automaticFailed(reason []i18n.Message) i18n.Message {
	if len(reason) > 0 && reason[0].Key == "backup.no_space" {
		if n, ok := api.Missing(reason[0]); ok {
			return i18n.Message{Key: "backup.automatic_no_space", Args: []string{i18n.Size(n), reason[0].Args[0]}}
		}
	}
	return i18n.Message{Key: "backup.automatic_failed", Args: []string{i18n.Embed(reason...)}}
}
