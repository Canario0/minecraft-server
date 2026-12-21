package daemon

import (
	"crypto/rand"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

// disk has free bytes less those written in it since fill, and room for all until then.
type disk struct {
	mu      sync.Mutex
	free    uint64 // 0: plenty
	total   uint64
	written atomic.Int64
}

func (d *disk) space(string) (uint64, uint64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.free == 0 {
		return d.total, d.total, nil
	}
	return d.free - min(d.free, uint64(d.written.Load())), d.total, nil
}

func (d *disk) fill(free uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.free = free
	d.written.Store(0)
}

func (m *machine) onDisk(total uint64) *disk {
	d := &disk{total: total}
	m.o.freeSpace = d.space
	m.o.backupWrap = func(w io.Writer) io.Writer { return counting{w, &d.written} }
	return d
}

// planned is what the plan of a backup needs free now.
func (r *running) planned(d *disk) uint64 {
	r.t.Helper()
	d.fill(1)
	defer d.fill(0)
	p, err := r.BackupPlan(r.t.Context())
	must(r.t, err)
	if len(p.Problems) != 1 || p.Problems[0].Key != "backup.no_space" {
		r.t.Fatalf("%+v", p)
	}
	return sizeArg(r.t, p.Problems[0], 1)
}

func sizeArg(t *testing.T, msg i18n.Message, i int) uint64 {
	t.Helper()
	if len(msg.Args) != 4 {
		t.Fatalf("%+v", msg)
	}
	n, ok := i18n.SizeOf(msg.Args[i])
	if !ok {
		t.Fatalf("%+v", msg)
	}
	return uint64(n)
}

func (m *machine) whole() uint64 {
	m.t.Helper()
	n, err := backup.Measure(m.t.Context(), backup.Source{Dir: m.p.ServerDir, World: "world"})
	must(m.t, err)
	return uint64(n)
}

// compresses writes a file that compresses to nothing in the server folder.
func (m *machine) compresses() {
	m.t.Helper()
	must(m.t, os.WriteFile(filepath.Join(m.p.ServerDir, "region.dat"), make([]byte, 16<<20), 0o644))
}

// grows makes that file one that does not compress, larger than the margin.
func (m *machine) grows() {
	m.t.Helper()
	noise := make([]byte, backup.Margin+24<<20)
	rand.Read(noise)
	must(m.t, os.WriteFile(filepath.Join(m.p.ServerDir, "region.dat"), noise, 0o644))
}

const tightDisk = 100 << 30

func TestALowEstimateStopsWithTheReserveFree(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, d := m.clock(), m.onDisk(tightDisk)
	m.install()
	m.compresses()
	r := m.settled()
	first := r.made(api.BackupRequest{})
	c.tick()
	m.grows()
	whole := m.whole() + backup.Margin + backup.Reserve(tightDisk)
	need := r.planned(d)
	if need >= whole-backup.Margin {
		t.Fatalf("the plan needs %d of %d: no estimate", need, whole)
	}
	d.fill(need)
	_, err := r.backup(api.BackupRequest{})
	wantKey(t, err, "backup.no_space")
	msg := api.Messages(err)[0]
	if got, have := sizeArg(t, msg, 1), sizeArg(t, msg, 2); got != whole || have != need {
		t.Errorf("it needs %d and there is %d, want %d and %d", got, have, whole, need)
	}
	if d.written.Load() == 0 {
		t.Error("nothing was written")
	}
	if left, _, _ := d.space(""); left < backup.Reserve(tightDisk) {
		t.Errorf("%d bytes of the reserve were used", backup.Reserve(tightDisk)-left)
	}
	m.wantSaves("save-off", "save-all flush", "save-on", "save-off", "save-all flush", "save-on")
	if files, err := os.ReadDir(m.backupsDir()); err != nil || len(files) != 2 {
		t.Errorf("left %v, %v", files, err)
	}

	whole = m.whole() + backup.Margin + backup.Reserve(tightDisk) // Minecraft wrote what it was told
	d.fill(need)
	_, err = r.backup(api.BackupRequest{})
	wantKey(t, err, "backup.no_space")
	if got := sizeArg(t, api.Messages(err)[0], 1); got != whole || d.written.Load() != 0 {
		t.Errorf("the second time it needs %d, want %d, and wrote %d", got, whole, d.written.Load())
	}
	d.fill(whole)
	if last := r.made(api.BackupRequest{}); !slices.Equal(ids(r.backups()), []string{last, first}) {
		t.Errorf("backups %q", ids(r.backups()))
	}
}

func TestALowEstimateChangesNothingElse(t *testing.T) {
	t.Parallel()
	for name, act := range map[string]func(r *running, id string) error{
		"update": func(r *running, _ string) error { _, err := r.apply(api.ApplyRequest{Now: true}); return err },
		"restore": func(r *running, id string) error {
			_, err := r.restore(api.RestoreRequest{Backup: id, BackupFirst: true, Now: true})
			return err
		},
		"delete": func(r *running, _ string) error {
			_, err := r.deleteServer(api.DeleteRequest{Confirm: "confirm", Now: true})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, r, d, id := lowEstimate(t)
			need := r.planned(d)
			wrap := m.o.backupWrap
			r.d.o.backupWrap = func(w io.Writer) io.Writer { d.fill(need); return wrap(w) } // others took the rest
			files := view(t, m.p.ServerDir)
			before := r.status().Started
			wantKey(t, act(r, id), "backup.no_space")
			if left, _, _ := d.space(""); d.written.Load() == 0 || left < backup.Reserve(tightDisk) {
				t.Errorf("%d bytes free after writing %d", left, d.written.Load())
			}
			m.unchanged(r, files, before)
			if got := ids(r.backups()); !slices.Equal(got, []string{id}) {
				t.Errorf("backups %q", got)
			}
		})
	}
}

