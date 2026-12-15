package daemon

import (
	"cmp"
	"errors"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	catalog "github.com/Canario0/minecraft-server/internal/settings"
	"github.com/Canario0/minecraft-server/internal/state"
)

func init() {
	// A size of memory for Minecraft cannot be more than what it can have.
	catalog.MachineMemory = totalMemory
}

// What the history says of a change of the settings.
const (
	actionSetting      = "setting"       // Detail is key=value
	actionSettingsFile = "settings_file" // Detail is the name of the file
)

// Settings reads the files now: the configuration in use can be a little behind.
// Each value is the one that Minecraft takes at its next start.
func (d *daemon) Settings() (api.Settings, error) {
	c, rev := d.configNow()
	out := api.Settings{Items: []api.Setting{}, Config: string(rev)}
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	var props map[string]string
	if _, err := d.manifest(); err == nil {
		var prev instance.Revision
		if props, prev, err = d.observe(); err != nil {
			return api.Settings{}, err
		}
		out.Properties = string(prev)
	}
	st := d.state.Get()
	pending := d.pending(st, c, props)
	for _, it := range catalog.Catalog {
		var value string
		if it.File == catalog.Properties {
			if props == nil {
				continue // there is no server
			}
			value = nextValue(st, props, it)
		} else {
			value = configValue(c, it.Key)
		}
		item := api.Setting{Key: it.Key, Value: value, Pending: slices.Contains(pending, it.Key)}
		if r, ok := st.Requested[it.Key]; ok && r.Failed != "" && props != nil {
			item.Error = notApplied(it.Key, r)
		}
		if it.Key == "white-list" && value == "true" {
			item.Note = i18n.Message{Key: "settings.not_enforced"}
			if nextOf(st, props, "enforce-whitelist") == "true" {
				item.Note.Key = "settings.enforced"
			}
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

// propertyValue is the value that Minecraft takes for a setting of the Catalog.
func propertyValue(props map[string]string, it catalog.Item) string {
	if v, ok := props[it.Key]; ok {
		return v
	}
	return it.Default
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
		if !it.Restart {
			continue
		}
		differs := false
		switch {
		case it.Key == "server.memory":
			differs = memoryBytes(configValue(c, it.Key)) != memoryBytes(launched.Memory)
		case it.File == catalog.Properties && props != nil:
			held, known := launched.Holds(it.Key) // not known if it is from an older service
			differs = known && nextValue(st, props, it) != held
		}
		if differs {
			keys = append(keys, it.Key)
		}
	}
	return keys
}

// pendingNow is pending, from the files.
func (d *daemon) pendingNow() []string {
	if d.state.Get().Launched == nil || d.sup.Snapshot().PID == 0 {
		return nil // without reading anything
	}
	d.settings.edit.Lock()
	defer d.settings.edit.Unlock()
	props, _, err := d.observe()
	if err != nil {
		props = nil
	}
	return d.pending(d.state.Get(), d.settings.current(), props)
}

// badRequest is err as a value that is not accepted.
func badRequest(err error) error {
	return &api.Error{Code: http.StatusBadRequest, Msgs: api.Messages(err)}
}

// checkSetting returns the setting of the Catalog called key, if value is valid
// for it.
func checkSetting(key, value string) (catalog.Item, error) {
	it, ok := catalog.Find(key)
	if !ok {
		var pe *config.ProblemError
		if err := config.Check(key, value); errors.As(err, &pe) && pe.Msg.Key == "config.not_yet" {
			return it, err
		}
		return it, catalog.Unknown(key)
	}
	return it, it.Check(value)
}

func (d *daemon) SetSetting(user string, ch api.SettingChange) error {
	if _, err := checkSetting(ch.Key, ch.Value); err != nil {
		return badRequest(err)
	}
	changes := api.SettingsChanges{Values: map[string]string{ch.Key: ch.Value}, Config: ch.Revision, Properties: ch.Revision}
	return d.SetSettings(user, changes)
}

func (d *daemon) SetSettings(user string, ch api.SettingsChanges) error {
	bad := &api.Error{Code: http.StatusBadRequest}
	values := map[string]map[string]string{catalog.Config: {}, catalog.Properties: {}}
	for _, key := range inCatalogOrder(ch.Values) {
		it, err := checkSetting(key, ch.Values[key])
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
	if p := values[catalog.Properties]; len(p) > 0 {
		if _, err := d.manifest(); err != nil {
			return err
		}
		before, _, err := d.observe()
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
		w, err := instance.PrepareProperties(d.p.ServerDir, instance.Revision(ch.Properties), changes)
		if err != nil {
			return d.notSaved(err)
		}
		writes = append(writes, w)
	}
	rename := d.o.rename
	if rename == nil {
		rename = os.Rename
	}
	err := fsutil.WriteAllWith(writes, rename)
	if len(values[catalog.Config]) > 0 {
		err = d.saved(err)
	} else if errors.Is(err, fsutil.ErrNotDurable) {
		d.log.Printf("the settings are saved, but %v", err)
		err = nil
	}
	if err != nil {
		return d.notSaved(err)
	}
	if props != nil {
		for k, note := range d.request(user, props, auto) {
			details[k] += note
		}
	}
	var all []string
	for _, key := range inCatalogOrder(details) {
		all = append(all, details[key])
	}
	d.recordAll(user, actionSetting, all)
	return nil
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
		data, rev, err := instance.PropertiesFile(d.p.ServerDir)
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
		before, _, readErr := d.observe()
		if readErr != nil {
			return readErr
		}
		err = instance.ReplaceProperties(d.p.ServerDir, instance.Revision(f.Revision), content)
		if err == nil {
			d.requestChanges(user, before, content)
		}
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
	for _, it := range catalog.Catalog {
		if v, ok := props[it.Key]; ok && it.File == catalog.Properties {
			if err := it.Check(v); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
