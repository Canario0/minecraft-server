// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

// If the stop came before the start had finished giving up, the server could
// start after the stop.
func TestStopWaitsForTheStartItReplaces(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		o := newOperations()
		start, err := o.begin(opStart, asker{})
		must(t, err)
		var stop *operation
		go func() { stop, _ = o.begin(opStop, asker{}) }()
		synctest.Wait()
		if stop != nil {
			t.Error("the stop did not wait")
		}
		if context.Cause(start.ctx) != replacedBy("") {
			t.Errorf("the start was not told: %v", context.Cause(start.ctx))
		}
		if _, err := o.begin(opStart, asker{}); err == nil {
			t.Error("another start got in between")
		}
		o.end(start)
		synctest.Wait()
		if stop == nil || o.current() != opStop {
			t.Fatalf("the stop did not go on: %q", o.current())
		}
		o.end(stop)
		o.close()
	})
}

// A start whose server is no longer starting only has to end, so whoever saw that is not
// refused. If it does not end soon, or the server is still starting, they are.
func TestAStartThatEndsRefusesNobody(t *testing.T) {
	for _, c := range []struct {
		name          string
		settled, ends bool
		want          bool
	}{{"ends", true, true, true}, {"does not end", true, false, false}, {"still starting", false, true, false}} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := newOperations()
				o.settled = func() bool { return c.settled }
				start, err := o.begin(opStart, asker{})
				must(t, err)
				o.starting(start)
				var restart *operation
				var refused error
				go func() { restart, refused = o.begin(opRestart, asker{}) }()
				synctest.Wait()
				if c.ends {
					o.end(start)
				}
				time.Sleep(finishing)
				synctest.Wait()
				if got := restart != nil; got != c.want {
					t.Errorf("it got the slot: %v, %v", got, refused)
				}
				if restart != nil {
					o.end(restart)
				}
				if !c.ends {
					o.end(start)
				}
				o.close()
			})
		})
	}
}

// Whoever asks during a removal of old logs waits for it, which is brief.
func TestRemovalOfLogsDoesNotRefuse(t *testing.T) {
	t.Parallel()
	o := newOperations()
	logs, err := o.begin(opLogs, asker{})
	must(t, err)
	time.AfterFunc(50*time.Millisecond, func() { o.end(logs) })
	op, err := o.begin(opRestore, asker{user: "ana"})
	must(t, err)
	o.end(op)
}
