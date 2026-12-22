// SPDX-License-Identifier: GPL-3.0-only

// Package config reads, validates and edits /etc/mcsctl/config.toml.
//
// Reading goes through Viper; writing never does, because Viper drops comments
// and lowercases keys. Edits are made with tomledit instead.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/go-viper/mapstructure/v2"
	"github.com/pelletier/go-toml/v2"
	"github.com/spf13/viper"
)

type Config struct {
	Server struct {
		Memory      string        `mapstructure:"memory"`
		StopTimeout time.Duration `mapstructure:"stop_timeout"`
		WarnPlayers time.Duration `mapstructure:"warn_players"`
	} `mapstructure:"server"`
	Backups struct {
		Every       time.Duration `mapstructure:"every"`
		Keep        int           `mapstructure:"keep"`
		WarnPlayers time.Duration `mapstructure:"warn_players"`
		StopServer  bool          `mapstructure:"stop_server"`
		Dir         string        `mapstructure:"dir"`
	} `mapstructure:"backups"`
	Updates struct {
		AutoMods     bool          `mapstructure:"auto_mods"`
		CheckEvery   time.Duration `mapstructure:"check_every"`
		Window       string        `mapstructure:"window"`
		StartTimeout time.Duration `mapstructure:"start_timeout"`
	} `mapstructure:"updates"`
	Logs struct {
		KeepDays int `mapstructure:"keep_days"`
	} `mapstructure:"logs"`
	UI struct {
		Language string `mapstructure:"language"`
		Mouse    bool   `mapstructure:"mouse"`
	} `mapstructure:"ui"`

	short time.Duration // see Short
}

// Short is the updates.check_every of the file if it is under the minimum, which is used
// instead, or 0.
func (c Config) Short() time.Duration { return c.short }

// Revision identifies the exact content of a config file (sha256, hex).
type Revision string

// ErrChanged is returned by Prepare when the file is not the one that was loaded.
var ErrChanged = errors.New("config changed on disk")

// KeepMax is the most temporary backups that can be kept.
const KeepMax = 100

// KeepDaysMax is the most days that old logs can be kept.
const KeepDaysMax = 3650

// MaxStopTimeout is the longest server.stop_timeout.
const MaxStopTimeout = time.Hour

// MinCheckEvery is the shortest updates.check_every, other than 0. A file from before can
// have less, from a minute on: see Config.Short.
const MinCheckEvery = time.Hour

var errShort = problem("config.too_short", "updates.check_every", FormatDuration(MinCheckEvery))

// MinStartTimeout and MaxStartTimeout are the limits of updates.start_timeout.
const (
	MinStartTimeout = time.Minute
	MaxStartTimeout = 24 * time.Hour
)

// ProblemError is a config problem with a translatable description. Err is the
// cause, if it was not the content of the file.
type ProblemError struct{ translatable }

// translatable is named apart because a field called Error would hide the method.
type translatable = i18n.Error

func problem(key string, args ...string) error {
	return &ProblemError{*i18n.NewError(nil, key, args...)}
}

// Default returns the settings used for anything the file leaves out. Memory is
// empty: setup works it out from the machine.
func Default() Config {
	var c Config
	c.Server.StopTimeout = time.Minute
	c.Server.WarnPlayers = 10 * time.Second
	c.Backups.Every = 24 * time.Hour
	c.Backups.Keep = 3
	c.Backups.WarnPlayers = 30 * time.Second
	c.Backups.Dir = "/var/lib/mcsctl/backups"
	c.Updates.CheckEvery = 12 * time.Hour
	c.Updates.Window = "04:00-06:00"
	c.Updates.StartTimeout = 30 * time.Minute
	c.Logs.KeepDays = 14
	c.UI.Language = "auto"
	c.UI.Mouse = true
	return c
}

// Load reads and validates the file at path. A missing file is reported as an
// error wrapping os.ErrNotExist.
func Load(path string) (Config, Revision, error) {
	data, err := readFile(path)
	if err != nil {
		return Config{}, "", err
	}
	c, _, err := parse(data)
	return c, revision(data), err
}

// Read returns the content of the file at path, valid or not, and its revision.
func Read(path string) ([]byte, Revision, error) {
	data, err := readFile(path)
	if err != nil {
		return nil, "", err
	}
	return data, revision(data), nil
}

func revision(data []byte) Revision {
	sum := sha256.Sum256(data)
	return Revision(hex.EncodeToString(sum[:]))
}

