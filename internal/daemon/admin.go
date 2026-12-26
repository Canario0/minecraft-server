// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"net/http"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
	"github.com/Canario0/minecraft-server/internal/trylock"
)

// adminWait is how long one attempt to add the administrator waits for the console.
const adminWait = 30 * time.Second

// savePendingAdmin remembers who must be made an administrator as soon as
// Minecraft runs, and which account asked for it. Empty is nobody.
func (d *daemon) savePendingAdmin(name, by string) error {
	if s := d.state.Get(); s.PendingAdmin == name && s.PendingAdminBy == by {
		return nil
	}
	err := d.syncedLater(d.state.Update(func(s *state.State) { s.PendingAdmin, s.PendingAdminBy = name, by }), "the pending administrator")
	if err != nil {
		return cannotUse(statePath(d.p), err)
	}
	return nil
}

// applyAdmin adds the pending administrator, if there is one, and returns what
// Minecraft answered. If it fails the administrator is still pending.
func (d *daemon) applyAdmin(ctx context.Context) ([]string, error) {
	if err := trylock.Wait(ctx, d.adminMu.TryLock, nil); err != nil {
		return nil, err
	}
	defer d.adminMu.Unlock()
	if err := d.forgetOtherSetup(); err != nil { // that server never was
		return nil, err
	}
	pending := d.state.Get()
	name := pending.PendingAdmin
	if name == "" {
		return nil, nil
	}
	if of := pending.PendingAdminOf; of != "" {
		m, err := d.manifest()
		if err != nil {
			return nil, err
		}
		if m.Install != of {
			d.log.Printf("the administrator of a setup is not for the server that is there now; forgetting it")
			return nil, d.savePendingAdmin("", "")
		}
	}
	pid := d.sup.Snapshot().PID
	var replies []string
	for _, command := range []string{"whitelist add " + name, "op " + name} {
		lines, err := d.ask(ctx, pending.PendingAdminBy, command)
		if err != nil {
			return replies, err
		}
		for _, l := range lines {
			d.log.Printf("%s: %q", command, l)
		}
		if len(lines) == 0 {
			return replies, api.Fail(http.StatusBadGateway, "daemon.admin_no_answer", command)
		}
		replies = append(replies, lines...)
	}
	if snap := d.sup.Snapshot(); snap.PID != pid || snap.Phase != supervisor.Running {
		return replies, supervisor.ErrNotRunning // it may not have read them
	}
	return replies, d.savePendingAdmin("", "")
}

// watchAdmin adds the pending administrator, if there is one, when Minecraft
// runs. A failure is logged when it is not the same as the last one.
func (d *daemon) watchAdmin() {
	if d.state.Get().PendingAdmin == "" {
		return
	}
	d.background("admin", func() {
		last := ""
		for d.state.Get().PendingAdmin != "" {
			if d.sup.Snapshot().Phase == supervisor.Running {
				why := ""
				ctx, cancel := context.WithTimeout(d.ops.base, adminWait)
				if _, err := d.applyAdmin(ctx); err != nil {
					why = english(err)
				}
				cancel()
				if why != "" && why != last {
					d.log.Printf("cannot add the administrator yet: %s", why)
				}
				last = why
			}
			select {
			case <-d.ops.base.Done():
				return
			case <-time.After(10 * d.o.poll):
			}
		}
	})
}
