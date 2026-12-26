// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"crypto/rand"
	"encoding/json"
	"errors"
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
	n, err := backup.Measure(m.t.Context(), backup.Source{Dir: m.p.ServerDir})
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
			_, err := r.restore(api.RestoreRequest{Backup: id, Now: true})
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
		p, err := r.UpdatePlan(t.Context())
		must(t, err)
		if got := problemKeys(p.Problems); !slices.Equal(got, want) {
			t.Errorf("with %d of %d free: %q", free, enough, got)
		}
	}
	d.fill(enough)
	files := view(t, m.p.ServerDir)
	before := r.status().Started
	_, err := r.apply(api.ApplyRequest{Now: true})
	wantKey(t, err, "update.no_space", "backup.stays")
	if kept := api.Messages(err)[1].Args[0]; kept != r.beforeChange() {
		t.Errorf("it says that %s stays", kept)
	}
	m.unchanged(r, files, before)
	if got := ids(r.backups()); len(got) != 2 || got[1] != id {
		t.Errorf("backups %q", got)
	}
}

// What a stopped update says that it needs is what the next one needs, and is offered.
func TestAStoppedUpdateSaysWhatAnotherNeeds(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	c, d := m.clock(), m.onDisk(tightDisk)
	m.modrinth(lithium1, lithium2)
	m.o.findJava = onlyJava25
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	noise := make([]byte, 200<<20)
	rand.Read(noise)
	big := filepath.Join(m.p.ServerDir, "big.dat")
	must(t, os.WriteFile(big, noise, 0o644))
	old := r.made(api.BackupRequest{Temp: true}) // the one to delete
	must(t, os.Remove(big))
	c.tick()
	m.compresses()
	r.made(api.BackupRequest{Temp: true})
	c.tick()
	m.grows()
	d.fill(r.planned(d) + m.whole() + uint64(len(lithium2.Jar)) + backup.Margin)
	_, err := r.apply(api.ApplyRequest{})
	wantKey(t, err, "update.no_space", "backup.stays")
	msg := api.Messages(err)[0]
	need, have := sizeArg(t, msg, 1), sizeArg(t, msg, 2)
	if left, _, _ := d.space(""); have != left || need <= have {
		t.Errorf("it needs %d and there is %d, really %d", need, have, left)
	}
	if e, ok := errors.AsType[*api.Error](err); !ok || e.Free == nil || !slices.Contains(e.Free.IDs, old) || e.Free.Bytes < need-have {
		t.Errorf("no offer: %#v", err)
	}
	for free, want := range map[uint64][]string{need - 1: {"update.no_space"}, need: nil} {
		d.fill(free)
		p, err := r.UpdatePlan(t.Context())
		must(t, err)
		if got := problemKeys(p.Problems); !slices.Equal(got, want) {
			t.Errorf("with %d of %d free: %q", free, need, got)
		}
	}
	d.fill(need)
	_, err = r.apply(api.ApplyRequest{})
	must(t, err)
}

// The rollback of an update may use the reserve, down to the margin.
func TestRollbackUsesTheReserve(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		left func(content uint64) uint64 // once the new version has written
		fits bool
	}{
		"1 MB written": {func(content uint64) uint64 { return content + backup.Margin + backup.Reserve(tightDisk) - 1<<20 }, true},
		"just enough":  {func(content uint64) uint64 { return content + 2*backup.Margin }, true},
		"too little":   {func(content uint64) uint64 { return content + 2*backup.Margin - 1 }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			var free atomic.Uint64
			var extracted atomic.Int64
			free.Store(tightDisk)
			m.o.freeSpace = func(dir string) (uint64, uint64, error) {
				if dir != m.p.ServerDir { // the plans, in the backups folder
					return tightDisk, tightDisk, nil
				}
				return free.Load() - uint64(extracted.Load()), tightDisk, nil
			}
			m.o.extractWrap = func(w io.Writer) io.Writer { return counting{w, &extracted} }
			m.modrinth(lithium1, lithium2)
			m.o.findJava = onlyJava25
			m.failAfterReplacing("incompatible-mod")
			r := m.stoppedServer()
			m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
			m.grows()
			free.Store(m.whole() + backup.Margin + backup.Reserve(tightDisk)) // the check after the backup passes with nothing to spare
			var content uint64
			replaced := r.d.o.cut
			r.d.o.cut = func(step string) bool {
				if step == "change:starting" {
					id := r.beforeChange()
					v, err := backup.Check(t.Context(), backup.Store{Dir: m.backupsDir()}.Path(id), valid(t, m.backupsDir(), id), nil)
					must(t, err)
					content = uint64(v.Content)
					free.Store(tt.left(content))
				}
				return replaced(step)
			}
			ps, err := r.apply(api.ApplyRequest{})
			if tt.fits {
				restoredAfter(t, m, r, ps, err, "supervisor.mods", "fabric-api")
				return
			}
			wantKey(t, err, "update.failed", "update.stuck")
			c := m.state().Get().Change
			if c == nil || c.Phase != changeStuck || len(c.Reason) != 1 || c.Reason[0].Key != "backup.no_space_restore" {
				t.Fatalf("%+v", c)
			}
			normal := content + backup.Margin + backup.Reserve(tightDisk)
			// What mcsctl backup restore, which the message names, needs.
			if need, have := sizeArg(t, c.Reason[0], 1), sizeArg(t, c.Reason[0], 2); need != normal || have != tt.left(content) {
				t.Errorf("it needs %d and there is %d, want %d and %d", need, have, normal, tt.left(content))
			}
			if extracted.Load() != 0 {
				t.Errorf("%d bytes extracted", extracted.Load())
			}
			free.Store(normal)
			_, err = r.restore(api.RestoreRequest{Backup: c.Backup, NoBackup: true})
			must(t, err)
		})
	}
}

