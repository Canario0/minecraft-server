// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/roster"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

func (d *daemon) MaintenancePlan(_ context.Context, on bool) (api.MaintenancePlan, error) {
	m, err := d.readyForMaintenance(on)
	if err != nil {
		return api.MaintenancePlan{}, err
	}
	plan := api.MaintenancePlan{Players: d.playersNow(runOf(d.sup.Snapshot()))}
	plan.Asks, err = d.maintenanceAsks(m, on, plan.Players)
	return plan, err
}

// SetMaintenance goes on if the client leaves.
func (d *daemon) SetMaintenance(ctx context.Context, user string, r api.MaintenanceRequest, on func(api.Progress)) error {
	if err := api.CheckReason(r.Reason); err != nil {
		return err
	}
	r.Reason = strings.TrimSpace(r.Reason)
	if r.Warn != nil {
		if err := config.Check("server.warn_players", r.Warn.String()); err != nil {
			return badRequest(err)
		}
	}
	op, err := d.ops.begin(opMaintenance, asker{user: user, id: r.ID})
	if err != nil {
		return err
	}
	if _, err := d.canSetMaintenance(r); err != nil {
		return d.checked(op, nil, err)
	}
	return d.stream(ctx, op, func(emit func(api.Progress)) (api.Progress, error) {
		return d.setMaintenance(op, user, r, emit)
	}, on)
}

func (d *daemon) setMaintenance(op *operation, user string, r api.MaintenanceRequest, emit func(api.Progress)) (api.Progress, error) {
	if !r.On {
		if err := d.ops.commit(op); err != nil {
			return api.Progress{}, err
		}
		running, err := d.canSetMaintenance(r)
		if err == nil {
			d.warnOfUnknownAdmins(emit)
			err = d.openServer(user, running)
		}
		return api.Progress{Step: i18n.Message{Key: "maintenance.opened"}}, err
	}
	wait, why := d.settings.current().Server.WarnPlayers, ""
	if r.Warn != nil {
		wait = *r.Warn
	}
	if r.Reason != "" {
		why = ": " + r.Reason
	}
	if err := d.warnFor(op, wait, reminders, r.Now, "game.maintenance", why); err != nil {
		return api.Progress{}, err
	}
	running, err := d.canSetMaintenance(r) // again, as the wait took its time
	began := false
	if err == nil {
		began, err = d.closeServer(user, r.Reason, running, emit)
	}
	if err != nil && op.told && !began {
		d.newMegaphone().tell("game.maintenance_cancelled")
	}
	return api.Progress{Step: i18n.Message{Key: "maintenance.closed"}}, err
}

// canSetMaintenance fails if r cannot be done now, or has not agreed to what it asks. running
// is whether it goes through the console or, without Java, through the files.
func (d *daemon) canSetMaintenance(r api.MaintenanceRequest) (running bool, err error) {
	m, err := d.readyForMaintenance(r.On)
	if err != nil {
		return false, err
	}
	now := d.sup.Snapshot()
	switch now.Phase {
	case supervisor.Running, supervisor.Stopped, supervisor.Failed:
	default:
		return false, supervisor.ErrNotRunning
	}
	if !r.Agreed {
		asks, err := d.maintenanceAsks(m, r.On, d.playersNow(runOf(now)))
		if err != nil {
			return false, err
		}
		if len(asks) > 0 {
			return false, api.ErrMaintenanceAsks
		}
	}
	return now.Phase == supervisor.Running, nil
}

// readyForMaintenance returns the maintenance that there is, or nil. It fails if there is
// nothing to do, or one of the files that it needs cannot be read.
func (d *daemon) readyForMaintenance(on bool) (*maintenance, error) {
	if _, err := d.manifest(); err != nil {
		return nil, err
	}
	if err := cmp.Or(d.unfinishedRestore(), d.unfinishedChange(), d.unfinishedDeletion()); err != nil {
		return nil, err
	}
	m, err := d.maintenance()
	if err != nil {
		return nil, unusable(d.maintenancePath(), err)
	}
	files := []string{roster.WhitelistFile}
	if on {
		files = append(files, roster.OpsFile)
	}
	for _, file := range files {
		if _, err := d.rawList(file); err != nil {
			return nil, err
		}
	}
	listed, err := d.whitelistOn()
	switch {
	case err != nil:
		return nil, err
	case on && m != nil && m.Phase == phaseClosed && listed:
		return nil, api.ErrMaintenanceAlready
	case !on && m == nil:
		return nil, api.ErrMaintenanceNone
	}
	return m, nil
}