// A backup larger than its estimate that still fits must leave the room of the rollback.
func TestUpdateKeepsTheRoomOfTheRollback(t *testing.T) {
	t.Parallel()
	m, r, d, id := lowEstimate(t)
	// Enough for the plan: the estimate, the extraction, the download and both margins.
	m.wantSaves("save-off", "save-all flush", "save-on")
	enough := r.planned(d) + m.whole() + uint64(len(lithium2.Jar)) + backup.Margin
	for free, want := range map[uint64][]string{enough - 1: {"update.no_space"}, enough: nil} {
		d.fill(free)
		p, err := r.UpdatePlan(t.Context(), false, false)
		must(t, err)
		if got := problemKeys(p.Problems); !slices.Equal(got, want) {
			t.Errorf("with %d of %d free: %q", free, enough, got)
		}
	}
	d.fill(enough)
	files := view(t, m.p.ServerDir)
	before := r.status().Started
	_, err := r.apply(api.ApplyRequest{Now: true})
	wantKey(t, err, "update.no_space")
	msg := api.Messages(err)[0]
	if need, have := sizeArg(t, msg, 1), sizeArg(t, msg, 2); need != m.whole()+backup.Margin+backup.Reserve(tightDisk) || have >= need {
		t.Errorf("it needs %d and there is %d", need, have)
	}
	m.unchanged(r, files, before)
	if got := ids(r.backups()); len(got) != 2 || got[1] != id {
		t.Errorf("backups %q", got)
	}
}

// lowEstimate is a server that runs, with an update, whose only backup compressed much
// more than the next one will.
func lowEstimate(t *testing.T) (*machine, *running, *disk, string) {
	t.Helper()
	m := newMachine(t)
	c, d := m.clock(), m.onDisk(tightDisk)
	m.modrinth(lithium1, lithium2)
	m.o.findJava = onlyJava25
	m.install()
	m.world("now")
	m.compresses()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	r := m.settled()
	id := r.made(api.BackupRequest{})
	c.tick()
	m.grows()
	return m, r, d, id
}

// unchanged checks that Minecraft was started again on the same files.
func (m *machine) unchanged(r *running, files map[string]string, before time.Time) {
	m.t.Helper()
	r.until("running")
	if st := r.status(); st.Started.Equal(before) {
		m.t.Error("it was never stopped")
	}
	sameView(m.t, view(m.t, m.p.ServerDir), files)
	m.changed()
	if st := m.state().Get(); st.Restore != nil || st.Deletion != nil {
		m.t.Errorf("%+v %+v", st.Restore, st.Deletion)
	}
}

