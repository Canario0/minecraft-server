package daemon

import (
	"slices"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mcout"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// blamedStart is what the end of the log blamed in a start before at, with note, which says it.
type blamedStart struct {
	at   time.Time
	mods []state.Blamed
	note i18n.Message
}

// blamed are the jars of the server that lines, the end of the log of a start, blame, with
// the offer to turn off those that are on and have no pending change; none without mods.
func (d *daemon) blamed(lines []string) []state.Blamed {
	found := mcout.Blame(lines)
	if len(found) == 0 {
		return nil
	}
	_, l, err := d.moddable()
	if err != nil {
		return nil
	}
	jars, _, err := d.modJars(l)
	if err != nil {
		d.log.Printf("cannot read the mods that the log names: %s", english(err))
		return nil
	}
	st := d.state.Get()
	return offered(blame(found, jars, st.Updates.Known), jars, st)
}

// blame are the jars that found name: the active ones or, if none is, the disabled ones.
func blame(found []mcout.Culprit, jars []mods.Jar, known map[string]state.KnownMod) []state.Blamed {
	var list []state.Blamed
	for _, c := range found {
		var on, off []mods.Jar
		for _, j := range jars {
			if c.ID != "" && j.Meta.ID == c.ID || c.Name != "" && j.Meta.Name == c.Name || c.File != "" && j.Base() == c.File {
				if j.Disabled {
					off = append(off, j)
				} else {
					on = append(on, j)
				}
			}
		}
		if len(on) == 0 {
			on = off
		}
		for _, j := range on {
			if !slices.ContainsFunc(list, func(b state.Blamed) bool { return b.File == j.File }) {
				list = append(list, state.Blamed{
					File: j.File, SHA512: j.SHA512, Name: modName(known, j), Reason: c.Reason,
					Other: i18n.Clip(logs.Sanitize(c.Other), maxDetail),
				})
			}
		}
	}
	return list
}

// offered is list, each offered to be turned off if it is in jars, on, with no pending change.
func offered(list []state.Blamed, jars []mods.Jar, st state.State) []state.Blamed {
	for i, b := range list {
		j, ok := mods.Find(jars, b.File, b.SHA512)
		list[i].Offer = false
		if ok && !j.Disabled {
			at, _ := pendingOf(st.Pending, st.Updates.Known, j)
			list[i].Offer = at < 0
		}
	}
	return list
}

// stillOffered is list without the offer for those that were marked since.
func stillOffered(list []state.Blamed, pending []state.PendingChange) []state.Blamed {
	list = slices.Clone(list)
	for i, b := range list {
		list[i].Offer = b.Offer && !slices.ContainsFunc(pending, func(p state.PendingChange) bool {
			return p.File == b.File && p.SHA512 == b.SHA512
		})
	}
	return list
}

// blamedNow is what the end of the log blamed in the last start that failed, and its note.
func (d *daemon) blamedNow(saved state.State) ([]state.Blamed, i18n.Message) {
	if b := d.lastBlamed.Load(); b != nil {
		return stillOffered(b.mods, saved.Pending), b.note
	}
	return nil, i18n.Message{}
}

// keepBlamed notes list, what the log blamed in a start before at, with the text key; never over
// what was noted of a later start, whatever the order in which they are heard.
func (d *daemon) keepBlamed(at time.Time, list []state.Blamed, key string) i18n.Message {
	b := &blamedStart{at: at, mods: list, note: i18n.Message{Key: key, Args: []string{blamedText(list)}}}
	for {
		old := d.lastBlamed.Load()
		if old != nil && old.at.After(at) || d.lastBlamed.CompareAndSwap(old, b) {
			return b.note
		}
	}
}

// noteStart keeps what the log blames when Minecraft fails to start, unless a change blames its
// own start, and forgets it once a later start works.
func (d *daemon) noteStart(s supervisor.Snapshot) {
	switch b := d.lastBlamed.Load(); {
	case s.Phase == supervisor.Failed:
		lines := d.sup.FailedStart()
		if len(lines) == 0 || ownStart(d.state.Get().Change) {
			return
		}
		if list := d.blamed(lines); len(list) > 0 {
			d.log.Print(i18n.New("en").M(d.keepBlamed(s.Since, list, "mods.blamed_start")))
		}
	case s.Phase == supervisor.Running && b != nil && s.Started.After(b.at):
		d.lastBlamed.CompareAndSwap(b, nil)
	}
}

// startedBlamed warns of what the log blames in a start of a change that worked, as Paper's
// plugins that do not load, and keeps it until the next start.
func (d *daemon) startedBlamed(emit func(api.Progress)) {
	list := d.blamed(d.sup.StartOutput())
	if len(list) == 0 {
		return
	}
	warning := d.keepBlamed(d.o.now(), list, "mods.started_blamed")
	d.log.Print(i18n.New("en").M(warning))
	emit(api.Progress{Warning: warning})
}

// failedChange keeps list, what the log blamed for the start of a change that failed, once what
// was before is back, with note, and adds it to msgs; to the failure of the mods too if they
// changed.
func (d *daemon) failedChange(list []state.Blamed, msgs []i18n.Message, note string) []i18n.Message {
	if len(list) == 0 {
		return msgs
	}
	if _, l, err := d.moddable(); err == nil { // the offers are of the jars that are back
		if jars, _, err := d.modJars(l); err == nil {
			list = offered(list, jars, d.state.Get())
		}
	}
	d.keepBlamed(d.o.now(), list, note)
	if note != "update.blamed_undone" {
		err := d.state.Update(func(s *state.State) {
			if s.ModsFailed != nil {
				s.ModsFailed.Blamed = list
			}
		})
		if err != nil {
			d.log.Printf("cannot note the mods that the log names: %v", err)
		}
	}
	return append(msgs, i18n.Message{Key: "mods.blamed", Args: []string{blamedText(list)}})
}

// withOther are the reasons whose text names the other mod or version.
var withOther = []string{mcout.Needs, mcout.Breaks, mcout.Java}

// blamedText says list, with why each is blamed.
func blamedText(list []state.Blamed) string {
	msgs := make([]i18n.Message, len(list))
	for i, b := range list {
		msgs[i] = i18n.Message{Key: "mods.blamed." + b.Reason, Args: []string{b.Name}}
		switch {
		case !slices.Contains(withOther, b.Reason):
		case b.Other == "":
			msgs[i].Key += ".alone"
		default:
			msgs[i].Args = append(msgs[i].Args, b.Other)
		}
	}
	return i18n.Embed(msgs...)
}

// ownStart reports whether c blames the start that fails: from when it replaces the files until it
// is confirmed, or while it is undone.
func ownStart(c *state.Change) bool {
	return c != nil && c.Phase != changePreparing && c.Phase != changeConfirmed
}
