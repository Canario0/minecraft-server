package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/state"
)

// While the administrator cannot be added for the same reason, the log says it once.
func TestAdminFailureIsLoggedOnce(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(func(s *state.State) { stoppedNow(t)(s); s.PendingAdmin, s.PendingAdminBy = "Ana", "bob" })
	r := m.boot()
	r.d.handing.Store(true) // no command can begin
	go r.d.sup.Start(t.Context())
	r.until("running")
	const failed = "cannot add the administrator yet"
	eventually(t, "the failure", func() bool { return strings.Contains(m.logged(), failed) })
	time.Sleep(50 * 10 * m.o.poll) // fifty more attempts
	if n := strings.Count(m.logged(), failed); n != 1 {
		t.Errorf("logged %d times:\n%s", n, m.logged())
	}
	r.d.handing.Store(false)
	eventually(t, "nothing is pending", func() bool { return m.state().Get().PendingAdmin == "" })
}
