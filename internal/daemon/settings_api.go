// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/roster"
	catalog "github.com/Canario0/minecraft-server/internal/settings"
	"github.com/Canario0/minecraft-server/internal/state"
)

// machineMemory is the memory there is for Minecraft, or 0 if it is not known.
func machineMemory() uint64 {
	total, _ := totalMemory()
	return total
}

// What the history says of a change of the settings.
const (
	actionSetting      = "setting"       // Detail is key=value
	actionSettingsFile = "settings_file" // Detail is the name of the file
	// A save of several settings ended between its files.
	actionUndone  = "settings_undone" // the file with the new values got the old ones back; Detail is its name
	actionLeft    = "settings_left"   // it could not, and keeps them; Detail is where its old content is
	actionChanged = "settings_kept"   // it had been changed since, and is left as it is; Detail is where the old content is
)

// undoHalfSaves puts back what a save of several settings left half done, if the
// service ended in the middle of it, and says so. It also removes what a write of
// one file left in the folder of the server, and nothing else.
func (d *daemon) undoHalfSaves() {
	fsutil.RemoveTemps(d.p.ServerDir, []string{"server.properties", "mcsctl.json"})
	files := []string{d.p.Config, instance.PropertiesPath(d.p.ServerDir)}
	if notALink(d.restoreWork()) == nil {
		fsutil.RemoveTemps(d.restoreWork(), []string{roster.MaintenanceFile, nextMaintenance})
		files = append(files, d.maintenancePath())
	}
	for _, r := range fsutil.Recover(files) {
		switch {
		case r.Changed:
			d.log.Printf("%s was changed after an interrupted save; it is kept, and the old content is in %s", r.Path, r.Kept)
			d.record("", actionChanged, r.Kept)
		case r.Err != nil:
			d.log.Printf("an interrupted save of %s could not be undone (%v); the old content is in %s", r.Path, r.Err, r.Kept)
			d.record("", actionLeft, r.Kept)
		default:
			d.log.Printf("an interrupted save of %s was undone", r.Path)
			d.record("", actionUndone, filepath.Base(r.Path))
		}
	}
}

// Settings reads the files now: the configuration in use can be a little behind.
// Each value is the one that Minecraft takes at its next start.
func (d *daemon) Settings() (api.Settings, error) {
	d.settings.edit.Lock() // so that a save is not seen halfway
	defer d.settings.edit.Unlock()
	c, rev := d.configNow()
	out := api.Settings{Items: []api.Setting{}, Config: string(rev)}
	var props map[string]string
	if _, err := d.manifest(); err == nil {
		_, shown, _, err := d.shownProperties() // first: if the file changes meanwhile, it is of the old one
		if err == nil {
			props, _, err = d.observe()
		}
		if err != nil {
			return api.Settings{}, err
		}
		out.Properties = string(shown)
	}
	st := d.state.Get()
	pending := d.pending(st, c, props)
	closed, _ := d.maintenance() // the status says the error
	for _, it := range catalog.Catalog {
		var value string
		if it.File == catalog.Properties {
			if props == nil {
				continue // there is no server
			}
			value = nextOf(st, props, it.Key)
			if it.Key == whiteList && closed != nil {
				value = strconv.FormatBool(closed.On)
			}
		} else {
			value = configValue(c, it.Key)
		}
		item := api.Setting{Key: it.Key, Value: value, Pending: slices.Contains(pending, it.Key)}
		if r, ok := st.Requested[it.Key]; ok && r.Failed != "" && props != nil {
			item.Error = notApplied(it.Key, r)
		}
		if it.Key == whiteList && value == "true" {
			item.Note = i18n.Message{Key: "settings.not_enforced"}
			if nextOf(st, props, "enforce-whitelist") == "true" {
				item.Note.Key = "settings.enforced"
			}
		}
		out.Items = append(out.Items, item)
	}
	for _, key := range extraKeys {
		out.Items = append(out.Items, api.Setting{Key: key, Value: c.Backups.Dir})
	}
	return out, nil
}

// configNow returns the settings in the file, or those in use if it is not valid,
// and the revision of the file, empty if it cannot be read.
func (d *daemon) configNow() (config.Config, config.Revision) {
	c, rev, err := config.Load(d.p.Config)
	if err != nil {
		c = d.settings.current()
	}
	return c, rev
}

