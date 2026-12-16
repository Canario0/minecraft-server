package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/ping"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// cancelled is why an operation ended if a person did not want it any more.
type cancelled struct{ user string }

func (c cancelled) Error() string { return english(c) }
func (c cancelled) Message() i18n.Message {
	return i18n.Message{Key: "daemon.cancelled", Args: []string{c.user}}
}

// reminders are how long before the stop the players are told again, and the end.
var reminders = []time.Duration{3 * time.Second, 2 * time.Second, time.Second, 0}

// warnPlayers tells the players that op is about to stop Minecraft and gives them some
// time, unless now is set or nobody plays. Without an error the stop has to begin: from
// then on op cannot be cancelled. If it is cancelled before, whoever was told knows that
// too.
//
// Minecraft may end meanwhile, by itself or because somebody stops or forces it. Then
// there is nobody to wait for, and what comes next is the same.
func (d *daemon) warnPlayers(op *operation, now bool) error {
	return d.warnFor(op, d.settings.current().Server.WarnPlayers, reminders, now, "game."+op.name)
}

// warnFor is warnPlayers with its own wait, reminders and texts: key with the time that
// is left, key+"_now" and key+"_cancelled". op.told says afterwards whether the players
// were told anything.
func (d *daemon) warnFor(op *operation, wait time.Duration, reminders []time.Duration, now bool, key string) error {
	run := runOf(d.sup.Snapshot())
	somebody := wait > 0 && run != (javaRun{}) && d.maybePlaying(op.ctx) && d.open(run)
	m := d.newMegaphone()
	until, told := time.Now().Add(wait), false
	if somebody && !now && op.ctx.Err() == nil { // it can have ended during the count
		// Told first, and only then shown: what ends op once the status says that the
		// players are warned finds them warned.
		told = true
		d.log.Printf("%s by %s: warning the players for %v", op.name, op.user, wait)
		m.tell(key, m.length(wait))
		if d.ops.warn(op, until) == nil {
			d.countDown(op, run, until, reminders, func(left time.Duration) {
				if left < wait {
					m.tell(key, m.length(left))
				}
			})
		}
	}
	err := d.ops.commit(op)
	if err == nil {
		if somebody && now {
			told = true
			m.tell(key + "_now")
		}
		op.told = told
		return nil
	}
	var by cancelled
	if errors.As(context.Cause(op.ctx), &by) {
		d.record(by.user, "cancel", op.name)
		if told {
			m.tell(key + "_cancelled")
		}
	}
	return err
}

// open reports whether that Minecraft still runs and has not begun to stop. The phase
// alone does not say it if somebody stops it from the game.
func (d *daemon) open(run javaRun) bool {
	snap := d.sup.Snapshot()
	return runOf(snap) == run && !snap.Closing
}

// countDown waits until that moment, calling remind at each of reminders before it. It
// returns before if op is cancelled, Minecraft ends or begins to, or nobody plays any more.
func (d *daemon) countDown(op *operation, run javaRun, until time.Time, reminders []time.Duration, remind func(left time.Duration)) {
	ctx, cancel := context.WithCancel(op.ctx)
	empty, counted := make(chan struct{}), make(chan struct{})
	go func() { // a server that does not answer takes its time
		defer close(counted)
		defer d.logPanic("count of players")
		for ctx.Err() == nil {
			if !d.maybePlaying(ctx) {
				close(empty)
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(d.o.recount):
			}
		}
	}()
	defer func() { cancel(); <-counted }()

	for _, left := range reminders {
		next := time.NewTimer(time.Until(until.Add(-left)))
		defer next.Stop()
		for passed := false; !passed; {
			select {
			case <-op.ctx.Done():
				return
			case <-empty:
				return
			case <-next.C:
				passed = true
			case <-time.After(d.o.poll):
				if !d.open(run) {
					return
				}
			}
		}
		if left > 0 {
			remind(left)
		}
	}
}

// countAge is how old the count of players in the answer to a ping can be. Vanilla
// counts them again every 5 s of its own; a busy server takes longer.
const countAge = 10 * time.Second

// maybePlaying asks Minecraft whether somebody is playing, which leaves nothing in its
// log. Without an answer it is possible, and also when a player has logged in after
// the count in the answer may have been made.
func (d *daemon) maybePlaying(ctx context.Context) bool {
	if login := d.sup.LastLogin(); !login.IsZero() && d.o.now().Sub(login) < countAge {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, playersLimit)
	defer cancel()
	addr, _ := d.gameAddr.Load().(string)
	res, err := ping.Do(ctx, addr)
	return err != nil || res.Online > 0
}

// megaphone speaks to everybody who is playing, in the language of the service.
type megaphone struct {
	d    *daemon
	text *i18n.Printer
	off  bool
}

func (d *daemon) newMegaphone() *megaphone {
	return &megaphone{d: d, text: i18n.New(i18n.Detect(d.settings.current().UI.Language, os.Getenv))}
}

// tell shows a text in the chat, in bold and in a colour.
//
// It uses tellraw because it is the only command that leaves nothing in the log of
// Minecraft nor in the chat of the operators: say writes one line each time and title
// another, about who has seen it. What a player writes always has the name before it and
// cannot have a colour, so it does not pass for this.
//
// Waiting for a Minecraft that does not read would hold the stop, so after the first time
// it says nothing else.
func (m *megaphone) tell(key string, args ...any) {
	if m.off {
		return
	}
	data, err := json.Marshal(struct {
		Text  string `json:"text"`
		Color string `json:"color"`
		Bold  bool   `json:"bold"`
	}{m.text.T("game.server") + " " + m.text.T(key, args...), "gold", true})
	if err == nil {
		err = m.d.sup.Send("tellraw @a " + string(data))
	}
	if err != nil {
		m.off = true
		m.d.log.Printf("cannot tell the players: %s", english(err))
	}
}

// length writes a time in words, without anything smaller than a second.
func (m *megaphone) length(t time.Duration) string {
	n, unit := int((t+time.Second-1)/time.Second), "game.second"
	if n > 60 && n%60 == 0 {
		n, unit = n/60, "game.minute"
	}
	if n == 1 {
		return m.text.T(unit)
	}
	return m.text.T(unit+"s", strconv.Itoa(n))
}

// Cancel returns once everything is as it was.
func (d *daemon) Cancel(user, id string) error {
	snap := d.sup.Snapshot()
	late := snap.Phase != supervisor.Running || snap.Closing // maybe op has not seen it yet
	ended, err := d.ops.cancelOne(id, late, cancelled{user})
	if err != nil {
		return err
	}
	<-ended
	return nil
}

var _ api.Backend = (*daemon)(nil)