// A rollback that goes on after the service starts again may use the reserve too.
func TestRollbackAfterARestartUsesTheReserve(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		less uint64 // than what the rollback needs
		fits bool
	}{"just enough": {0, true}, "too little": {1, false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			var free atomic.Uint64
			var extracted atomic.Int64
			var cut atomic.Bool
			free.Store(tightDisk)
			m.o.freeSpace = func(dir string) (uint64, uint64, error) {
				if dir != m.p.ServerDir {
					return tightDisk, tightDisk, nil
				}
				return free.Load() - uint64(extracted.Load()), tightDisk, nil
			}
			m.o.extractWrap = func(w io.Writer) io.Writer { return counting{w, &extracted} }
			m.o.cut = func(step string) bool { return step == "change:replaced" && !cut.Swap(true) }
			m.modrinth(lithium1, lithium2)
			m.o.findJava = onlyJava25
			r := m.stoppedServer()
			m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
			m.world("now")
			world := view(t, filepath.Join(m.p.ServerDir, "world"))
			if _, err := r.apply(api.ApplyRequest{}); err == nil || !cut.Load() {
				t.Fatalf("not cut: %v", err)
			}
			id := r.beforeChange()
			v, err := backup.Check(t.Context(), backup.Store{Dir: m.backupsDir()}.Path(id), valid(t, m.backupsDir(), id), nil)
			must(t, err)
			r.shutdown()
			free.Store(uint64(v.Content) + 2*backup.Margin - tt.less)
			r = m.boot()
			if !tt.fits {
				eventually(t, "it is stuck", func() bool {
					c := m.state().Get().Change
					return c != nil && c.Phase == changeStuck && len(c.Reason) == 1 && c.Reason[0].Key == "backup.no_space_restore"
				})
				if extracted.Load() != 0 {
					t.Errorf("%d bytes extracted", extracted.Load())
				}
				return
			}
			eventually(t, "the update is undone", func() bool { return m.state().Get().Change == nil && r.status().Operation == nil })
			if got := m.mods(); !slices.Equal(got, []string{"lithium.jar"}) || extracted.Load() == 0 {
				t.Errorf("mods %q, %d bytes extracted", got, extracted.Load())
			}
			sameView(t, view(t, filepath.Join(m.p.ServerDir, "world")), world)
		})
	}
}

// Without a backups folder yet, the plan counts its archive on the disk where it will be.
func TestUpdatePlanBeforeTheFirstBackup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	d := m.onDisk(tightDisk)
	m.modrinth(lithium1, lithium2)
	m.o.findJava = onlyJava25
	r := m.stoppedServer()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	must(t, os.RemoveAll(m.backupsDir()))
	d.fill(2*m.whole() + uint64(len(lithium2.Jar)) + 2*backup.Margin + backup.Reserve(tightDisk) - 1)
	p, err := r.UpdatePlan(t.Context())
	must(t, err)
	if got := problemKeys(p.Problems); !slices.Equal(got, []string{"update.no_space"}) {
		t.Errorf("problems %q", got)
	}
}

// A backup before a restore that took the room of the extraction stops it before it begins.
func TestRestoreChecksTheRoomAfterItsBackup(t *testing.T) {
	t.Parallel()
	m, r, d, id := lowEstimate(t)
	var extracted atomic.Int64
	r.d.o.extractWrap = func(w io.Writer) io.Writer { return counting{w, &extracted} }
	m.wantSaves("save-off", "save-all flush", "save-on")
	content := uint64(valid(t, m.backupsDir(), id).Content)
	d.fill(r.planned(d) + content + backup.Margin + 1<<20)
	files := view(t, m.p.ServerDir)
	before := r.status().Started
	_, err := r.restore(api.RestoreRequest{Backup: id, Now: true})
	wantKey(t, err, "backup.no_space_restore", "backup.stays")
	msg := api.Messages(err)[0]
	if need := sizeArg(t, msg, 1); need < content+m.whole()+2*backup.Margin+backup.Reserve(tightDisk)-1<<20 {
		t.Errorf("it needs %d: not enough for another backup", need)
	}
	if extracted.Load() != 0 {
		t.Errorf("%d bytes extracted", extracted.Load())
	}
	m.unchanged(r, files, before)
	if got := ids(r.backups()); len(got) != 2 || got[0] != api.Messages(err)[1].Args[0] {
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
	r.whileItWorks("the failure", func() bool { return failed() != nil })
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
