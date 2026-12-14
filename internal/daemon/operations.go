package daemon

import (
	"context"
	"net/http"
	"sync"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// The operations that change the server. They are also what the history calls
// them.
const (
	opSetup   = "setup"
	opStart   = "start"
	opStop    = "stop"
	opRestart = "restart"
	opReload  = "reload" // a handoff; not in the history
)

// errReplaced is why an operation was cancelled if a stop took over.
var errReplaced error = api.Fail(http.StatusConflict, "daemon.replaced")

// operation is one change in progress. ctx ends if the service shuts down or a
// stop takes over, and its cause says which.
type operation struct {
	name   string
	ctx    context.Context
	cancel context.CancelCauseFunc
	done   chan struct{}
	yields bool // a stop can take over, always from a start or a restart; guarded by operations.mu
}

// operations lets only one operation run at a time.
type operations struct {
	mu     sync.Mutex // never held while waiting
	base   context.Context
	cancel context.CancelCauseFunc
	closed bool
	cur    *operation
}

func newOperations() *operations {
	ctx, cancel := context.WithCancelCause(context.Background())
	return &operations{base: ctx, cancel: cancel}
}

// begin takes the slot, or fails naming who has it. The caller must call end.
func (o *operations) begin(name string) (*operation, error) {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil, supervisor.ErrShuttingDown
	}
	prev := o.cur
	if prev != nil {
		if name != opStop || !prev.yields {
			o.mu.Unlock()
			return nil, api.Fail(http.StatusConflict, "daemon.busy_"+prev.name)
		}
		prev.cancel(errReplaced)
	}
	op := &operation{name: name, done: make(chan struct{}), yields: name == opStart || name == opRestart}
	op.ctx, op.cancel = context.WithCancelCause(o.base)
	o.cur = op
	o.mu.Unlock()
	if prev != nil {
		// From here on it has either started the server or never will, so the stop
		// cannot come too early.
		<-prev.done
	}
	return op, nil
}

func (o *operations) end(op *operation) {
	o.mu.Lock()
	if o.cur == op {
		o.cur = nil
	}
	o.mu.Unlock()
	op.cancel(nil)
	close(op.done)
}

// yield lets a stop take over from op.
func (o *operations) yield(op *operation) {
	o.mu.Lock()
	defer o.mu.Unlock()
	op.yields = true
}

func (o *operations) current() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.cur == nil {
		return ""
	}
	return o.cur.name
}

// close cancels the operation in progress, if there is one, and everything that
// uses base, and refuses new ones. The result is closed when the former ends.
func (o *operations) close() <-chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closed = true
	o.cancel(supervisor.ErrShuttingDown)
	if o.cur != nil {
		return o.cur.done
	}
	none := make(chan struct{})
	close(none)
	return none
}
