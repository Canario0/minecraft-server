// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"slices"
	"strings"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/roster"
)

// lists are Minecraft's files of players. They are of accounts, so who changes their name
// stays in them with the old one: here is who is who.
type lists struct {
	whitelist []roster.Entry // during maintenance, the one that comes back at the end
	temporary []roster.Entry // the one that Minecraft has, the same without maintenance
	closed    *maintenance   // nil without it
	ops       []roster.Op
	bans      []roster.Ban            // without those that have expired
	expired   []roster.Ban            // which Minecraft may still hold
	failed    map[string]error        // the files that cannot be read
	names     map[string]string       // by account: the present one, if it is known
	holders   map[string]roster.Entry // by present name, as it is written: whom Minecraft saw last with it
	accounts  map[string]roster.Entry // by name, in lower case
	cached    map[string]bool         // the names whose account Minecraft knows, not only a list
}

func (d *daemon) lists() lists {
	dir := d.p.ServerDir
	l := lists{failed: map[string]error{}, names: map[string]string{}, holders: map[string]roster.Entry{}, accounts: map[string]roster.Entry{}, cached: map[string]bool{}}
	note := func(file string, err error) {
		if err != nil {
			l.failed[file] = err
		}
	}
	var err error
	l.whitelist, l.temporary, l.closed, err = d.whitelists()
	note(roster.WhitelistFile, err)
	l.ops, err = roster.Ops(dir)
	note(roster.OpsFile, err)
	bans, err := roster.Bans(dir)
	note(roster.BansFile, err)
	for _, b := range bans {
		if b.Expired() {
			l.expired = append(l.expired, b)
		} else {
			l.bans = append(l.bans, b)
		}
	}

	current, err := roster.Accounts(dir)
	note(roster.KnownFile, err)
	for _, e := range current {
		if id := strings.ToLower(e.UUID); l.names[id] == "" {
			l.names[id] = e.Name
			if _, taken := l.holders[e.Name]; !taken {
				l.holders[e.Name] = e
			}
		}
		l.cached[strings.ToLower(e.Name)] = true
	}
	all := slices.Concat(current, l.whitelist, l.temporary, l.opEntries()) // the first ones win
	for _, b := range l.bans {
		all = append(all, b.Entry)
	}
	for _, e := range all {
		key := strings.ToLower(e.Name)
		if _, taken := l.accounts[key]; !taken && e.UUID != "" && roster.Same(l.present(e), e.Name) {
			l.accounts[key] = e
		}
	}
	return l
}

// present is the name that who e is of has now, as far as is known.
func (l lists) present(e roster.Entry) string {
	return cmp.Or(l.names[strings.ToLower(e.UUID)], e.Name)
}

// account is who has name, without a UUID if it is not known.
func (l lists) account(name string) roster.Entry {
	if e, known := l.accounts[strings.ToLower(name)]; known {
		return e
	}
	return roster.Entry{Name: name}
}

// theirs reports whether e is of name: of its account, or with that name while the account
// of e is not known to have another. An offline account is of its name as it is written.
func (l lists) theirs(name string, e roster.Entry) bool {
	return l.account(name).SameAccount(e) ||
		roster.Same(l.present(e), name) && (e.Name == name || !strings.EqualFold(e.UUID, roster.OfflineUUID(e.Name)))
}

// theirsOf is whom c, which takes something away, is about.
func (l lists) theirsOf(c api.PlayerChange) func(roster.Entry) bool {
	if c.Offline {
		return offlineEntry(c.Name).SameAccount
	}
	return func(e roster.Entry) bool { return l.theirs(c.Name, e) }
}

// replacedBy is who leaves their place to the offline account of c: the one that Minecraft
// took for it.
func (l lists) replacedBy(c api.PlayerChange) func(roster.Entry) bool {
	return func(e roster.Entry) bool {
		return (roster.Same(e.Name, c.Name) || l.theirs(c.Name, e)) && !e.SameAccount(offlineEntry(e.Name))
	}
}

// joined reports whether the commands for name are for its offline account, which has joined.
func (l lists) joined(name string) bool {
	return l.cached[strings.ToLower(name)] && l.account(name).SameAccount(offlineEntry(name))
}

// othersKeep reports whether another account with that name has what the command of action
// takes away from the account of name.
func (l lists) othersKeep(name, action string) bool {
	list := l.whitelist
	switch action {
	case api.WhitelistRemove:
	case api.Deop:
		list = l.opEntries()
	default:
		return false
	}
	who := l.account(name)
	return who.UUID != "" && slices.ContainsFunc(list, func(e roster.Entry) bool { return l.theirs(name, e) && !who.SameAccount(e) })
}

// offlineIn is how the offline accounts with that name, in any capitals, are written in the
// list that action takes them out of. It is nil if the account that the commands reach is there.
func (l lists) offlineIn(name, action string) []string {
	var list []roster.Entry
	switch action {
	case api.WhitelistRemove:
		list = l.whitelist
	case api.Deop:
		list = l.opEntries()
	case api.Pardon:
		for _, b := range l.bans {
			list = append(list, b.Entry)
		}
	}
	var found []string
	for _, e := range list {
		if l.account(name).SameAccount(e) {
			return nil
		}
		if strings.EqualFold(e.Name, name) && e.SameAccount(offlineEntry(e.Name)) {
			found = append(found, e.Name)
		}
	}
	return found
}