// maintenanceAsks is what somebody has to agree to: that nobody can join, or that opening
// disconnects administrators, who may be playing if players does not say it. If it cannot be read
// who they are, opening does not ask: see warnOfUnknownAdmins.
func (d *daemon) maintenanceAsks(m *maintenance, on bool, players *api.Players) ([]i18n.Message, error) {
	admins, err := d.administrators()
	if err != nil {
		if !on {
			err = nil
		}
		return nil, err
	}
	if on {
		if len(admins) == 0 {
			return []i18n.Message{{Key: "maintenance.no_admins"}}, nil
		}
		return nil, nil
	}
	if kicks, err := d.openingKicks(m); err != nil || !kicks {
		return nil, err
	}
	now, err := d.rawList(roster.WhitelistFile)
	if err != nil {
		return nil, err
	}
	next, err := m.merged(now)
	if err != nil {
		return nil, err
	}
	back, err := roster.Entries(next)
	if err != nil {
		return nil, err
	}
	l := d.lists()
	var out []string
	for _, a := range admins {
		playing := players == nil || players.Names == nil ||
			slices.ContainsFunc(players.Names, func(name string) bool { return l.among([]roster.Entry{a}, name) })
		if playing && !slices.ContainsFunc(back, a.SameAccount) {
			out = append(out, l.present(a))
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return []i18n.Message{{Key: "maintenance.admins_out", Args: []string{strings.Join(out, ", ")}}}, nil
}

// openingKicks is whether Minecraft will disconnect who is not in the whitelist at the end of m.
func (d *daemon) openingKicks(m *maintenance) (bool, error) {
	inUse, err := d.propertiesInUse()
	return err == nil && m.On && inUse("enforce-whitelist") == "true" && d.sup.Snapshot().PID != 0, err
}

// warnOfUnknownAdmins says that opening may disconnect administrators, and that it cannot be known
// who, if ops.json cannot be read. That does not keep the server closed.
func (d *daemon) warnOfUnknownAdmins(emit func(api.Progress)) {
	_, unread := roster.Raw(d.p.ServerDir, roster.OpsFile)
	m, err := d.maintenance()
	if unread == nil || err != nil || m == nil {
		return
	}
	if kicks, err := d.openingKicks(m); err == nil && kicks {
		path, err := d.whichFailed(roster.OpsFile, unread)
		warn(emit, i18n.Message{Key: "maintenance.admins_unknown", Args: []string{path, i18n.Reason(err)}})
	}
}

// administrators are those of ops.json, with any name.
func (d *daemon) administrators() ([]roster.Entry, error) {
	list, err := d.rawList(roster.OpsFile)
	if err != nil {
		return nil, err
	}
	return roster.Entries(list)
}

// rawList is roster.Raw with an error for a person.
func (d *daemon) rawList(file string) (json.RawMessage, error) {
	list, err := roster.Raw(d.p.ServerDir, file)
	if err != nil {
		return nil, unusable(filepath.Join(d.p.ServerDir, file), err)
	}
	return list, nil
}

// unusable is cannotUse for an error that may have the path in it.
func unusable(path string, err error) error {
	return cannotUse(path, cmp.Or(errors.Unwrap(err), err))
}

// whitelistOn reports whether server.properties has the whitelist on. Minecraft writes it at
// once with /whitelist on or off.
func (d *daemon) whitelistOn() (bool, error) {
	value, err := instance.Property(d.p.ServerDir, whiteList)
	return value == "true", err
}

// maintenanceNow is what the status says, and a warning if it cannot be known or was left half
// way. op is the operation in progress, or nil.
func (d *daemon) maintenanceNow(op *api.Operation) (*api.Maintenance, []i18n.Message) {
	m, err := d.maintenance()
	if err != nil {
		return nil, []i18n.Message{{Key: "maintenance.unreadable", Args: []string{d.maintenancePath(), i18n.Reason(cmp.Or(errors.Unwrap(err), err))}}}
	}
	if m == nil {
		return nil, nil
	}
	listed, err := d.whitelistOn()
	ours := func(op *api.Operation) bool { return op != nil && op.Name == opMaintenance }
	changing := m.Phase != phaseClosed && (ours(op) || ours(d.ops.show())) // it may have just begun
	var left []i18n.Message
	switch {
	case changing:
	case m.Phase == phaseClosing:
		left = []i18n.Message{{Key: "maintenance.left_closing"}}
	case m.Phase == phaseOpening:
		left = []i18n.Message{{Key: "maintenance.left_opening"}}
	}
	return &api.Maintenance{Since: m.At, User: m.User, Reason: m.Reason, Open: err == nil && !listed && !changing}, left
}
