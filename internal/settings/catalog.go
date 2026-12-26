// SPDX-License-Identifier: GPL-3.0-only

// Package settings lists what a person can change in mcsctl and in Minecraft,
// with the values that each setting accepts. Changing which ones there are, and
// their names, only takes this file and the texts.
package settings

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

// Kind is the kind of value of a setting.
type Kind string

const (
	Size     Kind = "size"     // of memory, like 512M or 6G
	Duration Kind = "duration" // like 30s, 5m or 1h
	Int      Kind = "int"      // between Min and Max
	Bool     Kind = "bool"     // true or false
	Choice   Kind = "choice"   // one of Choices
	Text     Kind = "text"     // one line
)

// The files where the settings are.
const (
	Config     = "config"     // the settings of mcsctl
	Properties = "properties" // server.properties of Minecraft
)

// maxText is how long a text can be, in characters.
const maxText = 120

// The groups in which the settings are shown, in this order.
const (
	Server      = "server"      // what mcsctl does with Minecraft
	Backups     = "backups"     // copies of the world and the settings
	Updates     = "updates"     // of the game, the loader and the mods
	Minecraft   = "minecraft"   // what the game does with its players
	Performance = "performance" // what costs the machine work
	Interface   = "interface"   // how mcsctl looks
)

type Item struct {
	Key     string // "server.memory" or a server.properties key such as "max-players"
	File    string // Config or Properties
	Group   string // where it is shown
	Kind    Kind
	Choices []string // for Choice
	Min     int      // for Int
	Max     int      // for Int
	Restart bool     // Minecraft only takes it when it starts
	Label   string   // i18n key of its name
	Help    string   // i18n key of what it does, if its name is not enough
	// Default is what Minecraft uses when server.properties does not have it, as
	// before its first start.
	Default string
}

// Catalog is every setting, in the order in which they are shown. Those of a group
// go together.
var Catalog = []Item{
	{Key: "server.memory", File: Config, Group: Server, Kind: Size, Restart: true},
	{Key: "server.stop_timeout", File: Config, Group: Server, Kind: Duration},
	{Key: "server.warn_players", File: Config, Group: Server, Kind: Duration},
	{Key: "logs.keep_days", File: Config, Group: Server, Kind: Int, Min: 0, Max: config.KeepDaysMax, Help: "settings.help.logs.keep_days"},

	// backups.dir is not here: moving the folder needs sudo, so it is changed with config set or config edit.
	{Key: "backups.every", File: Config, Group: Backups, Kind: Duration},
	{Key: "backups.keep", File: Config, Group: Backups, Kind: Int, Min: 1, Max: config.KeepMax},
	{Key: "backups.warn_players", File: Config, Group: Backups, Kind: Duration},
	{Key: "backups.stop_server", File: Config, Group: Backups, Kind: Bool},

	{Key: "updates.auto_mods", File: Config, Group: Updates, Kind: Bool},
	{Key: "updates.check_every", File: Config, Group: Updates, Kind: Duration},
	{Key: "updates.window", File: Config, Group: Updates, Kind: Text},
	{Key: "updates.start_timeout", File: Config, Group: Updates, Kind: Duration, Help: "settings.help.updates.start_timeout"},

	{Key: "max-players", File: Properties, Group: Minecraft, Kind: Int, Min: 1, Max: 1000, Restart: true, Default: "20"},
	// Turning it on also turns on enforce-whitelist, unless the person has asked for it otherwise: see instance.Companions.
	// Its default depends on the version: false before 26.3, true from it. setup always
	// writes it, so the default only shows in a file without the line, edited by hand,
	// until Minecraft starts and writes its own (README, settings).
	{Key: "white-list", File: Properties, Group: Minecraft, Kind: Bool, Restart: true, Default: "false"},
	{Key: "motd", File: Properties, Group: Minecraft, Kind: Text, Restart: true, Default: "A Minecraft Server"},
	{Key: "difficulty", File: Properties, Group: Minecraft, Kind: Choice, Choices: []string{"peaceful", "easy", "normal", "hard"}, Restart: true, Default: "easy"},
	{Key: "gamemode", File: Properties, Group: Minecraft, Kind: Choice, Choices: []string{"survival", "creative", "adventure", "spectator"}, Restart: true, Default: "survival"},
	// Below 1024 only root can listen, and Minecraft never runs as root.
	{Key: "server-port", File: Properties, Group: Minecraft, Kind: Int, Min: 1024, Max: 65535, Restart: true, Default: "25565"},
	// Whether Mojang is asked who each player is. Without it anybody can take any name.
	{Key: "online-mode", File: Properties, Group: Minecraft, Kind: Bool, Restart: true, Default: "true"},

	{Key: "view-distance", File: Properties, Group: Performance, Kind: Int, Min: 3, Max: 32, Restart: true, Default: "10"},
	{Key: "simulation-distance", File: Properties, Group: Performance, Kind: Int, Min: 3, Max: 32, Restart: true, Default: "10"},

	{Key: "ui.language", File: Config, Group: Interface, Kind: Choice, Choices: []string{"auto", "en", "es"}},
	{Key: "ui.mouse", File: Config, Group: Interface, Kind: Bool},
}