func TestAutomaticAfterALowEstimate(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, _ := m.scheduled()
	d := m.onDisk(tightDisk)
	m.install()
	m.compresses()
	m.lastAutomatic(m.o.now())
	r := m.settled()
	r.made(api.BackupRequest{})
	m.grows()
	whole := m.whole() + backup.Margin + backup.Reserve(tightDisk)
	d.fill(r.planned(d))
	failed := func() *state.Failure { return r.d.state.Get().AutomaticFailed }
	c.add(25 * time.Hour)
	eventually(t, "the failure", func() bool { return failed() != nil })
	first := failed()
	if got := sizeArg(t, first.Reason[0], 1); first.Reason[0].Key != "backup.no_space" || got != whole || d.written.Load() == 0 {
		t.Fatalf("%+v, want a need of %d, after writing %d", first, whole, d.written.Load())
	}
	d.written.Store(0) // as its file is gone
	c.add(time.Hour)
	eventually(t, "a second failure", func() bool { return failed().At.After(first.At) })
	if d.written.Load() != 0 {
		t.Errorf("it wrote %d bytes to fail again", d.written.Load())
	}
	d.fill(whole + 1<<20) // and what Minecraft wrote since
	c.add(time.Hour)
	r.wantAutomatic(1)
}

// The owner's disk: 29 GB with 9 free, and a server of 7 GB.
func TestBackupPlanOfTheOwnersDisk(t *testing.T) {
	t.Parallel()
	const gb = 1 << 30
	m := newMachine(t)
	var free atomic.Uint64
	m.o.freeSpace = func(string) (uint64, uint64, error) { return free.Load(), 29 * gb, nil }
	r := m.stoppedServer()
	sparse := func(path string, size int64) {
		must(t, os.WriteFile(path, nil, 0o644))
		must(t, os.Truncate(path, size))
	}
	sparse(filepath.Join(m.p.ServerDir, "region.dat"), 7*gb)
	store := backup.Store{Dir: m.backupsDir()}
	must(t, os.MkdirAll(store.Dir, 0o750))
	last := func(content int64) {
		at := time.Now().UTC().Add(-time.Hour).Truncate(time.Hour)
		id := backup.NewID(at)
		for _, old := range ids(r.backups()) {
			must(t, os.Remove(filepath.Join(store.Dir, old+".json")))
			must(t, os.Remove(store.Path(old)))
		}
		data, err := json.Marshal(backup.Info{ID: id, Created: at, Kind: backup.Manual, Content: content, Size: 8 * gb / 10 * 7})
		must(t, err)
		must(t, os.WriteFile(filepath.Join(store.Dir, id+".json"), data, 0o640))
		sparse(store.Path(id), 8*gb/10*7)
	}
	fits := func(gbs float64) bool {
		t.Helper()
		free.Store(uint64(gbs * gb))
		p, err := r.BackupPlan(t.Context())
		must(t, err)
		return len(p.Problems) == 0
	}
	if !fits(9) || fits(8.4) {
		t.Error("a first backup must need the whole 7 GB")
	}
	last(7 * gb)
	if !fits(9) || !fits(7.8) || fits(7.5) {
		t.Error("after one of 80 % it must need 6.2 GB")
	}
	last(0)
	if !fits(9) || fits(8.4) {
		t.Error("a damaged ficha must not count")
	}
}

// A message that an older version saved kept another reserve and counted the whole size.
func TestOfferFromTheMessageOfAnOlderVersion(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c := m.clock()
	var free atomic.Uint64
	free.Store(tightDisk)
	m.o.freeSpace = func(string) (uint64, uint64, error) { return free.Load(), tightDisk, nil }
	r := m.stoppedServer()
	old := r.made(api.BackupRequest{Temp: true})
	c.tick()
	r.made(api.BackupRequest{Temp: true})
	const size, reserve = 7 << 30, 10 << 30
	msg := i18n.Message{Key: "backup.no_space", Args: []string{m.backupsDir(), i18n.Size(size + backup.Margin + reserve), i18n.Size(9 << 30), i18n.Size(reserve)}}
	must(t, r.d.state.Update(func(s *state.State) {
		s.AutomaticFailed = &state.Failure{At: m.o.now(), Reason: []i18n.Message{msg}}
	}))
	enough := uint64(size + backup.Margin + 5<<30)
	free.Store(enough - 1)
	if l := r.backups(); l.Free == nil || !slices.Equal(l.Free.IDs, []string{old}) {
		t.Errorf("offer %+v", l.Free)
	}
	free.Store(enough)
	if l := r.backups(); l.Free != nil {
		t.Errorf("it fits, and offers %+v", l.Free)
	}
}
