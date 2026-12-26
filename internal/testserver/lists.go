// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"bytes"
	"cmp"
	"crypto/md5"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	whitelistFile = "whitelist.json"
	opsFile       = "ops.json"
	bansFile      = "banned-players.json"
	cacheFile     = "usercache.json"
	propsFile     = "server.properties"
	profilesFile  = "profiles.json" // of this fake: who has each name now

	dateFormat     = "2006-01-02 15:04:05 -0700"
	notWhitelisted = "You are not white-listed on this server!"
)

type profile struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

func (p profile) who() profile { return p }

// is reports whether p, of a list, is the account q. One without an account is a name.
func (p profile) is(q profile) bool {
	return p.UUID == q.UUID || p.UUID == "" && strings.EqualFold(p.Name, q.Name)
}

type operator struct {
	profile
	Level               int  `json:"level"`
	BypassesPlayerLimit bool `json:"bypassesPlayerLimit"`
}

type ban struct {
	profile
	Created string `json:"created"`
	Source  string `json:"source"`
	Expires string `json:"expires"`
	Reason  string `json:"reason"`
}

type cached struct {
	profile
	ExpiresOn string `json:"expiresOn"`
}

// lists is what the game holds in memory: it reads its files as it starts, and
// writes them at each change.
type lists struct {
	whitelist         []profile
	ops               []operator
	bans              []ban
	cache             []cached
	on, enforced      bool
	opPermissionLevel int
}

func loadLists() *lists {
	level, err := strconv.Atoi(valueIn(propsFile, "op-permission-level"))
	if err != nil {
		level = 4
	}
	return &lists{
		whitelist:         load[profile](whitelistFile),
		ops:               load[operator](opsFile),
		bans:              load[ban](bansFile),
		cache:             load[cached](cacheFile),
		on:                valueIn(propsFile, "white-list") == "true",
		enforced:          valueIn(propsFile, "enforce-whitelist") == "true",
		opPermissionLevel: level,
	}
}

// command answers the commands about who can join, who administers and who is banned.
func (l *lists) command(cmd, rest string) {
	name, reason, _ := strings.Cut(rest, " ")
	switch cmd {
	case "whitelist":
		l.whitelistCommand(name, reason)
	case "op":
		l.withProfile(rest, l.op)
	case "deop":
		l.withProfile(rest, l.deop)
	case "ban":
		l.withProfile(name, func(p profile) { l.ban(p, cmp.Or(reason, "Banned by an operator.")) })
	case "pardon":
		l.withProfile(rest, l.pardon)
	case "kick":
		kick(rest)
	}
}

// plainName is what the argument of kick takes without a selector.
var plainName = regexp.MustCompile(`^[0-9A-Za-z_.+-]+$`)

// kick is for a name, @a, or @a[name=!"NAME",name=!"NAME"], everybody but those, where " and \
// have a \ before, with a reason.
func kick(rest string) {
	target, reason, _ := strings.Cut(rest, " ")
	is := func(player string) bool { return strings.EqualFold(player, target) }
	if selector, ok := strings.CutPrefix(rest, "@a["); ok {
		var but []string
		if but, reason, ok = excluded(selector); !ok {
			answer("Incorrect argument for command")
			return
		}
		is = func(player string) bool { return !slices.Contains(but, player) }
	} else if target == "@a" {
		is = func(string) bool { return true }
	} else if !plainName.MatchString(target) {
		answer("Incorrect argument for command")
		return
	}
	reason = cmp.Or(reason, "Kicked by an operator")
	kicked := slices.DeleteFunc(readPlayers(), func(player string) bool { return !is(player) })
	if len(kicked) == 0 {
		answer("No player was found")
		return
	}
	for _, player := range kicked {
		answer("Kicked " + player + ": " + reason)
	}
	disconnect(reason, is)
}

// kickAndThen is kick and what after says, seen all at once. Paper's format writes elsewhere.
func (l *lists) kickAndThen(rest, after string) {
	var said bytes.Buffer
	out := output
	output = &said
	kick(rest)
	for line := range strings.Lines(after) {
		cmd, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		if cmd == "join" {
			replace("players.txt", []byte(strings.Join(append(readPlayers(), rest), "\n")))
		} else {
			l.command(cmd, rest)
		}
	}
	output = out
	output.Write(said.Bytes())
}