// configValue is the value of a setting of mcsctl of the Catalog as it is written.
func configValue(c config.Config, key string) string {
	switch key {
	case "server.memory":
		return cmp.Or(c.Server.Memory, defaultMemory())
	case "server.stop_timeout":
		return config.FormatDuration(c.Server.StopTimeout)
	case "server.warn_players":
		return config.FormatDuration(c.Server.WarnPlayers)
	case "logs.keep_days":
		return strconv.Itoa(c.Logs.KeepDays)
	case "backups.every":
		return config.FormatDuration(c.Backups.Every)
	case "backups.keep":
		return strconv.Itoa(c.Backups.Keep)
	case "backups.warn_players":
		return config.FormatDuration(c.Backups.WarnPlayers)
	case "backups.stop_server":
		return strconv.FormatBool(c.Backups.StopServer)
	case "updates.auto_mods":
		return strconv.FormatBool(c.Updates.AutoMods)
	case "updates.check_every":
		return config.FormatDuration(cmp.Or(c.Short(), c.Updates.CheckEvery))
	case "updates.window":
		return c.Updates.Window
	case "updates.start_timeout":
		return config.FormatDuration(c.Updates.StartTimeout)
	case "ui.language":
		return c.UI.Language
	case "ui.mouse":
		return strconv.FormatBool(c.UI.Mouse)
	}
	return ""
}

// pending returns the settings of the Catalog that Minecraft only takes when it
// starts, and whose value for the next start is not the one that it holds. Values
// are compared, not text: Minecraft writes server.properties again when it starts.
// props is nil if they are not known.
func (d *daemon) pending(st state.State, c config.Config, props map[string]string) []string {
	launched := st.Launched
	if launched == nil || d.sup.Snapshot().PID == 0 {
		return nil
	}
	var keys []string
	for _, it := range catalog.Catalog {
		if !it.Restart || it.Key == whiteList && d.whitelistAside() {
			continue
		}
		differs := false
		switch {
		case it.Key == "server.memory":
			differs = memoryBytes(configValue(c, it.Key)) != memoryBytes(launched.Memory)
		case it.File == catalog.Properties && props != nil:
			held, known := launched.Holds(it.Key) // not known if it is from an older service
			differs = known && nextOf(st, props, it.Key) != held
		}
		if differs {
			keys = append(keys, it.Key)
		}
	}
	return keys
}

// pendingNow is pending, from the files. While a save holds the settings, it is
// the last list that was calculated.
func (d *daemon) pendingNow(st state.State) []string {
	if st.Launched == nil || d.sup.Snapshot().PID == 0 {
		d.settings.pending.Store(nil)
		return nil // without reading anything
	}
	if !d.settings.edit.TryLock() {
		if last := d.settings.pending.Load(); last != nil {
			return slices.Clone(*last)
		}
		return nil
	}
	defer d.settings.edit.Unlock()
	props, _, err := d.observe()
	if err != nil {
		props = nil
	}
	keys := d.pending(st, d.settings.current(), props)
	d.settings.pending.Store(&keys)
	return slices.Clone(keys)
}

// badRequest is err as a value that is not accepted.
func badRequest(err error) error {
	return &api.Error{Code: http.StatusBadRequest, Msgs: api.Messages(err)}
}

// extraKeys are settings of config.toml that are not in the Catalog, because the
// Settings tab does not edit them, but that config get and config set handle.
var extraKeys = []string{"backups.dir"}

// checkSetting returns the setting of the Catalog called key, if value is valid
// for it.
func checkSetting(key, value string, memory uint64) (catalog.Item, error) {
	it, ok := catalog.Find(key)
	if !ok {
		if slices.Contains(extraKeys, key) {
			return catalog.Item{Key: key, File: catalog.Config}, config.Check(key, value)
		}
		return it, catalog.Unknown(key)
	}
	return it, it.Check(value, memory)
}

func (d *daemon) SetSetting(user string, ch api.SettingChange) error {
	if _, err := checkSetting(ch.Key, ch.Value, machineMemory()); err != nil {
		return badRequest(err)
	}
	changes := api.SettingsChanges{Values: map[string]string{ch.Key: ch.Value}, Config: ch.Revision, Properties: ch.Revision}
	return d.SetSettings(user, changes)
}

func (d *daemon) SetSettings(user string, ch api.SettingsChanges) error {
	return translated(d.setSettings(user, ch))
}

