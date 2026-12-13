// Package config reads, validates and edits /etc/mcsctl/config.toml.
//
// Reading goes through Viper; writing never does, because Viper drops comments
// and lowercases keys. Edits are made with tomledit instead.
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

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
	} `mapstructure:"server"`
	Backups struct {
		Every            time.Duration `mapstructure:"every"`
		KeepAutomatic    int           `mapstructure:"keep_automatic"`
		KeepBeforeChange int           `mapstructure:"keep_before_change"`
		WarnPlayers      time.Duration `mapstructure:"warn_players"`
		StopServer       bool          `mapstructure:"stop_server"`
		Dir              string        `mapstructure:"dir"`
	} `mapstructure:"backups"`
	Updates struct {
		Mode       string        `mapstructure:"mode"`
		CheckEvery time.Duration `mapstructure:"check_every"`
		Window     string        `mapstructure:"window"`
		Loader     bool          `mapstructure:"loader"`
	} `mapstructure:"updates"`
	Logs struct {
		KeepDays int `mapstructure:"keep_days"`
	} `mapstructure:"logs"`
	UI struct {
		Language string `mapstructure:"language"`
		Mouse    bool   `mapstructure:"mouse"`
	} `mapstructure:"ui"`
}

// Revision identifies the exact content of a config file (sha256, hex).
type Revision string

// ErrChanged is returned by Set when the file is not the one that was loaded.
var ErrChanged = errors.New("config changed on disk")

// ProblemError is a config problem with a translatable description.
type ProblemError struct{ Msg i18n.Message }

func (e *ProblemError) Error() string { return i18n.New("en").M(e.Msg) }

func problem(key string, args ...string) error {
	return &ProblemError{Msg: i18n.Message{Key: key, Args: args}}
}

// Default returns the settings used for anything the file leaves out. Memory is
// empty: setup works it out from the machine.
func Default() Config {
	var c Config
	c.Server.StopTimeout = 300 * time.Second
	c.Backups.Every = 24 * time.Hour
	c.Backups.KeepAutomatic = 3
	c.Backups.KeepBeforeChange = 3
	c.Backups.WarnPlayers = 30 * time.Second
	c.Backups.Dir = "/opt/minecraft-backups"
	c.Updates.Mode = "notify"
	c.Updates.CheckEvery = 12 * time.Hour
	c.Updates.Window = "04:00-06:00"
	c.Logs.KeepDays = 14
	c.UI.Language = "auto"
	c.UI.Mouse = true
	return c
}

// Load reads and validates the file at path. A missing file is reported as an
// error wrapping os.ErrNotExist.
func Load(path string) (Config, Revision, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, "", err
	}
	c, err := parse(data)
	return c, revision(data), err
}

func revision(data []byte) Revision {
	sum := sha256.Sum256(data)
	return Revision(hex.EncodeToString(sum[:]))
}

func parse(data []byte) (Config, error) {
	// Viper's own syntax errors carry no line number; go-toml does.
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		var de *toml.DecodeError
		if errors.As(err, &de) {
			row, _ := de.Position()
			return Config{}, problem("config.syntax", strconv.Itoa(row), de.Error())
		}
		return Config{}, problem("config.invalid", err.Error())
	}

	v := viper.New()
	v.SetConfigType("toml")
	if err := v.ReadConfig(bytes.NewReader(data)); err != nil {
		return Config{}, problem("config.invalid", err.Error())
	}
	c := Default()
	// Strict: unknown settings are errors, and "5" is not a number.
	err := v.UnmarshalExact(&c, func(dc *mapstructure.DecoderConfig) { dc.WeaklyTypedInput = false })
	if err != nil {
		return Config{}, problem("config.invalid", err.Error())
	}
	if err := validate(c); err != nil {
		return Config{}, err
	}
	return c, nil
}

var (
	memoryRe = regexp.MustCompile(`^[0-9]+[MG]$`)
	windowRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]-([01][0-9]|2[0-3]):[0-5][0-9]$`)
)

func validate(c Config) error {
	if c.Server.Memory != "" && !memoryRe.MatchString(c.Server.Memory) {
		return problem("config.bad_memory", "server.memory")
	}
	// A bare number such as every = 24 decodes as 24ns, so durations that must
	// be positive are required to be at least a second.
	for _, d := range []struct {
		name string
		v    time.Duration
		min  time.Duration
	}{
		{"server.stop_timeout", c.Server.StopTimeout, time.Second},
		{"backups.every", c.Backups.Every, time.Second},
		{"backups.warn_players", c.Backups.WarnPlayers, 0},
		{"updates.check_every", c.Updates.CheckEvery, time.Second},
	} {
		if d.v < d.min || (d.v > 0 && d.v < time.Second) {
			return problem("config.bad_duration", d.name)
		}
	}
	for _, n := range []struct {
		name string
		v    int
		min  int
	}{
		{"backups.keep_automatic", c.Backups.KeepAutomatic, 0},
		{"backups.keep_before_change", c.Backups.KeepBeforeChange, 0},
		{"logs.keep_days", c.Logs.KeepDays, 0}, // 0 disables log cleanup
	} {
		if n.v < n.min {
			return problem("config.bad_number", n.name, strconv.Itoa(n.min))
		}
	}
	if !windowRe.MatchString(c.Updates.Window) {
		return problem("config.bad_window", "updates.window")
	}
	if err := oneOf("updates.mode", c.Updates.Mode, "notify", "auto", "off"); err != nil {
		return err
	}
	return oneOf("ui.language", c.UI.Language, "auto", "en", "es")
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
	// 0664: the file is edited by members of the minecraft group.
	return fsutil.WriteAtomic(path, []byte(render(c)), 0o664)
}

func render(c Config) string {
	return fmt.Sprintf(`[server]
# Empty means setup picks a value from the machine's memory.
memory = %q
stop_timeout = %q

[backups]
every = %q
keep_automatic = %d
keep_before_change = %d
warn_players = %q
stop_server = %t
dir = %q

[updates]
mode = %q # notify, auto, off
check_every = %q
window = %q # local time
loader = %t

[logs]
keep_days = %d

[ui]
language = %q # auto, en, es
mouse = %t
`,
		c.Server.Memory, fmtDuration(c.Server.StopTimeout),
		fmtDuration(c.Backups.Every), c.Backups.KeepAutomatic, c.Backups.KeepBeforeChange,
		fmtDuration(c.Backups.WarnPlayers), c.Backups.StopServer, c.Backups.Dir,
		c.Updates.Mode, fmtDuration(c.Updates.CheckEvery), c.Updates.Window, c.Updates.Loader,
		c.Logs.KeepDays,
		c.UI.Language, c.UI.Mouse)
}

func fmtDuration(d time.Duration) string {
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