// parse reads data as a config. It also returns the keys that it ignores, as they
// are not settings of mcsctl, sorted.
func parse(data []byte) (Config, []string, error) {
	// Viper's own syntax errors carry no line number; go-toml does.
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		var de *toml.DecodeError
		if errors.As(err, &de) {
			row, _ := de.Position()
			return Config{}, nil, problem("config.syntax", strconv.Itoa(row), de.Error())
		}
		return Config{}, nil, problem("config.invalid", err.Error())
	}

	ignored, err := checkKeys(raw)
	if err != nil {
		return Config{}, nil, err
	}

	v := viper.New()
	if err := v.MergeConfigMap(raw); err != nil {
		return Config{}, nil, problem("config.invalid", err.Error())
	}
	c := Default()
	// Strict about types: "5" is not a number.
	err = v.UnmarshalExact(&c, func(dc *mapstructure.DecoderConfig) { dc.WeaklyTypedInput = false })
	if err != nil {
		return Config{}, nil, problem("config.invalid", err.Error())
	}
	if e := c.Updates.CheckEvery; e >= time.Minute && e < MinCheckEvery {
		c.short, c.Updates.CheckEvery = e, MinCheckEvery
	}
	if err := validate(c); err != nil {
		return Config{}, nil, err
	}
	return c, ignored, nil
}

var (
	// No leading zero: 0G and 00M are not a memory size.
	memoryRe = regexp.MustCompile(`^[1-9][0-9]*[MG]$`)
	windowRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]-([01][0-9]|2[0-3]):[0-5][0-9]$`)
)

// ValidMemory reports whether s can be the value of server.memory, other than
// empty.
func ValidMemory(s string) bool { return memoryRe.MatchString(s) }

// MemoryBytes is the number of bytes that a memory size like 512M or 6G means. It is
// not ok if s is not valid, or is more than a number can hold.
func MemoryBytes(s string) (n uint64, ok bool) {
	if !ValidMemory(s) {
		return 0, false
	}
	shift := 20
	if s[len(s)-1] == 'G' {
		shift = 30
	}
	n, err := strconv.ParseUint(s[:len(s)-1], 10, 64)
	if err != nil || n > math.MaxUint64>>shift {
		return 0, false
	}
	return n << shift, true
}

func validate(c Config) error {
	if c.Server.Memory != "" && !ValidMemory(c.Server.Memory) {
		return problem("config.bad_memory", "server.memory")
	}
	// Sub-second values are almost certainly a mistake (bare numbers are
	// already rejected by checkKeys).
	for _, d := range []struct {
		name string
		v    time.Duration
		min  time.Duration
	}{
		{"server.stop_timeout", c.Server.StopTimeout, time.Second},
		{"server.warn_players", c.Server.WarnPlayers, 0}, // 0 disables the warning
		{"backups.every", c.Backups.Every, 0},            // 0 turns automatic backups off
		{"backups.warn_players", c.Backups.WarnPlayers, 0},
	} {
		if d.v < d.min || (d.v > 0 && d.v < time.Second) {
			return problem("config.bad_duration", d.name)
		}
	}
	// More would be of no use, and it is added to other times.
	if c.Server.StopTimeout > MaxStopTimeout {
		return problem("config.too_long", "server.stop_timeout", FormatDuration(MaxStopTimeout))
	}
	// "0s" turns the search off; anything else would load Modrinth and the loaders.
	if e := c.Updates.CheckEvery; e != 0 && e < MinCheckEvery {
		return errShort
	}
	switch t := c.Updates.StartTimeout; {
	case t < MinStartTimeout:
		return problem("config.too_short", "updates.start_timeout", FormatDuration(MinStartTimeout))
	case t > MaxStartTimeout:
		return problem("config.too_long", "updates.start_timeout", FormatDuration(MaxStartTimeout))
	}
	for _, n := range []struct {
		name     string
		v        int
		min, max int
	}{
		{"backups.keep", c.Backups.Keep, 1, KeepMax},
		{"logs.keep_days", c.Logs.KeepDays, 0, KeepDaysMax}, // 0 disables log cleanup
	} {
		if n.v < n.min || n.v > n.max {
			return problem("config.bad_range", n.name, strconv.Itoa(n.min), strconv.Itoa(n.max))
		}
	}
	if !filepath.IsAbs(c.Backups.Dir) || strings.ContainsFunc(c.Backups.Dir, unicode.IsControl) {
		return problem("config.bad_path", "backups.dir")
	}
	if !windowRe.MatchString(c.Updates.Window) {
		return problem("config.bad_window", "updates.window")
	}
	return oneOf("ui.language", c.UI.Language, "auto", "en", "es")
}

// Retired maps the keys that older versions wrote to the setting, or the command, that
// replaced them.
var Retired = map[string]string{
	"backups.keep_automatic":     "backups.keep",
	"backups.keep_before_change": "backups.keep",
	"updates.mode":               "updates.auto_mods",
	"updates.loader":             "updates.auto_mods",
	"updates.auto_hotfix":        "mcsctl upgrade VERSION",
}

// checkKeys removes from raw, and returns, the keys that are not exactly the
// documented lowercase ones: Viper lowercases keys, so Keep_Days would load. It
// rejects what Viper would let through: fractional integers, and durations that
// are not strings.
func checkKeys(raw map[string]any) (ignored []string, err error) {
	tables := map[string]bool{}
	for k := range settings {
		tables[strings.SplitN(k, ".", 2)[0]] = true
	}
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		if !tables[name] {
			ignored = append(ignored, name)
			delete(raw, name)
			continue
		}
		m, ok := raw[name].(map[string]any)
		if !ok {
			continue // a type error, reported by the decoder
		}
		for _, k := range slices.Sorted(maps.Keys(m)) {
			full := name + "." + k
			st, ok := settings[full]
			if !ok {
				ignored = append(ignored, full)
				delete(m, k)
				continue
			}
			switch st.kind {
			case kDuration:
				s, ok := m[k].(string)
				if _, err := time.ParseDuration(s); !ok || err != nil {
					return nil, problem("config.bad_duration", full)
				}
			case kInt:
				if _, ok := m[k].(float64); ok {
					return nil, problem("config.bad_number", full, strconv.Itoa(st.min))
				}
			}
		}
	}
	slices.Sort(ignored)
	return ignored, nil
}

func oneOf(name, v string, allowed ...string) error {
	for _, a := range allowed {
		if v == a {
			return nil
		}
	}
	return problem("config.bad_choice", name, strings.Join(allowed, ", "))
}

// Create writes a commented config file for c. It fails with os.ErrExist if
// there already is one.
func Create(path string, c Config) error {
	// Check then rename: a file created in between by someone else is replaced.
	if _, err := os.Lstat(path); err == nil {
		return &os.PathError{Op: "create", Path: path, Err: os.ErrExist}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data := []byte(render(c))
	if c, _, err := parse(data); err != nil {
		return err
	} else if c.short != 0 {
		return errShort
	}
	// 0664: the file is edited by members of the minecraft group.
	return fsutil.WriteAtomic(path, data, 0o664)
}

// render writes only the settings that mcsctl uses so far; Default fills in the rest.
func render(c Config) string {
	return fmt.Sprintf(`[server]