// GroupLabel is the i18n key of the name of a group.
func GroupLabel(group string) string { return "settings.group." + group }

func init() {
	for i := range Catalog {
		Catalog[i].Label = "settings." + Catalog[i].Key
	}
}

// Find returns the setting called key.
func Find(key string) (Item, bool) {
	i := slices.IndexFunc(Catalog, func(it Item) bool { return it.Key == key })
	if i < 0 {
		return Item{}, false
	}
	return Catalog[i], true
}

// Opens is the i18n key of what is said before a setting gets a value that lets in
// whoever finds the server, or empty if the value does not.
func Opens(key, value string) string {
	if (key == "online-mode" || key == "white-list") && value == "false" {
		return "settings.opens." + key
	}
	return ""
}

// Opened lists what is said of a change of server.properties from before to after,
// for the settings that it turns to a value that lets in whoever finds the server.
func Opened(before, after map[string]string) []string {
	var said []string
	for _, key := range []string{"online-mode", "white-list"} {
		if text := Opens(key, after[key]); text != "" && Opens(key, before[key]) == "" {
			said = append(said, text)
		}
	}
	return said
}

// ChoiceLabel is the i18n key of the name of one of its choices.
func (i Item) ChoiceLabel(choice string) string { return i.Label + "." + choice }

func fail(key string, args ...string) error { return i18n.NewError(nil, key, args...) }

// Unknown is the error for a setting called key that is not in the Catalog. It
// says which ones there are, or what replaced it.
func Unknown(key string) error {
	if now, ok := config.Retired[key]; ok {
		return fail("config.retired", key, now)
	}
	keys := make([]string, len(Catalog))
	for i, it := range Catalog {
		keys[i] = it.Key
	}
	return fail("settings.unknown", key, strings.Join(keys, ", "))
}

var number = regexp.MustCompile(`^(0|-?[1-9][0-9]{0,9})$`)

// Check reports whether value can be that of the setting. The error names it. A
// memory size is compared with memory, the bytes there are for Minecraft; 0 is unknown.
func (i Item) Check(value string, memory uint64) error {
	switch i.Kind {
	case Int:
		n, err := strconv.Atoi(value)
		if !number.MatchString(value) || err != nil || n < i.Min || n > i.Max {
			key := "settings.bad_number"
			if i.Key == "server-port" {
				key = "settings.bad_port"
			}
			return fail(key, i.Key, strconv.Itoa(i.Min), strconv.Itoa(i.Max))
		}
	case Bool:
		if value != "true" && value != "false" {
			return fail("settings.bad_bool", i.Key)
		}
	case Choice:
		if !slices.Contains(i.Choices, value) {
			return fail("config.bad_choice", i.Key, strings.Join(i.Choices, ", "))
		}
	case Text:
		if utf8.RuneCountInString(value) > maxText || !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
			return fail("settings.bad_text", i.Key, strconv.Itoa(maxText))
		}
	case Size:
		if !config.ValidMemory(value) {
			return fail("config.bad_memory", i.Key)
		}
		if memory > 0 && !fits(value, memory) {
			return fail("settings.too_much_memory", i.Key, value, i18n.Size(i18n.RoundedDown(memory)))
		}
	}
	if i.File == Config {
		return config.Check(i.Key, value)
	}
	return nil
}

// fits reports whether the valid memory size s is at most total bytes.
func fits(s string, total uint64) bool {
	n, ok := config.MemoryBytes(s)
	return ok && n <= total // not ok: more than a number can hold
}
