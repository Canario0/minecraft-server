package daemon

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// If the stop came before the start had finished giving up, the server could
// start after the stop.
func TestStopWaitsForTheStartItReplaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOperations()
		start, err := o.begin(opStart)
		must(t, err)
		var stop *operation
		go func() { stop, _ = o.begin(opStop) }()
		synctest.Wait()
		if stop != nil {
			t.Error("the stop did not wait")
		}
		if context.Cause(start.ctx) != supervisor.ErrStartCancelled {
			t.Errorf("the start was not told: %v", context.Cause(start.ctx))
		}
		if _, err := o.begin(opStart); err == nil {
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