# Empty means setup picks a value from the machine's memory.
memory = %s
# After this long the stop goes on, and you can force it if you want.
stop_timeout = %s
# Before a stop or a restart, if somebody is playing. "0s" does not warn.
warn_players = %s

[backups]
# Automatic backups: "0s" turns them off.
every = %s
# How many temporary backups are kept, of every kind together.
keep = %d
# Before an automatic backup, if somebody is playing. "0s" does not warn.
warn_players = %s
# Stop the server for an automatic backup, instead of backing it up while it runs.
stop_server = %t
# Where the backups are. The service runs as its own user, so changing it needs
# sudo, and the new folder must be writable by that user.
%s

[updates]
# Update the mods and the loader by themselves, inside the window.
auto_mods = %t
# How often to look for updates: "0s" does not look by itself.
check_every = %s
# Hours, local time, in which they are applied by themselves.
window = %s
# A start that does not reach "Done" in this time failed, and the backup is restored.
start_timeout = %s

[ui]
language = %s # auto, en, es
mouse = %t
`,
		tomlString(c.Server.Memory), tomlString(FormatDuration(c.Server.StopTimeout)), tomlString(FormatDuration(c.Server.WarnPlayers)),
		tomlString(FormatDuration(c.Backups.Every)), c.Backups.Keep,
		tomlString(FormatDuration(c.Backups.WarnPlayers)), c.Backups.StopServer,
		backupsDir(c.Backups.Dir),
		c.Updates.AutoMods, tomlString(FormatDuration(c.Updates.CheckEvery)),
		tomlString(c.Updates.Window), tomlString(FormatDuration(c.Updates.StartTimeout)),
		tomlString(c.UI.Language), c.UI.Mouse)
}

// backupsDir is the line of backups.dir: live if it is not the default.
func backupsDir(dir string) string {
	def := Default().Backups.Dir
	if filepath.Clean(dir) == filepath.Clean(def) {
		return "# dir = " + tomlString(def)
	}
	return "dir = " + tomlString(dir)
}

// FormatDuration writes d as a value of the file, with the largest unit that fits.
func FormatDuration(d time.Duration) string {
	switch {
	case d != 0 && d%time.Hour == 0:
		return strconv.FormatInt(int64(d/time.Hour), 10) + "h"
	case d != 0 && d%time.Minute == 0:
		return strconv.FormatInt(int64(d/time.Minute), 10) + "m"
	case d%time.Second == 0:
		return strconv.FormatInt(int64(d/time.Second), 10) + "s"
	}
	return d.String()
}

// tomlString renders s as a TOML basic string. Go's %q is not usable: it emits
// escapes such as \x01 that TOML does not have.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