// without reports whether it is certain that nobody called name is in list. If the account
// of name is not known, it may be there under an older one.
func (l lists) without(list []roster.Entry, name string) bool {
	if !l.person(name).known {
		return len(list) == 0
	}
	return !slices.ContainsFunc(list, l.account(name).SameAccount)
}

func (l lists) opEntries() []roster.Entry {
	var all []roster.Entry
	for _, op := range l.ops {
		all = append(all, op.Entry)
	}
	return all
}

// among reports whether who has name is one of list: by their account or, if it is not known,
// by their name.
func (l lists) among(list []roster.Entry, name string) bool {
	who := l.account(name)
	return slices.ContainsFunc(list, func(e roster.Entry) bool {
		if who.UUID != "" {
			return who.SameAccount(e)
		}
		return roster.Same(l.present(e), name)
	})
}

func (l lists) isOp(e roster.Entry) bool {
	return slices.ContainsFunc(l.ops, func(op roster.Op) bool { return e.SameAccount(op.Entry) })
}

// person is how somebody is in the files.
type person struct {
	api.Player
	found bool // their account is in some file
	known bool // and Minecraft knows it: a list may have somebody else under that name
	op    bool // maybe with level 0
	ends  bool // they have a ban with an end, maybe past, and none for ever
	// What a removal takes away: also the entries with that name whose account has no known one.
	inWhitelist, inOps, inBans bool
}

func (l lists) person(name string) person {
	p := l.personAs(name, l.account(name), func(e roster.Entry) bool { return l.theirs(name, e) })
	p.known = l.cached[strings.ToLower(name)]
	return p
}

// personOf is who c is for.
func (l lists) personOf(c api.PlayerChange) person {
	if !c.Offline {
		return l.person(c.Name)
	}
	who := offlineEntry(c.Name)
	p := l.personAs(c.Name, who, who.SameAccount)
	p.known = true
	return p
}

func offlineEntry(name string) roster.Entry {
	return roster.Entry{UUID: roster.OfflineUUID(name), Name: name}
}

func (l lists) personAs(name string, who roster.Entry, theirs func(roster.Entry) bool) person {
	is := func(e roster.Entry) bool {
		if who.UUID != "" {
			return who.SameAccount(e)
		}
		return roster.Same(l.present(e), name)
	}
	p := person{Player: api.Player{Name: name}, found: who.UUID != ""}
	for _, e := range l.whitelist {
		p.Listed = p.Listed || is(e)
		p.inWhitelist = p.inWhitelist || theirs(e)
	}
	for _, op := range l.ops {
		if is(op.Entry) {
			p.op, p.Level = true, max(p.Level, op.Level)
		}
		p.inOps = p.inOps || theirs(op.Entry)
	}
	forever := false
	for _, b := range l.bans {
		if is(b.Entry) {
			p.Banned = true
			forever = forever || b.Ends().IsZero()
		}
		p.inBans = p.inBans || theirs(b.Entry)
	}
	p.ends = !forever && (p.Banned || slices.ContainsFunc(l.expired, func(b roster.Ban) bool { return is(b.Entry) }))
	return p
}

// personIn is how name is in file, as Minecraft has it. It has to be readable.
func (d *daemon) personIn(file, name string) (person, error) {
	l := d.lists().inGame()
	return l.person(name), d.unreadable(file, l.failed[file])
}

// people are the rows of the list of players: one for each account, or for each name that
// has none.
type people struct {
	lists
	rows   []*api.Player
	byID   map[string]*api.Player
	byName map[string]*api.Player
}

func (l lists) people() *people {
	return &people{lists: l, byID: map[string]*api.Player{}, byName: map[string]*api.Player{}}
}

// of returns the row of who e is of, adding it if it is new.
func (p *people) of(e roster.Entry) *api.Player {
	if e.UUID == "" {
		e = p.account(e.Name)
	}
	id, name := strings.ToLower(e.UUID), p.present(e)
	key := strings.ToLower(name)
	r := p.byID[id]
	if named := p.byName[key]; r == nil && named != nil && (id == "" || named.UUID == "") {
		r = named
	}
	if r == nil {
		r = &api.Player{Name: name}
		p.rows = append(p.rows, r)
	}
	if id != "" {
		r.UUID, p.byID[id] = id, r
	}
	if p.byName[key] == nil {
		p.byName[key] = r
	}
	return r
}

// has reports whether there is a row with the account or the name of e.
func (p *people) has(e roster.Entry) bool {
	return p.byName[strings.ToLower(e.Name)] != nil || p.byID[strings.ToLower(e.UUID)] != nil
}

func (p *people) sorted() []api.Player {
	group := func(p api.Player) int {
		switch {
		case p.Online:
			return 0
		case p.Level > 0 || p.Listed:
			return 1
		case p.Banned:
			return 2
		}
		return 3
	}
	other := func(p api.Player) int { // after who has their name
		if p.Other {
			return 1
		}
		return 0
	}
	all := make([]api.Player, 0, len(p.rows))
	for _, r := range p.rows {
		r.Other = r.UUID != "" && !p.account(r.Name).SameAccount(roster.Entry{UUID: r.UUID})
		all = append(all, *r)
	}
	slices.SortStableFunc(all, func(a, b api.Player) int {
		return cmp.Or(cmp.Compare(group(a), group(b)), strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(other(a), other(b)))
	})
	return all
}