func (d *daemon) setSettings(user string, ch api.SettingsChanges) error {
	bad := &api.Error{Code: http.StatusBadRequest}
	values := map[string]map[string]string{catalog.Config: {}, catalog.Properties: {}}
	memory := machineMemory()
	for _, key := range inCatalogOrder(ch.Values) {
		it, err := checkSetting(key, ch.Values[key], memory)
		if err != nil {
			for _, m := range api.Messages(err) {
				bad.Msgs, bad.Keys = append(bad.Msgs, m), append(bad.Keys, key)
			}
			continue
		}
		values[it.File][key] = ch.Values[key]
	}
	if len(bad.Msgs) > 0 {
		return bad
	}
	if len(ch.Values) == 0 {
		return nil
	}
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	details := map[string]string{}
	for k, v := range ch.Values {
		details[k] = k + "=" + v
	}
	var writes []fsutil.Write
	if c := values[catalog.Config]; len(c) > 0 {
		w, err := config.Prepare(d.p.Config, config.Revision(ch.Config), c)
		if err != nil {
			return d.notSaved(err)
		}
		writes = append(writes, w)
	}
	var props, auto map[string]string
	var kept *keptSetting
	if p := values[catalog.Properties]; len(p) > 0 {
		if _, err := d.manifest(); err != nil {
			return err
		}
		before, disk, err := d.readForChange(ch.Properties)
		if err != nil {
			return err
		}
		props, auto = p, map[string]string{}
		changes := maps.Clone(p)
		for _, k := range slices.Sorted(maps.Keys(p)) {
			more, note := companions(d.state.Get(), before, k, p[k])
			maps.Copy(auto, more)
			maps.Copy(changes, more)
			details[k] += note
		}
		if value, ok := changes[whiteList]; ok {
			if kept, err = d.keepSetting(user, value); err != nil {
				return err
			}
		}
		if kept != nil {
			writes = append(writes, kept.writes...)
			delete(changes, whiteList)
			delete(props, whiteList)
		}
		if len(changes) > 0 {
			w, err := instance.PrepareProperties(d.p.ServerDir, disk, changes)
			if err != nil {
				return d.notSaved(err)
			}
			writes = append(writes, w)
		}
		d.beforeWhitelist(user, before, changes[whiteList])
	}
	err := d.writeAll(writes)
	// The files that have the new values: all of them, or those that could not get the
	// old ones back.
	written := map[string]bool{d.p.Config: err == nil, instance.PropertiesPath(d.p.ServerDir): err == nil, d.maintenancePath(): err == nil}
	var half *fsutil.PutBackError
	if errors.As(err, &half) {
		for path, old := range half.Kept {
			written[path] = true
			d.log.Printf("THE SETTINGS ARE HALF SAVED: %s keeps the new values, and its old content is in %s", path, old)
		}
	}
	if written[d.p.Config] && len(values[catalog.Config]) > 0 {
		d.settings.get().Reload() // what is in use is always what the file says
	}
	if !written[instance.PropertiesPath(d.p.ServerDir)] {
		props = nil
	}
	if props != nil {
		for k, note := range d.request(user, props, auto) {
			details[k] += note
		}
	}
	if kept != nil && written[d.maintenancePath()] {
		kept.saved()
	}
	var all []string
	for _, key := range inCatalogOrder(details) {
		it, ok := catalog.Find(key)
		if !ok && slices.Contains(extraKeys, key) {
			it = catalog.Item{File: catalog.Config}
		}
		saved := written[d.p.Config] && it.File == catalog.Config || props != nil && it.File == catalog.Properties
		if key == whiteList && kept != nil {
			saved = written[d.maintenancePath()]
		}
		if saved {
			all = append(all, details[key])
		}
	}
	if len(all) > 0 {
		d.recordAll(user, actionSetting, all)
	}
	return d.notWritten(err)
}

// notWritten is the answer to a failed write of the files of the settings.
func (d *daemon) notWritten(err error) error {
	var kept *fsutil.PutBackError
	var failed *fsutil.WriteError
	switch {
	case errors.As(err, &kept):
		out := cannotWrite(kept.Err)
		for _, path := range slices.Sorted(maps.Keys(kept.Kept)) {
			out.Msgs = append(out.Msgs, i18n.Message{Key: "settings.not_put_back", Args: []string{path, kept.Kept[path]}})
		}
		return out
	case errors.As(err, &failed):
		return cannotWrite(failed)
	}
	return err
}

