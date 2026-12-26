// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/roster"
)

// maxMaintenance holds the whitelist of a big server.
const maxMaintenance = 4 << 20

// maintenance is what comes back at the end, and how far it has got.
type maintenance struct {
	Phase     string          `json:"phase"`     // closing, closed or opening
	Whitelist json.RawMessage `json:"whitelist"` // whole, with the fields that mcsctl does not know
	On        bool            `json:"on"`        // whether the whitelist was on
	Temporary []roster.Entry  `json:"temporary"` // whom mcsctl has put in whitelist.json
	User      string          `json:"user"`      // who closed it
	By        string          `json:"by"`        // who asked for the phase, or the last one that began
	Reason    string          `json:"reason,omitempty"`
	At        time.Time       `json:"at"`

	again bool // it was closed already, so whitelist.json is the temporary one
}

func (d *daemon) maintenancePath() string {
	return filepath.Join(d.restoreWork(), roster.MaintenanceFile)
}

// maintenance reads the file, each time. It is nil without one.
func (d *daemon) maintenance() (*maintenance, error) {
	path := d.maintenancePath()
	err := notALink(d.restoreWork())
	var data []byte
	if err == nil {
		data, err = fsutil.ReadRegular(path, maxMaintenance)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m maintenance
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	// Without its list, the end would leave nobody in the whitelist.
	var list []map[string]json.RawMessage
	if json.Unmarshal(m.Whitelist, &list) != nil || list == nil {
		return nil, fmt.Errorf("parse %s: the whitelist is not a list of players", path)
	}
	// A plugin can write the file too, and these go in every status.
	if api.CheckReason(m.Reason) != nil {
		m.Reason = ""
	}
	m.User, m.By = i18n.Clip(m.User, maxDetail), i18n.Clip(m.By, maxDetail)
	return &m, nil
}

func (d *daemon) saveMaintenance(m *maintenance) error {
	return writeMaintenance(d.maintenancePath(), m)
}

// writeMaintenance writes m as path, and fails unless it is on disk. It makes the
// folder of path if it is not there.
func writeMaintenance(path string, m *maintenance) error {
	data, err := encodeMaintenance(path, m)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.Mkdir(dir, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := notALink(dir); err != nil {
		return err
	}
	// The folder may be new, and not yet on disk.
	if err := fsutil.SyncDir(filepath.Dir(dir)); err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, data, 0o600)
}

// encodeMaintenance is what path has for m.
func encodeMaintenance(path string, m *maintenance) ([]byte, error) {
	data, err := json.MarshalIndent(m, "", "  ")
	if err == nil && len(data) > maxMaintenance { // it could not be read back
		err = &os.PathError{Op: "write", Path: path, Err: fsutil.ErrTooBig}
	}
	return data, err
}

// forgetMaintenance removes the file. It syncs the folder also without one, as a
// try before may have removed it and failed to sync.
func (d *daemon) forgetMaintenance() error {
	err := notALink(d.restoreWork())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.Remove(d.maintenancePath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return fsutil.SyncDir(d.restoreWork())
}

// notALink fails if path is a link, or is not there.
func notALink(path string) error {
	info, err := os.Lstat(path)
	if err == nil && info.Mode()&fs.ModeSymlink != 0 {
		err = &os.PathError{Op: "open", Path: path, Err: fsutil.ErrSymlink}
	}
	return err
}

// merged is the saved list and those added in the game: who is in now, the
// whitelist of the moment, and was not put there by mcsctl.
func (m *maintenance) merged(now json.RawMessage) (json.RawMessage, error) {
	return roster.Merge(m.Whitelist, now, func(e roster.Entry) bool {
		return slices.ContainsFunc(m.Temporary, e.SameAccount)
	})
}