var notName = regexp.MustCompile(`^name=!"((?:[^"\\]|\\["\\])*)"([],])`)

// excluded reads the rest of a selector, after its [, and the reason after it.
func excluded(s string) (names []string, reason string, ok bool) {
	for {
		m := notName.FindStringSubmatch(s)
		if m == nil {
			return nil, "", false
		}
		names = append(names, strings.NewReplacer(`\\`, `\`, `\"`, `"`).Replace(m[1]))
		s = s[len(m[0]):]
		if m[2] == "]" {
			reason, spaced := strings.CutPrefix(s, " ")
			return names, reason, spaced || s == ""
		}
	}
}

func (l *lists) whitelistCommand(sub, name string) {
	switch sub {
	case "on", "off":
		on := sub == "on"
		if l.on == on {
			answer("Whitelist is already turned " + sub)
			return
		}
		l.on = on
		setProperty("white-list", strconv.FormatBool(on))
		answer("Whitelist is now turned " + sub)
		l.enforce()
	case "reload":
		if exists(whitelistFile) { // without the file, the game keeps what it has
			l.whitelist = load[profile](whitelistFile)
		}
		answer("Reloaded the whitelist")
		l.enforce()
	case "add":
		l.withProfile(name, func(p profile) {
			if index(l.whitelist, p) >= 0 {
				answer("Player is already whitelisted")
				return
			}
			l.whitelist = append(l.whitelist, p)
			save(whitelistFile, l.whitelist)
			answer("Added " + p.Name + " to the whitelist")
		})
	case "remove":
		l.withProfile(name, func(p profile) {
			i := index(l.whitelist, p)
			if i < 0 {
				answer("Player is not whitelisted")
				return
			}
			l.whitelist = slices.Delete(l.whitelist, i, i+1)
			save(whitelistFile, l.whitelist)
			answer("Removed " + p.Name + " from the whitelist")
			l.enforce()
		})
	default:
		answer("Unknown or incomplete command, see below for error")
	}
}

func (l *lists) op(p profile) {
	if index(l.ops, p) >= 0 {
		answer("Nothing changed. The player is already an operator")
		return
	}
	l.ops = append(l.ops, operator{profile: p, Level: l.opPermissionLevel})
	save(opsFile, l.ops)
	answer("Made " + p.Name + " a server operator")
}

func (l *lists) deop(p profile) {
	i := index(l.ops, p)
	if i < 0 {
		answer("Nothing changed. The player is not an operator")
		return
	}
	l.ops = slices.Delete(l.ops, i, i+1)
	save(opsFile, l.ops)
	answer("Made " + p.Name + " no longer a server operator")
	l.enforce()
}

func (l *lists) ban(p profile, reason string) {
	if index(l.bans, p) >= 0 {
		answer("Nothing changed. The player is already banned")
		return
	}
	l.bans = append(l.bans, ban{p, time.Now().Format(dateFormat), "Server", "forever", reason})
	save(bansFile, l.bans)
	answer("Banned " + p.Name + ": " + reason)
	disconnect("You are banned from this server", func(player string) bool { return strings.EqualFold(player, p.Name) })
}

func (l *lists) pardon(p profile) {
	i := index(l.bans, p)
	if i < 0 {
		answer("Nothing changed. The player isn't banned")
		return
	}
	l.bans = slices.Delete(l.bans, i, i+1)
	save(bansFile, l.bans)
	answer("Unbanned " + p.Name)
}

// enforce kicks who is not on an enforced whitelist, operators too.
func (l *lists) enforce() {
	if l.on && l.enforced {
		disconnect(notWhitelisted, func(player string) bool { return !slices.ContainsFunc(l.whitelist, named(player)) })
	}
}

// withProfile looks up the account of name, the only argument left, which also goes
// to the cache of the game, and calls do with it if there is one.
func (l *lists) withProfile(name string, do func(profile)) {
	if name == "" {
		answer("Unknown or incomplete command, see below for error")
		return
	}
	if strings.Contains(name, " ") {
		answer("Incorrect argument for command")
		return
	}
	if matching(strings.Split(setting("FAKE_UNKNOWN"), ","), name) != "" {
		answer("That player does not exist")
		return
	}
	p := l.account(name)
	l.cache = slices.DeleteFunc(l.cache, func(c cached) bool { return c.is(p) || strings.EqualFold(c.Name, name) })
	l.cache = slices.Insert(l.cache, 0, cached{p, time.Now().AddDate(0, 1, 0).Format(dateFormat)})
	save(cacheFile, l.cache)
	do(p)
}

// account is that of name in the cache, unless it has expired. Then it is looked up: in
// profilesFile, or else who has that name in a list keeps it.
func (l *lists) account(name string) profile {
	for _, c := range l.cache {
		if end, err := time.Parse(dateFormat, c.ExpiresOn); err == nil && time.Now().Before(end) && strings.EqualFold(c.Name, name) {
			return c.profile
		}
	}
	all := append(load[profile](profilesFile), l.whitelist...)
	for _, o := range l.ops {
		all = append(all, o.profile)
	}
	for _, b := range l.bans {
		all = append(all, b.profile)
	}
	if i := slices.IndexFunc(all, named(name)); i >= 0 && all[i].UUID != "" {
		return all[i]
	}
	return profile{offlineUUID(name), name}
}

func named(name string) func(profile) bool {
	return func(p profile) bool { return strings.EqualFold(p.Name, name) }
}

// offlineUUID is the same for a name however it is written.
func offlineUUID(name string) string {
	sum := md5.Sum([]byte("OfflinePlayer:" + strings.ToLower(name)))
	sum[6] = sum[6]&0x0f | 0x30
	sum[8] = sum[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:])
}

func index[T interface{ who() profile }](list []T, p profile) int {
	return slices.IndexFunc(list, func(v T) bool { return v.who().is(p) })
}

// matching is the one of names that is name, or "".
func matching(names []string, name string) string {
	if i := slices.IndexFunc(names, func(n string) bool { return strings.EqualFold(n, name) }); i >= 0 {
		return names[i]
	}
	return ""
}

// disconnect takes out of players.txt those that kicked says, with what the game logs.
func disconnect(reason string, kicked func(string) bool) {
	players := readPlayers()
	stay := slices.DeleteFunc(slices.Clone(players), kicked)
	if len(stay) == len(players) {
		return
	}
	for _, name := range players {
		if kicked(name) {
			say("Server thread/INFO", name+" lost connection: "+reason)
			say("Server thread/INFO", name+" left the game")
		}
	}
	replace("players.txt", []byte(strings.Join(stay, "\n")))
}

func answer(text string) { say("Server thread/INFO", text) }

// load is the list in file: nil if it cannot be read, which the game starts as empty.
func load[T any](file string) []T {
	// A pipe, which some tests leave there, would block.
	if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() {
		return nil
	}
	data, err := os.ReadFile(file)
	var list []T
	if err != nil || json.Unmarshal(data, &list) != nil {
		return nil
	}
	return list
}

func save[T any](file string, list []T) {
	if list == nil {
		list = []T{}
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		say("Server thread/ERROR", "Failed to save: "+err.Error())
		return
	}
	replace(file, data)
}

func setProperty(key, value string) {
	data, _ := os.ReadFile(propsFile) // a new one, if it is not there
	var b strings.Builder
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	found := false
	for line := range strings.Lines(string(data)) {
		if k, _, ok := strings.Cut(line, "="); ok && k == key {
			line, found = key+"="+value+"\n", true
		}
		b.WriteString(line)
	}
	if !found {
		fmt.Fprintf(&b, "%s=%s\n", key, value)
	}
	replace(propsFile, []byte(b.String()))
}

// replace writes file whole, so that nobody reads half of one.
func replace(file string, data []byte) {
	next := file + ".new"
	err := os.WriteFile(next, data, 0o644)
	if err == nil {
		err = os.Rename(next, file)
	}
	if err != nil {
		say("Server thread/ERROR", "Failed to save: "+err.Error())
	}
}