func cannotWrite(e *fsutil.WriteError) *api.Error {
	return api.Fail(http.StatusInternalServerError, "instance.cannot_write", e.Path, i18n.Reason(e.Err))
}

// translated is err, with what it says in a message that can be translated if it does
// not have one.
func translated(err error) error {
	if err == nil {
		return nil
	}
	if msgs := api.Messages(err); slices.ContainsFunc(msgs, func(m i18n.Message) bool { return m.Key == "error.other" }) {
		return api.Fail(http.StatusInternalServerError, "settings.not_saved", i18n.ReasonAt(err))
	}
	return err
}

// inCatalogOrder returns the keys of values in the order in which the Catalog shows
// them, and then those that it does not have.
func inCatalogOrder(values map[string]string) []string {
	place := func(key string) int {
		if i := slices.IndexFunc(catalog.Catalog, func(it catalog.Item) bool { return it.Key == key }); i >= 0 {
			return i
		}
		return len(catalog.Catalog)
	}
	return slices.SortedStableFunc(slices.Values(slices.Sorted(maps.Keys(values))), func(a, b string) int {
		return cmp.Compare(place(a), place(b))
	})
}

// saved makes the configuration in use that of the file, which has just been
// written, if err says that it was.
func (d *daemon) saved(err error) error {
	if errors.Is(err, fsutil.ErrNotDurable) {
		d.log.Printf("the settings are saved, but %v", err)
		err = nil
	}
	if err == nil {
		d.settings.get().Reload()
	}
	return err
}

// notSaved is the answer to a change of a file that failed.
func (d *daemon) notSaved(err error) error {
	switch {
	case errors.Is(err, config.ErrChanged), errors.Is(err, instance.ErrChanged):
		return api.ErrSettingsChanged
	case errors.Is(err, os.ErrNotExist): // of config.toml, which the setup writes
		return api.Fail(http.StatusConflict, "daemon.not_configured")
	}
	var invalid *config.ProblemError
	if errors.As(err, &invalid) && invalid.Err == nil { // the content
		return badRequest(err)
	}
	return err
}

func (d *daemon) SettingsFile(name string) (api.SettingsFile, error) {
	f := api.SettingsFile{Name: name}
	var content []byte
	switch name {
	case api.SettingsConfig:
		data, rev, err := config.Read(d.p.Config)
		if errors.Is(err, os.ErrNotExist) {
			return f, api.Fail(http.StatusConflict, "daemon.not_configured")
		}
		if err != nil {
			return f, err
		}
		content, f.Revision = data, string(rev)
	case api.SettingsProperties:
		if _, err := d.manifest(); err != nil {
			return f, err
		}
		data, rev, _, err := d.shownProperties()
		if err != nil {
			return f, err
		}
		text, latin1 := instance.DecodeProperties(data)
		content, f.Revision = []byte(text), string(rev)
		if latin1 {
			f.Encoding = "latin1"
		}
	default:
		return f, api.Fail(http.StatusBadRequest, "settings.bad_file", name)
	}
	f.Content = string(content)
	return f, nil
}

func (d *daemon) SaveSettingsFile(user string, f api.SettingsFile) error {
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	var err error
	switch f.Name {
	case api.SettingsConfig:
		err = d.saved(config.Replace(d.p.Config, config.Revision(f.Revision), []byte(f.Content)))
	case api.SettingsProperties:
		if _, err := d.manifest(); err != nil {
			return err
		}
		content := instance.EncodeProperties(f.Content, f.Encoding == "latin1")
		if err := checkProperties(content); err != nil {
			return badRequest(err)
		}
		before, disk, readErr := d.readForChange(f.Revision)
		if readErr != nil {
			return readErr
		}
		err = d.replaceProperties(user, before, disk, content)
	default:
		return api.Fail(http.StatusBadRequest, "settings.bad_file", f.Name)
	}
	if err != nil {
		return d.notSaved(err)
	}
	d.record(user, actionSettingsFile, f.Name)
	return nil
}

// checkProperties reports whether Minecraft can read content, and whether the
// settings of the Catalog in it are valid.
func checkProperties(content []byte) error {
	props, err := instance.ParseProperties(content)
	if err != nil {
		return err
	}
	var errs []error
	memory := machineMemory()
	for _, it := range catalog.Catalog {
		if v, ok := props[it.Key]; ok && it.File == catalog.Properties {
			if err := it.Check(v, memory); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
