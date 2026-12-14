package daemon

import (
	"errors"
	"os"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// Status never waits for an operation, and at most half a second for Minecraft.
func (d *daemon) Status() api.Status {
	snap := d.sup.Snapshot()
	st := api.Status{
		Phase: string(snap.Phase), Since: snap.Since, Reason: snap.Reason, RSSBytes: snap.RSSBytes,
		MaxHeapBytes: memoryBytes(d.memory()), Version: d.version,
		Warnings: d.warnings(), History: d.state.Get().History, Players: d.playersNow(runOf(snap)),
	}
	if snap.PID != 0 {
		st.MaxHeapBytes = d.heap.Load()
	}
	m, err := instance.ReadManifest(d.p.ServerDir)
	switch {
	case err == nil:
		st.Configured, st.Loader, st.GameVersion = true, m.Loader, m.GameVersion
	case !errors.Is(err, os.ErrNotExist) && st.Reason.Key == "":
		st.Reason = api.Messages(err)[0]
	}
	return st
}

func (d *daemon) warnings() []i18n.Message {
	problem := d.settings.get().Problem()
	warnings := api.Messages(problem)
	var invalid *config.ProblemError
	if errors.As(problem, &invalid) && invalid.Msg.Key != "config.unreadable" {
		warnings = append(warnings, i18n.Message{Key: "daemon.fix_config", Args: []string{shellQuote(d.p.Config)}})
	}
	if d.recovered {
		warnings = append(warnings, d.recoveredMessage())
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
