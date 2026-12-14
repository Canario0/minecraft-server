package daemon

import (
	"errors"
	"os"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// Status never waits for an operation.
func (d *daemon) Status() api.Status {
	snap := d.sup.Snapshot()
	st := api.Status{
		Phase: string(snap.Phase), Since: snap.Since, Reason: snap.Reason, RSSBytes: snap.RSSBytes,
		MaxHeapBytes: memoryBytes(d.memory()), Version: d.version,
		Warnings: d.warnings(), History: d.state.Get().History,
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
	warnings := api.Messages(d.settings.get().Problem())
	if d.recovered {
		warnings = append(warnings, d.recoveredMessage())
	}
	return warnings
}

func (d *daemon) recoveredMessage() i18n.Message {
	return i18n.Message{Key: "daemon.state_recovered", Args: []string{statePath(d.p) + ".bad"}}
}
